import { readFile } from 'node:fs/promises';
import { expect, test } from '@playwright/test';
import { errorBody, MockWorld, mount, secondPage, seedTeam } from './support/api';

const scope = 'workspace/reports/明細.pdf';
const other = 'workspace/reports/不授權.pdf';

function seedApproved(world: MockWorld) {
  seedTeam(world);
  world.requests.push({
    id: 'ar-grant', requester_user_id: 'u-a', owner_user_id: 'u-b', requester_name: 'Alice', owner_name: 'Bob',
    description: '兩份資料', reason: '寫報告', state: 'approved', paths: [scope, other], created_at: '', expires_at: '', delivery: null,
  });
}

test('M1 unavailable grants leave approved sharing history unchanged', async ({ page }) => {
  const world = new MockWorld();
  seedApproved(world);
  await mount(page, world, 'u-b');
  await page.route('**/api/v1/grants', (route) => route.fulfill({ status: 404, json: errorBody('not_found') }));
  const discovery = page.waitForResponse('**/api/v1/grants');
  await page.goto('/inbox');
  await discovery;
  await expect(page.getByText('兩份資料')).toBeVisible();
  await expect(page.getByRole('region', { name: '檔案下載授權' })).toHaveCount(0);
  await expect(page.getByRole("button", { name: "查看授權紀錄" })).toHaveCount(0);
});

test('grants require explicit file scope, support authenticated download, and show revocation', async ({ page, browser }, testInfo) => {
  const world = new MockWorld();
  seedApproved(world);
  const { session: owner } = await mount(page, world, 'u-b');
  expect(owner.user).toBe('u-b');
  const reader = await secondPage(browser, page, testInfo);
  await mount(reader, world, 'u-a');

  const expiryLocal = '2099-11-12T13:14';
  const expectedExpiry = await page.evaluate((value) => new Date(value).toISOString(), expiryLocal);
  const grant = {
    id: 'grt-test', request_id: 'ar-grant', owner_user_id: 'u-b', grantee_user_id: 'u-a',
    mode: 'until', paths: [scope], expires_at: expectedExpiry, revoked_at: '',
  };
  const expired = { ...grant, id: 'grt-old', request_id: 'ar-old', paths: [other], expires_at: '2001-01-01T00:00:00Z' };
  const writes: unknown[] = [];
  let created = false;
  for (const tab of [page, reader]) {
    await tab.route('**/api/v1/grants', (route) => route.fulfill({ json: { items: created ? [grant, expired] : [expired] } }));
  }
  await page.route('**/api/v1/access-requests/ar-grant/grants', (route) => {
    writes.push(route.request().postDataJSON());
    created = true;
    return route.fulfill({ json: grant });
  });
  await page.route('**/api/v1/grants/grt-test', (route) => {
    expect(route.request().method()).toBe('DELETE');
    grant.revoked_at = '2026-12-17T12:00:00Z';
    return route.fulfill({ status: 204 });
  });
  const downloads: string[] = [];
  await reader.route('**/api/v1/grants/grt-test/file?**', async (route) => {
    const path = new URL(route.request().url()).searchParams.get('path');
    downloads.push(path ?? '');
    if (path !== scope || grant.revoked_at) return route.fulfill({ status: 404, json: errorBody('not_found') });
    return route.fulfill({ body: 'scope checked', contentType: 'application/octet-stream' });
  });

  await page.goto('/inbox');
  await page.getByRole('button', { name: '新增下載授權' }).click();
  const editor = page.getByRole('dialog', { name: '新增下載授權' });
  await expect(editor.getByRole('checkbox', { name: scope })).not.toBeChecked();
  await expect(editor.getByRole('checkbox', { name: other })).not.toBeChecked();
  await expect(editor.getByRole('button', { name: '審閱授權' })).toBeDisabled();
  await editor.getByText(scope, { exact: true }).click();
  await expect(editor.getByRole('checkbox', { name: scope })).toBeChecked();
  await editor.getByLabel('到期時間（本地時間）').fill(expiryLocal);
  await editor.getByRole('button', { name: '審閱授權' }).click();
  const review = page.getByRole('alertdialog', { name: '確認新增下載授權？' });
  await expect(review).toContainText('Alice');
  await expect(review).toContainText(scope);
  await expect(review).not.toContainText(other);
  expect(writes).toHaveLength(0);
  await review.getByRole('button', { name: '確認授權' }).click();
  const issued = page.getByRole('article', { name: '送出的授權' }).filter({ hasText: scope });
  await expect(issued).toContainText('到期：');
  expect(writes).toEqual([{ mode: 'until', paths: [scope], expires_at: expectedExpiry }]);
  await expect(issued.getByRole('button', { name: /下載授權檔案/ })).toHaveCount(0);

  await reader.goto('/inbox');
  const received = reader.getByRole('article', { name: '收到的授權' }).filter({ hasText: scope });
  await expect(received).toContainText('Bob');
  await expect(reader.getByText('已到期', { exact: false })).toBeVisible();
  await expect(reader.getByRole('button', { name: '新增下載授權' })).toHaveCount(0);
  await expect(reader.getByRole('button', { name: `下載授權檔案 ${other}` })).toHaveCount(0);
  const downloading = reader.waitForEvent('download');
  await received.getByRole('button', { name: `下載授權檔案 ${scope}` }).click();
  const download = await downloading;
  expect(download.suggestedFilename()).toBe('明細.pdf');
  expect(await readFile((await download.path())!, 'utf8')).toBe('scope checked');
  expect(downloads).toEqual([scope]);

  await issued.getByRole('button', { name: '撤銷下載授權' }).click();
  await page.getByRole('alertdialog', { name: '撤銷下載授權？' }).getByRole('button', { name: '撤銷授權' }).click();
  await expect(issued).toContainText('已撤銷');
  await reader.getByRole('button', { name: '更新授權清單' }).click();
  await expect(received).toContainText('已撤銷');
  await expect(received.getByRole('button', { name: /下載授權檔案/ })).toHaveCount(0);
});

test('grant participants see committed order and authorization, not a completed download or raw receipts', async ({ page, browser }, testInfo) => {
  const world = new MockWorld();
  seedApproved(world);
  const reader = await secondPage(browser, page, testInfo);
  await mount(page, world, 'u-b');
  await mount(reader, world, 'u-a');
  const at = '2026-12-17T08:31:41Z';
  const requests: { method: string; paths: string }[] = [];
  for (const tab of [page, reader]) {
    await tab.route('**/api/v1/grants', (route) => route.fulfill({ json: { items: [{
      id: 'grt-hist', request_id: 'ar-grant', owner_user_id: 'u-b', grantee_user_id: 'u-a', mode: 'standing',
      paths: [scope], revoked_at: at,
    }] } }));
    await tab.route('**/api/v1/grants/grt-hist/history', (route) => {
      requests.push({ method: route.request().method(), paths: new URL(route.request().url()).pathname });
      return route.fulfill({ json: {
        grant_id: 'grt-hist', state: 'revoked', has_older: true,
        items: [
          { action: 'grant.issued', actor_user_id: 'u-b', at },
          { action: 'grant.fetch_authorized', actor_user_id: 'u-a', at, detail_json: { path: 'workspace/private/raw.txt' } },
          { action: 'grant.revoked', actor_user_id: 'unknown-actor', at },
        ],
      } });
    });
    await tab.goto('/inbox');
    await expect(tab.getByRole('button', { name: '查看授權紀錄' })).toBeVisible();
    expect(requests).toHaveLength(tab === page ? 0 : 1);
    await tab.getByRole('button', { name: '查看授權紀錄' }).click();
    const drawer = tab.getByRole('dialog', { name: '授權紀錄' });
    await expect(drawer).toContainText('狀態：已撤銷');
    await expect(drawer).toContainText('另有較早紀錄');
    const events = drawer.getByRole('list', { name: '授權事件，由舊到新' }).getByRole('listitem');
    await expect(events).toHaveCount(3);
    await expect(events.nth(0)).toContainText('已建立授權 · 檔案擁有者');
    await expect(events.nth(1)).toContainText('下載請求獲授權 · 授權收件者');
    await expect(events.nth(2)).toContainText('已撤銷授權');
    await expect(events.nth(2)).not.toContainText('檔案擁有者');
    await expect(events.nth(1).locator('time')).toHaveAttribute('datetime', at);
    await expect(drawer).toContainText('不代表檔案已開啟、傳完或儲存');
    await expect(drawer).not.toContainText(/已下載|unknown-actor|workspace\//);
    await drawer.getByRole('button', { name: '關閉' }).click();
    await expect(drawer).toHaveCount(0);
  }
  expect(requests).toEqual(Array(2).fill({ method: 'GET', paths: '/api/v1/grants/grt-hist/history' }));
});

test('a grant-capable older host can still show grants when history returns 404', async ({ page }) => {
  const world = new MockWorld();
  seedApproved(world);
  await mount(page, world, 'u-a');
  await page.route('**/api/v1/grants', (route) => route.fulfill({ json: { items: [{
    id: 'grt-old-host', request_id: 'ar-grant', owner_user_id: 'u-b', grantee_user_id: 'u-a', mode: 'standing',
    paths: [scope],
  }] } }));
  await page.route('**/api/v1/grants/grt-old-host/history', (route) => route.fulfill({ status: 404, json: errorBody('not_found') }));
  await page.goto('/inbox');
  await page.getByRole('button', { name: '查看授權紀錄' }).click();
  const drawer = page.getByRole('dialog', { name: '授權紀錄' });
  await expect(drawer.getByRole('status')).toContainText('目前無法查看授權紀錄');
  await drawer.getByRole('button', { name: '關閉' }).click();
  await expect(page.getByRole('button', { name: `下載授權檔案 ${scope}` })).toBeVisible();
});
