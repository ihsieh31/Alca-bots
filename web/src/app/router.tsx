import { computed, signal } from '@preact/signals';
import type { AnchorHTMLAttributes, ComponentChildren, ComponentType, JSX } from 'preact';
import { useEffect, useState } from 'preact/hooks';
import { connection, isAdmin, pendingRequestCount, rooms, session, syncErrorText } from '../sync/store';
import { refreshAll } from '../sync/client';
import { Button } from '../ui/Button';
import { haptic } from '../ui/haptics';
import { ConfirmHost } from '../ui/Confirm';
import { ConnectionBanner, EmptyState, Skeleton } from '../ui/Status';

export type RouteParams = Record<string, string>;
export type PageComponent = ComponentType<{ params: RouteParams }>;
export type TabKey = 'chat' | 'inbox' | 'files' | 'me';

export interface RouteDef {
  name: string;
  pattern: string;
  title: string;
  tab?: TabKey;
  parent?: string;
  admin?: boolean;
  public?: boolean;
  chrome?: 'full' | 'detail' | 'bare';
  load: () => Promise<{ default: PageComponent }>;
}

export const routes: RouteDef[] = [
  { name: 'chat', pattern: '/', title: '對話', tab: 'chat', load: () => import('../features/chat/Page') },
  {
    name: 'room',
    pattern: '/rooms/:id',
    title: '對話',
    tab: 'chat',
    parent: '/',
    chrome: 'detail',
    load: () => import('../features/chat/Page'),
  },
  { name: 'inbox', pattern: '/inbox', title: '收件匣', tab: 'inbox', load: () => import('../features/inbox/Page') },
  { name: 'files', pattern: '/files', title: '檔案', tab: 'files', load: () => import('../features/files/Page') },
  { name: 'me', pattern: '/me', title: '我', tab: 'me', load: () => import('../features/me/Page') },
  {
    name: 'admin',
    pattern: '/admin',
    title: '管理',
    tab: 'me',
    parent: '/me',
    admin: true,
    chrome: 'detail',
    load: () => import('../features/admin/Page'),
  },
  { name: 'pair', pattern: '/pair', title: '配對裝置', public: true, chrome: 'bare', load: () => import('../features/pair/Page') },
];

export interface Location {
  path: string;
  route: RouteDef | null;
  params: RouteParams;
  index: number;
  direction: 'forward' | 'back' | 'none';
}

function matchPattern(pattern: string, path: string): RouteParams | null {
  const patternParts = pattern.split('/').filter(Boolean);
  const pathParts = path.split('/').filter(Boolean);
  if (patternParts.length !== pathParts.length) return null;
  const params: RouteParams = {};
  for (let position = 0; position < patternParts.length; position += 1) {
    const part = patternParts[position];
    const value = pathParts[position];
    if (part.startsWith(':')) {
      try {
        params[part.slice(1)] = decodeURIComponent(value);
      } catch {
        return null;
      }
    } else if (part !== value) {
      return null;
    }
  }
  return params;
}

export function resolve(path: string): { route: RouteDef | null; params: RouteParams } {
  const clean = path.split(/[?#]/)[0] || '/';
  for (const route of routes) {
    const params = matchPattern(route.pattern, clean);
    if (params) return { route, params };
  }
  return { route: null, params: {} };
}

interface HistoryState {
  alcaIndex: number;
}

function currentIndex(): number {
  const state = history.state as HistoryState | null;
  return typeof state?.alcaIndex === 'number' ? state.alcaIndex : 0;
}

function readLocation(direction: Location['direction']): Location {
  const path = window.location.pathname + window.location.search;
  const { route, params } = resolve(window.location.pathname);
  return { path, route, params, index: currentIndex(), direction };
}

if (typeof history !== 'undefined' && typeof (history.state as HistoryState | null)?.alcaIndex !== 'number') {
  history.replaceState({ ...(history.state ?? {}), alcaIndex: 0 }, '');
}

export const location = signal<Location>(readLocation('none'));
export const currentRoute = computed(() => location.value.route);

window.addEventListener('popstate', () => {
  const previous = location.peek().index;
  const next = currentIndex();
  location.value = readLocation(next < previous ? 'back' : next > previous ? 'forward' : 'none');
});

export function navigate(path: string, options: { replace?: boolean } = {}): void {
  const target = path.startsWith('/') ? path : `/${path}`;
  const current = location.peek();
  if (target === current.path && !options.replace) return;
  if (options.replace) {
    history.replaceState({ alcaIndex: current.index }, '', target);
    location.value = { ...readLocation('none'), index: current.index };
  } else {
    history.pushState({ alcaIndex: current.index + 1 }, '', target);
    location.value = readLocation('forward');
  }
  window.scrollTo(0, 0);
}

export function back(fallback?: string): void {
  if (location.peek().index > 0) {
    history.back();
    return;
  }
  const parent = fallback ?? location.peek().route?.parent ?? '/';
  history.replaceState({ alcaIndex: 0 }, '', parent);
  location.value = readLocation('back');
}

export interface LinkProps {
  href: string;
  class?: string;
  title?: string;
  'aria-label'?: string;
  'aria-current'?: AnchorHTMLAttributes<HTMLAnchorElement>['aria-current'];
  replace?: boolean;
  onNavigate?: () => void;
  children?: ComponentChildren;
}

export function Link({ href, replace, onNavigate, children, ...rest }: LinkProps) {
  function onClick(event: MouseEvent) {
    if (event.defaultPrevented || event.button !== 0 || event.metaKey || event.ctrlKey || event.shiftKey || event.altKey) {
      return;
    }
    event.preventDefault();
    onNavigate?.();
    navigate(href, { replace });
  }
  return (
    <a {...rest} href={href} onClick={onClick}>
      {children}
    </a>
  );
}

const loadedPages = new Map<string, PageComponent>();

function RouteView({ current }: { current: Location }) {
  const route = current.route;
  const [, setTick] = useState(0);
  const [failed, setFailed] = useState(false);
  const Page = route ? loadedPages.get(route.name) : undefined;

  useEffect(() => {
    if (!route || loadedPages.has(route.name)) return;
    let alive = true;
    setFailed(false);
    route
      .load()
      .then((module) => {
        loadedPages.set(route.name, module.default);
        if (alive) setTick((value) => value + 1);
      })
      .catch(() => {
        if (alive) setFailed(true);
      });
    return () => {
      alive = false;
    };
  }, [route]);

  if (!route) {
    return (
      <EmptyState
        icon={<IconCompass />}
        title="找不到這個頁面"
        detail="網址可能打錯了，或頁面已經移除。"
        action={
          <Link class="btn btn-primary btn-md" href="/">
            <span class="btn-label">回到對話</span>
          </Link>
        }
      />
    );
  }
  if (route.admin && !isAdmin.value) {
    return <EmptyState icon={<IconLock />} title="沒有權限" detail="只有擁有者與管理員可以開啟這個頁面。" />;
  }
  if (failed) {
    return <EmptyState icon={<IconCompass />} title="頁面載入失敗" detail="請確認網路連線後重新整理。" />;
  }
  if (!Page) {
    return (
      <div class="page-loading">
        <Skeleton avatar lines={2} />
        <Skeleton avatar lines={3} />
      </div>
    );
  }
  return <Page params={current.params} />;
}

interface TabDef {
  key: TabKey;
  href: string;
  label: string;
  icon: () => JSX.Element;
}

const tabs: TabDef[] = [
  { key: 'chat', href: '/', label: '對話', icon: IconChat },
  { key: 'inbox', href: '/inbox', label: '收件匣', icon: IconInbox },
  { key: 'files', href: '/files', label: '檔案', icon: IconFolder },
  { key: 'me', href: '/me', label: '我', icon: IconPerson },
];

function TabBadge({ count }: { count: number }) {
  if (count <= 0) return null;
  return (
    <span class="tab-badge" aria-label={`${count} 個待處理`}>
      {count > 99 ? '99+' : count}
    </span>
  );
}

function selectTab(tab: TabDef, activeTab: TabKey | undefined) {
  return (event: MouseEvent) => {
    if (event.metaKey || event.ctrlKey || event.shiftKey || event.altKey || event.button !== 0) return;
    event.preventDefault();
    if (tab.key !== activeTab) haptic('toggle');
    if (location.peek().path === tab.href) {
      window.scrollTo({ top: 0, behavior: 'smooth' });
      return;
    }
    navigate(tab.href, { replace: activeTab !== undefined && tab.key !== activeTab && location.peek().index > 0 });
  };
}

function TabBar({ activeTab }: { activeTab?: TabKey }) {
  const count = pendingRequestCount.value;
  return (
    <nav class="tabbar" aria-label="主要導覽">
      {tabs.map((tab) => {
        const active = tab.key === activeTab;
        const Icon = tab.icon;
        return (
          <a
            key={tab.key}
            href={tab.href}
            class={`tab ${active ? 'is-active' : ''}`}
            aria-current={active ? 'page' : undefined}
            onClick={selectTab(tab, activeTab)}
          >
            <span class="tab-icon">
              <Icon />
              {tab.key === 'inbox' ? <TabBadge count={count} /> : null}
            </span>
            <span class="tab-label">{tab.label}</span>
          </a>
        );
      })}
    </nav>
  );
}

function Sidebar({ current }: { current: Location }) {
  const activeTab = current.route?.tab;
  const count = pendingRequestCount.value;
  const roomList = rooms.value;
  return (
    <aside class="sidebar" aria-label="側欄">
      <div class="sidebar-brand">Alca</div>
      <nav class="sidebar-nav" aria-label="主要導覽">
        {tabs.map((tab) => {
          const Icon = tab.icon;
          const active = tab.key === activeTab && current.route?.name !== 'admin';
          return (
            <a
              key={tab.key}
              href={tab.href}
              class={`side-item ${active ? 'is-active' : ''}`}
              aria-current={active ? 'page' : undefined}
              onClick={selectTab(tab, activeTab)}
            >
              <Icon />
              <span>{tab.label}</span>
              {tab.key === 'inbox' && count > 0 ? <span class="side-count">{count > 99 ? '99+' : count}</span> : null}
            </a>
          );
        })}
        {isAdmin.value ? (
          <Link
            href="/admin"
            class={`side-item ${current.route?.name === 'admin' ? 'is-active' : ''}`}
            aria-current={current.route?.name === 'admin' ? 'page' : undefined}
          >
            <IconShield />
            <span>管理</span>
          </Link>
        ) : null}
      </nav>
      {roomList.length > 0 ? (
        <div class="sidebar-section">
          <h2 class="sidebar-heading">房間</h2>
          <ul class="sidebar-rooms">
            {roomList.map((room) => {
              const href = `/rooms/${encodeURIComponent(room.id ?? '')}`;
              const active = current.route?.name === 'room' && current.params.id === room.id;
              return (
                <li key={room.id}>
                  <Link href={href} class={`side-room ${active ? 'is-active' : ''}`} aria-current={active ? 'page' : undefined}>
                    <span class="side-room-avatar" aria-hidden="true">
                      {(room.title || '對').slice(0, 1)}
                    </span>
                    <span class="side-room-title">{room.title || '未命名對話'}</span>
                  </Link>
                </li>
              );
            })}
          </ul>
        </div>
      ) : null}
    </aside>
  );
}

function topbarTitle(current: Location): string {
  const route = current.route;
  if (route?.name === 'room') {
    const room = rooms.value.find((item) => item.id === current.params.id);
    return room?.title || route.title;
  }
  return route?.title ?? 'Alca';
}

function TopBar({ current }: { current: Location }) {
  const route = current.route;
  const isDetail = route?.chrome === 'detail' || Boolean(route?.parent);
  return (
    <header class={`topbar ${isDetail ? 'is-detail' : ''}`}>
      {isDetail ? (
        <button type="button" class="topbar-back" aria-label="返回" onClick={() => back(route?.parent)}>
          <IconChevronLeft />
        </button>
      ) : null}
      <h1 class="topbar-title">{topbarTitle(current)}</h1>
    </header>
  );
}

export function useSessionRedirect(): void {
  const state = session.value;
  const current = location.value;
  useEffect(() => {
    if (state === 'signed_out' && current.route?.name !== 'pair') navigate('/pair', { replace: true });
    if (state === 'signed_in' && current.route?.name === 'pair') navigate('/', { replace: true });
  }, [state, current.route]);
}

export function AppShell() {
  useSessionRedirect();
  const current = location.value;
  const route = current.route;
  const chrome = route?.chrome ?? 'full';
  const state = session.value;

  if (state === 'unknown' && !route?.public) {
    if (syncErrorText.value) {
      return (
        <main class="bare-main">
          <EmptyState
            icon={<IconCompass />}
            title="連不到伺服器"
            detail={syncErrorText.value}
            action={
              <Button variant="primary" onPress={() => refreshAll()} busyLabel="重新連線中">
                重新連線
              </Button>
            }
          />
        </main>
      );
    }
    return (
      <div class="boot" aria-busy="true">
        <div class="boot-mark" aria-hidden="true">
          A
        </div>
        <p class="boot-text">正在連線…</p>
      </div>
    );
  }

  if (chrome === 'bare' || state === 'signed_out') {
    return (
      <main class="bare-main">
        <div key={current.path} class={`page page-${current.direction}`}>
          <RouteView current={current} />
        </div>
        <ConfirmHost />
      </main>
    );
  }

  return (
    <div class={`shell chrome-${chrome}`}>
      <Sidebar current={current} />
      <div class="shell-main">
        <ConnectionBanner state={connection.value} />
        <TopBar current={current} />
        {syncErrorText.value ? (
          <div class="sync-error" role="status">
            {syncErrorText.value}
          </div>
        ) : null}
        <main class="content" id="main">
          <div key={current.path} class={`page page-${current.direction}`}>
            <RouteView current={current} />
          </div>
        </main>
        {chrome === 'full' ? <TabBar activeTab={route?.tab} /> : null}
      </div>
      <ConfirmHost />
    </div>
  );
}

function Svg({ children }: { children: ComponentChildren }) {
  return (
    <svg
      class="icon"
      viewBox="0 0 24 24"
      width="24"
      height="24"
      fill="none"
      stroke="currentColor"
      stroke-width="1.8"
      stroke-linecap="round"
      stroke-linejoin="round"
      aria-hidden="true"
    >
      {children}
    </svg>
  );
}

export function IconChat() {
  return (
    <Svg>
      <path d="M5 18.5V6.8A2.8 2.8 0 0 1 7.8 4h8.4A2.8 2.8 0 0 1 19 6.8v6.4a2.8 2.8 0 0 1-2.8 2.8H9.2L5 18.5Z" />
    </Svg>
  );
}

export function IconInbox() {
  return (
    <Svg>
      <path d="M4 13.5 6.2 6A2 2 0 0 1 8.1 4.6h7.8a2 2 0 0 1 1.9 1.4L20 13.5V18a2 2 0 0 1-2 2H6a2 2 0 0 1-2-2v-4.5Z" />
      <path d="M4 13.5h4.5l1.2 2h4.6l1.2-2H20" />
    </Svg>
  );
}

export function IconFolder() {
  return (
    <Svg>
      <path d="M4 7.5A2.5 2.5 0 0 1 6.5 5h3.2l2 2.2h5.8A2.5 2.5 0 0 1 20 9.7v7.8a2.5 2.5 0 0 1-2.5 2.5h-11A2.5 2.5 0 0 1 4 17.5v-10Z" />
    </Svg>
  );
}

export function IconPerson() {
  return (
    <Svg>
      <circle cx="12" cy="8.5" r="3.5" />
      <path d="M5 19.5c1.2-3.2 3.8-4.8 7-4.8s5.8 1.6 7 4.8" />
    </Svg>
  );
}

export function IconShield() {
  return (
    <Svg>
      <path d="M12 3.8 18.5 6v5.4c0 4-2.7 7.3-6.5 8.8-3.8-1.5-6.5-4.8-6.5-8.8V6L12 3.8Z" />
    </Svg>
  );
}

export function IconChevronLeft() {
  return (
    <Svg>
      <path d="M14.5 5.5 8 12l6.5 6.5" />
    </Svg>
  );
}

export function IconLock() {
  return (
    <Svg>
      <rect x="5" y="10.5" width="14" height="9.5" rx="2.4" />
      <path d="M8.5 10.5V8a3.5 3.5 0 0 1 7 0v2.5" />
    </Svg>
  );
}

export function IconCompass() {
  return (
    <Svg>
      <circle cx="12" cy="12" r="8" />
      <path d="m14.8 9.2-1.7 3.9-3.9 1.7 1.7-3.9 3.9-1.7Z" />
    </Svg>
  );
}

export function IconSpark() {
  return (
    <Svg>
      <path d="M12 4v4M12 16v4M4 12h4M16 12h4M6.6 6.6l2.3 2.3M15.1 15.1l2.3 2.3M17.4 6.6l-2.3 2.3M8.9 15.1l-2.3 2.3" />
    </Svg>
  );
}
