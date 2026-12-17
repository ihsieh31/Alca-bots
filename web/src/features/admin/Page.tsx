import { useEffect, useRef, useState } from 'preact/hooks';
import BudgetPreview from './BudgetPreview';
import type { Invite, Policy, PolicyPatch, User } from '../../protocol/types';
import { IconLock, IconPerson, type PageComponent } from '../../app/router';
import {
  createUser,
  describeActionError,
  disableUser,
  getPolicy,
  inviteUser,
  newClientId,
  putPolicy,
  setUserRole,
} from '../../sync/actions';
import { isAdmin, me, resourceVersion, users } from '../../sync/store';
import { Button } from '../../ui/Button';
import { confirm, Sheet } from '../../ui/Confirm';
import { haptic } from '../../ui/haptics';
import { EmptyState, ErrorState, InlineError, Skeleton } from '../../ui/Status';

const roleLabels: Record<string, string> = { owner: '擁有者', admin: '管理員', member: '成員' };
const stateLabels: Record<string, { label: string; tone: string }> = {
  provisioning: { label: '建立中', tone: 'warning' },
  active: { label: '使用中', tone: 'success' },
  disabled: { label: '已停用', tone: 'neutral' },
};
const accountNamePattern = /^[a-z][a-z0-9_-]{1,30}$/;

function formatDate(value: string | null | undefined): string {
  if (!value) return '';
  const date = new Date(value);
  if (Number.isNaN(date.getTime())) return '';
  return date.toLocaleString('zh-TW', { year: 'numeric', month: 'numeric', day: 'numeric', hour: '2-digit', minute: '2-digit' });
}

function InviteSheet({ user, invite, onClose }: { user: User; invite: Invite; onClose: () => void }) {
  const [copied, setCopied] = useState<boolean | null>(null);
  return (
    <Sheet
      title={`${user.display_name || user.name} 的開通碼`}
      detail="請成員在自己的裝置打開配對頁，輸入這組代碼。代碼只能用一次。"
      onClose={onClose}
    >
      <div class="code-display" aria-label="開通碼">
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
          aria-label="複製開通碼"
          onPress={async () => {
            try {
              await navigator.clipboard.writeText(invite.code);
              setCopied(true);
              haptic('success');
            } catch {
              setCopied(false);
              haptic('error');
            }
          }}
        >
          {copied ? '已複製' : '複製'}
        </Button>
      </div>
    </Sheet>
  );
}

function MemberRow({ user }: { user: User }) {
  const viewer = me.value?.user;
  const [error, setError] = useState<string | null>(null);
  const [invite, setInvite] = useState<Invite | null>(null);
  const [roleBusy, setRoleBusy] = useState(false);
  const id = user.id ?? '';
  const label = user.display_name || user.name;
  const isSelf = Boolean(viewer?.id && viewer.id === id);
  const isOwner = user.role === 'owner';
  const disabled = user.state === 'disabled';
  const canEdit = !isSelf && !isOwner && !disabled;
  const canSetAdmin = viewer?.role === 'owner';
  const state = stateLabels[user.state] ?? { label: user.state, tone: 'neutral' };

  async function changeRole(role: string) {
    if (role === user.role || roleBusy) return;
    setError(null);
    setRoleBusy(true);
    try {
      await setUserRole(id, role);
      haptic('success');
    } catch (failure) {
      haptic('error');
      setError(describeActionError(failure));
    } finally {
      setRoleBusy(false);
    }
  }

  async function onDisable() {
    const ok = await confirm({
      title: `停用 ${label}？`,
      detail: '停用後這位成員的所有裝置都會登出，進行中的工作會停止。資料會保留。',
      confirmLabel: '停用',
      danger: true,
    });
    if (!ok) return;
    setError(null);
    try {
      await disableUser(id);
      haptic('success');
    } catch (failure) {
      haptic('error');
      setError(describeActionError(failure));
    }
  }

  async function onInvite() {
    setError(null);
    try {
      setInvite(await inviteUser(id));
      haptic('success');
    } catch (failure) {
      haptic('error');
      setError(describeActionError(failure));
    }
  }

  return (
    <li class={`list-item member-row ${disabled ? 'is-disabled' : ''}`}>
      <div class="member-main">
        <span class="profile-avatar member-avatar" aria-hidden="true">
          {label.slice(0, 1).toUpperCase()}
        </span>
        <span class="file-body">
          <span class="file-name">
            {label}
            {isSelf ? <span class="badge badge-neutral">你</span> : null}
          </span>
          <span class="file-meta">
            @{user.name} · {roleLabels[user.role] ?? user.role}
          </span>
        </span>
        <span class={`badge badge-${state.tone}`}>{state.label}</span>
      </div>
      {canEdit ? (
        <div class="member-actions">
          <label class="member-role">
            <span class="sr-only">{`${label} 的角色`}</span>
            <select
              class="input select"
              aria-label={`${label} 的角色`}
              value={user.role}
              disabled={roleBusy || user.state === 'provisioning'}
              onChange={(event) => void changeRole((event.currentTarget as HTMLSelectElement).value)}
            >
              <option value="member">成員</option>
              <option value="admin" disabled={!canSetAdmin && user.role !== 'admin'}>
                管理員
              </option>
            </select>
          </label>
          <Button
            size="sm"
            variant="secondary"
            aria-label={`產生開通碼 ${label}`}
            disabled={user.state !== 'active'}
            onPress={onInvite}
            busyLabel="產生中"
          >
            開通碼
          </Button>
          <Button size="sm" variant="ghost" class="btn-danger-text" aria-label={`停用成員 ${label}`} onPress={onDisable}>
            停用
          </Button>
        </div>
      ) : null}
      <InlineError text={error} />
      {invite ? <InviteSheet user={user} invite={invite} onClose={() => setInvite(null)} /> : null}
    </li>
  );
}

function NewMemberSheet({ onClose }: { onClose: () => void }) {
  const canSetAdmin = me.value?.user.role === 'owner';
  const clientId = useRef(newClientId());
  const inFlight = useRef(false);
  const [name, setName] = useState('');
  const [displayName, setDisplayName] = useState('');
  const [role, setRole] = useState('member');
  const [busy, setBusy] = useState(false);
  const [nameError, setNameError] = useState<string | null>(null);
  const [error, setError] = useState<string | null>(null);
  const [provisioning, setProvisioning] = useState(false);

  async function onSubmit(event: Event) {
    event.preventDefault();
    if (inFlight.current) return;
    const account = name.trim();
    if (!accountNamePattern.test(account)) {
      setNameError('帳號名稱用 2–31 個小寫英文、數字、底線或連字號，開頭必須是英文字母。');
      haptic('error');
      return;
    }
    inFlight.current = true;
    setBusy(true);
    setError(null);
    try {
      const created = await createUser(
        { name: account, display_name: displayName.trim() || account, role },
        clientId.current,
      );
      haptic('success');
      clientId.current = newClientId();
      if (created) {
        onClose();
      } else {
        setProvisioning(true);
        setName('');
        setDisplayName('');
        setRole('member');
      }
    } catch (failure) {
      haptic('error');
      setError(describeActionError(failure));
    } finally {
      inFlight.current = false;
      setBusy(false);
    }
  }

  return (
    <Sheet title="新增成員" detail="系統會為新成員建立自己的作業系統帳號，之後再產生開通碼給他配對裝置。" onClose={onClose}>
      <form class="sheet-form" onSubmit={onSubmit} noValidate>
        {provisioning ? (
          <p class="notice" role="status">
            正在建立帳號，完成後會出現在成員列表，可以繼續新增下一位。
          </p>
        ) : null}
        <label class="field">
          <span class="field-label">帳號名稱</span>
          <input
            class="input"
            aria-label="帳號名稱"
            autocapitalize="off"
            autocomplete="off"
            spellcheck={false}
            placeholder="例如 amy"
            value={name}
            aria-invalid={nameError ? 'true' : undefined}
            aria-describedby="new-member-name-error"
            onInput={(event) => {
              setName((event.currentTarget as HTMLInputElement).value);
              if (nameError) setNameError(null);
            }}
          />
          <InlineError id="new-member-name-error" text={nameError} />
        </label>
        <label class="field">
          <span class="field-label">顯示名稱</span>
          <input
            class="input"
            aria-label="顯示名稱"
            placeholder="例如 Amy 陳"
            value={displayName}
            onInput={(event) => setDisplayName((event.currentTarget as HTMLInputElement).value)}
          />
        </label>
        <label class="field">
          <span class="field-label">角色</span>
          <select
            class="input select"
            aria-label="角色"
            value={role}
            onChange={(event) => setRole((event.currentTarget as HTMLSelectElement).value)}
          >
            <option value="member">成員</option>
            {canSetAdmin ? <option value="admin">管理員</option> : null}
          </select>
        </label>
        <InlineError text={error} />
        <div class="sheet-actions">
          <Button variant="ghost" onPress={onClose}>
            {provisioning ? '完成' : '取消'}
          </Button>
          <Button type="submit" variant="primary" busy={busy} busyLabel="建立中" aria-label="建立成員">
            建立成員
          </Button>
        </div>
      </form>
    </Sheet>
  );
}

interface PolicyForm {
  sources: string;
  models: string;
  concurrent: string;
  minutes: string;
  toolCalls: string;
}

const emptyForm: PolicyForm = { sources: '', models: '', concurrent: '', minutes: '', toolCalls: '' };

function toForm(policy: Policy): PolicyForm {
  return {
    sources: (policy.allowed_sources ?? []).join(', '),
    models: (policy.allowed_models ?? []).join(', '),
    concurrent: policy.max_concurrent_runs ? String(policy.max_concurrent_runs) : '',
    minutes: policy.run_limits?.max_minutes ? String(policy.run_limits.max_minutes) : '',
    toolCalls: policy.run_limits?.max_tool_calls ? String(policy.run_limits.max_tool_calls) : '',
  };
}

function splitList(value: string): string[] | null {
  const items = value
    .split(/[,，\n]/)
    .map((item) => item.trim())
    .filter(Boolean);
  return items.length ? items : null;
}

type FieldErrors = Partial<Record<keyof PolicyForm, string>>;

function parseCount(value: string, max: number): number | null | 'invalid' {
  const text = value.trim();
  if (!text) return null;
  if (!/^\d+$/.test(text)) return 'invalid';
  const number = Number(text);
  return number >= 1 && number <= max ? number : 'invalid';
}

function toPatch(form: PolicyForm): { patch?: PolicyPatch; errors: FieldErrors } {
  const errors: FieldErrors = {};
  const concurrent = parseCount(form.concurrent, 64);
  const minutes = parseCount(form.minutes, 1440);
  const toolCalls = parseCount(form.toolCalls, 100000);
  if (concurrent === 'invalid') errors.concurrent = '請輸入 1–64 的整數。';
  if (minutes === 'invalid') errors.minutes = '請輸入 1–1440 的整數。';
  if (toolCalls === 'invalid') errors.toolCalls = '請輸入 1–100000 的整數。';
  if (minutes !== 'invalid' && toolCalls !== 'invalid' && (minutes === null) !== (toolCalls === null)) {
    if (minutes === null) errors.minutes = '最長分鐘與工具呼叫上限要一起設定。';
    else errors.toolCalls = '最長分鐘與工具呼叫上限要一起設定。';
  }
  if (Object.keys(errors).length) return { errors };
  return {
    errors,
    patch: {
      allowed_sources: splitList(form.sources),
      allowed_models: splitList(form.models),
      max_concurrent_runs: concurrent as number | null,
      run_limits:
        minutes === null || toolCalls === null ? null : { max_minutes: minutes as number, max_tool_calls: toolCalls as number },
    },
  };
}

function PolicyEditor() {
  const memberList = users.value.filter((user) => user.id && user.role !== 'owner' && user.state !== 'disabled');
  const [scope, setScope] = useState<'org' | 'user'>('org');
  const [userId, setUserId] = useState('');
  const [form, setForm] = useState<PolicyForm>(emptyForm);
  const [loading, setLoading] = useState(true);
  const [loadError, setLoadError] = useState<string | null>(null);
  const [errors, setErrors] = useState<FieldErrors>({});
  const [saveError, setSaveError] = useState<string | null>(null);
  const [saved, setSaved] = useState(false);
  const [reload, setReload] = useState(0);
  const version = resourceVersion('policies');
  const targetId = scope === 'user' ? userId || memberList[0]?.id || '' : '';

  useEffect(() => {
    if (scope === 'user' && !targetId) {
      setLoading(false);
      setForm(emptyForm);
      return;
    }
    let alive = true;
    setLoading(true);
    setLoadError(null);
    getPolicy(scope, targetId || undefined)
      .then((policy) => {
        if (!alive) return;
        setForm(toForm(policy));
        setErrors({});
      })
      .catch((failure) => {
        if (alive) setLoadError(describeActionError(failure));
      })
      .finally(() => {
        if (alive) setLoading(false);
      });
    return () => {
      alive = false;
    };
  }, [scope, targetId, reload, version]);

  function update(key: keyof PolicyForm) {
    return (event: Event) => {
      const value = (event.currentTarget as HTMLInputElement).value;
      setForm((current) => ({ ...current, [key]: value }));
      setSaved(false);
      if (errors[key]) setErrors((current) => ({ ...current, [key]: undefined }));
    };
  }

  async function onSave() {
    setSaveError(null);
    setSaved(false);
    const result = toPatch(form);
    setErrors(result.errors);
    if (!result.patch) {
      haptic('error');
      return;
    }
    try {
      await putPolicy(scope, result.patch, targetId || undefined);
      haptic('success');
      setSaved(true);
    } catch (failure) {
      haptic('error');
      setSaveError(describeActionError(failure));
    }
  }

  const numberField = (key: 'concurrent' | 'minutes' | 'toolCalls', label: string, hint: string) => (
    <label class="field">
      <span class="field-label">{label}</span>
      <input
        class="input"
        aria-label={label}
        inputMode="numeric"
        pattern="[0-9]*"
        placeholder={hint}
        value={form[key]}
        aria-invalid={errors[key] ? 'true' : undefined}
        onInput={update(key)}
      />
      <InlineError text={errors[key]} />
    </label>
  );

  return (
    <section class="section" aria-labelledby="policy-title">
      <div class="section-head">
        <h2 class="section-title" id="policy-title">
          使用政策
        </h2>
      </div>
      <div class="card policy-card">
        <div class="segmented" role="tablist" aria-label="政策範圍">
          {(
            [
              ['org', '全團隊'],
              ['user', '指定成員'],
            ] as const
          ).map(([key, label]) => (
            <button
              key={key}
              type="button"
              role="tab"
              aria-selected={scope === key}
              class={`segmented-item ${scope === key ? 'is-selected' : ''}`}
              onClick={() => {
                if (scope === key) return;
                haptic('toggle');
                setScope(key);
                setSaved(false);
                setSaveError(null);
              }}
            >
              {label}
            </button>
          ))}
        </div>
        {scope === 'user' ? (
          memberList.length ? (
            <label class="field">
              <span class="field-label">成員</span>
              <select
                class="input select"
                aria-label="政策對象"
                value={targetId}
                onChange={(event) => setUserId((event.currentTarget as HTMLSelectElement).value)}
              >
                {memberList.map((user) => (
                  <option key={user.id} value={user.id}>
                    {user.display_name || user.name}
                  </option>
                ))}
              </select>
            </label>
          ) : (
            <p class="files-hint">還沒有可以設定的成員。</p>
          )
        ) : null}
        <p class="files-hint">
          {scope === 'org' ? '套用到所有成員。留空代表不限制。' : '只覆寫有填的欄位，留空的欄位沿用全團隊設定。'}
        </p>
        {loading ? (
          <Skeleton lines={4} />
        ) : loadError ? (
          <ErrorState text={loadError} onRetry={() => setReload((value) => value + 1)} />
        ) : scope === 'user' && !targetId ? null : (
          <div class="policy-fields">
            <label class="field">
              <span class="field-label">允許的來源</span>
              <input
                class="input"
                aria-label="允許的來源"
                autocapitalize="off"
                spellcheck={false}
                placeholder="例如 claude_sub, api_key"
                value={form.sources}
                onInput={update('sources')}
              />
            </label>
            <label class="field">
              <span class="field-label">允許的模型</span>
              <input
                class="input"
                aria-label="允許的模型"
                autocapitalize="off"
                spellcheck={false}
                placeholder="用逗號分隔"
                value={form.models}
                onInput={update('models')}
              />
            </label>
            <div class="policy-grid">
              {numberField('concurrent', '同時執行上限', '不限')}
              {numberField('minutes', '單次最長分鐘', '不限')}
              {numberField('toolCalls', '單次最多工具呼叫', '不限')}
            </div>
            <InlineError text={saveError} />
            <div class="policy-actions">
              {saved ? (
                <span class="policy-saved" role="status">
                  已儲存
                </span>
              ) : null}
              <Button variant="primary" aria-label="儲存政策" onPress={onSave} busyLabel="儲存中">
                儲存
              </Button>
            </div>
          </div>
        )}
      </div>
    </section>
  );
}

const AdminPage: PageComponent = () => {
  const [adding, setAdding] = useState(false);
  if (!isAdmin.value) {
    return <EmptyState icon={<IconLock />} title="沒有權限" detail="只有擁有者與管理員可以管理成員與政策。" />;
  }
  const list = [...users.value].sort((left, right) => {
    const rank = (user: User) => (user.state === 'disabled' ? 2 : user.role === 'owner' ? 0 : 1);
    return rank(left) - rank(right) || (left.display_name || left.name).localeCompare(right.display_name || right.name, 'zh-TW');
  });
  return (
    <div class="admin-page">
      <section class="section" aria-labelledby="members-title">
        <div class="section-head">
          <h2 class="section-title" id="members-title">
            成員 <span class="count">{list.filter((user) => user.state !== 'disabled').length}</span>
          </h2>
          <Button size="sm" variant="primary" aria-label="新增成員" onPress={() => setAdding(true)}>
            新增
          </Button>
        </div>
        {list.length ? (
          <ul class="list list-enter member-list">
            {list.map((user) => (
              <MemberRow key={user.id ?? user.name} user={user} />
            ))}
          </ul>
        ) : (
          <EmptyState icon={<IconPerson />} title="還沒有其他成員" detail="新增成員後，產生開通碼讓他配對自己的裝置。" />
        )}
      </section>
      <PolicyEditor />
      {me.value?.user.role === "owner" && me.value.user.id ? <BudgetPreview key={me.value.user.id} ownerId={me.value.user.id} members={list} /> : null}
      {adding ? <NewMemberSheet onClose={() => setAdding(false)} /> : null}
    </div>
  );
};

export default AdminPage;
