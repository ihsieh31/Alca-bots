# M1 真機與人工清單

本頁列出 `verify-host.sh --stage M1` 不能代替人做的事。腳本只讀取狀態：
它不會 `sudo`、建立真 OS 帳號、登入 Claude、設定 `tailscale serve`、啟動診斷頁，
也不會用自己的 Output 證明 iPhone 已檢查。缺少下列任一項時，
`preflight.sh` 與 hosttests 輸出 `RESULT <ID> INFO needs-host …`，
公開報告記「未執行／needs-host」，不能算 M1 通過。

## 共同前置

| 項目 | 人工做法 | 完成證據 |
|---|---|---|
| macOS/arm64 | 在部署用的 Mac mini 本機操作；Linux 與 x86_64 不視為 M1 真機。 | 報告環境欄位須顯示 macOS 與 arm64。 |
| `_alca` 與 helper | 由管理者以既有權限安裝 `alca-helper`；`control.sock`、`alca-helper.sock` 以 `_alca` 建立。 | `stat -f '%Su %Sp' <socket>` 的輸出存在本機 log，不放進公開報告。 |
| 兩位成員 | owner/admin 在 Web 建立兩位合成或本人成員；helper 建 `alca-<name>`、家目錄 0700、ACL 與 worker socket 0750。 | 兩位匿名代號與 euid/uid 對應紀錄、家目錄／socket 權限紀錄。 |
| Claude Code | 每位成員在自己的 worker 完成訂閱登入，不共用 token；真 CLI 版本與 SHA256 必須等於 `version.json`。 | `claude-version.txt`。 |
| HTTPS origin | 管理者已登入 Tailnet 並設定 `tailscale serve --bg --https=443 http://127.0.0.1:7800`；不開 Funnel。 | `ALCA_HOST_ORIGIN` 為有效 HTTPS URL，iPhone Safari 憑證有效。 |
| 工作階段 | 兩位本人各自提供短期 session，放進 0600 的 `ALCA_HOST_SESSIONS_FILE`。 | 檔案存在且不進版控。 |
| 證據目錄 | 管理者授權一個私有 bundle 目錄，交給 `ALCA_HOST_EVIDENCE_DIR`；只放清理過的結果。 | 下列檔名都非空。 |

## 案例證據

| ID | 人工操作 | 私有證據檔 |
|---|---|---|
| R1 | 同一房間連送 A、B；在固定停機點導出兩份不可變 snapshot JSON，核對 A 不含 B。 | `r1-snapshots.json` |
| R2 | A 在佇列時替換工作區版本，送 B；導出 A/B 綁定的 version。 | `r2-versions.json` |
| R3 | 由 `TestHostClaudeReadCancelResume` 自動走唯讀、取消與人同意續跑；管理者另外確認程序群組收完。 | `claude-version.txt`、`claude-read.json`、`claude-cancel.json`、`claude-resume.json` |
| R4 | 訊息提交後、通知前重啟；同 client id 重送與改內容各一次；導出去重與游標結果。 | `r4-dedupe.json` |
| R5 | 最終訊息提交後、run 完成前重啟；確認只補一筆最終訊息且引擎不再啟動。 | `r5-final.json` |
| R6 | 由管理者製造取消與 final 的兩種先後；導出 winner 與是否有最終訊息。 | `r6-winner.json` |
| R7 | 用真 iPhone Safari 關頁、切網路、串流中斷後重連；撤銷舊裝置後再試舊 cookie。桌面 curl 不算。 | `r7-nonce-<nonce>.md` |
| R8 | 兩位成員各送 3 件，核對全域上限、個人上限與即時政策覆寫；每個轉變只導出計數，不導出內容。 | `r8-limits.json` |
| P1 | 核准前／交付前重啟、重送核准、撤回與核准碰撞；人請人批人下載，核對一個交付 ID 與 audit Verify。 | `p1-delivery.json` |
| P2 | 應用層由 hosttests 檢查；OS 層由管理者在指定成員 uid 下讀對方的固定合成檔，AI 不切 uid。 | `p2-os-read.json`、`p2-application.json` |
| P3 | 管理者提供對端 uid 不符的測試 worker endpoint 給 `ALCA_HOST_MISMATCH_WORKER`；不連他人真 socket。 | `p3-worker-uid.json` |
| H1 | 管理者授權 `ALCA_HOST_TEST_PROVISION=1` 後，由 hosttests 建立合成成員；額外核對中斷重啟補佈建。 | `h1-provision.json`、`h1-recovery.json` |
| H2 | 先確認沒有 worker；兩位成員同時送工作；閒置 120 秒後再確認 worker 數為 0。 | `h2-worker.json` |
| H3 | 停用一位執行中成員，確認session／串流 401、run 取消收尾、worker 停止、OS 帳號鎖定、資料保留與稽核紀錄。 | `h3-disable.json` |

## 每位成員的使用效果

至少兩位匿名參與者本人記錄，agent 不得代判或代填；每位先選 5 件原本就會做的實際工作：

| ID | 需要人做的事 | 私有證據檔 |
|---|---|---|
| U1 | 寫下每人 5 件工作原來怎麼做、回電腦幾次、花幾分鐘。 | `u1-baseline.md` |
| U2 | 每人至少 4 件在 iPhone Safari 完成，不用回電腦補操作。 | `u2-mobile.md` |
| U3 | 比較使用前後回電腦次數與人工時間，兩項都要下降。 | `u3-compare.md` |
| U4 | 至少一組 A 請、B 批、A 下載的真實取檔，沒管理者代辦。 | `u4-handoff.md` |
| U5 | 試完後一週，各人在沒人提醒下仍自己派工。 | `u5-followup.md` |

## 稽核與報告

- `verify/reports/` 只放由 `mkreport -stage M1` 從 allowlist 產生的摘要；上述檔名、路徑、token 只留在 `verify/local/` 與私有 bundle。
- `verify-host.sh --require-pass` 遇到任何「未執行」或以 needs-host 標記的 FAIL 都回非 0；這是預期行為，不代表程式壞掉。
- 工作樹有未提交修改時，公開報告的 Commit 仍指向目前 HEAD，但本機 log 會記 `dirty tree`；不能宣稱該 commit 已完整實測。
