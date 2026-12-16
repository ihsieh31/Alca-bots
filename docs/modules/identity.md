# identity

> 層：L2 ｜ 層次：1 ｜ 套件：`server/internal/domain/identity`
> 匯入：L1（store、audit、vault、host） ｜ 被誰使用：幾乎所有模組與全部邊界層

## M1 就做的部分

- **擁有者**：主機管理者以 `alcad` 的 control socket 呼叫 `bootstrap.create_owner` 建立第一位使用者（role=owner），只能成功一次。
- **成員**：擁有者或管理員在手機 Web 的「成員」頁呼叫 `CreateUser`，再發開通碼（`/admin/users`、`/admin/users/{id}/invite`）。角色、停用與裝置撤銷也在 M1 就有。
- **建立帳號的順序**：`CreateOwner`／`CreateUser` 先寫 `state=provisioning` 的使用者列並提交，再呼叫 `host.Accounts.CreateUser`（alca-helper 的 `user.create`，冪等），成功後記下 `unix_uid` 並改成 `active`，發 `user.created`，最後同步呼叫注入的 `MainBotEnsurer.EnsureMain` 建立主 bot 與它的檔案。函式回傳時，第一個 run 需要的 persona.md 與 memory.md 已由 bots 呼叫 files 建立完成。`user.created` 仍發給其他反應者；重複呼叫一律冪等。rpc 的 `name` 是未加前綴的短名稱，OS 帳號 `alca-<name>` 由 helper 組出（[contracts/rpc.md](../contracts/rpc.md#alca-helper)）；identity 不傳 `alca-` 前綴。中途停機時，重啟補查 `provisioning` 的列並重做同一步。`DisableUser` 先標 `disabled`、撤銷所有裝置 session（run token 在 M1 未啟用），再請 helper 停止並停用該成員的 worker 與帳號，發 `user.disabled`。
- **裝置 session**：一次性開通碼在同一交易兌換並建立裝置 session；保留服務端驗證值與撤銷、到期狀態。Gateway 在私有 HTTPS 設定同源 cookie，REST 及串流依最新的 session 狀態驗證，再交給各領域處理資源授權。撤銷後串流也關閉。瀏覽器的具體契約見 [Client API](../contracts/client-api.md#m1-的手機-web-契約)。
- **worker 對應**：coordinator 收到 worker 連線時，以 socket 對端 uid 對照 `users.unix_uid`，只接受 `active` 使用者的 worker。
- M1 還沒有的：Mac 配對、tsnet 節點綁定、run token（M2，跟 mcp 一起）；M1 的 HTTPS 走 Tailscale Serve 與同源 cookie，不用 tsnet 或 node binding。這些都只是新增資料列與用例，不改上面的表與流程。

## 職責
管理「誰」：使用者、角色、裝置、配對；並把每個呼叫者（人、bot、本機服務）辨識成帶有能力集合的 `Principal`。

## 擁有的資料
```
users(id, name, display_name, role[owner|admin|member], unix_user, unix_uid,
      state[provisioning|active|disabled], created_at, disabled_at)
devices(id, user_id, name, kind[mac|pwa], token_hash, ts_node_id, created_at, last_seen_at, revoked_at)
pair_codes(code_hash, user_id, purpose[invite|add_device], created_by, expires_at, attempts, used_at)
run_tokens(token_hash, run_id, user_id, bot_id, mode[normal|guest|admin_query], caps_json, expires_at, revoked_at)
```

## 提供的操作
```go
// 建立帳號完成後同步準備主 bot 的窄介面，由 cmd/alcad 注入 bots.Service
type MainBotEnsurer interface {
    EnsureMain(ctx context.Context, ownerID string) (protocol.Bot, error)
}

// 使用者
CreateUser(ctx, by Principal, spec UserSpec) (User, error)     // 先記 provisioning，再透過 host.Accounts 建立 alca-<name>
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
- M1 訂閱：無（run token 未啟用）；完整平台保留訂閱 `run.state_changed`（執行結束時撤銷 run token，M2 啟用）。M1 發出事件的訂閱者以 [contracts/events.md](../contracts/events.md#m1-啟用的事件) 為準。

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
- `POST /api/v1/pair` 的配對碼 6 位數字，10 分鐘有效；最多 5 次錯誤嘗試，以可信來源的 attemptKey 在 10 分鐘窗內計算，不能聲稱從錯碼本身認出對應邀請，只存雜湊。新增與撤換自己的裝置另走 `POST /api/v1/devices/pair-code`。
- M1 的 `Pair` 成功時產生 256 位元隨機裝置 token（只存雜湊），由 gateway 設同源 host-only、`Secure`、`HttpOnly`、`SameSite=Strict` cookie；不依賴 tsnet WhoIs 或節點 ID。完整平台才加入 tsnet 節點綁定與 `device_rebind_required`（以下相關段落描述的是完整平台）。

**run token**
- M1 不啟用 run token；本節是完整平台的設計，保留給 M2 與 mcp 一起啟用。
- orchestrator 在執行開始時申請，帶入執行模式與能力；執行結束（`run.state_changed` 到終止狀態）時撤銷。
- 預設 1 小時到期，長執行由 orchestrator 續期。

**建立使用者**：`CreateUser` 依序：寫入 users → `host.Accounts.CreateUser(name)`（helper 自己組 `alca-<name>`）→ files 建立家目錄（由 files 訂閱 `user.created` 完成）→ bots 建立主 bot（由 bots 訂閱 `user.created` 完成）。

## 擴充點
- 新的角色或能力：在能力表加一列，並在邊界層的路由宣告需要的能力。
- 之後要支援 Passkey 或 WebCrypto 簽章請求：在 `AuthenticateDevice` 加一種驗證方式。

## 驗收重點
- 能力表的每一格都有測試。
- 錯誤配對碼 5 次後鎖定；過期碼無效。
- 被撤銷的裝置與已結束執行的 run token 立即失效。
- 建立使用者全流程在 Mac 與 Linux 都能完成。
