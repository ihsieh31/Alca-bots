import { useEffect, useRef, useState } from 'preact/hooks';
import { IconLock, Link, type PageComponent } from '../../app/router';
import { me, session, sessionEpoch } from '../../sync/store';
import { Button } from '../../ui/Button';
import { confirm } from '../../ui/Confirm';
import { EmptyState, InlineError, Skeleton } from '../../ui/Status';
import { decideApproval, getApproval, listPending, type Approval, type Decision } from './api';

const dateFormat = new Intl.DateTimeFormat('zh-TW', { dateStyle: 'medium', timeStyle: 'short' });
const states: Record<string, string> = {
  pending: '待處理', denied: '已拒絕', expired: '已過期', approved: '已核准',
  claimed: '已領取', completed: '已完成', unknown: '執行結果待查證',
};
const scopeNotice = '伺服器未提供可核對的完整參數、目的地或風險，這個畫面不能核准。';

function ActionFacts({ item }: { item: Approval }) {
  return (
    <dl class="card facts">
      <div><dt>動作類型</dt><dd>{item.kind}</dd></div>
      <div><dt>動作摘要</dt><dd>{item.summary || '未提供'}</dd></div>
      <div><dt>來源任務</dt><dd>{item.run_id}</dd></div>
      <div><dt>有效期限</dt><dd><time dateTime={item.expires_at}>{dateFormat.format(new Date(item.expires_at))}</time></dd></div>
      <div><dt>動作指紋</dt><dd><code>{item.fingerprint}</code></dd></div>
      {item.reviewed_scope ? (
        <>
          <div><dt>預覽操作</dt><dd>{item.reviewed_scope.operation}</dd></div>
          <div><dt>確切目的地</dt><dd><code>{item.reviewed_scope.destination}</code></dd></div>
          <div><dt>確切文字</dt><dd>{item.reviewed_scope.note}</dd></div>
          <div><dt>影響範圍</dt><dd>僅限合成預覽；沒有外部目的地或執行端。決定只更新審核單。</dd></div>
        </>
      ) : <div><dt>範圍與風險</dt><dd>{scopeNotice}</dd></div>}
    </dl>
  );
}

function Receipt({ item, onUpdate, onRefresh }: {
  item: Approval;
  onUpdate: (next: Approval) => void;
  onRefresh: () => Promise<void>;
}) {
  const [error, setError] = useState<string | null>(null);
  const [needsRefresh, setNeedsRefresh] = useState(false);
  const active = useRef(true);
  useEffect(() => {
    active.current = true;
    return () => { active.current = false; };
  }, []);
  const expired = item.state === 'pending' && Date.parse(item.expires_at) <= Date.now();

  async function decide(decision: Decision) {
    const approving = decision === 'approved';
    if (approving && !item.reviewed_scope) return;
    const epoch = sessionEpoch();
    const accepted = await confirm({
      title: approving ? '核准這個合成預覽？' : '拒絕這個動作？',
      detail: <><p>{approving ? '只會記錄本次核准，不會執行任何動作。' : '只會記錄拒絕，不會執行任何動作。'}</p><ActionFacts item={item} /></>,
      confirmLabel: approving ? '確認核准預覽' : '確認拒絕',
      danger: true,
    });
    if (!accepted || !active.current || session.peek() !== 'signed_in' || sessionEpoch() !== epoch) return;
    if (Date.parse(item.expires_at) <= Date.now()) {
      setNeedsRefresh(true);
      setError('這個請求的審核期限已過，請重新讀取狀態。');
      return;
    }
    try {
      const decided = await decideApproval(item, decision);
      if (active.current && sessionEpoch() === epoch) onUpdate(decided);
    } catch {
      if (!active.current || sessionEpoch() !== epoch) return;
      setNeedsRefresh(true);
      setError('無法確認決定是否已記錄。請先重新讀取狀態，系統不會自動重送。');
    }
  }

  return (
    <article class="section" aria-label={`審核單 ${item.id}`}>
      <div class="section-head">
        <h3 class="section-title">{expired ? states.expired : states[item.state] ?? '狀態待確認'}</h3>
        <Link href={`/approvals/${encodeURIComponent(item.id)}`} class="btn btn-ghost btn-sm">審核單明細</Link>
      </div>
      <ActionFacts item={item} />
      <InlineError text={error} />
      {needsRefresh ? (
        <Button variant="secondary" size="sm" onPress={async () => {
          try {
            await onRefresh();
            setNeedsRefresh(false);
            setError(null);
          } catch {
            setError('目前無法讀取這張審核單。');
          }
        }}>重新讀取狀態</Button>
      ) : item.state === 'pending' && !expired ? (
        <div class="sheet-actions">
          <Button variant="secondary" size="sm" onPress={() => decide('denied')} busyLabel="處理拒絕中">拒絕動作</Button>
          {item.reviewed_scope ? (
            <Button variant="primary" size="sm" onPress={() => decide('approved')} busyLabel="處理核准中">核准合成預覽</Button>
          ) : null}
        </div>
      ) : null}
    </article>
  );
}

function Inbox() {
  const [pending, setPending] = useState<Approval[] | null>(null);
  const [recent, setRecent] = useState<Approval[]>([]);
  useEffect(() => {
    const controller = new AbortController();
    void listPending(controller.signal).then((items) => {
      if (!controller.signal.aborted) setPending(items);
    }).catch(() => {});
    return () => controller.abort();
  }, []);
  if (!pending) return null;

  function update(next: Approval) {
    setPending((items) => items?.filter((item) => item.id !== next.id) ?? null);
    setRecent((items) => [next, ...items.filter((item) => item.id !== next.id)].slice(0, 10));
  }
  return (
    <section class="section" aria-labelledby="me-approvals">
      <h3 class="section-title" id="me-approvals">動作審核（預覽）</h3>
      {pending.length === 0 ? <p class="section-empty">沒有待處理的動作審核。</p> : null}
      {pending.map((item) => (
        <Receipt key={item.id} item={item} onUpdate={update} onRefresh={async () => {
          const fresh = await getApproval(item.id);
          if (fresh.state === 'pending') {
            setPending((items) => items?.map((previous) => previous.id === fresh.id ? fresh : previous) ?? null);
          } else {
            update(fresh);
          }
        }} />
      ))}
      {recent.length ? <h3 class="section-title">本次開啟期間更新的審核單</h3> : null}
      {recent.map((item) => <Receipt key={item.id} item={item} onUpdate={update} onRefresh={async () => update(await getApproval(item.id))} />)}
    </section>
  );
}

export function ApprovalPreview() {
  const id = me.value?.user.id;
  return session.value === 'signed_in' && id ? <Inbox key={id} /> : null;
}

function ReceiptPage({ id }: { id: string }) {
  const [item, setItem] = useState<Approval | null>(null);
  const [unavailable, setUnavailable] = useState(false);
  useEffect(() => {
    const controller = new AbortController();
    void getApproval(id, controller.signal).then((result) => {
      if (!controller.signal.aborted) setItem(result);
    }).catch(() => {
      if (!controller.signal.aborted) setUnavailable(true);
    });
    return () => controller.abort();
  }, [id]);
  if (unavailable) return <EmptyState icon={<IconLock />} title="無法開啟審核單" detail="這張審核單可能不存在、未開放，或不屬於目前帳號。" />;
  if (!item) return <Skeleton lines={3} />;
  return <div class="me-page"><Receipt item={item} onUpdate={setItem} onRefresh={async () => setItem(await getApproval(id))} /></div>;
}

const ApprovalPage: PageComponent = ({ params }) => {
  const account = me.value?.user.id;
  return session.value === 'signed_in' && account ? <ReceiptPage key={`${account}:${params.id}`} id={params.id} /> : null;
};
export default ApprovalPage;
