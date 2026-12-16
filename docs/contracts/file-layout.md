# 契約：檔案配置

這份配置由 files 模組建立與維護；引擎、沙盒、瀏覽器、備份都依這份配置找檔案。

## 主機路徑

```
ALCA_ROOT = /Library/Application Support/Alca          （root 擁有）
├── bin/                 alcad、alca-helper、alca-sessiond、ego-browser（shim）、codex
├── skills/              平台 skills 與團隊共用 skills（唯讀）
├── images/              沙盒映像
├── alca.toml            主機設定
└── version.json         元件版本

ALCA_DATA = /Users/Shared/AlcaData                     （_alca 擁有）
├── db/alca.sqlite
├── vault/
├── run/                 socket：sessiond.sock、browser.sock、control.sock；workers/<name>/worker.sock（目錄 alca-<name>:_alca 0750）
├── runs/YYYY/MM/<run_id>.jsonl.zst                   引擎原始事件，保留 30 天
├── sandboxes/<id>/work                                沙盒的工作目錄複本（用完刪除）
├── guest/<run_id>/                                    訪客問答的臨時目錄（用完刪除）
├── browser/<name>/                                    ego lite 資料目錄（主控台帳號擁有，0700）
├── backups/
└── homes/<name>/                                      = alca-<name> 的家目錄
```
`/var/run/alca/helper.sock` 由 alca-helper 在啟動時建立。

## 成員家目錄

```
homes/<name>/                       屬於 alca-<name>，0700；_alca 有 ACL 讀寫
├── workspace/
│   ├── shared/                     bots 共用的工作區
│   ├── projects/<repo>/            程式專案
│   │   └── .worktrees/<task_id>/   分派任務的 git worktree
│   └── bots/<bot>/                 各 bot 的草稿區
├── library/
│   ├── private/                    私人檔案（預設）；USER.md 在這裡
│   └── team/                       團隊可見
├── inbox/<from>/<request_id>/      別人授權給我的檔案（唯讀）
├── bots/<bot>/
│   ├── persona.md
│   ├── memory.md
│   └── team-notes.md               只有主 bot 有
├── .claude/                        CLAUDE_CONFIG_DIR
├── .codex/                         CODEX_HOME（含 ChatGPT 登入的 auth.json、alcad 產生的 config.toml）
└── .alca/
    └── runs/<run_id>/              mcp.json、settings.json、指令檔副本；保留 7 天
```

## 邏輯路徑
API、MCP 工具、UI 使用「邏輯路徑」，以區域開頭：`workspace/...`、`library/private/...`、`library/team/...`、`inbox/...`。files 的 `Resolve` 把邏輯路徑轉成主機路徑，並確認結果在家目錄內。

M1 只使用 `workspace/`、`library/`、`inbox/`；不接受 client 的主機絕對路徑。`PUT /files?path=<logical>` 用 `application/octet-stream`、單檔 ≤ 100MB，不可上傳 `inbox/` 或 `.alca/`。`workspace/` 上傳完成時由 files 以內容產生不可變的 frozen version，回 `FileEntry.workspace_version`；引擎只拿這個版本，啟動前與回合後核對 manifest，不能用 `chmod` 對 live workspace 冒充版本固定。交付從 Request 回傳的 Delivery manifest 選擇，`GET /deliveries/{id}?name=<顯示名>` 一次回一個檔案。

## TEAM.md
`ALCA_DATA/homes/_team/TEAM.md`，由管理員在 UI 編輯，所有 bots 的指令檔都會帶入。

## frozen workspace 與 worker 狀態

`.alca/workspaces/<version>/manifest.json` 是 UTF-8 JSON：`{version,logical_path,files:[{name,sha256,size}]}`，files 依相對路徑排序，可為空陣列；`manifest.json` 為保留名稱，不列入內容清單。version 為 version 欄位空字串時 JSON 的 SHA-256；資料庫保存最終 JSON 原始位元組的 SHA-256。單檔上傳凍結整個 `workspace/`，版本必須包含剛寫入的檔案。

files 建立的 `.alca`、`workspaces` 與版本屬於 coordinator；mode 維持 0700／0400，先清除複本繼承的來源 ACL，再只以指定成員 uid 的 ACL 授予 `.alca` 與 `workspaces` 穿越、版本目錄列舉及檔案讀取。`.alca/runs/` 與 `.alca/worker-state/` 另授本人讀寫及新增子目錄，worker 不對 coordinator 擁有的 `.alca` 做 chmod。其他成員與群組不新增權限。attempt 放在 `.alca/runs/<run_id>/<attempt_id>/`；程序識別與已停止收據放在 `.alca/worker-state/`，0600 並同步落盤，世代與 pid 啟動時間一起比對。
