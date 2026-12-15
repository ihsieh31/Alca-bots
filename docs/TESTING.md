# 測試與真機驗證

證明三件事：自己的狀態邏輯正確、adapter 能讀真程式的輸出、選用的程式與裝置能一起完成實際工作。各自使用最容易重現、又能驗到真邊界的方法。

## 三種測試

| 種類 | 測什麼 | 怎麼跑 |
|---|---|---|
| **本地／CI** | 單元測試用注入的介面替身；資料提交、去重與恢復接真 SQLite，以可控制的停機點重現 [故障窗口](./LEAN-PILOT.md#必測的故障窗口) | `go test ./...`（M0 用 `go -C spikes test ./...`） |
| **錄製契約** | 以選用版本真實且清理過的錄製檔檢查 adapter 事件解析與順序（見 [engine-events](./contracts/engine-events.md)）；程式升級、協定或 adapter 變更時重新用真程式比對 | `go test ./...`；有變更時一併執行相關真機案例 |
| **主機測試** | 真程式、帳號、真裝置及階段的實際流程 | 根目錄 `make verify-host` |

## 從哪裡開始接上真程式

| 從哪個階段 | 真整合與對應驗證 |
|---|---|
| M0 | Mac 上用 S3 或 S4 的一個真引擎做唯讀回合、取消與續接；iPhone 開啟實際 tailnet HTTPS 的診斷頁取得該回合結果。使用 `spikes/` 與根目錄的 `verify/`。 |
| M1 | 選用的引擎（把已驗版本記入 `version.json`）、launchd 低權限 worker、唯讀工作區、真 iPhone 的送出／重連／取消／撤銷。沿用 M0 真 tailnet 入口。 |
| M1P | 兩個真 OS 帳號及兩個應用身份、分別放各自的合成資料，確認連線與憑證隔離、取檔／決定／下載及回原工作。 |
| M2 | 實際啟用的 bot 分派與聚合、工具目錄在選定引擎的使用。第二引擎納入時補該版本的驗收。 |
| M3 | 由 helper 佈建的真 macOS 帳號與已啟用的憑證／API 路徑。 |
| M4 | 真 iPhone 主畫面 PWA 與 Mac Safari「加入 Dock」網頁 App 的 Web Push，以裝置回報的到達時間量測。 |
| M5 | Apple container、ego lite 和 Composio MCP，實際走啟用的流程。 |
| M6／M7 | 真備份還原與 Mac App 安裝；Linux 用相關實機重驗已提供的端到端路徑。 |

後續 PR 跑改動所影響的真整合；階段驗收跑當階段判準與依賴的已上線流程。完整路徑見 [FLOWS](./FLOWS.md)，試點先用 M0／M1／M1P 的對應切片。無主機權限就標 `needs-host` 並列出待跑項目。

<a id="假的東西放哪裡行為從哪裡來"></a>

## 錄製檔與真機來源

- 以工具錄製使用合成提示和資料的選定引擎回合（S3 或 S4、後續 S7）。錄製檔可放 `spikes/<spike>/transcripts/` 或 `server/internal/fakes/<程式>/testdata/`，含程式、版本、日期、OS 的檔頭。公開前檢查識別碼、憑證和其他私密欄位，無法可靠清理的原始檔留在本機，用合成樣本重錄。重播器由測試引用並逐行讀檔；真機通過要看當次實際執行。
- 產品的 `server/hosttests/` 用 build tag `host`。`server/tools/archcheck` 用 `go list -deps -tags host` 驗證它沒有引用重播器或單元測試替身。主機釘住工具的來源、實際版本與必要的檔案雜湊，缺工具就回報該案例阻塞或 FAIL；合成測試資料依測試所屬帳號準備。
- `verify/verify-host.sh` 使用同一個入口：M0 叫用已選 spike，M1 起加入產品的主機測試。有自架 runner 時只給信任的 repo 分支由已授權人啟動，使用專用測試帳號和合成資料；報告發布前先檢查公開內容。
- CI 的報告檢查核對案例、版本、相關改動與實測 commit；只有換行或文件隨後更新時，可用相同報告，關鍵整合變更就重跑對應案例。

## 報告與 agent 要回報什麼

`make verify-host` 產出可提交的 `verify/reports/<UTC 時間>-<短 commit>.md`：commit、裝置型號與 OS、選用程式與版本／指紋、案例 ID、步驟、預期、脫敏觀察、計次與量測、PASS／FAIL／未執行原因。階段報告逐列對照 [GOALS §9](./GOALS.md#9-里程碑)。失敗時提供錯誤代碼與已清理的重現方式；需要追查的原始 trace 留在使用者控制的本機診斷目錄。公開報告採欄位清單來產生，不把終端尾段、私有路徑、repo diff、模型提示、個資或憑證當作報告附件。PR 連結報告並點出未證實的邊界。
