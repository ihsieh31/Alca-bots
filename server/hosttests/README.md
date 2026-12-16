# M1 真主机案例

`server/hosttests` 是需要真 Mac、真helper、真 gateway、真 Claude 與真 iPhone 的主機測試。平常 CI 不執行；缺前置條件時，每個案例印出 `RESULT <id> INFO <缺項與補做方式>` 後 `Skip`，行程結束仍為 `exit 0`。報告仍是 `needs-host`，不能當成通過。

## 執行

從 repo 根目錄執行：

```sh
go -C spikes test -tags host github.com/ihsieh31/alca-bots/server/hosttests -run TestHost -v
```

這個套件只用標準函式庫與產品的 `protocol`、`host`、`rpc` 契約，不import `internal/fakes`、不使用 recording 重播器，也不假裝引擎已經通過。

## 環境變數

| 變數 | 用途 |
|---|---|
| `ALCA_HOST_CONTROL` | 已部署且可連的 `control.sock` 絕對路徑。 |
| `ALCA_HOST_HELPER` | 已部署且可連的 `alca-helper.sock` 絕對路徑，供 `host.Workers.Status` 按需啟動並驗證對端 uid。 |
| `ALCA_HOST_SERVICE_UID` | `_alca` 服務帳號的 uid（`dscl . -read /Users/_alca UniqueID`），供 `host.NewWorkers` 驗證 helper 對端。 |
| `ALCA_HOST_ORIGIN` | 已部署 gateway 的 HTTPS origin，例如 `https://alca.example.ts.net`。 |
| `ALCA_HOST_SESSIONS_FILE` | 0600 的 JSON 陣列，至少兩位本人的 session；每筆欄位為 `token`、`user_id`、`name`、`unix_user`、`uid`、`home`。憑證只從這個私有檔讀，不進 log。 |
| `ALCA_HOST_EVIDENCE_DIR` | 管理員授權的私有 evidence bundle 目錄；測試只檢查檔案存在與內容，不輸出內容。 |
| `ALCA_HOST_TEST_PROVISION` | 只有明確設為 `1` 才允許 H1 在合成命名空間建立測試成員；其餘情況只回 INFO。 |
| `ALCA_HOST_MISMATCH_WORKER` | P3 專用的測試部署 worker socket，對端 uid 必須與請求者不符；不連他人真 socket。 |
| `ALCA_DATA` | `host.H2` 用來定位 `run/workers` 的資料根目錄；依 [file-layout](../../docs/contracts/file-layout.md) 設定。 |

`sessions` 檔範例（欄位值皆為佔位，不可提交真 token）：

```json
[
  {"token":"...","user_id":"usr_a","name":"alice","unix_user":"alca-alice","uid":501,"home":"/Users/Shared/AlcaData/homes/alice"},
  {"token":"...","user_id":"usr_b","name":"bob","unix_user":"alca-bob","uid":502,"home":"/Users/Shared/AlcaData/homes/bob"}
]
```

## 案例與人工前置

| 案例 ID | 測試函式 | 自動檢查與必要人工證據 |
|---|---|---|
| H1 | `TestHostH1ProvisionRecovery` | 授權測試模式下，用 Client API 建立合成成員並以同 `client_id` 重送，核對 uid、`protocol.User` 與私有證據。 |
| H2 | `TestHostH2WorkerOnDemand` | 先確認沒有 worker socket，送訊息後用真 `host.Workers.Status` 逐一向兩位成員的 worker 取狀態，核對對端 uid 與私有證據；閒置 120 秒歸零由 `verify-host` 的人工清单確認。 |
| H3 | `TestHostH3Disable` | 停用第二位成員後，確認 `/me` 與 `/stream` 為 401；OS 帳號鎖定與稽核由私有證據提供。 |
| P2 | `TestHostP2OSAndApplicationIsolation` | 應用層由 B 讀 A 的房間，必須回 404；OS 層由管理者在指定 uid 下讀固定合成檔，結果放 `p2-os-read.json`，AI 不切 uid。 |
| P3 | `TestHostP3WorkerUIDMismatch` | 只連 `ALCA_HOST_MISMATCH_WORKER` 注入的錯 uid 端點，送真 `worker.status` frame，預期 `worker_unavailable`。 |
| R3 | `TestHostClaudeReadCancelResume` | 比對 `version.json` 與真 Claude 版本/SHA，走唯讀工作、取消、人同意續跑；錄製與程序組收完證據放在私有目錄。 |
| R7 | `TestHostPhoneR7` | 當次產生 nonce，並由真 iPhone Safari 留存關頁、切網路、重連後的 UI 截圖；桌面 curl 不算證據。 |

其他配套檢查：`TestHostAdminMemberManagement`（角色與開通碼）、`TestHostHumanFileHandoff`（人請人批人下載的投影與收據）、`TestHostRevocationClearsScreen`、`TestHostPhoneLayout`（390×844 與 1440×900）、`TestHostClaudeContractRecording`（真契約錄製清單）。

需要改 root 設定的故障注入、建立真 OS 帳號、真帳號登入與碰 iPhone 的步驟一律不自動執行；由授權管理者手動完成，再把清理過的結果放進私有 evidence bundle。
