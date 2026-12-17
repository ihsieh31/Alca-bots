import { useEffect, useState } from 'preact/hooks';
import { describeActionError } from '../../sync/actions';
import { ApiError, request } from '../../sync/client';
import { sessionEpoch } from '../../sync/store';
import { Button } from '../../ui/Button';
import { Sheet } from '../../ui/Confirm';
import { InlineError } from '../../ui/Status';

interface History {
  grant_id: string;
  state: string;
  expires_at?: string;
  items: { action: string; actor_user_id: string; at: string }[];
  has_older: boolean;
}

const states: ReadonlyMap<string, string> = new Map([
  ['active', '有效'], ['expired', '已到期'], ['revoked', '已撤銷'],
]);
const actions: ReadonlyMap<string, string> = new Map([
  ['grant.issued', '已建立授權'],
  ['grant.fetch_authorized', '下載請求獲授權'],
  ['grant.revoked', '已撤銷授權'],
]);

const datetime = new Intl.DateTimeFormat('zh-TW', {
  year: 'numeric', month: '2-digit', day: '2-digit', hour: '2-digit', minute: '2-digit', second: '2-digit', timeZoneName: 'short',
});

function Time({ value }: { value: string }) {
  const date = new Date(value);
  return Number.isFinite(date.getTime()) ? <time dateTime={value}>{datetime.format(date)}</time> : <>時間不明</>;
}

type View =
  | { kind: 'loading' }
  | { kind: 'unavailable' }
  | { kind: 'error'; text: string }
  | { kind: 'ready'; value: History };

export function GrantHistory({ id, ownerId, granteeId, onClose }: {
  id: string; ownerId: string; granteeId: string; onClose: () => void;
}) {
  const [view, setView] = useState<View>({ kind: 'loading' });
  const [revision, setRevision] = useState(0);

  useEffect(() => {
    const controller = new AbortController();
    const epoch = sessionEpoch();
    const live = () => !controller.signal.aborted && sessionEpoch() === epoch;
    async function load() {
      try {
        const result = await request<History>(`/grants/${encodeURIComponent(id)}/history`, { signal: controller.signal });
        if (!live()) return;
        if (result?.grant_id !== id || !Array.isArray(result.items)) {
          setView({ kind: 'error', text: '伺服器沒有回傳可辨識的授權紀錄。' });
          return;
        }
        setView({ kind: 'ready', value: result });
      } catch (failure) {
        if (!live()) return;
        if (failure instanceof ApiError && (failure.status === 403 || failure.status === 404)) {
          setView({ kind: 'unavailable' });
        } else {
          setView({ kind: 'error', text: describeActionError(failure) });
        }
      }
    }
    void load();
    return () => controller.abort();
  }, [id, revision]);

  return <Sheet title="授權紀錄" detail="下載請求獲授權，只代表服務允許讀取，不代表檔案已開啟、傳完或儲存。" onClose={onClose}>
    {view.kind === 'loading' ? <p role="status">正在載入授權紀錄…</p> : null}
    {view.kind === 'unavailable' ? <p role="status">目前無法查看授權紀錄。主機可能尚未支援，或這筆授權已不可存取。</p> : null}
    {view.kind === 'error' ? <InlineError text={view.text} /> : null}
    {view.kind === 'ready' ? <>
      <p>狀態：{states.get(view.value.state) ?? '未知'}</p>
      {view.value.expires_at ? <p>到期時間：<Time value={view.value.expires_at} /></p> : null}
      {view.value.has_older ? <p>只顯示最近 100 筆，另有較早紀錄。</p> : null}
      {view.value.items.length ? <>
        <p>紀錄依伺服器寫入順序排列，由舊到新。</p>
        <ol class="grant-paths" aria-label="授權事件，由舊到新">
          {view.value.items.map((item, index) => {
            const role = item.actor_user_id && item.actor_user_id === ownerId ? '檔案擁有者'
              : item.actor_user_id && item.actor_user_id === granteeId ? '授權收件者' : '';
            return <li key={index}>
              <strong>{actions.get(item.action) ?? '未辨識的授權事件'}</strong>
              {role ? <> · {role}</> : null}
              <> · <Time value={item.at} /></>
            </li>;
          })}
        </ol>
      </> : <p>目前沒有授權事件。</p>}
    </> : null}
    <div class="sheet-actions">
      {view.kind !== 'loading' && view.kind !== 'unavailable' ? <Button size="sm" onPress={() => {
        setView({ kind: 'loading' });
        setRevision((value) => value + 1);
      }}>更新紀錄</Button> : null}
      <Button onPress={onClose}>關閉</Button>
    </div>
  </Sheet>;
}
