# sharing

> 層：L2 ｜ 層次：4 ｜ 套件：`server/internal/domain/sharing`
> 匯入：identity、files、bots、governance ｜ 被誰使用：gateway、mcp；實作 files 的 `Authorizer`

## 職責
處理所有「跨人」的事：團隊可見內容、問別人的主 bot（訪客問答）、檔案存取請求、授權、管理員存取。每一次跨人行為都寫入稽核。

## M1 就做的部分：請求、交付和收據

M1 做「A 請求 → B 從自己的檔案選要給的檔 → A 下載並回到自己的工作」，是一次性授權（`mode=once`）。使用步驟見 [DELIVERY](../DELIVERY.md#4-成員之間人請人批人下載)。

- **請求**：帶 `client_id` 去重。來源 run 先在 requester 所屬房間授權，回給對方的請求不附該房間或 run 資料。
- **核准前**：B 選檔後，Sharing 請 files `StageDelivery`，把選定的檔複製到 A 的 `inbox/<B>/<request_id>/` 暫存區並算雜湊；同一請求重做只得到同一份暫存。B 也能先從裝置上傳到自己的檔案再選。
- **核准**：Sharing 在自己的交易寫終態、交付 ID、雜湊、顯示檔名與收據，不呼叫 files 或 audit，所以不違反「交易不跨模組」。核准、拒絕、逾期與撤回以條件更新競爭，提交後才發通知；重送只找回原交付。檔案位元組不進 SQLite。
- **核准後**：files `PublishDelivery` 把暫存區改成正式、唯讀的收件夾。重啟時補做還沒公開的交付，並對沒核准的請求 `DiscardDelivery`。
- **下載**：用 `delivery_id`，由 Sharing 重新確認是原請求者並記下載收據，再由 files 讀檔、比對雜湊後回傳。
- **稽核**：audit 按收據 ID 冪等匯入雜湊鏈，交付在 Sharing 提交時就已有稽核證據。
- M4 加授權型態（until、standing）、跨人 `Fetch`、訪客問答、管理員查詢與核准後自動叫 bot 續跑。這些都是新的用例與資料表，上面的請求、暫存、交付與收據不改。

## 擁有的資料
```
access_requests(id, client_id, requester_user_id, requester_bot_id, owner_user_id, description, paths_json,
                reason, source_run_id, state[pending|approved|denied|expired|cancelled], decided_at, grant_id)
deliveries(id, request_id, from_user_id, to_user_id, files_json[name, sha256, size], published_at)
access_receipts(id, request_id, delivery_id, kind[requested|decided|downloaded|...], actor_user_id, ts)
grants(id, owner_user_id, grantee_user_id, scope_paths_json, mode[once|until|standing],
       expires_at, revoked_at, request_id, created_at)
guest_quota(day, asker_user_id, owner_user_id, count)
```

## 提供的操作
```go
// 團隊可見
ListTeamFiles(ctx, asker Principal, ownerID, path) ([]FileEntry, error)

// 訪客問答
AskMainBot(ctx, asker Principal, ownerID, question string) (Answer, error)

// 存取請求與授權
RequestFiles(ctx, asker Principal, ownerID, description string, paths []string, reason string) (RequestID, error)
DecideRequest(ctx, owner Principal, requestID, d Decision) error
//   Decision{Approve bool, Selection []Path, Mode once|until|standing, Until time.Time}
Fetch(ctx, asker Principal, ownerID, path string) (DeliveredPath, error)
RevokeGrant(ctx, owner Principal, grantID) error
ListRequests / ListGrants(ctx, p Principal, filter) (...)
GetRequest(ctx, p Principal, requestID) (AccessRequest, error)

// 管理員
AdminQuery(ctx, admin Principal, targetUserID, question string) (RunID, error)
AdminBrowse(ctx, admin Principal, targetUserID, path) ([]FileEntry, error)
AdminDownload(ctx, admin Principal, targetUserID, path) (io.ReadCloser, error)

// 實作 files.Authorizer
CanRead(ctx, p Principal, ownerID, path) (bool, Reason)
```

存取請求的投影包含 `requester_name` 與 `owner_name`（請求雙方本來就是參與者，可以看到彼此顯示名稱），但仍只回給請求者與擁有者；此欄位不賦予一般成員 `/admin/users` 或其他成員目錄的讀取權限。

## 事件
- M1 發出：`access.requested`、`access.resolved`（gateway 更新收件匣）；M1 訂閱：無。完整平台保留發出 `grant.revoked`、`guest.answered`，完整訂閱者見 [contracts/events.md](../contracts/events.md#m1-啟用的事件)；orchestrator 在 M1 不訂閱 `access.resolved`。

## 需要注入的介面
```go
type GuestRunner interface {           // orchestrator 實作，組裝層轉接
    RunGuest(ctx, GuestContext, question string) (Answer, error)
}
type AdminRunner interface {           // orchestrator 實作，組裝層轉接
    RunAdmin(ctx, AdminContext, question string) (RunID, error)
}
```
`GuestContext`、`AdminContext` 是 sharing 的型別，只放執行需要的資料（對方的主 bot、房間、臨時目錄或被查者）。規則都在 sharing 檢查完才交出去，orchestrator 照規格執行。

## 運作方式

### 可見度
| 內容 | 擁有者 | 其他成員與其 bots | 管理員 |
|---|---|---|---|
| `library/team/`、主 bot 的 `team-notes.md` | 讀寫 | 讀 | 讀 |
| 其他檔案、記憶、聊天 | 讀寫 | 經授權後讀取複本 | 讀（留稽核） |

把檔案放進 `library/team/` 是擁有者在 UI 上的操作（能力 `visibility.set`）。

### 訪客問答（AskMainBot）
1. 檢查：對方開放訪客問答（governance 功能開關）、今日提問數未超過配額（預設 20）。
2. 請 files 準備臨時目錄：對方 `library/team/` 的唯讀複本、主 bot 的 persona.md 與 team-notes.md。
3. 呼叫 `GuestRunner.RunGuest`：
   - orchestrator 以 guest 模式、`_alca_guest` 帳號、對方的引擎與憑證執行；
   - 工具只有讀檔與 `guest.needs_consent`；
   - 每次都是新 session。
4. 回答寫入 guest 房間（雙方都看得到），同步回傳給提問者。
5. 回答需要私人內容時，對方主 bot 呼叫 `guest.needs_consent(描述)` → 以提問者名義建立 `RequestFiles`。
6. 刪除臨時目錄；寫稽核；用量記在對方名下並標記為「訪客問答」。

### 存取請求與授權
1. `RequestFiles` 建立請求，發出 `access.requested`。擁有者的裝置收到推播；請求排在擁有者的收件匣，不在線時也會保留。
2. `DecideRequest`：擁有者勾選要給的檔案或資料夾，選擇授權方式：
   - **once**：只複製這次勾選的檔案。
   - **until**：在期限內（1、7、30 天），請求者的 bots 可以用 `Fetch` 再取授權範圍內的檔案。
   - **standing**：長期白名單，直到撤銷。
3. 核准後請 files 把選定檔案以 clonefile 投遞到請求者的 `inbox/<owner>/<request_id>/`（唯讀）。
4. 提交交付狀態及不可變的 Sharing 收據，再發出 `access.resolved`；已啟用模型交接時，Orchestrator 利用通知補查這個結果。
5. `Fetch`：確認有有效授權且路徑在範圍內 → 投遞 → 寫稽核。
6. `RevokeGrant`：之後的 `Fetch` 停止生效；已投遞的複本留在請求者的 inbox，UI 會清楚告知擁有者這一點。
7. 請求 7 天沒有決定 → `expired`。

### M4 授權的領域接點

先沿用一次性交付；擁有者要開放後續存取時，以有效裝置對已核准請求呼叫 `IssueGrant`，明確指定期限或長期有效，以及原請求內的檔案清單。第一個用例以完整的邏輯路徑逐檔比對；資料夾若要批量分享，再由擁有者確認展開後的清單，不用路徑前綴隱含授權。相同決定重送沿用原授權；變更範圍走新請求與新核准。

`OpenGrantedFile` 先確認請求者與擁有者仍是有效成員、期限未到、檔案在清單內，並先提交授權收據才交給 files 開啟。授權和撤銷在 Sharing 同一寫入者序列化；撤銷之後的新讀取被拒絕，已授權的讀取和已下載的副本不能追回。收據記的是授權，不把檔案開啟失敗當成成功交付。

在部署方啟用 M4 檔案授權時，將 alcad 的 `enable_file_grants` 設為 `true` 並重啟。Coordinator 先套用獨立的授權遷移，再用 `gateway.RegisterFileGrants` 接上既有裝置驗證與同源寫入檢查。省略設定或設為 `false` 時不安裝授權表，也不註冊路由；已啟用的部署關掉功能時保留舊授權與收據，但無法再從 HTTP 使用。已加入 SQLite、HTTP 和真檔案的整合測試；收件匣介面與真機驗收仍在 M4 完成。

- `POST /api/v1/access-requests/{id}/grants`：本人送出 `{mode,paths,expires_at?}`；until 需要未來的 RFC 3339 時間。
- `GET /api/v1/grants`：回 `{items:[...]}`，只列自己參與的授權；過期／已撤銷仍可顯示狀態。
- `GET /api/v1/grants/{id}/file?path=…`：依原核准路徑下載附件，拒絕符號連結與任何未核准路徑。
- `DELETE /api/v1/grants/{id}`：擁有者撤銷，重送原撤銷回 204。

授權雙方可讀取 `GET /api/v1/grants/{id}/history`。回傳授權狀態、期限與最近 100 筆已提交的收據摘要，包含操作、成員 ID 和時間，依提交順序顯示；不回檔案路徑或原始稽核內容。逾期以已保存的期限判定，不另外捏造事件。下載授權收據只代表系統允許嘗試開檔，不表示傳輸完成或接收者已存檔。非授權雙方（含管理員）回 `not_found`。

### 管理員存取
- `AdminQuery`：檢查呼叫者有 `admin.read` → 寫稽核 → 建立或沿用 admin_query 房間 → 經 `AdminRunner.RunAdmin` 以唯讀模式執行被查者的 bot。之後的每個問題與每次檔案瀏覽也寫稽核。
- `AdminBrowse`、`AdminDownload`、`AdminQuery` 每次都寫稽核，`target_user_id` 是被查者。
- 被查者在「我 → 存取紀錄」即時看到誰、何時、查了什麼；可以選擇也收到推播。

## 擴充點
- 之後的跨人群組房間：在這裡加入「共同房間」的可見度規則。
- 更細的授權範圍（例如只限某個 bot）：在 grants 加欄位。

## 驗收重點
- **外洩測試集**：模擬 bot 用各種路徑（問答、檔案工具、路徑穿越、符號連結、記憶、log）讀取他人私人內容，全部被導向「需要同意」或被系統帳號權限擋下。
- 每種跨人動作都有稽核紀錄。
- 授權到期與撤銷立即生效。

### Run 等待結果的補查
`LookupRunResolution` 依請求者、請求 ID、來源 run 三者精確比對，只讀取結果。未發布的核准仍回待處理；已發布才回不含路徑或檔案內容的交付 ID，實際取檔仍走既有授權。到期可從期限推得，不會因讀取而更新狀態或新增收據。

由 Orchestrator 先以擁有者、run、目前 attempt 與等待代次持久化等待意圖，為每代保留一個固定的 `client_id`，再以 run 擁有者為請求者建立 Sharing 請求。重啟時沿用「請求者 + `client_id`」重送相同規格；Sharing 的請求指紋包含來源 run，規格不符即回衝突。依請求者、來源 run 與該鍵核對後，Orchestrator 只綁定一次確切請求 ID。事件只提示補查，啟動與週期補查走同一路徑。取得可用結果時，Orchestrator 重查目前 attempt、代次和取消狀態，在同一交易內消費結果並排入同一 run 的下一步；若排程需跨程序，則同一交易寫入可重放的排程意圖，以等待代次去重，成功入列後才確認交付。Sharing 仍只擁有請求與交付；來源 run 關聯本身不代表續跑許可。

| 驗收情境 | 預期結果 |
|---|---|
| 寫入意圖後、建立請求前重啟 | 沿用原鍵建立一次請求。 |
| Sharing 提交後、綁定請求 ID 前重啟 | 以原鍵與相同規格找回原請求；更換來源 run 或規格回衝突。 |
| 核准未發布、事件遺失或重送 | 未發布繼續等待；發布後由補查取得結果，同一代只安排一次。 |
| 消費與入列之間，或入列後確認之前重啟 | 交易一併回滾或重放同一排程意圖，不遺漏也不重複。 |
| 取消先提交，或回報屬於舊 attempt／代次 | 不為該結果排入下一步。 |
