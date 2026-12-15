# Alca-bots 文件

## 閱讀順序
1. [GOALS.md](./GOALS.md)：要做成什麼樣子、怎樣算做對（量化指標、里程碑）。
2. [ARCHITECTURE.md](./ARCHITECTURE.md)：系統怎麼切、伺服器怎麼分層、模組地圖與互動方式、共通機制。
3. [FLOWS.md](./FLOWS.md)：15 條端到端流程，標出經過的模組。
4. 要動哪個部分，就讀那部分的文件：
   - [modules/](./modules/)：每個模組一份（職責、資料、操作、事件、運作方式、擴充點、驗收）。
   - [contracts/](./contracts/)：模組與系統之間的資料格式。
   - [systems/](./systems/)：每個可部署單位（Server、Web UI、Mac App、Server App；兩個 Mac App 都只在伺服器主機）。
5. [SPIKES.md](./SPIKES.md)：M0 要先實測的前提與對應做法。
6. [DECISIONS.md](./DECISIONS.md)：重要決定與理由。
7. [STAGES.md](./STAGES.md)：目前階段，以及每個階段實作哪些模組。
8. [TESTING.md](./TESTING.md)：三種測試、哪些整合一定接真程式、主機驗證的報告。
9. [DELIVERY.md](./DELIVERY.md)：交付計畫：M1 就放進去的多人部分、重啟後不漏工作、成員之間的一次性取檔。

## 文件與程式的對應
| 文件 | 程式 |
|---|---|
| `modules/<name>.md` | `server/internal/{foundation,domain,edge}/<name>/` |
| `contracts/*.md` | `server/pkg/protocol/`、`bus/events.go`、`engine/events.go`、`mcp/tools.go` |
| `systems/server.md` | `server/cmd/` |
| `systems/web-ui.md` | `web/` |
| `systems/macos-app.md` | `apps/macos/Alca/` |
| `systems/macos-server-app.md` | `apps/macos/AlcaServer/` |

## 寫法
- 說明要做什麼、怎麼做、為什麼。
- 需要約束時，寫成機制：描述正確的路徑與負責的模組，例如「跨人取檔經由 sharing 的 `RequestFiles`，由擁有者核准」。
- 數字寫具體值，並標註來源（GOALS 的指標或量測結果）。
- 介面是建議的形狀；實作時可以調整，調整後同步更新文件。
