# S5 手機連線診斷頁（M0-4）

`cmd/diag` 是只聽 loopback 的短期 HTTP 診斷頁，讀取 M0-1 寫下的回合結果 JSON，透過主機的 Tailscale Serve 轉成 tailnet HTTPS，讓真 iPhone 開啟確認憑證與結果。

## 建置與啟動

在 repo 根目錄執行：

```bash
spikes/build.sh                 # 產出 spikes/bin/diag
spikes/bin/diag
```

預設值：

- `-addr 127.0.0.1:7801`：只接受 loopback 位址（`127.0.0.1`、`::1`、`localhost`），其他位址會以退出碼 1 拒絕啟動。
- `-turn spikes/logs/m0-turn.json`：M0-1 寫的 JSON（欄位：`check`、`session_id`、`answer`、`engine`、`engine_version`、`os_user`、`finished_at`）。檔案不存在時頁面顯示「尚未完成 M0-1」；每次請求都重新讀檔，M0-1 完成後重新整理即可。
- `-ttl 15m`：時間到自動關閉伺服器，避免診斷頁長期開著。
- `-token <token>`：選填。未提供時啟動會隨機產生 16 bytes hex，印在終端；頁面與 `/report.json` 都要帶 `?k=<token>`，否則回 404。

啟動後終端會印出 token 與本機網址，例如：

```text
diag: token=0123456789abcdef0123456789abcdef
diag: listening on 127.0.0.1:7801
diag: url=http://127.0.0.1:7801/?k=0123456789abcdef0123456789abcdef
```

本機檢查：

```bash
curl http://127.0.0.1:7801/healthz
curl 'http://127.0.0.1:7801/?k=<token>'
curl 'http://127.0.0.1:7801/report.json?k=<token>'
```

每次成功開啟 `/` 都會在 stdout 印出一行：

```text
RESULT	M0-4	INFO	page served host=<host> tls=<bool>
```

## 用 Tailscale Serve 轉給 iPhone

前置條件：tailnet 管理頁已開啟 MagicDNS 與 HTTPS 憑證；iPhone 已安裝 Tailscale 並登入同一個 tailnet。

macOS 的 Tailscale CLI 位於 `/Applications/Tailscale.app/Contents/MacOS/Tailscale`。先讓 `diag` 在另一個終端執行，再於 repo 根目錄執行：

```bash
/Applications/Tailscale.app/Contents/MacOS/Tailscale serve --bg --https=443 http://127.0.0.1:7801
```

在 iPhone 的 Safari 開啟：

```text
https://<主機>.<tailnet>.ts.net/?k=<token>
```

頁面會顯示 M0-1 的回合識別（`session_id`）、答案、引擎與版本、OS 帳號、完成時間、頁面產生時間，以及請求的 Host、TLS 狀態與（若 Tailscale Serve 有帶）`Tailscale-User-Login`。Tailscale Serve 終結 TLS 後以 `X-Forwarded-Proto: https` 轉到 loopback，因此 TLS 狀態會顯示 `true`。

看完後關閉轉發並停止診斷頁：

```bash
/Applications/Tailscale.app/Contents/MacOS/Tailscale serve reset
```

## 單元測試

```bash
go -C spikes test ./s5-tsnet/cmd/diag/ -v
```

測試以 `httptest` 涵蓋 loopback 位址檢查、token 驗證、turn 檔缺少／存在時的頁面（含 HTML escape）、`/report.json` 與 TTL 自動關閉。
