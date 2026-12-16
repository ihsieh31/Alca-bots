// 版面驗收：390×844（手機）與 1440×900（桌面）各頁截圖，檢查水平溢出、關鍵元件、觸控區、
// 鍵盤焦點、深色模式與減少動態，以及開房後返回的導覽行為。假後端，不是真手機證據。
import { expect, test, type Page } from '@playwright/test';
import { MockWorld, expectNoHorizontalOverflow, expectTouchTargets, mount, seedTeam } from './support/api';

function seedLayout(world: MockWorld): void {
  seedTeam(world);
  world.addRoom('u-a', 'r-a', '年終簡報製作：整理第四季營收與各部門成長數字的長標題');
  world.addMessage('r-a', 'user', '幫我把 Q4 營收整理成三張投影片，並附上與去年同期的比較。');
  world.addMessage('r-a', 'bot', '好的，我會先讀取財報，再整理成三張投影片。');
  world.addRoom('u-a', 'r-b', '週會紀錄');
}

async function focusRingVisible(page: Page): Promise<boolean> {
  return page.evaluate(() => {
    const active = document.activeElement as HTMLElement | null;
    if (!active || active === document.body) return false;
    const style = getComputedStyle(active);
    const outline = style.outlineStyle !== 'none' && parseFloat(style.outlineWidth) > 0;
    const ring = style.boxShadow !== 'none';
    return outline || ring;
  });
}

test('testMobileAndDesktopLayout', async ({ page }, testInfo) => {
  const mobile = testInfo.project.name === 'mobile';
  const world = new MockWorld();
  seedLayout(world);
  await mount(page, world, 'u-a');

  const checkChrome = async () => {
    if (mobile) {
      await expect(page.locator('nav.tabbar')).toBeVisible();
      await expect(page.locator('aside.sidebar')).toBeHidden();
    } else {
      await expect(page.locator('aside.sidebar')).toBeVisible();
      await expect(page.locator('nav.tabbar')).toBeHidden();
    }
  };

  // 對話列表。
  await page.goto('/');
  const list = page.getByRole('list', { name: '對話列表' });
  await expect(list).toContainText('週會紀錄');
  await checkChrome();
  await expectNoHorizontalOverflow(page);
  if (mobile) await expectTouchTargets(page, 'body');
  // 大標題與標題列不重複：「對話」只以一個看得到的標題出現。
  await expect(page.getByRole('heading', { name: '對話', exact: true })).toHaveCount(1);
  await page.screenshot({ path: testInfo.outputPath('list.png'), fullPage: true });

  // 鍵盤 Tab：第一個可聚焦元件要有看得到的焦點樣式。
  await page.keyboard.press('Tab');
  expect(await focusRingVisible(page), '鍵盤焦點要看得到').toBe(true);

  // 對話：長標題不撐破版面，輸入框與送出鍵在畫面內。
  await list.getByRole('link', { name: /年終簡報製作/ }).click();
  await expect(page).toHaveURL(/\/rooms\/r-a$/);
  const log = page.getByRole('log', { name: '對話內容' });
  await expect(log).toContainText('三張投影片');
  const composer = page.getByRole('textbox', { name: '訊息' });
  await expect(composer).toBeVisible();
  await expect(composer).toBeInViewport();
  await expect(page.getByRole('button', { name: '送出' })).toBeInViewport();
  await expectNoHorizontalOverflow(page);
  if (mobile) {
    await expect(page.getByRole('button', { name: '返回' })).toBeVisible();
    await expectTouchTargets(page, 'body');
    const inputHeight = await composer.evaluate((element) => element.getBoundingClientRect().height);
    expect(inputHeight, '訊息框至少 44px').toBeGreaterThanOrEqual(44);
    const boxHeight = await page.locator('.composer-box').evaluate((element) => element.getBoundingClientRect().height);
    expect(boxHeight).toBeGreaterThanOrEqual(44);
  }
  await page.screenshot({ path: testInfo.outputPath('room.png'), fullPage: false });

  // 瀏覽器返回回到列表，與頂端返回一致。
  await page.goBack();
  await expect(page).toHaveURL(/\/$/);
  await expect(list).toContainText('週會紀錄');

  // 收件匣。
  await page.goto('/inbox');
  await expect(page.getByRole('button', { name: '新增請求' })).toBeVisible();
  await checkChrome();
  await expectNoHorizontalOverflow(page);
  if (mobile) await expectTouchTargets(page, 'body');
  await page.screenshot({ path: testInfo.outputPath('inbox.png'), fullPage: true });

  // 深色模式＋減少動態：版面同樣不溢出，主色背景真的切成深色。
  await page.emulateMedia({ colorScheme: 'dark', reducedMotion: 'reduce' });
  await page.goto('/');
  await expect(list).toContainText('週會紀錄');
  await expectNoHorizontalOverflow(page);
  const background = await page.evaluate(() => getComputedStyle(document.body).backgroundColor);
  const channels = (background.match(/\d+(\.\d+)?/g) ?? []).slice(0, 3).map(Number);
  expect(channels.length, `背景色 ${background}`).toBe(3);
  expect(Math.max(...channels), `深色模式背景 ${background}`).toBeLessThan(80);
  const duration = await page.evaluate(() => {
    const target = document.querySelector('.btn, button') as HTMLElement | null;
    return target ? getComputedStyle(target).transitionDuration : '0s';
  });
  expect(duration.split(',').every((value) => parseFloat(value) <= 0.01), `減少動態下轉場 ${duration}`).toBe(true);
  await page.screenshot({ path: testInfo.outputPath('list-dark.png'), fullPage: true });
  await list.getByRole('link', { name: /年終簡報製作/ }).click();
  await expect(page.getByRole('log', { name: '對話內容' })).toContainText('三張投影片');
  await page.screenshot({ path: testInfo.outputPath('room-dark.png'), fullPage: false });
});
