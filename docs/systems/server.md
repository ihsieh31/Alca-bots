# 系統：Server

> 程式碼：`server/`（Go module）　產出：`alcad`、`alca-helper`、`alca-sessiond`、`ego-browser`（shim）

## M1 的部署

M1 就用最終的帳號模型：`alcad` 以 `_alca` 執行；`alca-helper` 是唯一的 root 程序，負責建帳號、設 ACL、啟動與停止成員 worker；引擎由各成員自己的 worker 以成員 uid 開。對外 HTTPS 由 Tailscale Serve 轉到 gateway 的 127.0.0.1 listener，不用 `tsnet` 或 node binding；`alca-sessiond`、ego lite、沙盒與 Web Push 留到 M5。之後的階段加新的 helper 操作與新的部署元件；這套邊界屬於[核心機制](../STAGES.md#核心機制)，改動既有行為要先經使用者核准。M0 選定引擎與核准見 [DECISIONS](../DECISIONS.md#階段切換與-M0-選定引擎)。

在部署用 Mac 的乾淨 checkout 執行 `make bundle-m1`，產物在 `dist/`。這會用 lockfile 安裝 Web 相依、建置並嵌入手機介面，再編譯 `alcad` 與 helper。封包只含兩個執行檔、設定產生器、版本資訊、範例設定及 LaunchDaemon 範本；不包含帳號、憑證或現有資料。封包是安裝材料，不會自己建立帳號或啟動服務。

管理者可先用封包中的 `bin/prepare-m1.py`（Python 3.9+）產生候選設定，不直接寫入系統目錄。用 `id -u _alca` 和主機管理群組的實際 GID 填入參數；`--output` 是尚不存在的私有暫存目錄。產出的 `alca.toml` 與兩份 plist 以 `/Library/Application Support/Alca` 為安裝根目錄，與 helper 產生成員 worker 的路徑一致。核對後再由管理者安裝。

1. 安裝程式建立 `_alca` 服務帳號，用 LaunchDaemon 啟動 `alcad`（`_alca`，KeepAlive）與 `alca-helper`（root）。只有 `_alca` 持有應用 SQLite、vault 與 audit；成員的引擎登入資料由各成員帳號或 vault 保存。
2. 主機管理者在終端機以 `alcad` 的 control socket 建立擁有者（`bootstrap.create_owner`），取得擁有者的一次性開通碼。
3. Tailscale Serve 以真 tailnet HTTPS 將手機請求轉到 `alcad` 的 loopback listener；應用身份與房間、交付權限由 Identity 與領域模組檢查。
4. 擁有者或管理員在手機 Web 的「成員」頁新增成員並發開通碼。Identity 透過 helper 佈建該成員的 OS 帳號、家目錄與 worker 設定（下節），不需要主機管理者手動建帳號。
5. 成員開通後在手機完成引擎的訂閱登入；登入指令由該成員的 worker 執行。

### 成員帳號與 worker

`alcad` 不是 root，也不 `sudo`，所以它自己無法用別的帳號開程序。這件事交給 `alca-helper`，helper 只接受 `_alca` 的連線，只做 [RPC 契約](../contracts/rpc.md#alca-helper) 列出的操作。

**建帳號（`user.create`，冪等）。** 建立標準（非管理者）帳號 `alca-<name>`，加入群組 `alca-users`，隱藏、不給登入 shell；家目錄 `ALCA_DATA/homes/<name>`（0700），給 `_alca` 讀寫 ACL；建 worker socket 目錄 `ALCA_DATA/run/workers/<name>`（`alca-<name>:_alca`，0750）；寫入該成員的 LaunchDaemon `dev.alca.worker.<name>`（`UserName` 為 `alca-<name>`，`RunAtLoad` 與 `KeepAlive` 都是 false），只載入不啟動。Linux 用 `alca-worker@<name>.service`（`User=alca-<name>`）。實際旗標以 M1 真機結果寫回本節。

**按需啟動（`worker.ensure`／`worker.stop`）。** 有工作或登入時，`alcad` 請 helper `worker.ensure`，helper 用 `launchctl kickstart` 啟動該成員的 worker；已在跑就直接回成功。worker 閒置 120 秒自行退出，所以沒有工作時常駐的成員程序是 0。`worker.stop` 用於停用成員與升級。

**執行時的檢查。** worker 在自己的 socket 目錄建 `worker.sock`（0660）；macOS 新檔沿用目錄的群組，所以只有該成員與 `_alca` 連得到，其他成員連目錄都進不去。coordinator 用 `getpeereid` 取得對端 uid，必須等於 Identity 記的 `users.unix_uid` 且使用者是 `active`；worker 也檢查對端是 `_alca`。不符或連不上時，該成員的工作回 `worker_unavailable`，絕不改用別的帳號或由 coordinator 自己開引擎。

**停用成員（`user.disable`）。** Identity 先標 `disabled` 並撤銷 session，orchestrator 取消該成員進行中的 run（`user_disabled`），收尾後 helper 停止 worker、停用帳號登入與 LaunchDaemon；家目錄保留，刪除另走 `user.delete`。

**真機要看到的證據**（[H1–H3、P2、P3](../TESTING.md#m1-必測案例)）：新增成員後 `dscl . read /Users/alca-b` 有帳號、家目錄權限 0700 且帶 `_alca` ACL；閒置時 `pgrep -u alca-b alcad` 沒有結果，送出工作後出現、閒置 120 秒後消失；引擎執行中 `ps -o user= -p <pid>` 是該成員帳號；`sudo -u alca-b cat` A 的家目錄或 socket 都失敗；停用 B 後 B 的 run 被取消、worker 停止、B 的手機 session 失效。

以下是所有階段都加入後的完整部署。

## 組成

| 執行檔 | 角色 | 執行身分 | 啟動方式 | 常駐記憶體目標 |
|---|---|---|---|---|
| `alcad` | 主程式：邊界層 + 領域層 + 基礎層 | `_alca` | LaunchDaemon（KeepAlive） | ≤ 60MB |
| `alca-helper` | 需要 root 的少數操作：建帳號、ACL、啟動與停止成員 worker | root | LaunchDaemon | ≤ 10MB |
| `alca-sessiond` | 需要桌面工作階段的操作：Apple container、ego lite 實例、分頁 screencast | 主控台帳號 | LaunchAgent | ≤ 30MB |
| `ego-browser`（shim） | 放在成員 PATH 上，把 bots 的瀏覽器呼叫交給 alcad | 呼叫者（`alca-<name>`） | 每次呼叫 | — |

另外由這個系統管理、但不屬於本 repo 的程式：Claude Code、Codex（內附）、ego lite、Apple `container`。版本記在 `version.json`。

## 系統帳號

| 帳號 | 類型 | 用途 |
|---|---|---|
| `_alca` | 隱藏服務帳號 | 執行 alcad；透過 ACL 讀寫所有成員家目錄 |
| `alca-<name>` | 每位成員一個，隱藏、不可登入，群組 `alca-users`；M1 起由 alca-helper 建立 | 執行該成員的 `alcad worker` 與所有 bots 的引擎程序 |
| `_alca_guest` | 隱藏服務帳號（M4 由 helper 新增） | 執行訪客問答 |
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
   3. 各模組從自己的資料表恢復狀態（identity 補做 provisioning 的帳號、orchestrator 標記 interrupted、sharing 補做未公開的交付、scheduler 計算下次觸發、sandbox 與 browser 對帳）；成員 worker 不在這裡啟動，有工作才由 helper 啟動；
   4. gateway 開始監聽 loopback，由 Tailscale Serve 提供對外 HTTPS（完整平台的 tsnet 監聽留到後續階段）。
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

### M7 systemd 離線封裝

[packaging/linux](../../packaging/linux/) 產生 coordinator、helper 與兩個固定演練 worker 的 systemd 單元封裝，未接入 M1 建置、安裝或開機流程。以 root 管理 /run/alca，helper 建立 root:_alca 0660 的 helper.sock。coordinator 使用 _alca，僅允許寫入 /var/lib/alca 與私有暫存空間。兩個單元都需要 /etc/alca/linux-host-ready，封裝不提供該檔。Linux 的帳號、worker、socket 對端驗證與金鑰管理完成前不得啟用。

M7 Linux 以 `-tags alca_m7` 額外建置。該版本 alcad 只讀取 /etc/alca/alca.toml，從 / 逐層以檔案描述符開啟，要求 root 擁有、其他人不可寫、不可為符號連結。設定檔為單一連結的普通檔，最大 64 KiB，無未知欄位。固定資料、helper 與引擎路徑，service_uid 須與 _alca 一致，admin_gid 不可為零、服務主群組或保留的無效群組，關機等待時間須短於單元逾時。設定檔僅含非機密設定，須讓 worker 可讀。這些限制不會修改預設 M1 建置。
