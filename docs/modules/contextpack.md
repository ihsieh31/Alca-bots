# contextpack

> 層：L2 ｜ 層次：5 ｜ 套件：`server/internal/domain/contextpack`
> 匯入：bots、messaging、files、governance ｜ 被誰使用：orchestrator
> 注入的介面：`ToolCatalog`（mcp 實作）

## 職責
為每次執行組裝「引擎要讀的東西」：工作目錄裡的指令檔（`AGENTS.md`、`CLAUDE.md`）、這次回合的輸入、附加的系統提示，以及平台 skills 的掛載。並負責讓「每次請求都會帶的固定內容」維持在 [GOALS §8.6](../GOALS.md#86-每次請求的固定內容) 的預算內。

M1 的 contextpack **不擁有資料表**、不掛 MCP server、不帶 run token；`Build` 回傳的 Snapshot 由 orchestrator 保存到自己的表，固定完整的 bot/persona/USER/TEAM/指令內容，不只記版本號。第一次 attempt 建立前 CAS 寫入，續跑只讀原 Snapshot，不重新 Build；固定 4 個平台工具定義、`tools/list` 與詳細說明都留到完整平台。Web UI 首次載入 JS＋CSS gzip ≤ 200KB。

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
    Task      *TaskInfo      // 分派任務：task id 與程式專案（有專案時用 worktree 當工作目錄）
    GuestDir  string         // guest 模式：sharing 準備的團隊可見內容目錄
}

type Bundle struct {
    InstructionFiles map[string][]byte   // 相對於工作目錄：AGENTS.md、CLAUDE.md
    AppendPrompt     string
    Input            []InputPart
    SkillDirs        []string
    FixedTokens      FixedTokens         // 各段固定內容的估算 token 數，供測試與 control 指標
}

EstimateTokens(text string) int          // 估算函式：CJK 字 1 token、其他每 4 字元 1 token；8k 上限與 §8.6 預算共用
```

## 需要注入的介面
```go
type ToolCatalog interface {             // mcp 實作，見 modules/mcp.md 的「工具目錄」
    Catalog(ctx, run RunInfo, bot Bot) (string, error)
}
```

## 運作方式

### 指令檔內容（依序）
1. **平台規則**（範本，≤ 400 tokens）：你在 Alca 平台；協作、分派、問人、申請檔案都用平台工具；R2 類操作用 `sandbox.exec`；需要人決定時用 `approval.ask`。只寫規則，不寫工具的參數與用法（那些在工具說明裡，要用時才讀）。
2. **工具目錄**：`ToolCatalog.Catalog` 的輸出，列出這次執行可用的工具名稱與一句話（格式見 [contracts/mcp-tools.md](../contracts/mcp-tools.md#工具目錄的格式)）。
3. **身分**：bot 名稱、主 bot 或專職、擁有者。
4. **persona.md**。
5. **USER.md**：擁有者的個人偏好（`library/private/USER.md`），所有 bots 共用。
6. **TEAM.md**：團隊共通資訊，管理員維護。
7. **memory.md**：bot 的記憶，上限 8KB。超過時保留前 8KB，並附一句提示請 bot 整理記憶。
8. **房間資訊**：房間成員、可 @ 的 bots 與專長（來自 `bots.Directory`）。

### 固定內容的預算
每次請求都會帶、而且由平台產生的內容，合稱「平台固定內容」，預算見 GOALS §8.6：

| 部分 | 來源 | 怎麼維持在預算內 |
|---|---|---|
| 平台規則 | contextpack 的範本 | 只寫規則；範本改動時 CI 量測 |
| 工具目錄 | mcp 的 `Catalog` | 只列名稱與一句話；Composio 只列 toolkit |
| 平台 MCP 工具定義 | mcp 的 `tools/list`（4 個工具，M1 未掛） | 固定 4 個，與接上多少工具無關；M1 不帶工具定義，詳細說明放在 `tool.describe` 才讀得到的地方 |
| 平台 skills 的描述 | `ALCA_ROOT/skills/*/SKILL.md` 的 name 與 description | 引擎只預先載入 name 與 description，內文要用時才讀；description 一句話（≤ 60 tokens） |

- **每段內容只出現一次**：平台規則、工具目錄、身分只寫在指令檔。`AppendPrompt` 只放指令檔沒有、這次執行才有的內容（例如 guest 模式的提問者是誰）；沒有就不帶。
- persona、USER.md、TEAM.md、memory.md、房間資訊由使用者或 bot 撰寫，不算平台固定內容；memory.md 沿用 8KB 上限。
- `Build` 依 `EstimateTokens` 計算 `FixedTokens`；超過上限時仍照常組裝，但寫一筆警告 log，CI 的快照測試則直接失敗。
- 引擎自帶的系統提示與內建工具（Claude Code、Codex 本身）不在平台控制內，不算進預算；S7 量測一次，數字寫進 GOALS §8.6 的說明。

### 回合輸入
- 人類訊息觸發時，用 `trigger_seq` 查該房當時可見的歷史，確保觸發訊息完整出現在主要輸入；在 8k token 歷史預算內選取較早的內容。房間歷史工具啟用後可列出較早內容的參照。
- **輸入快照**：第一次嘗試前寫入、之後不改。內容是觸發訊息 ID、可讀的 seq 範圍（`<= trigger_seq`）、訊息提交時固定的工作區版本、bot 與指令版本、選定片段與摘要。續跑重用同一份，不依當下最新的訊息或工作區重新拉。做法與理由見 [DELIVERY §3](../DELIVERY.md#3-每個-run-讀哪份輸入)。
- 手動續跑沿用原快照，已確認可恢復的引擎 checkpoint 可接回原回合。因新資料或自動交接而繼續，附上該次新的結果或已授權參照。
- 引擎或憑證切換後的第一個回合，附上房間近況摘要（最近 20 則訊息的節錄）。

### 模式差異
| 模式 | 指令檔包含 | 工作目錄 |
|---|---|---|
| normal | 全部 8 項 | `workspace/`，或分派任務的 worktree |
| guest | 平台規則（訪客版）、工具目錄（只有 guest 可用的工具）、persona、team-notes、團隊可見內容的索引 | sharing 準備的臨時目錄 |
| admin_query | 平台規則（唯讀版）、工具目錄（只有 admin_query 可用的工具）、persona、memory、房間資訊 | `workspace/`（唯讀） |

### 工作目錄
- normal 模式預設是 `workspace/`。
- 分派任務帶有程式專案時，呼叫 `files.CreateWorktree(user, repo, taskID)` 取得 `projects/<repo>/.worktrees/<task>`；同一個任務再次組裝時沿用同一個目錄。orchestrator 只傳入任務資訊。

### 寫入
`Bundle` 由 engine 在啟動前寫到成員私有的 `<home>/.alca/runs/<run>/<attempt>/`，將該目錄中的指令與引擎設定指定給 adapter。每次嘗試一個目錄，不寫回共用工作區、persona 或其他嘗試的目錄；工作目錄仍是 Files 提供的唯讀版本，或日後明確授權的暫存／工作樹。依資料保留政策清理私有檔案，除錯用的公開案例使用合成資料。

## 擴充點
- 主動式主 bot：加一種模式，帶入觸發它的事件摘要。
- 記憶整理：之後可以加「記憶整理」排程，由 bot 自己定期整理 memory.md。

## 驗收重點
- 每種模式的 Bundle 都有快照測試。
- [R1–R3](../TESTING.md#m1-必測案例)：連發兩則時 A 的快照不含 B；排隊時換工作區不影響已排隊的 run；續跑用原快照，兩次嘗試寫在不同目錄、共用工作區不變。
- guest 模式的 Bundle 只含團隊可見內容（以內容掃描測試驗證）。
- 8KB、8k tokens 上限生效。
- 每種模式的平台規則、工具目錄、平台 skills 描述各自 ≤ GOALS §8.6 的上限；加上 mcp 量到的 `tools/list` 長度，合計也在上限內（CI 效能檢查）；用假的 `ToolCatalog` 分別接 0 個與 10 個 toolkit，差距 ≤ 300 tokens。
- 同一段內容不會同時出現在指令檔與 `AppendPrompt`（快照測試比對）。
