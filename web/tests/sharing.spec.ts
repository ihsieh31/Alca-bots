// 跨人取檔：B 只看到請求本身（看不到 A 的來源 run），核准後 A 下載並回到原本的工作。
// 假後端只驗證 UI 流程，不是真主機證據。
import { readFile } from 'node:fs/promises';
import { expect, test, type Page } from '@playwright/test';
import { MockWorld, mount, secondPage, seedTeam, waitLive } from './support/api';

function mainNav(page: Page, name: string) {
  return page.getByRole('link', { name, exact: true }).filter({ visible: true }).first();
}

test('testHumanFileHandoff', async ({ page, browser }, testInfo) => {
  const world = new MockWorld();
  seedTeam(world);
  world.addRoom('u-a', 'r-a', '年終簡報製作');
  world.addMessage('r-a', 'user', '需要 Bob 的季報');
  world.addRun('r-a', { id: 'run-a', state: 'waiting_approval', current_attempt_id: 'at1' });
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

  // A 先在自己的工作裡，請求從這個 run 發出。
  const alice = await mount(page, world, 'u-a');
  await page.goto('/rooms/r-a');
  await waitLive(page);
  await expect(page.locator('section.run-card[aria-label="執行狀態"]')).toBeVisible();

  // B 在另一台裝置打開收件匣。
  const bobPage = await secondPage(browser, page, testInfo);
  await mount(bobPage, world, 'u-b');
  await bobPage.goto('/inbox');
  const decide = bobPage.locator('article.request-card', { hasText: '第四季財報 PDF' });
  await expect(decide).toBeVisible();
  await expect(decide).toHaveAttribute('aria-label', /^來自.+的請求$/);
  await expect(decide).toContainText('用途：做 Q4 簡報');
  // B 只能看到說明、用途與路徑，看不到 A 的來源 run，也沒有回到工作的入口。
  await expect(decide).not.toContainText('run-a');
  await expect(decide.getByRole('button', { name: '回到原本的工作' })).toHaveCount(0);
  await expect(bobPage.locator('body')).not.toContainText('年終簡報製作');

  // B 直接開 A 的對話網址：沒有資料，只有找不到。
  await bobPage.goto('/rooms/r-a');
  await expect(bobPage.getByText('找不到這段對話')).toBeVisible();
  await expect(bobPage.locator('body')).not.toContainText('需要 Bob 的季報');

  // 回收件匣：取消勾選後不能核准，錯誤就地顯示。
  await bobPage.goto('/inbox');
  const box = decide.getByRole('checkbox', { name: '交付 workspace/reports/q4.pdf' });
  await expect(box).toBeChecked();
  await decide.locator('label.check-row').click();
  await expect(box).not.toBeChecked();
  await decide.getByRole('button', { name: '核准' }).click();
  await expect(decide.locator('p.field-error[role="alert"]')).toHaveText('請至少勾選一個要交付的檔案。');
  expect(world.requestsTo('POST', '/access-requests/ar1/decide')).toHaveLength(0);

  await decide.locator('label.check-row').click();
  await decide.getByRole('button', { name: '核准' }).click();
  await expect(decide).toHaveCount(0);
  const history = bobPage.getByRole('region', { name: '已處理' }).locator('li', { hasText: '第四季財報 PDF' });
  await expect(history).toContainText('已交付');
  const decision = world.requestsTo('POST', '/access-requests/ar1/decide')[0].body as Record<string, unknown>;
  expect(decision.approve).toBe(true);
  expect(decision.selection).toEqual(['workspace/reports/q4.pdf']);

  // A 收到通知，在應用程式內切到收件匣（保留剛才看過的 run）。
  await alice.push({ type: 'refresh', resource: 'requests' });
  if (testInfo.project.name === 'mobile') {
    // 手機在對話裡沒有底部分頁列：先用頂端返回回到列表，再切到收件匣。
    await page.getByRole('button', { name: '返回' }).click();
    await expect(page).toHaveURL(/\/$/);
  }
  await mainNav(page, '收件匣').click();
  await expect(page).toHaveURL(/\/inbox$/);
  const sent = page.locator('article[aria-label="送給Bob的請求"]');
  await expect(sent).toContainText('已交付');

  const downloadEvent = page.waitForEvent('download');
  await sent.getByRole('button', { name: '下載 q4.pdf' }).click();
  const download = await downloadEvent;
  expect(download.suggestedFilename()).toBe('q4.pdf');
  const saved = await download.path();
  expect(await readFile(saved, 'utf8')).toBe('內容：workspace/reports/q4.pdf');

  // 回到原本的工作：回到發出請求的對話。
  await sent.getByRole('button', { name: '回到原本的工作' }).click();
  await expect(page).toHaveURL(/\/rooms\/r-a$/);
  await expect(page.getByRole('log', { name: '對話內容' })).toContainText('需要 Bob 的季報');
});

test('testNewRequestInlineErrors', async ({ page }) => {
  const world = new MockWorld();
  seedTeam(world);
  await mount(page, world, 'u-b');
  await page.goto('/inbox');
  await page.getByRole('button', { name: '新增請求' }).click();
  const dialog = page.getByRole('dialog', { name: '新增請求' });
  await expect(dialog).toBeVisible();

  await dialog.getByRole('button', { name: '送出請求' }).click();
  await expect(dialog.locator('p.field-error[role="alert"]')).toHaveCount(4);
  await expect(dialog).toContainText('請指定要向誰請求。');
  await expect(dialog).toContainText('至少填一個路徑。');

  // 修正欄位時，那一欄的錯誤立即消失。
  await dialog.getByRole('textbox', { name: '說明' }).fill('季報');
  await expect(dialog).not.toContainText('請說明需要哪些檔案。');

  await dialog.getByRole('combobox', { name: '對象' }).selectOption('u-a');
  await dialog.getByRole('textbox', { name: '用途' }).fill('做簡報');
  const pathField = dialog.getByRole('textbox', { name: '路徑' });
  // 主機路徑或沒有區域前綴的路徑要擋在用戶端，就地提示正確格式。
  await pathField.fill('reports/q4.pdf');
  await dialog.getByRole('button', { name: '送出請求' }).click();
  await expect(dialog).toContainText('路徑要從 workspace/');
  await expect(pathField).toHaveAttribute('aria-invalid', 'true');
  expect(world.requestsTo('POST', '/access-requests')).toHaveLength(0);
  await pathField.fill('workspace/reports/q4.pdf');
  await dialog.getByRole('button', { name: '送出請求' }).click();
  await expect(dialog).toHaveCount(0);
  const created = world.requestsTo('POST', '/access-requests');
  expect(created).toHaveLength(1);
  expect((created[0].body as Record<string, unknown>).paths).toEqual(['workspace/reports/q4.pdf']);
  await expect(page.locator('article.request-card', { hasText: '季報' })).toBeVisible();
});

test('testMemberStartsFileRequestFromRunWithDirectory', async ({ page }) => {
  const world = new MockWorld();
  seedTeam(world);
  world.addRoom('u-b', 'r-b', 'Bob 的對話');
  world.addRun('r-b', { id: 'run-b', state: 'running', current_attempt_id: 'at1' });
  await mount(page, world, 'u-b');
  await page.goto('/rooms/r-b');
  await waitLive(page);

  await page.getByRole('button', { name: '從這個工作請求檔案' }).click();
  const dialog = page.getByRole('dialog', { name: '新增請求' });
  await expect(dialog).toBeVisible();
  await expect(dialog.getByRole('textbox', { name: '來源工作' })).toHaveValue('run-b');
  const owner = dialog.getByRole('combobox', { name: '對象' });
  await expect(owner).toBeEnabled();
  await expect(owner.getByRole('option', { name: 'Bob' })).toHaveCount(0);
  await owner.selectOption({ label: 'Alice' });
  await dialog.getByRole('textbox', { name: '說明' }).fill('報表');
  await dialog.getByRole('textbox', { name: '用途' }).fill('做簡報');
  await dialog.getByRole('textbox', { name: '路徑' }).fill('workspace/report.txt');
  await dialog.getByRole('button', { name: '送出請求' }).click();
  await expect(dialog).toHaveCount(0);
  expect(world.requestsTo('GET', '/admin/users').filter((req) => req.user === 'u-b')).toHaveLength(0);
  expect(world.requestsTo('POST', '/access-requests').at(-1)?.body).toMatchObject({
    owner_user_id: 'u-a', source_run_id: 'run-b',
  });
});
