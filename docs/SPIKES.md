# M0 技術驗證

這些是架構所依賴、但還沒實測的前提。M0 用 `spikes/` 下的小程式逐一驗證，結論寫回本檔與相關模組文件。執行步驟見 [M0 執行計畫](./superpowers/plans/2026-12-15-m0-spikes.md)。

| # | 要驗證的事 | 方法 | 成立時 | 不成立時的做法 |
|---|---|---|---|---|
| <a id="s1"></a>**S1 瀏覽器** | ① ego lite 可同時開多個實例，各自指定資料目錄；② `ego-browser` 可指定連到某一個實例；③ bot 寫的 JS 在 bot 自己的系統帳號下執行，或碰不到其他資料目錄；④ 可對單一分頁做 CDP screencast 與輸入；⑤ 每個實例的記憶體與冷啟動時間 | 兩個測試帳號、兩個實例；用 bot 的 JS 嘗試連到另一個實例、讀另一個資料目錄；開關 10 次量測 | 照 [modules/browser.md](./modules/browser.md) 實作；把轉接方式與量測結果寫回 | ①② 不成立：單一實例、每人一個 profile、由 shim 鎖定 profile，需管理員同意才啟用；③ 不成立：帶登入的瀏覽開放給一位指定成員，其他人用不帶登入的實例；多人帶登入瀏覽整體不成立時，評估自製瀏覽器方案並寫 ADR |
| **S2 沙盒** | Apple container 可由 LaunchAgent 控制；冷啟動 ≤ 2 秒；APFS 複本可掛載；資源上限有效；銷毀乾淨 | 連續開關 100 次，量時間、檢查殘留 | 照 [modules/sandbox.md](./modules/sandbox.md) 實作 | 改用 macOS `sandbox-exec` 設定檔 + 臨時帳號，隔離較弱但可限制檔案存取 |
| **S3 Claude Code** | 雙向 stream-json、`--resume`、`--permission-prompt-tool` 可用；訂閱 token 可非互動取得並以環境變數提供；多個系統帳號設定互不影響；量測記憶體 | 兩個帳號同時執行並互相續接 | 照 [modules/engine.md](./modules/engine.md) 實作 | 訂閱 token 改由使用者在自己的 Mac 執行 `claude setup-token` 後貼上 |
| **S4 Codex** | app-server 在 `untrusted` 模式送出核准請求；`--device-auth` 可遠端完成；thread 可續接；量測記憶體 | 錄製協定訊息，建立契約測試 | 照 engine 文件實作 | 改用 `codex exec --json`，每回合一個程序 |
| **S5 網路與推播** | tsnet 在 Mac 上穩定；iOS 主畫面 PWA 與 macOS Safari「加入 Dock」的網頁 App 可從 `*.ts.net` 訂閱 Web Push，網頁 App 關閉時也收得到；跨 tailnet 節點分享可行 | 實機測試 | 照 gateway、notify 文件實作 | 改用主機的 Tailscale App + `tailscale serve` |
| **S6 Composio** | Composio MCP 可經本機轉接並注入金鑰；可由中繼資料判斷讀寫 | 實測 10 個常用 toolkit | 照 connectors、mcp 文件實作 | 判斷不出的工具一律視為寫入（R3） |

## 延後驗證
API key 路線在有成員使用 API key 時再驗證（[D17](./DECISIONS.md)）：
- Claude Code 以 `ANTHROPIC_BASE_URL` 經 llmproxy 呼叫，run token 換成真正的 key；
- 內嵌 Codex 的自訂 provider 指向 llmproxy；
- llmproxy 從串流回應解析用量，作為預算計算依據。

## 結論紀錄
（M0 完成後在此填寫：日期、結果、量測數據、對文件的修改連結。）
