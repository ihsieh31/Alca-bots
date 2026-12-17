# policy

> 層：L2 ｜ 層次：3 ｜ 套件：`server/internal/domain/policy`
> 匯入：governance ｜ 被誰使用：engine、mcp、gateway；實作 sandbox 與 browser 的 `ActionGate`

## 職責
對 bot 想做的每個動作給出決策：在主機上放行、轉到沙盒、問擁有者、或拒絕並提供替代做法。管理核准請求的生命週期與一次性放行券。

## 擁有的資料
```
policy_rules(id, scope[org|user], user_id, match_json, decision[allow|sandbox|ask|deny], priority,
             source[default|admin|remembered], created_by, created_at)
policy_approvals(id, user_id, run_id, action_id, kind, fingerprint, summary,
                 state[pending|approved|denied|expired|claimed|completed|unknown],
                 created_at_ms, expires_at_ms, decided_by_device, claim_key)
    -- UNIQUE(user_id, run_id, action_id); claim_key 不對客戶端公開
policy_approval_receipts(seq, receipt_id, approval_id, occurred_at_ms,
                         actor_kind, user_id, action, state)
```

## 提供的操作
```go
Decide(ctx, p Principal, a Action) (Decision, error)
// Decision{Kind: allow|sandbox|ask|deny, Risk, Reason, Alternative, ApprovalID}

Request(ctx, actor Principal, action Action, summary string) (Approval, error)
Get(ctx, actor Principal, approvalID string) (Approval, error)
ListPending(ctx, actor Principal) ([]Approval, error)
Decide(ctx, actor Principal, approvalID, fingerprint string, decision State) (Approval, error)
Claim(ctx, actor Principal, approvalID string, action Action, key string) (ClaimResult, error)
Finish(ctx, actor Principal, approvalID string, action Action, key string, outcome State) (Approval, error)

Receipts(ctx, afterSeq int64, limit int) ([]ReceiptAt, error)  // 僅內部稽核投影
// 組裝層負責將 approval.ask／Wait 接到持久狀態。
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
1. 受信任的協調服務從已授權的 run 取得使用者身分，為單次動作配置穩定的 `action_id`，以動作種類與正規化參數的 SHA-256 取得指紋。用 `Request` 保存可顯示的摘要與指紋；同一個人、run、動作重送時回傳原紀錄，內容不同則回衝突。原始憑證及動作參數留在各自的資料擁有者。
2. 核准畫面向本人顯示摘要並保存當前指紋。使用者明確選擇核准或拒絕，`Decide` 驗證已認證的裝置、`approval.decide`、紀錄擁有者與指紋。核准決定不直接執行動作。待核准時限 30 分鐘；核准後可在 24 小時內認領，逾時由查詢或下一次狀態操作落為 `expired`。
3. 等待可以在即時畫面或停放後續跑；兩條路都從持久狀態讀取結果，再由受信任的執行端以相同人、run、動作 ID 和指紋呼叫 `Claim`。只有首次交易提交的 `First=true` 可開始執行。相同認領鍵重查只回狀態，另一個鍵不能接手；拒絕、逾時及等待中的紀錄都無法認領。
4. 收到可確認的執行結果後，使用相同認領鍵記錄 `completed`。認領後失聯或效果無法證實時，保留不可重送的紀錄，在擁有者可見的恢復流程記為 `unknown`（待核對），由人核對後再決定下一步。服務重啟不會把已認領的紀錄恢復為可再執行。

組裝層從已驗證的請求產生 Principal，管理員角色不代替資源擁有者。伺服器端 `approval.request`、`approval.claim` 由組裝層個別賦予；其中 `approval.claim` 只給受信任的執行端。開始前由執行端另外確認 run 仍可執行。核准事件、通知和稽核收據以提交後的持久狀態為準；事件只提示讀取狀態，不充當認領憑證。

### 只給本人裝置的介面與稽核

- 入口用現有裝置 session 和 `approval.decide`。同源 `GET /api/v1/approvals` 列本人前 100 筆尚未過期的待決請求；`GET /api/v1/approvals/{id}` 顯示本人單筆狀態。對非本人回找不到，即使有 admin 角色。
- 同源 `POST /api/v1/approvals/{id}/decide` 接 `{"decision":"approved","fingerprint":"..."}` 或 `denied`。過期時回傳實際狀態 `expired` 而非核准。畫面顯示安全摘要，不傳內部認領鍵、動作參數或憑證。HTTP 沒有申請、認領或執行端點。
- 建立及每次狀態轉移與稽核收據同交易提交；重送既有狀態不另新增收據。由稽核投影依 `seq` 續讀，使用穩定 `receipt_id` 冪等追加，再推進稽核游標。只存方案狀態、對象與行為，不記錄摘要、指紋、裝置 ID 或憑證。純列表讀取不落過期狀態；對單筆查詢或決定時才更新過期與收據。

此基礎實作包含 SQLite 生命週期與可選用的 HTTP 轉接器。設定 enable_action_approvals = true 才會套用遷移、啟用本人 HTTP 路由與稽核投影。稽核由 coordinator 依收據游標補查；重啟重讀時依收據 ID 去重。事件與執行端另行整合；M1 預設不變。記住偏好屬於政策設定，不沿用此單次動作的核准紀錄。

### Web 預覽：查看、拒絕與將來的核准

- 「我」只在本人待決清單的 API 可用時顯示預覽。決定後可由單筆連結重查本人狀態；目前沒有歷史清單 API，畫面只收錄本次開啟期間更新的少量紀錄，不在裝置上另存摘要。
- 目前以摘要、動作種類、來源任務、有效期限及指紋供查看和明確拒絕。摘要和指紋本身不足以核准；只有經伺服器驗證、顯示確切 preview: 目的地和固定合成文字的預覽可由本人明確核准。收到不確定回應時先重新讀取單筆，不重送決定。
- 要開放非合成動作的人類核准，先以版本化的唯讀投影提供：確切動詞、已正規化的目的地／對象、會影響結果的參數及資料範圍、預期副作用、風險等級與原因、核准期限與認領期限。由受信任的服務從同一組待執行的正規化資料產生投影及指紋，送出決定時由伺服器核對待決紀錄和當前指紋。投影保留讓人能判斷範圍的內容，憑證仍由原資料擁有者保管；若安全遮罩後已無法判讀作用範圍，維持不能核准。

## 擴充點
- 新的分類器：實作 `Classifier` 並註冊。
- 之後若要加入模型輔助判斷，可以作為一個額外的分類器，只在規則判為「不確定」時呼叫。

## 驗收重點
- 樣式表有一組至少 200 條指令的測試集，涵蓋每個等級。
- `Decide` 的 p99 ≤ 5ms。
- 核准、拒絕、逾時、放行券、記住規則的流程都有端到端測試。

### 預覽的可審查範圍

`reviewed_scope` 只輸出固定預覽操作、`preview:` 命名空間內的確切目的地與固定的合成文字。操作與全部參數由同一型別建構函式產生指紋，建立、核准、認領都會核對。沒有此範圍的舊請求仍可讀及拒絕，但不可核准或認領。此預覽沒有風險評級或外部執行端。
