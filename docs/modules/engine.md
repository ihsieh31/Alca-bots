# engine

> 層：L2 ｜ 層次：5 ｜ 套件：`server/internal/domain/engine`（轉接器在 `engine/adapters/<name>`）
> 匯入：credentials、governance、policy ｜ 被誰使用：orchestrator

## M1 的 adapter

先實作 M0 選定且驗過登入、限制及續接的一個 adapter。由 [成員 worker](../contracts/rpc.md#成員-worker)（有工作才由 alca-helper 以成員帳號啟動）啟動引擎，將本 run 的快照材料和該次嘗試的指令目錄傳給 adapter，事件帶 run／attempt ID。worker 回報取消是否已收完程序，並在失去 coordinator 時收回該程序組；checkpoint 只提供給已經授權續跑的同一 run。新增 adapter 與啟用後面工具時，各自重驗對應 [SPIKES](../SPIKES.md)；新 adapter 只是多一份實作，不改 Plan、Supervisor 與正規化事件。

M0 選定引擎是 Claude Code，[真機報告](../../verify/reports/2026-12-16T155957Z-f74fca4.md) 五項全數 PASS；版本與 sha256 固定在 `version.json`。M1 沿用 M0 實測的 strict read-only：

```
claude -p --input-format stream-json --output-format stream-json --verbose
       --model <model> [--resume <session_id>]
       --permission-mode dontAsk
       --allowedTools Read,Grep,Glob
       --restricted --strict-mcp-config
       [--append-system-prompt <Bundle.AppendPrompt，空的就不帶>]
```

- `--allowedTools Read,Grep,Glob`、`--restricted` 加上樣本檔 0444、工作區外目錄 0700 是 M0 實測過的唯讀限制；`--strict-mcp-config` 不讀使用者設定。**M1 不帶** `--mcp-config`、`--settings`、`--permission-prompt-tool`，不掛尚不存在的 MCP server、run token 或 policy 核准工具，不以成功的假實作代替 `not_available`。
- 引擎程序以成員 uid 的 worker 啟動，每次回合結束就結束程序（閒置 0 秒，≤ 120 秒目標）；跨 run 不共用熱程序，避免輸入混用。checkpoint 以 owner＋run＋attempt＋snapshot＋workspace_version 綁定，只提供給已授權續跑的同一 run。
- 本節是 M1 實際行為；下方 Claude Code／Codex 轉接器、Plan 表格與 120 秒熱程序是完整平台設計，保留做為未來新增引擎與工具的擴充點，不視為 M1 已啟用。

## 職責
決定這次執行用哪個引擎與哪份憑證（Plan）；以成員的系統帳號啟動、管理、回收引擎程序（Supervisor）；把不同引擎的輸出轉成同一套正規化事件（Adapter）。

## 擁有的資料
```
engine_sessions(bot_id, room_id, engine, credential_source, session_id, updated_at)   -- PK(bot_id, room_id)
```

## 提供的操作
```go
type WorkerIdentities interface {       // 由 cmd/alcad 注入
    WorkerIdentity(ctx context.Context, userID string) (host.WorkerIdentity, error)
}

type Options struct {
    StallAfter time.Duration    // 零值使用 5 分鐘
    StopGrace  time.Duration    // 零值使用 30 秒
    Now        func() time.Time // nil 使用 time.Now
}

func New(db *store.DB, creds Credentials, policy Policies, workers host.Workers, identities WorkerIdentities, opts Options) *Service

Plan(ctx, bot Bot, user User) (EnginePlan, error)       // 引擎、模型、憑證來源
Start(ctx, RunSpec) (Run, error)

type Run interface {
    Events() <-chan Event        // 見 contracts/engine-events.md
    Send(input []InputPart) error
    Interrupt() error
    Wait() (Result, error)
}

type Adapter interface {        // 每種引擎一個實作
    Name() string
    Start(ctx, RunSpec, Process) (Run, error)
    SupportsSend() bool
}
```

## 運作方式

### Plan：選引擎與憑證
依模型家族與可用憑證，由上到下取第一個 governance 允許的組合：

| 模型家族 | 順序 | 引擎 | 憑證 |
|---|---|---|---|
| Claude | 1 | Claude Code | 本人的 Claude 訂閱 |
| | 2 | Claude Code | 本人的 Anthropic API key（經 llmproxy） |
| | 3 | Claude Code | 團隊的 Anthropic API key（經 llmproxy） |
| GPT | 1 | Codex | 本人的 ChatGPT 訂閱 |
| | 2 | 內嵌 Codex | 本人的 OpenAI API key（經 llmproxy） |
| | 3 | 內嵌 Codex | 團隊的 OpenAI API key（經 llmproxy） |
| 其他（OpenRouter 等相容 API） | 1–2 | 內嵌 Codex | 本人或團隊的 API key（自訂 provider，經 llmproxy） |

- 管理員可以把某人設成「只用團隊後端」，此時訂閱選項不列入。
- 都不可用時回傳 `no_engine_available`，附上「缺什麼、該找誰」的說明。
- 同一個 (bot, room) 換了引擎或憑證來源時，開新 session，並請 contextpack 把房間近況以摘要帶入。

### Supervisor：程序管理
- 透過 `host.Spawner` 以 `alca-<name>` 帳號啟動：helper 讓該成員的 worker 在線，worker 以成員 UID 開引擎。
- 啟動與停止前先向注入的 `WorkerIdentities` 取得成員的 `host.WorkerIdentity`（含 `Home`）。`UserID`、`Name`（成員的 `alca-<name>`）、`Home`（絕對路徑）與 `UID` 必須與 `RunSpec.Owner` 一致；查不到或不完整就回 `invalid_worker_identity`，不取 token、不呼叫 worker。engine 不自行拼接成員家目錄或 worker socket 路徑；路徑規則由 `host` 的 `MemberHome`、`MemberWorkerSocket` 與 `WorkerIdentityFor` 單一維護，T38 以 `identity.GetUser` 與設定的 `data_dir` 組裝後注入。
- `StallAfter`、`StopGrace` 與 `Now` 只透過建構子的 `Options` 設定，零值使用正式預設；`Service` 不公開可寫的測試欄位。
- **Claude Code**：每次執行一個程序；回合結束後保留 120 秒接收追加輸入（熱），之後結束；下次用 `--resume` 冷啟動。
- **Codex**：每個「使用者 × 憑證來源」一個 `codex app-server` 程序，承載該來源下所有 bots 的 thread；沒有執行中的 turn 超過 120 秒就結束。
- 卡住偵測：5 分鐘沒有任何事件 → `Interrupt` → 30 秒後強制結束。
- 重啟時：引擎程序因 stdin 關閉而結束，不留孤兒程序。

### Claude Code 轉接器
```
claude -p --input-format stream-json --output-format stream-json --verbose
       --model <model> [--resume <session_id>]
       --mcp-config  <run_dir>/mcp.json
       --settings    <run_dir>/settings.json
       --permission-prompt-tool mcp__alca__permission
       [--append-system-prompt <Bundle.AppendPrompt，空的就不帶>]
```
- 環境：`CLAUDE_CONFIG_DIR=<home>/.claude`。
  - 訂閱：`CLAUDE_CODE_OAUTH_TOKEN` 由 credentials 提供。
  - API：`ANTHROPIC_BASE_URL=http://127.0.0.1:7781/anthropic`，`ANTHROPIC_API_KEY=<run token>`。
- `mcp.json` 只有一個 server：`alca`（`type: http`、url 指向 `/mcp/alca`、帶 run token，`alwaysLoad: true`）。它只有 4 個小工具（[contracts/mcp-tools.md](../contracts/mcp-tools.md#引擎看到的工具)），常駐載入比經 Claude Code 的 tool search 再多一次往返更省；平台工具與 Composio 工具由平台的工具目錄按需載入，不經 Claude Code 的 tool search。`ENABLE_TOOL_SEARCH` 維持預設，讓 Claude Code 自己的非核心內建工具照常延遲載入。`alwaysLoad` 的欄位位置與效果由 [S7](../SPIKES.md#s7) 確認。
- `settings.json` 放行 R0、R1 類的常見工具樣式，以及 `mcp__alca__tool.search`、`mcp__alca__tool.describe`、`mcp__alca__tool.call`（把關在平台端：`tool.call` 進入領域用例與 Composio 轉接時判斷）；其餘經 `mcp__alca__permission` 交給 policy。
- 指令檔：工作目錄的 `CLAUDE.md`（內容與 `AGENTS.md` 相同，由 contextpack 產生）。

### Codex 轉接器
- 環境：`CODEX_HOME=<home>/.codex`；alcad 產生 `config.toml`：
  - `model_providers.alca_<provider>` 指向 `http://127.0.0.1:7781/<provider>`，金鑰填 run token；
  - 只有 `mcp_servers.alca`，指向 `http://127.0.0.1:7780/mcp/alca`；Composio 經 alca 的 `tool.call` 使用，不另外掛 server。alca 的 3 個工具（Codex 不用 `permission`）不需 Codex 另外詢問核准，把關在平台端；對應的設定鍵與 Codex 是否延遲載入 MCP 工具，由 [S7](../SPIKES.md#s7) 確認；
  - `sandbox_mode = "workspace-write"`，網路開啟；`approval_policy = "untrusted"`。
- 對應：(bot, room) ↔ thread；一次執行 ↔ 一個 turn。
- app-server 的核准請求 → `policy.Decide` → 回覆 app-server。
- 協定綁定 `version.json` 裡的 Codex 版本，配有錄製式契約測試。

### 正規化事件
兩種轉接器都輸出 [contracts/engine-events.md](../contracts/engine-events.md) 定義的事件。orchestrator 與客戶端只依賴這組事件。

## 擴充點
- 新引擎：實作 `Adapter`，在 Plan 的表格加上它適用的模型家族與憑證種類。
- Codex 協定改版：新增轉接器版本，依 `version.json` 選用。

## 驗收重點
- Plan 的每一列與 governance 的每種限制組合都有測試。
- 兩種轉接器對同一組錄製輸入產生相同的正規化事件序列。
- 閒置 120 秒後程序數歸零（GOALS §8.1「閒置 bot 的常駐程序數 0」）。
- 卡住偵測與強制結束有測試。

### 可信版本與結果提交

engine 透過注入的 Workspaces.Workspace(ownerID,version) 取得 files 保存的可信 manifest SHA-256，送入 SpawnSpec；不能從成員可改的版本目錄推導信任。Supervisor 對 worker 的 Wait／收尾錯誤一律回失敗、清除 FinalText；引擎先送出的成功事件不代表可提交。只有 worker 通過收尾驗證後才確認 checkpoint。
