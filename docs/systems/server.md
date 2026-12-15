# 系統：Server

> 程式碼：`server/`（Go module）　產出：`alcad`、`alca-helper`、`alca-sessiond`、`ego-browser`（shim）

## 組成

| 執行檔 | 角色 | 執行身分 | 啟動方式 | 常駐記憶體目標 |
|---|---|---|---|---|
| `alcad` | 主程式：邊界層 + 領域層 + 基礎層 | `_alca` | LaunchDaemon（KeepAlive） | ≤ 60MB |
| `alca-helper` | 需要 root 的少數操作：建帳號、ACL、以指定帳號啟動程序 | root | LaunchDaemon | ≤ 10MB |
| `alca-sessiond` | 需要桌面工作階段的操作：Apple container、ego lite 實例、分頁 screencast | 主控台帳號 | LaunchAgent | ≤ 30MB |
| `ego-browser`（shim） | 放在成員 PATH 上，把 bots 的瀏覽器呼叫交給 alcad | 呼叫者（`alca-<name>`） | 每次呼叫 | — |

另外由這個系統管理、但不屬於本 repo 的程式：Claude Code、Codex（內附）、ego lite、Apple `container`。版本記在 `version.json`。

## 系統帳號

| 帳號 | 類型 | 用途 |
|---|---|---|
| `_alca` | 隱藏服務帳號 | 執行 alcad；透過 ACL 讀寫所有成員家目錄 |
| `alca-<name>` | 每位成員一個，隱藏、不可登入，群組 `alca-users` | 執行該成員所有 bots 的引擎程序 |
| `_alca_guest` | 隱藏服務帳號 | 執行訪客問答 |
| 主控台帳號 | 一般帳號，開機自動登入 | 承載 alca-sessiond、ego lite 實例、Apple container |

## 主機前置條件
Server App 逐項檢查並引導完成：
- Apple Silicon、macOS 26 以上。
- 開機自動登入主控台帳號（ego lite 與 Apple container 需要桌面工作階段）。
- 關閉睡眠（`pmset`）；斷電恢復後自動開機。
- Apple `container` 已安裝並啟動系統服務。
- ego lite 已安裝（Server App 下載官方安裝檔並鎖定版本）。
- Claude Code 已安裝（Server App 用官方安裝器安裝鎖定的版本）。

## 啟動順序
1. launchd 啟動 `alca-helper`（建立 `/var/run/alca/helper.sock`）。
2. launchd 啟動 `alcad`：
   1. store 開啟資料庫、完整性檢查、遷移；
   2. 基礎層 → 領域層（依層次 1 → 6）→ 邊界層，依序建立並注入；
   3. 各模組從自己的資料表恢復狀態（orchestrator 標記 interrupted、scheduler 計算下次觸發、sandbox 與 browser 對帳）；
   4. gateway 加入 tailnet 並開始監聽。
3. 主控台帳號登入後，launchd 啟動 `alca-sessiond`；alcad 偵測到後開放沙盒與瀏覽器功能。

關閉順序相反；alcad 收到 SIGTERM 時停止接受新執行，等待執行中的回合最多 30 秒，其餘標記 interrupted。

## alcad 的組裝（`cmd/alcad`）
- 讀取 `alca.toml`。
- 依 [ARCHITECTURE §4.2](../ARCHITECTURE.md#42-領域層的層次與匯入) 的層次建立模組。
- 把「使用方定義的介面」接到實作：
  - `files.Authorizer` ← sharing
  - `sharing.GuestRunner`、`sharing.AdminRunner` ← orchestrator（轉接函式把 sharing 的 `GuestContext`、`AdminContext` 對應到 orchestrator 的 `GuestRunSpec`、`AdminRunSpec`）
  - `sandbox.ActionGate`、`browser.ActionGate` ← policy
  - `notify.Presence`、`notify.Channel(stream)` ← gateway
  - `notify.Channel(webpush)` ← notify 內建
- 註冊 bus 訂閱、啟動背景協程（scheduler 計時、sandbox 對帳、browser 回收、備份排程）。

## Linux 對應
| macOS | Linux |
|---|---|
| launchd LaunchDaemon / LaunchAgent | systemd system service |
| `sysadminctl` / `dscl` 建帳號 | `useradd` |
| 主控台帳號 + 桌面工作階段 | 服務帳號 `_alca_session`（無桌面） |
| Apple container | rootless podman |
| ego lite | 無頭 Chromium，每人一個 `--user-data-dir` |
| APFS clonefile | reflink（btrfs / XFS），不支援時一般複製 |
| 系統 Keychain | root 擁有、`_alca` 可讀的金鑰檔 |
| FSEvents | inotify |

## 建置與發佈
- `make server`：建置四個執行檔（darwin/arm64、linux/amd64、linux/arm64）。
- 發佈物：`alca-server-<version>-<os>-<arch>.tar.zst`，內含執行檔、skills、sandbox 映像定義、`version.json`。
- Server App 內附對應版本的發佈物。

## 驗收重點
- 平台常駐記憶體 ≤ 150MB、閒置 CPU ≤ 0.5%（GOALS §8.1）。
- 斷電重開後無人介入恢復服務。
- Mac 與 Linux 都通過同一組端到端流程測試（[FLOWS.md](../FLOWS.md)）。
