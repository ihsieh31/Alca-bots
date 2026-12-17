import { useRef, useState } from 'preact/hooks';
import type { Device, Invite, LoginSession } from '../../protocol/types';
import { IconShield, Link, type PageComponent } from '../../app/router';
import { completeLogin, createPairCode, describeActionError, logoutThisDevice, revokeDevice, startLogin } from '../../sync/actions';
import { credentials, devices, isAdmin, me } from '../../sync/store';
import { Button } from '../../ui/Button';
import { confirm, Sheet } from '../../ui/Confirm';
import { haptic, hapticsEnabled, setHapticsEnabled } from '../../ui/haptics';
import { InlineError } from '../../ui/Status';
import { ApprovalPreview } from '../approvals/Page';

const roleLabels: Record<string, string> = { owner: '擁有者', admin: '管理員', member: '成員' };
const credentialStatus: Record<string, { label: string; tone: string }> = {
  active: { label: '可用', tone: 'success' },
  expired: { label: '已過期', tone: 'warning' },
  revoked: { label: '已撤銷', tone: 'neutral' },
  invalid: { label: '無法使用', tone: 'danger' },
};
const credentialKinds: Record<string, string> = { claude_sub: 'Claude 訂閱', codex_sub: 'Codex 訂閱', api_key: 'API 金鑰' };
const deviceKinds: Record<string, string> = { mobile: '手機', desktop: '電腦', app: 'Mac App' };

function formatDate(value: string | null | undefined): string {
  if (!value) return '';
  const date = new Date(value);
  if (Number.isNaN(date.getTime())) return '';
  return date.toLocaleString('zh-TW', { year: 'numeric', month: 'numeric', day: 'numeric', hour: '2-digit', minute: '2-digit' });
}

async function copyText(text: string): Promise<boolean> {
  try {
    await navigator.clipboard.writeText(text);
    return true;
  } catch {
    return false;
  }
}

function PairCodeSheet({ invite, onClose }: { invite: Invite; onClose: () => void }) {
  const [copied, setCopied] = useState<boolean | null>(null);
  return (
    <Sheet title="新裝置的配對碼" detail="在新裝置打開這個網址的配對頁，輸入下面的代碼。代碼只能用一次。" onClose={onClose}>
      <div class="code-display" aria-label="配對碼">
        {invite.code}
      </div>
      <p class="code-expiry">{formatDate(invite.expires_at)} 前有效</p>
      {copied === false ? <InlineError text="無法自動複製，請手動抄下代碼。" /> : null}
      <div class="sheet-actions">
        <Button variant="ghost" onPress={onClose}>
          完成
        </Button>
        <Button
          variant="primary"
          aria-label="複製配對碼"
          onPress={async () => {
            const ok = await copyText(invite.code);
            setCopied(ok);
            haptic(ok ? 'success' : 'error');
          }}
        >
          {copied ? '已複製' : '複製'}
        </Button>
      </div>
    </Sheet>
  );
}

function LoginSheet({ login, onClose }: { login: LoginSession; onClose: () => void }) {
  const [code, setCode] = useState('');
  const [error, setError] = useState<string | null>(null);
  const [busy, setBusy] = useState(false);
  const inFlight = useRef(false);

  async function onSubmit(event: Event) {
    event.preventDefault();
    if (inFlight.current) return;
    if (!code.trim()) {
      setError('請貼上登入頁面給你的授權代碼。');
      haptic('error');
      return;
    }
    inFlight.current = true;
    setBusy(true);
    try {
      await completeLogin(login.id ?? '', code);
      haptic('success');
      onClose();
    } catch (failure) {
      haptic('error');
      setError(describeActionError(failure));
    } finally {
      inFlight.current = false;
      setBusy(false);
    }
  }

  return (
    <Sheet title="登入 Claude 訂閱" detail="在新分頁完成登入後，把頁面顯示的授權代碼貼到這裡。" onClose={onClose}>
      <form class="sheet-form" onSubmit={onSubmit} noValidate>
        <a class="btn btn-secondary btn-md btn-block" href={login.url} target="_blank" rel="noopener noreferrer">
          <span class="btn-label">重新打開登入頁</span>
        </a>
        <label class="field">
          <span class="field-label">授權代碼</span>
          <input
            class="input"
            aria-label="授權代碼"
            autocomplete="one-time-code"
            autocapitalize="off"
            spellcheck={false}
            value={code}
            aria-invalid={error ? 'true' : undefined}
            onInput={(event) => {
              setCode((event.currentTarget as HTMLInputElement).value);
              if (error) setError(null);
            }}
          />
          <InlineError text={error} />
        </label>
        <div class="sheet-actions">
          <Button variant="ghost" onPress={onClose}>
            取消
          </Button>
          <Button type="submit" variant="primary" busy={busy} busyLabel="驗證中" aria-label="完成登入">
            完成登入
          </Button>
        </div>
      </form>
    </Sheet>
  );
}

function DeviceRow({ device }: { device: Device }) {
  const [error, setError] = useState<string | null>(null);
  return (
    <li class="list-item device-row">
      <span class="file-body">
        <span class="file-name">
          {device.name}
          {device.current ? <span class="badge badge-active device-current">這台裝置</span> : null}
        </span>
        <span class="file-meta">
          {deviceKinds[device.kind] ?? device.kind} · {formatDate(device.created_at)} 配對
        </span>
        <InlineError text={error} />
      </span>
      {device.current ? null : (
        <Button
          size="sm"
          variant="ghost"
          class="btn-danger-text"
          aria-label={`撤銷裝置 ${device.name}`}
          busyLabel="撤銷中"
          onPress={async () => {
            const ok = await confirm({
              title: `撤銷「${device.name}」？`,
              detail: '這台裝置會立刻登出，需要重新配對才能再使用。',
              confirmLabel: '撤銷',
              danger: true,
            });
            if (!ok) return;
            try {
              await revokeDevice(device.id ?? '');
              haptic('success');
            } catch (failure) {
              haptic('error');
              setError(describeActionError(failure));
            }
          }}
        >
          撤銷
        </Button>
      )}
    </li>
  );
}

function HapticsSwitch() {
  const [on, setOn] = useState(hapticsEnabled);
  return (
    <label class="list-item switch-row">
      <span class="file-body">
        <span class="file-name">震動回饋</span>
        <span class="file-meta">送出、完成與錯誤時輕震一下</span>
      </span>
      <input
        type="checkbox"
        role="switch"
        class="switch"
        aria-label="震動回饋"
        checked={on}
        aria-checked={on ? 'true' : 'false'}
        onChange={(event) => {
          const next = (event.currentTarget as HTMLInputElement).checked;
          setHapticsEnabled(next);
          setOn(next);
          if (next) haptic('toggle');
        }}
      />
    </label>
  );
}

const MePage: PageComponent = () => {
  const profile = me.value;
  const user = profile?.user;
  const policy = profile?.policy;
  const [invite, setInvite] = useState<Invite | null>(null);
  const [login, setLogin] = useState<LoginSession | null>(null);
  const [pairError, setPairError] = useState<string | null>(null);
  const [loginError, setLoginError] = useState<string | null>(null);
  const [logoutError, setLogoutError] = useState<string | null>(null);
  const activeDevices = devices.value.filter((device) => !device.revoked_at);

  return (
    <div class="me-page">
      <section class="card profile-card" aria-label="個人資料">
        <span class="profile-avatar" aria-hidden="true">
          {(user?.display_name || user?.name || '我').slice(0, 1)}
        </span>
        <span class="profile-body">
          <span class="profile-name">{user?.display_name || user?.name || '—'}</span>
          <span class="profile-meta">
            @{user?.name ?? ''} · {roleLabels[user?.role ?? ''] ?? user?.role ?? ''}
          </span>
        </span>
      </section>

      {isAdmin.value ? (
        <Link href="/admin" class="list-item nav-row card" aria-label="管理">
          <span class="nav-row-icon" aria-hidden="true">
            <IconShield />
          </span>
          <span class="file-body">
            <span class="file-name">管理</span>
            <span class="file-meta">成員、開通碼與使用政策</span>
          </span>
          <span class="nav-row-chevron" aria-hidden="true">
            ›
          </span>
        </Link>
      ) : null}

      <ApprovalPreview />

      <section class="section" aria-labelledby="me-devices">
        <div class="section-head">
          <h3 class="section-title" id="me-devices">
            裝置
          </h3>
          <Button
            size="sm"
            variant="secondary"
            aria-label="產生配對碼"
            busyLabel="產生中"
            onPress={async () => {
              setPairError(null);
              try {
                setInvite(await createPairCode());
                haptic('success');
              } catch (failure) {
                haptic('error');
                setPairError(describeActionError(failure));
              }
            }}
          >
            加入新裝置
          </Button>
        </div>
        <InlineError text={pairError} />
        <ul class="list" aria-label="已配對的裝置">
          {activeDevices.map((device) => (
            <DeviceRow key={device.id} device={device} />
          ))}
        </ul>
      </section>

      <section class="section" aria-labelledby="me-credentials">
        <div class="section-head">
          <h3 class="section-title" id="me-credentials">
            模型憑證
          </h3>
          <Button
            size="sm"
            variant="secondary"
            aria-label="登入 Claude 訂閱"
            busyLabel="準備中"
            onPress={async () => {
              setLoginError(null);
              const popup = window.open('about:blank', '_blank');
              try {
                const session = await startLogin('claude_sub');
                if (popup) popup.location.href = session.url;
                setLogin(session);
              } catch (failure) {
                popup?.close();
                haptic('error');
                setLoginError(describeActionError(failure));
              }
            }}
          >
            登入 Claude
          </Button>
        </div>
        <InlineError text={loginError} />
        {credentials.value.length === 0 ? (
          <p class="section-empty">還沒有憑證。登入訂閱後，你的 bots 才能執行工作。</p>
        ) : (
          <ul class="list" aria-label="模型憑證">
            {credentials.value.map((item) => {
              const status = credentialStatus[item.status] ?? { label: item.status, tone: 'neutral' };
              return (
                <li key={item.id} class="list-item">
                  <span class="file-body">
                    <span class="file-name">{item.label || credentialKinds[item.kind] || item.kind}</span>
                    <span class="file-meta">{credentialKinds[item.kind] ?? item.kind}</span>
                  </span>
                  <span class={`badge badge-${status.tone}`}>{status.label}</span>
                </li>
              );
            })}
          </ul>
        )}
      </section>

      {policy ? (
        <section class="section" aria-labelledby="me-policy">
          <h3 class="section-title" id="me-policy">
            使用限制
          </h3>
          <dl class="card facts">
            <div>
              <dt>同時執行</dt>
              <dd>{policy.max_concurrent_runs} 個</dd>
            </div>
            <div>
              <dt>單次最長</dt>
              <dd>{policy.run_limits.max_minutes} 分鐘</dd>
            </div>
            <div>
              <dt>單次工具呼叫</dt>
              <dd>{policy.run_limits.max_tool_calls} 次</dd>
            </div>
            <div>
              <dt>可用模型</dt>
              <dd>{policy.allowed_models.length > 0 ? policy.allowed_models.join('、') : '不限'}</dd>
            </div>
          </dl>
        </section>
      ) : null}

      <section class="section" aria-labelledby="me-prefs">
        <h3 class="section-title" id="me-prefs">
          偏好
        </h3>
        <ul class="list">
          <HapticsSwitch />
        </ul>
      </section>

      <section class="section">
        <InlineError text={logoutError} />
        <Button
          variant="danger"
          block
          aria-label="登出這台裝置"
          busyLabel="登出中"
          onPress={async () => {
            const ok = await confirm({
              title: '登出這台裝置？',
              detail: '這台裝置會被撤銷，之後需要新的配對碼才能再登入。',
              confirmLabel: '登出',
              danger: true,
            });
            if (!ok) return;
            try {
              await logoutThisDevice();
            } catch (failure) {
              haptic('error');
              setLogoutError(describeActionError(failure));
            }
          }}
        >
          登出這台裝置
        </Button>
      </section>

      {invite ? <PairCodeSheet invite={invite} onClose={() => setInvite(null)} /> : null}
      {login ? <LoginSheet login={login} onClose={() => setLogin(null)} /> : null}
    </div>
  );
};

export default MePage;
