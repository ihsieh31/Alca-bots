# 系統：Mac App（Alca.app）

> 程式碼：`apps/macos/Alca/`（Swift）　產出：`Alca.app`

## 職責
成員在 Mac 上操作 bots 的 App。畫面是 Web UI；Swift 外殼提供原生能力，並在關閉視窗後常駐選單列以接收通知。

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
| `Updater` | 檢查新版本（GitHub Releases）並更新 |

## 運作方式
- **開啟視窗**：WKWebView 載入 Web UI；Web UI 自己建立 WebSocket。`BackgroundLink` 在這時候暫停。
- **關閉視窗**：釋放 WKWebView（內容程序隨之結束），`BackgroundLink` 接手接收 `notification` 與計數類事件。常駐記憶體目標 ≤ 40MB。
- **開機自動啟動**：預設開啟（`SMAppService.mainApp`），以背景模式啟動。
- **檔案**：拖放上傳由 Web UI 處理；下載透過 `bridge.saveFile` 存到使用者選的位置。
- **深層連結**：`alca://room/<id>`、`alca://inbox`，通知點擊時使用。

## 建置
- Xcode 專案；建置時複製 `web/dist/` 進 bundle。
- 簽章與公證後發佈；安裝檔目標 ≤ 15MB。

## 驗收重點
- 冷啟動到可操作 ≤ 1 秒；視窗開啟時記憶體 ≤ 120MB。
- 視窗關閉時仍能在 5 秒內收到核准通知。
