# 主機驗證報告（verify）

`verify/` 是 M0 的報告工具，與 `spikes/` 分開的獨立 Go module（`github.com/ihsieh31/alca-bots/verify`，只用標準函式庫）。根目錄執行 `make verify-host` 會呼叫 `verify/verify-host.sh`，跑 M0 檢查、保存原始輸出、產生清理摘要並檢查報告。

## 指令

```bash
make verify-host     # 跑 M0 檢查並產生 verify/reports/<UTC 時間>-<短 commit>.md
make test            # go -C spikes test ./... 與 go -C verify test ./...
make report-check    # 檢查 verify/reports/ 下所有 .md 報告
```

`verify/reports/` 只放清理過的摘要，會進版控；原始輸出、trace 與環境紀錄寫到 `verify/local/<UTC 時間>/`，已列入 `.gitignore`。

## 報告欄位

報告由 `cmd/mkreport` 用固定欄位清單產生：

- 開頭環境欄位：`Commit`、`裝置`、`OS`、`程式`、`時間 (UTC)`。
- 每個案例 `M0-1` 到 `M0-5`：`步驟`、`預期`、`狀態`（`PASS`、`FAIL` 或 `未執行`）、`觀察`（PASS／FAIL）或 `未執行原因`（未執行），以及選填的 `量測`。

動態文字會先清理：移除 `/Users/<名字>`、`/home/<名字>`、`/private` 等私有路徑，遮蔽 token、key、JWT、電子郵件與長隨機字串，移除控制字元並截斷過長內容。

## 輸入介面

- `spikes/s3-claude/check.sh` 輸出 `RESULT`／`MEASURE` 行（ID 為 `M0-1`、`M0-2`、`M0-3`；`S3-H1`、`S3-H2` 會對應到 `M0-1`、`M0-3`）。只有 `INFO` 行時記為未執行，並把 `INFO` 說明當成未執行原因。
- `spikes/s5-tsnet/cmd/diag`（建置後為 `spikes/bin/diag`）是 M0-4 的人工診斷頁。互動執行時 `verify-host.sh` 會啟動它、印出 `tailscale serve` 指令與網址，等使用者輸入 `PASS`／`FAIL`／`SKIP` 與一行說明。可用環境變數 `M0_4_RESULT` 與 `M0_4_NOTE` 預先提供；非互動且未提供時記為未執行。

## 檢查器

`cmd/reportcheck` 檢查報告是否只含固定欄位清單內的內容：必要欄位都在、`M0-1`～`M0-5` 齊全且順序正確、狀態值合法、沒有私有路徑、token/key 樣式字串、程式碼區塊或終端輸出尾段。違反時列出原因並以退出碼 1 結束；目錄不存在或沒有 `.md` 報告時視為通過。

```bash
go -C verify run ./cmd/mkreport -env <meta.env> -results <log> [-results <log>...] -out <report.md>
go -C verify run ./cmd/reportcheck verify/reports
```
