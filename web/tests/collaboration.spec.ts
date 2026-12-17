// 可選的 M2 畫面：這套測試驗證瀏覽器行為與請求形狀，不是真引擎的多人驗收。
import { expect, test, type Page } from '@playwright/test';
import { errorBody, expectNoHorizontalOverflow, MockWorld, mount, seedTeam, waitLive } from './support/api';

function collaborationLink(page: Page) {
  return page.getByRole('link', { name: '協作', exact: true }).filter({ visible: true });
}

test('M1 default and unavailable sessions do not show the preview', async ({ page }) => {
  const world = new MockWorld();
  seedTeam(world);
  world.addRoom('u-a', 'old', '原本的對話');
  await mount(page, world, 'u-a');

  await page.goto('/');
  await waitLive(page);
  await expect.poll(() => world.requestsTo('GET', '/preview/bots').length).toBe(1);
  await expect(collaborationLink(page)).toHaveCount(0);
  await expect(page.getByRole('list', { name: '對話列表' }).getByText('原本的對話')).toBeVisible();
  await page.goto('/collaboration');
  await expect(page.getByText('目前未開啟協作預覽')).toBeVisible();
  await expect(page.getByRole('button', { name: '新增專職 bot' })).toHaveCount(0);
  expect(world.requestsTo('POST', '/preview/bots')).toHaveLength(0);
});

test('feature discovery does not call the preview while signed out', async ({ page }) => {
  const world = new MockWorld();
  seedTeam(world);
  world.previewEnabled = true;
  world.addPreviewBot('u-a', '私人研究員');
  await mount(page, world, null);
  await page.goto('/collaboration');
  await expect(page).toHaveURL(/\/pair$/);
  await expect(page.getByRole('textbox', { name: '開通碼' })).toBeVisible();
  expect(world.requestsTo('GET', '/preview/bots')).toHaveLength(0);
  await expect(page.getByText('私人研究員')).toHaveCount(0);
});

test('member creates only their own worker and group, sends a message and reads the attributed reply', async ({ page }) => {
  const world = new MockWorld();
  seedTeam(world);
  world.previewEnabled = true;
  world.addPreviewBot('u-a', 'Alice 主 bot', 'main');
  world.addPreviewBot('u-b', '別人的私人 bot');
  const mounted = await mount(page, world, 'u-a');
  await page.goto('/');
  await waitLive(page);
  await collaborationLink(page).click();
  const list = page.getByRole('list', { name: '我的 bot' });
  await expect(list.getByText('Alice 主 bot')).toBeVisible();
  await expect(list.getByText('別人的私人 bot')).toHaveCount(0);

  await page.getByRole('button', { name: '新增專職 bot' }).click();
  const workerForm = page.getByRole('dialog', { name: '新增專職 bot' });
  await workerForm.getByLabel('Bot 名稱').fill('研究員');
  await workerForm.getByLabel('專長（選填）').fill('整理來源');
  await workerForm.getByRole('button', { name: '建立 bot' }).click();
  await expect(list.getByText('研究員')).toBeVisible();
  expect(world.requestsTo('POST', '/preview/bots').at(-1)?.body).toEqual({ name: '研究員', specialty: '整理來源' });
  const worker = world.bots.find((item) => item.name === '研究員');
  expect(worker?.owner_id).toBe('u-a');

  await page.getByRole('button', { name: '新增群組' }).click();
  const groupForm = page.getByRole('dialog', { name: '新增群組' });
  await groupForm.getByLabel('群組名稱').fill('研究小組');
  await expect(groupForm.getByRole('combobox', { name: '負責 bot' })).toHaveValue('');
  await groupForm.locator('label.check-row').filter({ hasText: '研究員' }).click();
  await expect(groupForm.getByRole('checkbox', { name: '研究員' })).toBeChecked();

  world.failNext('POST', '/group-rooms', 500, errorBody('internal'));
  await groupForm.getByRole('button', { name: '建立群組' }).click();
  await expect(groupForm.getByRole('alert')).toContainText('伺服器發生錯誤');
  await groupForm.getByRole('button', { name: '建立群組' }).click();
  await expect(page).toHaveURL(/\/rooms\/group/);
  const posts = world.requestsTo('POST', '/group-rooms').map((entry) => entry.body);
  expect(posts).toHaveLength(2);
  expect(posts[0]).toMatchObject({ title: '研究小組', bot_ids: [worker?.id] });
  expect(posts[0]).toEqual(posts[1]);
  await expect(page.getByText('輸入 @名稱 指定群組 bot；未指定時由負責 bot 處理。')).toBeVisible();

  const composer = page.getByRole('textbox', { name: '訊息' });
  await composer.fill('@研究員 整理這兩份來源');
  await page.getByRole('button', { name: '送出', exact: true }).click();
  const log = page.getByRole('log', { name: '對話內容' });
  await expect(log.getByText('@研究員 整理這兩份來源')).toBeVisible();
  const room = world.rooms.find((item) => item.title === '研究小組');
  expect(world.requestsTo('POST', `/rooms/${room?.id}/messages`).at(-1)?.body).toMatchObject({text: '@研究員 整理這兩份來源'});
  world.addMessage(room?.id ?? '', 'bot', '兩份來源已整理', { author_id: worker?.id });
  await mounted.push({ type: 'refresh', resource: 'messages' });
  const reply = log.getByRole('article', { name: 'bot 回覆' }).filter({ hasText: '兩份來源已整理' });
  await expect(reply).toContainText('研究員');
  await expectNoHorizontalOverflow(page);
});
