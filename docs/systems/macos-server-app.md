# 系統：Server App（Alca Server.app）

> 程式碼：`apps/macos/AlcaServer/`（SwiftUI）　產出：`Alca Server.app`（內附 Server 發佈物）

## 職責
在伺服器主機上安裝、設定、啟動、監控、備份、升級 Server。日常的成員與政策管理在操作端的「管理」頁進行，讓管理員可以遠端操作。

## 組成

| 元件 | 職責 |
|---|---|
| `SetupWizard` | 首次安裝的逐步精靈 |
| `Prerequisites` | 檢查並修正主機前置條件 |
| `Components` | 安裝與升級 Server 執行檔、Codex、Claude Code、ego lite、沙盒映像，依 `version.json` 鎖定 |
| `Services` | 用 `SMAppService` 註冊與控制 LaunchDaemon（alcad、alca-helper）與 LaunchAgent（alca-sessiond） |
| `ControlClient` | 透過 control socket 與 alcad 溝通（[rpc.md#control](../contracts/rpc.md#control)） |
| `Dashboard` | 狀態燈、指標、執行中的工作、log |
| `Backup` | 備份目的地設定、立即備份、還原 |

## 建置
和 Mac App 一樣，在伺服器主機上用 Xcode 建置並本機簽名，不公證（[D19](../DECISIONS.md)）。Server App 只在伺服器主機上跑。

## 首次安裝流程
1. 前置條件逐項檢查：
   - macOS 版本與晶片；
   - Xcode（建置 Alca.app 用）；
   - 自動登入（引導到系統設定）；
   - 睡眠設定（以管理員權限執行 `pmset`）；
   - Apple container；
   - ego lite（下載官方安裝檔並安裝）；
   - Claude Code（官方安裝器）。
2. 安裝 Server 發佈物到 `ALCA_ROOT`，建立 `ALCA_DATA`，註冊三個背景服務；建置 Alca.app 並放到 `/Applications`。
3. 顯示 Tailscale 登入網址與 QR code（`bootstrap.tailnet_login`）。
4. 建立擁有者帳號（`bootstrap.create_owner`），畫面上顯示邀請碼與伺服器網址。
5. 完成：提示擁有者在這台開 Alca.app 配對，或在其他裝置用網頁版配對（手機加入主畫面、Mac 用 Safari 加入 Dock）。

## 儀表板
- 狀態燈：alcad、helper、sessiond、tailnet、ego lite、container、Claude Code。
- 指標：平台記憶體與 CPU、執行中與排隊中的執行、沙盒數、瀏覽器實例數、磁碟用量。
- 最近錯誤與即時 log（可依模組篩選）。

## 升級
1. 下載新版發佈物並驗證簽章。
2. `upgrade.prepare`：等待執行中的回合結束。
3. 替換執行檔與元件；重新建置 Alca.app 並替換；重啟服務。
4. `upgrade.commit`：健康檢查；失敗時自動回到前一版。

## 驗收重點
- 從零到第一台裝置配對完成 ≤ 15 分鐘。
- 升級失敗能自動回到前一版。

## M6 離線備份選單（選用）

[Alca Server](../../apps/macos/AlcaServer/README.md) 的第一個獨立建置目標僅供伺服器主機的管理者演練。SwiftUI 選單要求手動選取私有合成資料目錄，使用內附 alca-maintenance 備份或驗證另存的收據。沒有網路、登入項目、安裝服務、還原或管理正式資料的入口。成員仍使用 PWA。此目標不啟用 M1 控制 RPC。
