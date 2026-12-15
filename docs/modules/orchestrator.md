# orchestrator

> 層：L2 ｜ 層次：6 ｜ 套件：`server/internal/domain/orchestrator`
> 匯入：identity、bots、messaging、sharing（`GuestContext` 型別）、contextpack、engine、governance ｜ 被誰使用：gateway、mcp；實作 sharing 的 `GuestRunner`

## 職責
把各種觸發變成「執行」（run）：決定由哪個 bot 回應、排隊與併發控制、建立執行並交給 engine、把引擎事件寫回房間、處理分派任務、防止 bots 互相呼叫失控、在等待結束後續跑。

## 擁有的資料
```
runs(id, bot_id, room_id, chain_id, task_id, trigger_kind, trigger_ref, mode[normal|guest|admin_query],
     state, engine, credential_source, engine_session_id, queued_at, started_at, ended_at,
     tokens_in, tokens_out, cost_usd, error_code, parked_on)
tasks(id, parent_run_id, room_id, assignee_bot_id, title, instructions, files_json, state, depth,
      result_message_id, created_at, completed_at)
chains(id, root_kind[message|schedule|system], root_ref, hops, runs_count, cost_usd, halted_reason)
```

## 提供的操作
```go
Trigger(ctx, TriggerSpec) (RunID, error)             // 內部與 gateway 使用
Cancel(ctx, by Principal, runID) error
Resume(ctx, by Principal, runID) error                // interrupted 的執行一鍵續跑
Redirect(ctx, by Principal, runID, text) error        // 打斷並改方向
Delegate(ctx, from Principal, spec DelegateSpec) (TaskID, error)   // mcp 的 task.delegate
WaitTask(ctx, taskID, timeout) (TaskResult, error)
TaskStatus(ctx, by Principal, taskID) (Task, error)
RunGuest(ctx, GuestContext, question string) (Answer, error)       // 實作 sharing.GuestRunner
RunAdminQuery(ctx, admin Principal, targetBotID, question string) (RunID, error)
ListRuns(ctx, by Principal, filter) ([]Run, error)
```

## 事件
- 發出：`run.state_changed`、`run.event`（串流）、`task.created`、`task.completed`、`chain.halted`
- 訂閱：`message.created`、`approval.requested`、`approval.resolved`、`access.resolved`、`schedule.fired`、`browser.handoff_done`

## 需要注入的介面
- 無。（sharing 透過 `GuestRunner` 呼叫本模組；本模組直接匯入它需要的下層模組。）

## 運作方式

### 觸發來源
| 觸發 | 來源事件或呼叫 | 執行模式 |
|---|---|---|
| 人類訊息 | `message.created`，作者是人 | normal |
| bot @ bot | `message.created`，作者是 bot 且 `mentions_json` 非空 | normal |
| 分派 | `Delegate` | normal（在 task 房間） |
| 續跑 | `approval.resolved`、`access.resolved`、`task.completed`、`browser.handoff_done` | normal |
| 排程 | `schedule.fired` | normal |
| 訪客問答 | `RunGuest` | guest |
| 管理員查詢 | `RunAdminQuery` | admin_query |

### 決定誰回應
- `dm`：房間裡唯一的 bot。
- `group`：`mentions_json` 裡的每個 bot；沒有 @ 時交給 `lead_bot_id`。
- bot 的輸出只觸發它明確 @ 的 bots；沒有 @ 的輸出不觸發任何人。這讓花費與房間裡的 bot 數量無關。

### 建立與執行
1. 建立 run（`queued`），連到 chain（人類訊息開新鏈；bot 觸發沿用來源的鏈並 `hops+1`）。
2. 排程器依併發上限取出：全域上限與每人上限來自 governance；同一個 (bot, room) 依序執行；多人排隊時每人輪流取一個。
3. `starting`：
   - `identity.IssueRunToken` 取得 run token；
   - `contextpack.Build` 產生指令檔與輸入；
   - `engine.Plan` + `engine.Start` 開始執行。
4. `running`：讀取 engine 的正規化事件：
   - 轉發成 `run.event`（gateway 推給客戶端）；
   - `approval.needed` 轉為 `waiting_approval`；
   - 回合結束時用 `messaging.Post` 寫入最終文字與工具摘要，記錄用量。
5. 結束：`completed` / `failed`，發出 `run.state_changed`。

### 卡片
orchestrator 收到 `approval.requested` 時，在對應執行的房間用 `messaging.Post` 貼出核准卡片；`approval.resolved` 時用 `UpdateCard` 更新。任務的建立與完成也用卡片呈現。

### 迴圈防護
| 規則 | 預設（可由 governance 調整） |
|---|---|
| 一條鏈最多跳幾次（bot → bot） | 8 |
| 一條鏈最多幾次執行 | 20 |
| 同兩個 bot 互相觸發 | 3 個來回 |
| 一條鏈的花費（API 模式） | US$2 |

達到上限時：鏈標記 `halted_reason`，貼出系統卡片「已暫停：bots 互相呼叫次數較多」與「繼續」按鈕，通知擁有者。按下繼續會重設該鏈的計數。

### 分派任務
1. `Delegate`：驗證被分派的 bot 屬於同一個擁有者、深度 ≤ 2 → 建立 task 與 task 房間（掛在原房間下）→ 觸發被分派的 bot。
2. 任務帶有程式專案時，請 files 在 `projects/<repo>/.worktrees/<task>` 建立 git worktree 作為工作目錄。
3. 被分派的 bot 最後一則訊息就是任務結果，可附工作區內的檔案路徑。
4. 發出 `task.completed` → 在原房間貼結果卡片 → 觸發主 bot 續跑（帶入結果）。
5. `WaitTask`（對應 `wait=true`）最多等 5 分鐘，逾時就轉為續跑模式。

### 等待與續跑
- 需要等人或等別的 bot 時，工具呼叫立刻回覆「已送出 #id，結果會通知你」，執行轉為 `parked`（記錄 `parked_on`），引擎程序回收。
- 結果到達（對應事件）時，用同一個引擎 session 開新回合，輸入「#id 的結果：…」。
- 核准：policy 先在程序內等 3 分鐘；超過才 parked。核准通過時 policy 會發一次性放行券，bot 重做同一動作時自動放行。

### 單次執行上限
最長 30 分鐘、最多 200 次工具呼叫（governance 可調）。到達上限時暫停並詢問擁有者要不要繼續。

### 重啟恢復
啟動時把 `starting`、`running`、`waiting_approval` 的執行標為 `interrupted`；`parked` 維持原狀，事件到達時照常續跑。

## 擴充點
- 新的觸發來源：在觸發表加一列，發出對應事件即可。
- 主動式主 bot：proactive 模組判斷後呼叫 `Trigger`，觸發種類為 `proactive`。
- 更精細的排程策略（例如依預算優先）：替換排程器的取出函式。

## 驗收重點
- 迴圈防護每條規則都有測試，包括兩個 bot 互相 @ 的情境。
- 併發上限與每人輪流在壓力測試下成立。
- parked 的執行在伺服器重啟後仍能被結果喚醒。
- 平台額外延遲：熱 ≤ 300ms、冷 ≤ 1.5s（GOALS §8.2）。
