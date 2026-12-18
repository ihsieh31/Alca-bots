import { useEffect, useState } from 'preact/hooks';
import DraftRates from './DraftRates';
import type { User } from '../../protocol/types';
import { describeActionError } from '../../sync/actions';
import { ApiError, request } from '../../sync/client';
import { sessionEpoch } from '../../sync/store';
import { Button } from '../../ui/Button';
import { InlineError } from '../../ui/Status';

interface Balance {
  settled_micros: number;
  reserved_micros: number;
}

function validMonth(value: string): boolean {
  return /^[0-9]{4}-(0[1-9]|1[0-2])$/.test(value) && !value.startsWith('0000-');
}
const safeMicros = (value: number) => Number.isSafeInteger(value) && value >= 0;
function usd(micros: number): string {
  const value = BigInt(micros);
  const dollars = (value / 1_000_000n).toLocaleString('zh-TW');
  return `USD ${dollars}.${String(value % 1_000_000n).padStart(6, '0')}`;
}

interface HeldReservation {
  request_id: string;
  quote_micros: number;
  status: 'held';
}

function parseHeldPage(value: unknown, after: string): { items: HeldReservation[]; next: string } {
  if (!value || typeof value !== 'object') throw new Error('invalid page');
  const { items, next_after } = value as { items?: unknown; next_after?: unknown };
  if (!Array.isArray(items) || items.length > 50) throw new Error('invalid list');
  let last = after;
  for (const value of items) {
    if (!value || typeof value !== 'object' || typeof value.request_id !== 'string' ||
      !/^[A-Za-z0-9_:\-]{1,257}$/.test(value.request_id) || value.request_id <= last ||
      value.status !== 'held' || !safeMicros(value.quote_micros) || value.quote_micros === 0) {
      throw new Error('invalid hold');
    }
    last = value.request_id;
  }
  if (next_after !== undefined && (items.length !== 50 || next_after !== last)) throw new Error('invalid cursor');
  return { items, next: typeof next_after === 'string' ? next_after : '' };
}

function HeldReservations({ path }: { path: string }) {
  const [query, setQuery] = useState({ after: '', revision: 0 });
  const [items, setItems] = useState<HeldReservation[]>([]);
  const [next, setNext] = useState('');
  const [unavailable, setUnavailable] = useState(false);
  const [result, setResult] = useState<{ revision: number; error: string | null } | null>(null);
  useEffect(() => {
    const controller = new AbortController();
    const epoch = sessionEpoch();
    const live = () => !controller.signal.aborted && epoch === sessionEpoch();
    const suffix = query.after ? `?after=${encodeURIComponent(query.after)}` : '';
    void request<unknown>(`${path}/reservations${suffix}`, { signal: controller.signal }).then(
      (response) => {
        if (!live()) return;
        try {
          const page = parseHeldPage(response, query.after);
          setItems((previous) => [...previous, ...page.items]);
          setNext(page.next);
          setResult({ revision: query.revision, error: null });
        } catch {
          setResult({ revision: query.revision, error: '伺服器回傳的保留清單格式不正確。' });
        }
      },
      (failure) => {
        if (!live()) return;
        if (failure instanceof ApiError && failure.status === 404 && !query.after) {
          setUnavailable(true);
        } else {
          setResult({ revision: query.revision, error: describeActionError(failure) });
        }
      },
    );
    return () => controller.abort();
  }, [path, query]);

  if (unavailable) return null;
  const loading = result?.revision !== query.revision;
  const error = loading ? null : result?.error;
  return <section aria-label="保留款項">
    <h3 class="section-title">保留款項</h3>
    <p class="request-meta">保留中不代表供應商已完成作業、已扣款或可對帳。</p>
    {items.length ? <ul aria-label="保留中的請求">
      {items.map((item) => <li key={item.request_id}><code>{item.request_id}</code> · {usd(item.quote_micros)} · 保留中</li>)}
    </ul> : null}
    {loading ? <p role="status">正在查詢保留款項…</p> : null}
    {!loading && !error && items.length === 0 ? <p role="status">沒有保留中的請求。</p> : null}
    <InlineError text={error ?? null} />
    {error ? <Button size="sm" onPress={() => setQuery((previous) => ({ ...previous, revision: previous.revision + 1 }))}>重試查詢保留款項</Button>
      : next ? <Button size="sm" disabled={loading} onPress={() => setQuery((previous) => ({ after: next, revision: previous.revision + 1 }))}>載入更多保留款項</Button> : null}
  </section>;
}

export default function BudgetPreview({ ownerId, members }: { ownerId: string; members: User[] }) {
  const [member, setMember] = useState(ownerId);
  const [month, setMonth] = useState(() => new Date().toISOString().slice(0, 7));
  const [retry, setRetry] = useState(0);
  const [enabled, setEnabled] = useState(false);
  const [view, setView] = useState<{ path: string; revision: number; balance?: Balance; error?: string } | null>(null);
  const memberId = members.some((item) => item.id === member) ? member : ownerId;
  const path = validMonth(month) ? `/admin/budgets/${encodeURIComponent(memberId)}/${month}` : '';

  useEffect(() => {
    if (!path) return;
    const controller = new AbortController();
    const epoch = sessionEpoch();
    const live = () => !controller.signal.aborted && epoch === sessionEpoch();
    async function load() {
      try {
        const result = await request<Balance>(path, { signal: controller.signal });
        if (!live()) return;
        const valid = result && safeMicros(result.settled_micros) && safeMicros(result.reserved_micros);
        if (!valid) {
          setView({ path, revision: retry, error: '金額超出可顯示範圍，或伺服器未回傳有效金額。' });
          return;
        }
        setEnabled(true);
        setView({ path, revision: retry, balance: result });
      } catch (failure) {
        if (!live()) return;
        if (failure instanceof ApiError && [401, 403, 404].includes(failure.status)) {
          setEnabled(false);
          setView(null);
        } else {
          setView({ path, revision: retry, error: describeActionError(failure) });
        }
      }
    }
    void load();
    return () => controller.abort();
  }, [path, retry]);

  if (!enabled) return null;
  const current = view?.path === path && view.revision === retry ? view : null;
  return <section class="section" aria-label="月度預算預覽">
    <h2 class="section-title">月度預算預覽</h2>
    <div class="card request-card">
      <label class="field"><span class="field-label">預算成員</span>
        <select class="input" value={memberId} onChange={(event) => setMember(event.currentTarget.value)}>
          {!members.some((item) => item.id === ownerId) ? <option value={ownerId}>我</option> : null}
          {members.filter((item) => item.id).map((item) => <option key={item.id} value={item.id}>
            {item.display_name || item.name}{item.state === 'disabled' ? '（已停用）' : ''}
          </option>)}
        </select>
      </label>
      <label class="field"><span class="field-label">帳務月份（UTC）</span>
        <input class="input" type="month" placeholder="YYYY-MM" value={month} onInput={(event) => setMonth(event.currentTarget.value)} />
      </label>
      <Button size="sm" disabled={!path} onPress={() => setRetry((count) => count + 1)}>更新預算</Button>
      {!path ? <p role="status">請輸入 YYYY-MM 格式的 UTC 帳務月份。</p>
        : !current ? <p role="status">正在查詢預算…</p> : null}
      <InlineError text={current?.error ?? null} />
      {current?.balance ? <dl aria-label="預算金額（美元）">
        <dt>已結算</dt><dd>{usd(current.balance.settled_micros)}</dd>
        <dt>保留未結算</dt><dd>{usd(current.balance.reserved_micros)}</dd>
        <dt>可用額度</dt><dd>伺服器未提供預算上限，無法計算。</dd>
      </dl> : null}
      {current?.balance ? <HeldReservations key={`${path}:${retry}`} path={path} /> : null}
      <p class="request-meta">此預覽只讀取本機帳本，不代表供應商帳單或訂閱餘額。</p>
      <DraftRates />
    </div>
  </section>;
}
