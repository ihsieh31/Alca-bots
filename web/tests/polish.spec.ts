// M1 介面打磨的行為測試：列表摘要與未讀、房間標題列的 run 狀態與取消、
// 可長高的 composer、請求帶來源工作、依資料顯示「回到原本的工作」、導覽名稱與返回後的捲動位置。
// 假後端結果只驗證 UI 行為，不是真手機證據（真機走 make verify-host）。
import { expect, test } from '@playwright/test';
import { MockWorld, expectNoHorizontalOverflow, mount, seedTeam, waitLive } from './support/api';

test('testRoomListShowsSummaryTimeAndState', async ({ page }) => {
  const world = new MockWorld();
  seedTeam(world);
  world.addRoom('u-a', 'r-run', '季報整理');
  world.addMessage('r-run', 'user', '幫我整理第四季營收');
  world.addRun('r-run', { id: 'run1', state: 'running', current_attempt_id: 'at1' });
  world.addRoom('u-a', 'r-new', '旅遊規劃');
  world.addMessage('r-new', 'bot', '行程表已經排好了');
  world.addRoom('u-a', 'r-empty', '空白對話');
  await page.clock.setFixedTime(new Date('2026-12-17T09:05:00Z'));
  await page.addInitScript(() => {
    localStorage.setItem('alca.seen', JSON.stringify({ 'r-run': 1, 'r-new': 0, 'r-empty': 0 }));
  });
  await mount(page, world, 'u-a');
  await page.goto('/');
  await waitLive(page);

  const list = page.getByRole('list', { name: '對話列表' });
  const running = list.locator('a.room-row', { hasText: '季報整理' });
  await expect(running).toContainText('你：幫我整理第四季營收');
  await expect(running).toContainText('5 分鐘前');
  await expect(running.locator('.room-row-live')).toBeVisible();
  await expect(running).toHaveAttribute('aria-label', /季報整理，(思考中|執行中)/);

  const unread = list.locator('a.room-row', { hasText: '旅遊規劃' });
  await expect(unread).toContainText('行程表已經排好了');
  await expect(unread).toHaveClass(/is-unread/);
  await expect(unread.locator('.room-row-unread')).toBeVisible();
  await expect(unread).toHaveAttribute('aria-label', '旅遊規劃，有新訊息');

  await expect(list.locator('a.room-row', { hasText: '空白對話' })).toContainText('還沒有訊息');
  await expect(page.getByText('點開查看對話')).toHaveCount(0);
  // /rooms 的投影一次回傳，房間清單不逐房抓歷史或 run。
  expect(world.requestsTo('GET', '/runs')).toHaveLength(0);
  expect(world.requestsTo('GET', '/rooms/r-run/messages')).toHaveLength(0);
  expect(world.requestsTo('GET', '/rooms/r-new/messages')).toHaveLength(0);

  // 進房看過後返回，未讀標記消失。
  await unread.click();
  await expect(page).toHaveURL(/\/rooms\/r-new$/);
  await expect(page.getByRole('log', { name: '對話內容' })).toContainText('行程表已經排好了');
  await page.goBack();
  await expect(page).toHaveURL(/\/$/);
  await expect(unread).not.toHaveClass(/is-unread/);
  await expect(unread.locator('.room-row-unread')).toHaveCount(0);
  await expectNoHorizontalOverflow(page);
});

test('testRoomHeaderShowsRunStateAndCancelsOnce', async ({ page }) => {
  const world = new MockWorld();
  seedTeam(world);
  world.addRoom('u-a', 'r1', '季報整理');
  world.addRun('r1', { id: 'run1', state: 'running', current_attempt_id: 'at1' });
  await mount(page, world, 'u-a');
  await page.goto('/rooms/r1');
  await waitLive(page);

  await expect(page.getByRole('heading', { name: '季報整理', exact: true })).toBeVisible();
  const status = page.locator('p.topbar-sub');
  await expect(status).toHaveAttribute('aria-label', /^執行狀態：/);

  const cancel = page.getByRole('button', { name: '取消執行' });
  await expect(cancel).toBeVisible();
  const held = world.hold('POST', '/runs/run1/cancel');
  await cancel.dblclick();
  await held.arrived;
  held.release();
  await expect(status).toHaveAttribute('aria-label', '執行狀態：已取消');
  await expect(cancel).toHaveCount(0);
  expect(world.requestsTo('POST', '/runs/run1/cancel')).toHaveLength(1);
});

test('testComposerGrowsFocusesAndSendsOnEnter', async ({ page }) => {
  const world = new MockWorld();
  seedTeam(world);
  world.addRoom('u-a', 'r-a', '季報整理');
  await mount(page, world, 'u-a');
  await page.goto('/rooms/r-a');
  await waitLive(page);

  const input = page.getByRole('textbox', { name: '訊息' });
  const box = page.locator('.composer-box');
  const size = await box.boundingBox();
  expect(size).not.toBeNull();
  // 點輸入框旁邊的留白也要聚焦到輸入框。
  await box.click({ position: { x: 4, y: (size?.height ?? 44) / 2 } });
  await expect(input).toBeFocused();
  expect((await input.boundingBox())?.height ?? 0).toBeGreaterThanOrEqual(44);

  await page.keyboard.type('line1');
  await page.keyboard.press('Shift+Enter');
  await page.keyboard.type('line2');
  await expect(input).toHaveValue('line1\nline2');
  expect(world.requestsTo('POST', '/rooms/r-a/messages')).toHaveLength(0);
  await expect.poll(async () => (await input.boundingBox())?.height ?? 0).toBeGreaterThan(44);

  await page.keyboard.press('Enter');
  await expect(input).toHaveValue('');
  await expect.poll(() => world.requestsTo('POST', '/rooms/r-a/messages').length).toBe(1);
  const body = world.requestsTo('POST', '/rooms/r-a/messages')[0].body as { text: string };
  expect(body.text).toBe('line1\nline2');
});

test('testNewRequestCarriesSourceRun', async ({ page }) => {
  const world = new MockWorld();
  seedTeam(world);
  await mount(page, world, 'u-b');
  await page.goto('/inbox');
  await waitLive(page);

  await page.getByRole('button', { name: '新增請求' }).click();
  const owner = page.getByLabel('對象');
  if ((await owner.evaluate((element) => element.tagName)) === 'SELECT') await owner.selectOption('u-a');
  else await owner.fill('u-a');
  await page.getByRole('textbox', { name: '說明' }).fill('第四季財報 PDF');
  await page.getByRole('textbox', { name: '用途' }).fill('做 Q4 簡報');
  await page.getByRole('textbox', { name: '路徑' }).fill('workspace/reports/q4.pdf');
  await page.getByRole('textbox', { name: '來源工作' }).fill('run-x');
  await page.getByRole('button', { name: '送出請求' }).click();

  await expect.poll(() => world.requestsTo('POST', '/access-requests').length).toBe(1);
  const body = world.requestsTo('POST', '/access-requests')[0].body as { source_run_id?: string };
  expect(body.source_run_id).toBe('run-x');
});

test('testReturnToSourceRunWithoutPreloadedRun', async ({ page }) => {
  const world = new MockWorld();
  seedTeam(world);
  world.addRoom('u-a', 'r-other', '別的對話');
  world.addRoom('u-a', 'r-a', '季報整理');
  world.addRun('r-a', { id: 'run-a', state: 'parked', current_attempt_id: 'at1' });
  world.requests.push({
    id: 'ar1',
    requester_user_id: 'u-a',
    requester_name: 'Alice',
    owner_user_id: 'u-b',
    owner_name: 'Bob',
    description: '第四季財報 PDF',
    reason: '做 Q4 簡報',
    source_run_id: 'run-a',
    state: 'pending',
    paths: ['workspace/reports/q4.pdf'],
    created_at: '2026-12-17T09:00:00Z',
    expires_at: '2026-12-24T09:00:00Z',
    delivery: null,
  });
  await mount(page, world, 'u-a');
  // 直接打開收件匣：原本的 run 還沒載入，按鈕仍要依請求資料出現。
  await page.goto('/inbox');
  await waitLive(page);
  const card = page.locator('article[aria-label="送給Bob的請求"]');
  const back = card.getByRole('button', { name: '回到原本的工作' });
  await expect(back).toBeVisible();
  await back.click();
  await expect(page).toHaveURL(/\/rooms\/r-a$/);
  expect(world.requestsTo('GET', '/runs/run-a')).toHaveLength(1);
  expect(world.requestsTo('GET', '/runs').every((item) => !item.search.includes('r-other'))).toBe(true);
});

test('testNavigationLandmarksHaveDistinctNames', async ({ page }, testInfo) => {
  const world = new MockWorld();
  seedTeam(world);
  await mount(page, world, 'u-a');
  await page.goto('/');
  await waitLive(page);
  const name = testInfo.project.name === 'mobile' ? '頁籤導覽' : '側欄導覽';
  await expect(page.getByRole('navigation', { name })).toBeVisible();
  await expect(page.getByRole('navigation', { name: '主要導覽' })).toHaveCount(0);
});

test('testListKeepsScrollAfterReturningFromRoom', async ({ page }) => {
  const world = new MockWorld();
  seedTeam(world);
  for (let index = 1; index <= 30; index += 1) {
    const id = `r${index}`;
    world.addRoom('u-a', id, `對話 ${index}`);
    world.addMessage(id, 'bot', `第 ${index} 則摘要`);
  }
  await mount(page, world, 'u-a');
  await page.goto('/');
  await waitLive(page);
  const list = page.getByRole('list', { name: '對話列表' });
  await expect(list.locator('a.room-row')).toHaveCount(30);

  // 大標題捲出畫面後，標題列才顯示小標題；同一時間只有一個「對話」標題。
  const small = page.locator('h1.topbar-title');
  await expect(small).toHaveAttribute('aria-hidden', 'true');
  await page.evaluate(() => window.scrollTo(0, 600));
  await expect.poll(() => page.evaluate(() => Math.round(window.scrollY))).toBeGreaterThan(500);
  await expect(small).not.toHaveAttribute('aria-hidden', 'true');
  await expect(page.getByRole('heading', { name: '對話', exact: true })).toHaveCount(1);
  // 用座標點擊畫面正中央那一列，避免 Playwright 為了點擊而改變捲動位置。
  const before = await page.evaluate(() => Math.round(window.scrollY));
  expect(before).toBeGreaterThan(500);
  const box = await list.boundingBox();
  const tapX = Math.round((box?.x ?? 0) + (box?.width ?? 200) / 2);
  const tapY = Math.round((page.viewportSize()?.height ?? 800) / 2);
  const picked = await page.evaluate(
    ([x, y]) => document.elementFromPoint(x, y)?.closest('a.room-row')?.getAttribute('href') ?? '',
    [tapX, tapY],
  );
  expect(picked).toMatch(/^\/rooms\/r\d+$/);
  const target = list.locator(`a.room-row[href="${picked}"]`);
  await page.mouse.click(tapX, tapY);
  await expect(page).toHaveURL(new RegExp(`${picked}$`));
  await page.goBack();
  await expect(page).toHaveURL(/\/$/);
  await expect(target).toBeVisible();
  await expect.poll(async () => Math.abs((await page.evaluate(() => window.scrollY)) - before)).toBeLessThanOrEqual(5);
});
