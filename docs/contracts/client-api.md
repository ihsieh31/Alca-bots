# 契約：Client API（Web UI ↔ gateway）

基底：`https://alca.<tailnet>.ts.net/api/v1`
驗證：`Authorization: Bearer <裝置 token>`（配對端點除外）
格式：JSON；時間是 RFC 3339；ID 是有前綴的字串（`usr_`、`bot_`、`room_`、`msg_`、`run_`、`task_`、`apr_`、`req_`、`grt_`、`dev_`）。

## 錯誤格式
```json
{ "error": { "code": "budget_exceeded", "message_key": "errors.budget_exceeded", "detail": {} } }
```

## REST 資源

| 資源 | 方法 | 說明 | 需要的能力 | 用例所在模組 |
|---|---|---|---|---|
| `/pair` | POST | 用配對碼配對，回傳裝置 token | — | identity |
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
| `/admin/users/{id}/query` | POST | 管理員查詢（開 admin_query 房間） | `admin.read` | orchestrator |
| `/admin/connectors/tools` | GET, PATCH | 工具讀寫分類 | `admin.manage` | connectors |

## 即時串流（`GET /stream`，WebSocket）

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
