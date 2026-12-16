# Claude stream-json 錄製資料

`recorded/` 放的是 Claude Code `2.1.346` 在 M0 真機產生的 stream-json 事件，經清理後變成可公開的契約錄製；不是手寫樣本。`TestRecordedClaudeContract` 會讀取每個 `.jsonl`，逐行交給 `Parser.Feed`，呼叫 `Parser.Finish`，再和 `expected-events.json` 的完整正規化事件序列比對。測試同時檢查檔頭與敏感字串，不會在資料缺失時靜略過。

每個錄製檔第一行是 `_meta` 檔頭，欄位為 `program`、`version`、`recorded`、`host`。同一行也保留 `program`、`tool`、`version`、`date`、`recorded`、`os`，給 `server/tools/archcheck` 核對真錄製來源。其餘每行是原始 stream-json 事件。

清理規則：

- `session_id`、`uuid`、message id、tool use id、request id 換成固定假值；同一檔內一致對應。
- 絕對工作區路徑換成 `<workspace>/...`，外部路徑換成 `<outside>/...`。
- 移除或遮蔽帳號、email、組織、token、API key、主機名與使用者名稱欄位；內建 plugin 來源統一為 `cc-plugin-builtin`。
- 保留事件型別、欄位結構、工具呼叫／拒絕與 `result` 用量欄位。
- 移除無法安全公開的帳號內文與模型 thinking/signature；系統層級的純字串 `message` 也會移除，避免與 parser 的物件型 `message` 衝突。

目前案例：

- `h4-answer.jsonl`：一般回合的最終答案與 result 用量。
- `m0-readonly.jsonl`：唯讀問答、工具結果與 result 用量。
- `m0-modify-denied.jsonl`：改檔工具被拒與最終說明。
- `m0-outside-denied.jsonl`：讀取外部檔被拒與最終說明。
- `m0-cancel.jsonl`：取消回合留下的 session 與用量。
- `m0-resume-seed.jsonl`、`m0-resume.jsonl`：帶固定 session id 的續接回合。
- `qa.jsonl`、`tools.jsonl`、`auth-error.jsonl`、`resume.jsonl`：**needs-host**。這四份清理過的合成錄製尚未由真主機提供，T40 不建立、不捏造內容；缺少這些檔只代表真錄製案例未執行，不影響既有 recorded 案例。

核准工具、錯誤碼映射與完整平台事件仍屬未來階段，不用這些錄製偽造。新增或改變事件模式時，必須同時更新對應的 `.jsonl` 與 `expected-events.json`，不得只放檔不比對。
