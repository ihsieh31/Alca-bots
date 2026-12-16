import type { JSX } from 'preact';
import { useEffect, useLayoutEffect, useMemo, useRef, useState } from 'preact/hooks';
import type { Message, Room, Run } from '../../protocol/types';
import { IconChat, Link, navigate, type PageComponent } from '../../app/router';
import { createRoom, describeActionError, discardMessage, pendingWorkspaceVersion, retryMessage, sendMessage } from '../../sync/actions';
import { watchRoom } from '../../sync/client';
import { messages, pendingMessages, rooms, runs, snapshotLoaded, terminalRunStates, type PendingMessage } from '../../sync/store';
import { Button } from '../../ui/Button';
import { confirm, Sheet } from '../../ui/Confirm';
import { haptic } from '../../ui/haptics';
import { EmptyState, InlineError, Skeleton, useStickToBottom } from '../../ui/Status';
import { RunCard } from '../runs/Controls';

function NewRoomSheet({ onClose }: { onClose: () => void }) {
  const [title, setTitle] = useState('');
  const [error, setError] = useState<string | null>(null);
  const [busy, setBusy] = useState(false);
  const inFlight = useRef(false);

  async function onSubmit(event: Event) {
    event.preventDefault();
    if (inFlight.current) return;
    const trimmed = title.trim();
    if (trimmed.length > 80) {
      setError('名稱最多 80 個字。');
      haptic('error');
      return;
    }
    inFlight.current = true;
    setBusy(true);
    try {
      const room = await createRoom(trimmed || '新對話');
      haptic('success');
      onClose();
      if (room.id) navigate(`/rooms/${encodeURIComponent(room.id)}`);
    } catch (failure) {
      haptic('error');
      setError(describeActionError(failure));
    } finally {
      inFlight.current = false;
      setBusy(false);
    }
  }

  return (
    <Sheet title="新對話" detail="替這段對話取個名字，之後可以在列表找到它。" onClose={onClose}>
      <form class="sheet-form" onSubmit={onSubmit} noValidate>
        <label class="field">
          <span class="field-label">對話名稱</span>
          <input
            class="input"
            aria-label="對話名稱"
            placeholder="例如：整理週報"
            maxLength={80}
            value={title}
            aria-invalid={error ? 'true' : undefined}
            aria-describedby={error ? 'new-room-error' : undefined}
            onInput={(event) => {
              setTitle((event.currentTarget as HTMLInputElement).value);
              if (error) setError(null);
            }}
          />
          <InlineError id="new-room-error" text={error} />
        </label>
        <div class="sheet-actions">
          <Button variant="ghost" onPress={onClose}>
            取消
          </Button>
          <Button type="submit" variant="primary" busy={busy} busyLabel="建立中" aria-label="建立對話">
            建立對話
          </Button>
        </div>
      </form>
    </Sheet>
  );
}

function lastMessageText(room: Room): string {
  const list = room.id ? messages.value[room.id] : undefined;
  const last = list && list.length > 0 ? list[list.length - 1] : undefined;
  if (last?.text) return last.text.replace(/\s+/g, ' ');
  return room.last_seq > 0 ? '點開查看對話' : '還沒有訊息';
}

function roomIsBusy(room: Room): boolean {
  const list = room.id ? runs.value[room.id] : undefined;
  return Boolean(list?.some((run) => !terminalRunStates.includes(run.state)));
}

function RoomList() {
  const [creating, setCreating] = useState(false);
  const list = rooms.value;

  if (!snapshotLoaded.value && list.length === 0) {
    return (
      <div class="room-list-page" aria-busy="true">
        <Skeleton lines={2} avatar />
        <Skeleton lines={2} avatar />
        <Skeleton lines={2} avatar />
      </div>
    );
  }

  return (
    <div class="room-list-page">
      <div class="page-head">
        <h2 class="page-heading">對話</h2>
        <Button variant="primary" size="sm" haptic="tap" aria-label="新對話" onPress={() => setCreating(true)}>
          新對話
        </Button>
      </div>
      {list.length === 0 ? (
        <EmptyState
          icon={<IconChat />}
          title="還沒有對話"
          detail="開一段新對話，交代工作給你的 bot。"
          action={
            <Button variant="primary" haptic="tap" onPress={() => setCreating(true)}>
              開始新對話
            </Button>
          }
        />
      ) : (
        <ul class="list room-list" aria-label="對話列表">
          {list.map((room) => (
            <li key={room.id} class="list-enter">
              <Link href={`/rooms/${encodeURIComponent(room.id ?? '')}`} class="list-item room-row">
                <span class="room-avatar" aria-hidden="true">
                  {(room.title || '對').slice(0, 1)}
                </span>
                <span class="room-row-body">
                  <span class="room-row-title">{room.title || '未命名對話'}</span>
                  <span class="room-row-sub">{lastMessageText(room)}</span>
                </span>
                {roomIsBusy(room) ? <span class="room-row-live" role="img" aria-label="執行中" /> : null}
              </Link>
            </li>
          ))}
        </ul>
      )}
      {creating ? <NewRoomSheet onClose={() => setCreating(false)} /> : null}
    </div>
  );
}

function formatTime(value: string): string {
  const date = new Date(value);
  if (Number.isNaN(date.getTime())) return '';
  return date.toLocaleTimeString('zh-TW', { hour: '2-digit', minute: '2-digit' });
}

function MessageBubble({ message }: { message: Message }) {
  const mine = message.author_kind === 'user';
  return (
    <article class={`msg ${mine ? 'msg-user' : 'msg-bot'} list-enter`} data-seq={message.seq} aria-label={mine ? '我的訊息' : 'bot 回覆'}>
      <div class="msg-body">{message.text}</div>
      <time class="msg-time" dateTime={message.created_at}>
        {formatTime(message.created_at)}
      </time>
    </article>
  );
}

function PendingBubble({ pending }: { pending: PendingMessage }) {
  const failed = pending.state === 'failed';
  return (
    <article class={`msg msg-user msg-pending ${failed ? 'is-failed' : 'is-sending'} list-enter`} aria-label="尚未送達的訊息">
      <div class="msg-body">{pending.text}</div>
      {failed ? (
        <div class="msg-fail" role="alert">
          <span class="msg-fail-text">{pending.errorText ?? '沒有送出。'}</span>
          <div class="msg-fail-actions">
            <Button size="sm" variant="secondary" haptic="tap" aria-label="重送" busyLabel="重送中" onPress={() => retryMessage(pending)}>
              重送
            </Button>
            <Button
              size="sm"
              variant="ghost"
              aria-label="捨棄"
              onPress={async () => {
                const ok = await confirm({
                  title: '捨棄這則訊息？',
                  detail: '訊息還沒送到伺服器，捨棄後不會保留。',
                  confirmLabel: '捨棄',
                  danger: true,
                });
                if (ok) discardMessage(pending);
              }}
            >
              捨棄
            </Button>
          </div>
        </div>
      ) : (
        <span class="msg-time">傳送中…</span>
      )}
    </article>
  );
}

function shouldShowRun(run: Run): boolean {
  if (!terminalRunStates.includes(run.state)) return true;
  if (run.resume_available) return true;
  return run.state !== 'completed';
}

type TimelineItem = { key: string; node: JSX.Element };

function buildTimeline(list: Message[], runList: Run[], pending: PendingMessage[]): TimelineItem[] {
  const visibleRuns = runList.filter(shouldShowRun);
  const placed = new Set<string>();
  const items: TimelineItem[] = [];
  for (const message of list) {
    items.push({ key: `m:${message.id ?? message.seq}`, node: <MessageBubble message={message} /> });
    for (const run of visibleRuns) {
      if (run.id && run.trigger_message_id && run.trigger_message_id === message.id) {
        placed.add(run.id);
        items.push({ key: `r:${run.id}`, node: <RunCard run={run} /> });
      }
    }
  }
  for (const run of visibleRuns) {
    if (run.id && !placed.has(run.id)) items.push({ key: `r:${run.id}`, node: <RunCard run={run} /> });
  }
  for (const item of pending) items.push({ key: `p:${item.clientId}`, node: <PendingBubble pending={item} /> });
  return items;
}

function prefersNewlineOnEnter(): boolean {
  return Boolean(globalThis.matchMedia?.('(pointer: coarse)').matches);
}

function Composer({ room }: { room: Room }) {
  const [text, setText] = useState('');
  const ref = useRef<HTMLTextAreaElement>(null);
  const version = pendingWorkspaceVersion.value;

  useLayoutEffect(() => {
    const element = ref.current;
    if (!element) return;
    element.style.height = 'auto';
    element.style.height = `${Math.min(element.scrollHeight, 180)}px`;
  }, [text]);

  function submit() {
    const trimmed = text.trim();
    if (!trimmed) return;
    setText('');
    haptic('tap');
    void sendMessage(room, trimmed).then((ok) => {
      if (!ok) haptic('error');
    });
    ref.current?.focus();
  }

  function onKeyDown(event: KeyboardEvent) {
    if (event.key !== 'Enter' || event.shiftKey || event.isComposing || event.keyCode === 229) return;
    if (prefersNewlineOnEnter() && !(event.metaKey || event.ctrlKey)) return;
    event.preventDefault();
    submit();
  }

  return (
    <form
      class="composer"
      onSubmit={(event) => {
        event.preventDefault();
        submit();
      }}
    >
      {version ? (
        <div class="composer-chip" role="status">
          下一則訊息會帶工作區版本 <code>{version.slice(0, 12)}</code>
        </div>
      ) : null}
      <div class="composer-box">
        <label class="sr-only" for="composer-input">
          訊息
        </label>
        <textarea
          id="composer-input"
          ref={ref}
          class="composer-input"
          aria-label="訊息"
          rows={1}
          placeholder="交代工作給 bot…"
          value={text}
          enterkeyhint="send"
          onInput={(event) => setText((event.currentTarget as HTMLTextAreaElement).value)}
          onKeyDown={onKeyDown}
        />
        <button type="submit" class="composer-send" aria-label="送出" disabled={text.trim() === ''}>
          <svg viewBox="0 0 24 24" width="20" height="20" aria-hidden="true" fill="none" stroke="currentColor" stroke-width="2.2" stroke-linecap="round" stroke-linejoin="round">
            <path d="M12 19V5M5.5 11.5 12 5l6.5 6.5" />
          </svg>
        </button>
      </div>
    </form>
  );
}

function RoomDetail({ id }: { id: string }) {
  useEffect(() => watchRoom(id), [id]);
  const room = rooms.value.find((item) => item.id === id);
  const list = messages.value[id] ?? [];
  const runList = runs.value[id] ?? [];
  const pending = pendingMessages.value[id] ?? [];
  const timeline = useMemo(() => buildTimeline(list, runList, pending), [list, runList, pending]);
  const lastRunSignature = runList.map((run) => `${run.id}:${run.state}`).join('|');
  const { ref, atBottom, scrollToBottom } = useStickToBottom<HTMLDivElement>(`${timeline.length}:${lastRunSignature}`);

  if (!room) {
    if (!snapshotLoaded.value) {
      return (
        <div class="room" aria-busy="true">
          <Skeleton lines={4} />
        </div>
      );
    }
    return (
      <EmptyState
        icon={<IconChat />}
        title="找不到這段對話"
        detail="它可能已被移除，或你沒有權限查看。"
        action={
          <Button variant="primary" onPress={() => navigate('/', { replace: true })}>
            回到對話列表
          </Button>
        }
      />
    );
  }

  return (
    <div class="room">
      <div class="room-scroll" ref={ref} role="log" aria-live="polite" aria-label="對話內容">
        {timeline.length === 0 ? (
          <div class="room-empty">
            <span class="room-empty-mark" aria-hidden="true">
              <IconChat />
            </span>
            <p class="room-empty-title">開始交代工作吧</p>
            <p class="room-empty-detail">bot 會在這裡回覆。執行中可以隨時停止。</p>
          </div>
        ) : (
          <div class="timeline">
            {timeline.map((item) => (
              <div key={item.key} class="timeline-item">
                {item.node}
              </div>
            ))}
          </div>
        )}
      </div>
      <button
        type="button"
        class={`jump-latest ${atBottom ? '' : 'is-visible'}`}
        aria-label="跳到最新"
        tabIndex={atBottom ? -1 : 0}
        aria-hidden={atBottom ? 'true' : undefined}
        onClick={() => scrollToBottom()}
      >
        <svg viewBox="0 0 24 24" width="18" height="18" aria-hidden="true" fill="none" stroke="currentColor" stroke-width="2.2" stroke-linecap="round" stroke-linejoin="round">
          <path d="M12 5v14M5.5 12.5 12 19l6.5-6.5" />
        </svg>
      </button>
      <Composer room={room} />
    </div>
  );
}

const ChatPage: PageComponent = ({ params }) => {
  if (params.id) return <RoomDetail id={params.id} />;
  return <RoomList />;
};

export default ChatPage;
