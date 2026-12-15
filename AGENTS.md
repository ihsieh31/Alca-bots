# Alca-bots 開發指南

這份指南給在這個 repo 工作的人與 AI。動手前先讀這份，再依任務讀相關文件。

## 專案是什麼
小團隊自架的多人 AI bots 平台。伺服器跑在一台 Mac mini（或 Linux 主機）上，成員透過 Tailscale 用網頁版（PWA：Mac 用 Safari「加入 Dock」、手機加入主畫面）指揮自己的 bots；原生 Mac App 只裝在伺服器那台（[D19](docs/DECISIONS.md)）。完整目標見 [docs/GOALS.md](docs/GOALS.md)。

## 先讀什麼
1. [docs/GOALS.md](docs/GOALS.md)：目標、品質底線、量化指標。
2. [docs/ARCHITECTURE.md](docs/ARCHITECTURE.md)：系統、分層、模組地圖、互動方式、共通機制。
3. 你要改的模組或系統的文件：[docs/modules/](docs/modules/)、[docs/systems/](docs/systems/)。
4. 涉及的契約：[docs/contracts/](docs/contracts/)。
5. [docs/STAGES.md](docs/STAGES.md)：目前階段，以及這個階段可以實作哪些模組。
6. [docs/TESTING.md](docs/TESTING.md)：三種測試、哪些整合一定要接真程式、怎麼回報主機驗證。

## 程式放在哪裡
| 要做的事 | 位置 |
|---|---|
| 伺服器的業務功能 | `server/internal/domain/<模組>/`，模組由 [ARCHITECTURE §4](docs/ARCHITECTURE.md#4-模組地圖) 決定 |
| 新的 HTTP / MCP / 本機入口 | `server/internal/edge/<邊界>/` |
| 資料庫、事件、稽核、機密、作業系統能力 | `server/internal/foundation/<名稱>/` |
| 模組的組裝與注入 | `server/cmd/alcad/` |
| 對外契約的型別 | `server/pkg/protocol/` |
| 介面 | `web/src/features/<功能>/`；資料存取在 `web/src/sync/` |
| Mac 原生能力（只在伺服器主機的 Mac App） | `apps/macos/Alca/`，並在 `web/src/bridge/` 加對應方法；網頁版要有同名的替代做法 |

## 加一個功能的步驟
1. **確認在目前階段的範圍內**：對照 [STAGES.md](docs/STAGES.md) 的範圍表。不在範圍內的模組只留 stub，不實作。
2. **找出擁有它的模組**：看模組地圖的「一句話職責」。一個用例放在擁有那份業務的模組裡。
3. **先改文件**：更新該模組的文件；如果改到模組之間交換的資料，更新 `docs/contracts/` 的契約。
4. **實作用例**：在領域模組寫用例；需要別的模組的能力時，依層次往下匯入；需要上層的能力時，在自己的模組定義一個小介面，在 `cmd/alcad` 注入實作；「事情發生後別人要反應」的情況，發一個 bus 事件（先登記在 events.md）。
5. **接上入口**：在邊界層（gateway、mcp）加路由或工具，路由只做解析輸入、呼叫用例、轉換輸出。
6. **測試**：模組的單元測試用假的注入實作（`<模組>test` 套件）或 `server/internal/fakes/` 的重播器；契約變了就更新錄製契約測試；接 Claude Code、Codex、沙盒、瀏覽器、tsnet、Web Push 的整合測試和 [docs/FLOWS.md](docs/FLOWS.md) 的流程測試是主機測試，一定接真程式，在 Mac mini 上用 `make verify-host` 跑（[TESTING.md](docs/TESTING.md)）。
7. **量測**：有對應量化指標的功能，跑對應的效能檢查。

## 模組之間怎麼互動
- **往下直接呼叫**：匯入比自己低層次的模組（[ARCHITECTURE §4.2](docs/ARCHITECTURE.md#42-領域層的層次與匯入)）。
- **往上用注入的介面**：介面由使用方定義，只放用到的方法。
- **反應用事件**：發出者把狀態存在自己的表裡，事件用來通知，不帶命令。[contracts/events.md](docs/contracts/events.md) 是事件的唯一來源；要發或要聽一個事件，先改那張表，再改 `bus/registry.go` 與模組文件。模組只拿到 `bus.For("<模組名>")` 的用戶端，沒登記的發佈與訂閱會被拒絕。
- **資料透過擁有者存取**：每張表屬於一個模組，其他模組呼叫它的介面。
- **新規則放擁有它的模組，不放 orchestrator**：orchestrator 只做排程與串接（排隊、併發、啟動與續跑、迴圈防護的計數）。誰該回應、能不能做、誰看得到、上限多少，放在擁有那份資料的模組，orchestrator 只加一行呼叫。對照表見 [orchestrator 的職責邊界](docs/modules/orchestrator.md#職責邊界)。審查時看到 orchestrator 裡出現這類判斷，請移到擁有者。
- CI 的 `server/tools/archcheck` 會依 §4.2 驗證匯入方向，依 events.md 驗證事件的發出者、訂閱者與模組文件，依 [STAGES.md](docs/STAGES.md) 驗證後面階段的模組只有 stub，依 [TESTING.md](docs/TESTING.md) 驗證假程式只被單元測試匯入；新增模組或事件時同步更新那些表。

## 分階段實作
- 只實作 [STAGES.md](docs/STAGES.md) 「目前階段」那一列的模組與範圍。一個 PR 只做目前階段的事。
- 後面階段的模組，只在目前階段的套件匯入它時建 stub：只有 `stub.go`，函式只回傳固定的保守值或 `ErrNotInStage`，不放業務邏輯、資料表、事件、背景協程。
- 保守值讓目前階段做不下去時，改 STAGES.md 的範圍表並在 DECISIONS 記理由，不要在 stub 裡加判斷。
- 階段完成看 GOALS §9 的判準在 Mac mini 上用 `make verify-host` 通過，不看程式寫完沒有。「目前階段」那一行只由使用者合併的換階段 PR 修改。

## 測試一定接真程式
- Claude Code、Codex、Apple container、ego lite、tsnet、Web Push 的整合測試是主機測試（`server/hosttests/`，build tag `host`），在伺服器主機上接真的程式與裝置執行，細節見 [TESTING.md](docs/TESTING.md)。
- 外部程式的假版本只能是 `server/internal/fakes/` 的重播器，照真程式的錄製檔回放，只給單元測試用；不要自己寫會回「成功」的假 CLI 讓測試通過。
- 改到真程式整合的 PR 附上 `verify/reports/` 的報告（真實輸出、程式版本）；沒有主機權限時把 PR 標上 `needs-host`，不說整合測試通過。

## 輕量化的做法
- 程序用到才開、閒置就關：引擎程序、ego lite 實例、沙盒都依這個模式設計。
- 背景工作用事件或計時器喚醒，避免固定間隔輪詢。
- 每次模型請求都會帶的固定內容（平台規則、工具目錄、工具定義、skill 描述）有 token 預算（[GOALS §8.6](docs/GOALS.md#86-每次請求的固定內容)）：工具的詳細說明放在 `tool.describe` 才讀得到的地方，不放進指令檔或 `tools/list`。
- 新增第三方套件前，先確認標準函式庫或既有套件能否做到；Go 直接相依維持在 15 個以內。
- 前端維持效能預算（首次載入 ≤ 200KB）；新功能放在自己的 `features/` 資料夾並按需載入。

## 寫文件的方式
- 說明要做什麼、怎麼做、為什麼。
- 需要約束時寫成機制：描述正確的路徑與負責的模組。例如「跨人取檔經由 sharing 的 `RequestFiles`，由擁有者核准」。
- 數字寫具體值，並連到 GOALS 的指標或量測結果。
- 文件中的介面是建議的形狀，實作時可以改得更好；改了就同步更新文件。
- 重要決定記在 [docs/DECISIONS.md](docs/DECISIONS.md)；影響多個模組的決定另寫 ADR 到 `docs/adr/`。

## 目前階段
記在 [docs/STAGES.md](docs/STAGES.md#目前階段) 的「目前階段」一行。M0 的工作見 [docs/SPIKES.md](docs/SPIKES.md)，驗證程式放在 `spikes/`。
