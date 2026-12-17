# llmproxy

> 層：L3 邊界層 ｜ 套件：`server/internal/edge/llmproxy`
> 匯入：identity、credentials、governance、L1 ｜ 對外：`127.0.0.1:7781`

## 職責
API 模式下，引擎呼叫模型 API 的本機代理：驗證 run token、檢查預算、換上真正的 API key、轉發與串流回應、記錄用量。

## 提供的端點
`http://127.0.0.1:7781/<provider>/...`，每個 adapter 明列固定上游、路徑和請求格式。

## 運作方式

### 供應商表
| provider | 上游 | 認證標頭 | usage 解析 |
|---|---|---|---|
| `anthropic` | `https://api.anthropic.com` | `x-api-key` | Messages API 的 `usage`（含串流的 `message_delta`） |
| `openai` | `https://api.openai.com` | `Authorization: Bearer` | Responses API 的 `usage` |
| `openrouter` | `https://openrouter.ai/api` | `Authorization: Bearer` | OpenAI 相容 `usage` |
| `compat:<id>` | 管理員設定 | 依設定 | OpenAI 相容 `usage` |

### M3 的第一條付費路徑
1. `POST /anthropic/v1/messages` 接受由上層簽發的 `Authorization: Bearer <run token>` 與穩定的 `Idempotency-Key`。驗證器回傳綁定的成員、run 與起始的 UTC 帳期；授權器依 run 與 model 解析該成員可用的憑證、預算、價格和模型輸入上界。取得期間應與原嘗試的持久資料相同。
2. 先接文字 Messages 的非串流請求。解析固定欄位後，由 adapter 建立固定的 Anthropic HTTPS 請求、填入供應商憑證與版本。呼叫端的標頭與目的地不轉發。
3. 依輸入上界與請求的輸出上界算保留額。Governance 在 SQLite 一筆交易檢查並保留；同 run、同請求 ID 的既有保留或結算不授權再次送出。
4. 上游成功且 usage 完整，依來源的 token 數計入實際費用，使用相同帳期與 ID 結算，再把回應送回。首個 adapter 僅支援未使用快取的計價；快取費用由後續 adapter 明確加入。
5. 連線逾時、上游錯誤、usage 遺失等不確定結果，保留原額度並回報待核對。adapter 每筆只送一次；開通正式流量前先接持久化的對帳入口。

此切片尚未掛上 listen socket／M3 stage。整合時以 identity 與 credentials 實作依賴界面，綁到本機，再補 usage 報表、串流用量事件與個別 run 的並行節流。串流 adapter 要把取消、終止及最終 usage 是否到達納入對帳，不復用非串流緩衝的假設。

## 擴充點
- 新供應商：在供應商表加一列（上游、認證標頭、usage 解析器）。
- 之後可以在這裡加回應快取或模型別名。

## 驗收重點
- 額外延遲 ≤ 5ms（不含上游）。
- 串流回應逐字轉發，不等待整個回應結束。
- 引擎的環境與設定檔中只有 run token（掃描測試）。
