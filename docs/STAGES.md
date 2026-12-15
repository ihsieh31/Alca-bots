# 分階段實作

每個里程碑（[GOALS §9](./GOALS.md#9-里程碑)）只實作那個階段的模組。這份文件是「目前在哪個階段、每個階段做哪些模組」的唯一來源，CI 的 `server/tools/archcheck` 讀這份文件檢查程式碼。

## 目前階段

目前階段：**M0**

archcheck 讀上面這一行。只有「換到下一個階段」一節說的 PR 可以改它。

## 為什麼分階段
多個 coding agent 日夜並行開發時，最容易一次把每個模組都寫一點：資料表和業務邏輯提早出現、沒有經過真機判準、下一階段的設計被已經寫好的程式綁住。分階段讓每一段程式都先在真機上通過判準，下一階段開始時還能依 M0 與前一階段的量測調整設計。

## 每個階段實作的範圍

一個模組在第一次出現的階段開始實作；括號裡是那個階段只做的部分，沒有括號就是整個模組。之後的階段補上其餘部分。模組名稱見 [ARCHITECTURE §4](./ARCHITECTURE.md#4-模組地圖)，系統見 [systems/](./systems/)。

| 階段 | 這個階段實作的模組與範圍 |
|---|---|
| **M0** | `spikes/` 下的驗證程式。不建 `server/`、`web/`、`apps/` |
| **M1** | store、bus、host（手動配置專用帳號，只做工作區檢查與啟停）；identity（單人、瀏覽器登入與撤銷）；messaging（一個 DM 的歷史、序號、去重）；bots（固定 bot）；orchestrator（單 worker、run 生命週期、補查、取消／手動續跑）；engine、credentials（只接 M0 選出的一個引擎，以主機手動登入）；contextpack、files（固定唯讀工作區或輸入包）；gateway＋手機 Web UI。其他工具不開。不做離線 PWA、FTS、已讀、通用核准或新增 root 服務。 |
| **M1P** | identity、host、credentials（第二位成員、獨立帳號和工作區，手動佈建）；sharing（由檔案擁有者送出的一次性小檔、副本、請求狀態）；audit（此試點所需的最小稽核）；orchestrator（依請求終態可靠喚醒）；gateway＋UI（請求、核准、收件匣）。不開管理員直讀或長期授權。 |
| **M2** | bots（其餘部分）；messaging（群組、@ 解析、已讀、FTS）；orchestrator（多 worker、分派任務 tasks、chains、迴圈防護）；files（其餘部分）；contextpack（專職 bot、memory.md）；mcp（alca 平台工具的搜尋、說明、呼叫）；`skills/` |
| **M3** | host（`Accounts`）與 `cmd/alca-helper`；audit（其餘部分）；vault；governance；credentials（其餘部分：API key、Composio key 的登記）；llmproxy；gateway 與 web-ui 的管理頁 |
| **M4** | sharing（其餘部分）；notify；contextpack（guest 模式） |
| **M5** | connectors；browser 與 `cmd/ego-browser-shim`；sandbox 與 `sandbox/` 映像；host（`Session`、容器）與 `cmd/alca-sessiond`；policy（通用核准與分類器）；mcp（Composio 轉接） |
| **M6** | control；store（備份）；系統：macos-app、macos-server-app（安裝精靈、備份、升級） |
| **M7** | host 的 Linux 實作；browser 的無頭 Chromium 實作 |

第二引擎、配對 UI、安裝式或離線 PWA 沒有隱含在 M1。若試點證明其中一項必要，另行更新階段表與相應的真機驗收。排程在有具體使用場景時才加入。

## 後面階段的模組：只留 stub

目前階段的模組常會匯入後面階段的模組，例如 M1 的 orchestrator 匯入 governance（M3）。這時後面階段的模組只建一個 stub：

- **有人匯入才建**：後面階段的模組，只有在目前階段已實作的套件匯入它時才建立套件。沒人匯入的就不存在。
- **stub 的內容**：套件裡只有 `stub.go`（可加 `doc.go`），內容是型別、介面，以及回傳固定值的函式。每個函式的本體只有一個 `return`，回傳最保守的值：拒絕、空清單、文件裡寫的預設上限，或 `ErrNotInStage`。固定值的理由寫在註解裡。不建資料表與遷移、不發也不聽 bus 事件、不開背景協程；只匯入標準函式庫與 `server/pkg/protocol`。
- **保守值不夠用時**：如果目前階段用保守值做不下去，不要在 stub 裡加判斷。在上表把需要的那一部分移到目前階段，在 [DECISIONS](./DECISIONS.md) 記一列理由，再照一般模組實作。
- **部分實作的模組**：上表括號外的操作回傳 `ErrNotInStage`。審查時對照上表的範圍。

## 怎麼檢查
`server/tools/archcheck` 讀「目前階段」與上表，在 CI 檢查：

| 規則 | 怎麼判斷 |
|---|---|
| M0 期間沒有產品程式 | `server/`、`web/`、`apps/` 不存在 |
| 後面階段的模組只有 stub | 套件裡只有 `stub.go`、`doc.go`；每個函式本體只有一個 `return`；沒有 `migrations/`；匯入只有標準函式庫與 `server/pkg/protocol` |
| 沒人匯入的 stub 不存在 | 後面階段的套件沒有被目前階段的任何套件匯入時失敗 |
| 執行檔與系統依階段出現 | `server/cmd/alca-helper` 在 M3 前、`alca-sessiond` 與 `ego-browser-shim` 在 M5 前、`apps/` 在 M6 前不存在 |
| 事件表只比對已實作的模組 | [contracts/events.md](./contracts/events.md) 的登記表、發佈點、實際訂閱的比對，只算目前階段已實作的模組；後面階段模組的列在換階段時才納入 |

## 階段完成的條件
一個階段完成，是 GOALS §9 那一列的「完成的判準」在伺服器主機（使用者的 Mac mini）上通過，而不是程式寫完或單元測試全過：

- 在主機上執行 `make verify-host`（[TESTING.md](./TESTING.md#在哪裡跑)）。報告的「階段判準」一節逐條列出判準、對應的主機測試或量測、實測值、PASS/FAIL。
- 判準裡的形容詞以 [GOALS §8](./GOALS.md#8-量化指標) 的對應指標量測，例如 M1 的「串流流暢」看 §8.2 的數值。
- 只用單元測試、錄製契約測試或假程式得到的結果，不算通過。

## 換到下一個階段
- 換階段的 PR 只改「目前階段」這一行，並附上全部判準 PASS 的 verify-host 報告。
- 試點順序為 M0 → M1 → M1P → M2。M1 與 M1P 的具體不做事項和測試見 [LEAN-PILOT](./LEAN-PILOT.md)。後面階段的功能先以 GOALS 的過關條件決定是否要做。
- 這個 PR 由使用者審查合併：`.github/CODEOWNERS` 把 `docs/STAGES.md` 指給使用者，main 分支開啟「需要 code owner 審查」。agent 不自己改「目前階段」。
