| 事件 | 發出者 | 欄位 | 訂閱者 |
|---|---|---|---|
| `user.created` | identity | user_id, unix_user | files、bots |
| `user.disabled` | identity | user_id | orchestrator |
| `device.paired` | identity | user_id, device_id | gateway |
| `device.revoked` | identity | user_id, device_id | gateway |
| `bot.created` | bots | bot_id, owner_id | gateway |
| `room.created` | messaging | room_id | gateway |
| `room.updated` | messaging | room_id | gateway |
| `message.created` | messaging | room_id, message_id, author, mentions, chain_id | orchestrator、gateway |
| `run.state_changed` | orchestrator | run_id, bot_id, room_id, from, to, error_code | gateway |
| `run.event` | orchestrator | run_id, engine_event | gateway |
| `file.delivered` | files | to_user, from_user, path | gateway |
| `access.requested` | sharing | request_id, requester, owner | gateway |
| `access.resolved` | sharing | request_id, outcome, delivery_id? | gateway |
| `credential.added` | credentials | credential_id, owner, status | gateway |
| `credential.status_changed` | credentials | credential_id, owner, status | gateway |
| `policy.changed` | governance | scope, user_id | orchestrator、gateway |
| `audit.appended` | audit | entry_id, actor, target_user_id, action | gateway |
| `task.created` | orchestrator | task_id, parent_run_id, assignee_bot_id | gateway |
| `future.event` | scheduler | future_id | later |
