# 契約：Client API（Web UI ↔ gateway）

基底：`https://alca.<tailnet>.ts.net/api/v1`
部署：M1 由伺服器主機的 Tailscale Serve 把 tailnet HTTPS 轉到 gateway 的 loopback listener；不要用 `tsnet` 或 node binding。
驗證：M1 的手機網頁只用同源裝置 session cookie（見下節），不用 Bearer：瀏覽器原生的 `WebSocket` 不能自訂 `Authorization` header，而 cookie 對 `fetch` 與日後的 WebSocket 都有效。後續原生或其他客戶端可使用 `Authorization: Bearer <裝置 token>`。
格式：JSON；時間是 RFC 3339；ID 是有前綴的字串（`usr_`、`bot_`、`room_`、`msg_`、`run_`、`task_`、`apr_`、`req_`、`grt_`、`dev_`）。
共用 envelope：List 回 `{items:[...]}`（空結果是 `[]`，不是 `null`）；`GET /me` 回 `{user,policy,min_client_version:"m1"}`；`POST /rooms/{id}/messages` 回 `{id,seq}`；cancel／resume 回單一 `Run`；錯誤回 `{error:Error}`，`Error` 欄位為 `code`、`message_key`、`detail`。下列 DTO 均指 protocol 型別（`server/pkg/protocol/types.go`，T01 建立） 的同名 snake_case JSON，ID 空值省略，私密的 `PairResult.Session` 與 `Workspace.Root` 不序列化。

## 錯誤格式
```json
{ "error": { "code": "budget_exceeded", "message_key": "errors.budget_exceeded", "detail": {} } }
```

## M1 的手機 Web 契約

- **開通**：第一位擁有者由主機管理者經 control socket 的 `bootstrap.create_owner` 建立並取得一次性碼；之後的成員由擁有者或管理員在「成員」頁建立（`POST /admin/users`），再發一次性、限時的開通碼（`POST /admin/users/{id}/invite`）。手機在私有 HTTPS 頁以 `POST /pair` 的 JSON body 送碼。Identity 兌換後只把不透明 session ID 放進 host-only、`Secure`、`HttpOnly`、`SameSite=Strict` 的 cookie；伺服器端關聯裝置 ID 與使用者、到期與撤銷時間。再次輸入同碼無法再建立裝置；丟失裝置由擁有者或管理員撤銷，也可用有效 session 移除自己的裝置。
- **授權**：每次請求從 session 得到 principal，再按房間、run 或交付的擁有者授權。M1 的擁有者與管理員角色只多了管理成員的權限，讀不到別人的房間、run 或檔案（沿用不存在的回應）；有稽核的管理員查詢在 M4 加。寫入動作驗證同源 `Origin`；API 與串流都檢查裝置撤銷。Tailnet 限制可連入網路的裝置，應用身份由 Identity 決定。
- **回應與重試**：有狀態的操作先提交再回應。撤銷、逾期登入回 `401`；不同內容重用請求鍵回 `409 conflict`。無權讀某筆私人資源時沿用不存在的回應。以下路由都相對於 `/api/v1`。

| 方法 | 路徑 | M1 的請求與回應 |
|---|---|---|
| GET | /me | 固定回 `{user,policy,min_client_version:"m1"}`。 |
| GET | /team | 回 `{items:[{id,display_name}]}`，只列 active 成員供取檔請求選擇，不暴露帳號、角色或主機欄位。 |
| GET | /rooms | 回 `{items:[Room]}`，只含本人房間；每筆含 `last_message`（`{id,author_kind,preview,created_at}` 或 null，preview 是純文字前 140 字）、`bot_name`、`active_run`（`{id,status}` 或 null，status 為既有 RunState），以批次查詢取得。`Workspace.Root` 不出現在任何回應。 |
| GET | /rooms/{id}/messages | 返回可見訊息的固定 ID/seq。可用最近一頁，舊資料另讀。 |
| GET | /runs?room_id=… | 返回 run 的狀態／目前嘗試及已提交的最終訊息 ID。可用活動 run，舊資料另讀。 |
| GET | /runs/{id} | 回單一 Run DTO（與列表項目相同），只有該 run 的擁有者可讀；別人的 run 回 `not_found`。 |
| POST | /rooms | `{client_id,title,workspace_version?}`；建立自己的 dm／主 bot 房間，回單一 `Room`。`workspace_version` 省略時用目前可見的空工作區版本。 |
| POST | /rooms/{id}/messages | `{client_id, text, workspace_version?}`；未指定時採當下房間登記的版本，並和訊息一起保存。提交後回 `{id, seq}`，重送同內容（比對原請求的 text 與可選 workspace_version）回同一筆；新內容重用請求鍵回 `409 conflict`。前端保留該 ID 直到確定送達；最終回覆以訊息 ID 合併。 |
| POST | /runs/{id}/cancel | cancel 回更新的 `Run`（queued 直接終態；已啟動先顯示 `cancel_requested`，worker 收完程序後為 `cancelled`）。 |
| POST | /runs/{id}/resume | resume 的 body 是 `ResumeIntent`：`{client_id,expected_attempt_id,allow_fresh_attempt?}`，回單一 `Run`。同 `client_id`＋`expected_attempt_id` 重送回原 attempt；key 相同但期望 attempt 不同回 `409 conflict`。沒有可驗證 checkpoint 時回 `409 resume_confirmation_required`，Error.detail 只放 stable 的 `reason`；人同意後以 `allow_fresh_attempt:true` 用原 Snapshot 開新 attempt，不能再重新 Build。 |
| GET | /stream | 第一版即時通道：前端用同源 `fetch` 讀這條串流（不是 WebSocket），以 cookie 認證；`Content-Type: application/x-ndjson`，停用快取。逐行 JSON：`ready`、`refresh`（資源類別）、`run.delta`（run、attempt、片段序號、文字）及心跳。先完成訂閱才送 `ready`；失效時關閉串流。 |
| GET | /access-requests | 回 `{items:[AccessRequest]}`，只列與目前身份相關的請求；每筆含 `requester_name` 與 `owner_name`（請求雙方的顯示名稱）。對 requester 保留 `source_run_id` 與 `delivery`，對 owner 的投影移除 `source_run_id`。此投影不代表一般成員取得 `/admin/users` 的讀取權限。 |
| POST | /access-requests | 建立（`POST`）帶 `RequestSpec`：`{client_id,owner_user_id,description,reason,source_run_id?,paths}`，回單一 `AccessRequest`。來源 run 只在請求者的畫面用來返回工作。 |
| POST | /access-requests/{id}/decide | 本人作決定，核准帶固定決定鍵與從自己檔案選定的路徑（要給的檔不在主機上時，先用 `PUT /files` 放進自己的檔案）。回應原本或新提交的終態，內容不同的核准重送回 `409 conflict`。 |
| POST | /access-requests/{id}/cancel | 請求者可撤回待決項。首次與重送撤回都回同一個 cancelled；如果核准、拒絕或逾期已勝出，回 `409 conflict`。 |
| GET | /deliveries/{id}?name=<manifest中的顯示名> | Sharing 重新驗證 session 對應的請求者與交付 ID，追加授權下載收據，再由 files 讀檔並比對 `Delivery.files[].name` 與 sha256 後回檔；一次只回一個檔案，多檔依 manifest 逐一下載。以附件下載回應、停用共用快取，不揭露主机路徑。 |
| GET | /devices | 列出自己的裝置。 |
| DELETE | /devices/{id} | 撤銷自己的裝置。 |
| POST | /credentials/login | 由該成員的 worker 執行登入指令，回授權網址。 |
| POST | /credentials/login/{session}/complete | 貼回代碼後完成並存入 vault。 |
| GET | /admin/users | 擁有者或管理員讀取成員清單。 |
| POST | /admin/users | 建立（helper 佈建 OS 帳號），帶 `client_id` 去重。 |
| PATCH | /admin/users/{id} | 改角色、停用。 |
| POST | /admin/users/{id}/invite | 發開通碼。 |
| GET | /files | `GET /files?path=<logical>` 回 `{items:[FileEntry]}`。 |
| PUT | /files | `PUT /files?path=<logical>` 的 body 是 `application/octet-stream`、單檔 ≤ 100MB；上傳到 `workspace/` 時在同一請求完成 `FreezeWorkspace`，回單一 `FileEntry`（含不可變的 `workspace_version`），library 可修改。不可上傳 `inbox/` 或 `.alca/`，不接受 client 的主機絕對路徑。 |
| GET | /admin/policies | `GET /admin/policies?scope=org` 或 `?scope=user&user_id=…`；只回該 scope 的 `Effective` 結果（`Policy`），PUT 一個 scope 只呼叫一個 Set 用例。 |

**重連**：串流斷線就重新 `fetch` 一次 `/stream`（指數退避），先收 `ready` 再讀訊息、run 及適用的收件匣。快照請求飛行中收到 `refresh` 就再讀一次，維持單一進行中的刷新以避免舊回應蓋掉新狀態。喚醒或串流片段丟失時，頁面回前景和定期刷新照樣讀到最終狀態；缺片段就停止拼接該段臨時預覽，以持久的最終訊息取代。登出與撤銷後清掉客戶端的舊資料。

## REST 資源

| 方法 | 路徑 | 說明 | 需要的能力 | 用例所在模組 |
|---|---|---|---|---|
| POST | /pair | 用配對碼配對，手機 Web 設定裝置 session；其他客戶端使用自己的裝置 token | — | identity |
| GET | /me | 我的資料、角色、有效政策摘要 | 任一 | identity、governance |
| GET | /team | 已開通成員的 ID 與顯示名稱 | 任一 active 成員 | identity |
| GET | /devices | 我的裝置 | 任一 | identity |
| DELETE | /devices/{id} | 撤銷我的裝置 | 任一 | identity |
| POST | /devices/pair-code | 產生新增裝置用的配對碼 | 任一 | identity |
| GET | /bots | 我的 bots | `bot.manage` | bots |
| POST | /bots | 我的 bots | `bot.manage` | bots |
| PATCH | /bots/{id} | 我的 bots | `bot.manage` | bots |
| DELETE | /bots/{id} | 我的 bots | `bot.manage` | bots |
| GET | /bots/{id}/persona | persona | `bot.manage` | bots |
| PUT | /bots/{id}/persona | persona | `bot.manage` | bots |
| GET | /rooms | 房間列表（含未讀） | `room.read` | messaging |
| POST | /rooms | 建立房間 | `room.read` | messaging |
| GET | /rooms/{id}/messages | 歷史（`before`、`limit`） | `room.read` / `room.post` | messaging |
| POST | /rooms/{id}/messages | 送出（帶 `client_id`） | `room.read` / `room.post` | messaging |
| POST | /rooms/{id}/read | 標記已讀 | `room.read` | messaging |
| GET | /search | 全文搜尋 | `room.read` | messaging |
| GET | /runs | 執行列表 | `room.read` | orchestrator |
| GET | /runs/{id} | 單一執行（與列表相同 DTO） | `room.read` | orchestrator |
| POST | /runs/{id}/cancel | 取消 | `room.post` | orchestrator |
| POST | /resume | 續跑 | `room.post` | orchestrator |
| POST | /redirect | 打斷並改方向 | `room.post` | orchestrator |
| GET | /tasks | 任務 | `room.read` | orchestrator |
| GET | /approvals | 待核准 | `approval.decide` | policy |
| POST | /approvals | 核准或拒絕（可「記住」） | `approval.decide` | policy |
| GET | /rules | 我的規則 | `approval.decide` | policy |
| POST | /rules | 我的規則 | `approval.decide` | policy |
| DELETE | /rules | 我的規則 | `approval.decide` | policy |
| GET | /files | 我的檔案（`path`） | 任一 | files |
| PUT | /files | 我的檔案（上傳） | 任一 | files |
| GET | /files/download | 我的檔案（下載） | 任一 | files |
| POST | /files/visibility | 移入或移出 `library/team/` | `visibility.set` | files |
| GET | /team | 成員與主 bot 列表 | 任一 | identity、bots |
| GET | /team/{user}/files | 對方的團隊可見檔案 | `team.ask` | sharing |
| POST | /team/{user}/ask | 問對方的主 bot | `team.ask` | sharing |
| GET | /access-requests | 存取請求 | `files.request` / `grant.decide` | sharing |
| POST | /access-requests | 做決定 | `files.request` / `grant.decide` | sharing |
| GET | /grants | 授權 | `grant.decide` | sharing |
| DELETE | /grants | 撤銷 | `grant.decide` | sharing |
| GET | /audit | 與我相關的稽核紀錄 | 任一 | audit |
| GET | /credentials | 我的憑證 | `credential.manage` | credentials |
| POST | /credentials | 我的憑證 | `credential.manage` | credentials |
| DELETE | /credentials | 我的憑證 | `credential.manage` | credentials |
| POST | /credentials/login | 訂閱登入流程 | `credential.manage` | credentials |
| POST | /credentials/login/{session}/complete | 完成訂閱登入 | `credential.manage` | credentials |
| GET | /connectors | Composio 連線 | `credential.manage` | connectors |
| PUT | /connectors | Composio 連線 | `credential.manage` | connectors |
| DELETE | /connectors | Composio 連線 | `credential.manage` | connectors |
| GET | /schedules | 排程 | `bot.manage` | scheduler |
| POST | /schedules | 排程 | `bot.manage` | scheduler |
| PATCH | /schedules | 排程 | `bot.manage` | scheduler |
| DELETE | /schedules | 排程 | `bot.manage` | scheduler |
| POST | /browser/setup | 開啟自己的瀏覽器實例以預先登入 | `browser.use` | browser |
| GET | /handoffs/{id} | 登入接手 | `browser.use` | browser |
| POST | /handoffs/{id} | 登入接手（`finish`） | `browser.use` | browser |
| GET | /usage | 我的用量 | 任一 | governance |
| POST | /push/subscribe | Web Push 訂閱 | 任一 | notify |
| DELETE | /push/subscribe | Web Push 取消訂閱 | 任一 | notify |
| GET | /notifications/prefs | 通知設定 | 任一 | notify |
| PUT | /notifications/prefs | 通知設定 | 任一 | notify |
| GET | /admin/users | 成員、角色、停用 | `admin.manage`（任命管理員需 `admin.roles`） | identity |
| POST | /admin/users | 成員、角色、停用 | `admin.manage`（任命管理員需 `admin.roles`） | identity |
| PATCH | /admin/users | 成員、角色、停用 | `admin.manage`（任命管理員需 `admin.roles`） | identity |
| POST | /admin/users/{id}/invite | 產生邀請碼 | `admin.manage` | identity |
| GET | /admin/policies | 政策 | `admin.manage` | governance |
| PUT | /admin/policies | 政策 | `admin.manage` | governance |
| GET | /admin/rules | 團隊風險規則 | `admin.manage` | policy |
| POST | /admin/rules | 團隊風險規則 | `admin.manage` | policy |
| DELETE | /admin/rules | 團隊風險規則 | `admin.manage` | policy |
| GET | /admin/credentials | 團隊 API key | `admin.manage` | credentials |
| POST | /admin/credentials | 團隊 API key | `admin.manage` | credentials |
| DELETE | /admin/credentials | 團隊 API key | `admin.manage` | credentials |
| GET | /admin/prices | 價格表 | `admin.manage` | governance |
| PUT | /admin/prices | 價格表 | `admin.manage` | governance |
| GET | /admin/usage | 用量報表 | `admin.manage` | governance |
| GET | /admin/audit | 全部稽核 | `admin.read` | audit |
| GET | /admin/users/{id}/files | 瀏覽任何人的檔案（留稽核） | `admin.read` | sharing |
| POST | /admin/users/{id}/query | 管理員查詢（開 admin_query 房間） | `admin.read` | sharing |
| GET | /admin/connectors/tools | 工具讀寫分類 | `admin.manage` | connectors |
| PATCH | /admin/connectors/tools | 工具讀寫分類 | `admin.manage` | connectors |
## 完整平台：即時串流（`GET /stream`，WebSocket）

M1 不實作本節，M5 加入。啟用事件重播後可協商 WebSocket；瀏覽器沿用有效的同源 session cookie，升級時檢查 `Origin`，後續持續檢查撤銷。REST 與第一版 HTTP 串流可各自保持相容。

**客戶端 → 伺服器**
| 訊息 | 說明 |
|---|---|
| `hello{last_ev_seq, client_version}` | 連線後第一則 |
| `presence{foreground: bool, room_id?}` | 前景、背景、正在看的房間 |
| `ping` | 心跳 |

**伺服器 → 客戶端**：每則帶 `ev_seq`（`run.delta` 除外）
| 事件 | 內容 |
|---|---|
| `ready{ev_seq}` | 補齊完成 |
| `resync_required` | 超過保留期限，請全量同步 |
| `message.created` / `message.updated` | 訊息（卡片更新也走這裡） |
| `room.created` / `room.updated` | 房間 |
| `run.state` | 執行狀態改變 |
| `run.delta{run_id, text}` | 合併後的串流文字（每 50ms，無 `ev_seq`） |
| `run.tool{run_id, call}` | 工具呼叫開始與結束 |
| `approval.created` / `approval.resolved` | 核准 |
| `access.created` / `access.resolved` | 存取請求 |
| `task.updated` | 任務 |
| `handoff.needed` | 登入接手 |
| `audit.created` | 與我相關的稽核紀錄 |
| `notification{kind, title, body, target}` | 給前景 App 顯示 |
| `usage.updated` | 用量變化 |

## 客戶端相容
- 伺服器在 `/me` 回傳 `min_client_version`；客戶端版本較舊時顯示更新提示。
- 客戶端忽略不認得的事件與欄位。

## M2 群組 HTTP 預覽

在隔離的測試資料目錄以 `group_preview = true` 啟動 coordinator。原本的同源裝置登入和能力檢查仍適用。

- `GET /api/v1/preview/bots`（`bot.manage`）：回傳本人的活動 bot，格式為 `{items: Bot[]}`。
- `POST /api/v1/preview/bots`（`bot.manage`）：提交 `{name, specialty?}`，回傳建立的專職 `Bot`。
- `POST /api/v1/group-rooms`（`room.post`）：提交 `{client_id, title, workspace_version?, lead_bot_id?, bot_ids}`，回傳 `Room`；類型為 `group`。省略負責 bot 時用主 bot。
- 使用既有房間訊息與 runs 路由送訊息、讀歷史和查執行狀態；bot 最終訊息只會轉交給明確 @ 的活動成員。

這個預覽的測試由真 HTTP handler、真 SQLite、版本快照與具腳本的引擎介面替身構成。預覽已可在支援此路由的伺服器登入後，從「協作」建立專職 bot 和群組並在既有聊天畫面工作。正式 M2 還需接上團隊政策、bot 編輯與分派批次 UI，並完成真機驗收。預覽資料庫有群組時維持相同開關，或用另一個目錄啟動 M1，避免舊排程器誤處理群組。

群組預覽另可提交及讀取人工分派批次：

- `POST /api/v1/group-rooms/{id}/runs/{run}/task-batches`（`task.delegate`）：提交 `{client_id,tasks:[{assignee_bot_id,instruction}]}`，保存有序的待派工收據。
- `GET /api/v1/group-rooms/{id}/task-batches/{batch}`（`room.read`）：讀取本人群組的持久批次。各子任務有獨立房間及 run；全部終結後回傳成功、失敗與取消的彙整。
- `GET /api/v1/group-rooms/{id}/task-batches`（`room.read`）：只有仍為群組成員的建立者可讀，回最近 50 筆依寫入順序由新到舊的 `{items,has_older}`。項目只含批次與上層 run ID、ready／consumed、各狀態數量，不包含指令或子任務資料。M1 不註冊。
