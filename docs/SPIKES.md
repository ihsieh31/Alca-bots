# M0 技術驗證

這些是架構所依賴、但還沒實測的前提。用 `spikes/` 下的小程式，在每個能力首次啟用前驗證，結論寫回本檔與相關模組文件。執行步驟見 [M0 執行計畫](./superpowers/plans/2026-12-15-m0-spikes.md)。

有引擎輸出的 S3、S4、S7，依實際執行結果將可公開的錄製檔存到 `spikes/<spike>/transcripts/`，是之後重播器與錄製契約測試的第一批錄製檔（[TESTING.md](./TESTING.md#錄製檔與真機來源)）。

| # | 要驗證的事 | 方法 | 成立時 | 不成立時的做法 |
|---|---|---|---|---|
| <a id="s1"></a>**S1 瀏覽器** | ① ego lite 可同時開多個實例，各自指定資料目錄；② `ego-browser` 可指定連到某一個實例；③ bot 寫的 JS 在 bot 自己的系統帳號下執行，或碰不到其他資料目錄；④ 可對單一分頁做 CDP screencast 與輸入；⑤ 每個實例的記憶體與冷啟動時間 | 兩個測試帳號、兩個實例；用 bot 的 JS 嘗試連到另一個實例、讀另一個資料目錄；開關 10 次量測 | 照 [modules/browser.md](./modules/browser.md) 實作；把轉接方式與量測結果寫回 | ①② 不成立：單一實例、每人一個 profile、由 shim 鎖定 profile，需管理員同意才啟用；③ 不成立：帶登入的瀏覽開放給一位指定成員，其他人用不帶登入的實例；多人帶登入瀏覽整體不成立時，評估自製瀏覽器方案並寫 ADR |
| **S2 沙盒** | Apple container 可由 LaunchAgent 控制；冷啟動 ≤ 2 秒；APFS 複本可掛載；資源上限有效；銷毀乾淨 | 連續開關 100 次，量時間、檢查殘留 | 照 [modules/sandbox.md](./modules/sandbox.md) 實作 | 改用 macOS `sandbox-exec` 設定檔 + 臨時帳號，隔離較弱但可限制檔案存取 |
| **S3 Claude Code** | 雙向 stream-json、`--resume`、`--permission-prompt-tool` 可用；訂閱 token 可非互動取得並以環境變數提供；多個系統帳號設定互不影響；量測記憶體 | 兩個帳號同時執行並互相續接 | 照 [modules/engine.md](./modules/engine.md) 實作 | 訂閱 token 改由使用者在自己的 Mac 執行 `claude setup-token` 後貼上 |
| **S4 Codex** | app-server 在 `untrusted` 模式送出核准請求；`--device-auth` 可遠端完成；thread 可續接；量測記憶體 | 錄製協定訊息，建立契約測試 | 照 engine 文件實作 | 改用 `codex exec --json`，每回合一個程序 |
| **S5 網路與推播** | tsnet 在 Mac 上穩定；iOS 主畫面 PWA 與 macOS Safari「加入 Dock」的網頁 App 可從 `*.ts.net` 訂閱 Web Push，網頁 App 關閉時也收得到；跨 tailnet 節點分享可行 | 實機測試 | 照 gateway、notify 文件實作 | 改用主機的 Tailscale App + `tailscale serve` |
| **S6 Composio** | Composio MCP 可經本機轉接並注入金鑰；可由中繼資料判斷讀寫 | 實測 10 個常用 toolkit | 照 connectors、mcp 文件實作 | 判斷不出的工具一律視為寫入（R3） |
| <a id="s7"></a>**S7 工具按需載入** | ① Claude Code 以 `--mcp-config` 掛 alca（`alwaysLoad: true`）時，4 個工具常駐、不經 tool search；② Codex 只掛 alca 時，3 個工具能直接用，記下它是否延遲載入 MCP 工具、alca 工具免核准的設定鍵；③ 平台背後接 300 個假工具時，兩種引擎每次請求的輸入 token 與接 0 個時相同；④ 兩種引擎照「目錄 → 說明 → 呼叫」完成 20 個常見任務，成功率 ≥ 95%，多出的往返平均 ≤ 1 次；⑤ 兩種引擎都只預先載入 skills 的 name 與 description；⑥ 量測引擎自帶的固定 token（只帶「Reply OK」的回合），並用它校正 `EstimateTokens` | 假的 alca MCP（3+1 個工具，背後 300 個假工具與 FTS 搜尋）；比較兩種引擎回報的用量；錄製工具呼叫 | 照 [modules/mcp.md](./modules/mcp.md)、[modules/engine.md](./modules/engine.md) 實作；把設定鍵與量測寫回 GOALS §8.6 | ① `alwaysLoad` 無效：接受 Claude Code 先 tool search 再用，或設 `ENABLE_TOOL_SEARCH=false`（只有 4 個小工具，常駐成本低），擇 token 較少者；④ 成功率不足：把最常用的 5 個平台工具改為直接列在 `tools/list`（仍 ≤ §8.6 上限），Composio 維持目錄；⑤ Codex 會預先載入 skill 內文：平台 skills 對 Codex 改成只在指令檔列名稱與路徑 |

## 啟動順序

| 第一次需要 | 驗證 |
|---|---|
| M0 → M1 | 只做 [STAGES 的 M0 必要檢查](./STAGES.md#m0-必要檢查)：S3 或 S4 擇一的唯讀回合、取消、續接，加上 S5 的診斷頁經 Tailscale Serve 讓真手機讀到結果。其他 H 不是 M0 門檻。 |
| M1 | 沿用 M0 的選定引擎做成產品 adapter；alca-helper 佈建至少兩個真成員帳號、按需啟動各自的 worker，用合成檔及不同登入驗證 OS／應用層隔離、核准交付與回到原工作（[H1–H3、P1–P3](./TESTING.md#m1-必測案例)）。這是產品流程驗收，不是新的 spike。 |
| M2 | S7 先量實際啟用的引擎、工具按需載入及固定 token。第二引擎做成產品 adapter 時，補驗自己的 S3 或 S4 與相關 S7 案例。 |
| M4 | S5 的真機 Web Push。Tailscale Serve 足夠時就沿用；在準備切換內嵌 tsnet 時重驗私網及 HTTPS。 |
| M5 | S1 瀏覽器、S2 沙盒、S6 Composio。先驗所依賴的假設再接入。 |

細節見 [DELIVERY](./DELIVERY.md) 與 [執行計畫](./superpowers/plans/2026-12-15-m0-spikes.md#先跑哪幾段)。報告依實際結果填 PASS、FAIL 或未跑及原因；候選引擎和延後的驗證都可看到進度。

## 延後驗證
API key 路線在有成員使用 API key 時再驗證（[D17](./DECISIONS.md)）：
- Claude Code 以 `ANTHROPIC_BASE_URL` 經 llmproxy 呼叫，run token 換成真正的 key；
- 內嵌 Codex 的自訂 provider 指向 llmproxy；
- llmproxy 從串流回應解析用量，作為預算計算依據。

## 結論紀錄
（M0 完成後在此填寫：日期、結果、量測數據、對文件的修改連結。）
