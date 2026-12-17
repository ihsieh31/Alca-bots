import { useRef, useState } from 'preact/hooks';
import { IconChat, IconSpark, Link, navigate, useLargeTitle, type PageComponent } from '../../app/router';
import { describeError } from '../../sync/client';
import {
  createPreviewBot, createPreviewGroup, newGroupRequestKey, preparePreviewGroup,
} from '../../sync/group-actions';
import { previewBots } from '../../sync/group-preview';
import { pendingWorkspaceVersion } from '../../sync/actions';
import { rooms } from '../../sync/store';
import { Button } from '../../ui/Button';
import { Sheet } from '../../ui/Confirm';
import { EmptyState, InlineError } from '../../ui/Status';

function WorkerSheet({ onClose, onCreated }: { onClose: () => void; onCreated: (name: string) => void }) {
  const [name, setName] = useState('');
  const [specialty, setSpecialty] = useState('');
  const [error, setError] = useState<string | null>(null);
  const [busy, setBusy] = useState(false);
  const saving = useRef(false);

  async function create(event: Event) {
    event.preventDefault();
    if (saving.current) return;
    const label = name.trim();
    if (!label || label.includes('@') || /\p{Cc}/u.test(label)) {
      setError('請輸入 bot 名稱；名稱不含 @ 或控制字元。');
      return;
    }
    saving.current = true;
    setBusy(true);
    setError(null);
    try {
      const bot = await createPreviewBot(label, specialty.trim());
      onCreated(bot.name);
      onClose();
    } catch (failure) {
      setError(describeError(failure));
    } finally {
      saving.current = false;
      setBusy(false);
    }
  }

  return (
    <Sheet title="新增專職 bot" detail="選一個容易在群組裡 @ 的名字，例如研究員或審稿。"
      onClose={onClose}>
      <form class="sheet-form" aria-busy={busy} onSubmit={create}>
        <label class="field">
          <span class="field-label">Bot 名稱</span>
          <input class="input" maxLength={80} required value={name} onInput={(event) => setName(event.currentTarget.value)} />
        </label>
        <label class="field">
          <span class="field-label">專長（選填）</span>
          <input class="input" maxLength={512} value={specialty} onInput={(event) => setSpecialty(event.currentTarget.value)} />
        </label>
        <InlineError text={error} />
        <div class="sheet-actions">
          <Button variant="ghost" disabled={busy} onPress={onClose}>取消</Button>
          <Button type="submit" variant="primary" busy={busy} busyLabel="建立中">建立 bot</Button>
        </div>
      </form>
    </Sheet>
  );
}

function GroupSheet({ onClose }: { onClose: () => void }) {
  const [title, setTitle] = useState('');
  const [lead, setLead] = useState('');
  const [selected, setSelected] = useState<string[]>([]);
  const [error, setError] = useState<string | null>(null);
  const [busy, setBusy] = useState(false);
  const saving = useRef(false);
  const request = useRef<{ fingerprint: string; key: string } | null>(null);
  const bots = previewBots.value;
  const main = bots.find((bot) => bot.kind === 'main');
  const workspace = pendingWorkspaceVersion.value;

  async function create(event: Event) {
    event.preventDefault();
    if (saving.current || (!main?.id && !lead) || !title.trim()) return;
    saving.current = true;
    setBusy(true);
    setError(null);
    const intent = preparePreviewGroup(title, selected, lead);
    const fingerprint = JSON.stringify(intent);
    if (request.current?.fingerprint !== fingerprint) {
      request.current = { fingerprint, key: newGroupRequestKey() };
    }
    try {
      const room = await createPreviewGroup(intent, request.current.key);
      if (!room.id || room.kind !== 'group') {
        setError('找不到已建立的群組，請重新整理後查看。');
        return;
      }
      onClose();
      navigate(`/rooms/${encodeURIComponent(room.id)}`);
    } catch (failure) {
      setError(describeError(failure));
    } finally {
      saving.current = false;
      setBusy(false);
    }
  }

  return (
    <Sheet title="新增群組" detail="選擇要在同一個對話中工作的 bot。沒有指定對象的訊息由負責 bot 處理。"
      onClose={onClose}>
      <form class="sheet-form" aria-busy={busy} onSubmit={create}>
        <label class="field">
          <span class="field-label">群組名稱</span>
          <input class="input" required maxLength={80} value={title} onInput={(event) => setTitle(event.currentTarget.value)} />
        </label>
        <label class="field">
          <span class="field-label">負責 bot</span>
          <select class="input" value={lead} onChange={(event) => setLead(event.currentTarget.value)}>
            <option value="">{main ? `預設：${main.name}` : '選擇 bot'}</option>
            {bots.map((bot) => <option key={bot.id} value={bot.id}>{bot.name}</option>)}
          </select>
        </label>
        <fieldset class="check-group" disabled={busy}>
          <legend class="field-label">加入群組的 bot</legend>
          <p class="collaboration-help">負責 bot 會自動加入。</p>
          {bots.filter((bot) => bot.id && bot.id !== (lead || main?.id)).map((bot) => (
            <label class="check-row" key={bot.id}>
              <input type="checkbox" checked={selected.includes(bot.id ?? '')}
                onChange={(event) => {
                  const id = bot.id;
                  if (!id) return;
                  const checked = event.currentTarget.checked;
                  setSelected((current) => checked ? [...current, id] : current.filter((value) => value !== id));
                }} />
              <span class="check-box" aria-hidden="true" /><span class="check-text">{bot.name}</span>
            </label>
          ))}
        </fieldset>
        {workspace ? <p class="collaboration-help">群組會使用剛上傳的工作區版本 <code>{workspace.slice(0, 12)}</code>。</p> : null}
        <InlineError text={error} />
        <div class="sheet-actions">
          <Button variant="ghost" disabled={busy} onPress={onClose}>取消</Button>
          <Button type="submit" variant="primary" disabled={!main?.id && !lead} busy={busy} busyLabel="建立中">建立群組</Button>
        </div>
      </form>
    </Sheet>
  );
}

const CollaborationPage: PageComponent = () => {
  const titleRef = useLargeTitle<HTMLHeadingElement>();
  const [sheet, setSheet] = useState<'bot' | 'group' | null>(null);
  const [newBot, setNewBot] = useState('');
  const bots = previewBots.value;
  const groups = rooms.value.filter((room) => room.kind === 'group' && room.id);
  return (
    <div class="collaboration-page">
      <div class="page-head">
        <h2 class="page-heading" ref={titleRef}>協作</h2>
        <span class="badge badge-neutral">M2 預覽</span>
      </div>
      <p class="collaboration-intro">把自己的專職 bot 放在同一個群組，送出 @名稱 指定誰接手。</p>
      <div class="collaboration-actions">
        <Button variant="primary" onPress={() => setSheet('bot')}>新增專職 bot</Button>
        <Button variant="secondary" disabled={bots.length === 0} onPress={() => setSheet('group')}>新增群組</Button>
      </div>
      {newBot ? <p role="status">已建立 {newBot}</p> : null}
      <section class="section" aria-labelledby="preview-bots-title">
        <h3 class="section-title" id="preview-bots-title">我的 bot</h3>
        {bots.length ? (
          <ul class="list collaboration-list" aria-label="我的 bot">
            {bots.map((bot) => (
              <li class="list-item" key={bot.id}>
                <IconSpark />
                <span><span class="collaboration-name">{bot.name}</span>
                  <span class="collaboration-meta">{bot.kind === 'main' ? '主 bot' : '專職 bot'}</span></span>
              </li>
            ))}
          </ul>
        ) : <EmptyState title="還沒有 bot" detail="先建立一個專職 bot，再建立群組。" />}
      </section>
      <section class="section" aria-labelledby="preview-groups-title">
        <h3 class="section-title" id="preview-groups-title">我的群組</h3>
        {groups.length ? (
          <ul class="list collaboration-list" aria-label="我的群組">
            {groups.map((room) => (
              <li key={room.id}>
                <Link class="list-item" href={`/rooms/${encodeURIComponent(room.id ?? '')}`}>
                  <IconChat />
                  <span><span class="collaboration-name">{room.title}</span>
                    <span class="collaboration-meta">{room.bot_name ? `負責：${room.bot_name}` : '群組對話'}</span>
                  </span>
                </Link>
              </li>
            ))}
          </ul>
        ) : <EmptyState title="還沒有群組" detail="建立群組後，可以在裡面發訊息、查看各 bot 的回覆。" />}
      </section>
      {sheet === 'bot' ? <WorkerSheet onClose={() => setSheet(null)} onCreated={setNewBot} /> : null}
      {sheet === 'group' ? <GroupSheet onClose={() => setSheet(null)} /> : null}
    </div>
  );
};

export default CollaborationPage;
