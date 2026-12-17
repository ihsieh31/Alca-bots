# Alca Server · M6 離線備份選單

依 [D19](../../../docs/DECISIONS.md) 僅供伺服器主機本機建置、簽名與使用。成員在其他裝置仍使用 PWA。本目標只包含合成資料的備份與收據驗證。未包含安裝精靈、背景服務、正式資料備份、還原、更新或帳號管理。

## 本機建置

使用 macOS 13 或更新版本、Xcode 15 或更新版本、符合 server/go.mod 的本機 Go 與已快取的 Go 依賴。以非 root 帳號在本目錄執行：

```sh
./build-host.sh
```

腳本執行 Swift 測試，建置 SwiftUI 選單與 alca_m6 維護程式，檢查架構、執行 ad hoc 本機簽名及驗證。輸出在新建的 .build/host.XXXXXXXX/Alca Server.app。腳本不安裝、不啟動、不公證，也不需要付費帳號。請勿將本機簽名的 App 分發給成員。

## 主機驗收（needs-host）

1. 依 [維護演練](../../../verify/m6/README.md) 使用本機專用空間、無額外 ACL 的私有目錄與合成資料。下列命令只在全新暫存目錄建立測試資料，請在同一個 shell 使用。

```sh
(
  set -eu
  umask 077
  root=$(mktemp -d)
  cd "$root"
  mkdir -p archive fixture/db fixture/homes/test
  touch .alca-m6-drill
  printf 'test only\n' > fixture/homes/test/fixture.txt
  /usr/bin/sqlite3 fixture/db/alca.sqlite 'CREATE TABLE sample(id INTEGER PRIMARY KEY); INSERT INTO sample DEFAULT VALUES;'
  pwd -P
)
```

2. 手動開啟本機建置的 App，在選單列點選磁碟圖示。選取上一步輸出的目錄（在選取視窗按 ⇧⌘G 貼上路徑）。僅使用 OS admin 群組的非 root 帳號，不會顯示提升權限提示。
3. 點「建立演練備份」。另存收據欄位內完整 ID 與 SHA256 到可信位置。最多保留七份。若清理失敗但已有收據，先保存並驗證。App 不自動儲存路徑、收據或命令輸出。
4. 點「以收據驗證」，應顯示相同 ID。修改摘要一個字元，先前成功狀態應消失，驗證應失敗。重新貼上可信收據後再驗證。重新啟動 App 後須重新選擇資料夾並貼上收據。
5. 在非管理員帳號的自有演練目錄確認操作遭拒，且不產生備份。不得拿正式資料或金鑰測試。

## 可攜測試

在本目錄執行 `swift test -c release`。Linux 僅編譯 DrillCore 與 XCTest，測試資料夾選取、收據解析、狀態切換及實際子程序的參數、結束碼和輸出處理。子程序使用暫存測試程式。App 只執行本身 Contents/Helpers/alca-maintenance，直接傳遞參數，不使用 shell。另以 `go -C ../../../server test -tags alca_m6 ./cmd/alca-maintenance ./internal/edge/control/...` 驗證 Go 維護入口。SwiftUI、Xcode 建置、本機簽名、真正的管理員交接與點選流程須在 Mac 驗證。
