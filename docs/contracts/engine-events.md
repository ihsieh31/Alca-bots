# 契約：引擎正規化事件（轉接器 → orchestrator）

每種引擎轉接器都把自己的輸出轉成這組事件。orchestrator、gateway、客戶端只依賴這組事件，所以換引擎或引擎改版時，影響範圍只在轉接器。

| 事件 | 欄位 | 說明 |
|---|---|---|
| `session` | session_id | 引擎的 session ID；orchestrator 存回 engine_sessions |
| `text.delta` | text | 回覆文字片段 |
| `text.done` | text | 一段完整回覆 |
| `reasoning.summary` | text | 思考摘要（引擎有提供時） |
| `tool.call` | call_id, name, category[shell\|file\|mcp\|web\|other], input_summary, input | 工具開始 |
| `tool.result` | call_id, ok, output_summary, output_ref | 工具結束；完整輸出存檔，`output_ref` 指向它 |
| `file.changed` | paths[] | 本回合改動的檔案 |
| `approval.needed` | approval_id | 引擎在等某個核准（由 policy 建立） |
| `usage` | tokens_in, tokens_out, cached_in | 引擎回報的用量（訂閱模式可能沒有） |
| `notice` | level, text | 引擎的提示訊息，例如額度快用完 |
| `done` | status[ok\|interrupted\|limit], final_text | 回合結束 |
| `error` | code, message, retryable | 失敗 |

**錯誤代碼**：`auth_expired`、`quota_exhausted`、`rate_limited`、`provider_error`、`process_crashed`、`stalled`、`invalid_request`。

**轉接器的契約測試**：每種引擎錄一組真實輸出（簡單問答、工具呼叫、核准、錯誤、續接），轉接器把它們轉成本表事件，結果與期望檔比對。錄製檔的格式、來源與對真程式的重驗見 [TESTING.md](../TESTING.md#假的東西放哪裡行為從哪裡來)。
