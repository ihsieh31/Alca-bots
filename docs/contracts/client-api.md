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

| 路由 | M1 的請求與回應 |
|---|---|
| `GET /me`、`GET /rooms` | `GET /me` 固定回 `{user,policy,min_client_version:"m1"}`；`GET /rooms` 回 `{items:[Room]}`，只含本人房間，`Workspace.Root` 不出現在任何回應。 |
| `GET /rooms/{id}/messages`、`GET /runs?room_id=…` | 返回可見訊息的固定 ID/seq、run 的狀態／目前嘗試及已提交的最終訊息 ID。可用最近一頁與活動 run，舊資料另讀。 |
| `POST /rooms` | `{client_id,title,workspace_version?}`；建立自己的 dm／主 bot 房間，回單一 `Room`。`workspace_version` 省略時用目前可見的空工作區版本。 |
| `POST /rooms/{id}/messages` | `{client_id, text, workspace_version?}`；未指定時採當下房間登記的版本，並和訊息一起保存。提交後回 `{id, seq}`，重送同內容（比對原請求的 text 與可選 workspace_version）回同一筆；新內容重用請求鍵回 `409 conflict`。前端保留該 ID 直到確定送達；最終回覆以訊息 ID 合併。 |
| `POST /runs/{id}/cancel`、`POST /runs/{id}/resume` | cancel 回更新的 `Run`（queued 直接終態；已啟動先顯示 `cancel_requested`，worker 收完程序後為 `cancelled`）。resume 的 body 是 `ResumeIntent`：`{client_id,expected_attempt_id,allow_fresh_attempt?}`，回單一 `Run`。同 `client_id`＋`expected_attempt_id` 重送回原 attempt；key 相同但期望 attempt 不同回 `409 conflict`。沒有可驗證 checkpoint 時回 `409 resume_confirmation_required`，Error.detail 只放 stable 的 `reason`；人同意後以 `allow_fresh_attempt:true` 用原 Snapshot 開新 attempt，不能再重新 Build。 |
| `GET /stream` | 第一版即時通道：前端用同源 `fetch` 讀這條串流（不是 WebSocket），以 cookie 認證；`Content-Type: application/x-ndjson`，停用快取。逐行 JSON：`ready`、`refresh`（資源類別）、`run.delta`（run、attempt、片段序號、文字）及心跳。先完成訂閱才送 `ready`；失效時關閉串流。 |
| `GET /access-requests`、`POST /access-requests` | `GET` 回 `{items:[AccessRequest]}`，只列與目前身份相關的請求；對 requester 保留 `source_run_id` 與 `delivery`，對 owner 的投影移除 `source_run_id`。建立（`POST`）帶 `RequestSpec`：`{client_id,owner_user_id,description,reason,source_run_id?,paths}`，回單一 `AccessRequest`。來源 run 只在請求者的畫面用來返回工作。 |
| `POST /access-requests/{id}/decide`、`POST /access-requests/{id}/cancel` | 本人作決定，核准帶固定決定鍵與從自己檔案選定的路徑（要給的檔不在主機上時，先用 `PUT /files` 放進自己的檔案）；請求者可撤回待決項。回應原本或新提交的終態，內容不同的核准重送回 `409 conflict`。 |
| `GET /deliveries/{id}?name=<manifest中的顯示名>` | Sharing 重新驗證 session 對應的請求者與交付 ID，追加授權下載收據，再由 files 讀檔並比對 `Delivery.files[].name` 與 sha256 後回檔；一次只回一個檔案，多檔依 manifest 逐一下載。以附件下載回應、停用共用快取，不揭露主机路徑。 |
| `GET /devices`、`DELETE /devices/{id}` | 列出、撤銷自己的裝置。 |
| `POST /credentials/login`、`POST /credentials/login/{session}/complete` | 訂閱登入：由該成員的 worker 執行登入指令，回授權網址；貼回代碼後完成並存入 vault。 |
| `GET /admin/users`、`POST /admin/users`、`PATCH /admin/users/{id}`、`POST /admin/users/{id}/invite` | 擁有者或管理員管理成員：建立（helper 佈建 OS 帳號）、改角色、停用、發開通碼。建立帶 `client_id` 去重。 |
| `GET /files`、`PUT /files` | `GET /files?path=<logical>` 回 `{items:[FileEntry]}`。`PUT /files?path=<logical>` 的 body 是 `application/octet-stream`、單檔 ≤ 100MB；上傳到 `workspace/` 時在同一請求完成 `FreezeWorkspace`，回單一 `FileEntry`（含不可變的 `workspace_version`），library 可修改。不可上傳 `inbox/` 或 `.alca/`，不接受 client 的主機絕對路徑。 |
| `GET /admin/policies` | `GET /admin/policies?scope=org` 或 `?scope=user&user_id=…`；只回該 scope 的 `Effective` 結果（`Policy`），PUT 一個 scope 只呼叫一個 Set 用例。 |

**重連**：串流斷線就重新 `fetch` 一次 `/stream`（指數退避），先收 `ready` 再讀訊息、run 及適用的收件匣。快照請求飛行中收到 `refresh` 就再讀一次，維持單一進行中的刷新以避免舊回應蓋掉新狀態。喚醒或串流片段丟失時，頁面回前景和定期刷新照樣讀到最終狀態；缺片段就停止拼接該段臨時預覽，以持久的最終訊息取代。登出與撤銷後清掉客戶端的舊資料。

## REST 資源

| 資源 | 方法 | 說明 | 需要的能力 | 用例所在模組 |
|---|---|---|---|---|
| `/pair` | POST | 用配對碼配對，手機 Web 設定裝置 session；其他客戶端使用自己的裝置 token | — | identity |
| `/me` | GET | 我的資料、角色、有效政策摘要 | 任一 | identity、governance |
| `/devices` | GET, DELETE `/{id}` | 我的裝置、撤銷 | 任一 | identity |
| `/devices/pair-code` | POST | 產生新增裝置用的配對碼 | 任一 | identity |
| `/bots` | GET, POST, PATCH `/{id}`, DELETE `/{id}` | 我的 bots | `bot.manage` | bots |
| `/bots/{id}/persona` | GET, PUT | persona | `bot.manage` | bots |
| `/rooms` | GET, POST | 房間列表（含未讀）、建立 | `room.read` | messaging |
| `/rooms/{id}/messages` | GET（`before`、`limit`）、POST | 歷史、送出（帶 `client_id`） | `room.read` / `room.post` | messaging |
| `/rooms/{id}/read` | POST | 標記已讀 | `room.read` | messaging |
| `/search` | GET | 全文搜尋 | `room.read` | messaging |
| `/runs` | GET | 執行列表 | `room.read` | orchestrator |
| `/runs/{id}/cancel`、`/resume`、`/redirect` | POST | 取消、續跑、打斷並改方向 | `room.post` | orchestrator |
| `/tasks` | GET | 任務 | `room.read` | orchestrator |
| `/approvals` | GET；POST `/{id}/decide` | 待核准、核准或拒絕（可「記住」） | `approval.decide` | policy |
| `/rules` | GET, POST, DELETE `/{id}` | 我的規則 | `approval.decide` | policy |
| `/files` | GET（`path`）、PUT（上傳）、GET `/download` | 我的檔案 | 任一 | files |
| `/files/visibility` | POST | 移入或移出 `library/team/` | `visibility.set` | files |
| `/team` | GET | 成員與主 bot 列表 | 任一 | identity、bots |
| `/team/{user}/files` | GET | 對方的團隊可見檔案 | `team.ask` | sharing |
| `/team/{user}/ask` | POST | 問對方的主 bot | `team.ask` | sharing |
| `/access-requests` | GET, POST；POST `/{id}/decide` | 存取請求、做決定 | `files.request` / `grant.decide` | sharing |
| `/grants` | GET；DELETE `/{id}` | 授權、撤銷 | `grant.decide` | sharing |
| `/audit` | GET | 與我相關的稽核紀錄 | 任一 | audit |
| `/credentials` | GET, POST, DELETE `/{id}` | 我的憑證 | `credential.manage` | credentials |
| `/credentials/login` | POST；POST `/{session}/complete` | 訂閱登入流程 | `credential.manage` | credentials |
| `/connectors` | GET, PUT, DELETE | Composio 連線 | `credential.manage` | connectors |
| `/schedules` | GET, POST, PATCH, DELETE | 排程 | `bot.manage` | scheduler |
| `/browser/setup` | POST | 開啟自己的瀏覽器實例以預先登入 | `browser.use` | browser |
| `/handoffs/{id}` | GET；POST `/finish` | 登入接手 | `browser.use` | browser |
| `/usage` | GET | 我的用量 | 任一 | governance |
| `/push/subscribe` | POST, DELETE | Web Push 訂閱 | 任一 | notify |
| `/notifications/prefs` | GET, PUT | 通知設定 | 任一 | notify |
| `/admin/users` | GET, POST, PATCH `/{id}` | 成員、角色、停用 | `admin.manage`（任命管理員需 `admin.roles`） | identity |
| `/admin/users/{id}/invite` | POST | 產生邀請碼 | `admin.manage` | identity |
| `/admin/policies` | GET, PUT（org 或 user） | 政策 | `admin.manage` | governance |
| `/admin/rules` | GET, POST, DELETE | 團隊風險規則 | `admin.manage` | policy |
| `/admin/credentials` | GET, POST, DELETE | 團隊 API key | `admin.manage` | credentials |
| `/admin/prices` | GET, PUT | 價格表 | `admin.manage` | governance |
| `/admin/usage` | GET | 用量報表 | `admin.manage` | governance |
| `/admin/audit` | GET | 全部稽核 | `admin.read` | audit |
| `/admin/users/{id}/files` | GET | 瀏覽任何人的檔案（留稽核） | `admin.read` | sharing |
| `/admin/users/{id}/query` | POST | 管理員查詢（開 admin_query 房間） | `admin.read` | sharing |
| `/admin/connectors/tools` | GET, PATCH | 工具讀寫分類 | `admin.manage` | connectors |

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
