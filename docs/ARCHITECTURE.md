# Alca-bots 系統架構

> 版本：v0.1（2026-12-15）
> 狀態：規劃中，尚未實作
> 搭配閱讀：[GOALS.md](./GOALS.md)（目標、範圍、量化指標）

這份文件的目的是**在寫第一行程式之前，把每個模組的分界、模組之間怎麼互動、資料放哪、誰有什麼權限都定清楚**。實作時遇到這裡沒寫的事，先回來補文件，再寫程式。

標記沿用 GOALS.md：**【決定】** 已拍板、**【規劃者決定】** 可推翻的預設、**【驗證】** 需在 M0 實測確認（見 §14）。

---

## 目錄

1. [全局圖](#1-全局圖)
2. [技術路線](#2-技術路線)
3. [部署拓撲、程序與權限](#3-部署拓撲程序與權限)
4. [模組分界](#4-模組分界)
5. [核心概念與資料模型](#5-核心概念與資料模型)
6. [引擎層](#6-引擎層)
7. [執行編排](#7-執行編排)
8. [平台工具（alca MCP）](#8-平台工具alca-mcp)
9. [風險政策、核准與沙盒](#9-風險政策核准與沙盒)
10. [跨人存取與稽核](#10-跨人存取與稽核)
11. [瀏覽器](#11-瀏覽器)
12. [客戶端與通訊協定](#12-客戶端與通訊協定)
13. [管理、計量與預算](#13-管理計量與預算)
14. [M0 待驗證假設](#14-m0-待驗證假設)
15. [主要流程](#15-主要流程)
16. [失敗模式與恢復](#16-失敗模式與恢復)
17. [安全模型](#17-安全模型)
18. [Repo 結構](#18-repo-結構)
19. [留給實作者決定的事](#19-留給實作者決定的事)

---

## 1. 全局圖

```
 使用者裝置（各自加入 tailnet）                       伺服器主機（Mac mini，自動登入）
 ┌───────────────────────┐                     ┌──────────────────────────────────────────────────┐
 │ Alca.app（Mac 操作端） │                     │  alcad（Go，服務帳號 _alca）                         │
 │  Swift 外殼 + 共用網頁UI│◄──HTTPS/WSS──┐      │  ┌────────────┐ ┌──────────────┐ ┌──────────────┐ │
 │  本地快取 30 天         │              │      │  │ Gateway    │ │ Orchestrator │ │ Engine Layer │ │
 └───────────────────────┘              │      │  │ (tsnet)    │ │ 編排/佇列      │ │ 引擎轉接/監管  │ │
 ┌───────────────────────┐              ├──────┼─►│ REST + WS  │ └──────────────┘ └──────┬───────┘ │
 │ 手機 PWA               │◄──HTTPS/WSS──┘      │  └────────────┘ ┌──────────────┐        │         │
 │  Service Worker + IDB  │◄── Web Push ──(Apple/Google push)◄──│ Notifications│        │         │
 └───────────────────────┘                     │  ┌────────────┐ └──────────────┘        │         │
                                               │  │ Policy &   │ ┌──────────────┐        │         │
                                               │  │ Approvals  │ │ Access &Audit│        │         │
                                               │  └────────────┘ └──────────────┘        │         │
                                               │  ┌────────────┐ ┌──────────────┐ ┌──────▼───────┐ │
                                               │  │ alca MCP   │ │ Vault +      │ │ 引擎程序       │ │
                                               │  │ (平台工具)   │ │ LLM Proxy    │ │ claude / codex│ │
                                               │  └─────▲──────┘ └──────▲───────┘ │ 以使用者系統帳號 │ │
                                               │        │ HTTP MCP      │ API     │ 執行            │ │
                                               │        └───────────────┴─────────┤               │ │
                                               │                                  └───────────────┘ │
                                               │  SQLite（單檔） + 檔案區（每人一個家目錄）              │
                                               ├──────────────────────────────────────────────────┤
                                               │  alca-helper（root，極小）：建帳號、以指定帳號啟動程序   │
                                               ├──────────────────────────────────────────────────┤
                                               │  alca-sessiond（主控台登入者的 LaunchAgent）：        │
                                               │    ├─ 瀏覽器管理 → ego lite（每人一個實例，用到才開）    │
                                               │    └─ 沙盒驅動  → Apple container（用完即毀）           │
                                               └──────────────────────────────────────────────────┘
                  外部：Anthropic / OpenAI / OpenRouter API、Composio、Tailscale 協調伺服器
```

**三條主線：**

1. **控制線**：客戶端 → Gateway → 各模組。人類的所有操作都走這條。
2. **執行線**：Orchestrator → Engine Layer → 引擎程序（claude / codex）。引擎程序再透過 **alca MCP** 回頭呼叫平台功能，例如協作、跨人、沙盒、瀏覽器。
3. **閘門線**：凡是有風險、跨人、對外的動作，一律經過 **Policy & Approvals** 和 **Access & Audit**。沒有繞過這兩個模組的路徑。

---

## 2. 技術路線

### 2.1 考慮過的三種做法

| 方案 | 內容 | 優點 | 缺點 |
|---|---|---|---|
| **A. Go 核心 + 共用網頁 UI + 薄 Swift 外殼** | 伺服器是單一 Go 執行檔；UI 寫一份網頁（Preact），PWA 直接用，Mac App 用 WKWebView 包起來 | Go 程序常駐僅 20–40MB；可內嵌 Tailscale（`tsnet`），伺服器自帶 HTTPS 憑證與身分辨識；UI 只寫一次；Mac App 安裝檔 < 15MB；Mac 與 Linux 共用同一份伺服器程式 | Mac App 的「原生感」略遜於純 SwiftUI，需要在外殼裡補原生功能 |
| B. Go 核心 + 純 SwiftUI 客戶端 + 獨立 PWA | 同上，但 Mac App 全部用 SwiftUI 寫 | Mac 端體驗最好、最省記憶體 | 同樣的 UI 要寫兩次（SwiftUI + 網頁）；功能容易不同步，違反「不做拼裝車」 |
| C. 全 TypeScript（Bun 核心 + Tauri） | 伺服器、UI 都用 TS | 一種語言 | Bun/Node 常駐 60–120MB；Tauri 多一套 Rust 建置鏈；Tailscale 無法原生內嵌 |

### 2.2 選擇【規劃者決定】：方案 A

理由：
- **輕量**：Go 單一執行檔、內嵌 `tsnet`，平台常駐記憶體 ≤ 150MB 的目標才做得到。
- **完整**：Mac App 和 PWA 是同一份 UI，不會出現「手機有、Mac 沒有」的功能落差。
- **少依賴**：不需要宿主機另外設定 Tailscale serve、反向代理或憑證。

### 2.3 技術清單

| 層 | 選擇 |
|---|---|
| 伺服器核心 | Go（單一執行檔 `alcad`）；SQLite（WAL 模式，含 FTS5 全文搜尋） |
| 網路 | `tsnet` 內嵌 Tailscale 節點，主機名 `alca`，網址 `https://alca.<tailnet>.ts.net`，憑證由 Tailscale 自動簽發 |
| 網頁 UI | Preact + Signals + Vite；不用大型 UI 套件；目標 gzip 後 ≤ 200KB |
| Mac 操作端 | Swift + WKWebView 外殼，載入 App 內附的 UI，所以離線也能開 |
| Mac 伺服器 App | SwiftUI 選單列 App；用 `SMAppService` 註冊背景服務 |
| 沙盒 | Apple `container`（macOS 26，每個容器是一個輕量 VM）；Linux 用 rootless podman |
| 瀏覽器 | ego lite（每人一個獨立實例）+ 官方 `ego-browser` skill；Linux 用無頭 Chromium |
| 引擎 | Claude Code CLI（官方安裝器安裝、鎖定版本）；Codex CLI（內附、鎖定版本） |

---

## 3. 部署拓撲、程序與權限

### 3.1 主機前置條件（伺服器 App 會逐項檢查）

- Apple Silicon、macOS 26 以上。
- **開機自動登入**一個「主控台帳號」：ego lite 和 Apple container 都需要桌面登入狀態。
- 關閉睡眠（`pmset`）；斷電後自動開機。
- 已安裝 ego lite（由伺服器 App 自動下載官方安裝檔、鎖定版本）；已安裝 Apple `container` 並啟動其系統服務。
- 已安裝 Claude Code（由伺服器 App 代為安裝鎖定的版本）。

> Linux 對應：systemd 取代 launchd；`useradd` 取代 macOS 帳號管理；沒有主控台帳號，alca-sessiond 改以服務帳號執行無頭 Chromium 與 podman。

### 3.2 系統帳號【決定】

| 帳號 | 類型 | 用途 |
|---|---|---|
| `_alca` | 隱藏服務帳號 | 執行 `alcad`；透過 ACL 可讀寫所有使用者家目錄 |
| `alca-<name>` | 每位成員一個，隱藏、不可登入 | 執行該成員所有 bots 的引擎程序；家目錄權限 0700 |
| `_alca_guest` | 隱藏服務帳號 | 執行「訪客問答」（§10.2）；**讀不到任何人的家目錄** |
| 主控台帳號 | 一般帳號，自動登入 | 承載 ego lite 與 `alca-sessiond` |

所有 `alca-*` 帳號屬於群組 `alca-users`。它們讀不到彼此的家目錄，這道隔離由作業系統保證，不靠程式自律。

### 3.3 程序清單

| 程序 | 執行身分 | 由誰啟動 | 常駐？ | 記憶體目標 |
|---|---|---|---|---|
| `alcad` | `_alca` | launchd（LaunchDaemon） | 是 | ≤ 60MB |
| `alca-helper` | root | launchd（LaunchDaemon） | 是 | ≤ 10MB |
| `alca-sessiond` | 主控台帳號 | launchd（LaunchAgent） | 是 | ≤ 30MB |
| `claude`（Claude Code） | `alca-<name>` | alca-helper（應 alcad 要求） | **否**：每次執行啟動，閒置 120 秒結束 | 依引擎而定 |
| `codex app-server` | `alca-<name>` | alca-helper | **否**：該使用者有執行中任務時才存在，閒置 120 秒結束 | 依引擎而定 |
| ego lite（每人一個實例） | 主控台帳號 | alca-sessiond，該使用者的 bot 要用時 | **否**：閒置 10 分鐘關閉；同時最多 3 個 | 不計入平台預算 |
| 沙盒容器 | VM | alca-sessiond | **否**：用完即毀 | 每個上限 2GB |

### 3.4 alca-helper：唯一的 root 程序

為了把 root 權限縮到最小，`alca-helper` 只做 4 件事。它透過 unix socket 只接受 `_alca` 的連線（用 `getpeereid` 驗證身分）：

1. `CreateUser(name)` / `DeleteUser(name)`：建立或刪除 `alca-<name>` 帳號與家目錄，並設好 ACL。
2. `Spawn(user, executable, args, env, cwd)`：以指定帳號啟動程序，把 stdin/stdout/stderr 的檔案描述子傳回給 alcad。`executable` 只接受白名單內的路徑：`claude`、`codex`。
3. `Signal(pid, sig)`：只能對自己啟動過的程序發送訊號。
4. `SetACL(path, ...)`：只限於 `ALCA_DATA` 底下的路徑。

### 3.5 目錄配置

```
/Library/Application Support/Alca/          (ALCA_ROOT，root 擁有)
├── bin/            alcad, alca-helper, alca-sessiond, codex（鎖定版本）, ego-browser shim
├── skills/         團隊共用 skills（唯讀），例如 ego-browser、alca-platform
├── images/         沙盒映像定義
└── version.json    各元件鎖定的版本

/Users/Shared/AlcaData/                      (ALCA_DATA)
├── db/alca.sqlite                           單一資料庫
├── vault/          加密的機密資料（金鑰存在系統 Keychain）
├── runs/YYYY/MM/<run_id>.jsonl.zst          引擎原始事件紀錄，保留 30 天
├── backups/
├── browser/<name>/  每人的 ego lite 資料目錄（主控台帳號擁有，0700）
└── homes/
    └── <name>/                              = alca-<name> 的家目錄（0700）
        ├── workspace/
        │   ├── shared/                      bots 共用的工作區
        │   ├── projects/<repo>/             程式專案；分派任務時用 git worktree
        │   └── bots/<bot>/                  各 bot 的私有草稿區
        ├── library/
        │   ├── private/                     預設私人
        │   └── team/                        團隊可見（只有本人能透過 UI 移入）
        ├── inbox/<from>/<request_id>/       別人授權給我的檔案（唯讀副本）
        ├── bots/<bot>/
        │   ├── persona.md                   角色設定（本人編輯）
        │   ├── memory.md                    bot 自己的記憶（bot 可寫，上限 8KB）
        │   └── team-notes.md                主 bot 專用：團隊可見的公開筆記
        ├── .claude/                         CLAUDE_CONFIG_DIR
        ├── .codex/                          CODEX_HOME（含 ChatGPT 登入的 auth.json）
        └── .alca/                           alcad 產生的設定：mcp.json、settings.json
```

---

## 4. 模組分界

alcad 內部分成以下模組。**每個模組只擁有自己的資料表，別的模組只能透過它的介面存取，不能直接查它的表。** 模組之間的非同步通知一律走內部事件匯流排（Event Bus）。

| # | 模組 | 職責 | 擁有的資料 | 對外介面 | **不負責** |
|---|---|---|---|---|---|
| 1 | **Gateway** | tsnet 監聽、HTTP/WS 路由、驗證裝置 token、比對 tailnet 身分、限流 | — | REST、WS | 任何業務邏輯 |
| 2 | **Identity** | 使用者、角色、裝置、配對碼 | users, devices, pair_codes | `Authenticate`、`Pair`、`Revoke`、`Role(user)` | 權限判斷（交給 Access） |
| 3 | **Messaging** | 房間、訊息、序號、全文搜尋、未讀 | rooms, room_members, messages | `Post`、`History`、`Search` | 決定誰該回應（交給 Orchestrator） |
| 4 | **Orchestrator** | 把觸發轉成執行；排隊、併發上限、@ 路由、分派任務、迴圈防護、非同步結果續跑 | runs, tasks, chains | `Trigger`、`Cancel`、`Resume` | 和引擎溝通的細節 |
| 5 | **Engine Layer** | 選引擎、組設定、啟動與監管程序、把引擎事件正規化 | engine_sessions | `Start(RunSpec)` → 事件流 | 排隊與決策 |
| 6 | **Context Builder** | 組裝每次執行的指令檔與上下文 | — | `Build(run)` → 檔案與 prompt | 儲存記憶（記憶是檔案） |
| 7 | **alca MCP** | 提供給 bots 的平台工具（§8），驗證 run token | — | HTTP MCP 端點 | 工具背後的邏輯，只轉呼叫其他模組 |
| 8 | **Policy & Approvals** | 風險分級、決定放行／轉沙盒／問人／拒絕；核准卡片的生命週期 | approvals, policy_rules | `Decide(action)`、`Resolve(approval)` | 執行動作本身 |
| 9 | **Access & Audit** | 檔案可見度、跨人請求、授權、管理員存取、稽核紀錄 | access_requests, grants, audit_log | `CanRead`、`Request`、`Grant`、`Audit` | 檔案搬移（交給 Files） |
| 10 | **Files** | 家目錄配置、上傳下載、APFS 複製、索引、inbox 投遞 | file_index | `Put`、`Get`、`Clone`、`Deliver` | 決定可不可以（問 Access） |
| 11 | **Vault & LLM Proxy** | 機密加解密；本機 API 代理：換 key、計量、預算攔截 | credentials, usage | `Proxy` 端點、`Issue(run token)` | 決定預算多少（Admin 設定） |
| 12 | **Connectors** | Composio MCP 代理：注入使用者金鑰、標記讀／寫動作 | connector_accounts | MCP 代理端點 | 決定寫動作放不放（問 Policy） |
| 13 | **Sandbox Manager** | 透過 alca-sessiond 開關容器、掛載 APFS 複本、回寫變更 | sandboxes | `Open`、`Exec`、`Diff`、`Apply`、`Destroy` | 判斷何時該用沙盒 |
| 14 | **Browser Broker** | 透過 alca-sessiond 管理每人一個 ego lite 實例的啟動與關閉，把 `ego-browser` 呼叫只接到呼叫者自己的實例；處理接手 | browser_instances | shim 的 socket、接手串流 | 頁面操作邏輯（交給 skill） |
| 15 | **Scheduler & Events** | 排程、內部事件匯流排；**主動式主 bot 的擴充點** | schedules | `Every`、`On(event)` | 主動行為的判斷（延後） |
| 16 | **Notifications** | WS 即時推送、Web Push、Mac 原生通知轉發、勿擾時段 | push_subscriptions, notif_prefs | `Notify(user, kind, payload)` | 決定事件是否重要（由發起模組給優先級） |
| 17 | **Admin** | 政策、預算、功能開關、用量報表 | policies | Admin REST | 執行層面的攔截（由 Proxy、Policy 執行） |
| 18 | **Storage** | SQLite 單一寫入協程、遷移、備份、保存期限 | 全部表的實體 | Repo 介面 | 業務規則 |

### 4.1 外部程序與模組的對應

| 外部程序 | 對應模組 | 通訊方式 |
|---|---|---|
| `alca-helper` | Engine Layer、Identity | unix socket，長度前綴的 JSON |
| `alca-sessiond` | Sandbox Manager、Browser Broker | unix socket，JSON-RPC |
| `claude` | Engine Layer（Claude 轉接器） | stdin/stdout stream-json |
| `codex app-server` | Engine Layer（Codex 轉接器） | stdin/stdout JSON-RPC |
| 引擎呼叫平台工具 | alca MCP | `http://127.0.0.1:7780/mcp`，帶 run token |
| 引擎呼叫模型 API | LLM Proxy | `http://127.0.0.1:7781/<provider>/…`，帶 run token |
| 引擎呼叫 Composio | Connectors | `http://127.0.0.1:7780/mcp/composio`，帶 run token |

> 7780、7781 只綁定在 127.0.0.1。外部只開 tsnet 的 443。

### 4.2 內部事件（Event Bus）

事件型別固定，新增事件必須同步更新這張表：

| 事件 | 發出者 | 主要訂閱者 |
|---|---|---|
| `message.created` | Messaging | Orchestrator（判斷要不要觸發 bot）、Notifications、Gateway（推給客戶端） |
| `run.state_changed` | Orchestrator | Gateway、Notifications、Admin（用量） |
| `run.event`（串流） | Engine Layer | Gateway（合併後推送）、Messaging（落地成訊息） |
| `approval.requested` / `approval.resolved` | Policy | Notifications、Gateway、Orchestrator（續跑） |
| `access.requested` / `access.resolved` | Access | Notifications、Gateway、Orchestrator（續跑） |
| `task.completed` | Orchestrator | Orchestrator（觸發上層主 bot）、Gateway |
| `usage.recorded` | LLM Proxy | Admin（預算檢查、報表） |
| `schedule.fired` | Scheduler | Orchestrator |
| `browser.handoff_needed` | Browser Broker | Notifications、Gateway |
| `audit.appended` | Access & Audit | Gateway（被查者的稽核頁即時更新） |

---

## 5. 核心概念與資料模型

### 5.1 名詞

| 名詞 | 定義 |
|---|---|
| **使用者（User）** | 一位成員；對應一個 `alca-<name>` 系統帳號 |
| **裝置（Device）** | 一台已配對的 Mac 或手機；持有裝置 token |
| **Bot** | 角色設定 + 引擎與模型 + 工具開關 + 記憶 + 可選排程。每人恰好一個 `main`，其餘是 `worker` |
| **房間（Room）** | 對話容器。種類見 §5.3 |
| **執行（Run）** | 某個 bot 在某個房間為了某個觸發所做的一次工作；對應一次引擎回合 |
| **引擎 session** | 引擎自己的對話續接 ID；每個 (bot, room) 一個 |
| **任務（Task）** | 主 bot 分派給專職 bot 的工作單位，有獨立的任務串 |
| **鏈（Chain）** | 由同一則人類訊息引發的所有執行，用於迴圈防護 |
| **核准（Approval）** | 需要人類決定的動作，以卡片形式出現 |
| **存取請求（Access Request）** | 跨人拿檔案的請求 |
| **授權（Grant）** | 擁有者批准後的存取權：單次、限時、長期 |

### 5.2 資料表（SQLite）

以下只列關鍵欄位，型別與索引留給實作者。

```
users(id, name, display_name, role[owner|admin|member], unix_user, created_at, disabled)
devices(id, user_id, name, kind[mac|pwa], token_hash, ts_node_id, created_at, last_seen, revoked_at)
pair_codes(code_hash, user_id, created_by, expires_at, attempts, used_at)

bots(id, owner_id, name, kind[main|worker], avatar, model, engine_pref[auto|claude-code|codex],
     credential_ref, tools_json, sandbox_policy, created_at, archived)
engine_sessions(bot_id, room_id, engine, session_id, updated_at)          -- PK(bot_id, room_id)

rooms(id, owner_id, kind[dm|group|task|guest|admin_query], title, parent_room_id, task_id, created_at)
room_members(room_id, member_type[user|bot], member_id)
messages(id, room_id, seq, author_type[user|bot|system], author_id, kind[text|tool|card|file|system],
         body_json, run_id, chain_id, created_at, edited_at)               -- UNIQUE(room_id, seq)
messages_fts(body)                                                         -- FTS5

runs(id, bot_id, room_id, chain_id, trigger_kind, trigger_ref, mode[normal|guest|admin_query],
     state, engine, credential_source, started_at, ended_at, tokens_in, tokens_out, cost_usd, error)
chains(id, root_message_id, hops, runs_count, halted_reason)
tasks(id, parent_run_id, room_id, assignee_bot_id, title, instructions, state, result_message_id,
      depth, created_at, completed_at)

approvals(id, run_id, user_id, risk_class, action_kind, fingerprint, detail_json, state
          [pending|approved|denied|expired], decided_by, decided_at, expires_at)
policy_rules(id, scope[org|user], user_id, match_json, action[allow|sandbox|ask|deny], priority)

access_requests(id, requester_user_id, requester_bot_id, owner_user_id, description, paths_json,
                reason, state[pending|approved|denied|expired], decided_at)
grants(id, owner_user_id, grantee_user_id, scope_paths_json, mode[once|until|standing],
       expires_at, revoked_at, request_id)
audit_log(id, ts, actor_user_id, actor_bot_id, action, target_user_id, target_ref, detail_json,
          prev_hash, hash)                                                  -- 只能新增，雜湊串鏈

credentials(id, owner[org|user], user_id, kind[claude_sub|chatgpt_sub|anthropic_api|openai_api|
            openrouter_api|composio], label, vault_ref, created_at, last_used_at)
connector_accounts(user_id, provider[composio], credential_id, settings_json)
usage(day, user_id, bot_id, credential_source, model, tokens_in, tokens_out, cost_usd, runs)
policies(scope[org|user], user_id, json)                                   -- §13

sandboxes(id, run_id, user_id, state, image, created_at, destroyed_at, mounts_json)
browser_instances(user_id, data_dir, state[stopped|starting|running], pid, endpoint, last_used_at)
schedules(id, bot_id, room_id, cron, prompt, enabled, next_at, created_by)
push_subscriptions(id, device_id, endpoint, keys_json)
notif_prefs(user_id, quiet_hours_json, rules_json)
event_log(user_id, ev_seq, ts, type, payload_json)                         -- 給客戶端補齊用，保留 7 天
```

### 5.3 房間種類

| 種類 | 成員 | 用途 | 誰看得到 |
|---|---|---|---|
| `dm` | 本人 + 1 個自己的 bot | 一對一對話 | 本人（管理員可查，留稽核） |
| `group` | 本人 + 多個自己的 bots | 群組協作、@ | 同上 |
| `task` | 主 bot + 被分派的 bot | 分派任務的工作串，掛在上層房間之下 | 同上 |
| `guest` | 提問者（人或 bot）+ 對方主 bot 的訪客模式 | 跨人問答紀錄 | **提問者與被問者雙方** |
| `admin_query` | 管理員 + 被查者的 bot | 管理員查詢紀錄 | 管理員與**被查者** |

---

## 6. 引擎層

### 6.1 選引擎的規則【決定】＋【規劃者決定】

```
輸入：bot.model、bot.engine_pref、使用者被允許的憑證來源（Admin 政策）、使用者擁有的憑證

1. 依模型決定模型家族：Claude 系列 / GPT 系列 / 其他（OpenRouter 等）
2. 依家族與可用憑證選擇（由上到下取第一個可用的）：
   Claude 系列：
     a. 本人的 Claude 訂閱                → Claude Code（訂閱登入）
     b. 本人的 Anthropic API key           → Claude Code（API key，經 LLM Proxy）
     c. 團隊的 Anthropic API key（統一後端）→ Claude Code（API key，經 LLM Proxy）
   GPT 系列：
     a. 本人的 ChatGPT 訂閱               → Codex（ChatGPT 登入）
     b. 本人的 OpenAI API key             → 內嵌 Codex（經 LLM Proxy）
     c. 團隊的 OpenAI API key             → 內嵌 Codex（經 LLM Proxy）
   其他：
     a/b. 本人或團隊的 OpenRouter 等相容 API → 內嵌 Codex（自訂 provider，經 LLM Proxy）
3. 管理員政策不允許的來源一律跳過；全部不可用 → 執行失敗，訊息說明原因與該找誰
```

- 「訂閱優先」是預設順序；管理員可以把某人設成「只用統一後端」，此時 a 會被跳過。
- 訪客問答與管理員查詢**不續接 session**，每次都是新的，避免前一位提問者的內容被下一位看到。
- 引擎一旦為某個 (bot, room) 建立了 session，**換引擎就要開新 session**。UI 會提示「切換引擎會從新對話開始，但房間歷史會以摘要帶入」。

### 6.2 轉接器介面

```go
type Engine interface {
    Start(ctx context.Context, spec RunSpec) (Run, error)
}

type RunSpec struct {
    RunID, BotID, RoomID string
    UnixUser             string
    Cwd                  string            // 工作目錄
    Model                string
    Credential           ResolvedCredential // 訂閱 token / proxy base URL + run token
    ResumeSessionID      string            // 空字串 = 新 session
    Instructions         ContextBundle      // 來自 Context Builder
    Input                []InputPart        // 這次要給的文字與附件
    Mode                 RunMode            // normal / guest / admin_query
    Limits               RunLimits          // 最長時間、最多工具呼叫次數
}

type Run interface {
    Events() <-chan Event                   // 正規化事件
    Send(input []InputPart) error           // 執行中追加輸入（若引擎支援）
    Interrupt() error
    Wait() (Result, error)
}
```

**正規化事件**（兩種引擎都轉成這組，客戶端與其他模組只認這組）：

| 事件 | 內容 |
|---|---|
| `session` | 引擎 session ID（存回 engine_sessions） |
| `text.delta` / `text.done` | 回覆文字 |
| `reasoning.summary` | 思考摘要（若引擎提供） |
| `tool.call` / `tool.result` | 工具名稱、分類（shell / file / mcp / web）、輸入、輸出摘要 |
| `file.changed` | 改了哪些檔案 |
| `approval.needed` | 引擎本身要求核准（會轉給 Policy） |
| `usage` | token 數（訂閱模式可能沒有） |
| `done` / `error` | 結束狀態 |

### 6.3 Claude Code 轉接器

- 啟動：由 alca-helper 以 `alca-<name>` 帳號執行：
  ```
  claude -p --input-format stream-json --output-format stream-json --verbose
         --model <model> [--resume <session_id>]
         --mcp-config <home>/.alca/runs/<run>/mcp.json
         --settings  <home>/.alca/runs/<run>/settings.json
         --permission-prompt-tool mcp__alca__permission
         --append-system-prompt <平台規則與房間資訊>
  ```
- 環境變數：`CLAUDE_CONFIG_DIR=<home>/.claude`。
  - 訂閱：`CLAUDE_CODE_OAUTH_TOKEN=<由 Vault 解出>`。
  - API：`ANTHROPIC_BASE_URL=http://127.0.0.1:7781/anthropic`，`ANTHROPIC_API_KEY=<run token>`（不是真的 key）。
- 權限：`settings.json` 裡只放行 R0、R1 類（§9.1）的常見工具樣式，其他一律觸發 `mcp__alca__permission`，交給 Policy 決定。
- 閒置：回合結束後保留程序 120 秒；這期間有新輸入就直接用 stream-json 送進去（熱啟動）；逾時就結束，下次用 `--resume` 冷啟動。
- 指令檔：`CLAUDE.md` 由 Context Builder 產生（內容與 `AGENTS.md` 相同）。
- 【驗證】S3：訂閱 token 的取得方式、每個系統帳號的設定隔離、記憶體用量。

### 6.4 Codex 轉接器

- 每個**使用者 × 憑證來源**最多一個 `codex app-server` 程序（以 `alca-<name>` 執行）。例如同一人的 bot 甲用 ChatGPT 訂閱、bot 乙用團隊 API，就會是兩個程序，因為登入資料與 provider 設定是整個程序共用的。同一程序承載該來源下所有 bots 的 thread。這個程序沒有執行中的任務超過 120 秒，就結束。
- 環境：`CODEX_HOME=<home>/.codex`。`config.toml` 由 alcad 產生：
  - `model_providers.alca_*`：指向 `http://127.0.0.1:7781/<provider>`，金鑰欄位填 run token（API 模式）。
  - `mcp_servers.alca`、`mcp_servers.composio`：指向本機 MCP 端點。
  - `sandbox_mode = "workspace-write"`、網路開啟。
  - `approval_policy = "untrusted"`：非唯讀指令都會送出核准請求，由轉接器轉給 Policy。
- 訂閱：ChatGPT 登入資料存在 `CODEX_HOME/auth.json`（屬於該帳號，權限 0600），用 `codex login --device-auth` 取得（§15 F15）。
- 對應：Alca 的 (bot, room) ↔ Codex 的 thread；一次執行 ↔ 一個 turn。
- 版本鎖定：app-server 協定可能隨版本變動，所以轉接器綁定 `version.json` 裡的 Codex 版本，並有契約測試。
- 【驗證】S4。

### 6.5 Context Builder：每次執行給引擎什麼

在執行的工作目錄放一份 `AGENTS.md`，並產生內容相同的 `CLAUDE.md`。內容依序是：

1. **平台規則**（固定，約 1KB）：你在 Alca 平台；怎麼用 alca 工具協作；什麼要走沙盒；不得嘗試讀取其他使用者的資料。
2. **身分**：bot 名稱、角色（主 bot 或專職）、擁有者。
3. **persona.md**：本人寫的角色設定。
4. **USER.md**：擁有者的個人偏好，所有 bots 共用，存在 `library/private/USER.md`。
5. **TEAM.md**：團隊共通資訊，管理員維護。
6. **memory.md**：bot 自己的記憶，上限 8KB；超過就截斷，並提示 bot 整理。
7. **房間資訊**：房間成員、可以 @ 的 bots 與各自專長。

**輸入**（每次回合）：「自你上次發言以來，這個房間的新訊息」，上限 8k tokens。超過的部分只給摘要行數，bot 需要時用 `room.history` 自己讀。

**工作目錄**：
- 一般執行：`workspace/`。
- 被分派、且帶有程式專案的任務：在 `workspace/projects/<repo>/.worktrees/<task>` 開 git worktree，避免和其他 bot 改同一份檔案。

### 6.6 憑證取得與保存

| 憑證 | 取得 | 保存 | 交給引擎的方式 |
|---|---|---|---|
| ChatGPT 訂閱 | alcad 以使用者帳號跑 `codex login --device-auth`，把網址與代碼顯示在客戶端 | 該帳號的 `.codex/auth.json` | Codex 自己讀 |
| Claude 訂閱 | alcad 以使用者帳號在虛擬終端跑 `claude setup-token`，把網址轉到客戶端；使用者授權後貼回代碼【驗證 S3】 | Vault | 執行時放進環境變數 |
| API key（個人或團隊） | 客戶端的安全輸入框 | Vault | **永不交給引擎**；引擎只拿到 run token，由 LLM Proxy 換成真 key |
| Composio | 客戶端輸入 | Vault | 永不交給引擎；Connectors 代理時注入 |

---

## 7. 執行編排

### 7.1 觸發來源

| 觸發 | 例子 | 執行模式 |
|---|---|---|
| 人類訊息 | 在 dm 傳訊息、在 group @ bot | normal |
| bot @ bot | 群組裡 bot A 寫「@研究員 幫我查」 | normal |
| 分派 | 主 bot 呼叫 `task.delegate` | normal（在 task 房間） |
| 非同步結果 | 核准通過、檔案授權通過、子任務完成 | normal（續跑） |
| 排程 | 每天 9 點 | normal |
| 訪客問答 | 別人問我的主 bot | guest |
| 管理員查詢 | 管理員問某人的 bot | admin_query |

### 7.2 執行狀態

```
queued → starting → running ⇄ waiting_approval → completed
                        │                      ↘ failed
                        └→ parked（等待超過 3 分鐘，已釋放程序）→ 由非同步結果重新觸發
            任何狀態 → cancelled（使用者取消） / interrupted（伺服器重啟）
```

### 7.3 排隊與併發

- 同一個 (bot, room) 一次只跑一個執行。執行中有新訊息時：
  - 引擎支援追加輸入，就直接送進去。
  - 不支援，就排在下一個回合。
  - UI 有「打斷並改方向」按鈕。
- 併發上限：全域 6、每人 2（管理員可調）。超過就排隊；同時有多人排隊時，每人輪流取一個（round-robin），避免一個人塞滿佇列。
- 單次執行上限：最長 30 分鐘、最多 200 次工具呼叫（可調）。到達上限就暫停並詢問擁有者。

### 7.4 群組中的 @ 規則

- **只有明確 @ 才會觸發** bot。沒被 @ 的 bot 不會因為群組有新訊息而醒來，這是控制成本的關鍵。
- 人類在群組發訊息、沒有 @ 任何 bot 時，預設交給**房間的負責 bot**（建立房間時指定，預設是主 bot）。
- bot 的輸出若 @ 其他 bot，Orchestrator 會解析並觸發對方；對方會讀到「自上次以來的新訊息」，自然就看得到上下文。

### 7.5 迴圈防護

每個執行都帶有 `chain_id`，指向最初的人類訊息（或排程、外部觸發）：

| 規則 | 預設 |
|---|---|
| 一條鏈最多跳幾次（bot → bot 的觸發） | 8 |
| 一條鏈最多幾次執行 | 20 |
| 同兩個 bot 互相觸發 | 超過 3 個來回就停 |
| bot 觸發自己 | 不允許 |
| 一條鏈的花費上限（API 模式） | US$2（可調） |

觸發上限時：該鏈停止，房間出現系統訊息「已暫停：bots 互相呼叫次數過多」，附上「繼續」按鈕，並通知擁有者。

### 7.6 分派任務（主 bot 拆工作）

1. 主 bot 呼叫 `task.delegate(bot, title, instructions, files, wait=false)`。
2. Orchestrator 建立 `task` 與一個 task 房間（掛在原房間之下），觸發被分派的 bot。
3. 被分派的 bot 完成後，**最後一則訊息就是任務結果**，也可以附上工作區內的檔案路徑。
4. 發出 `task.completed` 事件。Orchestrator 在原房間貼一張「任務完成」卡片，並觸發主 bot 續跑（非同步結果）。
5. `wait=true` 時，主 bot 的工具呼叫會等到完成或 5 分鐘逾時；逾時就轉為非同步。
6. 分派最多兩層：主 bot → 專職 bot → 再下一層，到此為止。

### 7.7 非同步結果續跑（統一模式）

凡是要等人或等別的 bot 的事（核准、檔案授權、子任務），**都不讓引擎程序空等**：

1. 工具呼叫立即回覆：「已送出 #id，結束這個回合；有結果時會通知你」。
2. 執行結束，狀態設為 `parked`，程序回收。
3. 有結果時，Orchestrator 以「#id 的結果：…」為輸入，`--resume` 同一個 session 觸發新回合。
4. 如果結果是核准，產生一張**一次性放行券**，用動作指紋比對。bot 重新發出同一個動作時就自動放行，不會再問一次。

核准的特例：Policy 會先在引擎程序內等最多 3 分鐘。人很快按下核准時就直接繼續，體驗比較順；超過 3 分鐘才轉成上面的 parked 模式。

---

## 8. 平台工具（alca MCP）

每次執行都會掛上 `alca` 這個 MCP server，用 HTTP 連線，並帶上本次執行專用的 run token。run token 會綁定（使用者、bot、執行、模式），**執行結束即失效**。

| 工具 | 說明 | normal | guest | admin_query |
|---|---|:-:|:-:|:-:|
| `room.post(room?, text)` | 在本房間或自己的其他房間發言 | ✓ | — | — |
| `room.history(room?, before?, limit)` | 讀房間歷史 | ✓ | — | ✓（只讀被查者） |
| `bots.list()` | 列出擁有者的 bots、專長、狀態 | ✓ | — | ✓ |
| `task.delegate(bot, title, instructions, files[], wait)` | 分派給自己擁有者的 bot | ✓ | — | — |
| `task.status(task_id)` | 查任務狀態 | ✓ | — | — |
| `team.people()` | 列出團隊成員和他們的主 bot | ✓ | — | — |
| `team.ask(user, question)` | 問別人的主 bot（§10.2），同步，最多 3 分鐘 | ✓ | — | — |
| `files.list_team(user, path?)` | 列出別人的團隊可見檔案 | ✓ | — | — |
| `files.request(user, description, paths?, reason)` | 申請別人的檔案（非同步） | ✓ | — | — |
| `files.fetch(user, path)` | 在授權有效期內直接取檔 | ✓ | — | — |
| `guest.needs_consent(description)` | 訪客模式專用：代提問者送出存取請求 | — | ✓ | — |
| `sandbox.exec(cmd, network?, timeout?)` | 在本次執行的沙盒裡跑指令 | ✓ | — | — |
| `sandbox.diff()` / `sandbox.apply(paths?)` | 看沙盒的變更、把變更寫回工作區 | ✓ | — | — |
| `approval.ask(action, detail)` | 主動請擁有者決定 | ✓ | — | — |
| `notify.owner(text, urgency)` | 推播給擁有者 | ✓ | — | — |
| `schedule.create/list/delete` | 排程（新建重複排程要擁有者核准） | ✓ | — | — |
| `permission`（內部） | Claude Code 的權限詢問入口 | ✓ | ✓ | ✓ |

**刻意不提供的工具**（只能由人類透過 UI、用裝置 token 操作）：
- 改檔案可見度（把檔案移進 `library/team/`）。
- 核准或撤銷任何授權。
- 修改政策、預算、憑證。
- 修改 persona.md。

這樣可以確保：就算 bot 被網頁內容的 prompt injection 操縱，它也無法自己把私人資料公開，或自己批准自己。

---

## 9. 風險政策、核准與沙盒

### 9.1 風險分級【規劃者決定】

| 等級 | 例子 | 預設處置 |
|---|---|---|
| **R0 安全** | 讀寫自己的工作區；唯讀指令（ls、cat、grep）；本地 git 操作；跑測試（在已信任的專案內） | 主機上直接放行 |
| **R1 網路讀取** | 網頁搜尋與抓取、`git clone`、`curl` GET | 主機上直接放行 |
| **R2 執行不明程式** | 安裝套件（npm、pip、brew）、執行剛下載或剛 clone 的程式、`curl \| sh`、陌生的執行檔、建置陌生專案 | **轉沙盒**：主機上拒絕，並回覆「請改用 `sandbox.exec`」 |
| **R3 對外動作** | Composio 的寫入動作（寄信、發文、建 issue）、`git push`、瀏覽器送出表單或付款 | **問擁有者**（可設成：每次問 / 同一次執行問一次 / 永遠放行） |
| **R4 禁止** | 寫入工作區外、sudo、改系統設定、讀其他使用者目錄、清除整個瀏覽器 profile 的 cookie | 拒絕（系統帳號權限本身也會擋） |

- **分類方式**：v1 用規則判斷，不用 LLM 判斷（成本與延遲考量）：
  - 解析 shell 指令（拆管線、拆子指令），比對樣式表。
  - **判斷不出來的指令一律當 R2**。
- 「已信任的專案」：使用者在 UI 標記過的 `projects/<repo>`。在這些專案裡跑既有的建置與測試指令算 R0。
- 管理員可以設團隊預設規則；使用者可以在管理員允許的範圍內調整自己的規則。

### 9.2 誰在攔截（兩道閘門）

| 動作經過的路徑 | 攔截點 |
|---|---|
| Claude Code 的 shell 與檔案工具 | settings 白名單之外 → `mcp__alca__permission` → Policy |
| Codex 的 shell 與檔案 | `approval_policy=untrusted` → app-server 的核准請求 → 轉接器 → Policy |
| Composio 工具 | Connectors 代理依工具的讀寫性質分類 → Policy（**不依賴引擎**） |
| 瀏覽器 | Browser Broker 監看送出與付款類動作 → Policy |
| 跨人、檔案、分派 | alca MCP → Access / Orchestrator |

就算引擎的權限設定被繞過，第二道閘門仍然擋得住：
- 系統帳號權限擋住跨人讀取。
- Proxy 擋住對外的寫入動作。

### 9.3 核准卡片

- 內容包括：哪個 bot、想做什麼（白話一句話）、具體細節（指令、收件人、內容摘要）、風險等級、為什麼被攔下。
- 按鈕：**核准 / 拒絕 / 核准並記住規則**（後者會新增一條使用者層級的 policy_rule）。
- 送達：所有已配對裝置即時顯示；離線則用推播，iOS PWA 可以直接在通知開啟的頁面核准。
- 逾時：30 分鐘沒回應就自動拒絕，bot 會收到「擁有者未回應」。

### 9.4 沙盒（Apple container）

- **生命週期**：每次執行最多一個沙盒，第一次呼叫 `sandbox.exec` 時建立；同一次執行內的多次呼叫共用同一個沙盒（例如先 `npm install` 再 `npm test`）。執行結束，或閒置 5 分鐘，就銷毀。
- **掛載**：用 APFS clonefile 把目標目錄（預設是本次的工作目錄）複製一份。這是瞬間完成、幾乎不佔空間的寫時複製。複本掛進容器的 `/work`，可讀寫。**主機上的其他東西都不掛載。**
- **寫回**：沙盒裡的變更不會自動回到主機。bot 要呼叫 `sandbox.apply`，平台會：
  - 計算差異，在房間貼出變更摘要；
  - 拒絕寫回 `.git/` 內部、符號連結，以及工作區外的路徑；
  - 新增的可執行檔需要擁有者核准。
- **資源上限**：2 CPU、2GB 記憶體、10GB 磁碟、單次指令 10 分鐘。
- **網路**：預設可以連外（安裝套件需要），可以用 `network=false` 關閉。
- **映像**：`alca/sandbox:base`（debian-slim + git、python3、node、常用建置工具）。開機時預先載入。
- **驅動位置**：Apple container 要在使用者登入的工作階段裡跑，所以由 `alca-sessiond` 代為操作【驗證 S2】。
- **Linux**：用 rootless podman，介面相同。

---

## 10. 跨人存取與稽核

### 10.1 可見度

| 內容 | 擁有者 | 其他成員（及其 bots） | 管理員 |
|---|---|---|---|
| `library/team/`、主 bot 的 `team-notes.md` | 讀寫 | 可讀 | 可讀 |
| 其他所有檔案、記憶、聊天 | 讀寫 | **要經同意** | 可讀（留稽核） |

### 10.2 問別人的主 bot（訪客模式）

```
A（或 A 的 bot）呼叫 team.ask(B, "你們上週的 API 規格定案了嗎？")
  → Access 檢查：B 有開放訪客問答、A 今天對 B 的提問未超過配額（預設 20 次）
  → Files 用 APFS clonefile 準備臨時目錄：
       B 的 library/team/ 複本（唯讀）+ B 主 bot 的 persona.md + team-notes.md
       （不含 memory.md、不含任何私人檔案）
  → Orchestrator 以 guest 模式啟動 B 的主 bot：
       系統帳號 = _alca_guest（讀不到任何家目錄）
       引擎與憑證 = B 的設定（用量算在 B 身上，報表標記為「訪客問答」）
       工具 = 只有讀檔 + guest.needs_consent；沒有 Composio、瀏覽器、沙盒、網路
  → 回答寫入 guest 房間（A、B 都看得到），同步回傳給 A
  → 答案需要私人內容時：B 的主 bot 呼叫 guest.needs_consent(描述)
       → 以 A 的名義建立存取請求 → 通知 B
  → 臨時目錄在執行結束時刪除
```

### 10.3 跨人取檔與授權

1. A 的 bot 呼叫 `files.request(B, "Q3 報告", reason)`，或 A 本人在 UI 發出請求。
2. Access 建立 `access_request`，發出 `access.requested`。B 的所有裝置收到推播。
3. B 在核准畫面上：
   - 看到誰、哪個 bot、要什麼、理由；
   - 從自己的檔案中**勾選**要給的檔案或資料夾（請求者通常不知道確切路徑）；
   - 選擇授權方式：**單次 / 限時（1、7、30 天）/ 長期白名單**。
4. Files 用 clonefile 把選定的檔案複製到 A 的 `inbox/B/<request_id>/`，設為唯讀。
5. 寫入稽核紀錄；觸發 A 的 bot 續跑（非同步結果）。
6. 限時和長期授權：在有效期間內，A 的 bots 可以用 `files.fetch` 直接再取授權範圍內的檔案，每次都記錄稽核。
7. 撤銷：B 隨時可以撤銷，撤銷後不能再取檔。**已經複製過去的檔案不會被收回**，UI 會明白告訴 B 這一點。

### 10.4 管理員存取

- 管理員可以：
  - 開 `admin_query` 房間問任何人的 bot：該 bot 以被查者的帳號、**唯讀模式**執行，可讀全部內容。
  - 在 UI 直接瀏覽和下載任何人的檔案。
- 每個動作都寫入稽核，**被查者會即時在「存取紀錄」頁看到**：誰、何時、查了什麼。也可以選擇接收推播。
- 管理員不能刪除或竄改稽核紀錄。

### 10.5 稽核紀錄

- 只能新增。每一列都包含前一列的雜湊值，任何竄改都會讓後面的雜湊對不上。
- 記錄的事件：
  - 跨人問答、存取請求與決定、授權變更、`files.fetch`；
  - 管理員的查詢與瀏覽；
  - 沙盒的建立與寫回；
  - R3 對外動作；
  - 政策與憑證的變更；
  - 裝置配對與撤銷。
- 每位使用者可以看到所有「對象是自己」的紀錄。管理員可以看到全部。

---

## 11. 瀏覽器

### 11.1 選擇【決定】

討論過三條路：
- A. 自製 ego 風格的瀏覽器工具為主、ego lite 為選配；
- B. 只用 ego lite、每人一個獨立實例；
- C. 只用自製。

**使用者選 B。** 理由是 ego lite 的頁面快照品質和真人瀏覽器的特性（比較少遇到驗證碼）是自製版短期內追不上的，而這兩點對「做研究」這個主要用途最重要。

自製版不做，但記錄為 S1 不成立時的退路（§11.6）。

### 11.2 為什麼是「每人一個實例」而不是「每人一個 profile」

如果只開一個 ego lite、用 profile 區分使用者，bot 寫的 JavaScript 能呼叫完整的瀏覽器介面，理論上可以碰到別人的 profile，攔不攔得住無法保證。

**改成每人一個獨立實例（各自的程序、各自的資料目錄），bot 手上根本沒有通往別人實例的連線**，隔離是結構上的，不靠攔截。

### 11.3 結構

```
bot（以 alca-<name> 執行）
  └─ 執行 ego-browser（PATH 上是 Alca 的 shim，不是原版）
       └─ unix socket → alca-sessiond（主控台帳號）
            ├─ 以 getpeereid 取得呼叫者 uid → 對應使用者
            ├─ 該使用者的 ego lite 實例沒開 → 啟動（資料目錄 = browser/<name>/）
            ├─ 把呼叫接到「該使用者的實例」的控制端點，且只接這一個
            └─ 監看動作：送出表單、付款 → Policy（R3）
```

- **安裝與版本**：ego lite 是閉源的免費程式，**不能打包進我們的安裝檔重新散布**。伺服器 App 在安裝時自動下載官方安裝檔、安裝、鎖定版本（記在 `version.json`），並關閉 ego lite 的自動更新，改由伺服器 App 統一升級。使用者感覺起來就像內建。
- **資料目錄**：`ALCA_DATA/browser/<name>/`，屬於主控台帳號，權限 0700。所有 `alca-*` 帳號（包含擁有者自己的 bots）都**讀不到**任何資料目錄，只能透過 shim 操作瀏覽器。
- **skill**：官方 `ego-browser` skill 原封不動裝進共用 skills 目錄；bots 照官方用法操作，shim 對它們是透明的。

### 11.4 實例生命週期（用到才開）

| 項目 | 預設 |
|---|---|
| 啟動時機 | 該使用者的 bot 第一次呼叫 `ego-browser` 時 |
| 閒置關閉 | 10 分鐘沒有任何呼叫（登入狀態存在資料目錄，重開不會掉） |
| 同時開啟上限 | 3 個（16GB 主機）；超過就排隊，最久沒用的實例優先關閉 |
| 冷啟動 | 目標 ≤ 3 秒 |
| 當掉 | 自動重啟一次；再失敗就回報 bot「瀏覽器暫時無法使用」 |

實例的記憶體由 ego lite 決定，不計入平台常駐預算；M0 會量測每個實例的閒置與工作中記憶體，再依結果調整同時開啟的上限。

### 11.5 登入接手

- bot 遇到登入牆時呼叫 ego 的 `task.handOff()`。Browser Broker 收到後發出 `browser.handoff_needed`，推播給擁有者：「研究員需要你登入 xxx.com」。
- 使用者點開後，客戶端顯示**該分頁的遠端畫面**：
  - alca-sessiond 用 CDP 的 `Page.startScreencast` 串流那一個分頁的畫面（約 5–10fps 的 JPEG）；
  - 使用者的點擊與鍵盤輸入用 `Input.dispatch*` 送回去。
  - 手機 PWA 和 Mac App 都能用。
- **只串流單一分頁**，不分享整個桌面，所以看不到別人的實例。【驗證 S1】
- 首次設定：使用者可以在「我 → 瀏覽器」打開自己的實例，用同樣的遠端畫面預先登入常用網站。
- 備援：管理員可以用 macOS「螢幕共享」透過 Tailscale 連上主機。只限管理員，因為會看到整個桌面。

### 11.6 S1 不成立時

| 不成立的項目 | 退路 |
|---|---|
| 無法同時開多個實例，或無法指定資料目錄 | 只開一個實例、每人一個 profile，由 shim 鎖定 profile。隔離變弱，需要管理員明確同意才啟用；否則只有一位指定使用者能用帶登入的瀏覽 |
| 無法把 `ego-browser` 指定連到某一個實例 | 同上 |
| bot 的 JS 在 ego 那一側以主控台帳號執行、且能讀寫硬碟 | 帶登入的瀏覽只開放給一位指定使用者；其他人用不帶登入的實例 |
| 以上任何一項導致多人帶登入瀏覽不可行 | 重新評估方案 A（自製瀏覽器為主），寫成 ADR |

### 11.7 Linux

無頭 Chromium，每人一個 `--user-data-dir`。由 alca-sessiond 的 Linux 版管理。提供一個與 `ego-browser` 介面相近的替代 skill。登入接手同樣用 CDP screencast。

---

## 12. 客戶端與通訊協定

### 12.1 網路與身分

- 伺服器網址：`https://alca.<tailnet>.ts.net`。只在 tailnet 內可達。
- 成員來自不同 tailnet 時，用 Tailscale 的節點分享，把 `alca` 節點分享給他們。
- 每個請求都驗證兩件事：
  1. `Authorization: Bearer <裝置 token>`（256 位元隨機值，伺服器只存雜湊）；
  2. tsnet WhoIs 查到的 tailnet 節點必須等於配對時綁定的節點。
  兩者都對才放行。token 被偷到 tailnet 外也沒用。

### 12.2 配對

| 情境 | 流程 |
|---|---|
| 新成員第一台裝置 | 管理員在 UI 建立成員 → 產生 6 位數邀請碼（10 分鐘有效、最多 5 次嘗試）→ 成員在 PWA 或 Mac App 輸入伺服器網址與邀請碼 → 取得裝置 token |
| 已有裝置，新增裝置 | 在已配對的裝置上按「新增裝置」→ 顯示 6 位數配對碼 → 新裝置輸入 |
| 伺服器第一位使用者 | 伺服器 App 首次設定時建立擁有者帳號，直接在畫面上顯示邀請碼 |
| 撤銷 | 「我的裝置」頁可以撤銷；管理員可以撤銷任何人的裝置 |

裝置 token 的保存：Mac App 存在 Keychain；PWA 存在 IndexedDB。

### 12.3 API

- **REST**（JSON，前綴 `/api/v1`）：`me`、`devices`、`bots`、`rooms`、`rooms/{id}/messages`、`runs`、`tasks`、`files`、`approvals`、`access-requests`、`grants`、`audit`、`usage`、`credentials`、`admin/*`。
- **WebSocket**（`/api/v1/stream`）：每個客戶端一條連線。
  - 伺服器 → 客戶端：事件帶有**每位使用者單調遞增**的 `ev_seq`。
  - 客戶端連上時送 `hello{last_ev_seq}`，伺服器從 event_log 補發遺漏的事件。
  - 斷線超過 7 天就改成全量同步：各房間的最新序號，再分頁拉取。
- **串流合併**：`text.delta` 在伺服器端每 50ms 合併成一包再推送，減少小封包。
- **上傳**：單檔 ≤ 100MB，直接 PUT。超過的大檔留到之後做可續傳上傳。
- **訊息順序**：每個房間有自己的 `seq`；寫入資料庫成功才回確認。客戶端先樂觀顯示（帶 client_id），收到確認後用伺服器的 seq 校正。

### 12.4 推播

| 客戶端 | 方式 |
|---|---|
| Mac App | App 開著時（包含關閉視窗後常駐在選單列）由 Swift 層維持 WebSocket，收到事件發 macOS 原生通知 |
| 手機 PWA | Web Push（VAPID）。iOS 需要先加到主畫面。推播透過 Apple 或 Google 的推播服務送達，**手機的 Tailscale 沒開也收得到通知**；點開後才需要 Tailscale |

推播的事件：
- 核准請求
- 存取請求
- 登入接手
- bot @ 你或 `notify.owner`
- 任務完成或失敗
- 預算警告
- 管理員查詢了你的資料（可關閉）

每人可以設勿擾時段；核准類事件可以設成勿擾時段也照常通知。

### 12.5 網頁 UI（Mac App 與 PWA 共用）

桌面版版面（Mac App，寬螢幕的 PWA 也一樣）：

```
┌────────────┬──────────────────────────────────────┬──────────────────┐
│ 🔍 搜尋      │  # 研究小組（主bot、研究員、工程師）        │ 執行細節 ▾        │
│            │ ─────────────────────────────────────│  研究員 · 執行中   │
│ 我的 bots   │  你：@研究員 整理三家競品的定價             │  ▸ 搜尋 ×3       │
│  ● 主 bot   │  研究員：好的，先查……                     │  ▸ 抓取網頁 ×5    │
│  ○ 研究員   │   ▸ 工具：web_search（3）                │  ▸ 沙盒：無        │
│  ○ 工程師   │  研究員：@工程師 幫我把表格轉成 CSV        │  用量：12k tokens │
│ 群組        │  ┌ 核准請求 ─────────────────────┐    │──────────────────│
│  # 研究小組 │  │ 工程師想執行：pip install pandas │    │ 任務               │
│ 任務        │  │ 等級 R2 → 將在沙盒中執行          │    │  ☐ 競品定價表      │
│ 收件匣 (2)  │  │ [核准] [拒絕] [核准並記住]       │    │──────────────────│
│ 團隊        │  └──────────────────────────────┘    │ 檔案               │
│  王小明的主bot│                                      │  workspace/shared │
│ ⚙ 管理      │  [ 輸入訊息，@ 提及 bot …        ] [↑] │                   │
└────────────┴──────────────────────────────────────┴──────────────────┘
```

手機版：底部頁籤 **對話 / 任務 / 收件匣 / 檔案 / 我**；執行細節改成從訊息往上滑出的面板。

- **收件匣**：核准、存取請求、登入接手、任務完成，集中在這裡處理。
- **團隊**：列出其他成員的主 bot，可以直接發問（訪客問答），也可以瀏覽他們的團隊可見檔案。
- **我**：我的裝置、我的憑證（訂閱登入、API key、Composio）、存取紀錄（誰看過我的資料）、通知設定。
- **管理**（只有管理員看得到）：成員、政策、預算、用量報表、團隊 API key、稽核總覽、伺服器狀態。
- **主 bot 頁**：保留一個「主動」頁籤位置，v1 顯示排程清單（主動式主 bot 延後設計）。

### 12.6 客戶端本地資料

- IndexedDB：最近 30 天的訊息與房間清單，上限 200MB，超過就刪最舊的。
- 離線時唯讀：可以瀏覽與搜尋本地快取；輸入框停用，並顯示「離線」。
- 不在本地保存任何檔案內容；檔案只有在使用者主動下載時才落地。

### 12.7 Mac 操作端 App（Alca.app）

- Swift 外殼 + WKWebView，載入 App 內附的網頁 UI。
- 原生橋接：Keychain（裝置 token）、原生通知、Dock 未讀數、拖放上傳與下載到 Finder、全域快捷鍵叫出輸入框、開機自動啟動、選單列圖示（顯示未讀與待核准數）。
- 關閉視窗後常駐在選單列：釋放 WKWebView 的內容程序，只保留 Swift 層的 WebSocket（目標 ≤ 40MB）。

### 12.8 Mac 伺服器 App（Alca Server.app）

1. **安裝精靈**：檢查前置條件（§3.1），每一項有「修好它」按鈕或說明；安裝 binaries；用 `SMAppService` 註冊 LaunchDaemon（alcad、alca-helper）與 LaunchAgent（alca-sessiond）。
2. **Tailscale 登入**：顯示 tsnet 的登入網址或 QR code。
3. **建立擁有者帳號**，顯示第一組邀請碼。
4. **儀表板**：服務狀態、平台記憶體與 CPU、執行中的 runs 與沙盒、引擎程序、磁碟、最近錯誤。
5. **維護**：查看 log、備份設定與立即備份、還原、更新（alcad、codex 隨 App 更新；Claude Code、沙盒映像依 `version.json` 升級）。
6. 日常的管理功能（成員、政策）**不放在這裡**，放在操作端的「管理」頁，讓管理員可以遠端操作。

---

## 13. 管理、計量與預算

### 13.1 政策（團隊預設 → 個人覆寫）

```json
{
  "allowed_sources": ["own_claude_sub", "own_chatgpt_sub", "own_api", "org_api"],
  "allowed_models": ["claude-*", "gpt-*"],
  "monthly_budget_usd": 50,
  "chain_budget_usd": 2,
  "max_concurrent_runs": 2,
  "features": { "sandbox": true, "browser": true, "composio": true, "guest_qa": true },
  "guest_qa_daily_quota": 20,
  "risk_overrides": [],
  "retention": { "run_logs_days": 30 }
}
```

### 13.2 LLM Proxy（只用於 API 模式）

- 監聽 `127.0.0.1:7781`。路徑前綴對應供應商：`/anthropic`、`/openai`、`/openrouter`，其他相容 API 可以再加。
- 處理流程：
  1. 驗證 run token，查出（使用者、bot、執行、憑證）；
  2. 檢查預算；
  3. 換上真正的 API key，轉發出去；
  4. 串流回應時直接轉送；
  5. 讀取最後的 usage 欄位，記錄 tokens 與費用（價格表可以在管理頁編輯）。
- 預算：
  - 達 80% 推播警告給本人與管理員；
  - 達 100% 拒絕請求，回傳引擎看得懂的錯誤訊息：「本月預算已用完，請聯絡管理員」，bot 會把這句話轉告使用者。
- 訂閱模式不經過 Proxy（也不應該經過），所以只記錄執行次數與時間。管理員可以對訂閱用戶設「每日執行時數上限」。

### 13.3 用量報表

依人、bot、日、憑證來源、模型分組。顯示 tokens、費用、執行次數、訪客問答次數、沙盒使用時間。資料來自 `usage` 表，每日彙總。

---

## 14. M0 待驗證假設

以下假設若不成立，會改變架構。**M0 必須逐一用小程式實測**，結論寫回本文件。

| # | 假設 | 驗證方法 | 不成立時的替代方案 |
|---|---|---|---|
| **S1** | ① ego lite 能同時開多個實例，各自指定資料目錄；② `ego-browser` 能被指定連到某一個實例；③ bot 寫的 JS 在 bot 自己的系統帳號底下執行（或至少碰不到硬碟上別人的資料目錄）；④ 能對單一分頁做 CDP screencast 與輸入；⑤ 每個實例的記憶體與冷啟動時間 | 兩個測試帳號、兩個實例：用 bot 的 JS 嘗試連到另一個實例、讀另一個資料目錄；量測 10 次開關 | 見 §11.6 |
| **S2** | Apple container 能由 LaunchAgent 控制；冷啟動 ≤ 2 秒；APFS 複本能以 virtiofs 掛載；資源上限有效；銷毀乾淨 | 連續開關 100 次，量時間並檢查殘留 | 改用每次執行一個 macOS 原生沙盒（sandbox-exec）+ 臨時帳號，隔離較弱，但仍可擋檔案存取 |
| **S3** | Claude Code 能雙向 stream-json、`--resume`、`--permission-prompt-tool`；訂閱 token 能以非互動方式取得並放進環境變數；每個系統帳號設定互不干擾；量測記憶體 | 兩個帳號同時跑、互相 resume | 訂閱登入改為由使用者在自己的 Mac 跑 `claude setup-token` 後貼上 |
| **S4** | Codex app-server 在 `untrusted` 模式下會把指令送出核准請求；自訂 provider 能指向本機 Proxy；`--device-auth` 可遠端完成；thread 能續接 | 以契約測試錄下協定 | 改用 `codex exec --json`，每次回合一個程序（較慢，但介面穩定） |
| **S5** | tsnet 在 Mac 上穩定；iOS 主畫面 PWA 的 Web Push 能從 `*.ts.net` 網域訂閱；跨 tailnet 的節點分享可行 | 實機測試 | 改用宿主機的 Tailscale App + `tailscale serve` |
| **S6** | Composio MCP 能經本機代理轉發並注入金鑰；能從工具的中繼資料判斷讀或寫 | 實測 10 個常用 toolkit | 對無法判斷的 Composio 工具一律當 R3 |

---

## 15. 主要流程

### F1 首次安裝
1. 下載 Alca Server.app 並打開，精靈逐項檢查前置條件，引導修正。
2. 安裝元件、註冊服務；alcad 啟動，顯示 Tailscale 登入網址；管理者完成登入。
3. 建立擁有者帳號：alca-helper 建立 `alca-<owner>` 系統帳號與家目錄。
4. 顯示邀請碼；擁有者在自己的 Mac 打開 Alca.app，輸入網址與邀請碼完成配對。
5. 擁有者在「我」頁設定憑證；系統自動建立他的主 bot。

### F2 新增成員與配對手機
1. 管理員在「管理 → 成員」新增成員，設定政策，取得邀請碼。
2. 成員在手機安裝 Tailscale 並登入團隊 tailnet（或接受節點分享）。
3. 用 Safari 打開 `https://alca.<tailnet>.ts.net`，加到主畫面。
4. 打開 PWA，輸入邀請碼 → 取得裝置 token → 允許推播。
5. 之後要配對 Mac：在手機按「新增裝置」→ Mac 輸入配對碼。

### F3 跟 bot 對話（最常見的路徑）
1. 使用者在 dm 送出訊息 → Gateway 驗證 → Messaging 寫入（seq=n）→ 回確認。
2. `message.created` → Orchestrator 判斷要觸發哪個 bot → 檢查併發上限 → 建立 run（queued → starting）。
3. Engine Layer 依 §6.1 選引擎；Context Builder 產生 AGENTS.md 和輸入；Vault 發出 run token。
4. 有熱程序就直接送輸入；沒有就請 alca-helper 以 `alca-<name>` 啟動引擎，並 `--resume`。
5. 引擎事件經正規化後串流：
   - Gateway 每 50ms 合併推給客戶端；
   - Messaging 把最終文字落地成訊息；
   - 工具呼叫存成可折疊的 tool 訊息。
6. 回合結束 → run 狀態 completed，寫入用量 → 引擎程序閒置 120 秒後回收。

### F4 群組 @ 與 bot 互相呼叫
1. 使用者在群組寫「@研究員 查三家競品定價，查完交給 @工程師 做成表」。
2. 研究員被觸發（chain 第 1 跳），完成後輸出「@工程師 資料在 workspace/shared/pricing.md」。
3. Orchestrator 解析到 @工程師，檢查鏈的上限後觸發（第 2 跳）。工程師讀到新訊息後開始工作。
4. 任何上限被觸發時，該鏈停止，貼出系統訊息與「繼續」按鈕。

### F5 主 bot 分派
1. 主 bot 呼叫 `task.delegate(工程師, "做 CLI 原型", …, files=[spec.md])`。
2. 建立 task 與 task 房間；若有程式專案，就開 git worktree。工程師以 task 房間啟動。
3. 主 bot 的回合結束（parked），UI 顯示「等待 1 個子任務」。
4. 工程師完成 → `task.completed` → 原房間貼出結果卡片 → 主 bot 被觸發續跑、彙整。

### F6 風險操作進沙盒
1. 工程師（Codex）想執行 `pip install pandas`。
2. app-server 送出核准請求 → 轉接器 → Policy 判斷為 R2 → 回覆拒絕並提示「請改用 sandbox.exec」。
3. 工程師呼叫 `sandbox.exec("pip install pandas && python convert.py")`。
4. Sandbox Manager：clonefile 工作目錄 → 請 alca-sessiond 建立容器並掛載 → 執行 → 回傳輸出。
5. 工程師呼叫 `sandbox.apply(["out/table.csv"])` → 差異檢查通過 → 寫回工作區 → 寫入稽核。
6. 執行結束 → 銷毀容器、刪除複本。

### F7 對外動作在手機核准
1. 主 bot 想用 Composio 寄信給客戶。
2. Connectors 代理判斷是寫入動作 → Policy 判斷為 R3 → 建立核准 → 推播到手機。
3. 3 分鐘內核准：工具呼叫直接放行並繼續。
4. 超過 3 分鐘：執行 parked；之後核准時，產生一次性放行券 → 主 bot 續跑 → 重新寄信時比對指紋並放行。

### F8 問別人的主 bot
見 §10.2。

### F9 跨人取檔
見 §10.3。

### F10 管理員查詢
1. 管理員在「團隊」點某成員 → 「以管理員身分查詢」→ 開 `admin_query` 房間。
2. 被查者的主 bot 以唯讀模式回答。
3. 每個問題寫入稽核 → 被查者的「存取紀錄」頁即時出現（若有開推播，也會收到通知）。

### F11 瀏覽器任務與登入接手
1. 研究員呼叫 `ego-browser`（shim）→ alca-sessiond 取得呼叫者身分 → 該使用者的 ego lite 實例沒開就先啟動 → 只接到這個實例 → 建立 task space → 執行。
2. 遇到登入牆 → `handOff()` → 推播「研究員需要你登入 xxx.com」。
3. 使用者在手機點開 → 看到該分頁的遠端畫面 → 登入 → 按「交還給 bot」→ bot 繼續。
4. 之後 10 分鐘沒有任何瀏覽器呼叫，該實例自動關閉；登入狀態保留在資料目錄。

### F12 預算用完
1. Proxy 檢查後發現某成員本月已用 100% → 拒絕並回傳說明。
2. bot 把錯誤轉告使用者；使用者與管理員都收到推播。
3. 管理員可以在管理頁臨時加額度，或改成允許使用個人訂閱。

### F13 客戶端離線再上線
1. 離線時，PWA 或 Mac App 顯示本地快取（唯讀）。
2. 恢復連線：送出 `hello{last_ev_seq}` → 伺服器補發事件 → 各房間補齊訊息 → 恢復可輸入。

### F14 伺服器重啟
1. launchd 重啟 alcad → 載入資料庫 → 把所有 running、starting 的執行標記為 interrupted。
2. 引擎程序因為 stdin 關閉而結束；alca-sessiond 清掉殘留的沙盒。
3. 客戶端重連後看到「已中斷」標記，可以按「續跑」（用 `--resume`）。

### F15 設定訂閱登入
1. 使用者在「我 → 憑證」選「ChatGPT 訂閱」→ alcad 以使用者帳號跑 `codex login --device-auth` → 客戶端顯示網址與代碼。
2. 使用者在任何瀏覽器完成授權 → auth.json 寫入該帳號 → 狀態顯示「已連接」。
3. Claude 訂閱流程類似（§6.6，【驗證 S3】）。

---

## 16. 失敗模式與恢復

| 失敗 | 偵測 | 處理 |
|---|---|---|
| 引擎程序當掉 | 程序非預期結束 | 執行標記 failed，顯示 stderr 摘要；可一鍵重試（resume） |
| 引擎卡住不輸出 | 5 分鐘沒有任何事件 | 送 interrupt；30 秒後強制結束；標記 failed |
| 訂閱額度用完或登入過期 | 引擎回傳的錯誤樣式 | 執行失敗，推播「請重新登入」或「額度已用完」；若政策允許，提示可以改用統一後端 |
| API 供應商故障 | Proxy 收到 5xx 或逾時 | 指數退避重試 2 次；再失敗就讓引擎看到錯誤 |
| 沙盒殘留 | alca-sessiond 每 5 分鐘對帳 | 銷毀資料庫裡沒有對應執行的容器 |
| 磁碟快滿 | 剩餘 < 10% | 推播給管理員；暫停新的沙盒；提早清理執行紀錄 |
| SQLite 損毀 | 啟動時做 integrity check | 停止服務，在伺服器 App 引導從最近的備份還原 |
| 某人的 ego lite 實例當掉 | shim 連不到 | alca-sessiond 重新啟動該實例一次；仍失敗就讓 bot 看到「瀏覽器暫時無法使用」；不影響其他人的實例 |
| 瀏覽器實例數已達上限 | alca-sessiond | 關閉最久沒用的實例；都在使用中就排隊，bot 看到「等待瀏覽器」 |
| 主機斷電 | — | 開機自動登入 → 服務自動啟動 → F14 |
| tailnet 斷線 | tsnet 狀態 | 伺服器 App 顯示紅燈；客戶端顯示離線（唯讀） |

---

## 17. 安全模型

### 17.1 要保護什麼
1. 每個人的私人檔案、記憶、聊天。
2. 憑證：訂閱 token、API key、Composio key、裝置 token。
3. 對外動作的發出權：寄信、發文、推送程式碼、付款。
4. 主機本身。

### 17.2 威脅與對策

| 威脅 | 對策 |
|---|---|
| bot 被網頁、文件裡的 prompt injection 操縱，試圖外洩別人的資料 | 系統帳號隔離（讀不到）；跨人只能走 `team.ask`（只含團隊可見內容）或 `files.request`（需要人類同意）；可見度與授權只能由人類操作 |
| bot 被操縱去做對外動作 | R3 需要人類核准；攔截點在 Proxy 與 Broker，不依賴引擎 |
| bot 執行惡意程式 | R2 一律進沙盒；沙盒只掛複本；寫回時檢查 |
| 透過瀏覽器 cookie 跨人 | 每人一個獨立的 ego lite 實例與資料目錄；shim 只接到呼叫者自己的實例；bots 讀不到任何資料目錄【驗證 S1】 |
| 偷到裝置 token | token 綁定 tailnet 節點；可撤銷；只在 tailnet 內可達 |
| 引擎程序讀到 API key | 引擎只拿到 run token；真 key 只存在 Vault 與 Proxy 的記憶體中 |
| 管理員濫用 | 管理員可以讀取，但無法隱藏：稽核雜湊串鏈，且被查者即時可見 |
| 訂閱違反條款 | 訂閱只用於本人的 bots、由官方 CLI 執行；統一後端只用 API key |
| 主機被入侵 | 對外只開 tsnet；root 程序只有一個極小的 helper；機密加密保存，金鑰在 Keychain |

### 17.3 run token 與裝置 token 的權限邊界

| 能力 | 裝置 token（人類） | run token（bot） |
|---|:-:|:-:|
| 發訊息、讀自己的房間 | ✓ | ✓（限擁有者的房間） |
| 核准、拒絕、授權、撤銷 | ✓ | — |
| 改可見度、政策、憑證、persona | ✓ | — |
| 分派、問人、申請檔案、沙盒 | ✓（UI） | ✓（MCP） |
| 管理功能 | 管理員 ✓ | — |

---

## 18. Repo 結構

```
Alca-bots/
├── docs/                      GOALS.md、ARCHITECTURE.md、ADR（之後的架構決策紀錄）
├── server/                    Go module
│   ├── cmd/
│   │   ├── alcad/
│   │   ├── alca-helper/
│   │   └── alca-sessiond/
│   ├── internal/
│   │   ├── gateway/  identity/  messaging/  orchestrator/
│   │   ├── engine/ (claudecode/, codex/, context/)
│   │   ├── mcp/  policy/  access/  files/  vault/  llmproxy/
│   │   ├── connectors/  sandbox/  browser/  scheduler/  notify/  admin/
│   │   └── store/ (sqlite、migrations、backup)
│   └── pkg/protocol/          客戶端 API 與 WS 事件的型別（同時產生 TS 型別給 web/）
├── web/                       Preact UI；同一份建置供 PWA 與 Mac App 使用
├── apps/macos/
│   ├── AlcaServer/            Mac 伺服器 App（SwiftUI）
│   └── Alca/                  Mac 操作端（Swift + WKWebView）
├── sandbox/                   沙盒映像定義
├── skills/                    平台內建 skills（例如 alca-platform 的使用說明）
└── spikes/                    M0 驗證程式（不進產品）
```

模組邊界在程式碼上的落實：`internal/` 底下每個套件只匯出介面；套件之間不准匯入對方的 store 子套件；用 CI 的 import 規則檢查。

---

## 19. 留給實作者決定的事

這些事不影響架構，實作時自行決定，**但決定後要寫成 ADR 放在 `docs/adr/`**：

- Go 的具體套件選擇（SQLite 驅動、WebSocket、MCP SDK），直接相依 ≤ 15 個。
- R0 到 R4 的具體指令樣式表。
- 價格表的初始值與更新方式。
- UI 的視覺設計（顏色、字體、圖示）。
- 沙盒基礎映像的具體內容。
- event_log、run 紀錄的壓縮格式細節。
- 合併推送的確切間隔（50ms 是起點）。
- 備份的目的地類型（外接硬碟、NAS、雲端儲存）。
