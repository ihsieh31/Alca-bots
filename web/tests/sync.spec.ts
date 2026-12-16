// 同步層行為：快照進行中又收到 refresh、串流 delta 缺片與 attempt 變更。
// 假後端只驗證 UI 流程，不是真主機證據。
import { expect, test } from '@playwright/test';
import { MockWorld, mount, seedTeam, waitLive } from './support/api';

test('testRefreshWhileSnapshotInFlight', async ({ page }) => {
  const world = new MockWorld();
  seedTeam(world);
  const room = world.addRoom('u-a', 'r1', '初版');
  const app = await mount(page, world, 'u-a', { autoReady: false });

  await page.goto('/');
  const list = page.getByRole('list', { name: '對話列表' });
  await expect(list.getByText('初版')).toBeVisible();
  await waitLive(page);

  // 串流 ready 觸發完整快照；讓這次 /rooms 在伺服器端先算好舊內容後卡住。
  const held = world.hold('GET', '/rooms');
  const before = world.requestsTo('GET', '/rooms').length;
  await app.push({ type: 'ready', resource: 'all' });
  await held.arrived;

  // 快照還沒回來時資料變了，伺服器送出 refresh。
  room.title = '最新版';
  await app.push({ type: 'refresh', resource: 'rooms' });
  held.release();

  // 舊快照不能蓋掉新資料：dirty 的資源要再讀一次，畫面最後是最新版。
  await expect(list.getByText('最新版')).toBeVisible();
  await expect(list.getByText('初版')).toHaveCount(0);
  await expect.poll(() => world.requestsTo('GET', '/rooms').length - before).toBeGreaterThanOrEqual(2);
});

test('testDeltaGapAndAttemptChange', async ({ page }) => {
  const world = new MockWorld();
  seedTeam(world);
  world.addRoom('u-a', 'r1', '報告整理');
  world.addMessage('r1', 'user', '幫我整理季報');
  const run = world.addRun('r1', { id: 'run1', state: 'running', current_attempt_id: 'at1' });
  const app = await mount(page, world, 'u-a');

  await page.goto('/rooms/r1');
  await waitLive(page);
  const card = page.locator('section.run-card[aria-label="執行狀態"]');
  await expect(card).toHaveAttribute('data-run-state', 'running');
  const preview = card.locator('p.run-card-preview');
  const hint = card.locator('p.run-card-hint');

  const delta = (attempt: string, seq: number, text: string) =>
    app.push({ type: 'run.delta', run_id: 'run1', attempt_id: attempt, seq, text });

  await delta('at1', 1, '正在讀取');
  await delta('at1', 2, '季報資料');
  await expect(preview).toHaveText('正在讀取季報資料');

  // 跳過 seq 3：預覽要清掉，改顯示一般提示，不拼出錯的文字。
  await delta('at1', 4, '缺片之後');
  await expect(preview).toHaveCount(0);
  await expect(hint).toBeVisible();
  await expect(card).not.toContainText('缺片之後');

  // 新的 attempt 從 seq 1 開始可以重新顯示。
  await delta('at2', 1, '第二次嘗試');
  await expect(preview).toHaveText('第二次嘗試');

  // 伺服器回報 attempt 已換成 at3：舊 attempt 的預覽要被清除。
  run.current_attempt_id = 'at3';
  await app.push({ type: 'refresh', resource: 'runs' });
  await expect(preview).toHaveCount(0);
  await expect(card).not.toContainText('第二次嘗試');

  // 新 attempt 的第一片不是 seq 1（中間漏了）：不顯示。
  await delta('at4', 2, '半途接上');
  await expect(card).not.toContainText('半途接上');
  await expect(hint).toBeVisible();
});
