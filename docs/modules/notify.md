# notify

> 層：L2 ｜ 層次：2 ｜ 套件：`server/internal/domain/notify`
> 匯入：identity ｜ 被誰使用：gateway（推播訂閱、通知設定）

## 職責
把系統事件變成給人的通知，依使用者的設定與在線狀態，送到即時串流、Web Push 或 Mac 原生通知。

## 擁有的資料
```
push_subscriptions(id, device_id, endpoint, p256dh, auth, created_at, last_ok_at, failures)
notif_prefs(user_id, quiet_hours_json, rules_json, updated_at)
```
VAPID 私鑰存在 vault。

## 提供的操作
```go
Notify(ctx, n Notification) error          // 其他模組也可以直接呼叫
Subscribe(ctx, p Principal, sub PushSubscription) error
Unsubscribe(ctx, p Principal, deviceID) error
Prefs: Get / Set(ctx, p Principal, prefs) error
```

## 事件
- 發出：—
- 訂閱：`approval.requested`、`approval.resolved`、`approval.expired`、`access.requested`、`access.resolved`、`browser.handoff_needed`、`task.completed`、`chain.halted`（通知擁有者）、`run.state_changed`（失敗時）、`budget.threshold`、`audit.appended`（被管理員查詢時）、`message.created`（bot @ 人、`notify.owner`）、`credential.status_changed`、`schedule.created`（需要核准時）、`device.paired`（告知本人有新裝置）、`device.revoked`（刪除該裝置的推播訂閱）

## 需要注入的介面
```go
type Channel interface {              // 每種送達管道一個實作
    Name() string
    Send(ctx, userID string, n Notification) (delivered bool, err error)
}
type Presence interface {             // gateway 實作：哪些裝置在線、是否在前景
    Online(userID string) []DeviceState
}
```

## 運作方式

### 通知種類與優先級
| 種類 | 優先級 | 勿擾時段 |
|---|---|---|
| 核准請求、存取請求、登入接手 | 高 | 照常送（可改設定） |
| bot @ 你、`notify.owner`、任務完成或失敗、憑證過期 | 中 | 延後到勿擾結束 |
| 預算警告、管理員查詢了你的資料 | 中 | 延後 |
| 其他 | 低 | 只在 App 內顯示 |

### 送達
1. 先送即時串流（`Channel: stream`）。使用者有裝置在前景，就只在 App 內顯示。
2. 沒有前景裝置，而且優先級是中或高 → Web Push 送到所有已訂閱的 PWA（手機主畫面、Mac 的 Dock 網頁 App）；伺服器主機上的 Mac App 透過常駐的 WebSocket 發原生通知。
3. 同一件事的後續更新（例如核准已處理）會收回或覆蓋先前的通知（Web Push 的 `tag`）。
4. Web Push 失敗 3 次以上的訂閱標記為失效。

## 擴充點
- 新的送達管道（例如 email 摘要）：實作 `Channel`。
- 每日摘要：搭配 scheduler，在固定時間送一則彙整。

## 驗收重點
- 高優先通知 ≤ 5 秒送達手機（GOALS §8.2）。
- 勿擾時段與收回通知有測試。
