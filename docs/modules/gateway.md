# gateway

> 層：L3 邊界層 ｜ 套件：`server/internal/edge/gateway`
> 匯入：全部 L2 模組（只呼叫公開介面）、L1 ｜ 對外：M1 是 loopback listener（由 Tailscale Serve 轉 HTTPS），完整平台再加 tsnet 的 443

## M1 的實作

把手機 Web UI、REST 和 HTTP 串流放同一個 HTTPS origin。主機 Tailscale Serve 將私網 HTTPS 轉到 alcad 的 loopback listener；gateway 依 Identity 的瀏覽器裝置 session 認人、依領域用例授權，和 Tailscale 節點與 HTTP 代理標頭分開。先由記憶體通知 `refresh`／`run.delta`，查詢結果以 Messaging、Orchestrator、Sharing 所保存的資料為準；重連順序、撤銷與下載見 [M1 Client API](../contracts/client-api.md#m1-的手機-web-契約)。以下是需要跨裝置重播、推播或其他客戶端時的完整版本；那些都是新增路由與傳輸，不改 M1 的路由與認證。

## 職責
客戶端（Web UI、Mac App）的唯一入口：在 tailnet 上提供 HTTPS 與 WebSocket，驗證裝置，把 REST 請求翻譯成領域層的用例呼叫，把事件即時推給客戶端，並提供 Web UI 的靜態檔案。

## 擁有的資料
```
event_log(user_id, ev_seq, ts, type, payload_json)      -- 客戶端補齊用，保留 7 天
```

## 提供的端點
- `GET /`：Web UI（PWA）靜態檔，含 Service Worker 與 manifest。
- `/api/v1/...`：REST，資源清單見 [contracts/client-api.md](../contracts/client-api.md)。
- `GET /api/v1/stream`：M1 是同源 cookie 認證的 HTTP 串流（NDJSON，前端用 `fetch` 讀）；之後加上 WebSocket 與事件重播。
- `GET /api/v1/handoff/{id}/stream`：登入接手畫面的 WebSocket（轉給 browser）。

## 事件
- 訂閱：[contracts/events.md](../contracts/events.md#m1-啟用的事件) 的 M1 配對（identity、bots、messaging、orchestrator、files、sharing、credentials、governance、audit 發出的事件），依 `user_ids` 轉成客戶端事件。清單以該表為準，這裡不另列，且不把 M4／M5 的訂閱者算進 M1。
- 發出：—

## 實作的介面
- `notify.Presence`：回報哪些裝置在線、是否在前景。
- `notify.Channel`（stream）：把通知推進該使用者的串流。

## 運作方式

### 網路
- M1：監聽 127.0.0.1 的 gateway，由伺服器主機上的 Tailscale Serve 轉成 tailnet HTTPS，與 Web UI／API／NDJSON 串流同源 Cookie；不用 `tsnet`、node binding、Bearer 或 WebSocket。本機的 MCP 與模型代理是完整平台的邊界層，M1 不啟用。
- 完整平台再加入 `tsnet` 加入 tailnet（主機名 `alca`、Tailscale 自動簽發憑證）與 WebSocket／事件重播；那些都是新增路由與傳輸，不改 M1 的路由與認證。

### 驗證
每個請求：
1. 讀裝置 session cookie（同源瀏覽器；M1 只有這種）或 `Authorization: Bearer <裝置 token>`（後續的原生或其他客戶端，瀏覽器不用）；
2. 用 tsnet `WhoIs` 取得來源節點；
3. 呼叫 Identity 驗證裝置，取得 `Principal`；僅在網路層的節點有可驗證來源時才另用該資訊。
4. 檢查路由宣告的能力。

配對端點（`POST /api/v1/pair`）不需要 token，以配對碼驗證，並依來源 IP 限流。

### 請求處理
- 每個路由做三件事：解析輸入 → 呼叫一個領域用例 → 轉成回應格式。業務判斷都在領域層。
- 錯誤依 [ARCHITECTURE §6.8](../ARCHITECTURE.md#68-錯誤模型) 轉成 HTTP 狀態碼與訊息 key。
- 上傳單檔 ≤ 100MB，串流寫入 files。

### 即時串流
- 連線時客戶端送 `hello{last_ev_seq}`；gateway 從 event_log 補發後切換到即時模式。超過保留期限時回 `resync_required`，客戶端改走全量同步。
- 領域事件 → 依 `user_ids` 分流 → 寫入 event_log（每位使用者的 `ev_seq` 遞增）→ 推送。
- `run.event` 的文字片段在記憶體中每 50ms 合併一次再推送；這類片段不寫入 event_log（最終文字會以 `message.created` 寫入）。
- 心跳 30 秒；客戶端回報前景／背景，用來實作 `Presence`。

### 限流
- 每台裝置每秒 20 個請求、每秒 5 則訊息；超過回 429。

## 擴充點
- 新的 REST 資源：在 client-api 契約定義 → 在擁有它的領域模組寫用例 → 在 gateway 加路由。
- 之後若要開放 Tailscale Funnel 接收外部 webhook，作為另一個獨立的監聽器加在這裡。

## 驗收重點
- 送出訊息到收到確認 ≤ 100ms（tailnet 內）。
- 重連補齊 ≤ 1 秒。
- 路由表中每條路由都宣告了需要的能力，CI 檢查。
