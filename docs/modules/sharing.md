# sharing

> 層：L2 ｜ 層次：4 ｜ 套件：`server/internal/domain/sharing`
> 匯入：identity、files、bots、governance ｜ 被誰使用：gateway、mcp；實作 files 的 `Authorizer`

## 職責
處理所有「跨人」的事：團隊可見內容、問別人的主 bot（訪客問答）、檔案存取請求、授權、管理員存取。每一次跨人行為都寫入稽核。

## 試點：請求、交付和稽核收據

M1P 先做「A 請求 → B 選擇並上傳要提供的檔案 → A 下載並回到自己的工作」。具體使用步驟見 [雙人試點](../LEAN-PILOT.md#3-雙人試點人請人批人下載)。Sharing 擁有 `access_requests`、每次核准的一個 `delivery`（內容、雜湊、顯示檔名、接收者、request_id）與追加式 `access_receipts`。建立請求帶 `client_id`，核准帶決定鍵；同一待決請求的核准、拒絕、逾期與撤回以條件更新競爭，提交後才發通知。核准在 Sharing 自己的交易寫請求狀態、檔案位元組與雜湊、交付 ID 與收據，不呼叫 files 或 audit，所以不違反「交易不跨模組」；重送只找回原投遞。核准後自動叫 bot 續跑不在試點範圍（[理由](../LEAN-PILOT.md#3-雙人試點人請人批人下載)）。

下載用 `delivery_id`，由 Sharing 重新確認是原請求者，先記授權下載收據再回傳附件。來源 run 先在 requester 所屬房間授權，回給對方的請求不附該房間或 run 資料。統一 Audit 功能加入時按收據 ID 補讀去重，既有交付在資料庫提交時就已有稽核證據。以下是增加授權型態、平台檔案庫與 bot 交接後的完整介面。

## 擁有的資料
```
access_requests(id, requester_user_id, requester_bot_id, owner_user_id, description, paths_json,
                reason, state[pending|approved|denied|expired], decided_at, grant_id)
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

// 管理員
AdminQuery(ctx, admin Principal, targetUserID, question string) (RunID, error)
AdminBrowse(ctx, admin Principal, targetUserID, path) ([]FileEntry, error)
AdminDownload(ctx, admin Principal, targetUserID, path) (io.ReadCloser, error)

// 實作 files.Authorizer
CanRead(ctx, p Principal, ownerID, path) (bool, Reason)
```

## 事件
- 發出：`access.requested`、`access.resolved`、`grant.revoked`、`guest.answered`
- 訂閱：—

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
