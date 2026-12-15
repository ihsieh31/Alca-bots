# 測試與真機驗證

整合 Claude Code、Codex、沙盒、瀏覽器、網路、推播的測試，一定要接真的程式、在真的主機上跑。agent 自己寫的假程式只能用在單元測試。這份文件說明三種測試各自能用什麼、在哪裡跑，以及怎麼由機器檢查。

## 為什麼
假程式是照寫的人以為的行為寫成的。agent 卡住時，最省事的路是寫一個會回「成功」的假 `claude` 讓測試通過；這樣測試永遠綠，真程式的行為（訊息格式、錯誤長相、核准流程、冷啟動時間）卻從沒被驗證過。這個專案最大的風險正好在這些外部程式上（見 [SPIKES.md](./SPIKES.md)），所以整合測試只認真程式的結果。

## 三種測試

| 種類 | 測什麼 | 可以用假的嗎 | 在哪裡跑 | 怎麼跑 |
|---|---|---|---|---|
| **單元測試** | 一個模組自己的規則 | 可以：自己介面的假實作、外部程式的重播器（見下節） | 任何機器；GitHub 的 CI | `go test ./...` |
| **錄製契約測試** | 轉接器把真程式的輸出轉成正確的內部事件（例如 [engine-events](./contracts/engine-events.md)） | 輸入是真程式的錄製檔，不是手寫的內容 | 任何機器；GitHub 的 CI | `go test ./...` |
| **主機測試** | 和真的外部程式、真機整合；[FLOWS.md](./FLOWS.md) 的流程；階段判準 | 不可以 | 伺服器主機 | `make verify-host` |

## 必須接真程式的對象

下表的整合一律是主機測試。從表中的階段開始，每個階段的 `make verify-host` 都要跑到。

| 對象 | 真的程式或裝置 | 模組 | 從哪個階段 |
|---|---|---|---|
| 目前選用的引擎 | M0 選出的 Claude Code 或 Codex，版本由 `version.json` 鎖定；第二引擎等正式納入階段才加入 | engine | M1 |
| Tailscale | 真 tailnet 與手機連線；M1 若採主機的 Tailscale 入口，驗實際配置，不預設要求 tsnet | gateway | M1 |
| 專用工作區與帳號隔離 | M1 驗專用低權限帳號與唯讀工作區；M1P 再用兩個手動配置的真帳號驗互相隔離 | host、files、sharing | M1／M1P |
| Web Push | 真的 iPhone 主畫面 PWA 與 Mac Safari「加入 Dock」的網頁 App 收到通知 | notify | M4 |
| 系統帳號 | 由 alca-helper 建立的真 macOS 帳號 | host | M3 |
| Apple container | `container` | sandbox | M5 |
| ego lite | ego lite 實例與 `ego-browser` | browser | M5 |
| Composio | Composio MCP，經本機轉接 | connectors、mcp | M5 |

Web Push 的到達由裝置上的頁面回報到達時間（沿用 M0 S5 的做法），不靠人工確認。

## 假的東西放哪裡、行為從哪裡來

- **自己介面的假實作**：放在 `<模組>test` 套件，例如 [foundation/host 的 `hosttest`](./modules/foundation.md#host)。
- **外部程式的重播器**：假的 `claude`、假的 `codex app-server`、假的 MCP 上游等，放在 `server/internal/fakes/<程式>/`。重播器只做一件事：照錄製檔回放。
- **錄製檔是行為的唯一來源**：`server/internal/fakes/<程式>/testdata/<情境>.jsonl`。第一批來自 M0 的 S3、S4、S7（`spikes/<spike>/transcripts/`，見 [M0 執行計畫](./superpowers/plans/2026-12-15-m0-spikes.md#global-constraints)），之後由主機上的 `make record-transcripts` 重錄。
  - 第一行是檔頭：`{"_meta":{"program":"codex","version":"…","recorded":"<日期>","host":"<sw_vers>"}}`。重播器拒絕沒有檔頭、或版本和 `version.json` 不同的錄製檔。
  - 錄製檔只由錄製工具產生；agent 不手寫、不手改內容。token、key、email 在錄製時換成 `<redacted>`。
- **重播器對錄製檔**：每個重播器有單元測試，證明它逐行重播錄製檔、不多也不少。
- **錄製檔對真程式**：主機測試 `TestTranscriptsMatchReal` 每次 `make verify-host` 都對每個錄製情境重跑真程式，比對事件的種類、欄位與順序（不比對模型的文字）。不同時失敗：重錄、更新轉接器，同一個 PR 附上報告。

## 怎麼檢查

| 規則 | 由誰檢查 | 怎麼判斷 |
|---|---|---|
| 假的東西只給單元測試用 | `server/tools/archcheck`（CI） | `server/internal/fakes/...` 與 `*test` 套件只能被 `_test.go` 檔匯入 |
| 主機測試不碰假的東西 | `server/tools/archcheck`（CI） | 主機測試在 `server/hosttests/`，build tag `host`；`go list -deps -tags host ./hosttests/...` 裡不能有 fakes 或 `*test` 套件 |
| 主機測試用的是真程式 | `hostenv.Require(t, "<程式>")`（主機測試執行時） | 找不到程式時測試**失敗**（不是略過）；程式路徑在 repo、`$TMPDIR` 或任何 `testdata` 底下時失敗；版本和 `version.json` 不同時失敗；把路徑、`--version`、sha256 寫進報告。主機測試不讀可以改程式路徑的環境變數 |
| 改到真程式整合的 PR 附真機報告 | `verify/verifycheck`（CI） | PR 改到主機綁定路徑（engine、sandbox、browser、gateway 的 tsnet、notify 的 Web Push、host 的 macOS 實作、`server/internal/fakes/*/testdata/`、`version.json`）時，PR 裡要有一份 `verify/reports/` 的報告；報告的 commit 到 PR head 之間，這些路徑沒有再改（`git diff --quiet <報告的 commit> HEAD -- <路徑>`）；報告沒有 FAIL；改到的錄製檔 sha256 和報告記錄的相同 |

## 在哪裡跑

- **伺服器主機**：使用者的 Mac mini（Apple Silicon、macOS 26 以上）。M1 用一個專用測試帳號登入選定引擎；M1P 起用兩個隔離的專用測試帳號，各自登入。同一份合成測試資料分別放各自唯讀工作區，不將共用目錄當成隔離測試。
- **同一個腳本，兩種觸發**：`make verify-host` 執行 `verify/verify-host.sh`。
  - 手動：在主機上 repo 的 checkout 裡執行。
  - 自架 runner：主機上的 GitHub Actions 自架 runner，標籤 `alca-host`，只跑 `workflow_dispatch` 與本 repo 自己的分支（不跑 fork 的 PR）。跑完把報告 commit 回該分支。

## 試點故障窗口

[LEAN-PILOT 的測試表](./LEAN-PILOT.md#必測的故障窗口) 規定了資料提交與通知之間、結果提交與 run 結束之間、取消與核准競爭等窗口。可在 CI 用真 SQLite 做可重現的故障測試，但不能取代在 Mac 與 iPhone 接當前真引擎的驗收。每個階段的報告只計已啟用的真程式，不要求先部署後期整合。

## 報告與 agent 要回報什麼

`make verify-host` 寫出 `verify/reports/<UTC 時間>-<短 commit>.md`，內容：

- commit、分支、執行時間；
- 主機：`sw_vers`、`uname -m`、記憶體；
- 每個真程式：路徑、版本、sha256；
- 每個主機測試：PASS/FAIL、耗時；FAIL 時附原始輸出的最後 200 行；
- 量測值，對應 [GOALS §8](./GOALS.md#8-量化指標) 的指標；
- 這次重錄的錄製檔與 sha256；
- 目前階段的判準與結果（[STAGES.md](./STAGES.md#階段完成的條件)）。

agent 在 PR 描述寫：報告路徑、PASS/FAIL 數、每個 FAIL 的原始輸出。沒有主機權限的 agent，把 PR 標上 `needs-host`，寫明哪些主機測試還沒跑；不能說整合測試通過，也不能用單元測試、錄製契約測試或假程式的結果代替。
