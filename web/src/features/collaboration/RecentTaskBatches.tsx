import { useEffect, useState } from 'preact/hooks';
import { ApiError, request } from '../../sync/client';
import { sessionEpoch } from '../../sync/store';
import { Button } from '../../ui/Button';

interface BatchHistory {
  items: {
    id: string;
    parent_run_id: string;
    ready: boolean;
    consumed: boolean;
    pending: number;
    succeeded: number;
    failed: number;
    cancelled: number;
  }[];
  has_older: boolean;
}

export function RecentTaskBatches({ path, busy, onOpen }: {
  path: string; busy: boolean; onOpen: (id: string) => Promise<void>;
}) {
  const [history, setHistory] = useState<BatchHistory | null>(null);
  const [refresh, setRefresh] = useState(0);

  useEffect(() => {
    const controller = new AbortController();
    const epoch = sessionEpoch();
    const live = () => !controller.signal.aborted && sessionEpoch() === epoch;
    async function load() {
      try {
        const result = await request<BatchHistory>(`${path}/task-batches`, { signal: controller.signal });
        if (live() && Array.isArray(result?.items)) setHistory(result);
      } catch (failure) {
        // Disabled, older, and unauthorized servers should not interrupt dispatch.
        if (live() && failure instanceof ApiError && [403, 404].includes(failure.status)) setHistory(null);
      }
    }
    void load();
    return () => controller.abort();
  }, [path, refresh]);

  if (!history) return null;
  return <section aria-label="最近的子任務批次">
    <h2>最近的子任務批次</h2>
    {history.items.length ? <ol>{history.items.map((item) => <li key={item.id}>
      <p><strong>{item.id}</strong> · {item.ready ? '已彙整' : '尚未彙整'}</p>
      <p>已結束 {item.succeeded + item.failed + item.cancelled} · 待處理 {item.pending}</p>
      <Button size="sm" disabled={busy} onPress={() => onOpen(item.id)}>查看批次</Button>
    </li>)}</ol> : <p>目前沒有子任務批次。</p>}
    {history.has_older ? <p>僅顯示最近 50 筆；較早批次可用編號查詢。</p> : null}
    <Button size="sm" onPress={() => setRefresh((value) => value + 1)}>更新最近批次</Button>
  </section>;
}
