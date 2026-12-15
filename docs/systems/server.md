# 系統：Server

> 程式碼：`server/`（Go module）　產出：`alcad`、`alca-helper`、`alca-sessiond`、`ego-browser`（shim）

## 試點部署（M1／M1P）

1. 管理者建立 `_alca` 服務帳號和一個成員專用帳號，準備該成員私有 HOME、引擎登入與版本固定的唯讀工作區／匯入包。M1P 為第二個成員再做一次，應用使用者由主機設定對應到唯一 uid 和工作區。只有 `_alca` 持有應用 SQLite 及登入資料；成員憑證由各成員帳號保存。
2. 用管理者設定的 LaunchDaemon 啟動 `alcad`（`_alca`）與每位成員一個 `alcad worker`（launchd 的 `UserName` 對應該成員，不需桌面登入）。launchd 管理各 worker 的本機 Unix socket，只有 coordinator 能連；雙向核對 peer uid 與預先設定的對應。Coordinator 透過 [worker 契約](../contracts/rpc.md#成員-worker) 派發工作，由已在正確 uid 下的 worker 開引擎。
3. 引擎工作以版本固定的 adapter、工作區參照、run／attempt ID 啟動。worker 限定自己帳號的 workspace、設定與必要工具；指令檔放私有暫存，派發連線及服務檔案由 coordinator 和 worker 各自持有。斷線時 worker 收回所屬引擎程序組；worker 留下可校驗的嘗試及程序識別，重啟可確認舊程序退出或完成清理。新 coordinator 先向對應 worker 對帳，再接受該 run 的續跑。
4. Tailscale Serve 以真 tailnet HTTPS 將手機請求轉到 `alcad` 的 loopback listener；真正的應用身份與房間／交付權限由 Identity 與領域模組檢查。登入使用管理者發給使用者的一次性裝置碼。macOS 真機檢查確認 launchd 帳號、每位成員的可見資料及重啟後的狀態。

### 兩位成員的 worker 怎麼以不同 OS 帳號啟動

`alcad` 以 `_alca` 執行，不是 root，也不 `sudo`，所以它自己無法用別的帳號開程序。試點把「用哪個帳號跑」交給 launchd：每位成員一個 LaunchDaemon，launchd 以該成員帳號啟動 `alcad worker`，引擎由這個 worker 開，自然就是該成員的 uid。M3 才改由 alca-helper 自動佈建。管理者對每位成員（M1 一人、M1P 再做一次）做一次：

1. **建帳號。** 建立標準（非管理者）帳號 `alca-<name>`，加入群組 `alca-users`，隱藏、不給登入 shell，家目錄 `ALCA_DATA/homes/<name>`（0700）。例：`sudo sysadminctl -addUser alca-a -home "/Users/Shared/AlcaData/homes/a" -shell /usr/bin/false`，再 `sudo dscl . create /Users/alca-a IsHidden 1`。實際旗標以 M1 真機結果寫回本節。
2. **準備 socket 目錄。** `sudo install -d -o alca-a -g _alca -m 0750 "/Users/Shared/AlcaData/run/workers/a"`。worker 啟動時在這裡建 `worker.sock`（0660）；macOS 新檔沿用目錄的群組，所以只有 `alca-a` 與 `_alca` 連得到，其他成員連目錄都進不去。
3. **登入引擎。** 以該帳號完成供應商登入，例如 `sudo -u alca-a -H claude setup-token`；憑證留在該帳號的家目錄。
4. **寫 LaunchDaemon。** `/Library/LaunchDaemons/dev.alca.worker.a.plist`：`UserName` 設 `alca-a`、`ProgramArguments` 為 `/Library/Application Support/Alca/bin/alcad worker --member a --socket /Users/Shared/AlcaData/run/workers/a/worker.sock`、`RunAtLoad` 與 `KeepAlive` 為 true。`sudo launchctl bootstrap system /Library/LaunchDaemons/dev.alca.worker.a.plist` 載入。
5. **登記對應。** 在 `alca.toml` 的 `[[members]]` 寫應用使用者 ID、OS 帳號名、uid 與 socket 路徑。

**執行時的檢查。** coordinator 啟動時依 `alca.toml` 逐一連到每個 worker，用 `getpeereid` 取得對端 uid，必須等於登記的 uid；worker 也檢查對端是 `_alca`。任何一位不符或連不上，就把該成員標成不可用，派給他的工作回 `worker_unavailable`，絕不改用別的帳號或 coordinator 自己啟動引擎。

**真機要看到的證據**（[P2、P3](../TESTING.md#試點必測案例)）：`sudo launchctl print system/dev.alca.worker.a` 顯示 `username = alca-a`；引擎執行中 `ps -o user= -p <pid>` 是該成員帳號；`sudo -u alca-b cat` A 的家目錄或 socket 都失敗；停掉 B 的 worker 後，B 的工作回 `worker_unavailable`。

自動帳號與 ACL 佈建可在 M3 接 alca-helper；若改用其啟動能力，保留同一個 host／engine 介面及上述實機邊界。以下是加入後續能力的完整部署。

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
