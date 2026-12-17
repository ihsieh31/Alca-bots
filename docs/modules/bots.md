# bots

> 層：L2 ｜ 層次：3 ｜ 套件：`server/internal/domain/bots`
> 匯入：identity、files ｜ 被誰使用：messaging、contextpack、orchestrator、sharing、gateway、mcp

## 職責
管理 bot 的定義：名稱、角色（主 bot 或專職）、模型、引擎偏好、工具開關、專長說明、persona 與記憶檔的位置。提供「某人有哪些 bot、各自擅長什麼」的目錄。

## 擁有的資料
```
bots(id, owner_id, name, kind[main|worker], avatar, specialty, model, engine_pref[auto|claude-code|codex],
     credential_pref, tools_json, skills_json, created_at, archived_at)
```
檔案（位置由 files 決定，見 [file-layout](../contracts/file-layout.md)）：
- `bots/<bot>/persona.md`：角色設定，由擁有者編輯。
- `bots/<bot>/memory.md`：bot 自己的記憶，bot 可以編輯。
- `bots/main/team-notes.md`：主 bot 的團隊可見筆記，由擁有者編輯。

## 提供的操作
```go
Create(ctx, by Principal, spec BotSpec) (Bot, error)
Update(ctx, by Principal, botID, patch BotPatch) error
Archive(ctx, by Principal, botID) error
Get(ctx, botID) (Bot, error)
List(ctx, ownerID) ([]Bot, error)
Main(ctx, ownerID) (Bot, error)
Directory(ctx, ownerID) ([]DirectoryEntry, error)   // 名稱、專長、狀態；給 contextpack 與 @ 補全
ReadPersona / WritePersona(ctx, by Principal, botID, text) error
MainTeamNotes(ctx, ownerID) (string, error)
CheckDelegation(ctx, fromBotID, toBotID) error   // 能不能把任務分派給這個 bot，給 orchestrator 的 Delegate
```

## 事件
- 發出：`bot.created`、`bot.updated`、`bot.archived`
- 訂閱：`user.created`（補建主 bot 與預設 persona；正常建立路徑由 identity 同步呼叫 `EnsureMain`）

## 運作方式
- 每位使用者恰好一個主 bot（`kind=main`），隨帳號建立；`EnsureMain` 先提交 bots 資料列，再呼叫 files 的 `EnsureBotFiles` 以實際 bot ID 建立 `bots/<bot>/` 與預設 persona.md、memory.md，最後發 `bot.created`，所以 `CreateOwner`／`CreateUser` 回傳時第一個 run 就可以組出 persona。主 bot 可以改名、改模型，但會一直存在。
- `tools_json` 記錄這個 bot 可用的工具群組：`composio`、`browser`、`sandbox`、`delegate`。實際能否使用還要通過 governance 的功能開關。
- `skills_json` 記錄額外啟用的 skills；團隊共用 skills 預設全部啟用。
- 模型與引擎偏好只是偏好；實際用哪個引擎由 engine 的 `Plan` 決定。
- **分派資格**：`CheckDelegation` 在下列條件都成立時通過，否則回傳帶代碼的錯誤（例如 `delegate_other_owner`），讓 bot 知道下一步：兩個 bot 屬於同一個擁有者、都沒有封存、來源 bot 的 `tools_json` 有 `delegate`、目標不是來源自己。分派深度由 orchestrator 依 tasks 表計算。

### M2 目錄的領域介面
`Registry` 共用原本的 `bots_bots` 與 Files 檔案介面，不另建目錄表。持有 `bot.manage` 的本人建立或編輯專職 bot，完成 Files 初始化才提交可見的資料列。名稱在同一擁有者的活動 bot 之間以 Unicode 大小寫折疊比對，供房間的 @ 名稱解析用。封存留下歷史及檔案，但不再列入活動目錄或分派；主 bot 仍保留。

分派端先從執行取得可信的擁有者，再呼叫 `CheckDelegation(ctx, ownerID, fromID, toID)`。目錄在單次查詢確認兩個 bot 都屬於該擁有者且仍活動，並檢查來源的 `delegate` 群組。事件在提交後才送出，作為重新讀取目錄的提示，由 M2 組裝層接入階段允許的 publisher。

## 擴充點
- 之後的主動式主 bot：在 bots 加上「主動設定」欄位（關注的訊號、可自行執行的範圍），由 proactive 模組讀取。
- bot 範本：預先定義好的專職 bot（研究員、工程師），建立時套用。

## 驗收重點
- 每位使用者永遠有且只有一個主 bot。
- persona 只能由擁有者修改；memory.md 可以由 bot 修改。
- Directory 的內容與 bots 表一致，更新後立即反映。
- `CheckDelegation` 每個條件都有測試。
