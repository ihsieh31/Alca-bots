// T36 的 Web 行為測試設定：手機（390×844）與桌面（1440×900）兩種尺寸。
// 後端全由 tests/support/api.ts 的假世界提供，結果只算 UI 單元與流程測試，
// 不能當真手機或真主機證據（真機走 make verify-host）。
// 先用 `npm run build` 產生 dist；頁面與 API 都由 page.route 提供，不監聽本機埠。
// 網址用 127.0.0.1（loopback 算安全來源，crypto.randomUUID 可用），請求不會真的連出去。
// ALCA_PW_SINGLE_PROCESS=1 時以單一程序啟動 Chromium，給禁止 Mach port 註冊的沙盒使用。
import { defineConfig } from '@playwright/test';

const baseURL = 'http://127.0.0.1:4173';
const launchOptions = {
  ...(process.env.ALCA_PW_SINGLE_PROCESS === '1' ? { args: ['--single-process'] } : {}),
  ...(process.env.ALCA_PW_CHROMIUM ? { executablePath: process.env.ALCA_PW_CHROMIUM } : {}),
};

export default defineConfig({
  testDir: 'tests',
  outputDir: 'test-results',
  fullyParallel: false,
  workers: 1,
  forbidOnly: true,
  retries: 0,
  timeout: 30_000,
  expect: { timeout: 5_000 },
  reporter: [['list']],
  use: {
    baseURL,
    locale: 'zh-TW',
    timezoneId: 'Asia/Taipei',
    trace: 'retain-on-failure',
    screenshot: 'only-on-failure',
    serviceWorkers: 'block',
    acceptDownloads: true,
    launchOptions,
  },
  projects: [
    {
      name: 'mobile',
      use: {
        browserName: 'chromium',
        viewport: { width: 390, height: 844 },
        deviceScaleFactor: 3,
        isMobile: true,
        hasTouch: true,
      },
    },
    {
      name: 'desktop',
      testIgnore: /mobile\.spec\.ts$/,
      use: {
        browserName: 'chromium',
        viewport: { width: 1440, height: 900 },
        deviceScaleFactor: 1,
        isMobile: false,
        hasTouch: false,
      },
    },
  ],
});
