# mcp

> 層：L3 邊界層 ｜ 套件：`server/internal/edge/mcp`
> 匯入：L2 模組（只呼叫公開介面）、L1 ｜ 對外：`127.0.0.1:7780`、`ALCA_DATA/run/browser.sock`

## 職責
bots 呼叫平台的所有本機入口：
1. **alca MCP**：平台工具（協作、分派、跨人、沙盒、核准、排程）。
2. **Composio 轉接**：把引擎的 MCP 請求轉到成員的 Composio，並在中間把關寫入動作。
3. **瀏覽器 shim socket**：接收 `ego-browser` shim 的呼叫，交給 browser 模組。

## 提供的端點
| 端點 | 協定 | 驗證 |
|---|---|---|
| `http://127.0.0.1:7780/mcp/alca` | MCP（Streamable HTTP） | `Authorization: Bearer <run token>` |
| `http://127.0.0.1:7780/mcp/composio` | MCP 轉接 | 同上 |
| `ALCA_DATA/run/browser.sock` | JSON-RPC（見 [rpc.md](../contracts/rpc.md#browser-shim)） | 對端 uid + run token |

## 運作方式

### alca MCP
- 用 `identity.AuthenticateRun` 取得 `Principal`（含執行模式與能力）。
- 依執行模式列出可用工具（[contracts/mcp-tools.md](../contracts/mcp-tools.md)）；`tools/list` 只回傳該模式可用的工具。
- 每個工具對應一個領域用例：
  - `task.delegate` → `orchestrator.Delegate`
  - `team.ask` → `sharing.AskMainBot`
  - `files.request` → `sharing.RequestFiles`
  - `sandbox.exec` → `sandbox.Exec`
  - `approval.ask` → `policy.Ask` + `policy.Wait`
  - `permission`（Claude Code 的權限詢問）→ `policy.Decide`，需要時 `policy.Ask` + `policy.Wait`
- 需要等待的工具在 3 分鐘內沒有結果時，回覆「已送出 #id，結果會通知你」，讓 bot 結束回合（見 orchestrator 的續跑機制）。
- 錯誤轉成工具結果文字，內容包含「下一步可以怎麼做」。

### Composio 轉接
1. `connectors.Upstream(user)` 取得上游位址與認證。
2. `tools/list`：原樣轉回，並順便更新 `tool_catalog`。
3. `tools/call`：
   - `connectors.Classify` 判斷讀或寫；
   - 寫入（或 unknown）→ `policy.Decide`（R3）→ 依決策放行、等待核准或回覆；
   - 放行後注入認證轉發，結果原樣回傳；寫入動作寫稽核。

### 瀏覽器 shim
- 以 `getpeereid` 取得對端 uid，並驗證 shim 帶來的 run token 屬於同一個成員。
- 呼叫 `browser.Attach`，把轉接資訊回給 shim；之後的 `Touch`、接手通知也走這條 socket。

## 擴充點
- 新工具：先在 mcp-tools 契約定義，再接到對應的領域用例。
- 其他上游 MCP：沿用 Composio 轉接的流程，換一個 provider。

## 驗收重點
- 每個工具在每種執行模式下的可用性有測試。
- run token 失效後，所有端點立即拒絕。
- Composio 寫入在核准前不會送到上游（以假上游驗證）。
