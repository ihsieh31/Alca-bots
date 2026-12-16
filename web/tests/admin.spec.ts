// 管理與撤銷：成員管理、開通碼、停用確認、政策儲存、非管理者被擋；撤銷後畫面不留資料。
// 假後端只驗證 UI 流程，不是真主機證據。
import { expect, test } from '@playwright/test';
import { MockWorld, mount, secondPage, seedTeam, waitLive } from './support/api';

test('testAdminMemberManagement', async ({ page, browser }, testInfo) => {
  const world = new MockWorld();
  seedTeam(world);
  await mount(page, world, 'u-a');
  await page.goto('/admin');
  const members = page.locator('ul.member-list');
  await expect(members).toContainText('Bob');

  // 新增成員：帳號名稱不合規時錯誤就地顯示，不送出。
  await page.getByRole('button', { name: '新增成員' }).click();
  const sheet = page.getByRole('dialog', { name: '新增成員' });
  await expect(sheet).toBeVisible();
  await sheet.getByRole('textbox', { name: '帳號名稱' }).fill('Amy Chen');
  await sheet.getByRole('button', { name: '建立成員' }).click();
  await expect(sheet.locator('#new-member-name-error')).toContainText('帳號名稱用 2–31 個小寫英文');
  await expect(sheet.getByRole('textbox', { name: '帳號名稱' })).toHaveAttribute('aria-invalid', 'true');
  expect(world.requestsTo('POST', '/admin/users')).toHaveLength(0);

  // 修正後送出：錯誤消失，帶 client_id 建立。
  await sheet.getByRole('textbox', { name: '帳號名稱' }).fill('amy');
  await expect(sheet.locator('#new-member-name-error')).toHaveCount(0);
  await sheet.getByRole('textbox', { name: '顯示名稱' }).fill('Amy 陳');
  await sheet.getByRole('button', { name: '建立成員' }).click();
  await expect(sheet).toHaveCount(0);
  const created = world.requestsTo('POST', '/admin/users');
  expect(created).toHaveLength(1);
  const createBody = created[0].body as Record<string, unknown>;
  expect(createBody).toMatchObject({ name: 'amy', display_name: 'Amy 陳', role: 'member' });
  expect(typeof createBody.client_id).toBe('string');
  await expect(members).toContainText('Amy 陳');

  // 擁有者把 Bob 升為管理員。
  await page.getByRole('combobox', { name: 'Bob 的角色' }).selectOption('admin');
  await expect.poll(() => world.requestsTo('PATCH', '/admin/users/u-b').length).toBe(1);
  expect(world.requestsTo('PATCH', '/admin/users/u-b')[0].body).toEqual({ role: 'admin' });
  await expect(page.getByRole('combobox', { name: 'Bob 的角色' })).toHaveValue('admin');

  // 產生開通碼。
  await page.getByRole('button', { name: '產生開通碼 Bob' }).click();
  const invite = page.getByRole('dialog', { name: 'Bob 的開通碼' });
  await expect(invite.locator('.code-display')).toHaveText('INVITE-bob');
  await invite.getByRole('button', { name: '完成' }).click();
  await expect(invite).toHaveCount(0);

  // 停用是破壞性操作：先取消，不能送出；再確認，送出 state=disabled。
  await page.getByRole('button', { name: '停用成員 Bob' }).click();
  const confirmDialog = page.getByRole('alertdialog', { name: '停用 Bob？' });
  await expect(confirmDialog).toBeVisible();
  await confirmDialog.getByRole('button', { name: '取消' }).click();
  await expect(confirmDialog).toHaveCount(0);
  expect(world.requestsTo('PATCH', '/admin/users/u-b')).toHaveLength(1);

  await page.getByRole('button', { name: '停用成員 Bob' }).click();
  await page.getByRole('alertdialog', { name: '停用 Bob？' }).getByRole('button', { name: '停用', exact: true }).click();
  await expect.poll(() => world.requestsTo('PATCH', '/admin/users/u-b').length).toBe(2);
  expect(world.requestsTo('PATCH', '/admin/users/u-b')[1].body).toEqual({ state: 'disabled' });
  const bobRow = members.locator('li', { hasText: '@bob' });
  await expect(bobRow).toContainText('已停用');
  await expect(bobRow.getByRole('button', { name: '停用成員 Bob' })).toHaveCount(0);

  // 政策：填上同時執行上限並儲存。
  await page.getByRole('textbox', { name: '同時執行上限' }).fill('3');
  await page.getByRole('button', { name: '儲存政策' }).click();
  await expect(page.locator('.policy-saved')).toHaveText('已儲存');
  const saved = world.requestsTo('PUT', '/admin/policies');
  expect(saved).toHaveLength(1);
  expect(saved[0].search).toContain('scope=org');
  expect((saved[0].body as Record<string, unknown>).max_concurrent_runs).toBe(3);

  // 一般成員打開管理頁只看到沒有權限，不送出管理 API。
  const fresh = new MockWorld();
  seedTeam(fresh);
  const bobPage = await secondPage(browser, page, testInfo);
  await mount(bobPage, fresh, 'u-b');
  await bobPage.goto('/admin');
  await expect(bobPage.getByText('沒有權限')).toBeVisible();
  await expect(bobPage.getByRole('button', { name: '新增成員' })).toHaveCount(0);
  expect(fresh.requestsTo('POST', '/admin/users')).toHaveLength(0);
  expect(fresh.requestsTo('PUT', '/admin/policies')).toHaveLength(0);
});

test('testRevocationClearsScreen', async ({ page }) => {
  const world = new MockWorld();
  seedTeam(world);
  world.addRoom('u-a', 'r-secret', '機密併購案');
  world.addMessage('r-secret', 'user', '估值請用第三版');
  const app = await mount(page, world, 'u-a');

  await page.goto('/');
  await page.getByRole('link', { name: /機密併購案/ }).first().click();
  await expect(page).toHaveURL(/\/rooms\/r-secret$/);
  const log = page.getByRole('log', { name: '對話內容' });
  await expect(log).toContainText('估值請用第三版');
  await waitLive(page);

  // 裝置在別處被撤銷：串流收到 401，畫面要回配對頁，DOM 不能留下任何資料。
  app.session.user = null;
  await app.streamUnauthorized();
  await expect(page).toHaveURL(/\/pair$/);
  await expect(page.locator('body')).not.toContainText('機密併購案');
  await expect(page.locator('body')).not.toContainText('估值請用第三版');

  // 瀏覽器返回也不能把舊畫面叫回來。
  await page.goBack().catch(() => undefined);
  await expect(page).toHaveURL(/\/pair$/);
  await expect(page.locator('body')).not.toContainText('機密併購案');
  await expect(page.locator('body')).not.toContainText('估值請用第三版');
});

test('testRevokeOtherDeviceAndLogout', async ({ page }) => {
  const world = new MockWorld();
  seedTeam(world);
  world.addDevice('u-a', 'd-a2', 'Alice 的 iPad');
  world.addRoom('u-a', 'r-a', '年終簡報製作');
  await mount(page, world, 'u-a');
  await page.goto('/me');
  const deviceList = page.getByRole('list', { name: '已配對的裝置' });
  await expect(deviceList).toContainText('Alice 的 iPad');
  await expect(page.getByRole('button', { name: '撤銷裝置 Alice 的 iPhone' })).toHaveCount(0);

  // 撤銷另一台裝置：先確認，確認後送出 DELETE，這台仍保持登入。
  await page.getByRole('button', { name: '撤銷裝置 Alice 的 iPad' }).click();
  await page.getByRole('alertdialog', { name: '撤銷「Alice 的 iPad」？' }).getByRole('button', { name: '撤銷', exact: true }).click();
  await expect.poll(() => world.requestsTo('DELETE', '/devices/d-a2').length).toBe(1);
  await expect(page).toHaveURL(/\/me$/);

  // 登出這台裝置：撤銷目前裝置後回配對頁，沒有任何資料殘留。
  await page.getByRole('button', { name: '登出這台裝置' }).click();
  await page.getByRole('alertdialog', { name: '登出這台裝置？' }).getByRole('button', { name: '登出', exact: true }).click();
  await expect(page).toHaveURL(/\/pair$/);
  expect(world.requestsTo('DELETE', '/devices/d-a')).toHaveLength(1);
  await expect(page.locator('body')).not.toContainText('年終簡報製作');
  await expect(page.locator('body')).not.toContainText('Alice 的 iPad');
});
