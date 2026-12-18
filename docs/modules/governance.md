# governance

> 層：L2 ｜ 層次：1 ｜ 套件：`server/internal/domain/governance`
> 匯入：L1 ｜ 被誰使用：engine、policy、orchestrator、sandbox、browser、sharing、contextpack、llmproxy、gateway

## 職責
團隊與個人的政策（能用哪些憑證來源與模型、功能開關、併發與配額）、預算、用量紀錄與報表。管理員在這裡控管每個人。

M1 就有政策的資料形狀（團隊層與個人層、`Effective` 合併）與其中的 `allowed_sources`、`max_concurrent_runs`、`run_limits`，以及 `RecordUsage`。預算、價格表與報表在 M3 加，是新資料表與新用例，不改 M1 的政策表與 `Effective` 的語意。

## 擁有的資料
```
policies(scope[org|user], user_id, json, updated_by, updated_at)
usage(day, user_id, bot_id, credential_source, model, purpose[normal|guest|admin_query],
      tokens_in, tokens_out, cost_usd, runs, run_seconds)
prices(provider, model, input_per_mtok, output_per_mtok, cached_per_mtok, updated_at)
```

## 提供的操作
```go
Effective(ctx, userID) (Policy, error)                 // 團隊預設 + 個人覆寫合併後的結果
SetOrg / SetUser(ctx, admin Principal, patch) error
CheckBudget(ctx, userID, estimate Cost) (BudgetState, error)   // ok | warn | blocked
RecordUsage(ctx, UsageRecord) error
Report(ctx, admin Principal, filter) (Report, error)
MyUsage(ctx, p Principal, period) (Report, error)
Prices: List / Set
```

## 事件
- M1 發出：`policy.changed`（orchestrator、gateway）；M1 訂閱：無。完整平台保留發出 `budget.threshold`（80% 與 100%，M3），見 [contracts/events.md](../contracts/events.md#m1-啟用的事件)。

## 運作方式

### 政策內容
```json
{
  "allowed_sources": ["own_claude_sub", "own_chatgpt_sub", "own_api", "org_api"],
  "allowed_models": ["claude-*", "gpt-*"],
  "monthly_budget_usd": 50,
  "chain_budget_usd": 2,
  "max_concurrent_runs": 2,
  "daily_subscription_run_hours": null,
  "features": { "sandbox": true, "browser": true, "composio": true, "guest_qa": true },
  "guest_qa_daily_quota": 20,
  "run_limits": { "max_minutes": 30, "max_tool_calls": 200 },
  "loop_guard": { "max_hops": 8, "max_runs": 20, "max_ping_pong": 3 },
  "delegation": { "max_depth": 2 },
  "retention": { "run_logs_days": 30 }
}
```
- 團隊層級（`scope=org`）是預設；個人層級只存要覆寫的欄位。`Effective` 合併兩者。
- 全域上限（同時執行 6 個、同時瀏覽器實例 3 個）放在 `alca.toml`，屬於主機容量設定。
- 其他模組用到的上限數值（併發、迴圈防護、分派深度、單次執行上限）都以這裡的團隊政策為預設，使用它的模組不寫死數字。

### 預算
- 只計算 API 模式的花費（經 llmproxy 的呼叫）。
- `CheckBudget` 可供 UI 判斷水位；付費請求的准入由持久 ledger 在同一筆交易檢查本期已結算＋未結算保留額，並以（使用者、UTC 月份、請求 ID）保留上界，再由 llmproxy 轉發。預算金額以整數百萬分之一美元計，不用浮點數。
- 回應時依原請求 ID 記實際費用並釋放保留額；重送相同結算不再次扣款。不收費且可確認的取消才以零結算；上游結果不明先保留額度並等待對帳。上游實際超過報價仍記實際值，再阻擋後續超額請求。
- `BudgetLedger` 使用 SQLite 獨立 migration，M3 組裝時才啟用。正式轉發前接上授權、定價與上游結果對帳；每次重試沿用原月份與請求 ID。水位：
  - < 80%：ok；
  - 80%–100%：warn（第一次跨過時發 `budget.threshold`）；
  - ≥ 100%：blocked。
- 訂閱模式記錄執行次數與執行時間；管理員可以用 `daily_subscription_run_hours` 設上限。
- 費用 = tokens × `prices` 表的單價；價格表由管理員在 UI 維護。

### 月份報表與對帳
- M3 組裝透過既有的 Web session、同源檢查和權限 middleware 註冊 `GET /api/v1/admin/budgets/{user}/{month}`，回傳該成員當月的保留額和已結算額（整數微美元）。只有具 `admin.manage` 的登入擁有者可用；管理員與成員不能查詢或對帳。
- 相同權限可用 `GET /api/v1/admin/budgets/{user}/{month}/reservations?after=<request_id>` 檢視未結算保留額。清單依請求 ID 遞增，每頁最多 50 筆，下一頁沿用 `next_after`；只回傳 ID、報價微美元與 `held` 狀態，不包含提示、憑證或帳單內容。這是可隨結算變動的清單，不是快照；保留中也可能仍有上游作業，不代表可以結算。
- 核對供應商帳單、確認請求不再執行後，提交 `POST /api/v1/admin/budgets/{user}/{month}/reservations/{id}/reconcile`。明填 `actual_micros` 與證據種類 `provider_statement` 或 `confirmed_not_charged`（後者限零元）；待確認的請求保留原額度。管理入口不會重送或接觸供應商。
- 結算和包含操作者、對象、原請求 ID、帳期與證據種類的 `budget.reconciled` 收據同一交易。相同操作者重試傳回原收據；與先行結算衝突則保留原結果。收據沿用 governance 的稽核來源。
- 可在本機設定檔以 `budget_admin_preview = true` 單獨啟用持久報表及對帳端點；預設關閉，未開啟的資料庫不會建立預算表。關閉預覽會移除路由，不會刪除已存在的對帳資料。預覽不接代理、不送出任何付費請求。正式開通前，把結果待核對的工作清單、可核對的供應商識別和操作審查流程接上。

### 用量
- `RecordUsage` 由 llmproxy（API）與 orchestrator（執行次數、時間、訂閱模式）呼叫，以「日 × 使用者 × bot × 來源 × 模型 × 用途」累加。

## 擴充點
- 新的政策欄位：加進 JSON 結構與 UI 表單，在使用它的模組讀 `Effective`。
- 部門或小組層級：在 scope 加一層。

## 驗收重點
- 合併規則有測試（個人覆寫只影響指定欄位）。
- 預算跨越 80% 與 100% 時各只通知一次。
- 政策更新立即生效，不需重啟。

#### 離線定價表
`PriceMigrations` 隨 `budget_admin_preview = true` 建表；預設不建立，停用預覽不刪已儲存的價格。登入擁有者須具既有預算管理權限，才可透過領域操作更新或查詢明確的 provider／model 價格。每百萬 token 各設一個整數微美元費率；未列價格會回錯誤。輸入、輸出、快取 token 分開計數（快取不重算入一般輸入），合計後向上取整至一微美元。正式 quote 應固定一次請求使用的價目與供應商 token 定義；目前定價表與計算函式尚未接入代理、報價、對帳或 Web 寫入。
