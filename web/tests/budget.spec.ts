import { expect, test } from '@playwright/test';
import { errorBody, MockWorld, mount, seedTeam, waitLive } from './support/api';

const base = '**/api/v1/admin/budgets/**';

for (const status of [404, 403]) {
  test(`unavailable budget is hidden when owner lookup returns ${status}`, async ({ page }) => {
    const world = new MockWorld();
    seedTeam(world);
    await mount(page, world, 'u-a');
    await page.route(base, (route) => route.fulfill({ status, json: errorBody(status === 404 ? 'not_found' : 'forbidden') }));
    const checked = page.waitForResponse((response) => response.url().includes('/admin/budgets/'));
    await page.goto('/admin');
    await checked;
    await expect(page.getByRole('heading', { name: /成員/ }).first()).toBeVisible();
    await expect(page.getByRole('region', { name: '月度預算預覽' })).toHaveCount(0);
  });
}

test('admin who is not the owner never requests budget data', async ({ page }) => {
  const world = new MockWorld();
  const { bob } = seedTeam(world);
  bob.role = 'admin';
  await mount(page, world, 'u-b');
  let probes = 0;
  await page.route(base, (route) => {
    probes++;
    return route.fulfill({ json: { settled_micros: 0, reserved_micros: 0 } });
  });
  await page.goto('/admin');
  await waitLive(page);
  await expect(page.getByRole('heading', { name: /成員/ }).first()).toBeVisible();
  await expect(page.getByRole('region', { name: '月度預算預覽' })).toHaveCount(0);
  expect(probes).toBe(0);
});

test('owner reads per-member UTC month totals without assuming available budget', async ({ page }) => {
  const world = new MockWorld();
  seedTeam(world);
  await mount(page, world, 'u-a');
  const seen: { path: string; method: string }[] = [];
  await page.route(base, (route) => {
    const path = new URL(route.request().url()).pathname;
    if (path.endsWith('/reservations')) return route.fulfill({ status: 404, json: errorBody('not_found') });
    seen.push({ path, method: route.request().method() });
    return route.fulfill({ json: path.endsWith('/u-b/2026-01')
      ? { settled_micros: 0, reserved_micros: 1 }
      : { settled_micros: 1_234_567, reserved_micros: 900_001 } });
  });
  await page.goto('/admin');
  const panel = page.getByRole('region', { name: '月度預算預覽' });
  await expect(panel.getByText('USD 1.234567')).toBeVisible();
  await expect(panel.getByText('USD 0.900001')).toBeVisible();
  await expect(panel.getByText('伺服器未提供預算上限，無法計算。')).toBeVisible();
  const utcMonth = await page.evaluate(() => new Date().toISOString().slice(0, 7));
  expect(seen[0]).toEqual({ path: `/api/v1/admin/budgets/u-a/${utcMonth}`, method: 'GET' });
  await panel.getByLabel('預算成員').selectOption('u-b');
  await panel.getByLabel('帳務月份（UTC）').fill('2026-01');
  await expect(panel.getByText('USD 0.000000')).toBeVisible();
  await expect(panel.getByText('USD 0.000001')).toBeVisible();
  await expect(panel.getByText('USD 1.234567')).toHaveCount(0);
  expect(seen.at(-1)).toEqual({ path: '/api/v1/admin/budgets/u-b/2026-01', method: 'GET' });
  expect(seen.every((entry) => entry.method === 'GET')).toBe(true);
  await expect(panel.getByRole('button', { name: /對帳/ })).toHaveCount(0);
  await expect(panel.getByRole('region', { name: '保留款項' })).toHaveCount(0);
});

test('owner lists holds, retries a page error, stops on an empty page and resets selection', async ({ page }) => {
  const world = new MockWorld();
  seedTeam(world);
  await mount(page, world, 'u-a');
  const paths: string[] = [];
  let pageFailures = 0;
  await page.route(base, (route) => {
    const url = new URL(route.request().url());
    if (!url.pathname.endsWith('/reservations')) return route.fulfill({ json: { settled_micros: 0, reserved_micros: 50 } });
    paths.push(url.pathname + url.search);
    expect(route.request().method()).toBe('GET');
    if (url.pathname.includes('/u-b/') || url.pathname.includes('/2026-01/')) {
      return route.fulfill({ json: { items: [{ request_id: url.pathname.includes('/2026-01/') ? 'run:newmonth' : 'run:newmember', quote_micros: 2, status: 'held' }] } });
    }
    if (url.searchParams.has('after')) {
      if (pageFailures++ === 0) return route.fulfill({ status: 500, json: errorBody('internal') });
      return route.fulfill({ json: { items: [] } });
    }
    return route.fulfill({ json: {
      items: Array.from({ length: 50 }, (_, index) => ({ request_id: `run:${String(index).padStart(2,'0')}`, quote_micros: 1, status: 'held' })),
      next_after: 'run:49',
    } });
  });
  await page.goto('/admin');
  const panel = page.getByRole('region', { name: '保留款項' });
  await expect(panel.getByRole('listitem')).toHaveCount(50);
  await expect(panel.getByText(/不代表供應商已完成/)).toBeVisible();
  await panel.getByRole('button', { name: '載入更多保留款項' }).click();
  await expect(panel.getByRole('alert')).toBeVisible();
  await expect(panel.getByRole('listitem')).toHaveCount(50);
  await panel.getByRole('button', { name: '重試查詢保留款項' }).click();
  await expect(panel.getByRole('alert')).toHaveCount(0);
  await expect(panel.getByRole('button', { name: '載入更多保留款項' })).toHaveCount(0);
  await expect(panel.getByRole('listitem')).toHaveCount(50);
  await page.getByLabel('預算成員').selectOption('u-b');
  await expect(panel.getByText('run:newmember')).toBeVisible();
  await expect(panel.getByRole('listitem')).toHaveCount(1);
  await page.getByLabel('帳務月份（UTC）').fill('2026-01');
  await expect(panel.getByText('run:newmonth')).toBeVisible();
  await expect(panel.getByText('run:newmember')).toHaveCount(0);
  expect(paths.filter((path) => path.endsWith('?after=run%3A49'))).toHaveLength(2);
  expect(paths.at(-1)).toBe('/api/v1/admin/budgets/u-b/2026-01/reservations');
});

test('an older budget host hides draft rates without hiding balances', async ({ page }) => {
  const world = new MockWorld();
  seedTeam(world);
  await mount(page, world, 'u-a');
  await page.route(base, (route) => route.fulfill({ json: { settled_micros: 1, reserved_micros: 0 } }));
  let seenRates = 0;
  await page.route('**/api/v1/admin/draft-rates?**', (route) => {
    expect(route.request().method()).toBe('GET');
    seenRates++;
    return route.fulfill({ status: 404, json: errorBody('not_found') });
  });
  await page.goto('/admin');
  const editor = page.getByRole('region', { name: '本機預估費率' });
  await expect(editor.getByRole('button', { name: '儲存本機費率' })).toHaveCount(0);
  await editor.getByLabel('供應商').fill('fixture');
  await editor.getByLabel('模型').fill('a-model');
  expect(seenRates).toBe(0);
  await editor.getByRole('button', { name: '查詢費率' }).click();
  await expect(page.getByText('USD 0.000001')).toBeVisible();
  await expect(page.getByRole('region', { name: '本機預估費率' })).toHaveCount(0);
});

test('owner explicitly saves exact local forecast rates and reloads them', async ({ page }) => {
  const world = new MockWorld();
  seedTeam(world);
  await mount(page, world, 'u-a');
  await page.route(base, (route) => route.fulfill({ json: { settled_micros: 1, reserved_micros: 0 } }));
  let saved: { input: string; output: string; cached: string; acknowledge: string } | undefined;
  let writes = 0;
  await page.route(/\/api\/v1\/admin\/draft-rates(?:\?|$)/, (route) => {
    const req = route.request();
    const params = new URL(req.url()).searchParams;
    const provider = params.get('provider');
    const model = params.get('model');
    if (!provider || !model) return route.fulfill({ status: 400, json: errorBody('invalid_request') });
    expect([provider, model]).toEqual(['local vendor', 'model/v1']);
    if (req.method() === 'PUT') { writes++; saved = req.postDataJSON(); }
    if (!saved) return route.fulfill({ status: 404, json: errorBody('draft_rate_not_configured') });
    return route.fulfill({ json: { ...saved, provider, model, unit: 'microdollars_per_million_tokens', scope: 'local_forecast_only' } });
  });
  async function lookup() {
    const editor = page.getByRole('region', { name: '本機預估費率' });
    await editor.getByLabel('供應商').fill('local vendor');
    await editor.getByLabel('模型').fill('model/v1');
    await editor.getByRole('button', { name: '查詢費率' }).click();
    return editor;
  }
  await page.goto('/admin');
  const editor = await lookup();
  await expect(editor.getByText('尚未設定費率', { exact: false })).toBeVisible();
  const save = editor.getByRole('button', { name: '儲存本機費率' });
  await expect(save).toBeDisabled();
  await editor.getByLabel('輸出費率').fill('0');
  await editor.getByLabel('快取費率').fill('7');
  for (const invalid of ['01', '-1', '1.2', '1e1', '9223372036854775808']) {
    await editor.getByLabel('輸入費率').fill(invalid);
    await expect(save).toBeDisabled();
  }
  await editor.getByLabel('輸入費率').fill('9223372036854775807');
  expect(writes).toBe(0);
  await save.click();
  await expect(editor.getByText('已儲存本機預估費率。')).toBeVisible();
  expect(saved).toEqual({ input: '9223372036854775807', output: '0', cached: '7', acknowledge: 'local_forecast_only' });
  await page.reload();
  const reopened = await lookup();
  await expect(reopened.getByLabel('輸入費率')).toHaveValue('9223372036854775807');
  expect(writes).toBe(1);
});
