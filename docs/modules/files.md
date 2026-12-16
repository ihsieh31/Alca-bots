# files

> 層：L2 ｜ 層次：2 ｜ 套件：`server/internal/domain/files`
> 匯入：identity ｜ 被誰使用：bots、sandbox、sharing、contextpack、gateway、mcp

## 職責
管理每位使用者的家目錄配置與檔案操作：建立家目錄、解析邏輯路徑、讀寫與上傳下載、APFS 複製、投遞到 inbox、建立 git worktree、檔案索引。

M1 的上傳是 `PUT /api/v1/files?path=<logical>`，body 用 `application/octet-stream`、單檔 ≤ 100MB；`workspace/` 上傳完成時以內容位址建立不可變的 frozen version 並回含 `workspace_version` 的 `FileEntry`，引擎只拿這個版本，`chmod` 不算固定（[Client API](../contracts/client-api.md#m1-的手機-web-契約)）。`GET /deliveries/{id}?name=<manifest中的顯示名>` 一次回一個依 `Delivery.files` manifest 選擇的檔案。首次載入 Web UI 的 JS＋CSS gzip ≤ 200KB。

## 擁有的資料
```
file_index(user_id, path, size, mtime, sha256, area[workspace|library_private|library_team|inbox], indexed_at)
```
家目錄的檔案本身。配置是一份契約：[contracts/file-layout.md](../contracts/file-layout.md)。

## 提供的操作
```go
EnsureHome(ctx, userID) error                         // 訂閱 user.created 時呼叫
EnsureBotFiles(ctx, userID, botID) error               // 建立 bot 目錄與預設 persona.md、memory.md；既有內容不覆寫
Resolve(ctx, userID, logical string) (HostPath, Area, error)
List(ctx, p Principal, ownerID, path) ([]FileEntry, error)
Open(ctx, p Principal, ownerID, path) (io.ReadCloser, error)
Write(ctx, p Principal, ownerID, path, r io.Reader) error
Upload(ctx, p Principal, dest, r io.Reader, size int64) (FileEntry, error)
MoveToTeam / MoveToPrivate(ctx, owner Principal, path) error     // 能力 visibility.set
Clone(ctx, srcUser, srcPath, dstDir string) error                // 給 sandbox、sharing
StageDelivery(ctx, fromUser, toUser, requestID string, paths []string) ([]FileHash, error)  // 冪等
PublishDelivery(ctx, toUser, requestID string) error
DiscardDelivery(ctx, toUser, requestID string) error
OpenDelivery(ctx, toUser, requestID, name, wantSHA256 string) (io.ReadCloser, error)
PrepareGuestDir(ctx, ownerID) (dir string, cleanup func(), error)
CreateWorktree(ctx, userID, repo, taskID string) (dir string, cleanup func(), error)
```

## 事件
- 發出：`file.delivered`、`file.visibility_changed`
- 訂閱：`user.created`（建立家目錄）

## 需要注入的介面
```go
type Authorizer interface {        // sharing 實作
    CanRead(ctx, p Principal, ownerID, path string) (bool, Reason)
}
```

## 運作方式
- **授權**：`List`、`Open` 在呼叫者不是擁有者時詢問 `Authorizer`；擁有者讀自己的檔案直接放行。
- **路徑安全**：`Resolve` 正規化路徑、展開符號連結後，確認結果仍在擁有者的家目錄內。
- **複製**：macOS 用 `clonefile`（瞬間完成、寫時複製、不佔額外空間）；Linux 用 reflink，不支援時退回一般複製。
- **投遞**（M1 起）：`StageDelivery` 在核准前把選定的檔 clone 到收件者的 `inbox/<from>/<request_id>/` 暫存區並回傳雜湊；`PublishDelivery` 在 Sharing 提交核准後把它改成正式、唯讀、屬於收件者帳號；`DiscardDelivery` 清掉沒核准的暫存。三者都冪等，重啟時由 Sharing 依自己的狀態補做。
- **檔案權限**：家目錄屬於 `alca-<name>`（0700），`_alca` 透過 ACL 讀寫，所以 alcad 能服務 UI 的檔案瀏覽，而成員之間互相讀不到。
- **索引**：以 FSEvents（macOS）／inotify（Linux）增量更新 `file_index`，供 UI 列表、搜尋與 sharing 的團隊可見清單使用。
- **大小**：上傳單檔 ≤ 100MB。

## 擴充點
- 可續傳的大檔上傳。
- 版本紀錄：以 APFS 快照或 git 為 `library/` 做版本。

## 驗收重點
- 路徑穿越、符號連結、`..`、絕對路徑的測試全部解析回家目錄內或回傳錯誤。
- clonefile 1GB 目錄 ≤ 1 秒。
- 投遞的檔案在收件者帳號下可讀、不可寫。

### frozen 版本契約

單檔上傳凍結整個 workspace 目錄。files 在版本目錄寫入與資料庫相同的 manifest.json（含空清單），保留該名稱並驗證複本內容；既有版本也要核對磁碟 manifest 與內容，不能僅因目錄存在就回成功。成員的讀取／穿越與 attempt 寫入權依 [file-layout](../contracts/file-layout.md#frozen-workspace-與-worker-狀態) 以本人 ACL 配置，不對群組開放。

Library 的檔案系統依賴若提供 `MemberAccess(ctx,path,uid,writable)`，會與 Clone 一起注入權限操作；正式 `host.NewFS()` 提供真 ACL 實作，未提供時使用 host 的正式權限操作。應用層替身可替換此 OS 邊界；真帳號權限仍由 hosttests 驗證。
