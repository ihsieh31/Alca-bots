# sandbox

> 層：L2 ｜ 層次：3 ｜ 套件：`server/internal/domain/sandbox`（映像定義在 repo 的 `sandbox/`）
> 匯入：files、governance ｜ 被誰使用：mcp；執行結束時由 `run.state_changed` 事件觸發清理

## 職責
在需要時開一個用完即毀的沙盒容器，讓 bot 在裡面執行來路不明的程式；管理掛載、執行、差異檢視、寫回與銷毀。

## 擁有的資料
```
sandboxes(id, run_id, user_id, container_id, image, state[opening|ready|destroyed], work_src, work_clone,
          created_at, last_used_at, destroyed_at)
```

## 提供的操作
```go
Exec(ctx, p Principal, spec ExecSpec) (ExecResult, error)   // 第一次呼叫時自動開啟本次執行的沙盒
Diff(ctx, p Principal) (Diff, error)
Apply(ctx, p Principal, paths []string) (ApplyResult, error)
Close(ctx, runID) error                                      // 執行結束或閒置時
Reconcile(ctx) error                                         // 每 5 分鐘清理殘留
```

## 事件
- 發出：`sandbox.opened`、`sandbox.applied`、`sandbox.closed`
- 訂閱：`run.state_changed`（執行結束時關閉沙盒）

## 需要注入的介面
```go
type ActionGate interface {        // policy 實作
    Ask(ctx, p Principal, a Action, summary string) (ApprovalID, error)
    Wait(ctx, id ApprovalID, max time.Duration) (Outcome, error)
}
```

## 運作方式

### 生命週期
- 每次執行最多一個沙盒，在第一次 `Exec` 時建立；同一次執行的多次 `Exec` 共用它（例如先 `npm install` 再 `npm test`）。
- 執行結束或閒置 5 分鐘 → 銷毀容器、刪除複本。
- `Reconcile` 每 5 分鐘比對容器清單與資料表，銷毀沒有對應執行的容器。

### 掛載
1. 用 `files.Clone` 把本次的工作目錄 clonefile 到 `ALCA_DATA/sandboxes/<id>/work`（瞬間完成、不佔空間）。
2. 透過 `host.Session.ContainerCreate` 建立容器，把複本掛到 `/work`（可讀寫）。容器只看得到這個目錄。

### 執行
- 資源上限：2 CPU、2GB 記憶體、10GB 磁碟、單次指令 10 分鐘（governance 可調）。
- 網路：預設可以連外（安裝套件需要）；`network=false` 時關閉。
- 回傳：exit code、stdout／stderr（各截斷到 64KB，完整內容存檔並附路徑）。

### 寫回
- `Diff` 比較複本與原目錄，列出新增、修改、刪除。
- `Apply(paths)`：
  - 只寫回工作目錄內的一般檔案；
  - `.git/` 內部與符號連結保留在沙盒內；
  - 新增的可執行檔透過 `ActionGate` 請擁有者核准；
  - 寫回後在房間貼出變更摘要卡片，並寫稽核。

### 映像
`alca/sandbox:base`：debian-slim + git、python3、node、常用建置工具。目標 ≤ 400MB。安裝時與升級時預先載入。

### 驅動
- macOS：Apple `container`，由 alca-sessiond 在桌面工作階段內操作【M0 S2】。
- Linux：rootless podman。

## 擴充點
- 更多映像（例如有 GPU 或特定語言工具鏈的映像），由 bot 在 `Exec` 時指定。
- 平行沙盒：之後可以允許一次執行開多個沙盒。

## 驗收重點
- 冷啟動 ≤ 2 秒；結束後 ≤ 5 秒銷毀；殘留容器數 0（GOALS §8.2）。
- 容器內看不到 `/work` 以外的主機檔案（測試列出常見敏感路徑）。
- 寫回規則每一條都有測試。
