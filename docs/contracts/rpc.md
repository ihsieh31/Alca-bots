# 契約：本機 RPC

本機程序之間都用 unix socket，訊息格式是長度前綴的 JSON（4 bytes 大端序長度 + JSON）。請求帶 `id`、`method`、`params`；回應帶 `id`、`result` 或 `error{code, message}`。

命名規則：`params.name` 一律是自訂的短名稱（未加前綴的 `name`），例如 `b`、`alice`。helper 自己組出 OS 帳號 `alca-<name>`、服務名稱、socket 目錄與 LaunchDaemon 標籤；呼叫端不得傳入 `alca-b` 或重複加上 `alca-` 前綴。`user.create` 與 `user.disable` 皆依此規則；重送同 `name` 是冪等。

## 成員 worker

每位成員一個 `alcad worker`，執行在該成員的 uid 下；有工作或登入時才由 alca-helper 的 `worker.ensure` 啟動，閒置 120 秒自行退出（部署見 [server.md](../systems/server.md#成員帳號與-worker)）。引擎、訂閱登入指令與 git 都由 worker 執行，helper 不代開。`bundle` 寫進該次嘗試自己的私有目錄，不寫回共用工作區。每位成員的 socket 目錄由 helper 建立且限制連線者；Coordinator 以 Identity 記的 `unix_uid` 驗證 worker，worker 驗證對端是 `_alca`。RPC 只傳選定 adapter 可以辨識的參照；worker 依自己配置解析工作區，不由其他使用者或模型決定 OS 身分或啟動參數。

| method | params | result / 行為 |
|---|---|---|
| `worker.status` | user_id | 啟動版本、成員識別、活動 attempt；在允許啟動新嘗試前用於釐清程序狀態。 |
| `worker.start` | user_id、run_id、attempt_id、input_snapshot_id、workspace_version、manifest_sha256、bundle、model、token?、resume_ref? | worker 驗證參照後啟動已設定的引擎，同一已接受的 attempt 重送返回原狀態；標準事件沿同連線回傳。 |
| `worker.cancel` | user_id、run_id、attempt_id | 通知引擎並收回程序組，回報「終止中／已停止」；連線失效也收回所屬嘗試。 |
| `worker.login` | user_id、engine、login_id | 在虛擬終端以成員帳號執行該引擎的訂閱登入指令，沿連線回傳授權網址並接收使用者貼回的代碼；結果由 credentials 存入 vault 或成員自己的設定目錄。同一 login_id 重送返回原狀態。 |

## alca-helper

socket：`/var/run/alca/helper.sock`（root 擁有，只允許 `_alca` 連線，以 `getpeereid` 檢查）。M1 起就有。helper 不以別的帳號代開任意程序；以成員身分執行的都是該成員的 worker。後面階段加新 method（例如 M4 的 `_alca_guest`）；helper 屬於[核心機制](../STAGES.md#核心機制)，改既有 method 的參數與語意要先經使用者核准。

| method | params | result | 說明 |
|---|---|---|---|
| `user.create` | name（未加前綴） | uid, home | 冪等。建立 `alca-<name>`（隱藏、不可登入、群組 alca-users）、家目錄 0700 與 `_alca` 的 ACL、worker socket 目錄（`alca-<name>:_alca` 0750），寫入並載入該成員的 worker 服務設定（不自動啟動、不常駐）。已存在且設定一致時回原 uid |
| `user.disable` | name | — | 停止 worker、停用帳號登入與 worker 服務；家目錄保留 |
| `user.delete` | name, archive_to | — | 封存家目錄後刪除帳號 |
| `acl.set` | path, entries | — | 只接受 `ALCA_DATA` 下的路徑 |
| `worker.ensure` | name | pid | 讓該成員的 `alcad worker` 在線（macOS `launchctl kickstart`、Linux `systemctl start`）；已在跑直接回成功 |
| `worker.stop` | name | — | 停止該成員的 worker；用於停用與升級 |
| `ping` | — | version | |

## alca-sessiond

socket：`ALCA_DATA/run/sessiond.sock`（主控台帳號擁有，只允許 `_alca` 連線）

| method | params | result |
|---|---|---|
| `container.create` | image, mounts[{host, guest, rw}], cpus, memory_mb, disk_gb, network | container_id |
| `container.exec` | container_id, cmd, env, cwd, timeout_s | exit_code, stdout, stderr, truncated |
| `container.destroy` | container_id | — |
| `container.list` | — | [{container_id, created_at, labels}] |
| `browser.start` | user_key, data_dir | endpoint, pid |
| `browser.stop` | user_key | — |
| `browser.list` | — | [{user_key, pid, started_at}] |
| `browser.screencast.open` | user_key, tab_id | stream_id（之後以同一連線傳送畫面與輸入） |
| `browser.screencast.input` | stream_id, event | — |
| `browser.screencast.close` | stream_id | — |
| `ping` | — | version, session_user |

`browser.start` 的 `endpoint` 格式依 S1 結果定案。

## browser shim

socket：`ALCA_DATA/run/browser.sock`（`_alca` 擁有，群組 alca-users 可連；由 mcp 邊界層服務）

| method | params | result |
|---|---|---|
| `attach` | run_token | route（shim 用來執行真正的 ego-browser 的轉接資訊） |
| `touch` | run_token | — |
| `handoff` | run_token, tab_id, url | handoff_id |

## control

socket：`ALCA_DATA/run/control.sock`（群組 `admin` 可連）

| method | params | result |
|---|---|---|
| `bootstrap.status` | — | 各步驟完成與否 |
| `bootstrap.tailnet_login` | — | login_url |
| `bootstrap.create_owner` | name, display_name | user_id, invite_code, expires_at |
| `health` | — | 各元件狀態（alcad、helper、sessiond、tsnet、ego lite、container、Claude Code） |
| `metrics` | — | 程序 RSS／CPU、執行數、佇列長度、沙盒數、瀏覽器實例數、磁碟 |
| `logs.tail` | module?, level?, follow | 串流 |
| `backup.now` / `backup.list` / `backup.restore` | … | … |
| `upgrade.prepare` / `upgrade.commit` | version | 狀態 |
| `config.get` / `config.set` | key, value | … |

## Web UI ↔ Mac 外殼（bridge）

Web UI 透過 `window.alcaBridge` 使用原生能力；在瀏覽器（PWA）中由 `web/src/bridge/web.ts` 提供同名的網頁版實作。

| 方法 | 說明 | PWA 的對應 |
|---|---|---|
| `platform()` | `"macos"` 或 `"web"` | — |
| `token.get()` / `token.set(t)` / `token.clear()` | 裝置 token（Keychain） | IndexedDB |
| `notify(n)` | 原生通知 | Service Worker 通知 |
| `badge(count)` | Dock 未讀數 | App Badging API |
| `saveFile(name, url)` | 下載到使用者選的位置 | 瀏覽器下載 |
| `pickFiles()` | 開啟檔案選擇 | `<input type=file>` |
| `openExternal(url)` | 用系統瀏覽器開啟 | `window.open` |
| `setBackgroundMode(on)` | 關窗後常駐選單列 | — |
| `onDeepLink(cb)` | `alca://` 連結 | — |

### worker 完整性與恢復

通過雙向 peer uid 驗證後，每個請求都帶 `user_id`（包含 `worker.status`），worker 綁定資料庫 `usr_…` 身分；worker 不用 OS 帳號代替應用身分，首次綁定後不得換人。`worker.start` 必帶 `manifest_sha256`，由 coordinator 向 files.Workspace 取得可信值；worker 在啟動前及程序組回收後都驗證 manifest 原始位元組、version、每個檔案的大小與 SHA-256，拒絕 symlink、特殊檔案與清單外檔案。

worker 在自己的 `.alca/worker-state/` 先同步寫入 attempt 意圖，再記錄 pid、核心啟動時間與世代；重啟先盤點並收回相同程序身分的舊程序組。pid 已重用且原程序組不存在才可確認舊程序停止；缺紀錄、紀錄損毀、啟動窗口未取得 pid 或無法確認程序組清空，一律回 `worker_unavailable`。完成與取消須保留已停止的收據，未知 attempt 不回 `stopped`。

helper 的 ACL 操作從 `/` 開始逐段 `openat(O_NOFOLLOW)`，固定目標 fd；macOS chmod 只使用繼承的 fd（`/dev/fd/3`），不重開原路徑。目錄的擁有者與 mode 使用同一 fd 的 fchown/fchmod，避免檢查與操作間的路徑置換。

### 選用：Claude Code 原生狀態（未切換登入流程）

`worker.auth_status` 沿用 worker 雙向 UID 驗證，並要求內部 `user_id` 符合啟動時已可信綁定的 WorkerIdentity.UserID，params 僅允許該欄位。回應 result 僅有 `{"state":"logged_in"}`、`{"state":"logged_out"}` 或 `{"state":"unverified"}`。未啟用時回 not_available。只允許已授權的本人路徑使用由身分目錄解析的 WorkerIdentity。不得傳遞外部帳號識別、金鑰、授權碼、原始輸出或任意命令。未加 HTTP、UI 或自動執行入口。

未預先綁定、只有其他 RPC 學到的 ID 或 ID 不符時，在子程序啟動前拒絕，呼叫端僅見 unverified。每條連線至多一個進行中的查詢。原有讀取迴圈繼續處理 frame，回應以請求 ID 配對。連線中斷、worker 關閉或五秒逾時會取消查詢。查詢使用獨立的程序組，沿用 worker 程序身分核對與 TERM、KILL 清理，分別等待 250 毫秒與一秒；無法確認終止時不回登入成功。範圍限於同一程序組，無法保證自行脫離程序組的子程序。未接入任何產品呼叫端。
