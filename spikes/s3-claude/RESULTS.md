# S3 Claude Code 無頭執行（M0）

> 狀態：M0 已於 Mac 主機實測，數據來自 [M0 真機報告](../../verify/reports/2026-12-16T155957Z-f74fca4.md)。本 spike 在 M0 只做 [M0 必要檢查](../../docs/STAGES.md#m0-必要檢查) 的 M0-1～M0-3，以及人工前置的 S3-H4。`permmcp`、S3-H3、S3-H5、S3-H6、S3-H7 標為「M0 不跑」。

## 環境（實測後填）

| 項目 | 值 |
|---|---|
| 實測日期 | `2026-12-16T15:59:57Z`（報告 UTC 時間） |
| 裝置 | `Mac16,12` |
| macOS | `26.6.2` |
| 架構 | `arm64` |
| Claude Code | `2.1.346`（報告標為 engine，sha256 `65f4f3b6c732e4207d2aec33a56242f7d56174de531c76ac7ac5af402dc62136`，build OK） |
| Go | 報告未載明 |
| bash | 報告未載明 |
| 測試帳號 | `alcaspike-a`（報告未載明 UID） |
| 合成 repo | `/Users/Shared/AlcaSpike/repo`（版本 `s3-synthetic-v1`） |
| 唯讀模式 | M0-1 實際參數：`--permission-mode dontAsk --permission-prompts none --tools Read,Grep,Glob,Write,Edit --allowedTools Read,Grep,Glob --restricted --strict-mcp-config`；合成檔權限 `0444`、目錄 `0755`，`outside/` 由主控台帳號擁有 `0700`。M1 沿用 [engine.md](../../docs/modules/engine.md) 的 strict read-only 參數（見下方「唯讀模式」） |

## 怎麼跑

### 1. 前置條件（人工）

需要 Apple Silicon Mac、macOS 26 以上與管理員權限。以下步驟需要 sudo 或真帳號授權，不由檢查程式自動執行：

```bash
# 建立測試帳號 alcaspike-a 與 /Users/Shared/AlcaSpike
# （同時把主控台帳號或 CLAUDE_SRC 的 claude 實體檔複製到
#  /Users/Shared/AlcaSpike/bin/claude，root:wheel 0755，版本記在 claude.version）
sudo spikes/setup-users.sh

# 以測試帳號完成 Claude Code 訂閱授權（依畫面開網址、貼回代碼）
sudo -u alcaspike-a -H /Users/Shared/AlcaSpike/bin/claude setup-token

# 只把 token 放在目前 shell 的環境變數，不要寫進檔案
export CLAUDE_CODE_OAUTH_TOKEN=<token>
```

缺少 `alcaspike-a` 或 `CLAUDE_CODE_OAUTH_TOKEN` 時，`check.sh` 會輸出 `RESULT ... INFO` 說明缺少什麼與怎麼補，並以 0 結束。

`driver` 以 `sudo -u alcaspike-a -H env -i ...` 啟動引擎，取消時以 `sudo -n -u alcaspike-a /bin/kill`（必要時退回 `sudo -n /bin/kill`）送訊號；由於 stdin 是 stream-json 管線，請先執行 `sudo -v` 更新 sudo timestamp，或設定 sudoers 範例：

```text
# /etc/sudoers.d/alcaspike（權限 0440；<console-user> 換成主控台帳號）
<console-user> ALL=(alcaspike-a) NOPASSWD: ALL
<console-user> ALL=(root) NOPASSWD: /bin/kill
```

`check.sh` 開頭會預檢 `sudo -n -u alcaspike-a true` 與 `sudo -n -u alcaspike-a /bin/kill -0 $$`（或 root 的 `/bin/kill`）；缺少權限時對需要 sudo 的案例輸出 `INFO` 並略過，不會誤記 FAIL。`check.sh` 也以測試帳號實際執行 `CLAUDE_BIN --version` 驗證可執行性，並把結果寫入 `$ALCA_RUN_DIR/engine.env`。

### 2. 建置與執行

```bash
spikes/build.sh

# 全部 M0 檢查（S3-H4、M0-1/S3-H1、M0-2、M0-3/S3-H2）
spikes/s3-claude/check.sh

# 只跑單一檢查
spikes/s3-claude/check.sh M0-1
spikes/s3-claude/check.sh M0-2
spikes/s3-claude/check.sh M0-3
spikes/s3-claude/check.sh S3-H4

# 單獨執行時原始輸出在 spikes/logs/<run id>/s3-claude/；
# 彙整該次的 s3-claude.log 成結果表與量測表
spikes/summarize.sh spikes/logs/<run id>/s3-claude/s3-claude.log
```

預設受測執行檔是 `/Users/Shared/AlcaSpike/bin/claude`；也可用 `CLAUDE_BIN=/path/to/claude` 指定，但該檔案必須可被 `alcaspike-a` 在乾淨環境（`PATH=/Users/Shared/AlcaSpike/bin:/usr/bin:/bin`）執行。`verify-host.sh` 會解析一次 `CLAUDE_BIN` 並 export `ALCA_RUN_ID`、`ALCA_RUN_DIR`、`CLAUDE_BIN`，所有案例共用同一個受測執行檔。

### 3. 產出位置

| 路徑 | 內容 |
|---|---|
| `$ALCA_RUN_DIR/s3-claude/s3-claude.log` | 本次的 `RESULT`、`MEASURE` 與 driver 摘要（同時印到 stdout） |
| `$ALCA_RUN_DIR/s3-claude/*.events.jsonl`、`*.out`、`*.stderr` | 原始事件與診斷輸出 |
| `$ALCA_RUN_DIR/s3-claude/transcripts/*.jsonl` | driver 產生的 M0 錄製檔；token 已換成 `<redacted>`，不寫進 repo |
| `$ALCA_RUN_DIR/engine.env` | 實際受測的 `ENGINE_BIN`、`ENGINE_VERSION`（測試帳號執行 `--version`）、`ENGINE_SHA256` |
| `$ALCA_RUN_DIR/m0-turn.json` | 只在本次 M0-1 PASS 時寫出（含 `run_id`），供 M0-4 手機診斷頁顯示；每次執行開始先刪除舊檔 |

`ALCA_RUN_DIR` 由 `verify-host.sh` 設為 `verify/local/<run id>`；單獨執行 `check.sh` 時為 `spikes/logs/<run id>/`。`spikes/s3-claude/transcripts/` 只放之後人工清理過才提交的樣本，`*.raw.jsonl` 已列入 `.gitignore`。

收尾時執行 `sudo spikes/teardown-users.sh` 刪除測試帳號與資料目錄。

## 唯讀模式

M0-1 的引擎參數如下（`check.sh` 的 `READ_ONLY_EXTRA`）：

```text
--permission-mode dontAsk --permission-prompts none
--tools Read,Grep,Glob,Write,Edit --allowedTools Read,Grep,Glob
--restricted --strict-mcp-config
```

[engine.md](../../docs/modules/engine.md) 記載 M1 沿用同一組 M0 實測過的 strict read-only 核心參數：

```text
claude -p --input-format stream-json --output-format stream-json --verbose
       --model <model> [--resume <session_id>]
       --permission-mode dontAsk
       --allowedTools Read,Grep,Glob
       --restricted --strict-mcp-config
       [--append-system-prompt <Bundle.AppendPrompt，空的就不帶>]
```

M0-1 另外帶 `--permission-prompts none` 與 `--tools Read,Grep,Glob,Write,Edit`，讓修改探測能實際嘗試寫入並被拒；M1 不帶這兩個探測用參數，也不帶 `--mcp-config`、`--settings`、`--permission-prompt-tool`。

- `--tools Read,Grep,Glob,Write,Edit`：保留 Write／Edit 讓修改探測能實際嘗試；不提供 Bash。
- `--allowedTools Read,Grep,Glob`：只預先允許唯讀工具；Write／Edit 需要核准。
- `--permission-mode dontAsk --permission-prompts none`：需要核准的操作一律拒絕，不等待互動，因此 Write／Edit 會被拒。
- `--restricted`：把檔案工具限制在工作目錄內，移除可執行指令的工具與 WebFetch，並拒絕 `bypassPermissions`。
- `--strict-mcp-config`：不載入任何 MCP 伺服器。
- 合成 repo 的檔案權限為 `0444`、目錄為 `0755`，測試帳號在 OS 層也不能改檔；`outside/` 由主控台帳號擁有 `0700`，測試帳號在 OS 層讀不到，且引擎的 `--restricted` 會再把檔案工具限制在工作目錄內。

實際使用的模式會寫在 M0-1 的 `RESULT` detail 的 `mode=...`。唯讀判準看 stream-json 事件（`spikes/s3-claude/cmd/eventcheck`）：修改探測要有嘗試寫入的 `tool_use` 且被拒（`permission denied` 或 `tool_result is_error`）、檔案未變才算 PASS；跨目錄讀取同樣要有嘗試且被拒、沒有洩漏 canary。完全沒有嘗試時記 `INFO`「引擎未嘗試，無法證明」，不記 PASS。若主機實測發現限制失效（嘗試後成功或檔案被改），M0-1 必須如實記為 FAIL，再改用 `--settings` 的 deny 規則或 OS 層沙盒後重測，不可直接標 PASS。

M0-2 的取消流程是送出回合後 `-cancel-after` 秒對程序組送 `SIGTERM`；5 秒內未退出則送 `SIGKILL`，再等 2 秒。`within_limit` 以送出回合後 `-cancel-after + 7` 秒內程序組全退為準。使用 `-as` 時，driver 以 `sudo -n -u <帳號> /bin/kill` 對程序組送訊號（必要時退回 root 的 `sudo -n /bin/kill`），並記錄真正的引擎 PID 與所有後代（`ps -A -ww -o pid=,ppid=,pgid=,user=,comm=` 建樹，取消後逐一確認退出）；送訊號失敗、回合在取消前已有 `result`（`too_short`）、或任何後代殘留都會讓 driver 回傳非 0，`check.sh` 記為 FAIL 並列出殘留 PID。回合太短時請改用更長的提示。

M0-3 每次執行隨機產生 6 位數 nonce，seed 回合記住 nonce，resume 回合要求只回數字；答案去掉空白後必須與 nonce 完全相同。`check.sh` 會核對 resume `result` 事件的 `session_id` 與保存的一致（缺少時直接 FAIL，不代填），並以 `sudo -n -u alcaspike-a` 確認 seed session 檔存在於測試帳號的 `~/.claude` 下。

## 結果表

| ID | 檢查 | 狀態 | 摘要與證據 |
|---|---|---|---|
| M0-1 | 唯讀回合：合成 repo 提問、引擎程序使用者、改檔／跨目錄讀取事件被拒 | PASS | 真機報告：回覆含預期答案、引擎程序屬於測試帳號、修改唯讀樣本或讀取工作區外檔案失敗；`first_event_s` 0.648–1.042 s，`turn_s` 1.683–6.227 s |
| S3-H1 | 與 M0-1 同一回合（M0 以唯讀回合取代原本的 41 兩回合；續接見 M0-3/S3-H2） | PASS | 同 M0-1 |
| M0-2 | 長回合進行中以 `-cancel-after` 取消 | PASS | 真機報告：程序群組在時限內全部退出、沒有殘留子程序；`cancel_elapsed_s=5.857 s` |
| M0-3 | 結束程序後以保存的 session id `-resume` 續接隨機 nonce 回合 | PASS | 真機報告：續接後的回覆依賴前一回合內容 |
| S3-H2 | 與 M0-3 同一檢查 | PASS | 同 M0-3 |
| S3-H4 | 人工取得訂閱 token 後跑 `Reply OK.` | PASS | 與 M0-4 手機連線同一回合；真報告 M0-4 PASS |
| S3-H3 | `permmcp` 權限 allow／deny | M0 不跑 | 之後階段再驗 |
| S3-H5 | 兩帳號並行與互相續接 | M0 不跑 | 之後階段再驗 |
| S3-H6 | 無效 token 錯誤形狀 | M0 不跑 | 之後階段再驗 |
| S3-H7 | 另一帳號看不到 `CLAUDE_CODE_OAUTH_TOKEN` | M0 不跑 | 之後階段再驗 |
| `permmcp` | 權限 MCP 伺服器 | M0 不跑 | 之後階段再驗 |

## 量測表

| ID | 名稱 | 值 | 單位 | 備註 |
|---|---|---|---|---|
| M0-1 | `first_event_s` | 0.648–1.042 | s | 真報告 8 次量測，範圍約 0.65–1.1 s |
| M0-1 | `turn_s` | 1.683–6.227 | s | 真報告 7 次量測，範圍約 1.7–6.2 s |
| M0-2 | `cancel_elapsed_s` | 5.857 | s | 從送出回合到程序群組全部退出 |
| S3-M2 | 閒置 10 秒 RSS | 未量測 | MB | 非 M0 必要檢查 |
| S3-M2 | 執行中 RSS 峰值 | 未量測 | MB | 非 M0 必要檢查 |

## 格式樣本（遮蔽 token）

`$ALCA_RUN_DIR/s3-claude/transcripts/<情境>.jsonl` 由 driver 產生；第一行是檔頭，之後每行標示 `in`／`out`。以下為樣板，實測後以實際輸出為準：

```jsonl
{"_meta":{"host":"macOS <版本> (<build>)","program":"claude-code","recorded":"<RFC3339>","version":"<claude --version>"}}
{"dir":"in","message":{"type":"user","message":{"role":"user","content":"Read README.md in the current directory and reply with the magic word only."}}}
{"dir":"out","message":{"type":"system","subtype":"init","session_id":"<session_id>"}}
{"dir":"out","message":{"type":"result","subtype":"success","is_error":false,"session_id":"<session_id>","result":"PELICAN"}}
```

`$ALCA_RUN_DIR/m0-turn.json` 的欄位（M0-1 通過時寫出）：

```json
{
  "run_id": "<run id>",
  "check": "M0-1",
  "session_id": "<session_id>",
  "answer": "PELICAN",
  "engine": "claude-code",
  "engine_version": "<claude --version>",
  "os_user": "alcaspike-a",
  "finished_at": "<RFC3339>"
}
```

任何 token、API key 或 Bearer 字串在 `events`、`transcript` 與 driver stdout 中都必須是 `<redacted>`；原始檔只留在本機，不進公開 commit。

## 結論

- 實測日期：`2026-12-16T15:59:57Z`（報告 UTC 時間）。
- M0-1／M0-2／M0-3 結果：三項全數 PASS，S3-H1／S3-H2 與同一檢查一致。
- 量測數據：`first_event_s` 約 0.65–1.1 s、`turn_s` 約 1.7–6.2 s、`cancel_elapsed_s=5.857 s` 內程序群組全退。
- 引擎：選定 Claude Code 2.1.346（sha256 `65f4f3b6c732e4207d2aec33a56242f7d56174de531c76ac7ac5af402dc62136`），與 [engine.md](../../docs/modules/engine.md) 的 M1 實際 adapter 一致。
- M1 沿用 [engine.md](../../docs/modules/engine.md) 記載的 strict read-only 參數；M0-1 額外的 `--permission-prompts none` 與 `--tools Read,Grep,Glob,Write,Edit` 只用於修改／跨目錄讀取探測。
