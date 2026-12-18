# orchestrator

> 層：L2 ｜ 層次：6 ｜ 套件：`server/internal/domain/orchestrator`
> 匯入：identity、bots、messaging、contextpack、engine、governance ｜ 被誰使用：gateway、mcp；實作 sharing 的 `GuestRunner` 與 `AdminRunner`（組裝層轉接）

## 職責
把各種觸發變成「執行」（run）：排隊與併發控制、建立執行並交給 engine、把引擎事件寫回房間、管理分派任務的狀態、計算鏈的次數與花費並在超過上限時暫停、在等待結束後續跑。

orchestrator 只做**排程與串接**：它擁有 run、觸發游標、嘗試、等待收據與後續 tasks／chains 的狀態，把每一步交給擁有那份業務的模組，自己不決定「誰可以做什麼」。

## 職責邊界
所有流程都經過 orchestrator，所以它最容易變成什麼都管的中心。邊界用下面兩張表維持：

**orchestrator 自己做的事**

| 事情 | 依據的資料 |
|---|---|
| 排隊、併發上限、每人輪流取出、同一個 (bot, room) 依序執行 | runs 表；上限數值來自 `governance.Effective` |
| 建立、啟動、續跑、取消、中斷執行 | runs 表 |
| 分派任務的狀態與深度計數 | tasks 表 |
| 迴圈防護的計數與暫停 | chains 表；上限數值來自 `governance.Effective` |
| 單次執行的時間與工具呼叫次數上限 | runs 表；上限數值來自 `governance.Effective` |
| 把步驟串起來：呼叫下層模組的用例、轉發引擎事件、在房間貼自己的卡片（任務結果、鏈暫停、執行上限） | — |

**交給擁有者的規則**

| 規則 | 擁有的模組 | orchestrator 怎麼用 |
|---|---|---|
| 一則訊息該由哪些 bots 回應（dm、group、@、負責 bot、bot 輸出只觸發它 @ 的 bot） | messaging | 呼叫 `messaging.Responders` |
| 能不能分派給某個 bot（同一個擁有者、未封存、來源 bot 開了 `delegate` 工具群組） | bots | 呼叫 `bots.CheckDelegation` |
| 分派深度、迴圈、執行時間等上限的數值 | governance | 讀 `Effective`；程式裡不寫死數字，預設值放在 governance 的團隊政策 |
| 預算是否用完 | governance（由 llmproxy 在轉發時呼叫 `CheckBudget`） | 只把執行次數與時間交給 `RecordUsage` |
| 訪客問答能不能問、看得到什麼、配額 | sharing | sharing 檢查完才經 `GuestRunner` 交來；orchestrator 照收到的規格執行 |
| 管理員查詢的能力檢查、稽核、被查者可見 | sharing | sharing 的 `AdminQuery` 檢查並寫稽核後，經 `AdminRunner` 交來 |
| 核准要不要等、等多久、放行券 | policy | 收 `approval.*` 事件後續跑或更新卡片 |
| 核准卡片要顯示什麼（風險等級、摘要） | policy（放進 `approval.requested` 的欄位） | 用事件的 `run_id` 找出房間，原樣交給 `messaging.Post`；卡片格式由 messaging 定義 |
| 任務的工作目錄（git worktree） | contextpack（向 files 取得） | 把任務資訊放進 `contextpack.Build` 的輸入 |
| 每種執行模式的能力 | identity | `IssueRunToken` 帶入模式 |

**加新規則時**：規則放在擁有那份資料或業務的模組，orchestrator 只加一行呼叫。判斷方式：如果這條規則的單元測試得寫在 orchestrator 裡，而且要準備別的模組的資料，它就放錯地方了。

**機械檢查**
- CI 的匯入檢查（`server/tools/archcheck`）依 [ARCHITECTURE §4.2](../ARCHITECTURE.md#42-領域層的層次與匯入) 限制 orchestrator 的直接匯入只能是 identity、bots、messaging、contextpack、engine、governance。要多匯入一個模組，先在 [DECISIONS](../DECISIONS.md) 記一筆理由，再改 §4.2 的表。
- 以 `orchestrator_` 前綴管理上列狀態。資料與游標放自己的交易；其他模組的記錄透過其用例讀寫。
- 單元測試用假的下層實作（假的 governance 回傳不同上限、假的 messaging 回傳不同的回應者），證明 orchestrator 的行為只跟著這些輸入變。

## M1 的狀態與提交順序

M1 在同一筆交易保存 `room_cursor(room_id, last_seq)`、對應的 run 與 `trigger_seq`。run 以 `(trigger_message_id, bot_id)` 唯一。啟動前由 contextpack 組好 Bundle，orchestrator 以 CAS 把完整 Snapshot JSON（bot/persona/USER/TEAM/指令內容，不只版本號）保存到自己的表，之後不可變；只存它的 ID 與新的 `attempt_id`，續跑讀原 Snapshot 不重新 Build。只有目前 attempt 的事件會採納。訊息、最終回覆與狀態恢復由 [DELIVERY §3](../DELIVERY.md#3-每個-run-讀哪份輸入) 定義。續跑以使用者的請求鍵去重；取消意圖提交後由 worker 收尾，與最終回覆按同一 run 序列化。

每個 run 記 `owner_user_id`（觸發者），讀取時只對擁有者可見，別人得到「不存在」。排隊依 governance 的 `max_concurrent_runs` 與每人輪流。M1 的人對人交付全在 Sharing，orchestrator 不參與；請求者拿到檔案後從原房間送出下一則工作，走一般的訊息流程。核准後自動叫 bot 續跑在 M4 以新的等待意圖表加入，見 [DELIVERY §4](../DELIVERY.md#4-成員之間人請人批人下載)。

## 擁有的資料
```
runs(id, owner_user_id, bot_id, room_id, chain_id, task_id, trigger_kind, trigger_ref, trigger_seq, input_snapshot_id,
     mode[normal|guest|admin_query], state, current_attempt_id, engine, credential_source,
     engine_session_id, queued_at, started_at, ended_at, tokens_in, tokens_out, cost_usd, error_code, parked_on)
run_attempts(id, run_id, n, worker_member_id, state, started_at, ended_at)   -- 每次嘗試一列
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
RunGuest(ctx, GuestRunSpec, question string) (Answer, error)       // 組裝層轉接成 sharing.GuestRunner
RunAdmin(ctx, AdminRunSpec, question string) (RunID, error)          // 組裝層轉接成 sharing.AdminRunner
ListRuns(ctx, by Principal, filter) ([]Run, error)
GetRun(ctx, by Principal, runID) (Run, error)                       // 單一 run 投影，別人的 run 回 not_found
ActiveRuns(ctx, by Principal, roomIDs []string) (map[string]RoomActiveRun, error) // 房間投影批次查詢
```

`GuestRunSpec`、`AdminRunSpec` 是 orchestrator 自己的型別（要執行的 bot、房間、工作目錄、模式）。sharing 定義 `GuestRunner`、`AdminRunner` 用自己的 `GuestContext`、`AdminContext`；`cmd/alcad` 的轉接函式把兩邊的型別對應起來，所以 orchestrator 不必匯入 sharing。

`GetRun` 與 `ActiveRuns` 都只回傳 `by.UserID` 拥有的 run；`ActiveRuns` 一次查詢一個呼叫者的一批房間，每個房間最多回一個活動 run（依 `queued_at`、`trigger_seq`、`id` 取最早者），狀態沿用既有 RunState 列舉。

## 事件
- M1 發出：`run.state_changed`、`run.event`；M1 訂閱：`message.created`（喚醒）、`user.disabled`（取消該使用者的 run）、`policy.changed`（重新讀取上限）。
- 完整平台保留：發出 `task.created`、`task.completed`、`chain.halted`；訂閱 `approval.*`、`access.resolved`（M4）、`task.completed`、`schedule.fired`、`browser.handoff_done`。完整欄位與訂閱者見 [contracts/events.md](../contracts/events.md#m1-啟用的事件)。`run.event` 的 `engine_event` 是巢狀 `protocol.AttemptEvent`，外層不加 attempt 欄位。

## 需要注入的介面
- 基礎 run 直接使用已列的下層模組。啟用自動檔案交接時定義窄的 `AccessRequests`：以固定 key 建立／取得請求，以及讀取其終態與交付參照。在 `cmd/alcad` 轉接 Sharing；本模組不直接匯入它或讀其表。

## 運作方式

### 觸發來源
| 觸發 | 來源事件或呼叫 | 執行模式 |
|---|---|---|
| 人類訊息 | `message.created`，作者是人 | normal |
| bot @ bot | `message.created`，作者是 bot 且 `mentions_json` 非空 | normal |
| 分派 | `Delegate` | normal（在 task 房間） |
| 續跑 | `approval.resolved`、`approval.expired`、`access.resolved`、`task.completed`、`browser.handoff_done` | normal |
| 排程 | `schedule.fired` | normal |
| 訪客問答 | `RunGuest`（由 sharing 的 `AskMainBot` 呼叫） | guest |
| 管理員查詢 | `RunAdmin`（由 sharing 的 `AdminQuery` 呼叫） | admin_query |

### 決定誰回應
由 `message.created` 喚醒，從保存的游標讀已提交的訊息，呼叫 `messaging.Responders(roomID, messageID)`，以該訊息與每個回傳的 bot 去重。規則（dm、group、@、負責 bot、bot 輸出只觸發它 @ 的 bot）寫在 [messaging](./messaging.md#誰回應)。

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
- 核准卡片：收到 `approval.requested` 時，用事件的 `run_id` 找出房間，把事件帶的風險等級與摘要交給 `messaging.Post` 貼成卡片；`approval.resolved`、`approval.expired` 時用 `UpdateCard` 更新狀態。卡片要顯示什麼由 policy 決定（它放進事件的欄位），orchestrator 只負責找房間與轉交。
- orchestrator 自己的卡片：任務建立與結果、鏈暫停、單次執行到達上限。

### 迴圈防護
| 規則 | 預設（governance 團隊政策的 `loop_guard`、`chain_budget_usd`） |
|---|---|
| 一條鏈最多跳幾次（bot → bot） | 8 |
| 一條鏈最多幾次執行 | 20 |
| 同兩個 bot 互相觸發 | 3 個來回 |
| 一條鏈的花費（API 模式） | US$2 |

達到上限時：鏈標記 `halted_reason`，貼出系統卡片「已暫停：bots 互相呼叫次數較多」與「繼續」按鈕，通知擁有者。按下繼續會重設該鏈的計數。

### 分派任務
1. `Delegate`：`bots.CheckDelegation(from, to)` 通過、這條任務鏈的深度沒超過 governance 的 `delegation.max_depth`（預設 2）→ 建立 task 與 task 房間（`messaging.CreateRoom`，掛在原房間下）→ 觸發被分派的 bot。
2. 任務帶有程式專案時，把專案與任務 id 放進 `contextpack.Build` 的輸入；contextpack 向 files 取得 `projects/<repo>/.worktrees/<task>` 作為工作目錄。
3. 被分派的 bot 最後一則訊息就是任務結果，可附工作區內的檔案路徑。
4. 發出 `task.completed` → 在原房間貼結果卡片 → 觸發主 bot 續跑（帶入結果）。
5. `WaitTask`（對應 `wait=true`）最多等 5 分鐘，逾時就轉為續跑模式。

### M2 的任務結果與轉交提交
M2 組裝額外載入 `CollaborationMigrations`，Orchestrator 擁有任務批次、子任務、handoff 收據與鏈內執行索引。主 run 以自己的穩定分派鍵，一次提交一組有序的子任務。從子房間啟動的 run 用 task ID 作觸發參照；綁定時核對擁有者、執行 bot、觸發參照。子 run 的終態及已提交的結果訊息與子任務收據一致後，才計入完成；個別失敗、取消和成功都保留。最後一個子任務終結時，在同一交易把整組標成可彙整。用 batch ID 去重接續、結果卡片等效果，提交效果後才確認收據；重啟重讀未確認的批次即可。

群組 bot 最終訊息已提交且其 run 已完成後，排程端從 Messaging 取同房間明確 @ 的活動 bot，把訊息 ID、序號及目的 bot 交給 `QueueHandoffs`。依有效政策在同一交易檢查來源 run 的 fan-out、鏈深度、鏈內總執行數及雙 bot 往返次數，然後一起保存決定和已授權的 queued run；超限留下可重讀的暫停原因，整批不偷偷改成部分派工。接著才推進訊息游標；重啟在此窗口時先重讀同一決定，不另外用普通訊息觸發排入第二次。真正開始執行前，排程端依當時的房間名單及 bot 狀態再次授權。API 花費、人工重設，以及子房間和 UI 接續的整合沿用各自階段的契約。

### 等待與續跑
- 需要等人或等別的 bot 時，工具呼叫立刻回覆「已送出 #id，結果會通知你」，執行轉為 `parked`（記錄 `parked_on`），引擎程序回收。
- 結果到達（對應事件）時，用同一個引擎 session 開新回合，輸入「#id 的結果：…」。
- 核准：policy 先在程序內等 3 分鐘；超過才 parked。核准通過時 policy 會發一次性放行券，bot 重做同一動作時自動放行。

### 單次執行上限
預設最長 30 分鐘、最多 200 次工具呼叫（governance 團隊政策的 `run_limits`）。到達上限時暫停並詢問擁有者要不要繼續。

### 重啟恢復
啟動時從持久資料補查。已提交最終訊息的 run 補標完成；沒有最終訊息的 `starting`、`running`、`waiting_approval` 標成 `interrupted`，不自動重跑。`parked` 檢查它等待的持久狀態，已決定者依等待代次及消費收據推進，尚未決定者保持原狀。M1 的補查、去重及取消窗口以 [DELIVERY](../DELIVERY.md) 為準；後續每新增一種喚醒來源，都需定義相同等級的恢復規則。

## 擴充點
- 新的觸發來源：說明資料擁有者、觸發 ID、重啟時的補查與去重，再在觸發表加一列，接對應的喚醒。
- 主動式主 bot：proactive 模組判斷後呼叫 `Trigger`，觸發種類為 `proactive`。「要不要主動做」的判斷留在 proactive。
- 更精細的排程策略（例如依預算優先）：替換排程器的取出函式。

## 驗收重點
- 迴圈防護每條規則都有測試，包括兩個 bot 互相 @ 的情境；上限數值改由假的 governance 提供時，行為跟著改。
- orchestrator 的測試裡沒有「誰可以做什麼」的案例；那些案例在 messaging、bots、sharing、governance 的測試裡。
- 併發上限與每人輪流在壓力測試下成立。
- parked 的執行在伺服器重啟後仍能被結果喚醒。
- M1 的 [R1–R8](../TESTING.md#m1-必測案例) 在真 SQLite 上以停機點重現。
- 平台額外延遲：熱 ≤ 300ms、冷 ≤ 1.5s（GOALS §8.2）。
