// Mock Chromium only: decision fixtures cannot claim or execute an action.
import { expect, test } from '@playwright/test';
import { errorBody, MockWorld, mount, seedTeam } from './support/api';

const base = '/api/v1/approvals';
const item = {
  id: 'ap1',
  run_id: 'run-private',
  kind: 'record.note',
  fingerprint: '1'.repeat(64),
  summary: '僅用於測試的動作摘要',
  expires_at: '2099-01-01T01:00:00Z',
  state: 'pending',
};

test('M5 renders the owned receipt, never approves opaque scope, and explicitly denies once', async ({ page }) => {
  const world = new MockWorld();
  seedTeam(world);
  await mount(page, world, 'u-a');
  const mutations: { path: string; body: unknown }[] = [];
  let status = 'pending';
  await page.route('**/api/v1/approvals**', async (route) => {
    const request = route.request();
    const path = new URL(request.url()).pathname;
    if (request.method() === 'GET' && path === base) {
      return route.fulfill({ json: { items: status === 'pending' ? [item] : [] } });
    }
    if (request.method() === 'GET' && path === `${base}/${item.id}`) {
      return route.fulfill({ json: { ...item, state: status } });
    }
    mutations.push({ path, body: request.postDataJSON() });
    if (request.method() === 'POST' && path === `${base}/${item.id}/decide`) {
      status = 'denied';
      return route.fulfill({ json: { ...item, state: status } });
    }
    return route.fulfill({ status: 404, json: errorBody('not_found') });
  });
  await page.goto('/me');
  const receipt = page.getByRole('article', { name: '審核單 ap1' });
  await expect(receipt).toContainText(item.summary);
  await expect(receipt).toContainText(item.kind);
  await expect(receipt).toContainText(item.fingerprint);
  await expect(receipt).toContainText('有效期限');
  await expect(receipt).toContainText('伺服器未提供可核對的完整參數、目的地或風險');
  await expect(receipt.getByRole('button', { name: /核准/ })).toHaveCount(0);

  await receipt.getByRole('button', { name: '拒絕動作' }).click();
  const dialog = page.getByRole('alertdialog', { name: '拒絕這個動作？' });
  await expect(dialog).toContainText(item.summary);
  await expect(dialog).toContainText('只會記錄拒絕，不會執行任何動作');
  await expect(dialog.getByRole('button', { name: /核准/ })).toHaveCount(0);
  await page.keyboard.press('Escape');
  await expect(dialog).toHaveCount(0);
  expect(mutations).toEqual([]);

  await receipt.getByRole('button', { name: '拒絕動作' }).click();
  await dialog.getByRole('button', { name: '確認拒絕' }).click();
  await expect(receipt.getByRole('heading', { name: '已拒絕' })).toBeVisible();
  await receipt.getByRole('link', { name: '審核單明細' }).click();
  await expect(page).toHaveURL(/\/approvals\/ap1$/);
  await page.reload();
  await expect(receipt.getByRole('heading', { name: '已拒絕' })).toBeVisible();
  await expect(receipt.getByRole('button', { name: '拒絕動作' })).toHaveCount(0);
  expect(mutations).toEqual([{ path: `${base}/ap1/decide`, body: { decision: 'denied', fingerprint: item.fingerprint } }]);
});

test('M1 hides unconfigured approval UI and similarly hides another account receipt', async ({ page }) => {
  const world = new MockWorld();
  seedTeam(world);
  await mount(page, world, 'u-b');
  let enabled = false;
  await page.route('**/api/v1/approvals**', async (route) => {
    const request = route.request();
    if (enabled && request.method() === 'GET' && new URL(request.url()).pathname === base) {
      return route.fulfill({ json: { items: [] } });
    }
    return route.fulfill({ status: 404, json: errorBody('not_found') });
  });
  const unavailable = page.waitForResponse((response) => response.url().endsWith(base));
  await page.goto('/me');
  expect((await unavailable).status()).toBe(404);
  await expect(page.getByRole('heading', { name: '動作審核（預覽）' })).toHaveCount(0);

  enabled = true;
  await page.reload();
  await expect(page.getByText('沒有待處理的動作審核。')).toBeVisible();
  await page.goto('/approvals/ap1');
  await expect(page.getByRole('heading', { name: '無法開啟審核單' })).toBeVisible();
  await expect(page.getByText(item.summary)).toHaveCount(0);
  await expect(page.getByRole('button', { name: /核准|拒絕動作/ })).toHaveCount(0);
});

test('only the exact synthetic scope can be reviewed and explicitly approved', async ({ page }) => {
  const world = new MockWorld();
  seedTeam(world);
  await mount(page, world, 'u-a');
  const reviewed = {
    ...item,
    kind: 'preview.record_note.v1',
    reviewed_scope: {
      operation: 'Record synthetic note (preview)',
      destination: 'preview:record-a',
      note: 'Synthetic approval fixture',
    },
  };
  const incompatible = {
    ...reviewed, id: 'ap-invalid',
    reviewed_scope: { ...reviewed.reviewed_scope, destination: 'https://not-preview.invalid/synthetic' },
  };
  const mutations: unknown[] = [];
  await page.route('**/api/v1/approvals**', async (route) => {
    const request = route.request();
    const path = new URL(request.url()).pathname;
    if (request.method() === 'GET' && path === base) {
      return route.fulfill({ json: { items: [reviewed, incompatible] } });
    }
    mutations.push({ path, body: request.postDataJSON() });
    if (request.method() === 'POST' && path === base+'/ap1/decide') {
      return route.fulfill({ json: { ...reviewed, state: 'approved' } });
    }
    return route.fulfill({ status: 404, json: errorBody('not_found') });
  });
  await page.goto('/me');
  const invalid = page.getByRole('article', { name: '審核單 ap-invalid' });
  await expect(invalid).toContainText('這個畫面不能核准');
  await expect(invalid.getByRole('button', { name: /核准/ })).toHaveCount(0);
  const receipt = page.getByRole('article', { name: '審核單 ap1', exact: true });
  await expect(receipt).toContainText(reviewed.reviewed_scope.destination);
  await expect(receipt).toContainText(reviewed.reviewed_scope.note);
  await receipt.getByRole('button', { name: '核准合成預覽' }).click();
  const dialog = page.getByRole('alertdialog', { name: '核准這個合成預覽？' });
  await expect(dialog).toContainText(reviewed.reviewed_scope.destination);
  await expect(dialog).toContainText(reviewed.reviewed_scope.note);
  await expect(dialog).toContainText('不會執行任何動作');
  expect(mutations).toEqual([]);
  await dialog.getByRole('button', { name: '確認核准預覽' }).click();
  await expect(receipt.getByRole('heading', { name: '已核准' })).toBeVisible();
  expect(mutations).toEqual([{ path: base+'/ap1/decide', body: { decision: 'approved', fingerprint: item.fingerprint } }]);
});
