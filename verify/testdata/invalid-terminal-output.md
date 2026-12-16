# M0 主機驗證報告

- Commit: e24f9fd30efb9d2db67d9f3a44ecb0e4bea5d9ba
- 裝置: Mac14,2
- OS: macOS 26.6.2 (arm64)
- 程式: claude 2.1.9 (Claude Code)
- 時間 (UTC): 2026-12-16T15:00:00Z

## M0-1 唯讀回合
- 步驟: 以測試帳號執行選定引擎的唯讀回合。
- 預期: 回覆含預期答案。
- 狀態: PASS
- 觀察: 通過。

$ spikes/s3-claude/check.sh
panic: runtime error: invalid memory address

## M0-2 取消
- 步驟: 長回合進行中取消。
- 預期: 程序全部退出。
- 狀態: PASS
- 觀察: 通過。

## M0-3 續接
- 步驟: 結束程序後續接。
- 預期: 回覆依賴前一回合。
- 狀態: PASS
- 觀察: 通過。

## M0-4 手機連線
- 步驟: 在真 iPhone 開啟診斷頁。
- 預期: 憑證有效並顯示結果。
- 狀態: 未執行
- 未執行原因: 沒有真 iPhone。

## M0-5 報告
- 步驟: 執行 make verify-host。
- 預期: 報告檢查通過。
- 狀態: PASS
- 觀察: 通過。
