# M6 離線備份與復原演練

使用 Python 3.11+（Unix、sqlite3）。以非 root 帳號在私有、受信任且加密的本機磁碟操作。備份含私人資料、登入資訊與 vault 密文，工具本身不加密。請使用獨立空目錄，與來源分開。先停止檔案寫入並取得有權讀取的離線副本。資料庫可以開著，但要暫停跨資料庫與檔案的操作，兩者沒有共同交易。

```sh
cd verify/m6
python3 -B -m unittest -v
python3 recovery.py /private/path/archive create /private/path/AlcaData
python3 recovery.py /private/path/archive list
python3 recovery.py /private/path/archive verify ID SHA256
python3 recovery.py /private/path/archive restore ID SHA256 /private/path/new-data
```

將 create 輸出的 UTC ID 與 SHA256 另存於可信位置，再代入最後兩行。摘要驗證清單與每個檔案，不能用同一份不可信備份重新計算摘要。verify 需要可放整份資料的私有暫存空間（可指定 TMPDIR）。restore 的上層目錄須由操作者獨佔，目標不可存在。

- 每份含 db/alca.sqlite、homes 及存在的 browser、vault、runs。排除暫存、socket、備份與主機設定。遇到符號連結、硬連結或特殊檔案會中止。使用 SQLite online backup、integrity_check 與 foreign_key_check。
- 每次完整讀取，未變動的內容以硬連結重用前一份已核對的資料。每份可獨立複製，請勿就地編輯。成功發布後只保留最近七份。共用磁碟區損壞可能影響多份，應另存異地副本。
- 還原只供驗證，目錄 0700，檔案 0600 並保留擁有者執行位元。未重建 UID、ACL、延伸屬性、金鑰、服務或主機設定。禁止直接切入正式環境。03:30 排程、control、異機啟動與 Mac App 仍待主機驗收。
