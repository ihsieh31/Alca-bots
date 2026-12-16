# Claude stream-json 錄製資料

本目錄目前沒有清理過且具版本檔頭的真錄製，因此 `TestRecordedClaudeContract` 明確 skip，並輸出 `needs-host`；這不代表引擎真機通過。

T17 依計畫只做 schema 邊界單元測試。資料必須由 T34 以 `version.json` 釘版的真 Claude Code 產生，再由 T40 清理個人路徑、token、pair/login code、cookie 與私人內容，並在檔頭記錄引擎版本、sha256 與產生時間後才能放入本目錄。手寫事件不得標成 `recorded`。

T40 需要補的真契約案例：

- 簡單問答：`system(init)` → `assistant(text)` → `result(success)`，檢查 `session`、`text.done`、`done` 的順序與 final text。
- 工具呼叫：`tool_use`／`tool_result` 配對、`input`、`input_summary`、`category` 與 `usage`。
- 核准：M1 未接核准工具；此案例保留完整平台設計，目前標記 `needs-host`，不得假造 `approval.needed`。
- 錯誤：涵蓋 `auth_expired`、`quota_exhausted`、`rate_limited`、`provider_error`、`process_crashed`、`stalled`、`invalid_request` 的映射。
- 續接：帶 `--resume` 的回合，確認 `session_id` 與 checkpoint 綁定；不得借另一 run 的 session。

錄製檔放置後，`TestRecordedClaudeContract` 會逐行交給 `Parser.Feed`，並呼叫 `Parser.Finish`；新模式需同時更新期望事件序列，不能只放檔不比對。
