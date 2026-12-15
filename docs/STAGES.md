# 分階段實作

這頁記載目前交付到哪裡、各階段啟用哪些能力。[GOALS §9](./GOALS.md#9-里程碑) 說明如何知道做成了，[LEAN-PILOT](./LEAN-PILOT.md) 說明試點怎麼做。各階段都保留已綠燈的路徑。

## 目前階段

目前階段：**M0**

## 每個階段實作的範圍

表中列出新啟用能力；共用基礎只長到能支援該切片。完整模組與依賴方向見 [ARCHITECTURE §4](./ARCHITECTURE.md#4-模組地圖)。

| 階段 | 這個階段實作的模組與範圍 |
|---|---|
| **M0** | 在 `spikes/` 用真 Mac、真引擎、真手機驗唯讀回合、取消、續接、私有 HTTPS；根目錄 `make verify-host` 從 `verify/` 跑 spike 並產出報告。 |
| **M1** | store、bus；host／engine（同一個 `alcad` 的成員 worker，選定的一個引擎）；identity（裝置開通、登入、撤銷）、credentials（成員自己的引擎登入）；messaging、bots、orchestrator、contextpack、files（一個可實際用的唯讀工作流）、gateway 和手機 Web UI。 |
| **M1P** | identity、host、credentials（同一設定加入第二個隔離帳號）；sharing（請求、所有者選檔、安全交付、操作收據）；gateway 和 Web UI（收件匣、下載、回原工作）。沿用 M1 的 run 與裝置方式；需自動喚醒時，依試點設計接上 Sharing 終態與可重試等待。 |
| **M2** | bots、messaging、files、contextpack 的多 bot／群組、工作樹與記憶；orchestrator（分派、聚合、多 worker 與迴圈防護）；mcp（平台工具目錄）和 `skills/`。 |
| **M3** | host（`Accounts`）與 `cmd/alca-helper` 的帳號佈建；audit（統一索引與查詢，沿用 Sharing 收據）；vault、governance、credentials（API key、Composio key）、llmproxy 與管理頁。 |
| **M4** | sharing（長期／限期授權、訪客問答等）、notify、contextpack（guest 模式）。 |
| **M5** | connectors、browser、`cmd/ego-browser-shim`、sandbox 與映像、host（`Session`）與 `cmd/alca-sessiond`、policy（風險分類與核准）、mcp（Composio 轉接）。 |
| **M6** | control、store（備份）、macos-app、macos-server-app（安裝、備份、升級）。 |
| **M7** | Linux host 實作與無頭 Chromium。 |

第二引擎、配對 UI、安裝式 Web App、排程、可寫工作區可用實際卡點提出。把新需求的交付路徑、依賴與驗收加進表中，在 [DECISIONS](./DECISIONS.md) 說明為什麼，讓現有路徑繼續可用。

## 怎麼保持切片清楚

- **M0** 的根目錄驗證入口直接跑 `spikes/`，CI 先檢查 spike 能建置、報告能解析。產品的 Go package、router 和網頁隨第一條實際使用路徑出現在 M1。
- **M1 起** 的 `server/tools/archcheck` 比對 [匯入方向](./ARCHITECTURE.md#42-領域層的層次與匯入)、[內部事件](./contracts/events.md) 和測試依賴。事件表是完整目錄，從已啟用的流程挑出實際發佈／訂閱的配對再檢查；新增流程要同時更新組裝和契約。
- 先從使用方定義現階段需要的小介面，由 `cmd/alcad` 組裝；若共用契約已暴露尚未啟用的操作，用明確的「目前未提供」結果。等到有會實際呼叫的路徑，再寫入該模組的資料與行為。

## 階段完成的條件

在真 Mac 執行根目錄 `make verify-host`，用 [TESTING](./TESTING.md#報告與-agent-要回報什麼) 記錄 [GOALS §9](./GOALS.md#9-里程碑) 該階段的每一個判準與實測，以及所需的手機、帳號或外部程式。M0 跑真正選用的 spike 子集；有產品後再加上已啟用的流程與改動相關的真機整合。資料一致性和重啟窗口也可在 CI 壓測，真機報告仍要確認實際端到端路徑。

## 換到下一個階段

M0 → M1 → M1P → M2。使用者依報告審查、合併階段調整；開發 PR 可先補文件、驗證或在目前階段解決卡點。以 `.github/CODEOWNERS` 及主分支的 code owner 審查設定落實階段切換。試點以真實工作量與改進點決定下一個值得做的切片。
