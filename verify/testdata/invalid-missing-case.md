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

## M0-5 報告
- 步驟: 執行 make verify-host，彙整結果並產生清理摘要。
- 預期: verify/reports/ 只有清理過的摘要，原始輸出在 verify/local/，報告檢查通過。
- 狀態: PASS
- 原因: passed
