# Alca-bots 技術驗證（spikes）

M0 與各項能力首次啟用前的技術驗證程式都放在 `spikes/`，與產品程式分開。本目錄是獨立的 Go module（`github.com/ihsieh31/alca-bots/spikes`，Go ≥ 1.24），只使用 Tech Stack 列出的第三方套件：`tailscale.com/tsnet`、`github.com/SherClockHolmes/webpush-go`、`github.com/coder/websocket`。

## 前置條件

- **環境**：Apple Silicon Mac、macOS 26 以上，具管理員權限（S1、S2、S5 必須；S3、S4 的多帳號部分也在 Mac 上做）。Task 1 與所有單元測試可在任何有 Go 的機器上做。
- **Go**：≥ 1.24。指令一律在 repo 根目錄執行，Go 指令用 `go -C spikes ...`。
- **系統工具**：`bash`、`awk`、`perl`（`timeit` 計時用）、`openssl`、`security`、`sysadminctl`、`dscl`。這些都是 macOS 內建工具，不需要安裝 Homebrew 或系統套件。
- **測試帳號**：`alcaspike-a`、`alcaspike-b`（隱藏、群組 `staff`、家目錄 `/Users/alcaspike-a` 與 `/Users/alcaspike-b`）。由 `sudo spikes/setup-users.sh` 建立，密碼用 `openssl rand -base64 24` 產生並存進主控台帳號的 Keychain（service `alcaspike`、account 為帳號名稱）。Task 8 收尾時用 `sudo spikes/teardown-users.sh` 刪除兩個帳號、Keychain 項目與資料目錄。兩個腳本需要 root；非 root 執行會印出 `INFO` 說明並以 1 退出。
- **測試資料根目錄**：`/Users/Shared/AlcaSpike`（主控台帳號擁有、權限 0755）。其中 `bin/claude` 是 `setup-users.sh` 從主控台帳號（或 `CLAUDE_SRC`）複製的實體執行檔（root:wheel、0755），版本記在 `bin/claude.version`；`outside/` 由主控台帳號擁有、權限 0700，讓測試帳號在 OS 層讀不到外部檔案。
- **機密**：只從環境變數讀 `COMPOSIO_API_KEY`，以及 S3-H4 人工取得的 `CLAUDE_CODE_OAUTH_TOKEN`，只存在執行中的程序環境裡。Codex 的 ChatGPT 登入存在測試帳號的 `CODEX_HOME/auth.json`。協定錄製檔在存檔前把 token 與 key 換成 `<redacted>`。
- **真 iPhone 與帳號登入**：需要真 iPhone、真帳號登入或 sudo 的步驟不會自動執行；缺少前置條件時，檢查程式輸出 `INFO` 說明缺什麼、補上後怎麼重跑。

## 輸出格式

每個檢查程式把統一格式的行寫到 stdout（tab 分隔），`spikes/summarize.sh` 再彙整成 markdown 表格：

```text
RESULT	<id>	PASS|FAIL|INFO	<detail>
MEASURE	<id>	<name>	<value>	<unit>
```

- 假設 ID 格式：`S<n>-H<m>`（檢查）與 `S<n>-M<m>`（量測）。
- `FAIL` 是有效的驗證結果，要如實記錄；只有檢查程式本身的錯誤才需要修正。
- `MEASURE` 的 value 固定輸出 3 位小數。
- 每次執行的原始輸出（RESULT log、events、transcripts、driver 輸出）集中寫到 run 目錄：由 `verify-host.sh` 指定 `ALCA_RUN_ID`、`ALCA_RUN_DIR`，單獨執行 spike 時預設為 `spikes/logs/<run id>/`（已列入 `.gitignore`）；`RESULT`/`MEASURE` 行仍印到 stdout。彙整結果寫進該 spike 的 `RESULTS.md`。每個 `RESULTS.md` 開頭記錄環境：`sw_vers`、`uname -m` 與相關工具版本（`container --version`、`claude --version`、`codex --version`、ego lite 版本）。
- 每個 `check.sh` 接受選填的 ID 參數（例如 `spikes/s3-claude/check.sh S3-H4`），只跑列出的檢查。

### bash 輔助函式

```bash
source spikes/lib/report.sh
pass S1-H1 "two instances, 2 pids"
fail S1-H4 "B endpoint reachable from A"
info S2-H8 "no disk flag"
measure S2-M1 p50 1.235 s
elapsed="$(timeit sleep 1)"   # stdout 只有秒數（3 位小數），指令輸出導到 stderr
```

`spikes/lib/report.sh` 匯出 `SPIKES`（`spikes/` 的絕對路徑）與 `BIN=$SPIKES/bin`。`timeit CMD...` 會保留 CMD 的退出碼。

## 建置與測試

```bash
# 單元測試
go -C spikes test ./...

# 建置所有 spike 執行檔到 spikes/bin/<目錄名>（例如 spikes/bin/driver、spikes/bin/relay）
spikes/build.sh

# 彙整 log 成兩張 markdown 表（結果表、量測表）
spikes/summarize.sh spikes/logs/s3.log
```

`spikes/build.sh` 會建立 `spikes/bin/` 與 `spikes/logs/`；這兩個目錄、`spikes/**/secrets/`、`verify/local/` 與 `*.log` 都不進版控。

## 各 spike 的執行方式

目前 repo 只有 Task 1 的驗證框架；各 spike 的 `check.sh`、Go 程式與 `RESULTS.md` 會由後續 Task 加入。執行方式一律是：

```bash
spikes/build.sh
<spike 的 check.sh 或命令> 2>&1 | tee spikes/logs/<spike>.log
spikes/summarize.sh spikes/logs/<spike>.log
```

M0 會用到的位置：

| M0 項目 | 位置 | 說明 |
|---|---|---|
| M0-1～M0-3 唯讀回合、取消、續接 | `spikes/s3-claude/`（或 `spikes/s4-codex/`） | 選定一個引擎，以測試帳號 `alcaspike-a` 對版本固定的合成 repo 執行；`check.sh` 依上方方式執行並彙整。原始輸出在 `$ALCA_RUN_DIR/s3-claude/`，`$ALCA_RUN_DIR/engine.env` 記錄實際受測執行檔、版本與 SHA256，M0-1 通過才寫出 `$ALCA_RUN_DIR/m0-turn.json`（含 `run_id`）。 |
| M0-4 手機連線 | `spikes/s5-tsnet/cmd/diag/` | 只聽 loopback 的短期診斷頁，讀本次 run 的 `$ALCA_RUN_DIR/m0-turn.json`（M0-1 通過才產生，含 `run_id`），顯示回合識別與答案；主機再用 `tailscale serve` 轉成 tailnet HTTPS，由真 iPhone 開啟比對。 |
| M0-5 報告 | `verify/`（根目錄 `make verify-host`） | 跑 M0 檢查、彙整，清理後的摘要寫 `verify/reports/`，原始輸出寫 `verify/local/`。 |

S1（ego lite）、S2（Apple container）、S5 其餘部分（tsnet、Web Push）、S6（Composio）、S7（工具按需載入）不是 M0 門檻，會在各自首次啟用前補上對應的 `spikes/<spike>/` 內容與文件。
