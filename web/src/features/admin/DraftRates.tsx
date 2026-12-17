import { useEffect, useRef, useState } from 'preact/hooks';
import { describeActionError } from '../../sync/actions';
import { ApiError, request } from '../../sync/client';
import { sessionEpoch } from '../../sync/store';
import { Button } from '../../ui/Button';
import { InlineError } from '../../ui/Status';

const endpoint = '/admin/draft-rates';
const scope = 'local_forecast_only';
const unit = 'microdollars_per_million_tokens';
const fields = [['input', '輸入'], ['output', '輸出'], ['cached', '快取']] as const;
type Rates = Record<(typeof fields)[number][0], string>;
type Key = { provider: string; model: string };
const empty: Rates = { input: '', output: '', cached: '' };
const validRate = (value: unknown): value is string => typeof value === 'string' && value.trim() === value &&
  /^(0|[1-9][0-9]{0,18})$/.test(value) && BigInt(value) <= 9223372036854775807n;
const validKey = (value: string) => !!value && value === value.trim() &&
  new TextEncoder().encode(value).length <= 256 && !/[\0\r\n\t]/.test(value);

function parse(data: unknown, key: Key): Rates {
  const v = data as Partial<Record<keyof Rates | keyof Key | 'scope' | 'unit', unknown>> | null;
  if (v?.provider !== key.provider || v?.model !== key.model || v?.scope !== scope || v?.unit !== unit ||
      !validRate(v.input) || !validRate(v.output) || !validRate(v.cached)) {
    throw new Error('invalid rate');
  }
  return { input: v.input, output: v.output, cached: v.cached };
}

export default function DraftRates() {
  const [unavailable, setUnavailable] = useState(false);
  const [key, setKey] = useState<Key>({ provider: '', model: '' });
  const [rates, setRates] = useState<Rates | null>(null);
  const [message, setMessage] = useState('');
  const [error, setError] = useState<string | null>(null);
  const [busy, setBusy] = useState(false);
  const lifetime = useRef<AbortController | null>(null);

  useEffect(() => {
    const controller = new AbortController();
    lifetime.current = controller;
    return () => controller.abort();
  }, []);

  const keyOK = validKey(key.provider) && validKey(key.model);
  const saveOK = rates !== null && fields.every(([name]) => validRate(rates[name]));
  function editKey(update: Partial<Key>) {
    setKey((old) => ({ ...old, ...update }));
    setRates(null);
    setError(null);
    setMessage('');
  }

  async function action(save: boolean) {
    const signal = lifetime.current?.signal;
    if (!signal || !keyOK || busy || (save && !saveOK)) return;
    const epoch = sessionEpoch();
    const live = () => !signal.aborted && sessionEpoch() === epoch;
    const path = `${endpoint}?${new URLSearchParams(key)}`;
    setBusy(true);
    setError(null);
    setMessage('');
    if (!save) setRates(null);
    try {
      const data = await request<unknown>(path, save ? {
        method: 'PUT', signal, body: JSON.stringify({ ...rates, acknowledge: scope }),
      } : { signal });
      if (!live()) return;
      setRates(parse(data, key));
      setMessage(save ? '已儲存本機預估費率。' : '已載入本機預估費率。');
    } catch (failure) {
      if (!live()) return;
      if (!save && failure instanceof ApiError && failure.status === 404 && failure.code === 'draft_rate_not_configured') {
        setRates(empty);
        setMessage('此供應商與模型尚未設定費率。');
      } else if (failure instanceof ApiError && [403, 404, 405].includes(failure.status)) {
        setUnavailable(true);
      } else {
        setError(failure instanceof ApiError ? describeActionError(failure) : '伺服器未回傳有效費率，請重新查詢。');
      }
    } finally {
      if (live()) setBusy(false);
    }
  }

  if (unavailable) return null;
  return <section aria-label="本機預估費率">
    <h3 class="section-title">本機預估費率</h3>
    <p class="request-meta">只用於本機成本預估，不是供應商報價、實際扣款或使用配額。單位：每百萬 token 的微美元。</p>
    <label class="field"><span class="field-label">供應商</span>
      <input class="input" value={key.provider} disabled={busy} onInput={(e) => editKey({ provider: e.currentTarget.value })} />
    </label>
    <label class="field"><span class="field-label">模型</span>
      <input class="input" value={key.model} disabled={busy} onInput={(e) => editKey({ model: e.currentTarget.value })} />
    </label>
    <Button size="sm" disabled={!keyOK || busy} onPress={() => action(false)}>查詢費率</Button>
    {rates ? <>
      {fields.map(([name, label]) => <label key={name} class="field"><span class="field-label">{label}費率</span>
        <input class="input" inputMode="numeric" value={rates[name]} disabled={busy} maxLength={19}
          onInput={(e) => { const value = e.currentTarget.value; setRates({ ...rates, [name]: value }); }} />
      </label>)}
      <p class="request-meta">三項都需明確填入非負整數；零請填 0，不可加前導零、小數點或分隔符。</p>
      <Button size="sm" disabled={!saveOK || busy} onPress={() => action(true)}>儲存本機費率</Button>
    </> : null}
    <InlineError text={error} />
    {message ? <p role="status">{message}</p> : null}
  </section>;
}
