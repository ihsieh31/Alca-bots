// 手機路徑：配對、送出失敗後用同一個 client_id 重送、停止與續跑（需要人確認才從頭重新執行）。
// 只在 mobile 專案（390×844、觸控）跑；假後端結果不是真手機證據，真機走 make verify-host。
import { expect, test } from '@playwright/test';
import { MockWorld, errorBody, mount, seedTeam } from './support/api';

test('testMobilePairSendCancelResume', async ({ page }) => {
  const world = new MockWorld();
  seedTeam(world);
  world.addRoom('u-a', 'r1', '季報整理');
  world.addRun('r1', { id: 'run1', state: 'running', current_attempt_id: 'at1' });
  await mount(page, world, null);

  // 未登入一律導到配對頁。
  await page.goto('/');
  await expect(page).toHaveURL(/\/pair$/);
  const code = page.getByRole('textbox', { name: '開通碼' });
  const name = page.getByRole('textbox', { name: '裝置名稱' });
  const pair = page.getByRole('button', { name: '配對這台裝置' });

  // 空白送出：錯誤就地顯示在欄位下方，不送請求。
  await name.fill('');
  await pair.click();
  await expect(page.locator('#pair-code-error')).toHaveText('請輸入管理員給你的開通碼。');
  await expect(page.locator('#pair-name-error')).toHaveText('請替這台裝置取個名字。');
  await expect(code).toHaveAttribute('aria-invalid', 'true');
  expect(world.requestsTo('POST', '/pair')).toHaveLength(0);

  // 錯的開通碼：伺服器拒絕，錯誤顯示在開通碼欄位。
  await code.fill('WRONG-0000');
  await name.fill('Alice 的 iPhone');
  await pair.click();
  await expect(page.locator('#pair-code-error')).toContainText('開通碼不正確');

  // 正確開通碼：配對後回到對話列表。
  world.pairCodes['ABCD-1234'] = 'u-a';
  await code.fill('ABCD-1234');
  await pair.click();
  await expect(page).toHaveURL(/\/$/);
  const row = page.getByRole('list', { name: '對話列表' }).getByText('季報整理');
  await expect(row).toBeVisible();
  const paired = world.requestsTo('POST', '/pair').at(-1)?.body as { device: { name: string } };
  expect(paired.device.name).toBe('Alice 的 iPhone');

  // 進入對話，第一次送出遇到伺服器錯誤。
  await row.click();
  await expect(page).toHaveURL(/\/rooms\/r1$/);
  const composer = page.getByRole('textbox', { name: '訊息' });
  const send = page.getByRole('button', { name: '送出', exact: true });
  await expect(send).toBeDisabled();
  world.failNext('POST', /^\/rooms\/r1\/messages$/, 500, errorBody('internal'));
  await composer.fill('幫我整理第四季');
  await send.click();
  const pending = page.locator('article[aria-label="尚未送達的訊息"]');
  await expect(pending.locator('.msg-fail[role="alert"]')).toBeVisible();
  await expect(composer).toHaveValue('');

  // 重送用同一個 client_id，伺服器才能去重。
  await pending.getByRole('button', { name: '重送' }).click();
  await expect(pending).toHaveCount(0);
  const log = page.getByRole('log', { name: '對話內容' });
  await expect(log.locator('article[aria-label="我的訊息"]', { hasText: '幫我整理第四季' })).toHaveCount(1);
  const posts = world.requestsTo('POST', '/rooms/r1/messages');
  expect(posts).toHaveLength(2);
  const firstId = (posts[0].body as { client_id: string }).client_id;
  expect(firstId).toBeTruthy();
  expect((posts[1].body as { client_id: string }).client_id).toBe(firstId);

  // 停止：送出 cancel，卡片變成已取消並提供續跑。
  const card = page.locator('section.run-card[aria-label="執行狀態"]');
  await expect(card).toHaveAttribute('data-run-state', 'running');
  await card.getByRole('button', { name: '停止' }).click();
  await expect(card).toHaveAttribute('data-run-state', 'cancelled');
  expect(world.requestsTo('POST', '/runs/run1/cancel')).toHaveLength(1);
  const resume = card.getByRole('button', { name: '續跑' });
  await expect(resume).toBeVisible();

  // 續跑需要從頭重新執行：先問人，選「先不要」就只送出第一次詢問。
  world.freshRequired.add('run1');
  await resume.click();
  const dialog = page.getByRole('alertdialog', { name: '從頭重新執行？' });
  await expect(dialog).toBeVisible();
  await dialog.getByRole('button', { name: '先不要' }).click();
  await expect(dialog).toHaveCount(0);
  expect(world.requestsTo('POST', '/runs/run1/resume')).toHaveLength(1);
  await expect(card).toHaveAttribute('data-run-state', 'cancelled');

  // 再按一次並確認：第二個請求帶同一個 client_id 與 allow_fresh_attempt。
  await resume.click();
  await dialog.getByRole('button', { name: '重新執行' }).click();
  await expect(card).toHaveAttribute('data-run-state', 'queued');
  const resumes = world.requestsTo('POST', '/runs/run1/resume').map((item) => item.body as Record<string, unknown>);
  expect(resumes).toHaveLength(3);
  expect(resumes[1].allow_fresh_attempt).toBe(false);
  expect(resumes[2].allow_fresh_attempt).toBe(true);
  expect(resumes[2].client_id).toBe(resumes[1].client_id);
  expect(resumes[2].expected_attempt_id).toBe('at1');
});
