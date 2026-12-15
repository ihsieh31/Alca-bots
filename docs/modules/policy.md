# policy

> 層：L2 ｜ 層次：3 ｜ 套件：`server/internal/domain/policy`
> 匯入：governance ｜ 被誰使用：engine、mcp、gateway；實作 sandbox 與 browser 的 `ActionGate`

## 職責
對 bot 想做的每個動作給出決策：在主機上放行、轉到沙盒、問擁有者、或拒絕並提供替代做法。管理核准請求的生命週期與一次性放行券。

## 擁有的資料
```
policy_rules(id, scope[org|user], user_id, match_json, decision[allow|sandbox|ask|deny], priority,
             source[default|admin|remembered], created_by, created_at)
approvals(id, run_id, user_id, risk_class, action_kind, fingerprint, summary, detail_json,
          state[pending|approved|denied|expired], decided_by, decided_at, expires_at)
passes(fingerprint, run_chain_id, approval_id, expires_at, used_at)      -- 一次性放行券
```

## 提供的操作
```go
Decide(ctx, p Principal, a Action) (Decision, error)
// Decision{Kind: allow|sandbox|ask|deny, Risk, Reason, Alternative, ApprovalID}

Ask(ctx, p Principal, a Action, summary string) (ApprovalID, error)      // approval.ask 與 R3 共用
Wait(ctx, approvalID, max time.Duration) (Outcome, error)                 // 程序內等待（預設 3 分鐘）
Resolve(ctx, by Principal, approvalID, outcome Outcome, remember bool) error
ListPending(ctx, userID) ([]Approval, error)
Rules: List / Put / Delete（org 層級需 admin.manage）
```

## 事件
- 發出：`approval.requested`、`approval.resolved`、`approval.expired`
- 訂閱：—

## 運作方式

### 風險分級
| 等級 | 例子 | 預設決策 |
|---|---|---|
| **R0 安全** | 讀寫自己的工作區；唯讀指令（ls、cat、grep、git status）；本地 git；在已信任專案內跑既有的建置與測試 | allow（主機上執行） |
| **R1 網路讀取** | 搜尋、抓取網頁、`git clone`、`curl` GET | allow |
| **R2 執行來路不明的程式** | 安裝套件（npm、pip、brew）、執行剛下載或剛 clone 的程式、`curl \| sh`、陌生執行檔、建置陌生專案 | sandbox：回覆「請改用 `sandbox.exec` 執行」 |
| **R3 對外動作** | Composio 寫入（寄信、發文、建 issue）、`git push`、瀏覽器送出表單或付款 | ask：擁有者核准 |
| **R4 系統層級** | 寫入工作區之外、sudo、改系統設定、碰其他使用者的目錄、清除整個瀏覽器 profile | deny：回覆可行的替代做法（例如「需要別人的檔案請用 files.request」） |

**已信任專案**：擁有者在 UI 標記的 `projects/<repo>`。

### 分類器
- `Classifier` 介面：輸入 `Action`，輸出風險等級與理由。依序執行，取最高等級。
- 內建分類器：
  - **shell**：拆解管線與子指令，比對樣式表。判斷不出的指令歸為 R2。
  - **path**：依 [file-layout](../contracts/file-layout.md) 判斷路徑屬於誰。
  - **mcp-tool**：依 connectors 的工具讀寫分類。
  - **browser**：依 browser 回報的動作種類（導覽、讀取、填寫、送出、付款）。
- v1 全部是規則式判斷，速度在毫秒等級。

### 規則
- 決策順序：使用者規則 → 團隊規則 → 預設表。同層以 priority 排序。
- 「核准並記住」會新增一條 `source=remembered` 的使用者規則，擁有者可以在「我 → 規則」查看與刪除。
- governance 的功能開關會影響決策：例如某人的沙盒被關閉時，R2 的決策改為 ask。

### 核准的生命週期
1. `Ask` 建立 approval（pending），計算動作指紋（動作種類 + 正規化參數），發出 `approval.requested`。
2. orchestrator 在房間貼卡片；notify 推播到擁有者的裝置。
3. 呼叫端用 `Wait` 在程序內等最多 3 分鐘；拿到結果就直接繼續。
4. 超過 3 分鐘：呼叫端回覆 bot「已送出 #id」，執行 parked。
5. `Resolve`：
   - 核准 → 產生一次性放行券（綁定指紋與鏈，24 小時有效）；
   - 寫稽核；
   - 發出 `approval.resolved`（orchestrator 續跑、更新卡片）。
6. 30 分鐘沒有回應 → `expired`，bot 收到「擁有者未回應」。

### 放行券
`Decide` 先查放行券：同一條鏈中出現相同指紋的動作時直接 allow，並標記已使用。

## 擴充點
- 新的分類器：實作 `Classifier` 並註冊。
- 之後若要加入模型輔助判斷，可以作為一個額外的分類器，只在規則判為「不確定」時呼叫。

## 驗收重點
- 樣式表有一組至少 200 條指令的測試集，涵蓋每個等級。
- `Decide` 的 p99 ≤ 5ms。
- 核准、拒絕、逾時、放行券、記住規則的流程都有端到端測試。
