# 系統：Mac App（Alca.app）

> 程式碼：`apps/macos/Alca/`（Swift）　產出：`Alca.app`

## 職責
伺服器主機上的操作 App，給在那台 Mac 前操作的人用。畫面是 Web UI；Swift 外殼提供原生能力，並在關閉視窗後常駐選單列以接收通知。

只裝在伺服器主機，不發給成員（[D19](../DECISIONS.md)）。成員在自己的 Mac 上用網頁版：Safari「檔案 > 加入 Dock」，推播與 Dock 未讀數由 Web Push 與 App Badging API 提供（[web-ui.md#pwa](./web-ui.md#pwa)）。

## 組成

| 元件 | 職責 |
|---|---|
| `WebContainer` | WKWebView，載入 App bundle 內的 `web/`；設定 `window.alcaBridge` |
| `Bridge` | 實作 [rpc.md 的 bridge 方法](../contracts/rpc.md#web-ui--mac-外殼bridge) |
| `Keychain` | 保存裝置 token 與伺服器網址 |
| `BackgroundLink` | 視窗關閉時，用 `URLSessionWebSocketTask` 維持一條串流連線，收通知事件 |
| `Notifications` | 原生通知、Dock 未讀數、點擊後開到對應畫面 |
| `MenuBar` | 選單列圖示：未讀數、待核准數、快速開啟、離線狀態 |
| `Hotkey` | 全域快捷鍵叫出快速輸入框（送到主 bot） |

## 運作方式
- **開啟視窗**：WKWebView 載入 Web UI；Web UI 自己建立 WebSocket。`BackgroundLink` 在這時候暫停。
- **關閉視窗**：釋放 WKWebView（內容程序隨之結束），`BackgroundLink` 接手接收 `notification` 與計數類事件。常駐記憶體目標 ≤ 40MB。
- **開機自動啟動**：預設開啟（`SMAppService.mainApp`），以背景模式啟動。
- **檔案**：拖放上傳由 Web UI 處理；下載透過 `bridge.saveFile` 存到使用者選的位置。
- **深層連結**：`alca://room/<id>`、`alca://inbox`，通知點擊時使用。

## 建置與更新
- Xcode 專案；建置時複製 `web/dist/` 進 bundle。
- 在伺服器主機上建置並本機簽名：用免費 Apple ID 的 Personal Team，或 Sign to Run Locally。不公證，不需要付費 Apple 開發者帳號。
- 在本機建置的 App 沒有下載隔離標記，Gatekeeper 不會擋。
- 沒有自動更新：Server 升級時由 Server App 一起重新建置並替換 `/Applications/Alca.app`（[macos-server-app.md#升級](./macos-server-app.md#升級)）。版本永遠和伺服器一致。

## 驗收重點
- 冷啟動到可操作 ≤ 1 秒；視窗開啟時記憶體 ≤ 120MB。
- 視窗關閉時仍能在 5 秒內收到核准通知。
- 重新建置後，Keychain 裡的裝置 token 與開機自動啟動仍有效（簽名身分改變時要重新配對或重新允許，需在 M6 實測）。

## M6 主機端 WebContainer（選用）

[Alca](../../apps/macos/Alca/README.md) 的第一個獨立目標載入建置時明確指定的單一 HTTPS 來源。現有 Web UI 的 API 與事件流沿用相同來源，尚未改為內附 web/dist，也未加入 bridge、Keychain 或背景連線。WebView 只允許相符的主框架導覽。外部網頁連結須由使用者點選並再確認才交給系統瀏覽器。此目標與 Alca Server.app 分開，不改動成員 PWA。
