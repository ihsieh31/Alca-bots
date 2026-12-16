import type { ComponentChildren } from 'preact';
import { useCallback, useEffect, useLayoutEffect, useRef, useState } from 'preact/hooks';
import type { RunState } from '../protocol/types';
import { Button } from './Button';

export function Spinner({ label = '載入中' }: { label?: string }) {
  return (
    <span class="spinner" role="status" aria-label={label}>
      <span class="spinner-ring" aria-hidden="true" />
    </span>
  );
}

export function Skeleton({ lines = 3, avatar = false }: { lines?: number; avatar?: boolean }) {
  return (
    <div class="skeleton" aria-hidden="true">
      {avatar ? <span class="skeleton-avatar" /> : null}
      <div class="skeleton-lines">
        {Array.from({ length: lines }, (_slot, index) => (
          <span key={index} class="skeleton-line" style={{ width: `${92 - index * 17}%` }} />
        ))}
      </div>
    </div>
  );
}

export interface EmptyStateProps {
  icon?: ComponentChildren;
  art?: ComponentChildren;
  title: string;
  detail?: ComponentChildren;
  action?: ComponentChildren;
}

export function EmptyState({ icon, art, title, detail, action }: EmptyStateProps) {
  return (
    <div class="empty-state">
      {art ? (
        <div class="empty-art-wrap" aria-hidden="true">
          {art}
        </div>
      ) : icon ? (
        <div class="empty-icon" aria-hidden="true">
          {icon}
        </div>
      ) : null}
      <h2 class="empty-title">{title}</h2>
      {detail ? <p class="empty-detail">{detail}</p> : null}
      {action ? <div class="empty-action">{action}</div> : null}
    </div>
  );
}

export function ErrorState({ text, onRetry }: { text: string; onRetry?: () => void | Promise<unknown> }) {
  return (
    <div class="error-state" role="alert">
      <p>{text}</p>
      {onRetry ? (
        <Button variant="secondary" size="sm" onPress={onRetry} busyLabel="重試中">
          重試
        </Button>
      ) : null}
    </div>
  );
}

export function InlineError({ id, text }: { id?: string; text?: string | null }) {
  if (!text) return null;
  return (
    <p id={id} class="field-error" role="alert">
      {text}
    </p>
  );
}

export type BannerConnection = 'idle' | 'connecting' | 'live' | 'reconnecting' | 'offline' | 'stopped';

const connectionTexts: Partial<Record<BannerConnection, string>> = {
  connecting: '連線中…',
  reconnecting: '連線中斷，正在重新連線…',
  offline: '目前離線，恢復網路後會自動同步',
};

export function ConnectionBanner({ state }: { state: BannerConnection }) {
  const text = connectionTexts[state];
  return (
    <div class={`connection-banner ${text ? 'is-visible' : ''} is-${state}`} role="status" aria-live="polite">
      {text ? (
        <>
          {state === 'offline' ? null : <span class="banner-dot" aria-hidden="true" />}
          <span>{text}</span>
        </>
      ) : null}
    </div>
  );
}

const runStateLabels: Record<RunState, string> = {
  queued: '排隊中',
  starting: '啟動中',
  running: '執行中',
  waiting_approval: '等待核准',
  parked: '暫停中',
  completed: '已完成',
  failed: '失敗',
  cancelled: '已取消',
  interrupted: '已中斷',
};

const runStateTones: Record<RunState, string> = {
  queued: 'neutral',
  starting: 'active',
  running: 'active',
  waiting_approval: 'warning',
  parked: 'warning',
  completed: 'success',
  failed: 'danger',
  cancelled: 'neutral',
  interrupted: 'danger',
};

export function runStateLabel(state: RunState): string {
  return runStateLabels[state] ?? state;
}

export function RunStateBadge({ state }: { state: RunState }) {
  const tone = runStateTones[state] ?? 'neutral';
  return (
    <span class={`badge badge-${tone}`}>
      {tone === 'active' ? <span class="badge-pulse" aria-hidden="true" /> : null}
      {runStateLabel(state)}
    </span>
  );
}

// 對話捲動：使用者在底部時，新內容（含串流長高）自動貼底；往上捲之後不搶回，改顯示「跳到最新」。
// 用 callback ref，房間晚一步載入、捲動容器才掛上時也能綁定。
export function useStickToBottom<T extends HTMLElement>(dependency: unknown, threshold = 72) {
  const [element, setElement] = useState<T | null>(null);
  const pinned = useRef(true);
  const [atBottom, setAtBottom] = useState(true);
  const ref = useCallback((node: T | null) => setElement(node), []);

  useEffect(() => {
    if (!element) return;
    const onScroll = () => {
      const distance = element.scrollHeight - element.scrollTop - element.clientHeight;
      const next = distance <= threshold;
      pinned.current = next;
      setAtBottom(next);
    };
    element.addEventListener('scroll', onScroll, { passive: true });
    element.scrollTop = element.scrollHeight;
    let observer: ResizeObserver | null = null;
    let mutations: MutationObserver | null = null;
    if (typeof ResizeObserver === 'function') {
      const sizes = new ResizeObserver(() => {
        if (pinned.current) element.scrollTop = element.scrollHeight;
      });
      observer = sizes;
      const observeChildren = () => {
        sizes.disconnect();
        sizes.observe(element);
        for (const child of Array.from(element.children)) sizes.observe(child);
      };
      observeChildren();
      // 空狀態換成時間軸這類子節點替換時，重新觀察新的子節點，串流長高才會繼續貼底。
      if (typeof MutationObserver === 'function') {
        mutations = new MutationObserver(observeChildren);
        mutations.observe(element, { childList: true });
      }
    }
    return () => {
      element.removeEventListener('scroll', onScroll);
      observer?.disconnect();
      mutations?.disconnect();
    };
  }, [element, threshold]);

  useLayoutEffect(() => {
    if (!element) return;
    if (pinned.current) element.scrollTop = element.scrollHeight;
  }, [element, dependency]);

  const scrollToBottom = useCallback(
    (smooth = true) => {
      if (!element) return;
      pinned.current = true;
      setAtBottom(true);
      const reduce = globalThis.matchMedia?.('(prefers-reduced-motion: reduce)').matches;
      element.scrollTo({ top: element.scrollHeight, behavior: smooth && !reduce ? 'smooth' : 'auto' });
    },
    [element],
  );

  return { ref, atBottom, scrollToBottom };
}
