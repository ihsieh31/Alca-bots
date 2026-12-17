# M1：Claude Code 原生登入的變更提案與驗收

狀態：**提案，未啟用**。目前分支的 M1 登入方式、資料表與測試保持原樣。本文不變更 M0 已通過的報告，也不宣稱 M1 登入、多人真機驗證或商業發行已獲許可。

## 為什麼要換

目前的 [credentials](../../modules/credentials.md#訂閱登入) 設計會由 host worker 跑 `claude setup-token`，透過 RPC 把訂閱 token 交給 coordinator 的 vault，之後執行時以環境變數帶入。即使內容不出現在畫面、報告或 log，這個流程仍由 Alca 接收並保存了第三方訂閱憑證。M0 驗證的是引擎可以執行、取消、續接，以及 iPhone 能看到診斷結果，並未驗證這種憑證保管方式可用於產品。

Anthropic 的 [驗證與憑證規則](https://code.claude.com/docs/en/legal-and-compliance#authentication-and-credential-use) 區分兩件事：成員可透過官方流程自行登入未修改的 Claude Code；第三方產品不應收集、保存、轉接 Claude.ai 憑證或工作階段 token。官方 [CLI 參考](https://code.claude.com/docs/en/cli-reference#cli-commands) 列出 `claude auth login`、`claude auth status`，並區分狀態的 `claude.ai`、`oauth_token`、API key 與其他來源。把 token 從 vault 移到另一個 Alca 元件並不會解決問題。

## 建議做法：Alca 看狀態，Claude Code 管登入

1. **先驗證同一位成員的兩個執行環境。** 在受控測試 Mac 上，由測試成員在自己的 OS 帳號透過官方 CLI 與瀏覽器完成登入。用同一帳號、相同 Claude Code 版本、相同 `HOME` 與 `CLAUDE_CONFIG_DIR`，實測實際的 `launchd` 成員 worker 能不能在沒有桌面登入程序參與的情況下讀到已存在的登入狀態，以及 worker 重啟後是否維持。這只是主機證明，不是把「手動登入」直接變成已核准的 M1 產品流程。
2. **由現有 owner-bound worker 提供最小狀態介面。** 合併前依 [核心機制規則](../../STAGES.md#核心機制) 記錄並核准憑證邊界的變更。採用後，由 worker 透過受限的官方 CLI 子命令查狀態，回傳明確允許的欄位，例如 `state` 和 `checked_at`，需要時再加有效期限。用與任務相同的執行環境，讓狀態反映真正會啟動的引擎；判定本人 Claude 訂閱時同時檢查退出狀態和預期 `authMethod`，不只信 UI 上的「已登入」。在測試版本上驗證 CLI 的資料形狀；遇到不支援的輸出、逾時、環境不符或不符合治理政策時，回明確的未驗證狀態。原始 CLI 輸出保留在子程序邊界內，瀏覽器、RPC、DB、稽核不拿帳戶資料和認證內容。
3. **credentials 保存成員綁定與狀態，engine 只選來源。** `claude_sub` 保存擁有者與狀態，不保存訂閱機密的 vault 參照。engine 選來源時維持本人與 governance 的邊界；啟動引擎仍透過既有成員 worker，讓 CLI 從自己的原生儲存取得憑證。確認環境沒有其他身分的憑證覆蓋此路徑。既有 API key 及後續受支援的供應商憑證沿各自的資料擁有者與政策，不混在訂閱流程。
4. **把手機流程分開驗證。** M1 若要從手機完成登入，只採經官方文件確認、由 Claude Code 直接持有憑證的銜接方式；不能由 Alca 登入頁要求貼授權碼，也不能用 PTY 輸出擷取帳戶認證資訊替代官方銜接。若實機只證明「成員在主機自行完成官方登入後，手機可查看狀態與使用」，那只證明這條路，M1 的手機登入判準仍需要另作明確決定。
5. **舊測試狀態分開交接。** 如真實部署已先跑過舊流程，先確認舊紀錄範圍。新流程把舊的訂閱參照標為需要按官方流程重新登入，在獲准的切換中處理已失效的 vault 參照與留存備份；不把舊 token 讀出搬到原生儲存，不靠新增第二條 token 登入路徑延長相容期。切換在同一 PR 對齊 host/RPC、credentials、engine、手機頁面與測試。

Anthropic 的 [驗證文件](https://code.claude.com/docs/en/authentication#credential-management) 說在 macOS 通常用 Keychain；部分受限工作階段可能由 CLI 自己使用私有檔案作備援。`CLAUDE_CONFIG_DIR` 也會影響 Keychain 項目。Alca 不需要自行讀取其中任一來源；同 UID 是否仍能在實際 worker 的啟動與鎖定狀態下正常讀取，要用主機結果確認。

## 驗收與報告

| 檢查 | 可核對的結果 |
|---|---|
| A 已登入，B 未登入 | A 的 worker 狀態符合預期來源，B 不會取得 A 的狀態或權限。B 之後登入並各跑一次唯讀合成任務，可確認兩個 worker 各自用自己的登入。跨成員存取沿既有授權規格拒絕。 |
| 實際啟動環境 | 記錄作業系統和 CLI 版本、worker 身分核對結果。比對前景、worker 重啟、離開登入工作階段後的結果；Keychain 不可用或啟動環境不同，應明確回未驗證，不轉用 coordinator 的登入。 |
| 失效與其他來源 | 官方 CLI 登出後，對應成員的狀態恢復為未登入。以合成的 CLI 狀態測試錯誤來源、格式錯誤、逾時、未授權與重複檢查；這些測試不能代替真機。 |
| 敏感資料 | RPC／HTTP 使用最小狀態結構；針對假資料驗證報告只含版本、案例、耗時、結果，發現無法去識別的資料就留在本機、不附原始輸出。沒有憑證擷取、跨 socket 傳送、Alca vault 副本或將訂閱 token 注入 run 的操作。 |
| 手機證據 | 真 iPhone 只跑已驗證的官方流程，測「查看狀態 → 開始自己的任務 → 失效後提示重新登入」。若核准的作用範圍只含主機端登入，單獨標明沒有驗證手機登入。 |

這次只核對文件與程式路徑，未執行驗證子命令、未登入、未呼叫認證服務。需要真機的項目保持 `needs-host`。

## 部署與發行邊界

本機驗證、團隊自架及商業發行分開作決定。Anthropic 的 [產品內提供 Claude Code 條件](https://code.claude.com/docs/en/legal-and-compliance#can-customers-offer-claude-code-in-their-products) 另列商業條款、未修改官方發行版、保留內建驗證方法，以及讓終端使用者自行驗證並承擔自己的用量等條件。若之後採 [官方 Claude API](https://platform.claude.com/docs/en/api/overview) 或文件支援的雲端供應商，走該來源的驗證與帳務，不能把這次本機訂閱結果當作部署或代付授權。
