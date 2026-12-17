# M7 Linux systemd 單元封裝

在 Linux 使用 GNU tar、systemd 257 與 POSIX shell。從此目錄執行：

```sh
./package.sh > units.tar
./test.sh
```

封裝只含兩個單元，沒有執行檔、帳號、設定、開機連結或啟用旗標。測試會比較兩次輸出、核對解開的單元與執行身分，並將暫存副本的執行路徑改指向測試檔，用 systemd-analyze --user verify 檢查語法。具備 systemd 系統模式驗證環境時另跑 ./test.sh --system，在暫存根目錄驗證原始單元與執行路徑。兩種測試都不執行服務。

## 主機整合前提（needs-host）

- 等待 Linux helper、worker、對端身分驗證及金鑰實作，完成主機隔離審查前不要建立 /etc/alca/linux-host-ready。
- /usr/libexec/alca 的 alcad（含 Web）、alca-helper 與 /etc/alca 由 root 管理。/etc/alca/alca.toml 依 coordinator 設定契約，data_dir 為 /var/lib/alca、helper_socket 為 /run/alca/helper.sock、service_uid 為 _alca 的實際 UID，shutdown_seconds 小於 60。成員家目錄依檔案契約另行佈建，不能遞迴變更擁有者。
- coordinator 只監聽 loopback，helper 由 systemd 建立 runtime 目錄後自行設定 socket 權限。若 helper 尚未建立 socket，coordinator 啟動檢查失敗後五秒重試。
- 系統模式解析、真實服務冷啟動、重開機、帳號隔離、故障重啟與記憶體指標均需 Linux 實機重驗。封裝不變更 M1，也未包含瀏覽器或 Linux 主機功能實作。
