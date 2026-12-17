# 基礎層（L1）

> 套件：`server/internal/foundation/<name>`
> 基礎層提供與業務無關的能力，被領域層與邊界層使用。基礎層的模組彼此獨立，只匯入標準函式庫與少量第三方套件。

---

## store

**職責**：提供 SQLite 連線、交易、遷移與備份。

**運作方式**
- 一個資料庫檔 `ALCA_DATA/db/alca.sqlite`，WAL 模式。
- **單一寫入協程**：所有寫入排進同一個佇列依序執行；讀取用連線池並行。這讓 SQLite 在多模組同時寫入時保持穩定，也讓寫入延遲可預測。
- **遷移**：每個領域模組在自己的套件內放 `schema/NNN_<描述>.sql`，表名以模組名為前綴（例如 `messaging_messages`）。store 啟動時依「模組層次 → 檔名序號」執行尚未執行的遷移，紀錄在 `store_migrations`。
- **交易**：提供 `Tx(ctx, func(tx) error)`。跨模組的一致性用事件與冪等處理達成，交易範圍保持在單一模組內。
- **備份**：用 SQLite online backup API 產生一致的快照，供 control 的備份流程使用。
- **完整性**：啟動時執行 `PRAGMA quick_check`；失敗時回報 control，由 Server App 引導還原。

**提供的操作**
```go
Open(path string, opts Options) (*DB, error)
(*DB) Read(ctx) *sql.DB                 // 讀取連線池
(*DB) Write(ctx, fn func(*sql.Tx) error) error  // 排入單一寫入協程
(*DB) Migrate(ctx, sets []MigrationSet) error
(*DB) Backup(ctx, dst string) error
```

**驗收重點**：同時 50 個寫入不出現 `SQLITE_BUSY`；遷移可重跑；備份檔可直接開啟。

---

## bus

**職責**：行程內的型別化事件匯流排，讓模組在「某件事發生後」各自反應，並確保誰發、誰聽都和 [contracts/events.md](../contracts/events.md) 一致。

**運作方式**
- 事件清單的唯一來源是 [contracts/events.md](../contracts/events.md)。對應的 Go 程式：
  - `bus/events.go`：每個事件一個常數與一個 payload 型別（只有 id 與小欄位）。
  - `bus/registry.go`：`Registry`，每個事件登記發出模組、訂閱模組、payload 型別。
  - `bus/registry_test.go`：解析 events.md 的表格，與 `Registry` 比對，不同就失敗。
- **模組拿到的是綁定名稱的用戶端**：`cmd/alcad` 為每個模組呼叫 `bus.For("<模組名>")`，模組只拿得到這個用戶端。`Publish` 檢查登記的發出者是自己，`Subscribe` 檢查自己列在訂閱者裡；不符合時回傳錯誤，測試與開發建置直接 panic。
- 發佈是非阻塞的：每個訂閱者有自己的有界佇列與處理協程，一個慢的訂閱者只影響自己。
- 同一事件類型對同一個訂閱者保持先進先出；不同事件類型各自有佇列與處理協程，不保證跨事件類型的處理順序。需要固定順序的發出者要在同一個 goroutine 依序同步 `Publish`，訂閱者仍以擁有者的資料表為準。
- 佇列滿時記錄警告並丟棄最舊的事件；需要可靠性的狀態都存在發出者的資料表，訂閱者可以從表裡補查。
- 事件帶 `id`、`ts`、`user_ids`（相關使用者，供 gateway 分流）。
- `Subscriptions()` 回傳目前實際註冊的 (模組, 事件)，給組裝測試比對登記表。

**提供的操作**
```go
For(module string) *Client                     // 組裝層使用
(*Client) Publish(ctx, ev Event) error
(*Client) Subscribe(types []EventType, handler func(ctx, Event), opts SubOptions) (Unsubscribe, error)
Subscriptions() []Subscription                 // 測試使用
```

**驗收重點**：慢訂閱者不拖慢發佈者；關閉時把佇列中的事件處理完（有逾時）；發佈或訂閱不在登記表上的組合會被拒絕；events.md 和 `Registry` 任何一處不同時測試失敗。

---

## audit

**職責**：只增不改、雜湊串鏈的稽核紀錄。凡是跨人存取、管理員查詢、授權變更、沙盒寫回、對外動作、政策與憑證變更、裝置配對與撤銷，都寫一筆。

**擁有的資料**
```
audit_log(id, ts, actor_kind[user|bot|system], actor_user_id, actor_bot_id, action,
          target_user_id, target_ref, detail_json, prev_hash, hash)
```

**運作方式**
- M1 就有 audit。交易不跨模組，所以各模組在自己的交易裡寫收據表（例如 Sharing 的交付與下載收據、Identity 的建帳號與停用），audit 以收據 ID 冪等匯入雜湊鏈；匯入漏掉時從來源模組補查，來源模組的收據仍是當下的原始證據。之後新增的跨人行為照同一機制加收據種類，不改 audit。M1 只提供 `Append`、`ListByTarget` 與 `Verify`；管理員的 `ListAll` 與查詢頁在 M3 加。
- `hash = SHA-256(prev_hash || 本列內容的正規化 JSON)`。`Verify` 從頭重算，可偵測任何竄改。
- 寫入走 store 的單一寫入協程，保證順序。
- 每次寫入發出 `audit.appended`，gateway 推給 `target_user_id` 的裝置，讓被查者即時看到。

**提供的操作**
```go
Append(ctx, Entry) error
ListByTarget(ctx, userID, cursor) ([]Entry, Cursor, error)
ListAll(ctx, filter, cursor) ([]Entry, Cursor, error)   // 管理員
Verify(ctx) (ok bool, firstBadID int64, err error)
```

**驗收重點**：修改任何一列後 `Verify` 能指出位置；每種需要稽核的動作都有對應的測試。

---

## vault

**職責**：機密的加密保存與讀取：API key、訂閱 token、Composio key、VAPID 私鑰、tsnet 狀態金鑰。

**運作方式**
- 每筆機密一個檔案 `ALCA_DATA/vault/<id>.bin`，以 XChaCha20-Poly1305 加密。
- 主金鑰：macOS 存在系統 Keychain（只有 `_alca` 可讀）；Linux 存在 root 擁有、`_alca` 可讀的 0400 檔案。
- 解密後的內容只存在記憶體中，用完即清除；log 與錯誤訊息中以 `vault:<id>` 代稱。

**提供的操作**
```go
Put(ctx, kind string, plaintext []byte) (Ref, error)
Get(ctx, Ref) (Secret, error)        // Secret 有 Use(func([]byte)) 與 Zero()
Delete(ctx, Ref) error
Rotate(ctx) error                     // 更換主金鑰並重新加密
```

**驗收重點**：資料目錄被複製走也無法解密；log 中搜不到任何機密原文。

---

## host

**職責**：把作業系統能力包成介面，讓領域層與平台無關。macOS 與 Linux 各一份實作。

**提供的介面**

```go
type Accounts interface {               // 實作：透過 alca-helper
    CreateUser(ctx, name string) (UnixUser, error)   // 冪等
    DisableUser(ctx, name string) error
    DeleteUser(ctx, name string) error
    SetACL(ctx, path string, acl ACL) error
    EnsureWorker(ctx, name string) error
    StopWorker(ctx, name string) error
}

type Spawner interface {                // 實作：alca-helper 的 worker.ensure + 該成員 worker 的 attempt
    Spawn(ctx, SpawnSpec) (Process, error)   // 以指定成員帳號啟動，取回事件流與取消
}

type FS interface {                     // 實作：直接系統呼叫
    Clone(ctx, src, dst string) error        // APFS clonefile / Linux reflink / 一般複製
    DiskUsage(ctx, path string) (Usage, error)
}

type Session interface {                // 實作：透過 alca-sessiond
    // 沙盒
    ContainerCreate(ctx, ContainerSpec) (ContainerID, error)
    ContainerExec(ctx, id, ExecSpec) (ExecResult, error)
    ContainerDestroy(ctx, id) error
    ContainerList(ctx) ([]ContainerInfo, error)
    // 瀏覽器
    BrowserStart(ctx, BrowserSpec) (BrowserEndpoint, error)
    BrowserStop(ctx, userKey string) error
    BrowserScreencast(ctx, userKey, tabID string) (FrameStream, InputSink, error)
}

type Platform interface {
    Info() PlatformInfo                      // OS、版本、架構、記憶體
}

// 成員家目錄與 worker socket 路徑規則的唯一來源
func MemberHome(dataRoot, name string) (string, error)            // ALCA_DATA/homes/<name>
func MemberWorkerSocketDir(dataRoot, name string) (string, error) // ALCA_DATA/run/workers/<name>
func MemberWorkerSocket(dataRoot, name string) (string, error)    // ALCA_DATA/run/workers/<name>/worker.sock
func WorkerIdentityFor(dataRoot, userID, unixName string, uid uint32) (WorkerIdentity, error)
```

**運作方式**
- 從 M1 起，`Accounts` 經由 unix socket 呼叫 alca-helper（唯一的 root 程序），格式見 [contracts/rpc.md](../contracts/rpc.md#alca-helper)。helper 建帳號、設 ACL，並按需啟動、停止各成員的 `alcad worker`；`_alca` 自己從不切換身分。
- `Spawner` 先請 helper `worker.ensure` 讓該成員的 worker 在線，再經 worker socket 送出 attempt；引擎、登入指令與 git 都由 worker 以成員 uid 執行，helper 不代開引擎。部署與檢查見 [server.md](../systems/server.md#成員帳號與-worker)。
- 成員家目錄與 worker socket 的組成只由 host 這組函式維護：`MemberHome` 組出 `ALCA_DATA/homes/<name>`，`MemberWorkerSocketDir`／`MemberWorkerSocket` 組出 `ALCA_DATA/run/workers/<name>` 與其中的 `worker.sock`，`WorkerIdentityFor` 以成員的 `alca-<name>`、uid 與資料根目錄建立含 `Home` 的 `WorkerIdentity`。helper 與 worker client 共用這組規則；領域模組不自行拼接這些路徑，engine 則透過注入的 `WorkerIdentities` 取得完整身分。
- `Session` 經由 unix socket 呼叫 alca-sessiond，格式見 [contracts/rpc.md](../contracts/rpc.md#alca-sessiond)。
- helper 的 RPC `name` 是未加前綴的短名稱；`alca-<name>` 由 helper 自己組出（[contracts/rpc.md](../contracts/rpc.md#alca-helper) 的命名規則），呼叫端不重複加前綴。M1 只啟用 Accounts、Workers、Logins、FS、store、bus、vault、audit；Session 留到 M5。
- 每個介面都有記憶體內的假實作（`hosttest`），讓領域模組的測試不需要真的建帳號或開容器。

**擴充點**：新的作業系統或新的容器／瀏覽器技術，就是在這裡多一份實作。

**驗收重點**：macOS 與 Linux 實作通過同一組介面測試；假實作與真實作通過同一組契約測試。

### worker 安全收尾

worker 依 [RPC](../contracts/rpc.md#worker-完整性與恢復) 在已驗證 uid 的連線綁定資料庫身分、保存 attempt 的 pid／核心啟動時間／世代與停止收據，重啟盤點程序組；未知或無法證明停止時回 worker_unavailable。frozen manifest 必須符合 coordinator 提供的可信 hash，啟動前及回收後驗證完整檔案樹。helper 逐段以 openat/O_NOFOLLOW 固定 fd，ACL 經繼承 fd 設定，chmod/chown 直接操作同一 fd。

`MemberAccess` 固定 fd 後只增加指定 uid 的存取；`osFS.MemberAccess` 與 Clone 可一併注入 files。`VerifyFrozenWorkspace` 是 files／worker 共用的 manifest 契約驗證入口。真程序回收以 `-tags host` 的 `TestHostRestartReclaimsRecordedProcess` 與 `TestHostRecoveryNeverSignalsReusedPID` 驗證；兩個成員帳號與真引擎的版本讀取／竄改失敗由 `hosttests.TestHostTwoMembersFrozenWorkspaceIntegrity` 驗證，缺部署、本人 session 或授權旗標只輸出 INFO／needs-host。

安全審查修正的驗證界線：第 2 項以祖先目錄置換測試確認 fd ACL 不會作用到外部檔案；第 5 項以重啟收據、pending 意圖與真程序 pid 世代測試確認不誤報 stopped；第 7 項測試資料庫身分綁定且拒絕換人；第 8 項測試 files 真 SQLite／FS 產物通過 worker 的完整驗證，並清除繼承寫入 ACL；第 9 項測試啟動前／收尾後竄改失敗與 supervisor 不提交回答；第 10 項測試單檔上傳回傳包含該檔的完整版本。需要 Unix socket 與兩個帳號的案例在受限沙盒可能略過，不能把略過當真機 PASS。

### M6 離線快照

store.SnapshotFile 只讀開啟來源，使用 modernc SQLite online backup API 分頁複製到私有暫存目錄的新檔。store.VerifySnapshot 使用 immutable 唯讀連線獨立驗證主檔的 integrity_check 與 foreign_key_check。呼叫者須先協調其他檔案的寫入並保護來源與暫存目錄。

### M7 Linux 本機身分（僅 alca_m7 建置）

Linux 以連線上的 SO_PEERCRED 取有效 UID、GID，再由 SO_PEERGROUPS 取建立連線當時的附加群組。Peer.Groups 包含主要群組，供 control 原有的管理群組判斷使用。只接受已連線的 Unix stream。無法取得完整憑證時拒絕，不依賴 RPC 自報、PID 查詢或重新查詢目前的群組成員。要求同一主機使用者命名空間與支援 SO_PEERGROUPS 的核心。預設建置仍使用 not_available。

### M7 systemd worker 隔離演練

僅 Linux alca_m7 版本的 helper 在固定資料根目錄與服務 UID 符合時接受兩個預先佈建的測試成員 m7test-a、m7test-b。啟動另需 root 管理的 /etc/alca/linux-worker-drill 空檔。只允許固定 systemctl start、stop 與固定單元名稱。停用演練旗標後仍可停止這兩個測試 worker。user.create、user.disable 與 ACL 仍不提供 Linux 佈建功能。不得在正式環境使用測試帳號。

### M7 Linux vault 主金鑰（僅 alca_m7 建置）

主機管理者另行提供 /etc/alca/vault.key，root 擁有、0400、單一連結、32 個原始位元組。一般 _alca 程序無法直接開啟。只有 alcad.service 使用 systemd OpenFile 將名為 alca-vault 的唯讀描述符交給 coordinator。coordinator 不接受路徑或金鑰參數，逐層以 O_PATH、O_NOFOLLOW 驗證固定路徑、擁有者及模式，確認檔案與描述符的裝置和 inode 相符後才讀取。每次讀取都重驗，變更即拒絕；換鑰涉及既有機密的遷移，不能直接替換檔案。不得將主金鑰交給 helper 或 worker。
