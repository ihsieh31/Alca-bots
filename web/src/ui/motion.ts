import { useEffect, useRef, useState } from 'preact/hooks';

export function prefersReducedMotion(): boolean {
  return Boolean(globalThis.matchMedia?.('(prefers-reduced-motion: reduce)').matches);
}

// 串流文字一次到一大段時，用 rAF 逐幀追上，讓字平順出現而不是整段跳出。
// 落後越多前進越快（每幀約補 1/8 差距），不會越拖越久；新內容不是舊內容的延續時直接換掉。
export function useSmoothText(target: string): string {
  const [shown, setShown] = useState(target);
  const shownRef = useRef(target);
  const frame = useRef(0);

  useEffect(() => {
    cancelAnimationFrame(frame.current);
    const current = shownRef.current;
    if (target === current) return;
    if (!target.startsWith(current) || prefersReducedMotion() || typeof requestAnimationFrame !== 'function') {
      shownRef.current = target;
      setShown(target);
      return;
    }
    const step = () => {
      const now = shownRef.current;
      const backlog = target.length - now.length;
      if (backlog <= 0) return;
      const next = target.slice(0, now.length + Math.max(1, Math.ceil(backlog / 8)));
      shownRef.current = next;
      setShown(next);
      if (next.length < target.length) frame.current = requestAnimationFrame(step);
    };
    frame.current = requestAnimationFrame(step);
    return () => cancelAnimationFrame(frame.current);
  }, [target]);

  return shown;
}
