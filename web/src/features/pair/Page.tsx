import { useRef, useState } from 'preact/hooks';
import type { PageComponent } from '../../app/router';
import { navigate } from '../../app/router';
import { describeActionError, guessDeviceName, pairDevice } from '../../sync/actions';
import { ApiError } from '../../sync/client';
import { Button } from '../../ui/Button';
import { haptic } from '../../ui/haptics';
import { InlineError } from '../../ui/Status';

function initialCode(): string {
  try {
    return new URLSearchParams(window.location.search).get('code')?.trim() ?? '';
  } catch {
    return '';
  }
}

const PairPage: PageComponent = () => {
  const [code, setCode] = useState(initialCode);
  const [name, setName] = useState(guessDeviceName);
  const [codeError, setCodeError] = useState<string | null>(null);
  const [nameError, setNameError] = useState<string | null>(null);
  const [formError, setFormError] = useState<string | null>(null);
  const [busy, setBusy] = useState(false);
  const inFlight = useRef(false);

  async function submit() {
    setFormError(null);
    const trimmedCode = code.trim();
    const trimmedName = name.trim();
    const nextCodeError = trimmedCode === '' ? '請輸入管理員給你的開通碼。' : null;
    const nextNameError = trimmedName === '' ? '請替這台裝置取個名字。' : trimmedName.length > 64 ? '名稱最多 64 個字。' : null;
    setCodeError(nextCodeError);
    setNameError(nextNameError);
    if (nextCodeError || nextNameError) {
      haptic('error');
      return;
    }
    try {
      await pairDevice(trimmedCode, trimmedName);
      haptic('success');
      navigate('/', { replace: true });
    } catch (error) {
      haptic('error');
      if (error instanceof ApiError && (error.status === 401 || error.status === 404 || error.code === 'invalid_request')) {
        setCodeError('開通碼不正確或已過期，請向管理員索取新的開通碼。');
      } else {
        setFormError(describeActionError(error));
      }
    }
  }

  async function onSubmit(event: Event) {
    event.preventDefault();
    if (inFlight.current) return;
    inFlight.current = true;
    setBusy(true);
    try {
      await submit();
    } finally {
      inFlight.current = false;
      setBusy(false);
    }
  }

  return (
    <div class="pair">
      <div class="pair-mark" aria-hidden="true">
        A
      </div>
      <h1 class="pair-title">配對這台裝置</h1>
      <p class="pair-detail">輸入管理員給你的開通碼，這台裝置就能使用你的 bots。開通碼只能用一次。</p>
      <form class="pair-form" onSubmit={onSubmit} noValidate>
        <label class="field">
          <span class="field-label">開通碼</span>
          <input
            class="input input-code"
            name="code"
            aria-label="開通碼"
            autocomplete="one-time-code"
            autocapitalize="characters"
            spellcheck={false}
            inputMode="text"
            value={code}
            aria-invalid={codeError ? 'true' : undefined}
            aria-describedby={codeError ? 'pair-code-error' : undefined}
            onInput={(event) => {
              setCode((event.currentTarget as HTMLInputElement).value);
              if (codeError) setCodeError(null);
            }}
          />
          <InlineError id="pair-code-error" text={codeError} />
        </label>
        <label class="field">
          <span class="field-label">裝置名稱</span>
          <input
            class="input"
            name="device-name"
            aria-label="裝置名稱"
            autocomplete="off"
            maxLength={64}
            value={name}
            aria-invalid={nameError ? 'true' : undefined}
            aria-describedby={nameError ? 'pair-name-error' : undefined}
            onInput={(event) => {
              setName((event.currentTarget as HTMLInputElement).value);
              if (nameError) setNameError(null);
            }}
          />
          <InlineError id="pair-name-error" text={nameError} />
        </label>
        <InlineError text={formError} />
        <Button type="submit" variant="primary" block aria-label="配對這台裝置" busy={busy} busyLabel="配對中">
          配對這台裝置
        </Button>
      </form>
      <p class="pair-foot">還沒有開通碼？請向團隊的擁有者或管理員索取。</p>
    </div>
  );
};

export default PairPage;
