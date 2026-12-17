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
  await expect(page.getByText("子任務批次", { exact: true })).toHaveCount(0);
  await page.goto('/collaboration');
  await expect(page.getByText('目前未開啟協作預覽')).toBeVisible();
  await expect(page.getByRole('button', { name: '新增專職 bot' })).toHaveCount(0);
  expect(world.requestsTo('GET', /task-batches$/)).toHaveLength(0);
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

test('subtask batch retries safely, recovers by receipt, and opens the successful reply', async ({ page }) => {
  const world = new MockWorld();
  seedTeam(world);
  world.previewEnabled = true;
  const lead = world.addPreviewBot('u-a', '隊長', 'main');
  const worker = world.addPreviewBot('u-a', '驗證員');
  const room = world.addRoom('u-a', 'group_tasks', '派工驗證');
  room.kind = 'group';
  world.addRoom('u-a', 'subtask_room', '驗證子任務');
  const source = world.addMessage('group_tasks', 'user', '檢查資料完整性');
  world.addRun('group_tasks', { id: 'parent', state: 'completed', bot_id: lead.id, trigger_seq: source.seq });
  world.addRun('subtask_room', { id: 'child', state: 'completed', bot_id: worker.id });
  const reply = world.addMessage('subtask_room', 'bot', '原始資料已核對');
  await mount(page, world, 'u-a');

  const queued = { ID: 'batch_qa', ParentRunID: 'parent', Succeeded: 0, Failed: 0, Cancelled: 0, Pending: 2, Ready: false,
    Tasks: [{ ID: 't1', AssigneeBotID: worker.id, Instruction: '核對原始資料', State: 'queued', ChildRunID: '', ResultMessageID: '', ErrorCode: '' },
      { ID: 't2', AssigneeBotID: worker.id, Instruction: '核對缺漏欄位', State: 'queued', ChildRunID: '', ResultMessageID: '', ErrorCode: '' }] };
  const posted: unknown[] = [];
  let hasHistory = false;
  let historyRequests = 0;
  await page.route('**/api/v1/group-rooms/group_tasks/task-batches', (route) => {
    historyRequests++;
    if (!hasHistory) return route.fulfill({ status: 404, json: errorBody('not_found') });
    return route.fulfill({ json: { items: [
      { id: 'batch_qa', parent_run_id: 'parent', ready: true, consumed: false, succeeded: 1, failed: 1, cancelled: 0, pending: 0, instruction: 'RAW HISTORY DATA' },
      { id: 'batch_earlier', parent_run_id: 'parent', ready: false, consumed: false, succeeded: 0, failed: 0, cancelled: 1, pending: 2 },
    ], has_older: true } });
  });
  await page.route('**/api/v1/group-rooms/group_tasks/runs/parent/task-batches', async (route) => {
    posted.push(route.request().postDataJSON());
    if (posted.length === 1) return route.fulfill({ status: 500, json: errorBody('internal') });
    await route.fulfill({ json: queued });
  });
  await page.route('**/api/v1/group-rooms/group_tasks/task-batches/batch_qa', (route) => route.fulfill({ json: {
    ...queued, Succeeded: 1, Failed: 1, Pending: 0, Ready: true,
    Tasks: [{ ...queued.Tasks[0], State: 'completed', ChildRunID: 'child', ResultMessageID: reply.id },
      { ...queued.Tasks[1], State: 'failed', ErrorCode: 'sandbox_unavailable' }],
  } }));

  await page.goto('/rooms/group_tasks');
  await page.getByText('子任務批次', { exact: true }).click();
  await expect.poll(() => historyRequests).toBe(1);
  await expect(page.getByRole('region', { name: '最近的子任務批次' })).toHaveCount(0);
  await expect(page.getByRole('alert')).toHaveCount(0);
  await page.getByLabel('來源執行').selectOption('parent');
  await page.getByLabel('指派給').selectOption(worker.id ?? '');
  await page.getByLabel('任務指示').fill('核對原始資料');
  await page.getByRole('button', { name: '加入任務' }).click();
  const second = page.getByRole('group', { name: '任務 2' });
  await second.getByLabel('指派給').selectOption(worker.id ?? '');
  await second.getByLabel('任務指示').fill('核對缺漏欄位');
  await page.getByRole('button', { name: '派發批次' }).click();
  await expect(page.getByRole('alert')).toContainText('伺服器發生錯誤');
  await page.getByRole('button', { name: '派發批次' }).click();
  await expect(page.getByRole('region', { name: '批次結果' })).toContainText('待處理 2');
  expect(posted[0]).toEqual(posted[1]);
  expect(posted[0]).toMatchObject({ tasks: [
    { assignee_bot_id: worker.id, instruction: '核對原始資料' },
    { assignee_bot_id: worker.id, instruction: '核對缺漏欄位' },
  ] });

  hasHistory = true;
  await page.reload();
  await page.getByText('子任務批次', { exact: true }).click();
  const history = page.getByRole('region', { name: '最近的子任務批次' });
  const latest = history.getByRole('listitem').first();
  await expect(latest).toContainText('batch_qa');
  await expect(latest).toContainText('已結束 2 · 待處理 0');
  await expect(history.getByRole('listitem').last()).toContainText('已結束 1 · 待處理 2');
  await expect(history).not.toContainText('RAW HISTORY DATA');
  await expect(history).toContainText('僅顯示最近 50 筆');
  await page.getByLabel('任務指示').fill('保留還沒送出的指示');
  await history.getByRole('button', { name: '更新最近批次' }).click();
  await expect.poll(() => historyRequests).toBe(3);
  await latest.getByRole('button', { name: '查看批次' }).click();
  await expect(page.getByLabel('任務指示')).toHaveValue('保留還沒送出的指示');
  await expect(page.getByRole('region', { name: '批次結果' })).toContainText('成功 1 · 失敗 1');
  await expect(page.getByText('錯誤代碼：sandbox_unavailable')).toBeVisible();
  await expectNoHorizontalOverflow(page);
  await page.getByRole('button', { name: '開啟子任務回覆' }).click();
  await expect(page).toHaveURL(/subtask_room$/);
  await expect(page.getByRole('log')).toContainText('原始資料已核對');
});
