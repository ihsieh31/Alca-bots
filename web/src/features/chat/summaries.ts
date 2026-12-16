import { signal } from '@preact/signals';
import type { Items, Message, Room, Run } from '../../protocol/types';
import { request } from '../../sync/client';
import { me, messages, openRooms, runs, sessionEpoch, setRoomMessages, setRoomRuns } from '../../sync/store';

// 對話列表要顯示最後一則訊息與執行狀態，但 Client API 的 Room 投影沒有這些欄位，
// 所以這裡替列表中的房間補抓 messages 與 runs（最多同時 3 個請求，失敗就安靜略過）。
// 已讀進度只存在這台裝置的 localStorage；伺服器有已讀 API 後改用它。

const maxConcurrent = 3;
const seenKey = 'alca.seen';

let active = 0;
const queue: Array<() => Promise<void>> = [];
const attemptedMessages = new Map<string, number>();
const inflightRuns = new Set<string>();

function pump(): void {
  while (active < maxConcurrent && queue.length > 0) {
    const job = queue.shift();
    if (!job) break;
    active += 1;
    void job().finally(() => {
      active -= 1;
      pump();
    });
  }
}

function enqueue(job: () => Promise<void>): void {
  queue.push(job);
  pump();
}

function lastMessage(roomId: string): Message | undefined {
  const list = messages.peek()[roomId];
  return list && list.length > 0 ? list[list.length - 1] : undefined;
}

export function ensureRoomSummaries(list: Room[]): void {
  const watched = openRooms.peek();
  for (const room of list) {
    const roomId = room.id;
    if (!roomId || room.last_seq <= 0 || watched.includes(roomId)) continue;
    const known = lastMessage(roomId)?.seq ?? 0;
    if (known >= room.last_seq || attemptedMessages.get(roomId) === room.last_seq) continue;
    attemptedMessages.set(roomId, room.last_seq);
    const epoch = sessionEpoch();
    enqueue(async () => {
      try {
        const value = await request<Items<Message>>(`/rooms/${encodeURIComponent(roomId)}/messages`);
        if (sessionEpoch() === epoch) setRoomMessages(roomId, value.items ?? []);
      } catch {
        return;
      }
    });
  }
}

export function refreshRoomRuns(list: Room[]): void {
  const watched = openRooms.peek();
  for (const room of list) {
    const roomId = room.id;
    if (!roomId || room.last_seq <= 0 || watched.includes(roomId) || inflightRuns.has(roomId)) continue;
    inflightRuns.add(roomId);
    const epoch = sessionEpoch();
    enqueue(async () => {
      try {
        const value = await request<Items<Run>>(`/runs?room_id=${encodeURIComponent(roomId)}`);
        if (sessionEpoch() === epoch) setRoomRuns(roomId, value.items ?? []);
      } catch {
        return;
      } finally {
        inflightRuns.delete(roomId);
      }
    });
  }
}

export function roomLastMessage(room: Room): Message | undefined {
  return room.id ? messages.value[room.id]?.at(-1) : undefined;
}

export function roomRuns(room: Room): Run[] {
  return room.id ? (runs.value[room.id] ?? []) : [];
}

function readSeen(): Record<string, number> {
  try {
    const raw = globalThis.localStorage?.getItem(seenKey);
    const parsed: unknown = raw ? JSON.parse(raw) : {};
    return parsed && typeof parsed === 'object' ? (parsed as Record<string, number>) : {};
  } catch {
    return {};
  }
}

export const seenSeqs = signal<Record<string, number>>(readSeen());

function writeSeen(next: Record<string, number>): void {
  seenSeqs.value = next;
  try {
    globalThis.localStorage?.setItem(seenKey, JSON.stringify(next));
  } catch {
    return;
  }
}

export function markSeen(roomId: string, seq: number): void {
  const current = seenSeqs.peek();
  if ((current[roomId] ?? -1) >= seq) return;
  writeSeen({ ...current, [roomId]: seq });
}

// 第一次在這台裝置看到的房間，以當下進度為基準，不把舊訊息全部算成未讀。
export function baselineSeen(list: Room[]): void {
  const current = seenSeqs.peek();
  let changed = false;
  const next = { ...current };
  for (const room of list) {
    if (!room.id || room.id in next) continue;
    next[room.id] = room.last_seq;
    changed = true;
  }
  if (changed) writeSeen(next);
}

export function roomIsUnread(room: Room): boolean {
  if (!room.id) return false;
  const seen = seenSeqs.value[room.id];
  if (seen === undefined || room.last_seq <= seen) return false;
  const last = roomLastMessage(room);
  if (!last) return true;
  if (last.seq <= seen) return false;
  const mine = last.author_kind === 'user' && (!last.author_id || last.author_id === me.value?.user.id);
  return !mine;
}

export function relativeTime(value: string | undefined, now = Date.now()): string {
  if (!value) return '';
  const date = new Date(value);
  const time = date.getTime();
  if (Number.isNaN(time)) return '';
  const diff = now - time;
  if (diff < 60_000) return '剛剛';
  if (diff < 60 * 60_000) return `${Math.floor(diff / 60_000)} 分鐘前`;
  const today = new Date(now);
  const startOfToday = new Date(today.getFullYear(), today.getMonth(), today.getDate()).getTime();
  if (time >= startOfToday) {
    return date.toLocaleTimeString('zh-TW', { hour: '2-digit', minute: '2-digit', hour12: false });
  }
  if (time >= startOfToday - 86_400_000) return '昨天';
  if (date.getFullYear() !== today.getFullYear()) return `${date.getFullYear()}/${date.getMonth() + 1}/${date.getDate()}`;
  return `${date.getMonth() + 1}/${date.getDate()}`;
}
