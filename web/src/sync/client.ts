import { batch } from '@preact/signals';
import type {
  AccessRequest,
  Credential,
  Device,
  ErrorResponse,
  Items,
  MeResponse,
  Message,
  Room,
  Run,
  User,
} from '../protocol/types';
import {
  bumpResource,
  clearSessionState,
  credentials,
  devices,
  me,
  openRooms,
  reconcilePreviews,
  requests,
  rooms,
  session,
  sessionEpoch,
  setRoomMessages,
  setRoomRuns,
  snapshotLoaded,
  syncErrorText,
  users,
  type Resource,
} from './store';

export { clearSessionState } from './store';

const apiBase = '/api/v1';
const coalesceDelayMs = 25;

export class ApiError extends Error {
  readonly status: number;
  readonly code: string;
  readonly messageKey: string;
  readonly detail: Record<string, string>;

  constructor(status: number, code: string, messageKey: string, detail: Record<string, string> = {}) {
    super(code);
    this.name = 'ApiError';
    this.status = status;
    this.code = code;
    this.messageKey = messageKey;
    this.detail = detail;
  }
}

export function apiPath(path: string): string {
  if (path.startsWith('/api/')) return path;
  return `${apiBase}${path.startsWith('/') ? path : `/${path}`}`;
}

export function handleUnauthorized(): void {
  clearSessionState();
  session.value = 'signed_out';
}

async function readError(response: Response): Promise<ApiError> {
  try {
    const body = (await response.json()) as ErrorResponse;
    if (body?.error?.code) {
      return new ApiError(
        response.status,
        body.error.code,
        body.error.message_key ?? `errors.${body.error.code}`,
        body.error.detail ?? {},
      );
    }
  } catch {
    return new ApiError(response.status, fallbackCode(response.status), `errors.${fallbackCode(response.status)}`);
  }
  return new ApiError(response.status, fallbackCode(response.status), `errors.${fallbackCode(response.status)}`);
}

function fallbackCode(status: number): string {
  if (status === 401) return 'unauthorized';
  if (status === 403) return 'forbidden';
  if (status === 404) return 'not_found';
  if (status === 409) return 'conflict';
  if (status === 413) return 'input_too_large';
  if (status === 429) return 'rate_limited';
  if (status === 503) return 'unavailable';
  if (status >= 400 && status < 500) return 'invalid_request';
  return 'internal';
}

export async function request<T>(path: string, init: RequestInit = {}): Promise<T> {
  const startedEpoch = sessionEpoch();
  const headers = new Headers(init.headers);
  if (!headers.has('Accept')) headers.set('Accept', 'application/json');
  if (typeof init.body === 'string' && !headers.has('Content-Type')) {
    headers.set('Content-Type', 'application/json');
  }
  let response: Response;
  try {
    response = await fetch(apiPath(path), {
      ...init,
      headers,
      credentials: 'same-origin',
      cache: init.cache ?? 'no-store',
    });
  } catch (cause) {
    if (cause instanceof DOMException && cause.name === 'AbortError') throw cause;
    throw new ApiError(0, 'network_unavailable', 'errors.network_unavailable');
  }
  if (response.status === 401) {
    if (startedEpoch === sessionEpoch()) handleUnauthorized();
    throw await readError(response);
  }
  if (!response.ok) throw await readError(response);
  if (response.status === 204) return undefined as T;
  const text = await response.text();
  if (text === '') return undefined as T;
  return JSON.parse(text) as T;
}

export function postJSON<T>(path: string, body: unknown, init: RequestInit = {}): Promise<T> {
  return request<T>(path, { ...init, method: init.method ?? 'POST', body: JSON.stringify(body) });
}

const errorTexts: Record<string, string> = {
  unauthorized: '登入已失效，請重新配對這台裝置。',
  forbidden: '你沒有權限執行這個動作。',
  invalid_bot: 'Bot 資料不符合格式，請檢查名稱與專長。',
  bot_name_taken: '你已經有同名的 bot，請換一個名字。',
  not_found: '找不到這筆資料，可能已被移除或你沒有權限查看。',
  conflict: '內容和先前送出的不同，請重新整理後再試。',
  invalid_request: '輸入的內容不正確，請檢查後再試。',
  invalid_origin: '請從 Alca 的網址開啟後再操作。',
  rate_limited: '操作太頻繁，請稍候再試。',
  internal: '伺服器發生錯誤，請稍後再試。',
  unavailable: '服務暫時無法使用，請稍後再試。',
  worker_unavailable: '你的執行環境暫時無法使用，請稍後再試或聯絡管理員。',
  credential_unavailable: '沒有可用的模型憑證，請到「我」頁完成登入。',
  input_too_large: '內容太大，請縮小後再試。',
  not_available: '這個功能目前還不能使用。',
  network_unavailable: '連不到伺服器，請確認網路或 Tailscale 連線。',
  budget_exceeded: '已超過用量上限，請聯絡管理員。',
};

export function describeError(error: unknown): string {
  if (error instanceof ApiError) {
    if (error.messageKey === 'errors.invalid_origin') return errorTexts.invalid_origin;
    return errorTexts[error.code] ?? `操作沒有完成（${error.code}），請稍後再試。`;
  }
  if (error instanceof DOMException && error.name === 'AbortError') return '操作已取消。';
  return '發生未預期的錯誤，請重新整理頁面。';
}

let dirty = new Set<Resource>();
let running: Promise<void> | null = null;

export function scheduleRefresh(resource: Resource): Promise<void> {
  bumpResource(resource);
  dirty.add(resource);
  if (!running) {
    running = drain().finally(() => {
      running = null;
    });
  }
  return running;
}

export function refreshAll(): Promise<void> {
  return scheduleRefresh('all');
}

function delay(milliseconds: number): Promise<void> {
  return new Promise((resolve) => setTimeout(resolve, milliseconds));
}

async function drain(): Promise<void> {
  while (dirty.size > 0) {
    await delay(coalesceDelayMs);
    const batchResources = dirty;
    dirty = new Set();
    await refreshOnce(batchResources);
  }
}

type Apply = () => void;

function expand(wanted: Set<Resource>): Set<Resource> {
  if (wanted.has('all')) {
    return new Set<Resource>(['policies', 'rooms', 'messages', 'runs', 'requests', 'credentials', 'devices', 'users']);
  }
  const result = new Set(wanted);
  if (result.has('messages') || result.has('runs')) result.add('rooms');
  return result;
}

async function refreshOnce(wanted: Set<Resource>): Promise<void> {
  const startEpoch = sessionEpoch();
  const targets = expand(wanted);
  const isFullSnapshot = wanted.has('all');
  const tasks: Promise<Apply>[] = [];
  let fetchedRole: string | null = null;

  if (targets.has('policies')) {
    tasks.push(
      request<MeResponse>('/me').then((value) => {
        fetchedRole = value.user.role;
        return () => {
          me.value = value;
          session.value = 'signed_in';
        };
      }),
    );
  }
  if (targets.has('rooms')) {
    tasks.push(request<Items<Room>>('/rooms').then((value) => () => (rooms.value = value.items ?? [])));
  }
  const watched = openRooms.peek();
  if (targets.has('messages')) {
    for (const roomId of watched) {
      tasks.push(
        request<Items<Message>>(`/rooms/${encodeURIComponent(roomId)}/messages`).then(
          (value) => () => setRoomMessages(roomId, value.items ?? []),
        ),
      );
    }
  }
  if (targets.has('runs')) {
    for (const roomId of watched) {
      tasks.push(
        request<Items<Run>>(`/runs?room_id=${encodeURIComponent(roomId)}`).then(
          (value) => () => setRoomRuns(roomId, value.items ?? []),
        ),
      );
    }
  }
  if (targets.has('requests')) {
    tasks.push(
      request<Items<AccessRequest>>('/access-requests').then((value) => () => (requests.value = value.items ?? [])),
    );
  }
  if (targets.has('credentials')) {
    tasks.push(
      request<Items<Credential>>('/credentials').then((value) => () => (credentials.value = value.items ?? [])),
    );
  }
  if (targets.has('devices')) {
    tasks.push(request<Items<Device>>('/devices').then((value) => () => (devices.value = value.items ?? [])));
  }

  const results = await Promise.allSettled(tasks);
  if (sessionEpoch() !== startEpoch) return;

  let usersTask: PromiseSettledResult<Apply> | null = null;
  if (targets.has('users') && isManager(fetchedRole ?? me.peek()?.user.role ?? null)) {
    const [settled] = await Promise.allSettled([
      request<Items<User>>('/admin/users').then((value) => () => (users.value = value.items ?? [])),
    ]);
    if (sessionEpoch() !== startEpoch) return;
    usersTask = settled;
  }

  const all = usersTask ? [...results, usersTask] : results;
  let failure: unknown = null;
  batch(() => {
    for (const result of all) {
      if (result.status === 'fulfilled') result.value();
      else if (!failure) failure = result.reason;
    }
    reconcilePreviews();
    if (isFullSnapshot && session.peek() === 'signed_in') snapshotLoaded.value = true;
    if (failure) {
      if (!(failure instanceof ApiError && failure.status === 401)) syncErrorText.value = describeError(failure);
    } else {
      syncErrorText.value = null;
    }
  });
}

function isManager(role: string | null): boolean {
  return role === 'owner' || role === 'admin';
}

export async function loadOlderMessages(roomId: string, before: number): Promise<number> {
  const epoch = sessionEpoch();
  const page = await request<Items<Message>>(
    `/rooms/${encodeURIComponent(roomId)}/messages?before=${before}&limit=50`,
  );
  if (epoch !== sessionEpoch()) return 0;
  const items = page.items ?? [];
  setRoomMessages(roomId, items);
  return items.length;
}

export function watchRoom(roomId: string): () => void {
  if (!openRooms.peek().includes(roomId)) openRooms.value = [...openRooms.peek(), roomId];
  void scheduleRefresh('messages');
  void scheduleRefresh('runs');
  return () => {
    openRooms.value = openRooms.peek().filter((item) => item !== roomId);
  };
}
