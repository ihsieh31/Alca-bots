# contextpack

> 層：L2 ｜ 層次：5 ｜ 套件：`server/internal/domain/contextpack`
> 匯入：bots、messaging、files、governance ｜ 被誰使用：orchestrator

## 職責
為每次執行組裝「引擎要讀的東西」：工作目錄裡的指令檔（`AGENTS.md`、`CLAUDE.md`）、這次回合的輸入、附加的系統提示，以及平台 skills 的掛載。

## 擁有的資料
- 無資料表。
- 平台規則範本與平台 skills 放在 `skills/`（repo）→ 安裝到 `ALCA_ROOT/skills/`（唯讀）。

## 提供的操作
```go
Build(ctx, BuildInput) (Bundle, error)

type BuildInput struct {
    Run       RunInfo        // run id、模式、工作目錄
    Bot       Bot
    Room      Room
    Trigger   TriggerInfo    // 人類訊息、@、續跑結果、排程
    GuestDir  string         // guest 模式：sharing 準備的團隊可見內容目錄
}

type Bundle struct {
    InstructionFiles map[string][]byte   // 相對於工作目錄：AGENTS.md、CLAUDE.md
    AppendPrompt     string
    Input            []InputPart
    SkillDirs        []string
}
```

## 運作方式

### 指令檔內容（依序）
1. **平台規則**（約 1KB，範本）：你在 Alca 平台；用 alca 工具協作、分派、問人、申請檔案；R2 類操作用 `sandbox.exec`；需要人決定時用 `approval.ask`。
2. **身分**：bot 名稱、主 bot 或專職、擁有者。
3. **persona.md**。
4. **USER.md**：擁有者的個人偏好（`library/private/USER.md`），所有 bots 共用。
5. **TEAM.md**：團隊共通資訊，管理員維護。
6. **memory.md**：bot 的記憶，上限 8KB。超過時保留前 8KB，並附一句提示請 bot 整理記憶。
7. **房間資訊**：房間成員、可 @ 的 bots 與專長（來自 `bots.Directory`）。

### 回合輸入
- 「自你上次在這個房間發言以來的新訊息」，用 `messaging.Since` 取得，上限 8k tokens（以字數估算）。超過的部分以「還有 N 則較早訊息，可用 room.history 讀取」帶過。
- 續跑時，輸入是結果本身（核准結果、檔案位置、子任務結果）。
- 引擎或憑證切換後的第一個回合，附上房間近況摘要（最近 20 則訊息的節錄）。

### 模式差異
| 模式 | 指令檔包含 | 工作目錄 |
|---|---|---|
| normal | 全部 7 項 | `workspace/`，或分派任務的 worktree |
| guest | 平台規則（訪客版）、persona、team-notes、團隊可見內容的索引 | sharing 準備的臨時目錄 |
| admin_query | 平台規則（唯讀版）、persona、memory、房間資訊 | `workspace/`（唯讀） |

### 寫入
`Bundle` 由 engine 在啟動前寫進 `<home>/.alca/runs/<run>/` 與工作目錄；執行結束後保留 run 目錄 7 天以便除錯。

## 擴充點
- 主動式主 bot：加一種模式，帶入觸發它的事件摘要。
- 記憶整理：之後可以加「記憶整理」排程，由 bot 自己定期整理 memory.md。

## 驗收重點
- 每種模式的 Bundle 都有快照測試。
- guest 模式的 Bundle 只含團隊可見內容（以內容掃描測試驗證）。
- 8KB、8k tokens 上限生效。
