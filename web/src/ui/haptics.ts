export type HapticKind = 'tap' | 'toggle' | 'longpress' | 'success' | 'error';

const vibratePatterns: Record<HapticKind, number | number[]> = {
  tap: 10,
  toggle: 10,
  longpress: 18,
  success: [10, 40, 10],
  error: [30, 40, 30],
};

const switchPulseDelays: Record<HapticKind, number[]> = {
  tap: [0],
  toggle: [0],
  longpress: [0],
  success: [0, 90],
  error: [0, 70, 140],
};

const preferenceKey = 'alca.haptics';

let enabled = readPreference();
let switchLabel: HTMLLabelElement | null = null;
let lastFiredAt = 0;

function readPreference(): boolean {
  try {
    return globalThis.localStorage?.getItem(preferenceKey) !== 'off';
  } catch {
    return true;
  }
}

export function hapticsEnabled(): boolean {
  return enabled;
}

export function setHapticsEnabled(value: boolean): void {
  enabled = value;
  try {
    globalThis.localStorage?.setItem(preferenceKey, value ? 'on' : 'off');
  } catch {
    return;
  }
}

function canVibrate(): boolean {
  return typeof navigator !== 'undefined' && typeof navigator.vibrate === 'function';
}

function supportsSwitchInput(): boolean {
  if (typeof document === 'undefined') return false;
  const probe = document.createElement('input');
  return 'switch' in probe;
}

function coarsePointer(): boolean {
  return typeof matchMedia === 'function' && matchMedia('(pointer: coarse)').matches;
}

function ensureSwitch(): HTMLLabelElement | null {
  if (switchLabel?.isConnected) return switchLabel;
  if (!supportsSwitchInput() || !coarsePointer()) return null;
  const label = document.createElement('label');
  label.setAttribute('aria-hidden', 'true');
  label.style.cssText =
    'position:fixed;left:-100px;top:0;width:1px;height:1px;opacity:0;overflow:hidden;pointer-events:none;';
  const input = document.createElement('input');
  input.type = 'checkbox';
  input.setAttribute('switch', '');
  input.tabIndex = -1;
  label.appendChild(input);
  document.body.appendChild(label);
  switchLabel = label;
  return label;
}

export function haptic(kind: HapticKind = 'tap'): void {
  if (!enabled) return;
  const now = Date.now();
  if (kind === 'tap' && now - lastFiredAt < 60) return;
  lastFiredAt = now;
  try {
    if (canVibrate()) {
      navigator.vibrate(vibratePatterns[kind]);
      return;
    }
    const label = ensureSwitch();
    if (!label) return;
    for (const delay of switchPulseDelays[kind]) {
      if (delay === 0) label.click();
      else setTimeout(() => label.click(), delay);
    }
  } catch {
    return;
  }
}
