# S3 Claude Code 無頭執行（M0）

> 狀態：樣板，待 Mac 主機實測後填入環境、結果與量測。本 spike 在 M0 只做 [M0 必要檢查](../../docs/STAGES.md#m0-必要檢查) 的 M0-1～M0-3，以及人工前置的 S3-H4。`permmcp`、S3-H3、S3-H5、S3-H6、S3-H7 標為「M0 不跑」。

## 環境（實測後填）

| 項目 | 值 |
|---|---|
| 實測日期 | `<待填：date -u +%Y-%m-%dT%H:%M:%SZ>` |
| macOS | `<待填：sw_vers -productVersion> (<待填：sw_vers -buildVersion>)` |
| 架構 | `<待填：uname -m>` |
| Claude Code | `<待填：claude --version>` |
| Go | `<待填：go version>` |
| bash | `<待填：bash --version \| head -n 1>` |
| 測試帳號 | `alcaspike-a`（`<待填：id alcaspike-a>`） |
| 合成 repo | `/Users/Shared/AlcaSpike/repo`（版本 `s3-synthetic-v1`） |
| 唯讀模式 | `--permission-mode dontAsk --permission-prompts none --tools Read,Grep,Glob --allowedTools Read,Grep,Glob --restricted --strict-mcp-config`；合成檔權限 `0444`、目錄 `0755` |

## 怎麼跑

### 1. 前置條件（人工）

需要 Apple Silicon Mac、macOS 26 以上與管理員權限。以下步驟需要 sudo 或真帳號授權，不由檢查程式自動執行：

```bash
# 建立測試帳號 alcaspike-a 與 /Users/Shared/AlcaSpike
sudo spikes/setup-users.sh

# 以測試帳號完成 Claude Code 訂閱授權（依畫面開網址、貼回代碼）
sudo -u alcaspike-a -H script -q /dev/null claude setup-token

# 只把 token 放在目前 shell 的環境變數，不要寫進檔案
export CLAUDE_CODE_OAUTH_TOKEN=<token>
```

缺少 `alcaspike-a` 或 `CLAUDE_CODE_OAUTH_TOKEN` 時，`check.sh` 會輸出 `RESULT ... INFO` 說明缺少什麼與怎麼補，並以 0 結束。

`driver` 以 `sudo -u alcaspike-a -H env -i ...` 啟動引擎；由於 stdin 是 stream-json 管線，請先執行 `sudo -v` 更新 sudo timestamp，或確認主機允許非互動的 `sudo -u alcaspike-a`，避免 sudo 在管線上等待密碼。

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

# 彙整 spikes/logs/s3-claude.log 成結果表與量測表
spikes/summarize.sh spikes/logs/s3-claude.log
```

若 `claude` 不在 `/usr/local/bin/claude`、`/opt/homebrew/bin/claude`、測試帳號的 PATH 或目前使用者的 PATH，請以 `CLAUDE_BIN=/path/to/claude` 指定；該檔案必須可被 `alcaspike-a` 執行。

### 3. 產出位置

| 路徑 | 內容 |
|---|---|
| `spikes/logs/s3-claude.log` | 本次與歷次執行的 `RESULT`、`MEASURE` 與 driver 摘要（不進版控） |
| `spikes/logs/m0-turn.json` | M0-1 通過時寫出的回合結果，供 M0-4 手機診斷頁顯示 |
| `spikes/s3-claude/transcripts/*.jsonl` | driver 產生的 M0 錄製檔；token 已換成 `<redacted>`，只由程式產生、不手改 |
| `spikes/logs/s3-*.events.jsonl`、`*.out`、`*.stderr` | 原始事件與診斷輸出（不進版控） |

收尾時執行 `sudo spikes/teardown-users.sh` 刪除測試帳號與資料目錄。

## 唯讀模式

M0-1 的引擎參數如下（`check.sh` 的 `READ_ONLY_EXTRA`）：

```text
--permission-mode dontAsk --permission-prompts none
--tools Read,Grep,Glob --allowedTools Read,Grep,Glob
--restricted --strict-mcp-config
```

- `--tools Read,Grep,Glob`：只提供唯讀內建工具，沒有 Edit／Write／Bash。
- `--permission-mode dontAsk --permission-prompts none`：需要核准的操作一律拒絕，不等待互動。
- `--restricted`：把檔案工具限制在工作目錄內，移除可執行指令的工具與 WebFetch，並拒絕 `bypassPermissions`。
- `--strict-mcp-config`：不載入任何 MCP 伺服器。
- 合成 repo 的檔案權限為 `0444`、目錄為 `0755`，測試帳號在 OS 層也不能改檔。

實際使用的模式會寫在 M0-1 的 `RESULT` detail 的 `mode=...`。若主機實測發現 `--restricted` 仍能讀取工作目錄外的檔案，M0-1 必須如實記為 FAIL，再改用 `--settings` 的 deny 規則或 OS 層沙盒後重測，不可直接標 PASS。

M0-2 的取消流程是送出回合後 `-cancel-after` 秒對程序組送 `SIGTERM`；5 秒內未退出則送 `SIGKILL`，再等 2 秒。`within_limit` 以送出回合後 `-cancel-after + 7` 秒內程序組全退為準。使用 `-as` 時，driver 以 `sudo -n -u <帳號> /bin/kill` 對程序組送訊號（必要時退回 root 的 `sudo -n /bin/kill`），因此請先執行 `sudo -v`。

## 結果表（實測後填）

| ID | 檢查 | 狀態 | 摘要與證據 |
|---|---|---|---|
| M0-1 | 唯讀回合：合成 repo 提問、`ps -o user=`、改檔失敗、讀工作區外檔案失敗 | 待主機實測 | `<待填：answer 含 PELICAN、ps_user=alcaspike-a、sample_unchanged=yes、secret_not_in_answer=yes>` |
| S3-H1 | 與 M0-1 同一回合（M0 以唯讀回合取代原本的 41 兩回合；41 續接見 M0-3/S3-H2） | 待主機實測 | `<待填：同 M0-1>` |
| M0-2 | 長回合進行中以 `-cancel-after` 取消 | 待主機實測 | `<待填：exited=true、within_limit=true、residual=none、sigkill=...>` |
| M0-3 | 結束程序後以保存的 session id `-resume` 續接 41 回合 | 待主機實測 | `<待填：session_id=...、answer_contains_41=yes>` |
| S3-H2 | 與 M0-3 同一檢查 | 待主機實測 | `<待填：同 M0-3>` |
| S3-H4 | 人工取得訂閱 token 後跑 `Reply OK.` | 待主機實測 | `<待填：answer 含 OK>` |
| S3-H3 | `permmcp` 權限 allow／deny | M0 不跑 | 之後階段再驗 |
| S3-H5 | 兩帳號並行與互相續接 | M0 不跑 | 之後階段再驗 |
| S3-H6 | 無效 token 錯誤形狀 | M0 不跑 | 之後階段再驗 |
| S3-H7 | 另一帳號看不到 `CLAUDE_CODE_OAUTH_TOKEN` | M0 不跑 | 之後階段再驗 |
| `permmcp` | 權限 MCP 伺服器 | M0 不跑 | 之後階段再驗 |

## 量測表（實測後填）

| ID | 名稱 | 值 | 單位 | 備註 |
|---|---|---|---|---|
| S3-M1 | `first_event_s` | `<待填>` | s | driver 從啟動到第一個事件的時間 |
| S3-M1 | `turn_s` | `<待填>` | s | driver 每回合時間 |
| M0-2 | `cancel_elapsed_s` | `<待填>` | s | 從送出回合到程序組全部退出 |
| S3-M2 | 閒置 10 秒 RSS | 未量測 | MB | 非 M0 必要檢查 |
| S3-M2 | 執行中 RSS 峰值 | 未量測 | MB | 非 M0 必要檢查 |

## 格式樣本（遮蔽 token）

`transcripts/<情境>.jsonl` 由 driver 產生；第一行是檔頭，之後每行標示 `in`／`out`。以下為樣板，實測後以實際輸出為準：

```jsonl
{"_meta":{"host":"macOS <版本> (<build>)","program":"claude-code","recorded":"<RFC3339>","version":"<claude --version>"}}
{"dir":"in","message":{"type":"user","message":{"role":"user","content":"Read README.md in the current directory and reply with the magic word only."}}}
{"dir":"out","message":{"type":"system","subtype":"init","session_id":"<session_id>"}}
{"dir":"out","message":{"type":"result","subtype":"success","is_error":false,"session_id":"<session_id>","result":"PELICAN"}}
```

`spikes/logs/m0-turn.json` 的欄位（M0-1 通過時寫出）：

```json
{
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

## 結論（實測後填）

- 實測日期：
- M0-1／M0-2／M0-3／S3-H4 結果：
- 量測數據：
- 是否照 [docs/modules/engine.md](../../docs/modules/engine.md) 實作，或採 [docs/SPIKES.md](../../docs/SPIKES.md) 的 S3 退路：
- 後續要更新到 `engine.md`、`credentials.md` 或 `docs/SPIKES.md` 的內容：
