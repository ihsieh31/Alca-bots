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

7. [docs/DELIVERY.md](docs/DELIVERY.md)：M1 就放進去的多人部分、每個 run 讀哪份輸入、恢復與成員之間的交接。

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
1. **確認在目前階段的範圍內**：對照 [STAGES.md](docs/STAGES.md) 的範圍表。需要新能力時一起更新階段與驗收。模組第一次出現就照模組文件的最終設計寫。目前階段還沒發佈的東西可以自由改；已發佈的表、介面與契約要改，就在同一個 PR 帶上遷移、呼叫端、測試與文件；只有[核心機制](docs/STAGES.md#核心機制)要先經使用者核准（[一次做好，不是一次做完](docs/STAGES.md#一次做好不是一次做完)）。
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
- M1 起，CI 的 `server/tools/archcheck` 會依 §4.2 驗證匯入方向，依 events.md 驗證事件的發出者、訂閱者與模組文件，依 [STAGES.md](docs/STAGES.md) 確認啟用流程與檢查範圍，依 [TESTING.md](docs/TESTING.md) 驗證假程式只被單元測試匯入，並比對上一個階段標籤列出遷移、模組介面與契約的破壞性改動，要求同一個 PR 帶上新遷移、測試、文件與 `breaking-change` 標籤，也擋下只差 `v2` 之類後綴的平行名稱；新增模組或事件時同步更新那些表。

## 分階段實作

先完成 [STAGES.md](docs/STAGES.md) 目前階段對應的使用路徑，再用 `make verify-host` 交付 [GOALS §9](docs/GOALS.md#9-里程碑) 的真機報告，給使用者審查階段調整。M0 只做 [M0 必要檢查](docs/STAGES.md#m0-必要檢查)，程式只放 `spikes/` 與 `verify/`，不建 `server/`；M1 開始加產品與架構檢查。

**一次做好，不是一次做完。** M1 起就是多人架構：多個帳號、每位成員的 worker 以自己的 OS 帳號執行、每筆資料帶擁有者、權限邊界照最終設計。每個階段做出來的模組都是最終形狀，不寫「之後再補」的單人捷徑（寫死唯一使用者、在設定檔登記成員、跳過擁有者檢查）。改既有設計的規則：目前階段還沒發佈的東西自由改；已發佈的表、介面與契約可以改，但同一個 PR 要帶上遷移、所有呼叫端、測試與文件，不用等核准；只有[核心機制](docs/STAGES.md#核心機制)（帳號隔離、worker 啟動方式、權限與擁有者邊界）要先在 [DECISIONS](docs/DECISIONS.md) 寫理由並由使用者核准。不准為了避開規則另開 `v2` 介面、平行的表或第二套機制，要改就改原本那個並移除舊的。完整規則見 [STAGES](docs/STAGES.md#一次做好不是一次做完)。

## 測試一定接真程式

在 [TESTING.md](docs/TESTING.md) 找出本次涉及、已啟用的外部整合，在真主機接實際工具和裝置驗證。使用錄製契約驗證 adapter 解析；使用真 SQLite 在 CI 驗證資料提交與恢復。附上 `verify/reports/` 的清理版結果；沒有主機權限就標 `needs-host`、列尚未執行的案例。

## 輕量化的做法
- 程序用到才開、閒置就關：引擎程序、ego lite 實例、沙盒都依這個模式設計。
- 背景工作先用事件或計時器喚醒；需要可靠恢復的流程從擁有者資料補查，依驗收設定間隔。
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
記在 [docs/STAGES.md](docs/STAGES.md#目前階段) 的「目前階段」一行。M0 的門檻是 [M0 必要檢查](docs/STAGES.md#m0-必要檢查)，驗證程式放在 `spikes/` 與 `verify/`。
