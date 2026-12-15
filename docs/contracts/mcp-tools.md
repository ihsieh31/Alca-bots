# 契約：平台工具（alca MCP）

每次執行只掛一個 MCP server：`alca`（`http://127.0.0.1:7780/mcp/alca`，帶 run token）。引擎的 `tools/list` 只看到下面 4 個工具；平台工具與 Composio 工具都列在指令檔的**工具目錄**裡，要用時經 `tool.describe` 讀說明、經 `tool.call` 呼叫（機制見 [modules/mcp.md](../modules/mcp.md#三段式目錄--說明--呼叫)，決策見 [DECISIONS D18](../DECISIONS.md)）。

文件其他地方寫「bot 呼叫 `task.delegate`」，指的就是 `tool.call(name="task.delegate", args)`。

## 引擎看到的工具

| 工具 | 參數 | 回傳 | 說明（寫進 `tools/list` 的描述，越短越好） |
|---|---|---|---|
| `tool.search` | query, toolkit?, limit?（預設 10，最多 10） | `[{name, summary}]` | 依關鍵字找工具。目錄只列了 toolkit 時用這個找到工具名稱 |
| `tool.describe` | names[]（1–5 個） | `[{name, description, input_schema}]` | 讀工具的完整說明與參數。第一次用某個工具前先讀 |
| `tool.call` | name, args（物件） | 工具的結果 | 呼叫工具目錄中的工具；沒讀過說明時回傳說明而不執行 |
| `permission` | tool_name, input | allow / deny + 訊息 | Claude Code 的 `--permission-prompt-tool` 入口，由引擎自動呼叫；Codex 的執行不列這個工具 |

- 4 個工具的定義（名稱 + 描述 + schema）合計 ≤ GOALS [§8.6](../GOALS.md#86-每次請求的固定內容) 的「平台 MCP 工具定義」上限，由 mcp 的快照測試把關。
- 描述只寫「這個工具做什麼、何時用」；用法範例與注意事項放在各工具自己的 `description`（經 `tool.describe` 才讀到）。

## 工具目錄的格式

由 mcp 的 `Catalog` 產生、contextpack 寫進指令檔，放在平台規則之後：

```
## 工具
要用工具時：先 tool.describe 讀說明，再 tool.call 呼叫。只列 toolkit 的，用 tool.search 找工具名稱。
平台：
- room.post：在房間發訊息
- task.delegate：把工作交給自己的專職 bot
- …（這次執行可用的平台工具，一行一個）
Composio：
- github（58 個工具）：issue、PR、repo、檔案
- gmail（23 個工具）：讀信、搜尋、寄信、草稿
```

- 平台工具一行一個，用下表的「一句話」欄；Composio 每個 toolkit 一行，不列單一工具。
- 只列這次執行可用的工具（執行模式、bot 的 `tools_json`、governance 功能開關、成員啟用的 toolkit）。
- 每行 ≤ 30 tokens；整段長度上限見 GOALS §8.6。

## 平台工具（經 tool.call 呼叫）

| 工具 | 一句話（目錄用） | 參數 | 回傳 | normal | guest | admin_query | 用例 |
|---|---|---|---|:-:|:-:|:-:|---|
| `room.post` | 在房間發訊息 | room?, text | message_id | ✓ | | | messaging.Post |
| `room.history` | 讀房間較早的訊息 | room?, before?, limit | messages | ✓ | | ✓（被查者的房間） | messaging.History |
| `bots.list` | 列出自己的 bots 與專長 | — | 擁有者的 bots、專長、狀態 | ✓ | | ✓ | bots.Directory |
| `task.delegate` | 把工作交給自己的專職 bot | bot, title, instructions, files[], wait? | task_id 或結果 | ✓ | | | orchestrator.Delegate |
| `task.status` | 查分派任務的狀態 | task_id | 狀態與結果 | ✓ | | | orchestrator.TaskStatus |
| `team.people` | 列出團隊成員與主 bot | — | 成員與主 bot | ✓ | | | identity、bots |
| `team.ask` | 問別的成員的主 bot | user, question | 回答（最多等 3 分鐘） | ✓ | | | sharing.AskMainBot |
| `files.list_team` | 看別人的團隊可見檔案 | user, path? | 團隊可見檔案 | ✓ | | | sharing.ListTeamFiles |
| `files.request` | 申請別人的檔案 | user, description, paths?, reason | request_id（非同步） | ✓ | | | sharing.RequestFiles |
| `files.fetch` | 取回已核准的檔案 | user, path | 投遞後的路徑 | ✓ | | | sharing.Fetch |
| `guest.needs_consent` | 需要私人內容時替提問者申請 | description | request_id | | ✓ | | sharing.RequestFiles（以提問者名義） |
| `sandbox.exec` | 在沙盒執行有風險的指令 | cmd, network?, timeout? | exit_code, stdout, stderr | ✓ | | | sandbox.Exec |
| `sandbox.diff` | 看沙盒裡的變更 | — | 變更清單 | ✓ | | | sandbox.Diff |
| `sandbox.apply` | 把沙盒的變更寫回 | paths? | 寫回結果 | ✓ | | | sandbox.Apply |
| `approval.ask` | 請擁有者做決定 | action, detail | 結果，或 approval_id（非同步） | ✓ | | | policy.Ask + Wait |
| `notify.owner` | 通知擁有者 | text, urgency | — | ✓ | | | notify.Notify |
| `schedule.create` | 建立排程 | when, prompt, room? | schedule_id | ✓ | | | scheduler.Create |
| `schedule.list` / `schedule.delete` | 查看或刪除排程 | … | … | ✓ | | | scheduler |

完整的 `description` 與 `input_schema` 在 `server/internal/edge/mcp/tools.go`，只在 `tool.describe` 時送給引擎。

## Composio 工具（經 tool.call 呼叫）
- 名稱用 Composio 的原名（例如 `GMAIL_SEND_EMAIL`）；`tool.search` 與 `tool.describe` 的結果都用這個名稱。
- 說明與 schema 是 connectors 快取的上游內容，原樣回傳。
- 讀寫分類與把關見 [modules/connectors.md](../modules/connectors.md)、[modules/mcp.md](../modules/mcp.md#composio-轉接)。

## 回覆的寫法
工具結果用簡短的自然語言加上結構化資料。遇到需要等待或被拒絕時，結果要告訴 bot 下一步可以做什麼，例如：
- 「已送出存取請求 #req_12，擁有者決定後會通知你。你可以先結束這個回合。」
- 「這個指令會安裝套件，請改用 sandbox.exec 執行。」
- 「本月預算已用完，請告訴使用者聯絡管理員。」
- 「你還沒讀過 GMAIL_SEND_EMAIL 的說明，說明如下。請依說明重新呼叫。」

## 執行模式的能力摘要
| 模式 | 用途 | 系統帳號 | 工作目錄 |
|---|---|---|---|
| normal | 一般工作 | `alca-<owner>` | `workspace/` 或任務 worktree |
| guest | 回答其他成員的問題 | `_alca_guest` | 對方團隊可見內容的臨時複本 |
| admin_query | 回答管理員的查詢 | `alca-<target>`，唯讀 | `workspace/`（唯讀） |
