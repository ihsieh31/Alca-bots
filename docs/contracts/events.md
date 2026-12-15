# 契約：內部事件（bus）

每個事件都帶：`id`、`ts`、`type`、`user_ids`（相關使用者，供 gateway 分流與 notify 判斷）。下表列出其餘欄位。

| 事件 | 發出者 | 欄位 | 訂閱者 |
|---|---|---|---|
| `user.created` | identity | user_id, unix_user | files、bots |
| `user.disabled` | identity | user_id | orchestrator（取消執行）、browser |
| `device.paired` / `device.revoked` | identity | user_id, device_id | gateway（斷開連線）、notify |
| `bot.created` / `bot.updated` / `bot.archived` | bots | bot_id, owner_id | gateway |
| `room.created` / `room.updated` | messaging | room_id | gateway |
| `message.created` | messaging | room_id, message_id, author, mentions, chain_id | orchestrator、gateway、notify |
| `message.updated` | messaging | room_id, message_id | gateway |
| `run.state_changed` | orchestrator | run_id, bot_id, room_id, from, to, error_code | gateway、notify、identity、sandbox |
| `run.event` | orchestrator | run_id, engine_event | gateway |
| `task.created` / `task.completed` | orchestrator | task_id, parent_run_id, assignee_bot_id, result_message_id | orchestrator、gateway、notify |
| `chain.halted` | orchestrator | chain_id, reason | gateway、notify |
| `approval.requested` | policy | approval_id, run_id, risk, summary | orchestrator、notify、gateway |
| `approval.resolved` / `approval.expired` | policy | approval_id, run_id, outcome | orchestrator、notify、gateway |
| `access.requested` | sharing | request_id, requester, owner | notify、gateway |
| `access.resolved` | sharing | request_id, outcome, delivered_path | orchestrator、notify、gateway |
| `grant.revoked` | sharing | grant_id | gateway |
| `guest.answered` | sharing | owner_id, asker_id, room_id | gateway |
| `file.delivered` | files | to_user, from_user, path | gateway |
| `file.visibility_changed` | files | user_id, path, area | gateway |
| `credential.added` / `credential.removed` / `credential.status_changed` | credentials | credential_id, owner, status | notify、gateway |
| `policy.changed` | governance | scope, user_id | orchestrator（重算上限）、gateway |
| `budget.threshold` | governance | user_id, level[warn|blocked], spent, budget | notify、gateway |
| `connector.changed` | connectors | user_id, provider | gateway |
| `sandbox.opened` / `sandbox.applied` / `sandbox.closed` | sandbox | sandbox_id, run_id | gateway |
| `browser.instance_started` / `browser.instance_stopped` | browser | user_id | control（指標） |
| `browser.handoff_needed` | browser | handoff_id, user_id, run_id, url | notify、gateway |
| `browser.handoff_done` | browser | handoff_id, run_id | orchestrator、gateway |
| `schedule.fired` | scheduler | schedule_id, bot_id, room_id, prompt, late | orchestrator |
| `schedule.created` | scheduler | schedule_id, needs_approval | notify、gateway |
| `audit.appended` | audit | entry_id, actor, target_user_id, action | gateway、notify |

新增事件時：在這張表加一列，在 `bus/events.go` 加型別，並註明訂閱者。
