import type { ButtonHTMLAttributes, ComponentChildren } from 'preact';
import { useRef, useState } from 'preact/hooks';
import { haptic, type HapticKind } from './haptics';

export type ButtonVariant = 'primary' | 'secondary' | 'ghost' | 'danger';
export type ButtonSize = 'md' | 'sm' | 'icon';

type NativeProps = Omit<ButtonHTMLAttributes<HTMLButtonElement>, 'onClick' | 'size' | 'loading'>;

export interface ButtonProps extends NativeProps {
  variant?: ButtonVariant;
  size?: ButtonSize;
  busy?: boolean;
  busyLabel?: string;
  block?: boolean;
  haptic?: HapticKind | false;
  onPress?: (event: MouseEvent) => void | Promise<unknown>;
  children?: ComponentChildren;
}

export function Button({
  variant = 'secondary',
  size = 'md',
  busy = false,
  busyLabel,
  block = false,
  haptic: hapticKind = false,
  onPress,
  disabled,
  type = 'button',
  class: extraClass,
  className,
  children,
  ...rest
}: ButtonProps) {
  const [pending, setPending] = useState(false);
  const inFlight = useRef(false);
  const working = busy || pending;
  const isDisabled = Boolean(disabled) || working;

  async function handleClick(event: MouseEvent) {
    if (isDisabled || inFlight.current) {
      event.preventDefault();
      return;
    }
    if (hapticKind) haptic(hapticKind);
    if (!onPress) return;
    const result = onPress(event);
    if (result && typeof (result as Promise<unknown>).then === 'function') {
      inFlight.current = true;
      setPending(true);
      try {
        await result;
      } finally {
        inFlight.current = false;
        setPending(false);
      }
    }
  }

  const classes = [
    'btn',
    `btn-${variant}`,
    `btn-${size}`,
    block ? 'btn-block' : '',
    working ? 'is-busy' : '',
    typeof extraClass === 'string' ? extraClass : '',
    typeof className === 'string' ? className : '',
  ]
    .filter(Boolean)
    .join(' ');

  return (
    <button
      {...rest}
      type={type}
      class={classes}
      disabled={isDisabled}
      aria-busy={working ? 'true' : undefined}
      aria-disabled={isDisabled ? 'true' : undefined}
      onClick={handleClick}
    >
      {working ? <span class="btn-spinner" aria-hidden="true" /> : null}
      <span class="btn-label">{working && busyLabel ? busyLabel : children}</span>
    </button>
  );
}
