# ADR 0001：M1 契約收斂

- 日期：2026-12-17
- 狀態：已核准（M0 真機五項全數 PASS，使用者於 2026-12-17 核准進入 M1）
- 相關：[M1 計畫](../superpowers/plans/2026-12-17-m1.md)、[DECISIONS](../DECISIONS.md)、[STAGES](../STAGES.md)、[C1 protocol](../contracts/README.md)、[C2 host/RPC](../contracts/rpc.md)、[C3 快照與恢復](../DELIVERY.md)、[C4 事件](../contracts/events.md)

## 背景

M0 的真機報告 [2026-12-16T155957Z-f74fca4.md](../../verify/reports/2026-12-16T155957Z-f74fca4.md) 五項全數 PASS，選定引擎為 Claude Code 2.1.346。`main` 已打上 `stage/M0` 標籤，使用者核准切換到 M1。M1 的檔案／契約由各票並行實作，若沒有一份收斂紀錄，同一欄位會在不同檔案被改名、並存舊版或以假實作冒充未啟用能力。本 ADR 只記錄契約選擇，不改變 D23 的帳號隔離、worker 啟動方式與權限／擁有者邊界，因此不需要新的核心機制核准。

## 決定

1. **C1 共用型別**：Go `protocol` 是 HTTP JSON 與 RPC frame 的唯一來源；欄位用 snake_case JSON，ID 空值 `omitempty`，其餘必要欄位不省略，空 slice 回 `[]`。`PairResult.Session`、`Workspace.Root` 標 `json:"-"`；`EngineEvent` 在 `engine/events.go` 用 type alias，`protocol` 的鏡像供 RPC／Client JSON 共用，只序列化事件契約認得的欄位。List 固定 `{items:[...]}`，`GET /me` 固定 `{user,policy,min_client_version:"m1"}`，`POST message` 回 `{id,seq}`，cancel／resume 回 `Run`，錯誤回 `{error:Error}`。Request 對 owner 的投影移除 `source_run_id`，對 requester 才保留。金額用整數微美元、時間 UTC RFC3339。
2. **C2 foundation**：store 只有一條寫連線，`Write` 提交後才回 ACK；bus 的 Envelope 與型別化 payload 分離，payload 是 `json.RawMessage`，Publish 用具名 helper 讓 archcheck 追得到事件型別；host 只依 C2 的Accounts／Workers／Logins／FS 介面，`Token` 只經已驗對端的 socket 傳給成員 worker，不落磁碟或命令列。helper 的 RPC 參數 `name` 一律是未加前綴的短名稱，OS 帳號 `alca-<name>` 由 helper 自己組出，修掉 identity 範例的 `alca-alca-<name>`。
3. **C3 快照與恢復**：contextpack 不擁有資料表，`Build` 回 Snapshot；orchestrator 用 CAS 保存完整不可變 Snapshot JSON，續跑不重新 Build。Messages 重送比對原請求的 text 與可選 workspace_version；files 的 frozen version 由內容構成，引擎不能對 live workspace 用 `chmod` 冒充。取消與最終回覆以 `run:<id>:final` 的 winner CAS 競爭，finalization 意圖保存完整文字與事件摘要；恢復先補查 final message，再以 Status／StopAttempt 確認程序已收完才改 interrupted；用量先在 attempt 持久化再以穩定 ReceiptID 交 governance。Resume 以 owner＋run＋attempt＋snapshot＋workspace_version 綁定 checkpoint，缺可驗 checkpoint 回 `409 resume_confirmation_required`，人同意才用 `allow_fresh_attempt:true` 開新 attempt。Sharing stage 固定 request ID＋selection fingerprint，收據不可變，bytes 不進 DB。
4. **C4 事件**：完整 Registry 對照 events.md 所有列，M1 只啟用 [events.md 的 M1 表](../contracts/events.md#m1-啟用的事件)：identity 的 `user.created`→files、bots，`user.disabled`→orchestrator，`device.paired`／`device.revoked`→gateway；bots 的 `bot.created`→gateway；messaging 的 `room.created`／`room.updated`→gateway、`message.created`→orchestrator、gateway；orchestrator 的 `run.state_changed`／`run.event`→gateway；files、sharing、credentials、governance、audit 的事件也只交給表中列的 M1 訂閱者。identity 不訂閱 `run.state_changed`，orchestrator 不訂閱 `access.resolved`。payload 不加 attempt 欄位到外層；`run.event.engine_event` 是巢狀 `protocol.AttemptEvent`。事件丟失用 1 秒訊息補掃、5 秒帳號／home／主 bot／交付／收據補查及前景 15 秒 UI 快照補查追上，用 timer 與可注入 clock，不用忙迴圈。
5. **M1 明確不啟用**：第二引擎、MCP server／平台工具、run token、policy 風險核准、API key、tsnet／node binding、Web Push、離線歷史、瀏覽器、沙盒、工作樹寫入、sessiond、原生 App、Linux、備份與更新。未啟用操作回 `not_available`，不以成功的假實作代替。Claude Code 以 M0 實測的 `--permission-mode dontAsk`、allowedTools `Read,Grep,Glob`、`--restricted`、`--strict-mcp-config` 執行，不帶 `--mcp-config`／`--settings`／`--permission-prompt-tool`；每次回合結束就收程序，不保留熱程序。版本與 sha256 固定在 `version.json`，缺真證據的整合標 `needs-host`。Web UI 首次載入 JS＋CSS gzip ≤ 200KB。
6. **版本規則**：契約修改直接改原本的欄位、事件、端點與所有使用端，同一個 PR 帶遷移、測試、文件與 archcheck；不改已發佈的 migration 檔，不開 `v2`、平行表或第二套機制。只有核心機制（帳號隔離、worker 啟動方式、權限與擁有者邊界）的既有行為改動需要使用者核准（D24）。

## 理由

並行任務需要同一組型別、事件與 HTTP 形狀，否則介面會在組裝時才被發現不一致。把 M1 的實際啟用集合寫清楚，可避免把完整平台的設計誤當成已實作，也能讓 archcheck 準確擋下 M4／M5 的訂閱與未啟用能力。M0 已證明 Claude Code 在 strict read-only 下可完成唯讀回合、取消、續接與手機連線；M1 沿用同一組實測旗標，不重新引進尚未驗證的引擎或工具。

## 影響

- M0 的 `spikes/`、`verify/` 與其他未修改文件照原樣保留；T00 只改授權文件和新增本 ADR。
- 後續任務依 C1–C4 與本 ADR 的 M1 子集實作；新增事件先改 events.md 與 Registry，新增表先改模組文件與契約。
- 若真機證據要求改動核心機制，必須先另寫 ADR 並取得使用者核准，不能以本 ADR 或「M1 計畫」當作授權。
