import { useEffect, useRef, useState } from 'preact/hooks';
import type { AccessRequest, Items, Run, TeamMember } from '../../protocol/types';
import { IconInbox, location, navigate, useLargeTitle, type PageComponent } from '../../app/router';
import ExactGrants from './ExactGrants';
import { request } from '../../sync/client';
import { cancelRequest, createRequest, decideRequest, describeActionError, downloadDelivery, validateLogicalPath } from '../../sync/actions';
import { findRun, me, requests, snapshotLoaded } from '../../sync/store';
import { Button } from '../../ui/Button';
import { confirm, Sheet } from '../../ui/Confirm';
import { haptic } from '../../ui/haptics';
import { EmptyState, InlineError, Skeleton } from '../../ui/Status';

const stateLabels: Record<string, { label: string; tone: string }> = {
  pending: { label: '等待決定', tone: 'warning' },
  approved: { label: '已核准', tone: 'active' },
  delivered: { label: '已交付', tone: 'success' },
  denied: { label: '已拒絕', tone: 'danger' },
  cancelled: { label: '已撤回', tone: 'neutral' },
  expired: { label: '已過期', tone: 'neutral' },
  failed: { label: '交付失敗', tone: 'danger' },
};

function StateBadge({ state }: { state: string }) {
  const info = stateLabels[state] ?? { label: state, tone: 'neutral' };
  return <span class={`badge badge-${info.tone}`}>{info.label}</span>;
}

function personName(userId: string | undefined, projectedName: string): string {
  if (!userId) return '未知成員';
  if (userId === me.value?.user.id) return '我';
  return projectedName || `成員 ${userId}`;
}

// 按目前 session 讀取來源 run，不掃描其他房間，也不依賴這台裝置的快取。
async function locateRunRoom(runId: string): Promise<string | undefined> {
  return findRun(runId)?.room_id ?? (await request<Run>(`/runs/${encodeURIComponent(runId)}`)).room_id;
}

function formatDate(value: string): string {
  const date = new Date(value);
  if (Number.isNaN(date.getTime())) return '';
  return date.toLocaleString('zh-TW', { month: 'numeric', day: 'numeric', hour: '2-digit', minute: '2-digit' });
}

function DecideCard({ item }: { item: AccessRequest }) {
  const [selected, setSelected] = useState<string[]>(() => [...item.paths]);
  const [error, setError] = useState<string | null>(null);

  function toggle(path: string) {
    haptic('toggle');
    setSelected((current) => (current.includes(path) ? current.filter((value) => value !== path) : [...current, path]));
  }

  async function approve() {
    setError(null);
    if (selected.length === 0) {
      setError('請至少勾選一個要交付的檔案。');
      haptic('error');
      return;
    }
    try {
      await decideRequest(item, true, selected);
      haptic('success');
    } catch (failure) {
      haptic('error');
      setError(describeActionError(failure));
    }
  }

  async function deny() {
    setError(null);
    const ok = await confirm({ title: '拒絕這個請求？', detail: '對方會看到請求被拒絕，不會收到任何檔案。', confirmLabel: '拒絕', danger: true });
    if (!ok) return;
    try {
      await decideRequest(item, false, []);
    } catch (failure) {
      haptic('error');
      setError(describeActionError(failure));
    }
  }

  return (
    <article class="card request-card list-enter" aria-label={`來自${personName(item.requester_user_id, item.requester_name)}的請求`}>
      <header class="request-head">
        <span class="request-from">{personName(item.requester_user_id, item.requester_name)} 想要取得檔案</span>
        <StateBadge state={item.state} />
      </header>
      <p class="request-desc">{item.description}</p>
      {item.reason ? <p class="request-reason">用途：{item.reason}</p> : null}
      <fieldset class="check-group">
        <legend class="field-label">勾選要交付的檔案</legend>
        {item.paths.map((path) => (
          <label key={path} class="check-row">
            <input type="checkbox" checked={selected.includes(path)} aria-label={`交付 ${path}`} onChange={() => toggle(path)} />
            <span class="check-box" aria-hidden="true" />
            <span class="check-text">{path}</span>
          </label>
        ))}
      </fieldset>
      {item.expires_at ? <p class="request-meta">{formatDate(item.expires_at)} 前有效</p> : null}
      <InlineError text={error} />
      <div class="request-actions">
        <Button variant="ghost" aria-label="拒絕" onPress={deny}>
          拒絕
        </Button>
        <Button variant="primary" aria-label="核准" busyLabel="核准中" onPress={approve}>
          核准 {selected.length > 0 ? `(${selected.length})` : ''}
        </Button>
      </div>
    </article>
  );
}

function SentCard({ item }: { item: AccessRequest }) {
  const [error, setError] = useState<string | null>(null);
  const files = item.delivery?.files ?? [];
  const sourceRunId = item.source_run_id;

  async function openSource() {
    if (!sourceRunId) return;
    setError(null);
    try {
      const roomId = await locateRunRoom(sourceRunId);
      if (!roomId) {
        haptic('error');
        setError('找不到原本的工作，它所在的對話可能已經不在了。');
        return;
      }
      navigate(`/rooms/${encodeURIComponent(roomId)}`);
    } catch (failure) {
      haptic('error');
      setError(describeActionError(failure));
    }
  }

  async function withdraw() {
    setError(null);
    const ok = await confirm({ title: '撤回這個請求？', detail: '撤回後對方就不能再核准它。', confirmLabel: '撤回', danger: true });
    if (!ok) return;
    try {
      await cancelRequest(item);
    } catch (failure) {
      haptic('error');
      setError(describeActionError(failure));
    }
  }

  async function download(name: string) {
    setError(null);
    try {
      await downloadDelivery(item, name);
      haptic('success');
    } catch (failure) {
      haptic('error');
      setError(describeActionError(failure));
    }
  }

  return (
    <article class="card request-card list-enter" aria-label={`送給${personName(item.owner_user_id, item.owner_name)}的請求`}>
      <header class="request-head">
        <span class="request-from">向 {personName(item.owner_user_id, item.owner_name)} 請求</span>
        <StateBadge state={item.state} />
      </header>
      <p class="request-desc">{item.description}</p>
      {item.reason ? <p class="request-reason">用途：{item.reason}</p> : null}
      <ul class="request-paths">
        {item.paths.map((path) => (
          <li key={path}>{path}</li>
        ))}
      </ul>
      {files.length > 0 ? (
        <ul class="list delivery-list" aria-label="交付的檔案">
          {files.map((file) => (
            <li key={file.name} class="list-item delivery-row">
              <span class="file-body">
                <span class="file-name">{file.name}</span>
                <span class="file-meta">{file.size >= 0 ? `${Math.max(1, Math.round(file.size / 1024))} KB` : ''}</span>
              </span>
              <Button size="sm" variant="secondary" aria-label={`下載 ${file.name}`} busyLabel="下載中" onPress={() => download(file.name)}>
                下載
              </Button>
            </li>
          ))}
        </ul>
      ) : null}
      <InlineError text={error} />
      <div class="request-actions">
        {sourceRunId ? (
          <Button variant="secondary" aria-label="回到原本的工作" busyLabel="尋找中" onPress={openSource}>
            回到原本的工作
          </Button>
        ) : null}
        {item.state === 'pending' ? (
          <Button variant="ghost" aria-label="撤回" onPress={withdraw}>
            撤回
          </Button>
        ) : null}
      </div>
    </article>
  );
}

function NewRequestSheet({ fromRun, onClose }: { fromRun: string; onClose: () => void }) {
  const myId = me.value?.user.id;
  const [candidates, setCandidates] = useState<TeamMember[] | null>(null);
  const [loadingTeam, setLoadingTeam] = useState(true);
  const [owner, setOwner] = useState('');
  useEffect(() => {
    const controller = new AbortController();
    void request<Items<TeamMember>>('/team', { signal: controller.signal })
      .then((result) => {
        if (!controller.signal.aborted) setCandidates((result.items ?? []).filter((item) => item.id && item.id !== myId));
      })
      .catch(() => { /* 僅供舊主機或名單暫時不可用時，保留成員 ID 路徑。 */ })
      .finally(() => { if (!controller.signal.aborted) setLoadingTeam(false); });
    return () => controller.abort();
  }, [myId]);
  const [description, setDescription] = useState('');
  const [reason, setReason] = useState('');
  const [paths, setPaths] = useState('');
  const [sourceRun, setSourceRun] = useState(fromRun);
  const [errors, setErrors] = useState<Record<string, string | null>>({});
  const [busy, setBusy] = useState(false);
  const inFlight = useRef(false);

  async function onSubmit(event: Event) {
    event.preventDefault();
    if (inFlight.current) return;
    const list = paths
      .split('\n')
      .map((line) => line.trim())
      .filter(Boolean);
    const next: Record<string, string | null> = {
      owner: owner.trim() ? null : '請指定要向誰請求。',
      description: description.trim() ? null : '請說明需要哪些檔案。',
      reason: reason.trim() ? null : '請說明用途，對方會依此決定。',
      paths: list.length === 0 ? '至少填一個路徑。' : list.map(validateLogicalPath).find(Boolean) ?? null,
    };
    setErrors(next);
    if (Object.values(next).some(Boolean)) {
      haptic('error');
      return;
    }
    inFlight.current = true;
    setBusy(true);
    try {
      const source = sourceRun.trim();
      await createRequest({
        owner_user_id: owner.trim(),
        description: description.trim(),
        reason: reason.trim(),
        paths: list,
        ...(source ? { source_run_id: source } : {}),
      });
      haptic('success');
      onClose();
    } catch (failure) {
      haptic('error');
      setErrors({ form: describeActionError(failure) });
    } finally {
      inFlight.current = false;
      setBusy(false);
    }
  }

  function field(name: string, value: string) {
    if (errors[name]) setErrors((current) => ({ ...current, [name]: null }));
    return value;
  }

  return (
    <Sheet title="新增請求" detail="對方確認並選定後，檔案會交付到你的「收到的檔案」。" onClose={onClose}>
      <form class="sheet-form" onSubmit={onSubmit} noValidate>
        <label class="field">
          <span class="field-label">對象</span>
          {loadingTeam || candidates !== null ? (
            <select
              class="input"
              aria-label="對象"
              aria-invalid={errors.owner ? 'true' : undefined}
              value={owner}
              disabled={loadingTeam || candidates?.length === 0}
              onChange={(event) => setOwner(field('owner', event.currentTarget.value))}
            >
              <option value="">{loadingTeam ? '正在讀取成員…' : candidates?.length ? '選擇成員' : '目前沒有其他成員'}</option>
              {(candidates ?? []).map((user) => (
                <option key={user.id} value={user.id}>{user.display_name || user.id}</option>
              ))}
            </select>
          ) : (
            <input
              class="input"
              aria-label="對象"
              placeholder="成員 ID"
              autocapitalize="off"
              spellcheck={false}
              value={owner}
              aria-invalid={errors.owner ? 'true' : undefined}
              onInput={(event) => setOwner(field('owner', (event.currentTarget as HTMLInputElement).value))}
            />
          )}
          <InlineError text={errors.owner ?? null} />
        </label>
        <label class="field">
          <span class="field-label">需要什麼</span>
          <input
            class="input"
            aria-label="說明"
            maxLength={200}
            value={description}
            aria-invalid={errors.description ? 'true' : undefined}
            onInput={(event) => setDescription(field('description', (event.currentTarget as HTMLInputElement).value))}
          />
          <InlineError text={errors.description ?? null} />
        </label>
        <label class="field">
          <span class="field-label">用途</span>
          <input
            class="input"
            aria-label="用途"
            maxLength={200}
            value={reason}
            aria-invalid={errors.reason ? 'true' : undefined}
            onInput={(event) => setReason(field('reason', (event.currentTarget as HTMLInputElement).value))}
          />
          <InlineError text={errors.reason ?? null} />
        </label>
        <label class="field">
          <span class="field-label">路徑（每行一個）</span>
          <textarea
            class="input input-area"
            aria-label="路徑"
            rows={3}
            placeholder="workspace/報告.pdf"
            autocapitalize="off"
            spellcheck={false}
            value={paths}
            aria-invalid={errors.paths ? 'true' : undefined}
            onInput={(event) => setPaths(field('paths', (event.currentTarget as HTMLTextAreaElement).value))}
          />
          <InlineError text={errors.paths ?? null} />
        </label>
        <label class="field">
          <span class="field-label">
            來源工作 <span class="field-optional">選填</span>
          </span>
          <input
            class="input"
            aria-label="來源工作"
            placeholder="run ID，交付後可從這裡回到那個工作"
            autocapitalize="off"
            spellcheck={false}
            value={sourceRun}
            onInput={(event) => setSourceRun((event.currentTarget as HTMLInputElement).value)}
          />
        </label>
        <InlineError text={errors.form ?? null} />
        <div class="sheet-actions">
          <Button variant="ghost" onPress={onClose}>
            取消
          </Button>
          <Button type="submit" variant="primary" busy={busy} disabled={loadingTeam || candidates?.length === 0} busyLabel="送出中" aria-label="送出請求">
            送出請求
          </Button>
        </div>
      </form>
    </Sheet>
  );
}

const InboxPage: PageComponent = () => {
  const params = new URLSearchParams(location.value.path.split('?')[1]);
  const fromRun = params.get('source_run_id') ?? '';
  const [creating, setCreating] = useState(() => Boolean(fromRun));
  const titleRef = useLargeTitle<HTMLHeadingElement>();
  const myId = me.value?.user.id;
  const all = requests.value;
  const toDecide = all.filter((item) => item.owner_user_id === myId && item.state === 'pending');
  const decidedByMe = all.filter((item) => item.owner_user_id === myId && item.state !== 'pending');
  const sent = all.filter((item) => item.requester_user_id === myId);

  if (!snapshotLoaded.value && all.length === 0) {
    return (
      <div class="inbox-page" aria-busy="true">
        <Skeleton lines={3} />
        <Skeleton lines={3} />
      </div>
    );
  }

  return (
    <div class="inbox-page">
      <div class="page-head">
        <h2 class="page-heading" ref={titleRef}>
          收件匣
        </h2>
        <Button variant="primary" size="sm" haptic="tap" aria-label="新增請求" onPress={() => setCreating(true)}>
          新增請求
        </Button>
      </div>
      {all.length === 0 ? (
        <EmptyState icon={<IconInbox />} title="收件匣是空的" detail="別人向你請求檔案，或你送出的請求有進度時，會出現在這裡。" />
      ) : (
        <>
          <section class="section" aria-labelledby="inbox-decide">
            <h3 class="section-title" id="inbox-decide">
              待我決定 {toDecide.length > 0 ? <span class="count">{toDecide.length}</span> : null}
            </h3>
            {toDecide.length === 0 ? <p class="section-empty">目前沒有需要你決定的請求。</p> : toDecide.map((item) => <DecideCard key={item.id} item={item} />)}
          </section>
          <section class="section" aria-labelledby="inbox-sent">
            <h3 class="section-title" id="inbox-sent">
              我送出的
            </h3>
            {sent.length === 0 ? <p class="section-empty">你還沒有送出請求。</p> : sent.map((item) => <SentCard key={item.id} item={item} />)}
          </section>
          {decidedByMe.length > 0 ? (
            <section class="section" aria-labelledby="inbox-history">
              <h3 class="section-title" id="inbox-history">
                已處理
              </h3>
              <ul class="list">
                {decidedByMe.map((item) => (
                  <li key={item.id} class="list-item history-row">
                    <span class="file-body">
                      <span class="file-name">{item.description}</span>
                      <span class="file-meta">來自 {personName(item.requester_user_id, item.requester_name)}</span>
                    </span>
                    <StateBadge state={item.state} />
                  </li>
                ))}
              </ul>
            </section>
          ) : null}
        </>
      )}
      {myId ? <ExactGrants key={myId} myId={myId} all={all} /> : null}
      {creating ? <NewRequestSheet fromRun={fromRun} onClose={() => {
        setCreating(false);
        if (fromRun) navigate('/inbox', { replace: true });
      }} /> : null}
    </div>
  );
};

export default InboxPage;
