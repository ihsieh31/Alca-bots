# 主機驗證報告（verify）

`verify/` 是 M0 的報告工具，與 `spikes/` 分開的獨立 Go module（`github.com/ihsieh31/alca-bots/verify`，只用標準函式庫）。根目錄執行 `make verify-host` 會呼叫 `verify/verify-host.sh`，跑 M0 檢查、保存原始輸出、產生清理摘要並檢查報告。

## 指令

```bash
make verify-host     # 跑 M0 檢查並產生 verify/reports/<run id>-<短 commit>.md
make test            # go -C spikes test ./... 與 go -C verify test ./...
make report-check    # 檢查 verify/reports/ 下所有報告
```

`verify/reports/` 只放清理過的摘要，會進版控，目錄內只允許 `<run id>-<短 commit>.md` 與 `.gitkeep`。原始輸出、trace、引擎資訊與人工說明寫到 `verify/local/<run id>/`，已列入 `.gitignore`。

## 共用環境變數

`verify-host.sh` 每次執行產生並 export 給子程序：

- `ALCA_RUN_ID`：UTC 時間，格式 `YYYY-MM-DDTHHMMSSZ`（例如 `2026-12-16T151611Z`）。
- `ALCA_RUN_DIR`：`<repo>/verify/local/<run id>`，本次 run 的原始檔目錄。
- `CLAUDE_BIN`：受測引擎執行檔，只解析一次；預設 `/Users/Shared/AlcaSpike/bin/claude`，可用環境變數覆寫。

`spikes/s3-claude/check.sh` 將原始輸出寫到 `$ALCA_RUN_DIR/s3-claude/`，RESULT／MEASURE 行印到 stdout，M0-1 通過時寫 `$ALCA_RUN_DIR/m0-turn.json`（含 `run_id`），並寫 `$ALCA_RUN_DIR/engine.env`（`ENGINE_BIN`、`ENGINE_VERSION`、`ENGINE_SHA256`）。公開報告的引擎版本與 SHA-256 指紋只從 `engine.env` 讀取，不使用主控台 PATH 的 `claude`。

## 報告欄位

報告由 `cmd/mkreport` 用固定欄位與白名單產生，不含自由文字：

- 開頭環境欄位：`Commit`、`裝置`、`OS`、`程式`、`時間 (UTC)`。版本字串只允許 `[A-Za-z0-9._ ()-]`（`裝置` 另允許逗號），其他字元會被替換為空白。
- 每個案例 `M0-1` 到 `M0-5`：`步驟`、`預期`（固定文字）、`狀態`（`PASS`、`FAIL` 或 `未執行`）、`原因`（固定代碼），以及選填的 `量測`（格式 `<名稱>=<數值> <單位>`，只允許數值與固定單位）。

`RESULT` 行的自由文字說明只留在 `verify/local/` 原始 log，不會進公開報告；報告只保留對應的固定原因代碼：`passed`、`check_failed`、`build_failed`、`missing_test_account`、`missing_token`、`missing_engine`、`missing_driver`、`setup_failed`、`m0_1_not_passed`、`manual_not_run`、`manual_failed`、`pending_check`、`not_run`。

M0-4 的人工說明與診斷頁答案只寫入 `verify/local/<run id>/m0-4-note.txt` 與其他本機檔；公開報告只記 `passed`、`manual_failed` 或 `manual_not_run`。M0-1 未通過時，M0-4 不啟動診斷頁，記為 `未執行`／`m0_1_not_passed`。

## 流程與 M0-5

1. 執行 `spikes/build.sh`、`spikes/s3-claude/check.sh`，原始輸出寫到 `verify/local/<run id>/`。
2. 依 M0-1 結果決定是否啟動 M0-4 診斷頁；診斷頁以 `-turn "$ALCA_RUN_DIR/m0-turn.json" -run-id "$ALCA_RUN_ID"` 啟動，只接受本次 run 的回合結果。
3. 先以 `-m0-5 pending` 產生報告草稿並執行 `reportcheck`。
4. 依草稿檢查結果以 `-m0-5 pass` 或 `-m0-5 fail` 產生最終報告，再執行一次 `reportcheck`。
5. 任一次檢查失敗時 `make verify-host` 以非零退出，但報告與 `verify/local/<run id>/` 原始檔都保留，供追查。

## 檢查器

`cmd/reportcheck` 遞迴掃描 `verify/reports/`，採白名單：

- 只允許 `<run id>-<短 commit>.md`（`<run id>` 為 `YYYY-MM-DDTHHMMSSZ`，短 commit 為 7 位小寫十六進位）與 `.gitkeep`。
- 子目錄、符號連結、其他檔案（例如 `raw.jsonl`、`env.txt`）與不符命名規則的 `.md` 一律失敗。
- 報告每一行都必須符合允許的行樣式：標題、環境欄位、案例標題與固定欄位；未知欄位、自由文字、程式碼區塊與終端輸出尾段都會失敗。
- 拒絕私有路徑（包含含空白或引號的路徑）、電子郵件與 token/key 樣式字串。
- `pending_check` 只允許用於 M0-5 的 `未執行`。

違反時列出原因並以退出碼 1 結束；目錄不存在或只有 `.gitkeep` 時印出 `INFO` 並通過。

```bash
go -C verify run ./cmd/mkreport -env <meta.env> -results <log> [-results <log>...] -m0-5 pending|pass|fail -out <report.md>
go -C verify run ./cmd/reportcheck verify/reports
```

## 輸入介面

- `spikes/s3-claude/check.sh` 輸出 `RESULT`／`MEASURE` 行（ID 為 `M0-1`、`M0-2`、`M0-3`；`S3-H1`、`S3-H2` 會對應到 `M0-1`、`M0-3`）。只有 `INFO` 行時記為未執行，並依說明對應固定原因代碼。
- `spikes/s5-tsnet/cmd/diag`（建置後為 `spikes/bin/diag`）是 M0-4 的人工診斷頁。互動執行時 `verify-host.sh` 會啟動它、印出 `tailscale serve` 指令與網址，等使用者輸入 `PASS`／`FAIL`／`SKIP` 與一行說明。可用環境變數 `M0_4_RESULT` 與 `M0_4_NOTE` 預先提供；非互動且未提供時記為未執行（`manual_not_run`）。
