# Alca-bots 系統架構總覽

> 版本：v0.4（2026-12-17）　狀態：M0 真機五項全數 PASS，M1 已核准開工
> 這份是**總覽**：系統怎麼切、伺服器怎麼分層、模組之間怎麼互動、有哪些共通機制。
> 每個模組的細節在 [`modules/`](./modules/)，模組之間的介面在 [`contracts/`](./contracts/)，各可部署單位在 [`systems/`](./systems/)。閱讀順序見 [docs/README.md](./README.md)。

---

> 本文件描繪完整平台。各階段實作哪些模組見 [STAGES](./STAGES.md)；M1 起就是多人架構，模組第一次出現就照本頁與模組文件的最終設計做，之後要改就在同一個 PR 帶上遷移與測試改完，核心機制的改動要使用者核准（[一次做好](./STAGES.md#一次做好不是一次做完)）。M1 的多人部分與可靠性契約見 [DELIVERY](./DELIVERY.md)。M0 報告與核准見 [DECISIONS 的階段切換](./DECISIONS.md#階段切換與-M0-選定引擎)。

## 1. 系統一覽

Alca-bots 由 6 個系統組成，每個系統可以獨立建置、測試、發佈。

| 系統 | 是什麼 | 跑在哪 | 文件 |
|---|---|---|---|
| **Server** | `alcad` 主程式 + `alca-helper`（root 小幫手）+ `alca-sessiond`（桌面工作階段代理）+ `ego-browser` shim | 伺服器主機 | [systems/server.md](./systems/server.md) |
| **Web UI** | 一份網頁介面：成員在手機與 Mac 上用的 PWA，也是伺服器上 Mac App 的畫面 | 使用者裝置 | [systems/web-ui.md](./systems/web-ui.md) |
| **Mac App**（Alca.app） | Swift 外殼，載入 Web UI，補上原生能力；本機建置、不公證（[D19](./DECISIONS.md)） | 伺服器主機（只裝在這台） | [systems/macos-app.md](./systems/macos-app.md) |
| **Server App**（Alca Server.app） | 選單列 App：安裝、啟動、更新、監控 Server | 伺服器主機 | [systems/macos-server-app.md](./systems/macos-server-app.md) |
| **Sandbox Image** | 沙盒容器的基礎映像 | 伺服器主機（容器內） | [modules/sandbox.md](./modules/sandbox.md) |
| **Platform Skills** | 平台提供給 bots 的 skills，例如平台使用說明 | 伺服器主機（唯讀目錄） | [modules/contextpack.md](./modules/contextpack.md) |

```
 使用者裝置（各自在 tailnet 內）                     伺服器主機（Mac mini，自動登入）
 ┌──────────────────────┐                   ┌──────────────────────────────────────────────┐
 │ Mac 網頁 App = Web UI │◄──HTTPS/WSS──┐     │ alcad                                         │
 └──────────────────────┘              │     │  邊界層  gateway │ mcp │ llmproxy │ control    │
 ┌──────────────────────┐              ├────►│  領域層  16 個模組（§4）                        │
 │ 手機 PWA = Web UI     │◄──HTTPS/WSS──┘     │  基礎層  store │ bus │ audit │ vault │ host    │
 │                       │◄── Web Push       │             │            │           │          │
 └──────────────────────┘                   │             ▼            ▼           ▼          │
 ┌──────────────────────┐                   │     成員 worker      alca-helper   alca-sessiond  │
 │ Server App（選單列）   │◄─ control socket ─│    → claude / codex    (root)    ├ ego lite 實例 │
 └──────────────────────┘                   │   以成員系統帳號執行              └ Apple container│
                                            └──────────────────────────────────────────────┘
        外部：Anthropic / OpenAI / OpenRouter API、Composio、Tailscale 協調伺服器、Web Push 服務
```

---

## 2. 技術路線

### 2.1 比較過的三種做法

| 方案 | 內容 | 取捨 |
|---|---|---|
| **A. Go 核心 + 共用 Web UI + 薄 Swift 外殼**（採用） | 伺服器是 Go 單一執行檔；UI 寫一份（Preact），PWA 直接用，Mac App 用 WKWebView 包起來 | Go 常駐 20–40MB；內嵌 `tsnet` 讓伺服器自帶 HTTPS 與身分辨識；UI 只寫一次；Mac 與 Linux 共用伺服器程式。Mac App 的原生功能由外殼補上 |
| B. Go 核心 + 純 SwiftUI 客戶端 + 獨立 PWA | Mac App 用 SwiftUI 另寫一份 | Mac 端體驗最佳；UI 要維護兩份 |
| C. 全 TypeScript（Bun 核心 + Tauri） | 伺服器與 UI 都用 TS | 一種語言；常駐記憶體 60–120MB，Tailscale 需另外設定 |

採用 A：它最能同時滿足「功能完整」（UI 只有一份，各端功能一致）與「極致輕量」（常駐 ≤ 150MB）。

### 2.2 技術清單

| 層 | 選擇 |
|---|---|
| 伺服器 | Go；SQLite（WAL、FTS5）；`tsnet` 內嵌 Tailscale，網址 `https://alca.<tailnet>.ts.net` |
| Web UI | Preact + Signals + Vite；gzip 後 ≤ 200KB |
| Mac App | Swift + WKWebView |
| Server App | SwiftUI 選單列 App；`SMAppService` 註冊背景服務 |
| 引擎 | Claude Code CLI（官方安裝器、鎖定版本）；Codex CLI（內附、鎖定版本） |
| 沙盒 | Apple `container`（macOS 26）；Linux 用 rootless podman |
| 瀏覽器 | ego lite，每人一個實例；Linux 用無頭 Chromium |

---

## 3. 伺服器內部分層

```
L4 組裝層   cmd/alcad          建立所有模組、把介面接起來、啟動與關閉
            ─────────────────────────────────────────────────────────────
L3 邊界層   gateway   mcp   llmproxy   control
            把外部協定（HTTP/WS、MCP、模型 API、本機控制）翻譯成對領域層的呼叫
            ─────────────────────────────────────────────────────────────
L2 領域層   identity  bots  messaging  orchestrator  engine  contextpack
            policy  sharing  files  credentials  governance  connectors
            sandbox  browser  scheduler  notify
            業務規則都在這一層
            ─────────────────────────────────────────────────────────────
L1 基礎層   store  bus  audit  vault  host
            與業務無關的能力：資料庫、事件、稽核、機密、作業系統
```

**依賴方向**：上層匯入下層。L3 → L2 → L1；L4 匯入全部。領域層內部依照 §4.2 的層次由上往下匯入。

**Go 套件對應**：`server/internal/foundation/<name>`、`server/internal/domain/<name>`、`server/internal/edge/<name>`。M1 起，CI 的 `server/tools/archcheck` 用 `go list -deps` 檢查匯入方向符合本節與 §4.2，並檢查 bus 事件符合 [contracts/events.md](./contracts/events.md)（§5）、已啟用流程的對應檢查（[STAGES.md](./STAGES.md)）、假程式只被單元測試匯入（[TESTING.md](./TESTING.md)），讓架構在程式碼層面自動維持。

---

## 4. 模組地圖

### 4.1 一覽

| 模組 | 層 | 一句話職責 | 擁有的資料 |
|---|---|---|---|
| [store](./modules/foundation.md#store) | L1 | SQLite 連線、交易、遷移、備份 | 資料庫檔案本身 |
| [bus](./modules/foundation.md#bus) | L1 | 行程內的型別化事件匯流排 | — |
| [audit](./modules/foundation.md#audit) | L1 | 只增不改、雜湊串鏈的稽核紀錄 | audit_log |
| [vault](./modules/foundation.md#vault) | L1 | 機密加密保存與讀取 | vault/ |
| [host](./modules/foundation.md#host) | L1 | 作業系統能力的介面：帳號、啟動程序、檔案複製、桌面工作階段 | — |
| [identity](./modules/identity.md) | L2 | 使用者、角色、裝置、配對；人與 bot 的身分與能力 | users, devices, pair_codes, run_tokens |
| [bots](./modules/bots.md) | L2 | bot 的定義、主 bot、bot 目錄 | bots |
| [messaging](./modules/messaging.md) | L2 | 房間、訊息、序號、@ 解析、搜尋、已讀 | rooms, room_members, messages, read_marks |
| [orchestrator](./modules/orchestrator.md) | L2 | 把觸發變成執行：排隊、併發、分派任務的狀態、迴圈防護、續跑；只做排程與串接，規則留在擁有的模組 | runs, attempts, room_cursors, wait_receipts, tasks, chains |
| [engine](./modules/engine.md) | L2 | 選引擎、啟動與監管引擎程序、把引擎事件正規化 | engine_sessions |
| [contextpack](./modules/contextpack.md) | L2 | 組裝每次執行的指令檔與輸入 | — |
| [policy](./modules/policy.md) | L2 | 風險分級、放行決策、核准的生命週期 | policy_rules, approvals, passes |
| [sharing](./modules/sharing.md) | L2 | 跨人：團隊可見、訪客問答、存取請求、授權、管理員存取 | access_requests, deliveries, access_receipts, grants, guest_quota |
| [files](./modules/files.md) | L2 | 家目錄配置、檔案操作、複製、投遞、索引 | file_index |
| [credentials](./modules/credentials.md) | L2 | 訂閱登入、API key、Composio key 的登記與取用 | credentials |
| [governance](./modules/governance.md) | L2 | 團隊與個人政策、預算、用量 | policies, usage |
| [connectors](./modules/connectors.md) | L2 | Composio 帳號、工具目錄與讀寫分類 | connector_accounts, tool_catalog, toolkits |
| [sandbox](./modules/sandbox.md) | L2 | 沙盒的開啟、執行、差異、寫回、銷毀 | sandboxes |
| [browser](./modules/browser.md) | L2 | 每人一個 ego lite 實例的生命週期、呼叫轉接、登入接手 | browser_instances, handoffs |
| [scheduler](./modules/scheduler.md) | L2 | 排程與定時觸發；主動式主 bot 的擴充點 | schedules |
| [notify](./modules/notify.md) | L2 | 把事件變成通知，送到即時串流、Web Push | push_subscriptions, notif_prefs |
| [gateway](./modules/gateway.md) | L3 | 客戶端的 HTTPS/WS 入口、驗證、即時串流、靜態檔 | event_log |
| [mcp](./modules/mcp.md) | L3 | bots 的平台工具（alca MCP，工具說明按需載入）與 Composio 轉接 | — |
| [llmproxy](./modules/llmproxy.md) | L3 | 引擎呼叫模型 API 的本機代理：換 key、計量、預算 | — |
| [control](./modules/control.md) | L3 | Server App 的本機控制介面 | — |

### 4.2 領域層的層次與匯入

每個領域模組只匯入「比自己低的層次」與 L1。這張表是匯入規則的唯一來源，CI 依此檢查。

orchestrator 在最上層，所有流程都經過它，所以它的這一列是上限：要多匯入一個模組，先在 [DECISIONS](./DECISIONS.md) 記一筆理由再改表（[orchestrator 的職責邊界](./modules/orchestrator.md#職責邊界)）。sharing 用到它的地方（訪客問答、管理員查詢）經由注入介面，型別在組裝層轉接，所以這裡不列 sharing。

| 層次 | 模組 | 匯入的領域模組 |
|---|---|---|
| 1 | identity | — |
| 1 | governance | — |
| 1 | scheduler | — |
| 2 | files | identity |
| 2 | credentials | identity |
| 2 | notify | identity |
| 2 | browser | identity、governance |
| 3 | bots | identity、files |
| 3 | connectors | identity、credentials |
| 3 | sandbox | files、governance |
| 3 | policy | governance |
| 4 | messaging | identity、bots |
| 4 | sharing | identity、files、bots、governance |
| 5 | contextpack | bots、messaging、files、governance |
| 5 | engine | credentials、governance、policy |
| 6 | orchestrator | identity、bots、messaging、contextpack、engine、governance |

```
層次 6   orchestrator
層次 5   contextpack   engine
層次 4   messaging     sharing
層次 3   bots   connectors   sandbox   policy
層次 2   files   credentials   notify   browser
層次 1   identity   governance   scheduler
───────────────────────────────────────────────
L1       store   bus   audit   vault   host
```

---

## 5. 模組之間怎麼互動

模組之間用三種方式溝通，依情境選用：

| 方式 | 什麼時候用 | 例子 |
|---|---|---|
| **直接呼叫**（往下匯入） | 需要對方的結果才能繼續 | orchestrator 呼叫 `engine.Start(spec)` |
| **注入介面**（往上呼叫） | 下層模組需要上層的能力 | sharing 定義 `GuestRunner` 介面，orchestrator 實作，組裝層把兩者接起來 |
| **事件**（bus） | 一件事發生後，其他模組各自反應；發出者不需要結果 | policy 發出 `approval.resolved`；orchestrator 續跑、notify 收回通知、gateway 更新畫面 |

**介面由使用方定義**：需要別人能力的模組，在自己的套件裡宣告一個小介面，只放自己用到的方法。組裝層負責注入實作。這讓每個模組都能用假的實作單獨測試。

**用例放在擁有它的模組**：一個用例（例如「問別人的主 bot」）的完整步驟寫在擁有該業務的模組（sharing），邊界層只做協定翻譯。同一個用例從 UI（gateway）或從 bot（mcp）進來，走的是同一段程式。

**orchestrator 只做排程與串接**：它擁有執行、任務、鏈的狀態，負責排隊、併發、啟動與續跑、迴圈防護的計數。「誰該回應」「能不能分派」「誰看得到什麼」「上限是多少」這類規則放在擁有資料的模組，orchestrator 呼叫它們的用例。哪些事歸誰，見 [orchestrator 的職責邊界](./modules/orchestrator.md#職責邊界)。

**狀態以資料表為準，事件用來喚醒**：事件是行程內且可能漏收的。會建立或續跑工作的流程要有讀取擁有者狀態的補查機制與穩定去重鍵；事件不是工作進度的唯一來源。訊息、回覆和重啟見 [DELIVERY](./DELIVERY.md#3-每個-run-讀哪份輸入)；[跨人交付](./DELIVERY.md#4-成員之間人請人批人下載) 的決定與收據在 Sharing 自己的交易裡（不跨模組），檔案複本由 files 冪等放置，audit 按收據 ID 追上。

**事件清單由機器檢查**：事件越多，誰聽誰越容易看不出來，所以事件和匯入一樣有唯一來源與自動檢查。
- [contracts/events.md](./contracts/events.md) 是唯一來源：每個事件的名稱、唯一的發出模組、欄位、訂閱模組。
- 每個模組只拿到 `bus.For("<模組名>")` 建立的用戶端；發佈不是自己發出的事件、訂閱沒列出自己的事件，都會被拒絕。
- 登記表測試、archcheck 的發佈點掃描、組裝測試的實際訂閱比對、模組文件比對，任何一處和 events.md 不同 CI 就失敗（細節見該契約的「怎麼檢查」）。
- 事件只陳述已經發生的事，不帶命令；需要對方做事或需要結果時，用直接呼叫或注入介面。

---

## 6. 共通機制

### 6.1 身分與能力

系統裡有三種呼叫者，都由 identity 辨識成 `Principal`：

| 呼叫者 | 憑證 | 從哪裡進來 | 能力 |
|---|---|---|---|
| 人 | 裝置 token + tailnet 節點綁定 | gateway | 依角色（owner / admin / member） |
| bot | run token（每次執行一個，執行結束即失效） | mcp、llmproxy、browser shim | 依執行模式（normal / guest / admin_query），見 [contracts/mcp-tools.md](./contracts/mcp-tools.md) |
| 本機服務 | unix socket 對端身分（`getpeereid`） | control、helper、sessiond | 依服務 |

**能力（capability）**是權限判斷的單位，例如 `room.post`、`task.delegate`、`grant.decide`、`admin.read`。identity 依呼叫者算出能力集合；邊界層在進入領域層前檢查能力；領域層的用例再做業務層面的檢查（例如授權是否還在期限內）。

**人類能力**：核准、授權、改檔案可見度、改政策與預算、改憑證、改 persona。這組能力發給「人」這類 Principal，讓擁有者對自己的資料與花費保有最終決定權；bots 透過申請（`approval.ask`、`files.request`）讓人決定。

### 6.2 執行（Run）的一生

```
觸發 ─► queued ─► starting ─► running ⇄ waiting_approval ─► completed / failed
                                │
                                └─► parked（等人或等子任務，已釋放程序）─► 結果到達後以新回合續跑
                    任何狀態 ─► cancelled（使用者取消） / interrupted（伺服器重啟，可一鍵續跑）
```

- **引擎程序用到才開**：回合結束後保留 120 秒接收追加輸入，之後回收；下次用引擎自己的 session 續接。開引擎的成員 worker 也一樣，有工作才由 alca-helper 以成員帳號啟動，閒置 120 秒退出。
- **需要等待的事走非同步**：工具呼叫立刻回覆「已送出 #id」，執行轉為 parked；結果到達時由 orchestrator 開新回合並帶入結果。核准會先在程序內等 3 分鐘，人回得快時體驗更順。
- 細節見 [modules/orchestrator.md](./modules/orchestrator.md)。

### 6.3 兩道閘門

每個有風險、跨人或對外的動作都經過兩道閘門：

1. **引擎內的閘門**：Claude Code 的 `--permission-prompt-tool` 與 Codex 的 `approval_policy=untrusted`，把動作送到 policy 決策。
2. **平台的閘門**：在動作實際發生的位置再判斷一次。
   - Composio 寫入：mcp 的轉接端點。
   - 模型呼叫的預算：llmproxy。
   - 瀏覽器送出與付款：browser 模組。
   - 跨人存取：sharing 模組。

第二道閘門在平台自己的程式裡，所以不論引擎版本或設定如何變化，判斷都一致。

### 6.4 隔離模型

| 對象 | 隔離方式 |
|---|---|
| 成員與成員 | 每位成員一個系統帳號 `alca-<name>`，家目錄 0700，由作業系統隔離 |
| 訪客問答 | 以 `_alca_guest` 帳號執行，只拿到對方團隊可見內容的臨時複本 |
| 風險操作 | Apple container 輕量 VM，掛載工作目錄的 APFS 複本，用完即毀 |
| 瀏覽器 | 每人一個 ego lite 實例與資料目錄；shim 把呼叫接到呼叫者自己的實例 |
| 機密 | API key 存在 vault，由 llmproxy 在轉發時換上；引擎拿到的是 run token |

### 6.5 即時更新

```
領域模組 ──bus 事件──► gateway ──► 依使用者寫入 event_log（ev_seq 遞增）──► WS 推給該使用者的裝置
                         └─► notify ──► 不在線或高優先 ──► Web Push / Mac 原生通知
```

- 文字串流在 gateway 每 50ms 合併一次再推送。
- 客戶端重連時送 `last_ev_seq`，gateway 從 event_log 補發（保留 7 天）。

### 6.6 資料擁有權

- 每張表屬於一個模組（§4.1），讀寫透過該模組的介面。
- 每個模組在自己的套件內放遷移檔（`schema/NNN_*.sql`，表名加模組前綴），由 store 依序執行。
- 檔案系統的配置是 files 模組與引擎、沙盒、瀏覽器之間的契約，見 [contracts/file-layout.md](./contracts/file-layout.md)。

### 6.7 設定的三個來源

| 來源 | 內容 | 誰改 | 何時生效 |
|---|---|---|---|
| `alca.toml`（ALCA_ROOT 內） | 埠、路徑、併發上限預設值、保存期限 | Server App | 重啟 alcad |
| governance 政策（資料庫） | 每個人的憑證來源、模型、預算、功能開關、配額 | 管理員（UI） | 立即 |
| `version.json` | 各元件鎖定的版本 | Server App 升級流程 | 升級時 |

### 6.8 錯誤模型

- 領域層回傳帶代碼的錯誤：`code`（例如 `budget_exceeded`）、給人看的訊息 key、給 bot 看的一句說明（告訴它下一步可以怎麼做）。
- gateway 轉成 HTTP 狀態碼與在地化訊息；mcp 轉成工具結果文字；llmproxy 轉成引擎看得懂的 API 錯誤。

### 6.9 每次請求的固定內容

模型每次請求都會帶上指令檔、附加提示與工具定義。平台產生的這部分（平台規則、工具目錄、平台 MCP 工具定義、平台 skills 描述）有 token 預算（[GOALS §8.6](./GOALS.md#86-每次請求的固定內容)），由兩個機制維持：

1. **工具說明按需載入**：完整平台的引擎只掛 alca 一個 MCP server，`tools/list` 固定只有搜尋、說明、呼叫（與 Claude Code 的權限）幾個小工具；指令檔的工具目錄只列名稱與一句話，Composio 只列 toolkit；bot 要用某個工具時才經 `tool.describe` 讀完整說明，`tool.call` 只執行讀過說明的工具。M1 不掛 MCP server、不帶 run token；Claude Code 以 M0 實測的 strict read-only 旗標執行，詳細說明放在 `tool.describe` 才讀得到的地方。負責模組：mcp（目錄、說明、呼叫）、connectors（Composio 目錄與搜尋）。見 [modules/mcp.md](./modules/mcp.md)、[modules/engine.md](./modules/engine.md#m1-的-adapter)、[DECISIONS D18](./DECISIONS.md)。
2. **組裝時量測**：contextpack 組裝時計算各段的估算 token 數，每段內容只出現一次；CI 的快照測試在超過上限時失敗。負責模組：contextpack。見 [modules/contextpack.md](./modules/contextpack.md#固定內容的預算)。

### 6.10 可觀測性

- 每個模組用結構化 log，欄位包含 `module`、`run_id`、`user_id`。
- control 提供即時指標：各程序記憶體與 CPU、執行中的 runs、沙盒數、瀏覽器實例數、佇列長度、每次執行的平台固定內容 token 數與工具說明讀取量。
- 量化指標（[GOALS.md §8](./GOALS.md#8-量化指標)）各有對應的量測方式，納入 CI 的效能檢查。

---

## 7. 契約

模組與系統之間交換的資料格式，集中定義在 [`contracts/`](./contracts/)：

| 契約 | 兩端 |
|---|---|
| [client-api.md](./contracts/client-api.md) | Web UI ↔ gateway（REST + 即時串流） |
| [events.md](./contracts/events.md) | 領域模組之間（bus 事件） |
| [engine-events.md](./contracts/engine-events.md) | 引擎轉接器 ↔ orchestrator |
| [mcp-tools.md](./contracts/mcp-tools.md) | bots ↔ mcp |
| [rpc.md](./contracts/rpc.md) | alcad ↔ helper、sessiond、shim、Server App；Web UI ↔ Mac 外殼 |
| [file-layout.md](./contracts/file-layout.md) | files ↔ 引擎、沙盒、瀏覽器 |

**單一來源**：Go 的 `server/pkg/protocol` 定義所有對外契約的型別，並產生 TypeScript 型別給 Web UI 使用。

---

## 8. 部署與程序

M1 只啟動 `alcad`、`alca-helper` 與按需的成員 worker；`alca-sessiond`、ego lite、沙盒容器留到 M5。M1 的 HTTPS 由伺服器主機上的 Tailscale Serve 轉到 gateway 的 loopback listener，不用 `tsnet` 或 node binding。

| 程序 | 執行身分 | 常駐 | 記憶體目標 |
|---|---|---|---|
| `alcad` | `_alca` | 是 | ≤ 60MB |
| `alca-helper` | root | 是 | ≤ 10MB |
| `alca-sessiond` | 主控台帳號 | 是 | ≤ 30MB |
| 成員 worker（`alcad worker`） | `alca-<name>` | 用到才由 alca-helper 啟動，閒置 120 秒退出 | ≤ 20MB |
| 引擎程序（claude / codex） | `alca-<name>`（由該成員的 worker 啟動） | 用到才開 | 依引擎 |
| ego lite 實例 | 主控台帳號 | 用到才開，同時最多 3 個 | 依 ego lite |
| 沙盒容器 | 輕量 VM | 用到才開 | 每個上限 2GB |

帳號、目錄、前置條件、啟動順序、Linux 對應：見 [systems/server.md](./systems/server.md)。

---

## 9. Repo 結構

```
Alca-bots/
├── AGENTS.md                    開發指南（給人與 AI）；CLAUDE.md 指向它
├── docs/                        本文件群
├── server/                      Go module
│   ├── cmd/alcad/               組裝層
│   ├── cmd/alca-helper/
│   ├── cmd/alca-sessiond/
│   ├── cmd/ego-browser-shim/
│   ├── internal/foundation/     store, bus, audit, vault, host
│   ├── internal/domain/         16 個領域模組，一個模組一個套件
│   ├── internal/edge/           gateway, mcp, llmproxy, control
│   ├── internal/fakes/          外部程式的重播器與錄製檔，只給單元測試（TESTING.md）
│   ├── hosttests/               主機測試，build tag host，接真程式（TESTING.md）
│   ├── pkg/protocol/            對外契約型別（產生 TS）
│   └── tools/archcheck/         CI 的架構檢查（M1 起；M0 只有 spikes/ 與 verify/）：匯入方向（§4.2）、bus 事件（contracts/events.md）、階段（STAGES.md）、假程式的匯入（TESTING.md）
├── web/                         Web UI（PWA 與伺服器上的 Mac App 共用）
├── apps/macos/Alca/             Mac App（只在伺服器主機）
├── apps/macos/AlcaServer/       Server App
├── sandbox/                     沙盒映像定義
├── skills/                      平台 skills
├── spikes/                      M0 驗證程式
├── verify/                      verify-host.sh、verifycheck、主機驗證報告 reports/
└── Makefile                     verify-host、record-transcripts
```

---

## 10. 擴充方式

| 想做的事 | 做法 |
|---|---|
| 接一個新的引擎（harness） | 在 `engine/adapters/` 實作 `Adapter` 介面，輸出 [engine-events](./contracts/engine-events.md)；在 engine 的選擇表加上對應的模型家族與憑證種類 |
| 接一個新的模型供應商（API） | 在 llmproxy 的供應商表加一筆：base URL、認證標頭格式、usage 解析器 |
| 給 bots 新的平台工具 | 在 [mcp-tools.md](./contracts/mcp-tools.md) 定義（含目錄用的一句話），在擁有該業務的領域模組實作用例，在 mcp 的工具登記表加上它；`tools/list` 不變 |
| 新的風險分類器 | 在 policy 實作 `Classifier` 介面並註冊 |
| 新的通知管道 | 在 notify 實作 `Channel` 介面 |
| 新的沙盒或瀏覽器驅動 | 在 host 的 `Session` 介面下加實作（例如 Linux 的 podman、Chromium） |
| 新的領域模組 | 先用 [modules/README.md](./modules/README.md) 的範本寫模組文件，決定它在 §4.2 的層次，再實作 |
| 主動式主 bot（之後） | 新增 `proactive` 模組：訂閱 bus 事件與 scheduler，判斷後呼叫 orchestrator 觸發主 bot |

---

## 11. 失敗與恢復

| 情況 | 偵測 | 處理 | 負責模組 |
|---|---|---|---|
| 引擎程序當掉 | 程序非預期結束 | 執行標為 failed，顯示 stderr 摘要，可一鍵重試（續接 session） | engine、orchestrator |
| 引擎卡住 | 5 分鐘沒有事件 | Interrupt，30 秒後強制結束 | engine |
| 訂閱過期或額度用完 | 引擎錯誤代碼 `auth_expired`、`quota_exhausted` | 通知重新登入；政策允許時提示改用團隊後端 | credentials、notify |
| 模型供應商故障 | 上游 5xx 或逾時 | 尚未開始串流時退避重試 2 次 | llmproxy |
| 沙盒殘留 | 每 5 分鐘對帳 | 銷毀沒有對應執行的容器 | sandbox |
| 某人的 ego lite 實例當掉 | shim 連不到 | 重啟該實例一次；其他人的實例照常 | browser |
| 磁碟剩餘 < 10% | control 指標 | 通知管理員；新沙盒排隊；提前清理執行紀錄 | control、sandbox |
| 資料庫損毀 | 啟動時完整性檢查 | Server App 引導從最近備份還原 | store、control |
| 主機斷電或重開 | — | 自動登入 → 服務啟動 → 進行中的執行標為 interrupted，可續跑 | 全部（[FLOWS F14](./FLOWS.md#f14-伺服器重啟)） |
| tailnet 斷線 | tsnet 狀態 | Server App 顯示狀態；客戶端顯示離線並提供快取瀏覽 | gateway |

---

## 12. 安全模型

**要保護的**：每個人的私人檔案、記憶、聊天；憑證；對外動作的發出權；主機本身。

| 威脅 | 機制 | 負責模組 |
|---|---|---|
| bot 被網頁或文件內容操縱，想讀別人的資料 | 系統帳號隔離；跨人只有兩條路：問主 bot（只含團隊可見內容）與申請檔案（擁有者核准） | host、sharing |
| bot 被操縱去做對外動作 | R3 動作由擁有者核准，閘門在 mcp 轉接與 browser，與引擎設定無關 | policy、mcp、browser |
| bot 執行惡意程式 | R2 動作在沙盒中執行，沙盒只掛工作目錄複本，寫回時檢查 | policy、sandbox |
| 透過瀏覽器登入狀態跨人 | 每人一個 ego lite 實例與資料目錄，shim 依呼叫者接到自己的實例 | browser |
| bot 自己批准自己 | 核准、授權、可見度、政策屬於人類能力，只發給裝置 token | identity |
| 裝置 token 外流 | token 綁定 tailnet 節點；可撤銷；服務只在 tailnet 內 | identity、gateway |
| 引擎讀取 API key | 引擎拿到 run token，llmproxy 轉發時換上真 key | credentials、llmproxy |
| 管理員濫用 | 每次查詢寫入雜湊串鏈稽核，被查者即時看到 | audit、sharing |
| 訂閱帳號風險 | 訂閱由本人的 bots 以官方 CLI 使用；團隊共用走 API key | engine、credentials |
| 主機被入侵 | 對外只有 tailnet 443；root 程序只有 alca-helper 且操作有白名單；機密加密保存 | gateway、alca-helper、vault |
