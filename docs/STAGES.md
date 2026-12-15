# 分階段實作

這頁記載目前交付到哪裡、各階段啟用哪些能力，以及每個階段怎麼做才不用回頭改。[GOALS §9](./GOALS.md#9-里程碑) 說明如何知道做成了，[DELIVERY](./DELIVERY.md) 說明 M0、M1 怎麼做。各階段都保留已綠燈的路徑。

## 目前階段

目前階段：**M0**

## 每個階段實作的範圍

表中列出每個階段新加入的模組與能力。M1 起就是多人架構；每個模組第一次出現時就照最終設計做，規則見下一節。完整模組與依賴方向見 [ARCHITECTURE §4](./ARCHITECTURE.md#4-模組地圖)。

| 階段 | 這個階段實作的模組與範圍 |
|---|---|
| **M0** | 只做下面的 [M0 必要檢查](#m0-必要檢查)。程式只放 `spikes/` 與 `verify/`，不建 `server/`。 |
| **M1** | 基礎層：store、bus、audit、vault、host（`Accounts` 經 `cmd/alca-helper`；`Spawner` 經按需啟動的成員 `alcad worker`）。領域層：identity（擁有者、管理員、成員；開通碼、裝置與撤銷；停用成員）、governance（團隊預設與個人覆寫、併發與執行上限、用量紀錄）、credentials（成員自己的選定引擎訂閱登入）、files（每人家目錄、唯讀工作區、收件匣交付）、bots（每人一個主 bot）、messaging、contextpack、engine（選定的一個引擎）、orchestrator、sharing（人請、人批、人下載的一次性交付與收據）。邊界層：control（bootstrap 與 health）、gateway 和 Web UI（開通、房間、run、收件匣、下載、成員管理）。細節見 [DELIVERY §2](./DELIVERY.md#2-m1-就放進去的多人部分)。 |
| **M2** | bots、messaging、files、contextpack 的多 bot／群組、工作樹與記憶；orchestrator（分派、聚合、多 bot 與迴圈防護）；identity 的 run token；mcp（平台工具目錄）和 `skills/`。 |
| **M3** | credentials（API key、團隊憑證、Composio key）、llmproxy；governance 的預算、價格表與報表；管理頁；audit 的查詢頁。 |
| **M4** | sharing（限時／長期授權、`Fetch`、訪客問答、管理員查詢、bot 自動申請與核准後續跑）、host 經 helper 建 `_alca_guest`、notify、contextpack（guest 模式）。 |
| **M5** | connectors、browser、`cmd/ego-browser-shim`、sandbox 與映像、host（`Session`）與 `cmd/alca-sessiond`、policy（風險分類與核准）、mcp（Composio 轉接）。 |
| **M6** | control（備份、升級）、store（備份）、macos-app、macos-server-app（安裝、備份、升級）。 |
| **M7** | Linux host 實作與無頭 Chromium。 |

第二引擎、安裝式 Web App、排程、可寫工作區可依實際卡點提出。把新需求的交付路徑、依賴與驗收加進表中，在 [DECISIONS](./DECISIONS.md) 說明為什麼；新需求一樣照下一節的規則，以新增的方式加入，讓現有路徑繼續可用。

## 一次做好，不是一次做完

分階段是為了每次只實作一部分，不是為了先寫一個簡化版再回頭重寫。每個階段做出來的模組都是最終的形狀，後面的階段只在旁邊加東西（[D23](./DECISIONS.md)）。

1. **第一次出現就照最終設計。** 模組第一次被實作時，資料表的鍵、擁有者欄位、狀態列舉、對外介面的語意、權限檢查的位置都照模組文件的最終設計寫。這個階段用不到的操作可以先不實作，照 [D21](./DECISIONS.md) 回明確的「目前未提供」或保守的固定值，不另寫一套之後要拆掉的簡化做法。
2. **之後只做新增。** 後面的階段可以加新模組、在既有模組加新操作、新表、帶預設值的新欄位、新的事件訂閱與 RPC 方法。不改既有表的鍵與欄位意義、不改既有介面的參數與語意、不換掉既有機制（例如帳號佈建、worker 啟動、交付存放、收據）。
3. **沒有單人捷徑。** 不寫「之後再補」的單人假設：不寫死唯一的使用者或 OS 帳號、不在設定檔登記成員、不跳過擁有者檢查、不讓角色直接讀別人的資料。
4. **真的要改既有設計時。** 先在 DECISIONS 寫一筆理由，由使用者核准，並在同一個 PR 遷移既有資料、更新測試與文件。
5. **由 CI 檢查。** 換階段時在主分支打 `stage/Mx` 標籤。M1 起，`server/tools/archcheck` 另外比對上一個階段標籤：已發佈的遷移檔不能改，新的遷移只能建立表或索引、加帶預設值的欄位；各模組匯出的介面不能刪除或改簽名；RPC 與 Client API 契約只能加方法、路由與選填欄位。

## M0 必要檢查

M0 的唯一門檻就是這張表。[GOALS §9](./GOALS.md#9-里程碑)、[SPIKES](./SPIKES.md#啟動順序)、[DELIVERY](./DELIVERY.md)、[TESTING](./TESTING.md) 與 [M0 執行計畫](./superpowers/plans/2026-12-15-m0-spikes.md#先跑哪幾段) 都引用這裡，不另列。S1、S2、S6、S7 與完整 S5（tsnet、Web Push）不是 M0 門檻，在首次需要的階段前再跑。

| ID | 檢查 | 怎麼驗 | 程式位置 |
|---|---|---|---|
| M0-1 唯讀回合 | 選定的一個真引擎（Claude Code 或 Codex，擇一）在成員測試帳號下，對版本固定的合成 repo 完成一次唯讀回合 | 回覆含預期答案；`ps -o user=` 顯示引擎是測試帳號；改唯讀樣本、讀工作區外的檔案都失敗 | `spikes/s3-claude/` 或 `spikes/s4-codex/` |
| M0-2 取消 | 回合進行中取消 | 程序組在時限內全部退出，沒有殘留子程序 | 同上 |
| M0-3 續接 | 結束引擎程序後重開，用保存的 session／thread 識別續接 | 續接後的回答依賴前一回合的內容 | 同上 |
| M0-4 手機連線 | 主機 Tailscale Serve 把 tailnet HTTPS 轉到 loopback 的短期診斷頁；真 iPhone 打開 | 憑證有效，頁面顯示 M0-1 的回合識別與結果 | `spikes/s5-tsnet/cmd/diag/`（只聽 loopback 的診斷頁） |
| M0-5 報告 | 根目錄 `make verify-host` 跑上面四項並產出報告 | `verify/reports/` 只有清理過的摘要，原始輸出在 `verify/local/`；報告檢查通過 | `verify/`（含報告檢查程式） |

CI 在 M0 只跑 `go -C spikes test ./...` 與 `verify/` 的報告檢查。M0 沒有 `server/`，所以也沒有 `server/tools/archcheck`。

## 怎麼保持切片清楚

- **M0** 的根目錄驗證入口直接跑 `spikes/`，報告檢查也放在 `verify/`。產品的 Go package、router 和網頁隨第一條實際使用路徑出現在 M1。
- **M1 起** 的 `server/tools/archcheck` 比對 [匯入方向](./ARCHITECTURE.md#42-領域層的層次與匯入)、[內部事件](./contracts/events.md) 和測試依賴。事件表是完整目錄，從已啟用的流程挑出實際發佈／訂閱的配對再檢查；新增流程要同時更新組裝和契約。
- 介面由使用方定義，形狀照模組文件的最終設計，由 `cmd/alcad` 組裝；若共用契約已暴露尚未啟用的操作，用明確的「目前未提供」結果。等到有會實際呼叫的路徑，再以新增的方式加入該操作的資料與行為。

## 階段完成的條件

在真 Mac 執行根目錄 `make verify-host`，用 [TESTING](./TESTING.md#報告與-agent-要回報什麼) 記錄 [GOALS §9](./GOALS.md#9-里程碑) 該階段的每一個判準與實測，以及所需的手機、帳號或外部程式。M0 只跑 [M0 必要檢查](#m0-必要檢查)；有產品後再加上已啟用的流程與改動相關的真機整合。資料一致性和重啟窗口也可在 CI 壓測，真機報告仍要確認實際端到端路徑。

## 換到下一個階段

M0 → M1 → M2 → M3 → M4 → M5 → M6 → M7。使用者依報告審查、合併階段調整；開發 PR 可先補文件、驗證或在目前階段解決卡點。以 `.github/CODEOWNERS` 及主分支的 code owner 審查設定落實階段切換。M1 的使用判準沒過時，先修卡住的流程再換階段；後面的階段照表進行，不以試用結果決定要不要做。
