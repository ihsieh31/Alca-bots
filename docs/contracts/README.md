# 契約

契約是兩個模組或兩個系統之間交換資料的格式。兩端都依照契約實作，所以任何一端可以獨立修改內部，只要契約不變。

| 契約 | 兩端 | 型別的單一來源 |
|---|---|---|
| [client-api.md](./client-api.md) | Web UI ↔ gateway | `server/pkg/protocol`（產生 TS） |
| [events.md](./events.md) | 領域模組 ↔ 領域模組（bus） | events.md 本身；`server/internal/foundation/bus/events.go` 與 `registry.go` 由測試對照它 |
| [engine-events.md](./engine-events.md) | 引擎轉接器 ↔ orchestrator | `server/internal/domain/engine/events.go` |
| [mcp-tools.md](./mcp-tools.md) | bots ↔ mcp | `server/internal/edge/mcp/tools.go` |
| [rpc.md](./rpc.md) | alcad ↔ helper、sessiond、shim、Server App；Web UI ↔ Mac 外殼 | `server/pkg/protocol/rpc` 與 `web/src/bridge` |
| [file-layout.md](./file-layout.md) | files ↔ 引擎、沙盒、瀏覽器、備份 | `server/internal/domain/files/layout.go` |

## 版本規則
- **單一來源**：同一個欄位的 Go／JSON／SQL 名稱與型別只在這些契約定義一次；下游從相同來源產生型別，不改寫成另一個形狀。
- **新增**欄位、事件、工具、端點：直接改原本的契約與所有使用端，舊的一端忽略不認得的欄位。
- **修改或移除**：直接修改原本的契約，並在同一個 PR 完成遷移、所有呼叫端、測試與文件，不用先開新版並存；核心機制的改動另依 [D24](../DECISIONS.md) 核准。可以改的契約包括已發佈的表、模組介面、RPC、Client API 與事件；契約測試與 archcheck 會比對上一個階段標籤。
- **不准平行版本**：不開 `v2` 後綴的欄位、事件、端點或第二套機制來避開上面的規則（[D24](../DECISIONS.md)）。`/api/v1` 的對外版本前綴是既定路徑，不是另開平行契約。
- 對外的 client API 帶版本前綴（`/api/v1`）；Mac App 與 PWA 啟動時檢查伺服器回報的最低客戶端版本，太舊就提示更新。

## 修改流程
1. 修改本目錄的契約文件。
2. 修改型別的單一來源，重新產生 TS 型別。
3. 兩端一起改，在同一個 PR 內。
4. 契約測試（錄製的範例訊息）一起更新。
