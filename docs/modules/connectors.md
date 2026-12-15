# connectors

> 層：L2 ｜ 層次：3 ｜ 套件：`server/internal/domain/connectors`
> 匯入：identity、credentials ｜ 被誰使用：mcp（轉接、工具目錄）、policy（工具分類）、gateway

## 職責
管理每位成員的 Composio 連線；維護 Composio 工具的**目錄**（toolkit、一句話摘要、快取的 schema），讓 mcp 能按需提供工具說明；維護工具的讀／寫分類，讓 policy 能判斷哪些工具呼叫是對外動作。

## 擁有的資料
```
connector_accounts(user_id, provider[composio], credential_id, settings_json, status, updated_at)
tool_catalog(provider, tool_name, toolkit, summary, description, input_schema_json, schema_hash,
             effect[read|write|unknown], source[metadata|rule|admin], updated_at)
toolkits(provider, toolkit, summary, tool_count, updated_at)
tool_catalog_fts                                         -- FTS5：tool_name、summary、description
```

## 提供的操作
```go
Connect(ctx, by Principal, provider, credentialID, settings) error
Disconnect(ctx, by Principal, provider) error
Status(ctx, userID) ([]ConnectorStatus, error)
Upstream(ctx, userID, provider) (Upstream, error)     // URL + 要注入的認證標頭，給 mcp 轉接
Classify(ctx, provider, toolName) (Effect, error)      // 給 policy
RefreshCatalog(ctx, userID) error                       // 從上游的工具清單更新目錄、schema 與分類
Toolkits(ctx, userID) ([]ToolkitEntry, error)           // 成員已啟用的 toolkit：名稱、一句話、工具數；給 mcp 的工具目錄
SearchTools(ctx, userID, query, toolkit string, limit int) ([]ToolSummary, error)   // 名稱 + 一句話
Describe(ctx, userID, names []string) ([]ToolSpec, error)  // 完整描述與 input_schema；找不到時先 RefreshCatalog 再試一次
SetEffect(ctx, admin Principal, provider, tool, effect) error
```

## 事件
- 發出：`connector.changed`
- 訂閱：—

## 運作方式
- 成員在「我 → 連線」貼上 Composio API key（存入 credentials），並選擇要啟用的 toolkits。
- Composio 不直接掛給引擎。bot 從指令檔的工具目錄知道有哪些 toolkit，用 `tool.search` / `tool.describe` / `tool.call` 使用（[modules/mcp.md](./mcp.md)）；mcp 呼叫時用 `Upstream` 取得該成員的上游位址與認證，轉發出去。
- **目錄**：
  1. `RefreshCatalog` 在連線、改 toolkit、每日一次、或 `Describe` 找不到工具時，向上游 `tools/list` 取得完整清單，寫入 `tool_catalog` 與 `toolkits`；每次執行不向上游要清單。
  2. 工具的 `summary`：上游描述的第一句，截到 40 字；toolkit 的 `summary`：Composio 的 toolkit 描述截到一句，沒有時用最常見的動作詞組成（例如「讀信、搜尋、寄信」）。
  3. `schema_hash` 變了就重新分類該工具，並發出 `connector.changed`。
- **分類**：
  1. 先看上游提供的工具中繼資料（例如唯讀提示）；
  2. 再用命名規則（`*_SEND_*`、`*_CREATE_*`、`*_DELETE_*`、`*_POST_*` 等判為 write；`*_GET_*`、`*_LIST_*`、`*_SEARCH_*` 判為 read）；
  3. 都判斷不出來的標為 `unknown`，policy 視同 write（R3）。
  4. 管理員可以手動修正任一工具的分類。

## 擴充點
- 其他 MCP 型的連接器（例如團隊自架的 MCP 服務）：加一種 provider，沿用同一套轉接與分類。

## 驗收重點
- 10 個常用 toolkit 的分類正確率 100%（M0 S6 建立測試集）。
- `SearchTools` 在 300 個工具中，以 20 個常見說法（例如「寄信」「開 issue」）查詢，正確工具都在前 5 名（M0 S7 建立測試集）。
- 成員的 Composio key 只出現在 mcp 轉發的那一跳。
