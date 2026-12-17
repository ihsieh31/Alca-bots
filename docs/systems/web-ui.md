# 系統：Web UI

> 程式碼：`web/`　產出：PWA（由 gateway 提供）與伺服器主機上 Mac App 內附的同一份建置

## 手機優先的第一條路徑

M1 用同一份 Web UI 在 iPhone Safari 完成「開通 → 送出 → 查看／取消／續跑」，也包含成員管理（擁有者與管理員新增、停用成員、發開通碼）、訂閱登入與收件匣。`sync/` 包裝同源 session、REST、HTTP 串流與回到前景的補查，將持久資料和未完成的文字預覽分開；實作依 [手機 Web 契約](../contracts/client-api.md#m1-的手機-web-契約)。從執行卡片開啟請求時會帶來源 run，收件匣從成員名單選對象，核准後收件者下載並返回原工作。不逐房掃描：對話列表直接使用 /rooms 的批次摘要，收件匣用 /runs/{id} 定位尚未載入的來源房間。需要安裝、推播、增量重播或離線歷史時，再沿用下列結構加入對應能力。

## 職責
所有使用者介面，也是成員唯一的入口（[D19](../DECISIONS.md)）。同一份程式在手機和成員的 Mac 上是 PWA，在伺服器主機上被 Alca.app 載入。

## 技術
Preact + Signals + Vite；CSS 用原生 CSS 變數與少量工具類；圖示用內嵌 SVG。
效能預算：首次載入 gzip 後 ≤ 200KB；之後 ≤ 50KB；路由切換 ≤ 100ms。

## 內部分層

```
web/src/
├── app/          路由、版面（桌面三欄、手機底部頁籤）、全域狀態初始化
├── features/     依功能切分，每個功能一個資料夾
│   ├── chat/         房間列表、對話、輸入框、@ 補全、串流顯示、工具摺疊、卡片
│   ├── tasks/        任務與分派樹
│   ├── inbox/        核准、存取請求、登入接手、任務完成
│   ├── files/        我的檔案、團隊可見、inbox、上傳下載
│   ├── team/         成員與主 bot、訪客問答、對方的團隊可見檔案
│   ├── me/           裝置、憑證、連線、通知、規則、存取紀錄、用量、瀏覽器預先登入
│   ├── bots/         bot 管理、persona、排程（主 bot 的「主動」頁籤位置）
│   ├── handoff/      登入接手的遠端分頁畫面
│   └── admin/        成員、政策、預算、價格、團隊憑證、工具分類、稽核、用量報表
├── sync/         唯一和伺服器說話的地方：REST 客戶端、即時串流（M1 用 fetch 串流，M5 加 WebSocket）、event_log 補齊、IndexedDB 快取
├── protocol/     由 server/pkg/protocol 產生的型別
├── bridge/       原生能力介面：web.ts（PWA）、macos.ts（Mac 外殼）
├── ui/           共用元件（按鈕、清單、卡片、對話框、Markdown 顯示）
└── sw/           Service Worker：快取 App 殼、Web Push
```

**分層規則**：
- `features/*` 透過 `sync` 讀寫資料，透過 `bridge` 使用原生能力，透過 `ui` 組畫面。
- 功能之間共用的東西放到 `ui` 或 `sync`。
- 每個功能資料夾可以單獨刪掉而不影響其他功能的建置。

## sync：資料與即時同步
- **狀態**：每種資源一個 Signal store（rooms、messages by room、runs、approvals、…），由 sync 寫入，features 讀取。
- **即時（M1）**：用同源 `fetch` 讀 `GET /api/v1/stream` 的 NDJSON 串流，cookie 自動帶上；斷線就重連，收到 `ready` 後重讀訊息、run 與收件匣的快照（[Client API](../contracts/client-api.md#m1-的手機-web-契約)）。
- **即時（完整平台）**：一條 WebSocket；收到事件更新對應 store。
- **補齊（完整平台）**：送 `hello{last_ev_seq}`；收到 `resync_required` 時重新抓取房間列表與各房間最新一頁。
- **樂觀送出**：訊息先以 `client_id` 顯示為「送出中」，收到提交確認的 ID 與 seq 後立即合併該訊息；即使下一次歷史讀取失敗，也不會讓已送達的訊息消失。伺服器快照仍可更新顯示資料。房間預設只讀最新一頁，按「載入較早訊息」以最早已載入的 seq 作排他游標，並保留閱讀位置。
- **快取**：IndexedDB 存最近 30 天的訊息與房間列表，上限 200MB，依最後使用時間清除；離線時從快取顯示，輸入框停用並顯示「離線」。

## 版面
桌面（Mac 的網頁 App、寬螢幕 PWA、伺服器上的 Mac App）：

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

手機：底部頁籤 **對話 / 任務 / 收件匣 / 檔案 / 我**；執行細節從訊息上滑出；管理在「我」頁內（管理員可見）。

## PWA
- `manifest.webmanifest`：名稱、圖示、`display: standalone`。
- Service Worker：快取 App 殼（版本化）；處理 Web Push，點擊通知開啟對應頁面（收件匣、房間、接手畫面）。
- iOS：引導使用者「加入主畫面」後才開放推播設定（iOS 16.4 以上）。
- macOS：引導使用者在 Safari 用「檔案 > 加入 Dock」（macOS 14 以上），並在網頁 App 裡、而不是在 Safari 裡允許通知，Dock 圖示才會顯示未讀數。Safari 16 以上的一般分頁也能收 Web Push，作為不加入 Dock 時的退路。Chrome、Edge 也可以把網址安裝成 App。
- 網頁版沒有 Mac App 的選單列圖示、全域快捷鍵與關窗後常駐；推播與未讀數照常。
- 首次開啟：輸入伺服器網址與配對碼。

## 建置
- `make web`：產出 `web/dist/`。
- gateway 以 `embed` 內含 `web/dist/` 提供 PWA；伺服器主機上的 Mac App 建置時複製同一份 `web/dist/` 進 App bundle。

## 驗收重點
- 效能預算在 CI 以 bundle 大小檢查。
- `npm --prefix web run test:web` 執行手機與桌面 Playwright 套件；離線 CI 已安裝另一份 Chromium 時，可設定 `ALCA_PW_CHROMIUM` 指向其執行檔。假後端驗證網頁行為，Mac 與 iPhone 實測另走 `make verify-host`。
- 離線、重連、樂觀送出有端到端測試（Playwright）。
- 手機與桌面版面都有截圖測試。
