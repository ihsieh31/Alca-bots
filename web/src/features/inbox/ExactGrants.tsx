import { useEffect, useState } from 'preact/hooks';
import { saveFile } from '../../bridge/web';
import type { AccessRequest, Items } from '../../protocol/types';
import { describeActionError } from '../../sync/actions';
import { apiPath, ApiError, request } from '../../sync/client';
import { sessionEpoch } from '../../sync/store';
import { Button } from '../../ui/Button';
import { confirm, Sheet } from '../../ui/Confirm';
import { InlineError } from '../../ui/Status';
import { GrantHistory } from './GrantHistory';

interface Grant {
  id: string;
  request_id: string;
  owner_user_id: string;
  grantee_user_id: string;
  mode: 'standing' | 'until';
  paths: string[];
  expires_at?: string;
  revoked_at?: string;
}
type Mode = Grant['mode'];
const dateLabel = (value: string) => new Date(value).toLocaleString('zh-TW', {
  year: 'numeric', month: 'numeric', day: 'numeric', hour: '2-digit', minute: '2-digit', timeZoneName: 'short',
});
const grantPath = (id: string) => `/grants/${encodeURIComponent(id)}`;

function Issue({ item, onClose, onIssued }: { item: AccessRequest; onClose: () => void; onIssued: (item: Grant) => void }) {
  const [selected, setSelected] = useState<string[]>([]);
  const [mode, setMode] = useState<Mode>('until');
  const [expiry, setExpiry] = useState('');
  const [error, setError] = useState<string | null>(null);
  const [busy, setBusy] = useState(false);
  const expiryDate = new Date(expiry);
  const valid = selected.length > 0 && (mode === 'standing' || expiryDate.getTime() > Date.now());

  async function issue(event: SubmitEvent) {
    event.preventDefault();
    if (busy || !valid || !item.id) return;
    const epoch = sessionEpoch();
    setError(null);
    setBusy(true);
    try {
      const accepted = await confirm({
        title: '確認新增下載授權？',
        detail: <>
          <p>{item.requester_name || '請求者'} 可重複下載以下檔案，{mode === 'until' ? `直到 ${dateLabel(expiryDate.toISOString())}` : '直到你撤銷（無到期日）'}。</p>
          <ul class="grant-paths">{selected.map((path) => <li key={path}>{path}</li>)}</ul>
        </>,
        confirmLabel: '確認授權',
      });
      if (!accepted || epoch !== sessionEpoch()) return;
      const response = await request<Grant>(`/access-requests/${encodeURIComponent(item.id)}/grants`, {
        method: 'POST',
        body: JSON.stringify({ mode, paths: selected, ...(mode === 'until' ? { expires_at: expiryDate.toISOString() } : {}) }),
      });
      if (epoch === sessionEpoch()) onIssued(response);
    } catch (failure) {
      if (epoch === sessionEpoch()) setError(describeActionError(failure));
    } finally {
      setBusy(false);
    }
  }

  return <Sheet title="新增下載授權" detail={item.description} onClose={onClose}>
    <form class="sheet-form" onSubmit={issue}>
      <p>這是額外的下載權限，和原本的一次性交付分開。請求者：{item.requester_name || '成員 ' + item.requester_user_id}</p>
      <fieldset class="check-group" disabled={busy}>
        <legend>勾選要授權的單一檔案路徑</legend>
        {Array.from(new Set(item.paths)).map((path) => <label key={path} class="check-row">
          <input type="checkbox" checked={selected.includes(path)} onChange={() => setSelected((old) =>
            old.includes(path) ? old.filter((value) => value !== path) : [...old, path])} />
          <span class="check-box" aria-hidden="true" />
          <span class="check-text">{path}</span>
        </label>)}
      </fieldset>
      <label class="field"><span class="field-label">授權期限</span>
        <select class="input" value={mode} disabled={busy} onChange={(event) => setMode(event.currentTarget.value as Mode)}>
          <option value="until">到指定時間</option>
          <option value="standing">無到期日，直到撤銷</option>
        </select>
      </label>
      {mode === 'until' ? <label class="field"><span class="field-label">到期時間（本地時間）</span>
        <input class="input" type="datetime-local" value={expiry} disabled={busy} onInput={(event) => setExpiry(event.currentTarget.value)} />
      </label> : null}
      <InlineError text={error} />
      <Button type="submit" variant="primary" busy={busy} disabled={!valid}>審閱授權</Button>
    </form>
  </Sheet>;
}

function GrantCard({ item, forMe, partner, onRevoked }: {
  item: Grant; forMe: boolean; partner: string; onRevoked: () => Promise<void>;
}) {
  const [error, setError] = useState<string | null>(null);
  const [showHistory, setShowHistory] = useState(false);
  const expires = item.expires_at ? Date.parse(item.expires_at) : NaN;
  const active = !item.revoked_at && (item.mode === 'standing' || expires > Date.now());
  async function revoke() {
    setError(null);
    const epoch = sessionEpoch();
    try {
      const accepted = await confirm({
        title: '撤銷下載授權？', detail: '撤銷會阻止之後的下載，不會收回已下載的副本。', confirmLabel: '撤銷授權', danger: true,
      });
      if (!accepted || epoch !== sessionEpoch()) return;
      await request<void>(grantPath(item.id), { method: 'DELETE' });
      if (epoch === sessionEpoch()) await onRevoked();
    } catch (failure) {
      setError(describeActionError(failure));
    }
  }
  return <article class="card request-card" aria-label={forMe ? '收到的授權' : '送出的授權'}>
    <header>{forMe ? '來自' : '授權給'} {partner} · {item.revoked_at ? '已撤銷' : active ? '有效' : '已到期'}</header>
    <p>{item.mode === 'standing' ? '無到期日，直到撤銷' : Number.isFinite(expires) ? `到期：${dateLabel(item.expires_at!)}` : '到期時間未知'}</p>
    <ul class="grant-paths">{item.paths.map((path) => <li key={path}>
      <span>{path}</span>
      {forMe && active ? <Button size="sm" aria-label={`下載授權檔案 ${path}`} onPress={async () => {
        setError(null);
        try {
          await saveFile(path.split('/').at(-1) ?? 'file', apiPath(`${grantPath(item.id)}/file?path=${encodeURIComponent(path)}`));
        } catch (failure) {
          setError(describeActionError(failure));
        }
      }}>下載</Button> : null}
    </li>)}</ul>
    <div class="request-actions">
      <Button size="sm" onPress={() => setShowHistory(true)}>查看授權紀錄</Button>
      {!forMe && active ? <Button size="sm" onPress={revoke}>撤銷下載授權</Button> : null}
    </div>
    {showHistory ? <GrantHistory id={item.id} ownerId={item.owner_user_id} granteeId={item.grantee_user_id}
      onClose={() => setShowHistory(false)} /> : null}
    <InlineError text={error} />
  </article>;
}

export default function ExactGrants({ myId, all }: { myId: string; all: AccessRequest[] }) {
  const [list, setList] = useState<Grant[] | null>(null);
  const [source, setSource] = useState<AccessRequest | null>(null);
  const [error, setError] = useState<string | null>(null);

  async function refresh(signal?: AbortSignal) {
    const epoch = sessionEpoch();
    try {
      const response = await request<Items<Grant>>('/grants', { signal });
      if (epoch === sessionEpoch() && !signal?.aborted) {
        setList(response.items ?? []);
        setError(null);
      }
    } catch (failure) {
      if (epoch !== sessionEpoch() || signal?.aborted) return;
      if (failure instanceof ApiError && [403, 404].includes(failure.status)) {
        setList(null);
        setSource(null);
      } else {
        setError(describeActionError(failure));
      }
    }
  }

  useEffect(() => {
    const controller = new AbortController();
    void refresh(controller.signal);
    return () => controller.abort();
  }, [myId]);

  if (!list) return null;
  const eligible = all.filter((item) => item.id && item.owner_user_id === myId && item.state === 'approved'
    && !list.some((grant) => grant.request_id === item.id));
  return <section class="section" aria-label="檔案下載授權">
    <h3 class="section-title">檔案下載授權</h3>
    <Button size="sm" onPress={() => refresh()}>更新授權清單</Button>
    <InlineError text={error} />
    {eligible.length ? <ul class="list">{eligible.map((item) => <li class="list-item history-row" key={item.id}>
      <span class="file-name">{item.description}</span>
      <Button size="sm" onPress={() => setSource(item)}>新增下載授權</Button>
    </li>)}</ul> : null}
    {list.length === 0 ? <p class="section-empty">目前沒有下載授權。</p> : list.map((item) => {
      const forMe = item.grantee_user_id === myId;
      if (!forMe && item.owner_user_id !== myId) return null;
      const original = all.find((req) => req.id === item.request_id);
      const partner = (forMe ? original?.owner_name : original?.requester_name)
        || `成員 ${forMe ? item.owner_user_id : item.grantee_user_id}`;
      return <GrantCard key={item.id} item={item} partner={partner} forMe={forMe} onRevoked={refresh} />;
    })}
    {source ? <Issue key={source.id} item={source} onClose={() => setSource(null)} onIssued={(item) => {
      setList((old) => [item, ...(old ?? []).filter((grant) => grant.id !== item.id)]);
      setSource(null);
    }} /> : null}
  </section>;
}
