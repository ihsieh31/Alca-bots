# credentials

> 層：L2 ｜ 層次：2 ｜ 套件：`server/internal/domain/credentials`
> 匯入：identity ｜ 被誰使用：engine、connectors、llmproxy、gateway

## 職責
登記與取用所有憑證：個人的 Claude / ChatGPT 訂閱登入、個人與團隊的 API key、個人的 Composio key。負責訂閱登入流程，並在執行時把正確的憑證交給 engine 或 llmproxy。

M1 就有訂閱登入：登入指令由該成員的 worker 以成員帳號在虛擬終端執行（worker RPC `worker.login`），取得的 token 存 vault，狀態記在下表。API key、團隊憑證與 llmproxy 在 M3 加，是新的 `kind` 與新用例，不改下表與訂閱流程。

## 擁有的資料
```
credentials(id, owner[org|user], user_id, kind, label, vault_ref, status[active|expired|error],
            created_at, last_used_at, last_checked_at)
```
`kind`：`claude_sub`、`chatgpt_sub`、`anthropic_api`、`openai_api`、`openrouter_api`、`openai_compatible_api`、`composio`。
機密本身存在 vault。ChatGPT 訂閱的登入資料存在該成員的 `CODEX_HOME/auth.json`，表中記錄其狀態。

## 依賴注入

credentials 不自行拼接 worker 家目錄或 socket 路徑。`StartSubscriptionLogin` 使用使用方定義並注入的 `WorkerIdentities` 取得完整身分：

```go
type WorkerIdentities interface {
	WorkerIdentity(ctx context.Context, userID string) (host.WorkerIdentity, error)
}
```

組裝時以 `identity.Directory.GetUser` 取得成員的 `UnixUser`、`UnixUID`，再呼叫唯一的 `host.WorkerIdentityFor(cfg.DataDir, user.ID, user.UnixUser, user.UnixUID)` 產生身分。credentials 會核對 `UserID`、`Name`、`UID` 與本人資料一致，且 `Home` 為絕對路徑；缺少家目錄、欄位不符或查詢失敗時回 `errors.invalid_worker_identity`，不得呼叫 worker 登入或退回 coordinator 猜測路徑。engine 使用同形介面與同一個轉接器。

## 提供的操作
```go
AddAPIKey(ctx, by Principal, owner Owner, kind, label string, secret []byte) (CredentialID, error)
StartSubscriptionLogin(ctx, by Principal, kind) (LoginSession, error)   // 回傳網址、代碼
CompleteSubscriptionLogin(ctx, by Principal, sessionID, code string) error
Remove(ctx, by Principal, id) error
List(ctx, p Principal) ([]Credential, error)                            // 不含機密
Available(ctx, userID) ([]Available, error)                             // 給 engine.Plan
ResolveForRun(ctx, runID, source Source) (Material, error)              // 給 engine：訂閱 token 或代理設定
ResolveForProxy(ctx, credentialID) (Secret, error)                      // 給 llmproxy、connectors
Check(ctx, id) (Status, error)                                          // 驗證是否仍有效
```

## 事件
- 發出：`credential.added`、`credential.removed`、`credential.status_changed`
- 訂閱：—

## 運作方式

### 訂閱登入
| 種類 | 流程 |
|---|---|
| ChatGPT 訂閱 | 以成員帳號執行 `codex login --device-auth`，把網址與代碼送到客戶端；使用者在任何瀏覽器授權；`auth.json` 寫入成員的 `CODEX_HOME` |
| Claude 訂閱 | 以成員帳號在虛擬終端執行 `claude setup-token`，把授權網址送到客戶端；使用者授權後貼回代碼；取得的 token 存入 vault【M0 S3 驗證】 |

### API key
- 從客戶端的安全輸入欄位送來，直接存入 vault；回傳的列表只顯示 label 與末四碼。
- 團隊 API key 由管理員新增（`owner=org`），哪些人能用由 governance 決定。

### 交給執行的方式
| 憑證 | 交付 |
|---|---|
| Claude 訂閱 | 執行時放進 `CLAUDE_CODE_OAUTH_TOKEN` 環境變數 |
| ChatGPT 訂閱 | Codex 讀取成員自己的 `auth.json` |
| 所有 API key | 引擎拿到 llmproxy 的位址與 run token；llmproxy 轉發時用 `ResolveForProxy` 換上真正的 key |
| Composio | connectors 轉接時用 `ResolveForProxy` 注入 |

### 狀態
- 引擎回報認證錯誤時，engine 呼叫 `Check` 並更新狀態；狀態變成 `expired` 時通知擁有者重新登入。
- 每日檢查一次 API key 是否有效。

M1 只記錄 Claude 訂閱並在 engine 回報 `auth_expired` 時呼叫 `MarkExpired`；登入 URL 與貼回的 code 不入 DB 或 log，固定 10 分鐘逾期，重啟後未完成的登入只能重新開啟，不假裝續接 PTY。設定檔與 vault 皆不存 API key（M1 未啟用）；每次請求固定內容的 token 預算由 contextpack 在 [GOALS §8.6](../GOALS.md#86-每次請求的固定內容) 把關。

## 擴充點
- 新的供應商：加一種 `kind`，並在 llmproxy 的供應商表與 engine 的 Plan 表各加一列。

## 驗收重點
- 機密不出現在 API 回應、log、引擎設定檔（`auth.json` 除外，屬於成員自己）。
- 兩種訂閱登入流程可以從手機完成。
- 憑證過期時使用者在 1 分鐘內收到通知。
- 訂閱登入使用完整 worker 身分；缺少家目錄或欄位不一致時拒絕，不以空 `Home` 呼叫 `host.Logins`。

### 選用的原生狀態契約（needs-host）

僅 macOS 同時明確使用 `-tags alca_native_auth` 建置 coordinator 與成員 worker 才開放 [worker.auth_status](../contracts/rpc.md)。未啟用的預設建置與 Linux 不執行查詢。成員在自己的 OS 帳號以未修改的官方 Claude Code 自行登入。Alca 不代登入、不讀取憑證檔、不持久化狀態。依 [官方 CLI 文件](https://code.claude.com/docs/en/cli-reference#cli-commands)，worker 僅執行 `claude auth status`，以退出碼、authMethod 及 configDirectory 同時核對；若有 loggedIn 也須一致。僅確認本機登入來源，不證明訂閱效期或請求可用。其他來源、逾時、格式錯誤及不符的環境均為 unverified。舊登入、vault、任務與配對未變更。

**目前只提供 worker RPC 契約與內部呼叫函式，沒有產品呼叫端。** `cmd/alcad/worker.go` 啟動時未提供可信的應用程式 UserID，故即使用上述標籤，實際啟動的 worker 仍會在執行 CLI 之前拒絕。既有 worker.status 等 RPC 學到的第一個 user_id 不能作為查詢依據。接入前須另行審查啟動時的可信綁定來源，透過權威成員資料核對應用程式 ID、該 worker 的 OS 帳號、實際 UID 與家目錄。不得採用請求自報、任意環境變數或放寬 helper 權限。

完成上述先決條件後，真機驗收須以兩個隔離測試帳號比較官方前景狀態與實際 launchd worker。核對 version.json 版本、成員 UID、HOME 與 CLAUDE_CONFIG_DIR（該成員家目錄下 .claude）。A 自行登入、B 未登入時，透過受控測試呼叫 host.CheckClaudeAuth，分別核對兩個狀態和錯誤身分拒絕。重啟 worker、鎖定及退出桌面工作階段後重測，再由 A 自行登出重測；不得將原始輸出、帳戶或憑證寫入報告。尚未實測前不接入產品。核准變更後再一併切換 credentials、engine 和操作介面；舊訂閱紀錄要求本人重新登入，不搬移既有 token。
