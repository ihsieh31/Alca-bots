# connectors

> 層：L2 ｜ 層次：3 ｜ 套件：`server/internal/domain/connectors`
> 匯入：identity、credentials ｜ 被誰使用：mcp、policy（工具分類）、gateway

## 職責
管理每位成員的 Composio 連線，並維護 Composio 工具的讀／寫分類，讓 policy 能判斷哪些工具呼叫是對外動作。

## 擁有的資料
```
connector_accounts(user_id, provider[composio], credential_id, settings_json, status, updated_at)
tool_catalog(provider, tool_name, toolkit, effect[read|write|unknown], source[metadata|rule|admin], updated_at)
```

## 提供的操作
```go
Connect(ctx, by Principal, provider, credentialID, settings) error
Disconnect(ctx, by Principal, provider) error
Status(ctx, userID) ([]ConnectorStatus, error)
Upstream(ctx, userID, provider) (Upstream, error)     // URL + 要注入的認證標頭，給 mcp 轉接
Classify(ctx, provider, toolName) (Effect, error)      // 給 policy
RefreshCatalog(ctx, userID) error                       // 從上游的工具清單更新分類
SetEffect(ctx, admin Principal, provider, tool, effect) error
```

## 事件
- 發出：`connector.changed`
- 訂閱：—

## 運作方式
- 成員在「我 → 連線」貼上 Composio API key（存入 credentials），並選擇要啟用的 toolkits。
- 每次執行時，engine 把 `http://127.0.0.1:7780/mcp/composio` 掛給引擎；mcp 收到請求後用 `Upstream` 取得該成員的上游位址與認證，轉發出去。
- **分類**：
  1. 先看上游提供的工具中繼資料（例如唯讀提示）；
  2. 再用命名規則（`*_SEND_*`、`*_CREATE_*`、`*_DELETE_*`、`*_POST_*` 等判為 write；`*_GET_*`、`*_LIST_*`、`*_SEARCH_*` 判為 read）；
  3. 都判斷不出來的標為 `unknown`，policy 視同 write（R3）。
  4. 管理員可以手動修正任一工具的分類。

## 擴充點
- 其他 MCP 型的連接器（例如團隊自架的 MCP 服務）：加一種 provider，沿用同一套轉接與分類。

## 驗收重點
- 10 個常用 toolkit 的分類正確率 100%（M0 S6 建立測試集）。
- 成員的 Composio key 只出現在 mcp 轉發的那一跳。
