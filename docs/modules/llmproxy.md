# llmproxy

> 層：L3 邊界層 ｜ 套件：`server/internal/edge/llmproxy`
> 匯入：identity、credentials、governance、L1 ｜ 對外：`127.0.0.1:7781`

## 職責
API 模式下，引擎呼叫模型 API 的本機代理：驗證 run token、檢查預算、換上真正的 API key、轉發與串流回應、記錄用量。

## 提供的端點
`http://127.0.0.1:7781/<provider>/...`，路徑之後的部分原樣轉發到該供應商。

## 運作方式

### 供應商表
| provider | 上游 | 認證標頭 | usage 解析 |
|---|---|---|---|
| `anthropic` | `https://api.anthropic.com` | `x-api-key` | Messages API 的 `usage`（含串流的 `message_delta`） |
| `openai` | `https://api.openai.com` | `Authorization: Bearer` | Responses API 的 `usage` |
| `openrouter` | `https://openrouter.ai/api` | `Authorization: Bearer` | OpenAI 相容 `usage` |
| `compat:<id>` | 管理員設定 | 依設定 | OpenAI 相容 `usage` |

### 每個請求
1. 從請求的認證標頭取出 run token → `identity.AuthenticateRun` → 得到成員、bot、執行、憑證來源。
2. `governance.CheckBudget`：
   - blocked → 回傳該供應商格式的錯誤：「本月預算已用完，請聯絡管理員」；
   - warn → 照常轉發（通知由 governance 發出）。
3. `credentials.ResolveForProxy` 取得真正的 key，替換認證標頭後轉發。
4. 回應以串流方式原樣轉回；同時解析 usage。
5. 回應結束 → `governance.RecordUsage`（tokens、依價格表算出的費用）。

### 可靠性
- 上游 5xx 或連線逾時：指數退避重試 2 次（只在尚未開始串流時重試）。
- 單一 run token 的並行請求數上限 4。

## 擴充點
- 新供應商：在供應商表加一列（上游、認證標頭、usage 解析器）。
- 之後可以在這裡加回應快取或模型別名。

## 驗收重點
- 額外延遲 ≤ 5ms（不含上游）。
- 串流回應逐字轉發，不等待整個回應結束。
- 引擎的環境與設定檔中只有 run token（掃描測試）。
