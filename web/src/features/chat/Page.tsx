import type { JSX } from 'preact';
import { lazy, Suspense } from 'preact/compat';
import { useEffect, useLayoutEffect, useMemo, useRef, useState } from 'preact/hooks';
import type { Message, Room, Run } from '../../protocol/types';
import { IconChat, navigate, registerTopbar, useLargeTitle, type Location, type PageComponent } from '../../app/router';
import { cancelRun, createRoom, describeActionError, discardMessage, pendingWorkspaceVersion, retryMessage, sendMessage } from '../../sync/actions';
import { groupPreviewState, previewBots } from '../../sync/group-preview';
import { loadOlderMessages, watchRoom } from '../../sync/client';
import {
  me,
  messages,
  pendingMessages,
  previewText,
  rooms,
  runs,
  snapshotLoaded,
  terminalRunStates,
  type PendingMessage,
} from '../../sync/store';
import { Button } from '../../ui/Button';
import { confirm, Sheet } from '../../ui/Confirm';
import { haptic } from '../../ui/haptics';
import { EmptyState, InlineError, Skeleton, useStickToBottom } from '../../ui/Status';
import { RunCard, runIsStopping } from '../runs/Controls';
import {
  baselineSeen,
  markSeen,
  relativeTime,
  roomIsUnread,
  roomLastMessage,
} from './summaries';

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

function useNow(intervalMs = 30_000): number {
  const [now, setNow] = useState(() => Date.now());
  useEffect(() => {
    const timer = setInterval(() => setNow(Date.now()), intervalMs);
    return () => clearInterval(timer);
  }, [intervalMs]);
  return now;
}

function activeRun(list: Run[]): Run | undefined {
  const live = list.filter((run) => !terminalRunStates.includes(run.state));
  return live.length > 0 ? live[live.length - 1] : undefined;
}

function summaryText(message: NonNullable<ReturnType<typeof roomLastMessage>>): string {
  const text = message.preview.replace(/\s+/g, ' ').trim();
  return message.author_kind === 'user' ? `你：${text}` : text;
}

const longPressMs = 480;

function RoomRow({ room, now, onMenu }: { room: Room; now: number; onMenu: (room: Room) => void }) {
  const href = `/rooms/${encodeURIComponent(room.id ?? '')}`;
  const last = roomLastMessage(room);
  const live = room.active_run;
  const unread = !live && roomIsUnread(room);
  const timer = useRef<ReturnType<typeof setTimeout> | null>(null);
  const origin = useRef<{ x: number; y: number } | null>(null);
  const suppressClick = useRef(false);

  function clearTimer() {
    if (timer.current) clearTimeout(timer.current);
    timer.current = null;
  }

  function openMenu() {
    suppressClick.current = true;
    haptic('longpress');
    onMenu(room);
  }

  useEffect(() => clearTimer, []);

  let sub: JSX.Element;
  if (last) sub = <span class="room-row-sub">{summaryText(last)}</span>;
  else if (room.last_seq > 0) sub = <span class="room-row-sub room-row-sub-loading" aria-label="載入摘要中" />;
  else sub = <span class="room-row-sub is-muted">還沒有訊息</span>;

  const status = live ? runStatus({ id: live.id, state: live.status }).label : unread ? '有新訊息' : '';
  return (
    <a
      href={href}
      class={`list-item room-row ${unread ? 'is-unread' : ''}`}
      aria-label={[room.title || '未命名對話', status].filter(Boolean).join('，')}
      onClick={(event) => {
        if (suppressClick.current) {
          suppressClick.current = false;
          event.preventDefault();
          return;
        }
        if (event.defaultPrevented || event.button !== 0 || event.metaKey || event.ctrlKey || event.shiftKey || event.altKey) return;
        event.preventDefault();
        navigate(href);
      }}
      onContextMenu={(event) => {
        event.preventDefault();
        clearTimer();
        if (!suppressClick.current) openMenu();
      }}
      onTouchStart={(event) => {
        const touch = event.touches[0];
        origin.current = touch ? { x: touch.clientX, y: touch.clientY } : null;
        suppressClick.current = false;
        clearTimer();
        timer.current = setTimeout(() => {
          timer.current = null;
          openMenu();
        }, longPressMs);
      }}
      onTouchMove={(event) => {
        const touch = event.touches[0];
        if (!touch || !origin.current) return;
        if (Math.abs(touch.clientX - origin.current.x) > 10 || Math.abs(touch.clientY - origin.current.y) > 10) clearTimer();
      }}
      onTouchEnd={clearTimer}
      onTouchCancel={clearTimer}
    >
      <span class="room-avatar" aria-hidden="true">
        {(room.title || '對').slice(0, 1)}
      </span>
      <span class="room-row-body">
        <span class="room-row-line">
          <span class="room-row-title">{room.title || '未命名對話'}</span>
          {last ? (
            <time class="room-row-time" dateTime={last.created_at}>
              {relativeTime(last.created_at, now)}
            </time>
          ) : null}
        </span>
        <span class="room-row-line">
          {sub}
          {live ? (
            <span class="room-row-live" aria-hidden="true">
              <i />
            </span>
          ) : unread ? (
            <span class="room-row-unread" aria-hidden="true" />
          ) : null}
        </span>
      </span>
    </a>
  );
}

function RoomMenu({ room, onClose }: { room: Room; onClose: () => void }) {
  const href = `/rooms/${encodeURIComponent(room.id ?? '')}`;
  const unread = roomIsUnread(room);
  return (
    <Sheet title={room.title || '未命名對話'} onClose={onClose}>
      <div class="sheet-menu" role="menu">
        <button
          type="button"
          role="menuitem"
          class="sheet-menu-item"
          onClick={() => {
            onClose();
            navigate(href);
          }}
        >
          開啟對話
        </button>
        {unread && room.id ? (
          <button
            type="button"
            role="menuitem"
            class="sheet-menu-item"
            onClick={() => {
              if (room.id) markSeen(room.id, room.last_seq);
              haptic('toggle');
              onClose();
            }}
          >
            標為已讀
          </button>
        ) : null}
        <button type="button" role="menuitem" class="sheet-menu-item is-cancel" onClick={onClose}>
          取消
        </button>
      </div>
    </Sheet>
  );
}

function ChatIllustration() {
  return (
    <svg class="empty-art" viewBox="0 0 160 120" aria-hidden="true">
      <circle cx="80" cy="62" r="52" class="art-halo" />
      <rect x="30" y="30" width="78" height="44" rx="16" class="art-card" />
      <rect x="44" y="45" width="40" height="6" rx="3" class="art-line" />
      <rect x="44" y="56" width="26" height="6" rx="3" class="art-line is-soft" />
      <path d="M48 74 40 88l20-14" class="art-card" />
      <rect x="68" y="58" width="64" height="38" rx="14" class="art-accent" />
      <circle cx="88" cy="77" r="3.5" class="art-dot" />
      <circle cx="100" cy="77" r="3.5" class="art-dot" />
      <circle cx="112" cy="77" r="3.5" class="art-dot" />
    </svg>
  );
}

function RoomList() {
  const [creating, setCreating] = useState(false);
  const [menuRoom, setMenuRoom] = useState<Room | null>(null);
  const headingRef = useLargeTitle<HTMLHeadingElement>();
  const list = rooms.value;
  const now = useNow();
  const roomKey = list.map((room) => `${room.id}:${room.last_seq}`).join('|');

  useEffect(() => {
    baselineSeen(list);
  }, [roomKey]);

  if (!snapshotLoaded.value && list.length === 0) {
    return (
      <div class="room-list-page" aria-busy="true">
        <div class="page-head">
          <h2 class="page-heading" ref={headingRef}>
            對話
          </h2>
        </div>
        <div class="list skeleton-list">
          <Skeleton lines={2} avatar />
          <Skeleton lines={2} avatar />
          <Skeleton lines={2} avatar />
        </div>
      </div>
    );
  }

  return (
    <div class="room-list-page">
      <div class="page-head">
        <h2 class="page-heading" ref={headingRef}>
          對話
        </h2>
        <Button variant="primary" size="sm" haptic="tap" aria-label="新對話" onPress={() => setCreating(true)}>
          <svg viewBox="0 0 24 24" width="16" height="16" aria-hidden="true" fill="none" stroke="currentColor" stroke-width="2.4" stroke-linecap="round">
            <path d="M12 5v14M5 12h14" />
          </svg>
          新對話
        </Button>
      </div>
      {list.length === 0 ? (
        <EmptyState
          art={<ChatIllustration />}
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
              <RoomRow room={room} now={now} onMenu={setMenuRoom} />
            </li>
          ))}
        </ul>
      )}
      {creating ? <NewRoomSheet onClose={() => setCreating(false)} /> : null}
      {menuRoom ? <RoomMenu room={menuRoom} onClose={() => setMenuRoom(null)} /> : null}
    </div>
  );
}

interface RunStatus {
  label: string;
  tone: 'active' | 'waiting' | 'success' | 'danger' | 'neutral';
  live: boolean;
}

function runStatus(run: Pick<Run, 'id' | 'state'>, stopping = false): RunStatus {
  if (stopping || String(run.state) === 'cancel_requested') return { label: '停止中', tone: 'waiting', live: true };
  const hasPreview = run.id ? previewText(run.id) !== null : false;
  switch (run.state) {
    case 'queued':
      return { label: '排隊中', tone: 'neutral', live: true };
    case 'starting':
      return { label: '思考中', tone: 'active', live: true };
    case 'running':
      return { label: hasPreview ? '執行中' : '思考中', tone: 'active', live: true };
    case 'waiting_approval':
      return { label: '等待核准', tone: 'waiting', live: true };
    case 'parked':
      return { label: '暫停中', tone: 'waiting', live: true };
    case 'completed':
      return { label: '已完成', tone: 'success', live: false };
    case 'failed':
      return { label: '失敗', tone: 'danger', live: false };
    case 'cancelled':
      return { label: '已取消', tone: 'neutral', live: false };
    case 'interrupted':
      return { label: '已中斷', tone: 'danger', live: false };
    default:
      return { label: String(run.state), tone: 'neutral', live: false };
  }
}

function latestRun(list: Run[]): Run | undefined {
  return activeRun(list) ?? list[list.length - 1];
}

function RoomHeaderStatus({ current }: { current: Location }) {
  const id = current.params.id ?? '';
  const room = rooms.value.find((item) => item.id === id);
  const run = latestRun(runs.value[id] ?? []);
  const stopping = run ? runIsStopping(run) : false;
  const status = run ? runStatus(run, stopping) : null;
  const canCancel = Boolean(run && status?.live && !stopping);

  async function onCancel() {
    if (!run) return;
    try {
      await cancelRun(run);
      haptic('success');
    } catch {
      haptic('error');
    }
  }

  return (
    <>
      <div class="topbar-titles">
        <h1 class="topbar-title is-stacked">{room?.title || '對話'}</h1>
        <p class={`topbar-sub tone-${status?.tone ?? 'neutral'}`} role="status" aria-label={status ? `執行狀態：${status.label}` : '主 bot'}>
          {status?.live ? <span class="topbar-live" aria-hidden="true" /> : null}
          <span>{room?.kind === 'group' ? `群組 · ${room.bot_name || '負責 bot'}` : (room?.bot_name || '主 bot')}</span>
          {status ? (
            <>
              <span aria-hidden="true"> · </span>
              <span class="topbar-state">{status.label}</span>
            </>
          ) : null}
        </p>
      </div>
      <div class="topbar-trailing">
        {canCancel ? (
          <Button variant="ghost" size="sm" class="topbar-cancel" aria-label="取消執行" busyLabel="取消中" onPress={onCancel}>
            <svg viewBox="0 0 24 24" width="14" height="14" aria-hidden="true" fill="currentColor">
              <rect x="6" y="6" width="12" height="12" rx="2.5" />
            </svg>
            取消
          </Button>
        ) : null}
      </div>
    </>
  );
}

registerTopbar('room', RoomHeaderStatus);

function formatTime(value: string): string {
  const date = new Date(value);
  if (Number.isNaN(date.getTime())) return '';
  return date.toLocaleTimeString('zh-TW', { hour: '2-digit', minute: '2-digit' });
}

function MessageBubble({ message, author }: { message: Message; author?: string }) {
  const mine = message.author_kind === 'user';
  return (
    <article class={`msg ${mine ? 'msg-user' : 'msg-bot'} list-enter`} data-seq={message.seq} aria-label={mine ? '我的訊息' : 'bot 回覆'}>
      {author && !mine ? <div class="group-author">{author}</div> : null}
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

function buildTimeline(list: Message[], runList: Run[], pending: PendingMessage[], names?: Map<string, string>): TimelineItem[] {
  const visibleRuns = runList.filter(shouldShowRun);
  const placed = new Set<string>();
  const items: TimelineItem[] = [];
  for (const message of list) {
    items.push({ key: `m:${message.id ?? message.seq}`, node: <MessageBubble message={message} author={names && message.author_id ? (names.get(message.author_id) ?? '群組 bot') : undefined} /> });
    for (const run of visibleRuns) {
      if (run.id && run.trigger_message_id && run.trigger_message_id === message.id) {
        placed.add(run.id);
        items.push({ key: `r:${run.id}`, node: <RunCard run={run} botName={names && run.bot_id ? (names.get(run.bot_id) ?? '群組 bot') : undefined} /> });
      }
    }
  }
  for (const run of visibleRuns) {
    if (run.id && !placed.has(run.id)) items.push({ key: `r:${run.id}`, node: <RunCard run={run} botName={names && run.bot_id ? (names.get(run.bot_id) ?? '群組 bot') : undefined} /> });
  }
  for (const item of pending) items.push({ key: `p:${item.clientId}`, node: <PendingBubble pending={item} /> });
  return items;
}

function Composer({ room }: { room: Room }) {
  const [text, setText] = useState('');
  const ref = useRef<HTMLTextAreaElement>(null);
  const version = pendingWorkspaceVersion.value;

  useLayoutEffect(() => {
    const element = ref.current;
    if (!element) return;
    element.style.height = 'auto';
    element.style.height = `${Math.min(Math.max(element.scrollHeight, 44), 180)}px`;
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
      <div
        class="composer-box"
        onMouseDown={(event) => {
          const target = event.target as HTMLElement;
          if (target.closest('button, textarea')) return;
          event.preventDefault();
          ref.current?.focus();
        }}
      >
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
        <button type="submit" class="composer-send" aria-label="送出" disabled={text.trim() === ''} onMouseDown={(event) => event.preventDefault()}>
          <svg viewBox="0 0 24 24" width="20" height="20" aria-hidden="true" fill="none" stroke="currentColor" stroke-width="2.2" stroke-linecap="round" stroke-linejoin="round">
            <path d="M12 19V5M5.5 11.5 12 5l6.5 6.5" />
          </svg>
        </button>
      </div>
    </form>
  );
}

const TaskBatches = lazy(() => import("../collaboration/TaskBatches"));

function RoomDetail({ id }: { id: string }) {
  useEffect(() => watchRoom(id), [id]);
  const room = rooms.value.find((item) => item.id === id);
  const list = messages.value[id] ?? [];
  const runList = runs.value[id] ?? [];
  const pending = pendingMessages.value[id] ?? [];
  const catalogue = previewBots.value;
  const isGroup = room?.kind === 'group';
  const timeline = useMemo(() => buildTimeline(list, runList, pending,
    isGroup ? new Map(catalogue.filter((bot) => bot.id).map((bot) => [bot.id ?? '', bot.name])) : undefined,
  ), [list, runList, pending, isGroup, catalogue]);
  const lastRunSignature = runList.map((run) => `${run.id}:${run.state}`).join('|');
  const { ref, atBottom, scrollToBottom } = useStickToBottom<HTMLDivElement>(`${timeline.length}:${lastRunSignature}`);
  const lastSeq = room?.last_seq ?? 0;
  const earliest = list[0]?.seq;
  const [olderExhausted, setOlderExhausted] = useState(false);
  const [olderError, setOlderError] = useState<string | null>(null);
  const restoreFrom = useRef<{ node: HTMLElement; top: number; previous: number } | null>(null);

  useLayoutEffect(() => {
    const anchor = restoreFrom.current;
    if (!anchor || anchor.previous === earliest) return;
    const scroll = anchor.node.closest<HTMLElement>('.room-scroll');
    if (scroll && anchor.node.isConnected) scroll.scrollTop += anchor.node.getBoundingClientRect().top - anchor.top;
    restoreFrom.current = null;
  }, [earliest]);

  async function loadOlder(event: MouseEvent) {
    if (!earliest || earliest <= 1) return;
    setOlderError(null);
    try {
      const scroll = (event.currentTarget as HTMLButtonElement | null)?.closest('.room-scroll');
      // 錨定第一個已顯示的訊息；載入後不要把正在閱讀的位置拉到底。
      const node = scroll?.querySelector<HTMLElement>('[data-seq]');
      if (node) restoreFrom.current = { node, top: node.getBoundingClientRect().top, previous: earliest };
      const count = await loadOlderMessages(id, earliest);
      if (count === 0) {
        restoreFrom.current = null;
        setOlderExhausted(true);
      }
    } catch (error) {
      restoreFrom.current = null;
      setOlderError(describeActionError(error));
    }
  }

  useEffect(() => {
    if (room?.id) markSeen(room.id, lastSeq);
  }, [room?.id, lastSeq]);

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
      {isGroup && groupPreviewState.value === "enabled" ? <Suspense fallback={null}>
        <TaskBatches key={id} roomId={id} runs={runList} bots={catalogue}
          isCreator={Boolean(room.owner_id && room.owner_id === me.value?.user.id)} />
      </Suspense> : null}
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
            {!olderExhausted && earliest !== undefined && earliest > 1 ? (
              <div class="room-history">
                <Button variant="secondary" size="sm" busyLabel="載入中" onPress={loadOlder}>
                  載入較早訊息
                </Button>
                <InlineError text={olderError} />
              </div>
            ) : null}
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
      {isGroup ? <p class="group-chat-guide">輸入 @名稱 指定群組 bot；未指定時由負責 bot 處理。</p> : null}
      <Composer room={room} />
    </div>
  );
}

const ChatPage: PageComponent = ({ params }) => {
  if (params.id) return <RoomDetail id={params.id} />;
  return <RoomList />;
};

export default ChatPage;
