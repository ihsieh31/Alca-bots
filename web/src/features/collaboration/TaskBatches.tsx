import { useRef, useState } from 'preact/hooks';
import { navigate } from '../../app/router';
import type { Bot, Run } from '../../protocol/types';
import { describeActionError, newClientId } from '../../sync/actions';
import { request } from '../../sync/client';
import { Button } from '../../ui/Button';
import { InlineError } from '../../ui/Status';
import { RecentTaskBatches } from './RecentTaskBatches';

interface Child {
  ID: string;
  AssigneeBotID: string;
  Instruction: string;
  State: 'queued' | 'running' | 'completed' | 'failed' | 'cancelled';
  ChildRunID: string;
  ResultMessageID: string;
  ErrorCode: string;
}

// The preview gateway currently serializes the Go domain struct directly.
interface TaskBatch {
  ID: string;
  ParentRunID: string;
  Tasks: Child[];
  Succeeded: number;
  Failed: number;
  Cancelled: number;
  Pending: number;
  Ready: boolean;
}

type Draft = { key: number; assignee_bot_id: string; instruction: string };
const blank = (key: number): Draft => ({ key, assignee_bot_id: '', instruction: '' });
const stateNames = { queued: '排隊中', running: '執行中', completed: '成功', failed: '失敗', cancelled: '已取消' };

export default function TaskBatches({ roomId, runs, bots, isCreator }: { roomId: string; runs: Run[]; bots: Bot[]; isCreator: boolean }) {
  const [panelOpen, setPanelOpen] = useState(false);
  const [source, setSource] = useState('');
  const [drafts, setDrafts] = useState([blank(0)]);
  const [lookup, setLookup] = useState('');
  const [result, setResult] = useState<TaskBatch | null>(null);
  const [error, setError] = useState<string | null>(null);
  const [busy, setBusy] = useState(false);
  const guards = useRef({ next: 1, lastIntent: '', client: '', busy: false });
  const path = `/group-rooms/${encodeURIComponent(roomId)}`;
  const eligible = runs.filter((item) => item.id && (item.state === 'running' || item.state === 'completed'));
  const chosen = eligible.find((item) => item.id === source);
  const workers = bots.filter((item) => item.id && item.kind === 'worker' && item.id !== chosen?.bot_id);
  const tasks = drafts.map(({ assignee_bot_id, instruction }) => ({ assignee_bot_id, instruction: instruction.trim() }));
  const valid = Boolean(chosen) && tasks.every((item) => workers.some((bot) => bot.id === item.assignee_bot_id)
    && item.instruction && new TextEncoder().encode(item.instruction).length <= 4096);

  async function act(action: () => Promise<void>) {
    if (guards.current.busy) return;
    guards.current.busy = true;
    setBusy(true);
    setError(null);
    try {
      await action();
    } catch (cause) {
      setError(describeActionError(cause));
    } finally {
      guards.current.busy = false;
      setBusy(false);
    }
  }

  async function inspect(id: string) {
    const found = await request<TaskBatch>(`${path}/task-batches/${encodeURIComponent(id)}`);
    setResult(found);
    setLookup(found.ID);
  }

  function update(key: number, change: Partial<Draft>) {
    setDrafts((items) => items.map((item) => item.key === key ? { ...item, ...change } : item));
  }

  return <details class="run-card task-batches" onToggle={(event) => setPanelOpen(event.currentTarget.open)}>
    <summary>子任務批次</summary>
    <form onSubmit={(event) => {
      event.preventDefault();
      if (!valid) return;
      void act(async () => {
        const intent = JSON.stringify({ source, tasks });
        if (guards.current.lastIntent !== intent) {
          guards.current.lastIntent = intent;
          guards.current.client = newClientId();
        }
        const created = await request<TaskBatch>(`${path}/runs/${encodeURIComponent(source)}/task-batches`, {
          method: 'POST', body: JSON.stringify({ client_id: guards.current.client, tasks }),
        });
        setResult(created);
        setLookup(created.ID);
        setDrafts([blank(guards.current.next++)]);
        guards.current.lastIntent = '';
      });
    }}>
      <h2>派發子任務</h2>
      <label>來源執行<select value={source} disabled={busy} onChange={(event) => setSource(event.currentTarget.value)}>
        <option value="">選擇群組執行</option>
        {eligible.map((item) => <option key={item.id} value={item.id}>
          第 {item.trigger_seq} 則 · {bots.find((bot) => bot.id === item.bot_id)?.name ?? '群組 bot'} · {item.state === 'running' ? '執行中' : '已完成'} · {item.id}
        </option>)}
      </select></label>
      <p>可將最多四件任務派給這個群組的專職 bot。請選已加入群組的成員。</p>
      {drafts.map((draft, index) => <fieldset key={draft.key} disabled={busy}>
        <legend>任務 {index + 1}</legend>
        <label>指派給<select value={draft.assignee_bot_id} onChange={(event) => update(draft.key, { assignee_bot_id: event.currentTarget.value })}>
          <option value="">選擇專職 bot</option>
          {workers.map((bot) => <option key={bot.id} value={bot.id}>{bot.name}</option>)}
        </select></label>
        <label>任務指示<textarea rows={2} value={draft.instruction} onInput={(event) => update(draft.key, { instruction: event.currentTarget.value })} /></label>
        {new TextEncoder().encode(draft.instruction.trim()).length > 4096 ? <p>任務指示最多 4096 位元組。</p> : null}
        {drafts.length > 1 ? <Button size="sm" onPress={() => setDrafts((items) => items.filter((item) => item.key !== draft.key))}>移除此任務</Button> : null}
      </fieldset>)}
      <div class="run-card-actions">
        <Button size="sm" disabled={busy || drafts.length >= 4} onPress={() => setDrafts((items) => [...items, blank(guards.current.next++)])}>加入任務</Button>
        <Button size="sm" type="submit" variant="primary" disabled={busy || !valid}>派發批次</Button>
      </div>
    </form>
    <form onSubmit={(event) => { event.preventDefault(); if (lookup.trim()) void act(() => inspect(lookup.trim())); }}>
      <label>查詢批次編號<input value={lookup} disabled={busy} onInput={(event) => setLookup(event.currentTarget.value)} /></label>
      <Button type="submit" size="sm" disabled={busy || !lookup.trim()}>查詢或更新批次</Button>
    </form>
    {isCreator && panelOpen ? <RecentTaskBatches path={path} busy={busy} onOpen={(id) => act(() => inspect(id))} /> : null}
    <InlineError text={error} />
    {result ? <section aria-label="批次結果">
      <h2>批次結果</h2>
      <p>批次編號：<strong>{result.ID}</strong></p>
      <p role="status">{result.Ready ? '已彙整' : '尚未彙整'}：成功 {result.Succeeded} · 失敗 {result.Failed} · 取消 {result.Cancelled} · 待處理 {result.Pending}</p>
      <ol>{result.Tasks.map((item) => <li key={item.ID}>
        <strong>{bots.find((bot) => bot.id === item.AssigneeBotID)?.name ?? '專職 bot'} · {stateNames[item.State]}</strong>
        <p>{item.Instruction}</p>
        {item.ErrorCode ? <p>錯誤代碼：{item.ErrorCode}</p> : null}
        {item.ChildRunID && item.ResultMessageID ? <Button size="sm" disabled={busy} onPress={() => act(async () => {
          const child = await request<Run>(`/runs/${encodeURIComponent(item.ChildRunID)}`);
          if (child.room_id) navigate(`/rooms/${encodeURIComponent(child.room_id)}`);
        })}>開啟子任務回覆</Button> : null}
      </li>)}</ol>
    </section> : null}
  </details>;
}
