# identity

> 層：L2 ｜ 層次：1 ｜ 套件：`server/internal/domain/identity`
> 匯入：L1（store、audit、vault、host） ｜ 被誰使用：幾乎所有模組與全部邊界層

## 手機裝置（M1／M1P）

管理者在主機為已設的使用者發一次性開通碼，Identity 在同一交易兌換碼並建立裝置 session；保留服務端驗證值與撤銷、到期狀態。Gateway 在私有 HTTPS 設定同源 cookie，REST 及串流依最新的 session 狀態驗證，再交給各領域處理資源授權。撤銷後串流也關閉。瀏覽器的具體契約見 [Client API](../contracts/client-api.md#手機-web-契約m1m1p)。M1P 沿原路新增第二個身份並對應第二個 OS 帳號。

## 職責
管理「誰」：使用者、角色、裝置、配對；並把每個呼叫者（人、bot、本機服務）辨識成帶有能力集合的 `Principal`。

## 擁有的資料
```
users(id, name, display_name, role[owner|admin|member], unix_user, created_at, disabled_at)
devices(id, user_id, name, kind[mac|pwa], token_hash, ts_node_id, created_at, last_seen_at, revoked_at)
pair_codes(code_hash, user_id, purpose[invite|add_device], created_by, expires_at, attempts, used_at)
run_tokens(token_hash, run_id, user_id, bot_id, mode[normal|guest|admin_query], caps_json, expires_at, revoked_at)
```

## 提供的操作
```go
// 使用者
CreateUser(ctx, by Principal, spec UserSpec) (User, error)     // 同時透過 host.Accounts 建立 alca-<name>
SetRole(ctx, by Principal, userID, role) error
DisableUser(ctx, by Principal, userID) error
GetUser / ListUsers / UserByUnixUID

// 配對與裝置
IssuePairCode(ctx, by Principal, userID, purpose) (code string, expires time.Time, error)
Pair(ctx, code, device DeviceInfo, tsNode NodeID) (deviceToken string, error)
ListDevices(ctx, userID) / RevokeDevice(ctx, by Principal, deviceID) error

// 驗證
AuthenticateDevice(ctx, token string, tsNode NodeID) (Principal, error)
IssueRunToken(ctx, RunTokenSpec) (token string, error)
AuthenticateRun(ctx, token string) (Principal, error)
RevokeRunToken(ctx, runID) error
ServicePrincipal(kind ServiceKind) Principal
```

## 事件
- 發出：`user.created`、`user.disabled`、`device.paired`、`device.revoked`
- 訂閱：`run.state_changed`（執行結束時撤銷 run token）

## 運作方式

**角色與能力**：每個 `Principal` 帶一組能力（capability）。邊界層用 `p.Can(cap)` 檢查。能力的對應：

| 能力 | owner | admin | member | bot（normal） | bot（guest） | bot（admin_query） |
|---|:-:|:-:|:-:|:-:|:-:|:-:|
| `room.read` / `room.post`（自己的房間） | ✓ | ✓ | ✓ | ✓ | — | 唯讀 |
| `bot.manage`（自己的 bots） | ✓ | ✓ | ✓ | — | — | — |
| `task.delegate` | ✓ | ✓ | ✓ | ✓ | — | — |
| `team.ask` / `files.request` | ✓ | ✓ | ✓ | ✓ | — | — |
| `approval.decide` / `grant.decide` / `visibility.set` | ✓ | ✓ | ✓ | — | — | — |
| `credential.manage`（自己的） | ✓ | ✓ | ✓ | — | — | — |
| `sandbox.use` / `browser.use` | ✓ | ✓ | ✓ | ✓ | — | — |
| `guest.answer` | — | — | — | — | ✓ | — |
| `admin.read`（讀任何人資料，留稽核） | ✓ | ✓ | — | — | — | ✓ |
| `admin.manage`（成員、政策、預算、團隊憑證） | ✓ | ✓ | — | — | — | — |
| `admin.roles`（任命管理員） | ✓ | — | — | — | — | — |

功能開關（例如某人關閉瀏覽器）由 governance 決定，在用例內檢查。

**配對**
- 配對碼 6 位數字，10 分鐘有效，最多嘗試 5 次，只存雜湊。
- `Pair` 成功時產生 256 位元隨機裝置 token（只存雜湊），並綁定 tsnet WhoIs 查到的節點 ID。
- `AuthenticateDevice` 同時比對 token 雜湊與節點 ID。節點 ID 改變（例如手機重裝 Tailscale）時回傳 `device_rebind_required`，客戶端引導使用者在另一台裝置上確認重新綁定。

**run token**
- orchestrator 在執行開始時申請，帶入執行模式與能力；執行結束（`run.state_changed` 到終止狀態）時撤銷。
- 預設 1 小時到期，長執行由 orchestrator 續期。

**建立使用者**：`CreateUser` 依序：寫入 users → `host.Accounts.CreateUser("alca-<name>")` → files 建立家目錄（由 files 訂閱 `user.created` 完成）→ bots 建立主 bot（由 bots 訂閱 `user.created` 完成）。

## 擴充點
- 新的角色或能力：在能力表加一列，並在邊界層的路由宣告需要的能力。
- 之後要支援 Passkey 或 WebCrypto 簽章請求：在 `AuthenticateDevice` 加一種驗證方式。

## 驗收重點
- 能力表的每一格都有測試。
- 錯誤配對碼 5 次後鎖定；過期碼無效。
- 被撤銷的裝置與已結束執行的 run token 立即失效。
- 建立使用者全流程在 Mac 與 Linux 都能完成。
