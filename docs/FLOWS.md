# 端到端流程

每條流程標出經過的模組，作為整合測試的劇本。模組名稱見 [ARCHITECTURE §4](./ARCHITECTURE.md#4-模組地圖)。

---

## M0、M1 先驗的流程

- **M0**：真 Mac 以合成資料跑選用引擎的唯讀回合、取消、續接；用真 iPhone 從該台 Mac 的私有 HTTPS 讀回合結果。
- **M1**：擁有者經 control 建立並開通手機 Web，擁有者或管理員在 Web 新增成員、由 helper 佈建帳號並發開通碼（F1/F2，M1 不經 Server App 與 tsnet）；每位成員送工作、看結果、取消、重連與手動續跑（F3/F13/F14）；成員之間走使用者自己提出、對方選檔、本人下載並回原工作的 F9，重啟後在收件匣補查交付。[主機設定](./systems/server.md#m1-的部署) 與 [手機協定](./contracts/client-api.md#m1-的手機-web-契約) 定義目前的實作。bot 自動等待、授權類型與推播在 M4 驗完整路徑。

## F1 首次安裝
1. **Server App** 檢查前置條件、安裝元件、註冊服務。
2. **alcad** 啟動 → **control** `bootstrap.tailnet_login` 回傳登入網址 → 管理者完成 Tailscale 登入 → **gateway** 上線。
3. `bootstrap.create_owner` → **identity** `CreateUser`（**host** 經 helper 建立 `alca-<owner>`）→ `user.created` → **files** 建家目錄、**bots** 建主 bot → **identity** `IssuePairCode(invite)`。
4. 擁有者在伺服器主機的 Mac App，或任一裝置的網頁版，輸入網址與邀請碼 → **gateway** `/pair` → **identity** `Pair`。
5. 擁有者在「我 → 憑證」設定訂閱或 API key（F15）。

## F2 新增成員與配對手機
1. 管理員：「管理 → 成員 → 新增」→ **identity** `CreateUser` → 設政策（**governance**）→ 取得邀請碼。
2. 成員在手機安裝 Tailscale、加入團隊 tailnet（或接受節點分享）。
3. Safari 開 `https://alca.<tailnet>.ts.net` → 加入主畫面 → 開啟 PWA → 輸入邀請碼 → 取得裝置 token。
4. 允許推播 → **notify** `Subscribe`。
5. 之後配對 Mac：手機「新增裝置」→ 配對碼 → Mac 的 Safari 開同一個網址 →「檔案 > 加入 Dock」→ 從 Dock 開啟 → 輸入配對碼 → 在網頁 App 裡允許通知 → **notify** `Subscribe`。

## F3 跟 bot 對話
1. 使用者送出訊息 → **gateway** → **messaging** `Post`（seq=n，解析 @）→ 提交後回確認，並發 `message.created` 喚醒。
2. **orchestrator** 向 **messaging** `Responders` 取得要回應的 bot → 以游標補查已提交訊息、保存各 run 的觸發序號 → 依併發上限（**governance**）排程。
3. **identity** 發 run token → **contextpack** `Build` → **engine** `Plan`（**credentials**、**governance**）→ `Start`（**host** 以 `alca-<name>` 啟動或沿用熱程序）。
4. 引擎事件 → **orchestrator** 轉成 `run.event` → **gateway** 每 50ms 合併推送。
5. 回合結束 → **messaging** 寫入最終文字與工具摘要 → **governance** 記用量 → 程序閒置 120 秒後回收。

## F4 群組 @ 與 bots 互相呼叫
1. 「@研究員 查三家競品定價，查完再把資料交給工程師」→ **messaging** 先觸發明確提到的研究員。
2. **orchestrator** 觸發研究員（鏈第 1 跳）→ 完成後輸出「@工程師 資料在 workspace/shared/pricing.md」→ 觸發工程師（第 2 跳）。
3. 達到任一迴圈上限 → `chain.halted` → 系統卡片與「繼續」按鈕 → **notify** 通知擁有者。

## F5 主 bot 分派
1. 主 bot 呼叫 `task.delegate` → **mcp** → **orchestrator** `Delegate` → **bots** `CheckDelegation`、深度檢查（上限來自 **governance**）→ 建 task 與 task 房間 → 觸發工程師（有程式專案時 **contextpack** 向 **files** 取得 worktree 當工作目錄）。
2. 主 bot 的工具呼叫回覆「已分派 #task」→ 回合結束（parked）。
3. 以 task ID 保存各子任務的終態。若主 bot 要彙整一批並行任務，先記下等待的 task IDs 及失敗或逾期的處理方式；集合達到判準後，按等待代次只排一次續跑，帶入各結果或個別中斷原因。

## F6 風險操作進沙盒
1. 工程師（Codex）要執行 `pip install pandas` → app-server 送核准請求 → **engine** → **policy** `Decide` = R2 sandbox → 回覆「請改用 sandbox.exec」。
2. 工程師呼叫 `sandbox.exec(...)` → **mcp** → **sandbox** `Exec`：**files** `Clone` 工作目錄 → **host** 經 sessiond 建容器 → 執行 → 回傳輸出。
3. `sandbox.apply(["out/table.csv"])` → 差異檢查 → 寫回 → 變更摘要卡片 → **audit**。
4. 執行結束 → `run.state_changed` → **sandbox** 銷毀容器與複本。

## F7 對外動作在手機核准
1. 主 bot 從工具目錄看到 gmail toolkit → `tool.search("寄信")` → `tool.describe(["GMAIL_SEND_EMAIL"])`（**connectors** `Describe`）→ `tool.call` → **mcp** 轉接 → **connectors** `Classify` = write → **policy** `Decide` = R3 ask → `Ask` → `approval.requested`。
2. **orchestrator** 貼核准卡片；**notify** 推播到手機。
3. 3 分鐘內核准 → `Wait` 返回 → 轉發到 Composio → **audit**。
4. 超過 3 分鐘 → 回覆「已送出 #apr」→ parked → 之後核准 → 放行券 → **orchestrator** 續跑 → bot 重送 → `Decide` 依放行券放行。

## F8 問別人的主 bot
1. A 的 bot 呼叫 `team.ask(B, 問題)` → **mcp** → **sharing** `AskMainBot`。
2. **sharing** 檢查功能開關與配額 → **files** `PrepareGuestDir(B)` → `GuestRunner.RunGuest`。
3. **orchestrator** 以 guest 模式執行 B 的主 bot（`_alca_guest`、B 的引擎與憑證、新 session）→ **contextpack** 帶入團隊可見內容。
4. 回答寫入 guest 房間（A、B 可見）並回傳給 A；需要私人內容時 B 的主 bot 呼叫 `guest.needs_consent` → 轉為 F9。
5. 刪除臨時目錄、**audit**、**governance** 記用量（B 名下、用途 guest）。

## F9 跨人取檔

M1 只做 [人請、人批、人下載](./DELIVERY.md#4-成員之間人請人批人下載)。下面是完整平台的版本（M4）；其中第 3 步的自動續跑要先另寫設計，解決「請求已建立、run 還沒記下在等哪個請求」時重啟的接回問題，再加入：
1. A 的 bot 呼叫 `files.request(B, "Q3 報告", reason)` → **sharing** `RequestFiles` → `access.requested` → **notify** 推播給 B。A 的 bot 收到「已送出 #req」並結束回合。
2. B 在收件匣勾選檔案、選授權方式（單次／限時／長期）→ **sharing** `DecideRequest`。
3. **files** `Deliver` 到 A 的 `inbox/B/<req>/` → **sharing** 提交交付與稽核收據 → `access.resolved` 喚醒 **orchestrator** 補查，從持久等待意圖排入後續工作，帶入已授權的交付參照。
4. 限時或長期授權期間，A 的 bots 用 `files.fetch` 直接取檔（每次 **audit**）。

## F10 管理員查詢
1. 管理員在「團隊」選成員 →「以管理員身分查詢」→ **gateway** → **sharing** `AdminQuery`（檢查 `admin.read`、寫 **audit**）→ `AdminRunner.RunAdmin` → **orchestrator** 以 admin_query 模式、唯讀執行。
2. 每個問題與每次檔案瀏覽 → **audit** → `audit.appended` → 被查者的「存取紀錄」即時更新，依設定推播。

## F11 瀏覽器任務與登入接手
1. 研究員執行 `ego-browser`（shim）→ `browser.sock` → **mcp** 驗證 uid 與 run token → **browser** `Attach` → 該成員的 ego lite 實例沒開就經 **host**（sessiond）啟動 → 回傳轉接資訊 → shim 執行。
2. 遇到登入牆 → `handOff()` → **browser** `StartHandoff` → `browser.handoff_needed` → **notify** 推播。
3. 使用者點開 → **gateway** 接手 WS → **browser** `OpenHandoffStream`（sessiond 分頁 screencast）→ 登入 → 「交還給 bot」→ `browser.handoff_done` → **orchestrator** 續跑。
4. 10 分鐘沒有呼叫 → **browser** `Reap` 關閉實例；登入狀態保留在資料目錄。

## F12 預算用完
1. 引擎呼叫模型 → **llmproxy** → **governance** `CheckBudget` = blocked → 回傳供應商格式的錯誤。
2. 引擎把錯誤告訴 bot，bot 轉告使用者；`budget.threshold` → **notify** 通知本人與管理員。
3. 管理員在「管理 → 政策」加額度，或允許改用個人訂閱 → `policy.changed` → 立即生效。

## F13 客戶端離線再上線
1. 離線：Web UI 從 IndexedDB 顯示快取，輸入框停用。
2. 上線：`hello{last_ev_seq}` → **gateway** 從 event_log 補發 → `ready` → 恢復輸入。

## F14 伺服器重啟
1. **store** 開啟 SQLite；**orchestrator** 先補查未排程的已提交訊息、已有最終訊息但未標完成的 run。**sharing** 補做還沒公開的交付、清掉沒核准的暫存區，收件匣按持久狀態補回；機器交接啟用後再補查 parked 的等待意圖與已完成請求。
2. `queued` 繼續排程；執行中但沒有最終訊息的 run 先確認舊程序已停，再標 interrupted 讓人續跑。取消中的 run 繼續收尾。後期啟用 sandbox、browser 時，各自對帳與清理。
3. 客戶端重連以持久狀態更新畫面；使用者可對「已中斷」的 run 點「續跑」。M1 的故障情境見 [TESTING](./TESTING.md#m1-必測案例)。

## F15 設定訂閱登入
1. 「我 → 憑證 → ChatGPT 訂閱」→ **credentials** `StartSubscriptionLogin` → **host** 以成員帳號執行 `codex login --device-auth` → 客戶端顯示網址與代碼。
2. 使用者在任何瀏覽器授權 → `auth.json` 寫入成員的 `CODEX_HOME` → 狀態「已連接」。
3. Claude 訂閱：`claude setup-token` 流程，授權後貼回代碼 → token 存入 **vault**（依 S3 的實測登入方式）。
