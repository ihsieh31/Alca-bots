# M7 Linux systemd 單元封裝

在 Linux 使用 GNU tar、systemd 257 與 POSIX shell。從此目錄執行：

```sh
./package.sh > units.tar
./test.sh
```

封裝只含兩個單元，沒有執行檔、帳號、設定、開機連結或啟用旗標。測試會比較兩次輸出、核對解開的單元與執行身分，並將暫存副本的執行路徑改指向測試檔，用 systemd-analyze --user verify 檢查語法。具備 systemd 系統模式驗證環境時另跑 ./test.sh --system，在暫存根目錄驗證原始單元與執行路徑。兩種測試都不執行服務。

## 主機整合前提（needs-host）

- 等待 Linux helper 帳號佈建、worker 啟停、跨帳號驗證及金鑰實作，完成主機隔離審查前不要建立 /etc/alca/linux-host-ready。
- /usr/libexec/alca 的 alcad（含 Web）、alca-helper 與 /etc/alca 由 root 管理。/etc/alca/alca.toml 依 coordinator 設定契約，data_dir 為 /var/lib/alca、helper_socket 為 /run/alca/helper.sock、service_uid 為 _alca 的實際 UID，shutdown_seconds 小於 60。成員家目錄依檔案契約另行佈建，不能遞迴變更擁有者。
- coordinator 只監聽 loopback，helper 由 systemd 建立 runtime 目錄後自行設定 socket 權限。若 helper 尚未建立 socket，coordinator 啟動檢查失敗後五秒重試。
- 系統模式解析、真實服務冷啟動、重開機、帳號隔離、故障重啟與記憶體指標均需 Linux 實機重驗。封裝不變更 M1，也未包含瀏覽器或執行檔。

## 選用的 M7 執行檔驗證

在 Linux 上以一般帳號跑 `./test-runtime.sh`。它以 `-tags alca_m7` 建置 alcad 和 alca-helper，確認 worker 入口拒絕替代設定檔，以真實 Unix socket 驗證 control 的管理群組與 worker 的服務 UID。測試在同一 OS 帳號使用不同的預期 UID、GID，沒有佈建帳號或測試跨帳號部署。預設建置未啟用 Linux 對端憑證。需要同一使用者命名空間，核心必須支援 SO_PEERCRED、SO_PEERGROUPS。

設定檔固定為 /etc/alca/alca.toml（root 擁有、不可經符號連結、不可由群組或其他人寫入），引擎固定為 /usr/local/bin/claude。coordinator 的真實與有效 UID 都必須是 _alca，且不得持有 root 或管理群組權限。帳號、金鑰與成員檔案權限仍須另行整合，請勿啟用服務。
