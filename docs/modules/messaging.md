# messaging

> 層：L2 ｜ 層次：4 ｜ 套件：`server/internal/domain/messaging`
> 匯入：identity、bots ｜ 被誰使用：orchestrator、contextpack、sharing、gateway、mcp

## 職責
房間與訊息：建立房間、管理成員、寫入訊息並給予房間內序號、解析 @、全文搜尋、已讀標記、卡片訊息的更新。

## 擁有的資料
```
rooms(id, owner_id, kind[dm|group|task|guest|admin_query], title, lead_bot_id, parent_room_id,
      task_id, created_at, archived_at)
room_members(room_id, member_kind[user|bot], member_id, joined_at)
messages(id, room_id, seq, client_id, author_kind[user|bot|system], author_id, kind[text|tool|card|file|system],
         body_json, mentions_json, run_id, chain_id, created_at, edited_at)      -- UNIQUE(room_id, seq)
messages_fts(body)                                                             -- FTS5
read_marks(room_id, user_id, last_read_seq)
```

## 提供的操作
```go
CreateRoom(ctx, by Principal, spec RoomSpec) (Room, error)
AddMember / RemoveMember(ctx, by Principal, roomID, member) error
Post(ctx, by Principal, roomID, msg NewMessage) (Message, error)    // 以 client_id 冪等
Responders(ctx, roomID, messageID) ([]BotID, error)                  // 這則訊息該由哪些 bots 回應，給 orchestrator
UpdateCard(ctx, messageID, card CardState) error                     // 核准卡片、任務卡片狀態更新
History(ctx, by Principal, roomID, before Seq, limit int) ([]Message, error)
Since(ctx, roomID, after Seq, limit int) ([]Message, error)          // 給 contextpack
Search(ctx, by Principal, query string, scope SearchScope) ([]Hit, error)
MarkRead(ctx, by Principal, roomID, seq) error
ListRooms(ctx, by Principal) ([]RoomSummary, error)                  // 含未讀數
LastMessages(ctx, ownerID string, roomIDs []string) (map[string]RoomLastMessage, error) // 房間投影批次查詢
```

`LastMessages` 只接受已授權房間的 ID，並以擁有者條件一次查出各房間最大 `seq` 的訊息；回傳的 `RoomLastMessage.Preview` 是純文字、換行轉空白、最多 140 個 rune。已讀標記（read marks）與未讀數是未來項目：M1 尚未建立 read_marks 表，前端 Continue 用裝置本地狀態，不對外宣稱服务器已讀同步。

## M1 的讀寫契約

- 送出訊息的去重鍵是「使用者、房間、`client_id`」，發送用例取得有效的輸入版本參照後，在同一交易保存該參照並分配房間序號；讀到同鍵同內容回傳原 ID／seq，換內容回衝突。之後房間換了工作區版本，也不改已提交訊息的參照（[R2](../TESTING.md#m1-必測案例)）。
- 給 Orchestrator 的增量查詢按房間 `seq` 讀已提交的列。給 Contextpack 的輸入查詢以 `trigger_seq` 上界取歷史並包含觸發訊息；後續新增的訊息不改變該 run 快照。
- 最終回覆以 `run:<id>:final` 去重，並能按同鍵補查：Orchestrator 在回覆已提交、狀態還未更新時，可找回訊息 ID。Bus 通知只在提交後喚醒讀者。
- 同一交易提交後的多個事件（例如換版本時的 `room.updated`、`message.created`）由同一個 goroutine 依固定順序同步發佈；bus 不保證跨事件類型的訂閱端順序，訂閱者以本模組的資料表為準。

## 事件
- 發出：`message.created`、`message.updated`、`room.created`、`room.updated`
- 訂閱：—

## 運作方式

**房間種類**

| 種類 | 成員 | 用途 | 看得到的人 |
|---|---|---|---|
| `dm` | 本人 + 1 個自己的 bot | 一對一對話 | 本人；管理員經 admin.read |
| `group` | 本人 + 多個自己的 bots | 群組協作 | 同上 |
| `task` | 主 bot + 被分派的 bot | 分派任務的工作串，掛在上層房間下 | 同上 |
| `guest` | 提問者 + 對方主 bot（訪客模式） | 跨人問答紀錄 | 提問者與被問者 |
| `admin_query` | 管理員 + 被查者的 bot | 管理員查詢紀錄 | 管理員與被查者 |

**序號**：每個房間有自己遞增的 `seq`，在寫入交易中產生。寫入成功才回傳，客戶端以 `client_id` 對應樂觀顯示的訊息。

**@ 解析**：`Post` 時解析 `@名稱`，比對房間內的 bot 成員，結果存進 `mentions_json`（bot id 陣列）。

解析只使用該房間的活動 bot 目錄；兩個名稱共用前綴時以完整長名稱為準。將解出的 ID 依出現順序去重後保存，改名不會改掉歷史路由。分派時再次檢查 ID 仍為房間成員且活動；已移除的明確 @ 不改派給負責 bot。群組 bot 的回覆不觸發自己。

**負責 bot**：每個 group 房間有 `lead_bot_id`（預設是主 bot）。

### M2 群組的領域入口
`Groups.Create` 在同一筆 Messaging 交易建立房間、唯一的真人擁有者及 bot 名單；`SetMembers` 在同一筆交易更新名單與負責 bot。本人以 `room.post` 建立與操作群組，活躍 bot 必須來自本人的 Bots 目錄。預設負責人是主 bot；更換負責人時將新 bot 一起加入名單。相同建立鍵和相同輸入回原房間，變更輸入回衝突。

`Groups.Post` 與給受信任 run 收尾端的 `Groups.PostFinal` 沿用既有序號、去重與版本規則，在寫入訊息的交易解析並保存 mentions。人類的請求鍵使用獨立範圍，`run:` 由 run 最終訊息保留。M1 使用既有 `Service`，M2 組裝時才選用 `Groups.Responders`，並在排程端套用鏈長、重複觸發與預算限制。

在一則訊息同時寫兩個 @ 是並行通知；像「先研究、再交工程師」的交接，先只 @ 研究員，之後由研究員已提交的最終回覆 @ 工程師，或由 Orchestrator 的分派功能表示正式依賴。Messaging 不從自然語言推斷排程依賴。

### 誰回應
`Responders` 依房間與訊息決定要觸發哪些 bots，orchestrator 為每個回傳的 bot 建立一個執行，不自己判斷：
- `dm`：房間裡唯一的 bot。
- `group`、人類訊息：`mentions_json` 裡的每個 bot；沒有 @ 時交給 `lead_bot_id`。
- bot 的輸出：只觸發它明確 @ 的 bots；沒有 @ 的輸出不觸發任何人。這讓花費與房間裡的 bot 數量無關。
- `task`、`guest`、`admin_query` 房間：由建立它們的用例直接觸發，`Responders` 回傳空清單。

**卡片訊息**：`kind=card` 的訊息承載核准、存取請求、任務結果、系統提示（例如「鏈已暫停」）。卡片狀態改變時用 `UpdateCard` 更新同一則訊息，並發出 `message.updated`。

**串流中的訊息**：bot 回覆的串流文字不逐字寫入資料庫；串流期間由 gateway 直接推送 `run.event`，回合結束時 orchestrator 用 `Post` 寫入最終文字。工具呼叫在回合結束時寫成可折疊的 `tool` 訊息（輸入與輸出摘要）。

## 擴充點
- 之後的跨人群組房間：新增一種房間種類，成員可以來自不同使用者，搭配 sharing 的規則。
- 表情回應、討論串、釘選：在 messages 加欄位或新表。

## 驗收重點
- 同一房間並發寫入時序號連續、不重複。
- 重送相同 `client_id` 不會產生重複訊息。
- 搜尋只回傳呼叫者看得到的房間。
- `Responders` 每條規則都有測試，包括 bot 輸出沒有 @ 時回傳空清單。
- 1 萬則訊息的房間，載入最新 50 則 ≤ 20ms。

群組預覽的 bot 回覆沿用觸發該次執行的唯讀工作區版本。執行期間，人可用下一則訊息切到另一版本；先前工作的轉交仍在原版本，新工作才使用新版本。找不到原始觸發訊息時不改用群組的當前版本。
