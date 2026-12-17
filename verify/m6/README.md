# M6 離線備份與復原演練

唯一實作是 Go 的 [control/recovery](../../server/internal/edge/control/recovery) 與 [store](../../server/internal/foundation/store/snapshot.go)。使用專案指定的 Go，在 Linux 或 macOS 以非 root 帳號操作。Python 只用於 CLI 整合測試。未接入 M1 的 alcad、control socket 或排程。

## 操作

選用受信任且加密的本機磁碟，備份庫必須由操作者獨佔，與資料來源分開，兩者都使用沒有符號連結的實際絕對路徑。所有上層目錄也須受信任。資料包含私人檔案、登入資訊與 vault 密文，工具本身不加密。先停止其他寫入者，確保沒有成員或程序能修改來源樹和備份庫。資料庫可保持開啟，跨檔案與資料庫沒有共同交易。禁止直接對可被其他帳號變更的家目錄執行。

```sh
cd server
go build -o ./alca-recovery ./cmd/alca-recovery
mkdir -m 700 /private/path/archive
./alca-recovery /private/path/archive create /private/path/AlcaData
./alca-recovery /private/path/archive list
./alca-recovery /private/path/archive verify ID SHA256
./alca-recovery /private/path/archive restore ID SHA256
```

將 create 輸出的 UTC ID 與 SHA256 另存於可信位置，再代入最後兩行。摘要只能驗證與原始收據相符，不能用不可信備份自行重算收據。list 僅列候選 ID。verify 與 create 會在備份庫內暫時重建一整份資料並驗證，請預留足夠空間。restore 在同一備份庫以不可覆寫的原子改名發布 restored-ID，任何既有目標都會令操作失敗。檔案系統須支援硬連結、目錄鎖與排他改名。沒有斷電耐久性保證。

## 格式與限制

- 快照目錄含空的 .alca-recovery 標記、UTF-8 manifest.json（上限 64 MiB）與以小寫 SHA256 命名的內容。收據摘要涵蓋原始清單位元組。清單為 `[id, {path: null | [sha256, owner_mode]}]`，null 表目錄。拒絕重複鍵、絕對路徑、向上跳脫和非允許的頂層目錄。ID 格式為 UTC 年月日、T、時分秒與六位微秒、Z。
- 每份含 db/alca.sqlite、homes 及存在的 browser、vault、runs。排除暫存、socket、備份與主機設定。來源樹遇到符號連結、硬連結或特殊檔案會中止。使用 SQLite online backup、integrity_check 與 foreign_key_check。
- 每次完整讀取，未變動的內容以硬連結重用前一份已核對的資料。每份可獨立複製，請勿就地編輯。成功發布後保留最近七份，若清理失敗仍輸出已發布收據並回報錯誤。共用磁碟區損壞可能影響多份。還原目錄不參與清理。
- 還原只供驗證，目錄 0700，檔案 0600 並保留擁有者執行位元（受 umask 限制）。未重建 UID、ACL、延伸屬性、金鑰、服務或主機設定。禁止直接切入正式環境。03:30 排程、control 整合、異機啟動與 Mac App 仍待主機驗收。

在 repo 根目錄執行 `go -C server test ./internal/foundation/store ./internal/edge/control/...` 和 `python3 -B -m unittest discover -s verify/m6 -v`。後者建置並執行真實 CLI，只建立暫時測試資料。

## 管理員維護演練（選用 alca_m6）

這是限定合成資料的離線入口。以非 root 的 admin 群組成員操作，權限取自 OS 與程序的主要及附加群組，無法從命令列指定 UID、GID 或略過檢查。找不到 admin 群組時拒絕。這項檢查限定此入口；原本 alca-recovery 的私有目錄檢查仍維持原狀。兩個工具都不需啟動 alcad。

從 repo 根目錄另行建置與測試：

```sh
go -C server build -tags alca_m6 -o ./alca-maintenance ./cmd/alca-maintenance
go -C server test -race -tags alca_m6 ./cmd/alca-maintenance ./internal/edge/control/...
```

選定專用的本機測試空間，ROOT 必須是已解析、不含符號連結的絕對路徑。ROOT、archive、fixture 以及下列內容全部由操作者獨佔（目錄 0700、檔案 0600），且在同一檔案系統。macOS 要求 MNT_LOCAL；Linux 僅接受 ext、XFS、Btrfs、tmpfs 或 overlayfs。操作者仍須確認底層磁碟為本機、沒有遠端掛載或額外 ACL，並在執行期間停止寫入。禁止使用正式資料、真實帳號家目錄、憑證或金鑰。

- ROOT/.alca-m6-drill 是操作者建立的空白普通檔，表示這是專用演練目錄。
- ROOT/archive 是專用備份庫，第一次應為空。保留七份；請將每次輸出的 ID 與 SHA256 另存於可信位置。
- ROOT/fixture/db/alca.sqlite 是合成 SQLite 資料庫，可包含相應的 -wal、-shm。ROOT/fixture/homes/test/fixture.txt 是合成測試檔。每個來源檔上限 32 MiB，拒絕其他檔案、硬連結和額外目錄，包括 vault。

```sh
./server/alca-maintenance backup /private/path/ROOT
./server/alca-maintenance verify /private/path/ROOT ID SHA256
```

verify 成功時無輸出且結束碼為零，不需 fixture 仍在原處。取消發生在發布前可直接重試；若已有收據但清理出錯，先以該收據驗證。未提供還原、切換服務、計時器或遠端 RPC。測試以實際 SQLite、暫存目錄及測試授權函式驗證成功與中斷；真實 admin 帳號仍須在主機驗證。

### 離線升級演練

先用已另存的收據核對備份，再將還原副本作為候選版資料遷移的測試輸入。檢查遷移重跑仍成功、原有資料可讀、失敗交易可回滾，最後用原收據重新核對備份。儲存庫的 `TestOfflineUpgradeRehearsal` 用合成 SQLite 與現有復原入口演示此流程。這能確認演練資料的遷移與復原，不代表候選發佈物已驗簽或主機已能切換。後續驗收在測試 Mac 以實際簽名版確認排空、健康檢查與回復原版。
