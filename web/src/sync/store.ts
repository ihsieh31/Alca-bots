import { batch, computed, signal } from '@preact/signals';
import type {
  AccessRequest,
  Credential,
  Device,
  MeResponse,
  Message,
  Room,
  Run,
  RunState,
  User,
} from '../protocol/types';

export type SessionState = 'unknown' | 'signed_in' | 'signed_out';
export type ConnectionState = 'idle' | 'connecting' | 'live' | 'reconnecting' | 'offline' | 'stopped';

export type Resource =
  | 'devices'
  | 'bots'
  | 'rooms'
  | 'messages'
  | 'runs'
  | 'files'
  | 'requests'
  | 'credentials'
  | 'policies'
  | 'audit'
  | 'users'
  | 'all';

export const resources: readonly Resource[] = [
  'devices',
  'bots',
  'rooms',
  'messages',
  'runs',
  'files',
  'requests',
  'credentials',
  'policies',
  'audit',
  'users',
  'all',
];

export interface RunPreview {
  runId: string;
  attemptId: string;
  seq: number;
  text: string;
  broken: boolean;
}

export interface PendingMessage {
  clientId: string;
  roomId: string;
  text: string;
  state: 'sending' | 'failed';
  errorText?: string;
  createdAt: number;
}

export const session = signal<SessionState>('unknown');
export const connection = signal<ConnectionState>('idle');
export const snapshotLoaded = signal(false);
export const syncErrorText = signal<string | null>(null);

export const me = signal<MeResponse | null>(null);
export const rooms = signal<Room[]>([]);
export const messages = signal<Record<string, Message[]>>({});
export const runs = signal<Record<string, Run[]>>({});
export const requests = signal<AccessRequest[]>([]);
export const credentials = signal<Credential[]>([]);
export const devices = signal<Device[]>([]);
export const users = signal<User[]>([]);

export const previews = signal<Record<string, RunPreview>>({});
export const pendingMessages = signal<Record<string, PendingMessage[]>>({});
export const openRooms = signal<string[]>([]);
export const resourceVersions = signal<Record<string, number>>({});

export const isAdmin = computed(() => {
  const role = me.value?.user.role;
  return role === 'owner' || role === 'admin';
});

export const pendingRequestCount = computed(
  () => requests.value.filter((item) => item.state === 'pending').length,
);

export const terminalRunStates: readonly RunState[] = ['completed', 'failed', 'cancelled', 'interrupted'];
export const activeRunStates: readonly RunState[] = ['queued', 'starting', 'running', 'waiting_approval', 'parked'];

let epoch = 0;

export function sessionEpoch(): number {
  return epoch;
}

export function bumpResource(resource: Resource): void {
  const current = resourceVersions.peek();
  resourceVersions.value = { ...current, [resource]: (current[resource] ?? 0) + 1 };
}

export function resourceVersion(resource: Resource): number {
  return resourceVersions.value[resource] ?? 0;
}

export function sortMessages(list: Message[]): Message[] {
  return [...list].sort((left, right) => left.seq - right.seq);
}

export function mergeMessages(existing: Message[] | undefined, incoming: Message[]): Message[] {
  const byKey = new Map<string, Message>();
  for (const item of existing ?? []) byKey.set(item.id ?? `seq:${item.seq}`, item);
  for (const item of incoming) byKey.set(item.id ?? `seq:${item.seq}`, item);
  return sortMessages([...byKey.values()]);
}

export function setRoomMessages(roomId: string, incoming: Message[]): void {
  const current = messages.peek();
  messages.value = { ...current, [roomId]: mergeMessages(current[roomId], incoming) };
  settlePending(roomId);
}

export function setRoomRuns(roomId: string, list: Run[]): void {
  runs.value = { ...runs.peek(), [roomId]: list };
}

export function upsertRun(run: Run): void {
  if (!run.room_id) return;
  const current = runs.peek();
  const list = current[run.room_id] ?? [];
  const index = list.findIndex((item) => item.id === run.id);
  const next = index >= 0 ? list.map((item, position) => (position === index ? run : item)) : [...list, run];
  runs.value = { ...current, [run.room_id]: next };
}

export function addPendingMessage(pending: PendingMessage): void {
  const current = pendingMessages.peek();
  const list = (current[pending.roomId] ?? []).filter((item) => item.clientId !== pending.clientId);
  pendingMessages.value = { ...current, [pending.roomId]: [...list, pending] };
}

export function updatePendingMessage(roomId: string, clientId: string, patch: Partial<PendingMessage>): void {
  const current = pendingMessages.peek();
  const list = current[roomId] ?? [];
  pendingMessages.value = {
    ...current,
    [roomId]: list.map((item) => (item.clientId === clientId ? { ...item, ...patch } : item)),
  };
}

export function removePendingMessage(roomId: string, clientId: string): void {
  const current = pendingMessages.peek();
  const list = current[roomId];
  if (!list) return;
  pendingMessages.value = { ...current, [roomId]: list.filter((item) => item.clientId !== clientId) };
}

function settlePending(roomId: string): void {
  const pending = pendingMessages.peek()[roomId];
  if (!pending || pending.length === 0) return;
  const delivered = new Set((messages.peek()[roomId] ?? []).map((item) => item.client_id).filter(Boolean));
  const remaining = pending.filter((item) => !delivered.has(item.clientId));
  if (remaining.length !== pending.length) {
    pendingMessages.value = { ...pendingMessages.peek(), [roomId]: remaining };
  }
}

export function findRun(runId: string): Run | undefined {
  for (const list of Object.values(runs.peek())) {
    const found = list.find((item) => item.id === runId);
    if (found) return found;
  }
  return undefined;
}

function finalMessagePresent(run: Run): boolean {
  if (!run.final_message_id || !run.room_id) return false;
  return (messages.peek()[run.room_id] ?? []).some((item) => item.id === run.final_message_id);
}

export function reconcilePreviews(): void {
  const current = previews.peek();
  let changed = false;
  const next: Record<string, RunPreview> = {};
  for (const [runId, preview] of Object.entries(current)) {
    const run = findRun(runId);
    if (run) {
      if (finalMessagePresent(run)) {
        changed = true;
        continue;
      }
      if (run.current_attempt_id && run.current_attempt_id !== preview.attemptId) {
        changed = true;
        continue;
      }
      if (terminalRunStates.includes(run.state) && run.state !== 'completed') {
        changed = true;
        continue;
      }
    }
    next[runId] = preview;
  }
  if (changed) previews.value = next;
}

export function previewText(runId: string): string | null {
  const preview = previews.value[runId];
  if (!preview || preview.broken || preview.text === '') return null;
  return preview.text;
}

export function clearSessionState(): void {
  epoch += 1;
  batch(() => {
    me.value = null;
    rooms.value = [];
    messages.value = {};
    runs.value = {};
    requests.value = [];
    credentials.value = [];
    devices.value = [];
    users.value = [];
    previews.value = {};
    pendingMessages.value = {};
    openRooms.value = [];
    snapshotLoaded.value = false;
    syncErrorText.value = null;
  });
}
