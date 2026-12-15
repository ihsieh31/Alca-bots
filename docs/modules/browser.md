# browser

> 層：L2 ｜ 層次：2 ｜ 套件：`server/internal/domain/browser`
> 匯入：identity、governance ｜ 被誰使用：mcp（服務 shim 的 socket）、gateway（接手畫面）

## 職責
讓每位成員的 bots 透過官方 `ego-browser` skill 使用**自己專屬的 ego lite 實例**：用到才啟動、閒置就關閉、把每次呼叫接到正確的實例，並處理登入接手。

## 擁有的資料
```
browser_instances(user_id, data_dir, state[stopped|starting|running], pid, endpoint, started_at, last_used_at)
handoffs(id, user_id, run_id, tab_id, url, state[pending|active|done|expired], created_at, ended_at)
```
每人的 ego lite 資料目錄：`ALCA_DATA/browser/<name>/`（屬於主控台帳號，0700）。

## 提供的操作
```go
Attach(ctx, p Principal) (Route, error)          // shim 呼叫：確保實例、回傳轉接資訊
Touch(ctx, userID)                                // 每次呼叫更新 last_used_at
Release(ctx, userID) error
StartHandoff(ctx, userID, runID, tabID, url) (HandoffID, error)
OpenHandoffStream(ctx, p Principal, handoffID) (FrameStream, InputSink, error)   // gateway 轉成 WS
FinishHandoff(ctx, p Principal, handoffID) error
OpenSetupSession(ctx, p Principal) (HandoffID, error)    // 使用者預先登入常用網站
Reap(ctx)                                                // 閒置回收
```

## 事件
- 發出：`browser.instance_started`、`browser.instance_stopped`、`browser.handoff_needed`、`browser.handoff_done`
- 訂閱：`user.disabled`（關閉該使用者的實例）

## 需要注入的介面
```go
type ActionGate interface {        // policy 實作；用於送出表單與付款類動作
    Decide(ctx, p Principal, a Action) (Decision, error)
    Wait(ctx, id ApprovalID, max time.Duration) (Outcome, error)
}
```

## 運作方式

### 呼叫路徑
```
bot（alca-<name>）執行 ego-browser
  └─ PATH 上的 ego-browser 是 Alca 的 shim
       └─ unix socket ALCA_DATA/run/browser.sock（群組 alca-users 可連）
            └─ mcp 邊界層：getpeereid 取得 uid，並比對 shim 帶來的 run token（ALCA_RUN_TOKEN）
                 → browser 模組
                 ├─ 該成員的實例沒開 → host.Session.BrowserStart（資料目錄 = browser/<name>/）
                 ├─ 只回傳「該成員實例」的轉接資訊給 shim
                 └─ shim 用這份轉接資訊執行真正的 ego-browser
```
具體的轉接方式（socket、port 或環境變數）依 M0 S1 的實測結果決定，寫回本檔。

### 實例生命週期
| 項目 | 預設 |
|---|---|
| 啟動時機 | 該成員的 bot 第一次呼叫 |
| 閒置關閉 | 10 分鐘沒有呼叫（登入狀態存在資料目錄） |
| 同時開啟上限 | 3（`alca.toml`）；超過時關閉最久沒用的實例，都在使用中就排隊 |
| 冷啟動目標 | ≤ 3 秒 |
| 當掉 | 自動重啟一次；再失敗則回報「瀏覽器暫時無法使用」 |

### 安裝
ego lite 是閉源的免費程式。Server App 在安裝時下載官方安裝檔、安裝、鎖定版本（記在 `version.json`），並由 Server App 統一升級。

### 動作把關
browser 透過 CDP 觀察頁面上的送出與付款類動作，轉為 `Action{kind: browser.submit | browser.pay}` 交給 `ActionGate`（R3）。

### 登入接手
1. bot 呼叫 ego 的 `task.handOff()` → shim 通知 browser → `StartHandoff` → 發出 `browser.handoff_needed`（notify 推播：「研究員需要你登入 xxx.com」）。
2. 使用者點開 → gateway 開一條 WS → `OpenHandoffStream`：
   - alca-sessiond 用 CDP `Page.startScreencast` 串流該分頁（5–10fps JPEG）；
   - 使用者的點擊與鍵盤用 `Input.dispatch*` 送回。
3. 使用者按「交還給 bot」→ `FinishHandoff` → 發出 `browser.handoff_done` → orchestrator 續跑。
4. 只串流單一分頁。管理員另有 macOS 螢幕共享作為維護用的備援。

### S1 驗證結果的處理
M0 S1 驗證以下各點，結果寫回本檔：多實例與資料目錄、指定連線目標、bot 的 JS 執行位置、單一分頁 screencast、每實例記憶體與冷啟動。若多人各自帶登入的瀏覽無法成立，依 [SPIKES.md](../SPIKES.md#s1) 的退路調整，並寫一份 ADR。

### Linux
無頭 Chromium，每人一個 `--user-data-dir`，由 alca-sessiond 的 Linux 版管理；提供介面相近的替代 skill；接手同樣用 CDP screencast。

## 擴充點
- 瀏覽紀錄與截圖保存：存進執行紀錄，方便使用者回看 bot 做了什麼。
- 依 S1 結果，未來可以加入其他瀏覽器驅動。

## 驗收重點
- 兩位成員的 bots 同時使用瀏覽器時，各自只看得到自己的登入狀態（S1 的測試腳本轉為常駐測試）。
- 沒有 bot 在用時實例數為 0；閒置 10 分鐘後關閉。
- 接手畫面在手機 PWA 上可用，延遲 ≤ 500ms。
