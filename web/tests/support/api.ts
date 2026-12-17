// T36 的 Web 行為測試共用假後端。
// 只用來驗證 UI 單元與流程：結果不能當作真手機或真主機的證據（真機走 make verify-host）。
// 串流 /api/v1/stream 在頁面內以 init script 包住 fetch 模擬；其他 /api/v1/** 由 page.route 交給 MockWorld。
import { readFile, stat } from 'node:fs/promises';
import { extname, join, normalize } from 'node:path';
import { fileURLToPath } from 'node:url';
import { expect, type Browser, type Page, type Request, type Route, type TestInfo } from '@playwright/test';
import type {
  AccessRequest,
  Bot,
  Credential,
  Device,
  ErrorResponse,
  Invite,
  MeResponse,
  Message,
  Policy,
  PolicyPatch,
  Room,
  Run,
  StreamLine,
  User,
} from '../../src/protocol/types';

export interface LoggedRequest {
  user: string | null;
  method: string;
  path: string;
  search: string;
  body: unknown;
}

export interface Session {
  user: string | null;
  deviceId: string | null;
}

interface Hold {
  method: string;
  path: string;
  arrived: Deferred<void>;
  release: Deferred<void>;
}

interface Override {
  method: string;
  path: string | RegExp;
  status: number;
  body?: unknown;
}

interface Deferred<T> {
  promise: Promise<T>;
  resolve: (value: T) => void;
}

function deferred<T>(): Deferred<T> {
  let resolve!: (value: T) => void;
  const promise = new Promise<T>((done) => {
    resolve = done;
  });
  return { promise, resolve };
}

const now = '2026-12-17T09:00:00Z';
const later = '2027-01-17T09:00:00Z';

export function errorBody(code: string, detail: Record<string, string> = {}): ErrorResponse {
  return { error: { code, message_key: `errors.${code}`, detail } };
}

export function makeUser(id: string, name: string, display: string, role: string, state = 'active'): User {
  return {
    id,
    name,
    display_name: display,
    role,
    unix_user: `alca-${name}`,
    unix_uid: 600 + Number(id.replace(/\D/g, '') || 1),
    state,
    created_at: now,
    disabled_at: null,
  };
}

export const defaultPolicy: Policy = {
  allowed_sources: ['claude_sub'],
  allowed_models: ['sonnet'],
  max_concurrent_runs: 2,
  run_limits: { max_minutes: 30, max_tool_calls: 200 },
};

function pathMatches(pattern: string | RegExp, path: string): boolean {
  return typeof pattern === 'string' ? pattern === path : pattern.test(path);
}

export class MockWorld {
  users: User[] = [];
  previewEnabled = false;
  bots: Bot[] = [];
  groupBots = new Map<string, string[]>();
  orgPolicy: Policy = structuredClone(defaultPolicy);
  userPolicies: Record<string, Policy> = {};
  rooms: Room[] = [];
  messages: Record<string, Message[]> = {};
  runs: Run[] = [];
  requests: AccessRequest[] = [];
  devices: Device[] = [];
  credentials: Credential[] = [];
  pairCodes: Record<string, string> = {};
  deliveryBytes: Record<string, string> = {};
  freshRequired = new Set<string>();
  log: LoggedRequest[] = [];
  private holds: Hold[] = [];
  private overrides: Override[] = [];
  private counter = 0;
  private seenClientIds = new Map<string, unknown>();

  nextId(prefix: string): string {
    this.counter += 1;
    return `${prefix}${this.counter}`;
  }

  user(id: string | null): User | undefined {
    return this.users.find((item) => item.id === id);
  }

  addPreviewBot(owner: string, name: string, kind = 'worker'): Bot {
    const bot: Bot = { id: this.nextId('bot'), owner_id: owner, name, kind, model: 'sonnet', engine_pref: 'auto',
      credential_pref: 'claude_sub', instruction_version: 'pinned', tools: [], skills: [], created_at: now };
    this.bots.push(bot);
    return bot;
  }

  addRoom(owner: string, id: string, title: string): Room {
    const room: Room = { id, owner_id: owner, kind: 'direct', title, workspace_version: 'wv1', last_seq: 0, last_message: null, active_run: null, bot_name: '主 bot' };
    this.rooms.push(room);
    this.messages[id] = [];
    return room;
  }

  addMessage(roomId: string, authorKind: 'user' | 'bot', text: string, extra: Partial<Message> = {}): Message {
    const room = this.rooms.find((item) => item.id === roomId);
    if (!room) throw new Error(`no room ${roomId}`);
    room.last_seq += 1;
    const message: Message = {
      id: this.nextId('m'),
      owner_user_id: room.owner_id,
      room_id: roomId,
      author_kind: authorKind,
      kind: 'text',
      text,
      workspace_version: room.workspace_version,
      seq: room.last_seq,
      created_at: now,
      ...extra,
    };
    this.messages[roomId].push(message);
    return message;
  }

  addRun(roomId: string, run: Partial<Run> & { id: string }): Run {
    const room = this.rooms.find((item) => item.id === roomId);
    const full: Run = {
      owner_user_id: room?.owner_id,
      bot_id: 'bot1',
      room_id: roomId,
      error_code: '',
      trigger_seq: 0,
      state: 'running',
      resume_available: false,
      ...run,
    };
    this.runs.push(full);
    return full;
  }

  addDevice(userId: string, id: string, name: string, current = false): Device {
    const device: Device = {
      id,
      user_id: userId,
      name,
      kind: 'mobile',
      current,
      created_at: now,
      expires_at: later,
      revoked_at: null,
    };
    this.devices.push(device);
    return device;
  }

  /** 讓下一個符合的請求在抵達時先算好回應內容，等 release() 之後才回。 */
  hold(method: string, path: string): { arrived: Promise<void>; release: () => void } {
    const entry: Hold = { method, path, arrived: deferred<void>(), release: deferred<void>() };
    this.holds.push(entry);
    return { arrived: entry.arrived.promise, release: () => entry.release.resolve() };
  }

  /** 讓下一個符合的請求回指定的錯誤（只生效一次）。 */
  failNext(method: string, path: string | RegExp, status: number, body: unknown = errorBody('internal')): void {
    this.overrides.push({ method, path, status, body });
  }

  requestsTo(method: string, path: string | RegExp): LoggedRequest[] {
    return this.log.filter((item) => item.method === method && pathMatches(path, item.path));
  }

  async handle(session: Session, route: Route, request: Request): Promise<void> {
    const url = new URL(request.url());
    const path = url.pathname.replace(/^\/api\/v1/, '') || '/';
    const method = request.method();
    let body: unknown = undefined;
    const raw = request.postData();
    if (raw) {
      try {
        body = JSON.parse(raw);
      } catch {
        body = raw;
      }
    }
    this.log.push({ user: session.user, method, path, search: url.search, body });

    const overrideIndex = this.overrides.findIndex((item) => item.method === method && pathMatches(item.path, path));
    let result: { status: number; body?: unknown; contentType?: string };
    if (overrideIndex >= 0) {
      const [override] = this.overrides.splice(overrideIndex, 1);
      result = { status: override.status, body: override.body };
      if (override.status === 401) session.user = null;
    } else {
      result = this.respond(session, method, path, url.searchParams, body);
    }

    const holdIndex = this.holds.findIndex((item) => item.method === method && item.path === path);
    if (holdIndex >= 0) {
      const [entry] = this.holds.splice(holdIndex, 1);
      entry.arrived.resolve();
      await entry.release.promise;
    }

    if (result.body === undefined) {
      await route.fulfill({ status: result.status, body: '' });
      return;
    }
    if (typeof result.body === 'string') {
      await route.fulfill({ status: result.status, contentType: result.contentType ?? 'text/plain', body: result.body });
      return;
    }
    await route.fulfill({ status: result.status, contentType: 'application/json', body: JSON.stringify(result.body) });
  }

  private idempotent<T>(key: string | undefined, make: () => T): T {
    if (!key) return make();
    if (this.seenClientIds.has(key)) return this.seenClientIds.get(key) as T;
    const value = make();
    this.seenClientIds.set(key, value);
    return value;
  }

  private effectivePolicy(userId: string): Policy {
    return this.userPolicies[userId] ?? this.orgPolicy;
  }

  private respond(
    session: Session,
    method: string,
    path: string,
    query: URLSearchParams,
    body: unknown,
  ): { status: number; body?: unknown; contentType?: string } {
    const ok = (value?: unknown) => ({ status: 200, body: value });
    const fail = (status: number, code: string, detail: Record<string, string> = {}) => ({
      status,
      body: errorBody(code, detail),
    });
    const input = (body ?? {}) as Record<string, unknown>;

    if (method === 'POST' && path === '/pair') {
      const code = String(input.code ?? '');
      const owner = this.pairCodes[code];
      if (!owner) return fail(400, 'invalid_request', { field: 'code' });
      delete this.pairCodes[code];
      const deviceInfo = (input.device ?? {}) as { name?: string; kind?: string };
      const device = this.addDevice(owner, this.nextId('d'), deviceInfo.name ?? '裝置', true);
      device.kind = deviceInfo.kind ?? 'mobile';
      session.user = owner;
      session.deviceId = device.id ?? null;
      return ok({ device, expires_at: later });
    }

    const me = this.user(session.user);
    if (!me || me.state === 'disabled') return fail(401, 'unauthorized');
    const userId = me.id ?? '';
    const manager = me.role === 'owner' || me.role === 'admin';
    const ownRoom = (id: string) => this.rooms.find((room) => room.id === id && room.owner_id === userId);
    const ownRun = (id: string) => this.runs.find((run) => run.id === id && run.owner_user_id === userId);
    let match: RegExpMatchArray | null;

    if (method === 'GET' && path === '/me') {
      const response: MeResponse = { user: me, policy: this.effectivePolicy(userId), min_client_version: 'm1' };
      return ok(response);
    }
    if (path === '/preview/bots' || path === '/group-rooms') {
      if (!this.previewEnabled) return fail(404, 'not_found');
      const ownBots = this.bots.filter((item) => item.owner_id === userId);
      if (path === '/preview/bots' && method === 'GET') {
        return ok({ items: ownBots });
      }
      if (path === '/preview/bots' && method === 'POST') {
        const name = String(input.name ?? '').trim();
        if (!name || name.includes('@')) return fail(400, 'invalid_bot');
        if (ownBots.some((bot) => bot.name.toLowerCase() === name.toLowerCase())) return fail(409, 'bot_name_taken');
        return ok(this.addPreviewBot(userId, name));
      }
      if (path === '/group-rooms' && method === 'POST') {
        const lead = ownBots.find((item) => input.lead_bot_id ? item.id === input.lead_bot_id : item.kind === 'main');
        const ids = [...new Set([lead?.id ?? '', ...(Array.isArray(input.bot_ids) ? input.bot_ids : [])])];
        if (!lead || ids.some((id) => !ownBots.some((bot) => bot.id === id))) return fail(404, 'not_found');
        if (!input.client_id || !String(input.title ?? '').trim()) return fail(400, 'invalid_request');
        const room = this.idempotent(`group:${userId}:${String(input.client_id)}`, () => {
          const result = this.addRoom(userId, this.nextId('group'), String(input.title));
          result.kind = 'group';
          result.lead_bot_id = lead.id;
          result.bot_name = lead.name;
          this.groupBots.set(result.id ?? '', ids);
          return result;
        });
        return ok(room);
      }
      return fail(404, 'not_found');
    }
    if (method === 'GET' && path === '/rooms') {
      return ok({ items: this.rooms.filter((room) => room.owner_id === userId).map((room) => {
        const last = room.id ? this.messages[room.id]?.at(-1) : undefined;
        const run = [...this.runs].reverse().find((item) =>
          item.room_id === room.id && ['queued', 'starting', 'running', 'waiting_approval', 'parked'].includes(item.state),
        );
        return {
          ...room,
          last_message: last ? { id: last.id, author_kind: last.author_kind, preview: Array.from(last.text).slice(0, 140).join(''), created_at: last.created_at } : null,
          active_run: run ? { id: run.id, status: run.state } : null,
        };
      }) });
    }
    if (method === 'POST' && path === '/rooms') {
      return ok(
        this.idempotent(String(input.client_id ?? ''), () => this.addRoom(userId, this.nextId('r'), String(input.title ?? ''))),
      );
    }
    if ((match = path.match(/^\/rooms\/([^/]+)\/messages$/))) {
      const room = ownRoom(decodeURIComponent(match[1]));
      if (!room?.id) return fail(404, 'not_found');
      const roomId = room.id;
      if (method === 'GET') {
        const before = Number(query.get('before') ?? 0);
        const limit = Math.min(Number(query.get('limit') ?? 50), 200);
        const eligible = this.messages[roomId].filter((item) => before === 0 || item.seq < before);
        return ok({ items: eligible.slice(-limit).map((item) => ({ ...item })) });
      }
      if (method === 'POST') {
        const message = this.idempotent(String(input.client_id ?? ''), () =>
          this.addMessage(roomId, 'user', String(input.text ?? ''), {
            client_id: String(input.client_id ?? ''),
            author_id: userId,
          }),
        );
        return ok({ id: message.id, seq: message.seq });
      }
    }
    if (method === 'GET' && path === '/runs') {
      const room = ownRoom(query.get('room_id') ?? '');
      if (!room) return fail(404, 'not_found');
      return ok({ items: this.runs.filter((run) => run.room_id === room.id).map((run) => ({ ...run })) });
    }
    if ((match = path.match(/^\/runs\/([^/]+)$/)) && method === 'GET') {
      const run = ownRun(decodeURIComponent(match[1]));
      return run ? ok({ ...run }) : fail(404, 'not_found');
    }
    if ((match = path.match(/^\/runs\/([^/]+)\/(cancel|resume)$/)) && method === 'POST') {
      const run = ownRun(decodeURIComponent(match[1]));
      if (!run) return fail(404, 'not_found');
      if (match[2] === 'cancel') {
        run.state = 'cancelled';
        run.resume_available = true;
        return ok({ ...run });
      }
      if (this.freshRequired.has(run.id ?? '') && input.allow_fresh_attempt !== true) {
        return fail(409, 'resume_confirmation_required');
      }
      return ok(
        this.idempotent(`resume:${String(input.client_id ?? '')}`, () => {
          run.state = 'queued';
          run.resume_available = false;
          run.current_attempt_id = this.nextId('at');
          return { ...run };
        }),
      );
    }
    if (method === 'GET' && path === '/team') {
      return ok({ items: this.users.filter((item) => item.state === 'active').map((item) => ({ id: item.id, display_name: item.display_name })) });
    }
    if (method === 'GET' && path === '/access-requests') {
      return ok({
        items: this.requests
          .filter((item) => item.requester_user_id === userId || item.owner_user_id === userId)
          .map((item) => {
            const view = structuredClone(item);
            if (item.owner_user_id === userId) delete view.source_run_id;
            return view;
          }),
      });
    }
    if (method === 'POST' && path === '/access-requests') {
      return ok(
        this.idempotent(String(input.client_id ?? ''), () => {
          const created: AccessRequest = {
            id: this.nextId('ar'),
            requester_user_id: userId,
            requester_name: me.display_name,
            owner_user_id: String(input.owner_user_id ?? ''),
            owner_name: this.user(String(input.owner_user_id ?? ''))?.display_name ?? '',
            description: String(input.description ?? ''),
            reason: String(input.reason ?? ''),
            source_run_id: input.source_run_id ? String(input.source_run_id) : undefined,
            state: 'pending',
            paths: (input.paths as string[]) ?? [],
            created_at: now,
            expires_at: later,
            delivery: null,
          };
          this.requests.push(created);
          return created;
        }),
      );
    }
    if ((match = path.match(/^\/access-requests\/([^/]+)\/(decide|cancel)$/)) && method === 'POST') {
      const item = this.requests.find((entry) => entry.id === decodeURIComponent(match![1]));
      if (!item) return fail(404, 'not_found');
      if (match[2] === 'cancel') {
        if (item.requester_user_id !== userId) return fail(404, 'not_found');
        item.state = 'cancelled';
        return ok(structuredClone(item));
      }
      if (item.owner_user_id !== userId) return fail(404, 'not_found');
      if (input.approve !== true) {
        item.state = 'denied';
        return ok(structuredClone(item));
      }
      const selection = (input.selection as string[]) ?? [];
      const deliveryId = this.nextId('dl');
      item.state = 'delivered';
      item.delivery_id = deliveryId;
      item.delivery = {
        id: deliveryId,
        request_id: item.id,
        from_user_id: item.owner_user_id,
        to_user_id: item.requester_user_id,
        files: selection.map((entry) => {
          const name = entry.split('/').pop() ?? entry;
          this.deliveryBytes[`${deliveryId}/${name}`] = `內容：${entry}`;
          return { name, sha256: 'a'.repeat(64), size: 12 };
        }),
        published_at: now,
      };
      return ok(structuredClone(item));
    }
    if ((match = path.match(/^\/deliveries\/([^/]+)$/)) && method === 'GET') {
      const deliveryId = decodeURIComponent(match[1]);
      const item = this.requests.find((entry) => entry.delivery?.id === deliveryId);
      if (!item || item.requester_user_id !== userId) return fail(404, 'not_found');
      const bytes = this.deliveryBytes[`${deliveryId}/${query.get('name') ?? ''}`];
      if (bytes === undefined) return fail(404, 'not_found');
      return { status: 200, body: bytes, contentType: 'application/octet-stream' };
    }
    if (method === 'GET' && path === '/credentials') {
      return ok({ items: this.credentials.filter((item) => item.user_id === userId) });
    }
    if (method === 'GET' && path === '/devices') {
      return ok({
        items: this.devices
          .filter((item) => item.user_id === userId && !item.revoked_at)
          .map((item) => ({ ...item, current: item.id === session.deviceId })),
      });
    }
    if (method === 'POST' && path === '/devices/pair-code') {
      const invite: Invite = { code: `PAIR-${this.nextId('')}`, expires_at: later };
      this.pairCodes[invite.code] = userId;
      return ok(invite);
    }
    if ((match = path.match(/^\/devices\/([^/]+)$/)) && method === 'DELETE') {
      const device = this.devices.find((item) => item.id === decodeURIComponent(match![1]) && item.user_id === userId);
      if (!device) return fail(404, 'not_found');
      device.revoked_at = now;
      if (device.id === session.deviceId) session.user = null;
      return { status: 204 };
    }
    if (path.startsWith('/admin/')) {
      if (!manager) return fail(403, 'forbidden');
      if (method === 'GET' && path === '/admin/users') return ok({ items: this.users.map((item) => ({ ...item })) });
      if (method === 'POST' && path === '/admin/users') {
        return ok(
          this.idempotent(String(input.client_id ?? ''), () => {
            const created = makeUser(this.nextId('u'), String(input.name), String(input.display_name ?? ''), String(input.role));
            this.users.push(created);
            return created;
          }),
        );
      }
      if ((match = path.match(/^\/admin\/users\/([^/]+)(\/invite)?$/))) {
        const target = this.user(decodeURIComponent(match[1]));
        if (!target) return fail(404, 'not_found');
        if (match[2] && method === 'POST') {
          const invite: Invite = { code: `INVITE-${target.name}`, expires_at: later };
          this.pairCodes[invite.code] = target.id ?? '';
          return ok(invite);
        }
        if (method === 'PATCH') {
          if (typeof input.role === 'string') target.role = input.role;
          if (input.state === 'disabled') {
            target.state = 'disabled';
            target.disabled_at = now;
          }
          return { status: 204 };
        }
      }
      if (path === '/admin/policies') {
        const scope = query.get('scope');
        const target = scope === 'user' ? (query.get('user_id') ?? '') : null;
        if (method === 'GET') return ok(target ? this.effectivePolicy(target) : this.orgPolicy);
        if (method === 'PUT') {
          const patch = input as unknown as PolicyPatch;
          const base = structuredClone(target ? this.effectivePolicy(target) : this.orgPolicy);
          const next: Policy = {
            allowed_sources: patch.allowed_sources ?? base.allowed_sources,
            allowed_models: patch.allowed_models ?? base.allowed_models,
            max_concurrent_runs: patch.max_concurrent_runs ?? base.max_concurrent_runs,
            run_limits: patch.run_limits ?? base.run_limits,
          };
          if (target) this.userPolicies[target] = next;
          else this.orgPolicy = next;
          return { status: 204 };
        }
      }
    }
    return fail(404, 'not_found');
  }
}

/** 標準兩人世界：A 是擁有者（admin 介面可用），B 是一般成員。 */
export function seedTeam(world: MockWorld): { alice: User; bob: User } {
  const alice = makeUser('u-a', 'alice', 'Alice', 'owner');
  const bob = makeUser('u-b', 'bob', 'Bob', 'member');
  world.users.push(alice, bob);
  world.addDevice('u-a', 'd-a', 'Alice 的 iPhone');
  world.addDevice('u-b', 'd-b', 'Bob 的筆電');
  return { alice, bob };
}

const streamInit = ({ autoReady }: { autoReady: boolean }) => {
  type Mode = 'open' | 'unauthorized';
  const encoder = new TextEncoder();
  let mode: Mode = 'open';
  let controller: ReadableStreamDefaultController<Uint8Array> | null = null;
  const backlog: string[] = [];
  const original = window.fetch.bind(window);
  const api = {
    opened: 0,
    push(line: unknown) {
      const text = `${JSON.stringify(line)}\n`;
      if (controller) controller.enqueue(encoder.encode(text));
      else backlog.push(text);
    },
    close() {
      try {
        controller?.close();
      } catch {
        // 已關閉的串流不用再處理。
      }
      controller = null;
    },
    setMode(next: Mode) {
      mode = next;
    },
  };
  (window as unknown as { __alcaStream: typeof api }).__alcaStream = api;
  window.fetch = (input: RequestInfo | URL, init?: RequestInit) => {
    const url = new URL(typeof input === 'string' || input instanceof URL ? String(input) : input.url, location.href);
    if (url.pathname !== '/api/v1/stream') return original(input, init);
    if (mode === 'unauthorized') {
      return Promise.resolve(
        new Response(JSON.stringify({ error: { code: 'unauthorized', message_key: 'errors.unauthorized', detail: {} } }), {
          status: 401,
          headers: { 'Content-Type': 'application/json' },
        }),
      );
    }
    const signal = init?.signal;
    const body = new ReadableStream<Uint8Array>({
      start(next) {
        controller = next;
        api.opened += 1;
        if (autoReady) next.enqueue(encoder.encode(`${JSON.stringify({ type: 'ready', resource: 'all', text: '', seq: 0 })}\n`));
        while (backlog.length) next.enqueue(encoder.encode(backlog.shift() as string));
        signal?.addEventListener('abort', () => {
          if (controller === next) controller = null;
          try {
            next.error(new DOMException('aborted', 'AbortError'));
          } catch {
            // 已關閉。
          }
        });
      },
    });
    return Promise.resolve(new Response(body, { status: 200, headers: { 'Content-Type': 'application/x-ndjson' } }));
  };
};

const distDir = fileURLToPath(new URL('../../dist/', import.meta.url));
const contentTypes: Record<string, string> = {
  '.html': 'text/html; charset=utf-8',
  '.js': 'text/javascript; charset=utf-8',
  '.css': 'text/css; charset=utf-8',
  '.json': 'application/json',
  '.webmanifest': 'application/manifest+json',
  '.svg': 'image/svg+xml',
  '.png': 'image/png',
  '.ico': 'image/x-icon',
  '.woff2': 'font/woff2',
};

async function readDist(pathname: string): Promise<{ body: Buffer; type: string } | null> {
  const relative = normalize(decodeURIComponent(pathname)).replace(/^([/\\]|\.\.)+/, '');
  const file = join(distDir, relative);
  if (!file.startsWith(distDir)) return null;
  try {
    if (!(await stat(file)).isFile()) return null;
  } catch {
    return null;
  }
  return { body: await readFile(file), type: contentTypes[extname(file)] ?? 'application/octet-stream' };
}

/**
 * 直接由 page.route 提供 `npm run build` 產生的 dist（同 vite preview 的 SPA 行為），
 * 不需要監聽本機埠；沒有對應檔案的路徑一律回 index.html。
 */
async function serveApp(page: Page): Promise<void> {
  await page.route(
    (url) => !url.pathname.startsWith('/api/'),
    async (route, request) => {
      const url = new URL(request.url());
      const asset = (url.pathname !== '/' && (await readDist(url.pathname))) || null;
      if (asset) {
        await route.fulfill({ status: 200, contentType: asset.type, body: asset.body });
        return;
      }
      if (extname(url.pathname) !== '') {
        await route.fulfill({ status: 404, body: '' });
        return;
      }
      const index = await readDist('index.html');
      if (!index) throw new Error('找不到 dist/index.html，請先執行 npm run build');
      await route.fulfill({ status: 200, contentType: index.type, body: index.body });
    },
  );
}

export interface Mounted {
  page: Page;
  session: Session;
  push: (line: Partial<StreamLine> & { type: string }) => Promise<void>;
  streamUnauthorized: () => Promise<void>;
}

/** 把一個頁面接到假世界；每個頁面有自己的登入身分，多個頁面可共用同一個世界。 */
export async function mount(
  page: Page,
  world: MockWorld,
  user: string | null,
  options: { autoReady?: boolean } = {},
): Promise<Mounted> {
  const session: Session = { user, deviceId: user ? (world.devices.find((item) => item.user_id === user)?.id ?? null) : null };
  if (session.deviceId) {
    const deviceId = session.deviceId;
    world.devices.forEach((item) => {
      if (item.id === deviceId) item.current = true;
    });
  }
  await page.addInitScript(streamInit, { autoReady: options.autoReady ?? true });
  await serveApp(page);
  await page.route(
    (url) => url.pathname.startsWith('/api/v1/') && url.pathname !== '/api/v1/stream',
    (route, request) => world.handle(session, route, request),
  );
  return {
    page,
    session,
    push: async (line) => {
      await page.evaluate((value) => {
        (window as unknown as { __alcaStream: { push: (item: unknown) => void } }).__alcaStream.push({
          resource: '',
          text: '',
          seq: 0,
          ...value,
        });
      }, line);
    },
    streamUnauthorized: async () => {
      await page.evaluate(() => {
        const api = (window as unknown as { __alcaStream: { setMode: (mode: string) => void; close: () => void } })
          .__alcaStream;
        api.setMode('unauthorized');
        api.close();
      });
    },
  };
}

/**
 * 給第二位成員開一個獨立頁面。一般模式用新的 browser context（跟真實兩台裝置一樣不共用狀態）；
 * ALCA_PW_SINGLE_PROCESS=1 的單一程序 Chromium 只能有一個 context，改在同一個 context 開新頁。
 * 產品不在用戶端儲存身分，假後端的登入身分綁在各自的頁面上，所以兩種做法看到的權限一致。
 */
export async function secondPage(browser: Browser, page: Page, testInfo: TestInfo): Promise<Page> {
  if (process.env.ALCA_PW_SINGLE_PROCESS === '1') return page.context().newPage();
  const use = testInfo.project.use;
  const context = await browser.newContext({
    baseURL: use.baseURL,
    viewport: use.viewport,
    deviceScaleFactor: use.deviceScaleFactor,
    isMobile: use.isMobile,
    hasTouch: use.hasTouch,
    locale: use.locale,
    timezoneId: use.timezoneId,
    serviceWorkers: use.serviceWorkers,
    acceptDownloads: true,
  });
  return context.newPage();
}

/** 等待串流連上並完成第一次快照。 */
export async function waitLive(page: Page): Promise<void> {
  await expect
    .poll(() => page.evaluate(() => (window as unknown as { __alcaStream?: { opened: number } }).__alcaStream?.opened ?? 0))
    .toBeGreaterThan(0);
}

/** 頁面不可出現水平捲動。 */
export async function expectNoHorizontalOverflow(page: Page): Promise<void> {
  const size = await page.evaluate(() => ({
    scroll: document.documentElement.scrollWidth,
    inner: window.innerWidth,
  }));
  expect(size.scroll, '頁面寬度超出視窗會造成水平捲動').toBeLessThanOrEqual(size.inner);
}

/** 可見的互動元件觸控區至少 44×44（CSS px）。 */
export async function expectTouchTargets(page: Page, scope = 'body', allow: string[] = []): Promise<void> {
  const small = await page.evaluate((selector) => {
    const root = document.querySelector(selector);
    if (!root) return [];
    const found: string[] = [];
    root.querySelectorAll<HTMLElement>('button, a[href], [role="tab"], select, input[type="checkbox"], textarea').forEach(
      (element) => {
        const style = getComputedStyle(element);
        if (style.display === 'none' || style.visibility === 'hidden') return;
        const box = element.getBoundingClientRect();
        if (box.width === 0 && box.height === 0) return;
        if (element.closest('[aria-hidden="true"]')) return;
        const base =
          element instanceof HTMLInputElement && element.type === 'checkbox'
            ? (element.closest('label') ?? element).getBoundingClientRect()
            : box;
        // 用 ::after 絕對定位擴大的點擊區也算進觸控區（inset 為負值時往外擴）。
        const after = getComputedStyle(element, '::after');
        const grow = (value: string) => (after.content !== 'none' && after.position === 'absolute' ? Math.max(0, -parseFloat(value) || 0) : 0);
        const width = base.width + grow(after.left) + grow(after.right);
        const height = base.height + grow(after.top) + grow(after.bottom);
        if (width < 44 || height < 44) {
          const name = element.getAttribute('aria-label') ?? element.textContent?.trim() ?? element.tagName;
          found.push(`${name} ${Math.round(width)}x${Math.round(height)}`);
        }
      },
    );
    return found;
  }, scope);
  const unexpected = small.filter((item) => !allow.some((name) => item.startsWith(`${name} `)));
  expect(unexpected, '觸控區小於 44px 的元件').toEqual([]);
}
