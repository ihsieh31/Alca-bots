# 契約：內部事件（bus）

這張表是 bus 事件的**唯一來源**：每個事件叫什麼、由哪個模組發出、帶哪些欄位、哪些模組訂閱。模組文件的「事件」一節、`bus` 的登記表與程式碼都要和這張表一致，由測試檢查（見下方「怎麼檢查」）。

## 事件的用途與限制
事件讓「一件事發生後，其他模組各自反應」，發出者不需要知道誰在聽。為了讓誰聽誰始終看得出來，事件遵守這些規則：

- **事件只做通知**：名稱是「名詞.過去式」（`approval.resolved`），陳述一件已經發生的事。事件不帶命令；發出者需要對方做某件事、或需要結果才能繼續時，用直接呼叫或注入介面（[ARCHITECTURE §5](../ARCHITECTURE.md#5-模組之間怎麼互動)）。
- **狀態在發出者的表裡**：發出者先把狀態寫進自己的資料表、交易成功後才發事件。欄位只放 id 與訂閱者判斷「要不要處理」所需的小欄位；需要更多資料時，訂閱者呼叫擁有者的介面讀取。
- **一個事件只有一個發出模組**：表裡的「發出者」欄只寫一個模組。
- **訂閱者可以重複收到、也可能漏收**：訂閱者依事件 `id` 冪等處理；bus 佇列滿時會丟棄最舊的事件，訂閱者從擁有者的表補查（[foundation 的 bus](../modules/foundation.md#bus)）。
- **不保證跨事件類型的處理順序**：bus 對每個事件類型各有佇列與處理協程；同一事件類型對同一個訂閱者保持先進先出，但不同事件類型之間不保證先後。發出者需要固定順序時，應在同一個 goroutine 依序同步 `Publish`；訂閱者不要依賴收到順序，狀態以擁有者的資料表為準。
- **訂閱者在自己的模組裡反應**：處理函式呼叫自己模組的用例，交易範圍不跨模組。
- **每個事件一列**：同一列不放兩個事件，讓測試能逐一比對。

## M1 啟用的事件

M1 實際啟用的配對如下表；「完整平台」欄保留未来发展用的訂閱者，組裝測試只比對 M1：identity 發 `user.created`（files、bots）、`user.disabled`（orchestrator）、`device.paired` 與 `device.revoked`（gateway）；bots 發 `bot.created`（gateway）；messaging 發 `room.created`、`room.updated`（gateway）及 `message.created`（orchestrator、gateway）；orchestrator 發 `run.state_changed`、`run.event`（gateway）；files 發 `file.delivered`（gateway）；sharing 發 `access.requested`、`access.resolved`（gateway）；credentials 發 `credential.added`、`credential.status_changed`（gateway）；governance 發 `policy.changed`（orchestrator、gateway）；audit 發 `audit.appended`（gateway）。identity 在 M1 不訂閱 `run.state_changed`（run token 未啟用），orchestrator 在 M1 不訂閱 `access.resolved`；M4 才加入後者，只新增訂閱者，不改事件內容。下表同時列出未來可新增的訂閱者；測試依 M1 核對發佈點與實際訂閱，重要狀態一律從擁有者補查。事件遺失以 1 秒訊息補掃、5 秒帳號／home／主 bot／交付／收據補查及前景 15 秒 UI 快照補查追上，用 timer 與可注入的 clock，不用忙迴圈。

## 怎麼檢查
| 檢查 | 位置 | 失敗的情況 |
|---|---|---|
| 登記表對照 | `server/internal/foundation/bus/registry_test.go` | 解析本表，與 `bus.Registry` 比對事件名稱、發出者、訂閱者、欄位（payload 型別的 json tag）；任何一項不同就失敗 |
| 發佈與訂閱的身分 | `bus.For(module)`（執行時） | 每個模組拿到的是綁定模組名稱的 bus 用戶端，由 `cmd/alcad` 建立。發佈登記表上發出者不是自己的事件、或訂閱登記表上沒有列出自己的事件時回傳錯誤；測試與開發建置直接 panic |
| 程式碼的發佈點 | `server/tools/archcheck`（CI） | 掃描每個套件呼叫 `Publish` 時傳入的 payload 型別與 `Subscribe` 的事件清單，與 `bus.Registry` 比對；連測試沒跑到的發佈路徑也檢查得到 |
| 訂閱是否真的存在 | `server/cmd/alcad` 的組裝測試 | 用假的外部依賴組裝全部模組後，實際註冊的 (模組, 事件) 訂閱必須和登記表完全相同，沒有多也沒有少 |
| 模組文件 | `server/tools/archcheck`（CI） | `docs/modules/*.md` 的「事件」一節列出的發出與訂閱，必須和本表相同（gateway 的文件引用本表，不另列） |

## 欄位
每個事件都帶：`id`、`ts`、`type`、`user_ids`（相關使用者，供 gateway 分流與 notify 判斷）。下表列出其餘欄位；`Envelope` 與型別化 payload 分離，payload 以 `json.RawMessage` 保存。M1 完整啟用集合與訂閱者見上一節，下表「訂閱者」是完整平台的最终结果；archcheck 與組裝測試依 M1 子集驗證，不把 M4／M5 的訂閱者算進去。`run.event` 的 `engine_event` 是巢狀的 C1 `protocol.AttemptEvent` JSON：`{"run_id":"…","attempt_id":"…","seq":0,"event":{…}}`（`event` 使用 `protocol.EngineEvent` 只序列化本表認得的欄位）；`run_id`、`attempt_id` 只出現在巢狀物件，外層事件欄位不加 attempt。

| 事件 | 發出者 | 欄位 | 訂閱者 |
|---|---|---|---|
| `user.created` | identity | user_id, unix_user | files、bots |
| `user.disabled` | identity | user_id | orchestrator、browser |
| `device.paired` | identity | user_id, device_id | gateway、notify |
| `device.revoked` | identity | user_id, device_id | gateway、notify |
| `bot.created` | bots | bot_id, owner_id | gateway |
| `bot.updated` | bots | bot_id, owner_id | gateway |
| `bot.archived` | bots | bot_id, owner_id | gateway |
| `room.created` | messaging | room_id | gateway |
| `room.updated` | messaging | room_id | gateway |
| `message.created` | messaging | room_id, message_id, author, mentions, chain_id | orchestrator、gateway、notify |
| `message.updated` | messaging | room_id, message_id | gateway |
| `run.state_changed` | orchestrator | run_id, bot_id, room_id, from, to, error_code | gateway、notify、identity、sandbox |
| `run.event` | orchestrator | run_id, engine_event | gateway |
| `task.created` | orchestrator | task_id, parent_run_id, assignee_bot_id | gateway |
| `task.completed` | orchestrator | task_id, parent_run_id, assignee_bot_id, result_message_id | orchestrator、gateway、notify |
| `chain.halted` | orchestrator | chain_id, reason | gateway、notify |
| `approval.requested` | policy | approval_id, run_id, risk, summary | orchestrator、notify、gateway |
| `approval.resolved` | policy | approval_id, run_id, outcome | orchestrator、notify、gateway |
| `approval.expired` | policy | approval_id, run_id | orchestrator、notify、gateway |
| `access.requested` | sharing | request_id, requester, owner | notify、gateway |
| `access.resolved` | sharing | request_id, outcome, delivery_id? | orchestrator、notify、gateway |
| `grant.revoked` | sharing | grant_id | gateway |
| `guest.answered` | sharing | owner_id, asker_id, room_id | gateway |
| `file.delivered` | files | to_user, from_user, path | gateway |
| `file.visibility_changed` | files | user_id, path, area | gateway |
| `credential.added` | credentials | credential_id, owner, status | gateway |
| `credential.removed` | credentials | credential_id, owner, status | gateway |
| `credential.status_changed` | credentials | credential_id, owner, status | notify、gateway |
| `policy.changed` | governance | scope, user_id | orchestrator、gateway |
| `budget.threshold` | governance | user_id, level[warn\|blocked], spent, budget | notify、gateway |
| `connector.changed` | connectors | user_id, provider | gateway |
| `sandbox.opened` | sandbox | sandbox_id, run_id | gateway |
| `sandbox.applied` | sandbox | sandbox_id, run_id | gateway |
| `sandbox.closed` | sandbox | sandbox_id, run_id | gateway |
| `browser.instance_started` | browser | user_id | control |
| `browser.instance_stopped` | browser | user_id | control |
| `browser.handoff_needed` | browser | handoff_id, user_id, run_id, url | notify、gateway |
| `browser.handoff_done` | browser | handoff_id, run_id | orchestrator、gateway |
| `schedule.fired` | scheduler | schedule_id, bot_id, room_id, prompt, late | orchestrator |
| `schedule.created` | scheduler | schedule_id, needs_approval | notify、gateway |
| `audit.appended` | audit | entry_id, actor, target_user_id, action | gateway、notify |

每個訂閱者為什麼要聽、聽到後做什麼，寫在該模組文件的「事件」一節。

## 新增或修改事件
在同一個 PR 內：
1. 在本表加一列或改一列。
2. 在 `server/internal/foundation/bus/events.go` 加 payload 型別與事件常數，在 `registry.go` 登記發出者與訂閱者。
3. 更新發出者與訂閱者的模組文件。
4. 跑 `go test ./internal/foundation/bus/...` 與 `archcheck`；上面的檢查會指出漏改的地方。

訂閱一個既有事件也要改本表的訂閱者欄，否則 `bus.For` 會拒絕訂閱。
