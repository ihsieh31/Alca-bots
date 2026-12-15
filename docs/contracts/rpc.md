# 契約：本機 RPC

本機程序之間都用 unix socket，訊息格式是長度前綴的 JSON（4 bytes 大端序長度 + JSON）。請求帶 `id`、`method`、`params`；回應帶 `id`、`result` 或 `error{code, message}`。

## 成員 worker

試點以 launchd 將同一個 `alcad worker` 執行在該成員的 uid 下（設定步驟見 [server.md](../systems/server.md#兩位成員的-worker-怎麼以不同-os-帳號啟動)）。`bundle` 寫進該次嘗試自己的私有目錄，不寫回共用工作區。每位成員的 socket 由主機配置且限制連線者；Coordinator 驗證 worker UID，worker 驗證對端是 `_alca`。RPC 只傳選定 adapter 可以辨識的參照；worker 依自己配置解析工作區，不由其他使用者或模型決定 OS 身分或啟動參數。

| method | params | result / 行為 |
|---|---|---|
| `worker.status` | — | 啟動版本、成員識別、活動 attempt；在允許啟動新嘗試前用於釐清程序狀態。 |
| `worker.start` | run_id、attempt_id、input_snapshot_id、workspace_version、bundle、resume_ref? | worker 驗證參照後啟動已設定的引擎，同一已接受的 attempt 重送返回原狀態；標準事件沿同連線回傳。 |
| `worker.cancel` | run_id、attempt_id | 通知引擎並收回程序組，回報「終止中／已停止」；連線失效也收回所屬嘗試。 |

## alca-helper

socket：`/var/run/alca/helper.sock`（root 擁有，只允許 `_alca` 連線，以 `getpeereid` 檢查）

| method | params | result | 說明 |
|---|---|---|---|
| `user.create` | name | uid, home | 建立 `alca-<name>`（隱藏、不可登入、群組 alca-users），建立家目錄 0700 與 `_alca` 的 ACL |
| `user.delete` | name, archive_to | — | 封存家目錄後刪除帳號 |
| `acl.set` | path, entries | — | 只接受 `ALCA_DATA` 下的路徑 |
| `spawn` | user, exe, args, env, cwd, rlimits | pid；stdio 以 SCM_RIGHTS 傳回 | `exe` 限白名單：`claude`、`codex`（含登入子指令）、`git`（建立 worktree 用） |
| `signal` | pid, sig | — | 只能對 helper 啟動過的程序 |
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
