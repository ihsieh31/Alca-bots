import { signal } from '@preact/signals';
import type { Room } from '../../protocol/types';
import { messages } from '../../sync/store';

// 房間摘要由 GET /rooms 一次回傳。明細只在打開房間之後查詢。
// 已讀進度只存在這台裝置的 localStorage；伺服器有已讀 API 後改用它。
const seenKey = 'alca.seen';

export function roomLastMessage(room: Room): Pick<NonNullable<Room['last_message']>, 'preview' | 'author_kind' | 'created_at'> | undefined {
  const cached = room.id ? messages.value[room.id]?.at(-1) : undefined;
  if (cached && cached.seq >= room.last_seq) {
    return { preview: cached.text, author_kind: cached.author_kind, created_at: cached.created_at };
  }
  return room.last_message ?? undefined;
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
  // M1 房間只含擁有者和主 bot；使用者訊息是本人送出。
  return last.author_kind !== 'user';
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
