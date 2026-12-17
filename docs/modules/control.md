# control

> 層：L3 邊界層 ｜ 套件：`server/internal/edge/control`
> 匯入：L2 模組（只呼叫公開介面）、L1 ｜ 對外：`ALCA_DATA/run/control.sock`

## 職責
Server App 與 alcad 之間的本機控制介面：首次設定、健康狀態與指標、log、備份與還原、升級協調。

## 提供的操作
格式見 [contracts/rpc.md](../contracts/rpc.md#control)。
```
bootstrap.status / bootstrap.tailnet_login / bootstrap.create_owner   首次設定
health                                                                 各元件狀態
metrics                                                                記憶體、CPU、執行數、沙盒數、瀏覽器實例數、佇列
logs.tail(module?, level?)                                             即時 log
backup.now / backup.list / backup.restore(id)                          備份與還原
upgrade.prepare / upgrade.commit                                       升級前排空執行、升級後檢查
config.get / config.set                                                alca.toml 的可調項目
```

## 事件
- 發出：—
- M1 訂閱：無。完整平台保留訂閱 `browser.instance_started`、`browser.instance_stopped`（更新瀏覽器實例數指標，M5），見 [contracts/events.md](../contracts/events.md#m1-啟用的事件)。

## 運作方式
- socket 權限：群組 `admin`（macOS 管理員）可連，對端以 `getpeereid` 確認。
- M1 只啟用 `bootstrap.status`、`bootstrap.create_owner`、`health` 與 `logs.tail`；`bootstrap.tailnet_login` 由 Tailscale Serve 取代，`backup.*`、`upgrade.*`、`config.*` 留到 M5／M6，未啟用操作回 `not_available`，不用成功的假實作代替。
- **首次設定**：
  1. M1 由伺服器管理者先設定 Tailscale Serve 指向 gateway 的 loopback listener；control 不回 tsnet 登入網址。
  2. 建立擁有者帳號：呼叫 `identity.CreateUser` 並 `IssuePairCode(invite)`，把邀請碼回給 Server App 顯示。
- **備份**：
  - store 的一致性快照；
  - 家目錄與 browser 資料目錄的增量複製到設定的目的地；
  - 每日 03:30 自動執行，保留 7 份。
- **還原**：停止接受新執行 → 還原資料庫與檔案 → 重新啟動。
- **升級**：`prepare` 停止接受新執行並等待執行中的回合結束（最多 10 分鐘，之後標為 interrupted）→ Server App 換檔 → `commit` 做健康檢查。

## 驗收重點
- 從零安裝到第一台裝置配對完成 ≤ 15 分鐘（GOALS M6）。
- 備份檔可以在另一台主機還原並正常啟動。

### M6 離線復原演練（未接入 M1）

[演練工具](../../verify/m6/README.md) 以 SQLite online backup API 取得資料庫、以內容雜湊重用未變更的檔案，保留最近七份。還原必須提供另存的清單摘要，只能輸出到全新目錄。這是可攜資料驗證，尚未接上 control、排程、帳號與 ACL 重建或服務切換。

### M6 管理員離線入口（僅 alca_m6 建置）

獨立的 alca-maintenance 只提供 backup 與 verify。它使用目前程序的真實 OS 群組及既有 isAdminPeer 判斷，admin 群組不存在、root、setuid/setgid 或無管理權限都拒絕。來源與備份庫只允許使用操作者指定的私有演練目錄內固定路徑，實際格式見 [演練工具](../../verify/m6/README.md)。不連線執行中的 alcad，不開啟控制服務，不改 M1 RPC。
