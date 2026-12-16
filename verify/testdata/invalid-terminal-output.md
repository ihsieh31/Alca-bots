# M0 主機驗證報告

- Commit: e24f9fd30efb9d2db67d9f3a44ecb0e4bea5d9ba
- 裝置: Mac14,2
- OS: macOS 26.6.2 (arm64)
- 程式: claude 2.1.9 (Claude Code) sha256 0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef build OK
- 時間 (UTC): 2026-12-16T15:00:00Z

## M0-1 唯讀回合
- 步驟: 以測試帳號執行選定引擎的唯讀回合，確認預期答案、程序擁有者與唯讀限制。
- 預期: 回覆含預期答案；引擎程序屬於測試帳號；修改唯讀樣本或讀取工作區外檔案失敗。
- 狀態: PASS
- 原因: passed

$ spikes/s3-claude/check.sh
panic: runtime error: invalid memory address

## M0-2 取消
- 步驟: 長回合進行中取消引擎程序群組。
- 預期: 程序群組在時限內全部退出，沒有殘留子程序。
- 狀態: FAIL
- 原因: check_failed

## M0-3 續接
- 步驟: 結束引擎程序後以保存的 session 識別續接並提問。
- 預期: 續接後的回覆依賴前一回合內容。
- 狀態: PASS
- 原因: passed

## M0-4 手機連線
- 步驟: 啟動只聽 loopback 的診斷頁，以 Tailscale Serve 轉成 tailnet HTTPS，在真 iPhone 開啟。
- 預期: 憑證有效，頁面顯示 M0-1 的回合識別與結果。
- 狀態: 未執行
- 原因: m0_1_not_passed

## M0-5 報告
- 步驟: 執行 make verify-host，彙整結果並產生清理摘要。
- 預期: verify/reports/ 只有清理過的摘要，原始輸出在 verify/local/，報告檢查通過。
- 狀態: PASS
- 原因: passed
