# mcp

> 層：L3 邊界層 ｜ 套件：`server/internal/edge/mcp`
> 匯入：L2 模組（只呼叫公開介面）、L1 ｜ 對外：`127.0.0.1:7780`、`ALCA_DATA/run/browser.sock`
> 實作注入給：contextpack（`ToolCatalog`）

## 職責
bots 呼叫平台的所有本機入口：
1. **alca MCP**：引擎唯一掛上的 MCP server。只提供三個通用工具（搜尋、說明、呼叫）加上 Claude Code 的權限工具；所有平台工具與 Composio 工具都經「工具目錄」按需載入（[contracts/mcp-tools.md](../contracts/mcp-tools.md)）。
2. **Composio 轉接**：`tool.call` 呼叫到 Composio 工具時，轉到成員的 Composio，並在中間把關寫入動作。
3. **工具目錄**：產生寫進指令檔的工具清單（實作 contextpack 的 `ToolCatalog`），並在執行期間記錄這次執行讀過哪些工具的說明。
4. **瀏覽器 shim socket**：接收 `ego-browser` shim 的呼叫，交給 browser 模組。

## 為什麼按需載入
每個 MCP 工具的完整說明（描述 + JSON schema）約 100–500 tokens。如果把所有工具都列在 `tools/list`，引擎會在**每一次請求**都帶上它們：平台工具約 20 個、一個 Composio toolkit 就有數十到上百個，加起來動輒數萬 tokens，而大部分回合一個都用不到。改成按需載入後，每次請求只帶「有哪些工具」的清單，詳細說明只在 bot 要用時讀一次。預算見 [GOALS §8.6](../GOALS.md#86-每次請求的固定內容)，決策見 [DECISIONS D18](../DECISIONS.md)。

這個機制做在平台端，不依賴引擎各自的 tool search：Claude Code 的 tool search 仍會把每個工具的名稱列進請求，Codex 的延遲載入行為沒有官方文件（[SPIKES S7](../SPIKES.md#s7)）。平台只讓引擎看到 4 個小工具，兩種引擎的固定內容都一樣小，也一樣好量測。

## 提供的端點
| 端點 | 協定 | 驗證 |
|---|---|---|
| `http://127.0.0.1:7780/mcp/alca` | MCP（Streamable HTTP） | `Authorization: Bearer <run token>` |
| `ALCA_DATA/run/browser.sock` | JSON-RPC（見 [rpc.md](../contracts/rpc.md#browser-shim)） | 對端 uid + run token |

Composio 不再有直接給引擎的端點；Composio 的呼叫一律從 `tool.call` 進來。

## 運作方式

### 三段式：目錄 → 說明 → 呼叫
```
指令檔裡的工具目錄（每次請求都帶，≤ 500 tokens）
  平台工具：名稱 + 一句話；Composio：每個 toolkit 一行（名稱、一句話、工具數）
        │ bot 決定要用某個能力
        ▼
tool.search(query, toolkit?)   ← 只在目錄沒列出單一工具名稱時需要（Composio）
  回傳最多 10 筆：名稱 + 一句話
        ▼
tool.describe(names[≤5])       ← 讀完整說明與參數 schema；記入這次執行的「已讀清單」
        ▼
tool.call(name, args)          ← 依已讀清單與 schema 檢查後執行
```

### alca MCP
- 用 `identity.AuthenticateRun` 取得 `Principal`（含執行模式與能力）。
- `tools/list` 固定回傳 4 個工具：`tool.search`、`tool.describe`、`tool.call`、`permission`（定義見 [contracts/mcp-tools.md](../contracts/mcp-tools.md#引擎看到的工具)）。總長由 CI 量測，上限見 GOALS §8.6。Codex 的執行不列 `permission`（Codex 用 app-server 的核准請求）。guest 與 admin_query 模式回傳同樣的工具，差別在目錄與可呼叫的工具。
- **工具登記表**（registry）：每個平台工具登記 `name`、`summary`（一句話，≤ 40 字）、`description`、`input_schema`、可用的執行模式、對應的領域用例。登記表是 `contracts/mcp-tools.md` 的程式版本（`server/internal/edge/mcp/tools.go`）。
- **可用工具**＝登記表中該執行模式可用的平台工具，扣掉 bot 的 `tools_json` 與 governance 功能開關沒啟用的群組，再加上成員已啟用 toolkit 裡的 Composio 工具（`connectors.Toolkits`）。目錄、搜尋、說明、呼叫都只看得到可用工具。
- `tool.search`：平台工具在登記表內比對；Composio 工具交給 `connectors.SearchTools`（FTS5，比對名稱、一句話與描述）。只回傳名稱與一句話。
- `tool.describe`：回傳每個工具的完整描述與 `input_schema`。平台工具來自登記表；Composio 工具來自 `connectors.Describe`（快取的上游 schema）。把名稱加入這次執行的**已讀清單**（記在記憶體，以 run id 為鍵，執行結束時清除）。
- `tool.call`：
  1. 名稱不在可用工具 → 回覆「沒有這個工具」並附上最接近的 3 個名稱。
  2. 名稱不在已讀清單 → **不執行**，回傳該工具的完整說明並加入已讀清單，附一句「請依說明重新呼叫」。bot 可以直接呼叫而略過 `tool.describe`，代價和先讀說明相同。
  3. 用 `input_schema` 驗證 `args`；不通過 → 回傳錯誤欄位與該欄位的 schema 片段。
  4. 平台工具 → 對應的領域用例：
     - `task.delegate` → `orchestrator.Delegate`
     - `team.ask` → `sharing.AskMainBot`
     - `files.request` → `sharing.RequestFiles`
     - `sandbox.exec` → `sandbox.Exec`
     - `approval.ask` → `policy.Ask` + `policy.Wait`
     - 其餘見契約表的「用例」欄
  5. Composio 工具 → 下方的 Composio 轉接。
- `permission`（Claude Code 的權限詢問，由引擎自動呼叫）→ `policy.Decide`，需要時 `policy.Ask` + `policy.Wait`。
- 需要等待的工具在 3 分鐘內沒有結果時，回覆「已送出 #id，結果會通知你」，讓 bot 結束回合（見 orchestrator 的續跑機制）。
- 錯誤轉成工具結果文字，內容包含「下一步可以怎麼做」。
- 每次 `tool.describe` 與 `tool.call` 記一筆結構化 log（`run_id`、工具名稱、回傳大小），供 control 統計「說明讀取量」。

### 工具目錄（實作 contextpack 的 `ToolCatalog`）
`Catalog(ctx, run RunInfo, bot Bot) (string, error)` 產生寫進指令檔的工具目錄，格式見 [contracts/mcp-tools.md](../contracts/mcp-tools.md#工具目錄的格式)：
- 平台工具：可用的工具逐一列出，一行一個：`名稱：一句話`。
- Composio：每個已啟用的 toolkit 一行：`toolkit 名稱（N 個工具）：一句話`，**不列單一工具**。toolkit 的一句話來自 `connectors.Toolkits`。
- 目錄的長度與接上多少 Composio 工具無關，只隨 toolkit 數量線性成長（每行 ≤ 30 tokens）；超過 GOALS §8.6 的上限時，只列前 15 個 toolkit，並寫一句「其他 toolkit 用 tool.search 查詢」。

### Composio 轉接
1. `connectors.Upstream(user)` 取得上游位址與認證。
2. 工具清單不在每次執行時向上游要：由 `connectors.RefreshCatalog` 在連線、改 toolkit、每日一次、或 `Describe` 找不到工具時更新。
3. `tool.call` 呼叫 Composio 工具時：
   - `connectors.Classify` 判斷讀或寫；
   - 寫入（或 unknown）→ `policy.Decide`（R3）→ 依決策放行、等待核准或回覆；
   - 放行後以上游的工具名稱發出 `tools/call`，注入認證轉發，結果原樣回傳；寫入動作寫稽核。

### 瀏覽器 shim
- 以 `getpeereid` 取得對端 uid，並驗證 shim 帶來的 run token 屬於同一個成員。
- 呼叫 `browser.Attach`，把轉接資訊回給 shim；之後的 `Touch`、接手通知也走這條 socket。

## 擴充點
- 新平台工具：先在 mcp-tools 契約定義（含一句話摘要），再登記到 registry、接到對應的領域用例。不需要改 `tools/list`。
- 其他上游 MCP（例如團隊自架的 MCP 服務）：在 connectors 加一種 provider，工具進同一份目錄，沿用 Composio 轉接的流程。

## 驗收重點
- `tools/list` 的回應長度 ≤ GOALS §8.6 的上限（快照測試，用 contextpack 的 token 估算函式）。
- 接 0 個與 10 個 Composio toolkit（共 ≥ 300 個工具）時，`tools/list` 完全相同，工具目錄的差距 ≤ 300 tokens。
- 沒讀過說明的 `tool.call` 不會執行（以假用例計數驗證），而是回傳說明；之後的呼叫正常執行。
- 參數不符 schema 時不會執行，回傳的錯誤指出欄位。
- 每個工具在每種執行模式下的可用性有測試；不可用的工具在目錄、搜尋、說明、呼叫四處都看不到。
- run token 失效後，所有端點立即拒絕。
- Composio 寫入在核准前不會送到上游（以假上游驗證）。
