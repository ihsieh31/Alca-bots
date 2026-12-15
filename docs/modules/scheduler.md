# scheduler

> 層：L2 ｜ 層次：1 ｜ 套件：`server/internal/domain/scheduler`
> 匯入：L1 ｜ 被誰使用：gateway、mcp；orchestrator 訂閱它的事件

## 職責
排程：在指定時間或依 cron 規則發出 `schedule.fired`，由 orchestrator 觸發對應的 bot。這也是之後**主動式主 bot** 的基礎。

## 擁有的資料
```
schedules(id, owner_id, bot_id, room_id, cron, once_at, prompt, enabled, next_at,
          created_by_kind[user|bot], approved, created_at, last_fired_at)
```

## 提供的操作
```go
Create(ctx, p Principal, spec ScheduleSpec) (ScheduleID, error)
Update / Delete / Enable(ctx, p Principal, id, ...) error
List(ctx, p Principal, filter) ([]Schedule, error)
Approve(ctx, owner Principal, id) error          // bot 建立的重複排程需擁有者核准
```

## 事件
- 發出：`schedule.fired`、`schedule.created`
- 訂閱：—

## 運作方式
- 一個計時協程，睡到最近的 `next_at`；有排程新增或修改時重新計算。不需要每秒輪詢，閒置時 CPU 接近 0。
- 一次性排程（`once_at`）與重複排程（`cron`，以伺服器時區解讀，UI 顯示使用者時區）。
- bot 建立的單次提醒直接生效；bot 建立的重複排程先處於「待核准」，擁有者核准後生效。
- 主機停機期間錯過的排程：重啟後各補發一次，並在訊息標註「延遲執行」。

## 擴充點
- **主動式主 bot**：之後新增的 proactive 模組可以：
  1. 建立「定期檢視」排程（例如每天早上整理待辦）；
  2. 訂閱其他事件（新郵件、任務完成）；
  3. 判斷後呼叫 orchestrator 觸發主 bot。
  scheduler 本身保持只負責「時間到了就通知」。

## 驗收重點
- 1000 個排程時，觸發誤差 ≤ 1 秒、閒置 CPU 仍接近 0。
- 重啟後錯過的排程各補發一次。
