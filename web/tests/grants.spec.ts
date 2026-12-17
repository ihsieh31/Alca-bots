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
