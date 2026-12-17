import { effect, signal } from '@preact/signals';
import type {
  AccessRequest,
  Decision,
  DeviceInfo,
  FileEntry,
  Invite,
  Items,
  LoginSession,
  MessageAck,
  NewMessage,
  PairResult,
  Policy,
  PolicyPatch,
  RequestSpec,
  ResumeIntent,
  Room,
  Run,
  User,
  UserSpec,
} from '../protocol/types';
import { saveFile } from '../bridge/web';
import { ApiError, apiPath, describeError, handleUnauthorized, postJSON, request, scheduleRefresh } from './client';
import {
  addPendingMessage,
  devices,
  me,
  pendingMessages,
  removePendingMessage,
  session,
  sessionEpoch,
  setRoomMessages,
  terminalRunStates,
  updatePendingMessage,
  upsertRun,
  type PendingMessage,
} from './store';

export const maxUploadBytes = 100 * 1024 * 1024;

export const pendingWorkspaceVersion = signal<string | null>(null);
export const stoppingRuns = signal<Record<string, true>>({});

const pendingBodies = new Map<string, { roomId: string; body: NewMessage }>();

effect(() => {
  if (session.value === 'signed_out') {
    pendingWorkspaceVersion.value = null;
    stoppingRuns.value = {};
    pendingBodies.clear();
  }
});

export function newClientId(): string {
  const cryptoApi = globalThis.crypto as Crypto | undefined;
  if (cryptoApi && typeof cryptoApi.randomUUID === 'function') return cryptoApi.randomUUID();
  const bytes = new Uint8Array(16);
  if (cryptoApi?.getRandomValues) cryptoApi.getRandomValues(bytes);
  else for (let index = 0; index < bytes.length; index += 1) bytes[index] = Math.floor(Math.random() * 256);
  bytes[6] = (bytes[6] & 0x0f) | 0x40;
  bytes[8] = (bytes[8] & 0x3f) | 0x80;
  const hex = Array.from(bytes, (value) => value.toString(16).padStart(2, '0')).join('');
  return `${hex.slice(0, 8)}-${hex.slice(8, 12)}-${hex.slice(12, 16)}-${hex.slice(16, 20)}-${hex.slice(20)}`;
}

function segment(value: string | undefined): string {
  return encodeURIComponent(value ?? '');
}

export function workspaceVersionFor(room: Room | undefined): string {
  return pendingWorkspaceVersion.value ?? room?.workspace_version ?? '';
}

async function deliver(roomId: string, clientId: string): Promise<boolean> {
  const entry = pendingBodies.get(clientId);
  if (!entry) return false;
  updatePendingMessage(roomId, clientId, { state: 'sending', errorText: undefined });
  const epoch = sessionEpoch();
  let acknowledgement: MessageAck;
  try {
    acknowledgement = await postJSON<MessageAck>(`/rooms/${segment(roomId)}/messages`, entry.body);
  } catch (error) {
    if (error instanceof ApiError && error.status === 401) return false;
    updatePendingMessage(roomId, clientId, { state: 'failed', errorText: describeError(error) });
    return false;
  }
  if (epoch !== sessionEpoch()) return false;
  // POST commits before returning ID/seq. Preserve that fact even if the next GET fails.
  // A snapshot that already contains the message is authoritative: do not replace it.
  const confirmed = pendingMessages.peek()[roomId]?.some((item) => item.clientId === clientId);
  if (confirmed && acknowledgement?.id && acknowledgement.seq > 0) {
    const userId = me.peek()?.user.id;
    setRoomMessages(roomId, [{
      id: acknowledgement.id,
      room_id: roomId,
      author_id: userId,
      owner_user_id: userId,
      author_kind: 'user',
      client_id: clientId,
      kind: 'text',
      text: entry.body.text,
      workspace_version: entry.body.workspace_version,
      seq: acknowledgement.seq,
      created_at: new Date().toISOString(),
    }]);
  }
  pendingBodies.delete(clientId);
  if (entry.body.workspace_version && pendingWorkspaceVersion.peek() === entry.body.workspace_version) {
    pendingWorkspaceVersion.value = null;
  }
  void scheduleRefresh('messages');
  return true;
}

export function sendMessage(room: Room, text: string): Promise<boolean> {
  const roomId = room.id ?? '';
  const clientId = newClientId();
  const body: NewMessage = { client_id: clientId, text, workspace_version: workspaceVersionFor(room) };
  pendingBodies.set(clientId, { roomId, body });
  const pending: PendingMessage = { clientId, roomId, text, state: 'sending', createdAt: Date.now() };
  addPendingMessage(pending);
  return deliver(roomId, clientId);
}

export function retryMessage(pending: PendingMessage): Promise<boolean> {
  if (!pendingBodies.has(pending.clientId)) {
    pendingBodies.set(pending.clientId, {
      roomId: pending.roomId,
      body: { client_id: pending.clientId, text: pending.text, workspace_version: '' },
    });
  }
  return deliver(pending.roomId, pending.clientId);
}

export function discardMessage(pending: PendingMessage): void {
  pendingBodies.delete(pending.clientId);
  removePendingMessage(pending.roomId, pending.clientId);
}

export function hasPending(roomId: string): boolean {
  return (pendingMessages.peek()[roomId] ?? []).some((item) => item.state === 'sending');
}

export async function createRoom(title: string): Promise<Room> {
  const room = await postJSON<Room>('/rooms', { client_id: newClientId(), title });
  void scheduleRefresh('rooms');
  return room;
}

export function isStopping(run: Run): boolean {
  return Boolean(run.id && stoppingRuns.value[run.id]) && !terminalRunStates.includes(run.state);
}

export function settleStopping(run: Run): void {
  if (!run.id || !stoppingRuns.peek()[run.id]) return;
  if (!terminalRunStates.includes(run.state)) return;
  const next = { ...stoppingRuns.peek() };
  delete next[run.id];
  stoppingRuns.value = next;
}

export async function cancelRun(run: Run): Promise<Run> {
  const runId = run.id ?? '';
  stoppingRuns.value = { ...stoppingRuns.peek(), [runId]: true };
  try {
    const updated = await postJSON<Run>(`/runs/${segment(runId)}/cancel`, {});
    upsertRun(updated);
    settleStopping(updated);
    void scheduleRefresh('runs');
    return updated;
  } catch (error) {
    const next = { ...stoppingRuns.peek() };
    delete next[runId];
    stoppingRuns.value = next;
    throw error;
  }
}

export type ConfirmFresh = () => Promise<boolean>;

export async function resumeRun(run: Run, confirmFresh: ConfirmFresh): Promise<Run | null> {
  const runId = run.id ?? '';
  const intent: ResumeIntent = {
    client_id: newClientId(),
    expected_attempt_id: run.current_attempt_id,
    allow_fresh_attempt: false,
  };
  let updated: Run;
  try {
    updated = await postJSON<Run>(`/runs/${segment(runId)}/resume`, intent);
  } catch (error) {
    if (!(error instanceof ApiError && error.status === 409 && error.code === 'resume_confirmation_required')) throw error;
    if (!(await confirmFresh())) return null;
    updated = await postJSON<Run>(`/runs/${segment(runId)}/resume`, { ...intent, allow_fresh_attempt: true });
  }
  upsertRun(updated);
  void scheduleRefresh('runs');
  return updated;
}

export type FileArea = 'workspace' | 'library/private' | 'library/team' | 'inbox';

export const fileAreas: { key: FileArea; label: string; writable: boolean }[] = [
  { key: 'workspace', label: '工作區', writable: true },
  { key: 'library/private', label: '我的資料庫', writable: true },
  { key: 'library/team', label: '團隊資料庫', writable: true },
  { key: 'inbox', label: '收到的檔案', writable: false },
];

export function normalizeLogicalPath(value: string): string {
  return value
    .trim()
    .replace(/\\/g, '/')
    .split('/')
    .filter((part) => part !== '' && part !== '.')
    .join('/');
}

export function validateLogicalPath(value: string): string | null {
  const raw = value.trim();
  if (raw === '') return '請輸入路徑。';
  if (raw.startsWith('/') || raw.startsWith('~') || /^[A-Za-z]:[\\/]/.test(raw)) return '請使用 workspace/ 這類邏輯路徑，不能用主機路徑。';
  const parts = raw.replace(/\\/g, '/').split('/');
  if (parts.includes('..')) return '路徑不能包含「..」。';
  const normalized = normalizeLogicalPath(raw);
  if (!fileAreas.some((area) => normalized === area.key || normalized.startsWith(`${area.key}/`))) {
    return '路徑要從 workspace/、library/private/、library/team/ 或 inbox/ 開始。';
  }
  return null;
}

export function validateUploadPath(value: string): string | null {
  const invalid = validateLogicalPath(value);
  if (invalid) return invalid;
  const normalized = normalizeLogicalPath(value);
  if (normalized === 'inbox' || normalized.startsWith('inbox/')) return '收到的檔案是唯讀的，請上傳到工作區或資料庫。';
  if (normalized.split('/').some((part) => part === '.alca')) return '不能上傳到 .alca 系統資料夾。';
  if (fileAreas.some((area) => area.key === normalized)) return '請指定檔名。';
  return null;
}

export async function listFiles(logicalPath: string): Promise<FileEntry[]> {
  const invalid = validateLogicalPath(logicalPath);
  if (invalid) throw new ApiError(400, 'invalid_request', 'errors.invalid_request');
  const result = await request<Items<FileEntry>>(`/files?path=${encodeURIComponent(normalizeLogicalPath(logicalPath))}`);
  return result?.items ?? [];
}

export async function uploadFile(directory: string, file: File): Promise<FileEntry> {
  const target = `${normalizeLogicalPath(directory)}/${file.name}`;
  const invalid = validateUploadPath(target);
  if (invalid) throw new UploadRejected(invalid);
  if (file.size > maxUploadBytes) throw new UploadRejected(`「${file.name}」超過 100MB，無法上傳。`);
  const entry = await request<FileEntry>(`/files?path=${encodeURIComponent(target)}`, {
    method: 'PUT',
    headers: { 'Content-Type': 'application/octet-stream' },
    body: file,
  });
  if (target.startsWith('workspace/') && entry?.workspace_version) pendingWorkspaceVersion.value = entry.workspace_version;
  void scheduleRefresh('files');
  return entry;
}

export class UploadRejected extends Error {
  constructor(message: string) {
    super(message);
    this.name = 'UploadRejected';
  }
}

export function describeActionError(error: unknown): string {
  if (error instanceof UploadRejected) return error.message;
  return describeError(error);
}

export async function createRequest(spec: Omit<RequestSpec, 'client_id'>): Promise<AccessRequest> {
  const created = await postJSON<AccessRequest>('/access-requests', { ...spec, client_id: newClientId() });
  void scheduleRefresh('requests');
  return created;
}

const decisionKeys = new Map<string, string>();

export async function decideRequest(item: AccessRequest, approve: boolean, selection: string[]): Promise<AccessRequest> {
  const requestId = item.id ?? '';
  const keyName = `${requestId}:${approve ? 'approve' : 'deny'}:${selection.join('\n')}`;
  let clientId = decisionKeys.get(keyName);
  if (!clientId) {
    clientId = newClientId();
    decisionKeys.set(keyName, clientId);
  }
  const decision: Decision = { client_id: clientId, mode: 'once', approve, selection: approve ? selection : [] };
  const result = await postJSON<AccessRequest>(`/access-requests/${segment(requestId)}/decide`, decision);
  decisionKeys.delete(keyName);
  void scheduleRefresh('requests');
  return result;
}

export async function cancelRequest(item: AccessRequest): Promise<AccessRequest> {
  const result = await postJSON<AccessRequest>(`/access-requests/${segment(item.id)}/cancel`, {});
  void scheduleRefresh('requests');
  return result;
}

export async function downloadDelivery(item: AccessRequest, name?: string): Promise<void> {
  const delivery = item.delivery;
  if (!delivery?.id) return;
  const files = name ? delivery.files.filter((file) => file.name === name) : delivery.files;
  for (const file of files) {
    await saveFile(file.name, apiPath(`/deliveries/${segment(delivery.id)}?name=${encodeURIComponent(file.name)}`));
  }
}

export interface PairBody {
  code: string;
  device: DeviceInfo;
}

export function guessDeviceKind(): string {
  const agent = typeof navigator === 'undefined' ? '' : navigator.userAgent;
  return /iPhone|iPad|iPod|Android|Mobile/i.test(agent) ? 'mobile' : 'desktop';
}

export function guessDeviceName(): string {
  const agent = typeof navigator === 'undefined' ? '' : navigator.userAgent;
  if (/iPhone/i.test(agent)) return 'iPhone';
  if (/iPad/i.test(agent)) return 'iPad';
  if (/Android/i.test(agent)) return 'Android 手機';
  if (/Macintosh/i.test(agent)) return 'Mac';
  if (/Windows/i.test(agent)) return 'Windows 電腦';
  return '我的裝置';
}

export async function pairDevice(code: string, name: string): Promise<PairResult> {
  const body: PairBody = { code: code.trim(), device: { name: name.trim(), kind: guessDeviceKind() } };
  const result = await postJSON<PairResult>('/pair', body);
  session.value = 'signed_in';
  await scheduleRefresh('all');
  return result;
}

export async function revokeDevice(deviceId: string): Promise<void> {
  await request<void>(`/devices/${segment(deviceId)}`, { method: 'DELETE' });
  void scheduleRefresh('devices');
}

export async function logoutThisDevice(): Promise<void> {
  const current = devices.peek().find((item) => item.current);
  if (current?.id) {
    try {
      await request<void>(`/devices/${segment(current.id)}`, { method: 'DELETE' });
    } catch (error) {
      if (!(error instanceof ApiError && error.status === 401)) throw error;
    }
  }
  handleUnauthorized();
}

export function createPairCode(): Promise<Invite> {
  return postJSON<Invite>('/devices/pair-code', { purpose: 'add_device' });
}

export async function startLogin(kind = 'claude_sub'): Promise<LoginSession> {
  return postJSON<LoginSession>('/credentials/login', { kind });
}

export async function completeLogin(sessionId: string, code: string): Promise<void> {
  await postJSON<void>(`/credentials/login/${segment(sessionId)}/complete`, { code: code.trim() });
  void scheduleRefresh('credentials');
}

export async function createUser(spec: Omit<UserSpec, 'client_id'>, clientId: string): Promise<User | undefined> {
  const user = await postJSON<User | undefined>('/admin/users', { ...spec, client_id: clientId });
  void scheduleRefresh('users');
  return user;
}

export async function setUserRole(userId: string, role: string): Promise<void> {
  await postJSON<void>(`/admin/users/${segment(userId)}`, { role }, { method: 'PATCH' });
  void scheduleRefresh('users');
}

export async function disableUser(userId: string): Promise<void> {
  await postJSON<void>(`/admin/users/${segment(userId)}`, { state: 'disabled' }, { method: 'PATCH' });
  void scheduleRefresh('users');
}

export function inviteUser(userId: string): Promise<Invite> {
  return postJSON<Invite>(`/admin/users/${segment(userId)}/invite`, {});
}

function policyQuery(scope: 'org' | 'user', userId?: string): string {
  return scope === 'user' ? `scope=user&user_id=${encodeURIComponent(userId ?? '')}` : 'scope=org';
}

export function getPolicy(scope: 'org' | 'user', userId?: string): Promise<Policy> {
  return request<Policy>(`/admin/policies?${policyQuery(scope, userId)}`);
}

export async function putPolicy(scope: 'org' | 'user', patch: PolicyPatch, userId?: string): Promise<void> {
  await postJSON<void>(`/admin/policies?${policyQuery(scope, userId)}`, patch, { method: 'PUT' });
  void scheduleRefresh('policies');
}
