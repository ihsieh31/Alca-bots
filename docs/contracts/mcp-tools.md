# 契約：平台工具（alca MCP）

每次執行都會掛上名為 `alca` 的 MCP server（`http://127.0.0.1:7780/mcp/alca`，帶 run token）。`tools/list` 只回傳該執行模式可用的工具。

## 工具

| 工具 | 參數 | 回傳 | normal | guest | admin_query | 用例 |
|---|---|---|:-:|:-:|:-:|---|
| `room.post` | room?, text | message_id | ✓ | | | messaging.Post |
| `room.history` | room?, before?, limit | messages | ✓ | | ✓（被查者的房間） | messaging.History |
| `bots.list` | — | 擁有者的 bots、專長、狀態 | ✓ | | ✓ | bots.Directory |
| `task.delegate` | bot, title, instructions, files[], wait? | task_id 或結果 | ✓ | | | orchestrator.Delegate |
| `task.status` | task_id | 狀態與結果 | ✓ | | | orchestrator.TaskStatus |
| `team.people` | — | 成員與主 bot | ✓ | | | identity、bots |
| `team.ask` | user, question | 回答（最多等 3 分鐘） | ✓ | | | sharing.AskMainBot |
| `files.list_team` | user, path? | 團隊可見檔案 | ✓ | | | sharing.ListTeamFiles |
| `files.request` | user, description, paths?, reason | request_id（非同步） | ✓ | | | sharing.RequestFiles |
| `files.fetch` | user, path | 投遞後的路徑 | ✓ | | | sharing.Fetch |
| `guest.needs_consent` | description | request_id | | ✓ | | sharing.RequestFiles（以提問者名義） |
| `sandbox.exec` | cmd, network?, timeout? | exit_code, stdout, stderr | ✓ | | | sandbox.Exec |
| `sandbox.diff` | — | 變更清單 | ✓ | | | sandbox.Diff |
| `sandbox.apply` | paths? | 寫回結果 | ✓ | | | sandbox.Apply |
| `approval.ask` | action, detail | 結果，或 approval_id（非同步） | ✓ | | | policy.Ask + Wait |
| `notify.owner` | text, urgency | — | ✓ | | | notify.Notify |
| `schedule.create` | when, prompt, room? | schedule_id | ✓ | | | scheduler.Create |
| `schedule.list` / `schedule.delete` | … | … | ✓ | | | scheduler |
| `permission` | tool_name, input | allow / deny + 訊息 | ✓ | ✓ | ✓ | policy.Decide |

`permission` 是 Claude Code 的 `--permission-prompt-tool` 入口，由引擎自動呼叫。

## 回覆的寫法
工具結果用簡短的自然語言加上結構化資料。遇到需要等待或被拒絕時，結果要告訴 bot 下一步可以做什麼，例如：
- 「已送出存取請求 #req_12，擁有者決定後會通知你。你可以先結束這個回合。」
- 「這個指令會安裝套件，請改用 sandbox.exec 執行。」
- 「本月預算已用完，請告訴使用者聯絡管理員。」

## 執行模式的能力摘要
| 模式 | 用途 | 系統帳號 | 工作目錄 |
|---|---|---|---|
| normal | 一般工作 | `alca-<owner>` | `workspace/` 或任務 worktree |
| guest | 回答其他成員的問題 | `_alca_guest` | 對方團隊可見內容的臨時複本 |
| admin_query | 回答管理員的查詢 | `alca-<target>`，唯讀 | `workspace/`（唯讀） |
