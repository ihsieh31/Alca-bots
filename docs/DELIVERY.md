# 交付計畫：多人架構從 M1 開始

M1 就是給整個團隊用的版本：帳號、各自的 OS 帳號、資料擁有者與權限邊界，第一天就照最終設計寫，不先做單人版再把多人塞回去（[D23](./DECISIONS.md)）。[STAGES](./STAGES.md) 列各階段範圍、M0 必要檢查與[「一次做好」的規則](./STAGES.md#一次做好不是一次做完)，[GOALS §9](./GOALS.md#9-里程碑) 是完成判準，[TESTING](./TESTING.md#m1-必測案例) 列必測案例；本頁說明怎麼做。

## 1. 路線

| 階段 | 做什麼 | 細節 |
|---|---|---|
| **M0 探路** | 在 `spikes/`、`verify/` 驗一個真引擎的唯讀回合、取消、續接，加上真手機經 tailnet HTTPS 讀到結果。不建 `server/`。 | [M0 必要檢查](./STAGES.md#m0-必要檢查) |
| **M1 團隊派工** | 擁有者開通主機與第一批成員。每位成員有自己的 OS 帳號、自己的 worker、主 bot、房間與唯讀工作區；在手機送「看這份 diff，找出需要修的三點」，離開頁面再回來看、取消或續跑。成員之間可以「人請、人批、人下載」交換檔案。 | 下面 §2–§4；[主機設定](./systems/server.md#m1-的部署)、[Client API](./contracts/client-api.md#m1-的手機-web-契約) |

需要寫入而不只是 review 時，另提供擁有者可檢視的暫存區或工作樹（files 建立、contextpack 接上 run、UI 顯示差異、由人套回）。寫入能力另外驗證，不擋手機派工這條路。

## 2. M1 就放進去的多人部分

這些是多人架構最難事後補的部分，M1 就照最終設計做。表的右欄是之後的階段會在旁邊加的東西。左欄大多屬於[核心機制](./STAGES.md#核心機制)，改動既有行為要先經使用者核准；其餘部分照[「一次做好」的規則](./STAGES.md#一次做好不是一次做完)在同一個 PR 改完。

| 部分 | M1 做到的最終形狀 | 之後只加什麼 |
|---|---|---|
| **身分與角色**（identity） | `users` 有角色（owner、admin、member）、對應的 OS 帳號與 uid、狀態（provisioning、active、disabled）。擁有者由主機的 control socket 建立；擁有者或管理員在 Web 新增成員、發一次性開通碼、停用成員；成員管理自己的裝置。能力表照 [identity](./modules/identity.md#運作方式) 的最終版本，M1 只接上已有操作的能力。 | M2 的 run token（bot 呼叫平台工具）；M4 才用到 `admin.read` |
| **OS 帳號佈建**（host `Accounts`、`alca-helper`） | `alca-helper` 是唯一的 root 程序，M1 就上線。新增成員時由它建立 `alca-<name>`、家目錄 0700 與 `_alca` 的 ACL、worker 的 socket 目錄與啟動設定；停用時停 worker、鎖帳號。管理者不用手動跑 `sysadminctl`、寫 LaunchDaemon 或在設定檔登記成員。 | M4 用同一方法建 `_alca_guest`；M5 加 `alca-sessiond` |
| **以成員身分執行**（host `Spawner`、成員 worker） | 每位成員的引擎、登入指令都由自己的 `alcad worker` 開，worker 以該成員的 uid 執行。worker 用到才由 helper 啟動，閒置 120 秒退出，所以閒置時主機上沒有成員程序。coordinator 經 socket 派工，雙方互驗 uid（[rpc](./contracts/rpc.md#成員-worker)）。 | M2 的工作樹、M5 的沙盒與瀏覽器都沿用同一個 worker |
| **每筆資料都有擁有者** | 房間、訊息（經房間）、run 與嘗試、輸入快照、bot、工作區登記、請求、交付與收據都帶擁有者。查詢一律由 principal 經擁有模組授權；無權讀的資源回「不存在」。擁有者與管理員的角色在 M1 也讀不到別人的房間或檔案。 | M4 的管理員查詢（`admin.read`，每次寫稽核） |
| **兩層權限邊界** | OS 層：各自的 uid、家目錄 0700、worker socket 0750、worker 只碰自己帳號的工作區。應用層：裝置 session → principal → 擁有模組授權。兩層都在 M1 的真機案例驗（[P2、P3](./TESTING.md#m1-必測案例)）。 | — |
| **憑證**（credentials、vault） | 成員在 Web 上自己完成選定引擎的訂閱登入：登入指令由該成員的 worker 執行，取得的 token 存 vault，執行時由 credentials 交給引擎。管理員看不到、也代替不了成員的登入。 | M3 的 API key、團隊憑證與 llmproxy |
| **政策與用量**（governance） | `policies` 是團隊預設加個人覆寫，`Effective` 合併。M1 讀 `allowed_sources`、`max_concurrent_runs`、`run_limits`；全域上限在 `alca.toml`。`RecordUsage` 記每人每 bot 的執行次數與時間。 | M3 的預算、價格表、報表與管理頁 |
| **稽核**（audit） | 雜湊串鏈的 `audit_log` 在 M1 上線。新增與停用成員、裝置開通與撤銷、跨人交付與下載都寫入。各模組先在自己的交易寫收據，audit 依收據 ID 冪等匯入，漏掉時從擁有者補查。 | M3 的稽核查詢頁；M4 的授權變更與管理員查詢 |
| **run 的狀態機** | 狀態列舉照 [orchestrator](./modules/orchestrator.md) 的完整狀態機一次寫齊；M1 只走用得到的轉移。 | M2 起用到 `waiting_approval`、`parked`，不改既有轉移 |

## 3. 每個 run 讀哪份輸入

連發 A、B 時，A 的 run 不能讀到 B；B 的 run 一定包含 B。排隊期間工作區換了新 diff，已排隊的 run 仍讀它送出時的版本。規則如下，各模組只做自己那段：

| 負責 | 做什麼 |
|---|---|
| **Messaging** | 以「使用者、房間、`client_id`」去重。提交訊息時一起保存當下選定的工作區版本，分配房間內遞增的 `seq`，提交後才回覆。房間屬於建立它的成員，只有擁有者能讀寫。 |
| **Orchestrator** | 依每房游標掃已提交的訊息。同一交易寫入游標、run（鍵 `trigger_message_id + bot_id`，帶 `owner_user_id`）與 `trigger_seq`，成功後才往下掃。同一 bot 與房間依序執行；併發依 governance 的每人上限與 `alca.toml` 的全域上限排隊。 |
| **Contextpack** | 只取該房 `seq <= trigger_seq` 的歷史，觸發訊息一定在內。組好的輸入（觸發訊息 ID、可讀的 seq 範圍、工作區版本、bot 與指令版本）存成 run 的**輸入快照**，第一次嘗試前就固定。續跑用同一份快照。 |
| **Engine / worker** | 每次嘗試有自己的 `attempt_id`。引擎設定與指令檔寫在成員私有的 `<home>/.alca/runs/<run>/<attempt>/`，不寫回共用工作區或 persona。只有目前嘗試的事件會被採納。run 只派給 run 擁有者的 worker。 |
| **Gateway / Web UI** | 串流只用來加速畫面，可以掉片段；重連後讀持久化的快照。最終回覆、取消狀態以擁有模組的查詢為準。 |

**重啟與取消。** `queued` 留在佇列。`starting/running` 先查 messaging 的最終回覆鍵 `run:<id>:final`：有就補記完成；沒有就向該成員的 worker 確認舊引擎程序已停，再標 `interrupted`，由人決定是否續跑。同一 run 的取消與最終回覆依序處理，先成立的為準；取消要等 worker 回報舊程序收完才顯示「已停止」。重複取消或續跑回傳既有狀態。續跑若選定引擎有屬於該 run、已確認可恢復的 checkpoint 就接回，否則明示「舊回合無法續接」，由人選擇用原快照開新嘗試。

## 4. 成員之間：人請、人批、人下載

**怎麼用。** A 在自己的房間或收件匣請 B 提供一份資料，寫用途。B 在收件匣看見「誰要、為什麼」，從自己的檔案庫選檔（也可以先從裝置上傳到自己的檔案庫再選），預覽後核准。A 從收件匣下載，或在原房間送出下一則工作。請求可帶 A 的來源 run 參照，只用來在 A 的畫面導回原工作；B 看不到 A 的房間或 run。

**資料在誰那裡。** 請求、決定、交付與收據由 Sharing 在**自己的表、自己的交易**裡完成；檔案的複本由 files 放在 A 的收件匣。兩者各自冪等，所以不需要跨模組交易：

- 建立請求以「請求者、`client_id`」去重；核准、拒絕、逾期、撤回在同一筆請求上做條件更新，只會有一個終態。
- 核准前，files 依 B 的選擇把檔案以 clonefile 複製到 A 的 `inbox/<B>/<request_id>/` 的暫存區並算雜湊（以 request ID 冪等）。複本從此和 B 的來源檔脫鉤，之後 B 改來源檔不影響已核准的內容。
- 核准時在同一筆 Sharing 交易寫入：請求終態、交付 ID、每個檔案的雜湊與顯示名稱、追加式收據。這筆交易不呼叫 files 或 audit。
- 提交後，files 把暫存區公開成 A 帳號下的唯讀交付；audit 依收據 ID 匯入。重啟時 Sharing 依交付列補做還沒公開的交付，依沒有核准的請求清掉暫存區。
- 下載由 Sharing 確認是原請求者，先記「已授權下載」收據，再由 files 讀出並核對雜湊。撤回只影響待決請求，已交付的複本不會被收回。

這是 [sharing](./modules/sharing.md) 完整設計的第一部分：`access_requests`、交付與收據的表在 M1 就是最終形狀。M4 再加限時與長期授權、`Fetch` 與訪客問答，都是新增的操作與表，不改 M1 的交付流程。

**M1 不做：核准後自動叫 bot 續跑。** 那需要在「建立請求」與「run 記下自己在等哪個請求」之間重啟時也能接回。M4 另寫設計：在 orchestrator 新增等待意圖的表、訂閱 `access.resolved`，補上這個重啟窗口的驗收；Sharing 的表與交易不用改。

**每位成員的 OS 帳號怎麼分開跑。** 伺服器 `_alca` 本身不能切換身分啟動程序，所以帳號與 worker 由 `alca-helper` 佈建與啟動，引擎由已在成員 uid 下的 worker 開。步驟與檢查見 [主機設定：成員帳號與 worker](./systems/server.md#成員帳號與-worker)。

## 5. 驗收

| 項目 | 交付 | 證據 |
|---|---|---|
| M0 | 選定引擎與版本、合成樣本、實測步驟 | [M0 必要檢查](./STAGES.md#m0-必要檢查) 全部有結果 |
| M1 狀態 | 真 SQLite 上的訊息 → run → 輸入快照 → 結果／取消、併發上限、交付重送與重啟 | [M1 必測案例](./TESTING.md#m1-必測案例) 的 R1–R8、P1 在 CI 全過 |
| M1 多人與隔離 | helper 佈建的真 OS 帳號、按需啟動的 worker、兩層隔離、停用成員 | H1–H3、P2、P3 在真 Mac 全過 |
| M1 使用 | 每位參與成員預先選 5 件自己原本會做的工作，記錄原本做法與耗時 | [GOALS §9](./GOALS.md#m1-怎麼算做成) 的 M1 使用判準，對每位參與成員都成立 |
