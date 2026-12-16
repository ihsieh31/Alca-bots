import { signal } from '@preact/signals';
import type { ComponentChildren } from 'preact';
import { useEffect, useRef } from 'preact/hooks';
import { session } from '../sync/store';
import { Button } from './Button';
import { haptic } from './haptics';

export interface ConfirmOptions {
  title: string;
  detail?: ComponentChildren;
  confirmLabel?: string;
  cancelLabel?: string;
  danger?: boolean;
}

interface ConfirmEntry extends ConfirmOptions {
  id: number;
  resolve: (value: boolean) => void;
}

const queue = signal<ConfirmEntry[]>([]);
let nextId = 1;

export function confirm(options: ConfirmOptions): Promise<boolean> {
  return new Promise<boolean>((resolve) => {
    queue.value = [...queue.peek(), { ...options, id: nextId++, resolve }];
  });
}

function settle(entry: ConfirmEntry, value: boolean): void {
  queue.value = queue.peek().filter((item) => item.id !== entry.id);
  entry.resolve(value);
}

export function dismissAllConfirms(): void {
  const pending = queue.peek();
  queue.value = [];
  for (const entry of pending) entry.resolve(false);
}

export function ConfirmHost() {
  const entry = queue.value[0];
  const signedOut = session.value === 'signed_out';
  useEffect(() => {
    if (signedOut) dismissAllConfirms();
  }, [signedOut]);
  if (!entry) return null;
  return <ConfirmDialog key={entry.id} entry={entry} />;
}

function ConfirmDialog({ entry }: { entry: ConfirmEntry }) {
  const dialogRef = useRef<HTMLDivElement>(null);
  const titleId = `confirm-title-${entry.id}`;
  const detailId = `confirm-detail-${entry.id}`;

  useEffect(() => {
    const previous = document.activeElement as HTMLElement | null;
    const dialog = dialogRef.current;
    const target = dialog?.querySelector<HTMLButtonElement>(entry.danger ? '[data-confirm-cancel]' : '[data-confirm-ok]');
    target?.focus();
    if (entry.danger) haptic('longpress');
    function onKey(event: KeyboardEvent) {
      if (event.key === 'Escape') {
        event.preventDefault();
        settle(entry, false);
        return;
      }
      if (event.key !== 'Tab' || !dialog) return;
      const focusable = Array.from(dialog.querySelectorAll<HTMLElement>('button:not([disabled])'));
      if (focusable.length === 0) return;
      const first = focusable[0];
      const last = focusable[focusable.length - 1];
      if (event.shiftKey && document.activeElement === first) {
        event.preventDefault();
        last.focus();
      } else if (!event.shiftKey && document.activeElement === last) {
        event.preventDefault();
        first.focus();
      }
    }
    document.addEventListener('keydown', onKey);
    return () => {
      document.removeEventListener('keydown', onKey);
      if (previous && document.contains(previous)) previous.focus();
    };
  }, [entry]);

  return (
    <div class="confirm-layer">
      <div class="sheet-backdrop" aria-hidden="true" onClick={() => settle(entry, false)} />
      <div
        ref={dialogRef}
        class="sheet confirm-sheet"
        role="alertdialog"
        aria-modal="true"
        aria-labelledby={titleId}
        aria-describedby={entry.detail ? detailId : undefined}
      >
        <h2 class="sheet-title" id={titleId}>
          {entry.title}
        </h2>
        {entry.detail ? (
          <div class="sheet-detail" id={detailId}>
            {entry.detail}
          </div>
        ) : null}
        <div class="sheet-actions">
          <Button
            data-confirm-ok
            variant={entry.danger ? 'danger' : 'primary'}
            block
            haptic={entry.danger ? false : 'tap'}
            onPress={() => settle(entry, true)}
          >
            {entry.confirmLabel ?? '確定'}
          </Button>
          <Button data-confirm-cancel variant="secondary" block onPress={() => settle(entry, false)}>
            {entry.cancelLabel ?? '取消'}
          </Button>
        </div>
      </div>
    </div>
  );
}

let sheetCounter = 0;

export interface SheetProps {
  title: string;
  detail?: ComponentChildren;
  onClose: () => void;
  children?: ComponentChildren;
}

export function Sheet({ title, detail, onClose, children }: SheetProps) {
  const ref = useRef<HTMLDivElement>(null);
  const idRef = useRef(`sheet-${++sheetCounter}`);
  const closeRef = useRef(onClose);
  closeRef.current = onClose;

  useEffect(() => {
    const previous = document.activeElement as HTMLElement | null;
    const first = ref.current?.querySelector<HTMLElement>('input, textarea, select, button');
    first?.focus();
    function onKey(event: KeyboardEvent) {
      if (event.key === 'Escape' && queue.peek().length === 0) {
        event.preventDefault();
        closeRef.current();
      }
    }
    document.addEventListener('keydown', onKey);
    return () => {
      document.removeEventListener('keydown', onKey);
      if (previous && document.contains(previous)) previous.focus();
    };
  }, []);

  return (
    <div class="confirm-layer">
      <div class="sheet-backdrop" aria-hidden="true" onClick={() => closeRef.current()} />
      <div ref={ref} class="sheet form-sheet" role="dialog" aria-modal="true" aria-labelledby={idRef.current}>
        <h2 class="sheet-title" id={idRef.current}>
          {title}
        </h2>
        {detail ? <div class="sheet-detail">{detail}</div> : null}
        {children}
      </div>
    </div>
  );
}
