# M7 Linux systemd 單元封裝

在 Linux 使用 GNU tar、systemd 257 與 POSIX shell。從此目錄執行：

```sh
./package.sh > units.tar
./test.sh
```

封裝只含四個單元，沒有執行檔、帳號、設定、開機連結或啟用旗標。測試會比較兩次輸出、核對解開的單元與執行身分，並將暫存副本的執行路徑改指向測試檔，用 systemd-analyze --user verify 檢查語法。具備 systemd 系統模式驗證環境時另跑 ./test.sh --system，在暫存根目錄驗證原始單元與執行路徑。兩種測試都不執行服務。

## 主機整合前提（needs-host）

- 等待 Linux helper 帳號佈建、worker 啟停、跨帳號驗證及金鑰實作，完成主機隔離審查前不要建立 /etc/alca/linux-host-ready。
- /usr/libexec/alca 的 alcad（含 Web）、alca-helper 與 /etc/alca 由 root 管理。/etc/alca/alca.toml 依 coordinator 設定契約，data_dir 為 /var/lib/alca、helper_socket 為 /run/alca/helper.sock、service_uid 為 _alca 的實際 UID，shutdown_seconds 小於 60。成員家目錄依檔案契約另行佈建，不能遞迴變更擁有者。
- coordinator 只監聽 loopback，helper 由 systemd 建立 runtime 目錄後自行設定 socket 權限。若 helper 尚未建立 socket，coordinator 啟動檢查失敗後五秒重試。
- 系統模式解析、真實服務冷啟動、重開機、帳號隔離、故障重啟與記憶體指標均需 Linux 實機重驗。封裝不變更 M1，也未包含瀏覽器或執行檔。

## 選用的 M7 執行檔驗證

在 Linux 上以一般帳號跑 `./test-runtime.sh`。它以 `-tags alca_m7` 建置 alcad、alca-helper 和 alca-worker-drill，確認 worker 入口拒絕替代設定檔，以真實 Unix socket 驗證 control 的管理群組與 worker 的服務 UID。測試在同一 OS 帳號使用不同的預期 UID、GID，沒有佈建帳號或測試跨帳號部署。預設建置未啟用 Linux 對端憑證。需要同一使用者命名空間，核心必須支援 SO_PEERCRED、SO_PEERGROUPS。

設定檔固定為 /etc/alca/alca.toml（root 擁有、不可經符號連結、不可由群組或其他人寫入），引擎固定為 /usr/local/bin/claude。coordinator 的真實與有效 UID 都必須是 _alca，且不得持有 root 或管理群組權限。帳號、金鑰與成員檔案權限仍須另行整合，請勿啟用服務。

## 兩個測試帳號的主機驗收（needs-host）

僅限獨立測試主機，須由管理者先核准並完成主機佈建。工具不建立帳號、不安裝服務、不寫旗標。測試期間只有該工具可以操作這兩個專用 worker。請勿拿正式帳號代替。

- Linux 核心須支援 SO_PEERPIDFD。使用 alca_m7 建置的 helper、alcad 與 alca-worker-drill，且 helper 使用系統單元的固定資料根目錄和服務帳號。額外的 root 管理空檔 /etc/alca/linux-worker-drill 和既有 linux-host-ready 旗標均須存在。停止操作不依賴額外旗標。
- 管理者須預先佈建 alca-m7test-a 與 alca-m7test-b，兩者 UID 各自獨立，均無登入或管理權限，只有同名私人主要群組。/var/lib/alca/homes/ 下的 m7test-a、m7test-b 家目錄各自擁有，0700。/var/lib/alca/run/workers/ 下對應目錄為各自帳號擁有、群組 _alca、2750（setgid 讓 socket 繼承群組）。所有上層目錄須允許必要的穿越並防止成員換掉彼此的路徑。兩個測試單元沒有開機連結或自動重啟，套件不提供任意名稱的樣板單元。
- 分別以兩個測試帳號各執行一次 `alca-worker-drill prepare`。只在自己的家目錄以 0600 排他建立 .alca-m7-isolation 合成檔。兩次都完成後，再各執行 `alca-worker-drill isolation`，要求讀到自己的內容且讀取另一方須回權限拒絕。缺檔不能作為成功證據。
- 確認兩個測試單元皆未執行，再由 _alca 執行 `alca-worker-drill lifecycle`。它透過 helper RPC 啟動兩個固定單元，以 worker.status 驗證身分與空閒狀態，檢查 socket 0770 和 UID、GID。等待 115–150 秒觀察兩個 socket 移除，並由核心 pidfd 確認程序退出。之後重新啟動，透過 helper 明確停止並再次確認退出。若操作失敗或逾時，管理者須另確認 systemd 工作與程序狀態。工具不會清除既有檔案或強制終止程序。

只有兩次 prepare、兩次 isolation 和 lifecycle 全部通過才算本演練成功。保留測試主機的去識別結果，結束後由管理者移除演練旗標及合成檔。此演練未涵蓋正式帳號建立、停用、ACL 佈建或金鑰。

## M7 coordinator 金鑰交接（needs-host）

只在支援 OpenFile 的 systemd 系統管理器上使用。為保留 root 擁有的 0400 模式，固定來源選用 /etc/alca/vault.key，僅 alcad.service 設定 `OpenFile=/etc/alca/vault.key:alca-vault:read-only`。此路徑不能從 TOML、命令列或環境變數重設。管理者須另外授權並提供 32 個原始位元組，不含換行。套件不提供、建立或搬移金鑰。禁止使用群組可讀模式來排除錯誤。

- _alca 必須能穿越 /etc/alca 並查驗中繼資料。各層目錄須由 root 擁有、群組及其他人不可寫。拒絕符號連結、額外硬連結、特殊檔案、模式或長度不符的來源。
- coordinator 僅接受本程序的唯一 systemd 描述符（fd 3、名稱 alca-vault），設定 close-on-exec，檢查唯讀狀態並與固定路徑核對。描述符無法驗證時啟動失敗，不回退到檔案直讀或生成新金鑰。執行期間變更檔案會使後續使用失敗。
- test-runtime.sh 使用暫存合成資料測試子程序描述符、vault 加解密、變更與拒絕案例。這些測試沒有使用 root 或讀取主機金鑰。仍須由管理者在隔離主機使用測試金鑰驗證 PID 1 的描述符傳遞、服務身分、權限隔離與重啟。未提供金鑰輪替或還原功能。
