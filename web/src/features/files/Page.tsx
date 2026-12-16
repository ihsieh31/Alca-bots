import { useEffect, useRef, useState } from 'preact/hooks';
import type { FileEntry } from '../../protocol/types';
import { IconFolder, type PageComponent } from '../../app/router';
import { pickFiles } from '../../bridge/web';
import {
  describeActionError,
  fileAreas,
  listFiles,
  normalizeLogicalPath,
  pendingWorkspaceVersion,
  uploadFile,
  validateLogicalPath,
  type FileArea,
} from '../../sync/actions';
import { resourceVersion } from '../../sync/store';
import { Button } from '../../ui/Button';
import { haptic } from '../../ui/haptics';
import { EmptyState, ErrorState, InlineError, Skeleton } from '../../ui/Status';

export function formatBytes(size: number): string {
  if (!Number.isFinite(size) || size < 0) return '';
  if (size < 1024) return `${size} B`;
  const units = ['KB', 'MB', 'GB'];
  let value = size / 1024;
  let unit = 0;
  while (value >= 1024 && unit < units.length - 1) {
    value /= 1024;
    unit += 1;
  }
  return `${value < 10 ? value.toFixed(1) : Math.round(value)} ${units[unit]}`;
}

export function formatDateTime(value: string): string {
  const date = new Date(value);
  if (Number.isNaN(date.getTime())) return '';
  return date.toLocaleString('zh-TW', { month: 'numeric', day: 'numeric', hour: '2-digit', minute: '2-digit' });
}

function areaOf(path: string): FileArea {
  const match = fileAreas.find((area) => path === area.key || path.startsWith(`${area.key}/`));
  return match?.key ?? 'workspace';
}

function displayPath(entry: FileEntry): string {
  return normalizeLogicalPath(entry.path || entry.name);
}

const FilesPage: PageComponent = () => {
  const [path, setPath] = useState<string>('workspace');
  const [entries, setEntries] = useState<FileEntry[] | null>(null);
  const [loadError, setLoadError] = useState<string | null>(null);
  const [reloadKey, setReloadKey] = useState(0);
  const [goValue, setGoValue] = useState('');
  const [goError, setGoError] = useState<string | null>(null);
  const [uploadError, setUploadError] = useState<string | null>(null);
  const [uploaded, setUploaded] = useState<FileEntry[]>([]);
  const filesVersion = resourceVersion('files');
  const area = areaOf(path);
  const areaInfo = fileAreas.find((item) => item.key === area);
  const loadToken = useRef(0);

  useEffect(() => {
    const token = (loadToken.current += 1);
    setLoadError(null);
    listFiles(path)
      .then((items) => {
        if (token !== loadToken.current) return;
        setEntries([...items].sort((left, right) => displayPath(left).localeCompare(displayPath(right), 'zh-Hant')));
      })
      .catch((error) => {
        if (token !== loadToken.current) return;
        setEntries(null);
        setLoadError(describeActionError(error));
      });
  }, [path, filesVersion, reloadKey]);

  function openPath(next: string) {
    const normalized = normalizeLogicalPath(next);
    if (normalized === path) return;
    setEntries(null);
    setUploaded([]);
    setUploadError(null);
    setPath(normalized);
  }

  function onGo(event: Event) {
    event.preventDefault();
    const invalid = validateLogicalPath(goValue);
    if (invalid) {
      setGoError(invalid);
      haptic('error');
      return;
    }
    setGoError(null);
    setGoValue('');
    openPath(goValue);
  }

  async function onUpload() {
    setUploadError(null);
    const picked = await pickFiles({ multiple: true });
    if (picked.length === 0) return;
    const done: FileEntry[] = [];
    for (const file of picked) {
      try {
        done.push(await uploadFile(path, file));
      } catch (error) {
        haptic('error');
        setUploadError(describeActionError(error));
        break;
      }
    }
    if (done.length > 0) {
      haptic('success');
      setUploaded(done);
    }
  }

  const segments = path.split('/');
  const areaDepth = area.split('/').length;
  const crumbs: { label: string; target: string }[] = [{ label: areaInfo?.label ?? area, target: area }];
  for (let index = areaDepth; index < segments.length; index += 1) {
    crumbs.push({ label: segments[index], target: segments.slice(0, index + 1).join('/') });
  }
  const lastVersion = uploaded.find((entry) => entry.workspace_version)?.workspace_version ?? '';

  return (
    <div class="files-page">
      <div class="segmented" role="tablist" aria-label="檔案區域">
        {fileAreas.map((item) => (
          <button
            key={item.key}
            type="button"
            role="tab"
            class={`segmented-item ${item.key === area ? 'is-selected' : ''}`}
            aria-selected={item.key === area ? 'true' : 'false'}
            onClick={() => {
              if (item.key !== area) haptic('toggle');
              openPath(item.key);
            }}
          >
            {item.label}
          </button>
        ))}
      </div>

      <nav class="crumbs" aria-label="目前位置">
        <ol>
          {crumbs.map((crumb, index) => (
            <li key={crumb.target}>
              {index === crumbs.length - 1 ? (
                <span aria-current="location">{crumb.label}</span>
              ) : (
                <button type="button" class="crumb-link" onClick={() => openPath(crumb.target)}>
                  {crumb.label}
                </button>
              )}
            </li>
          ))}
        </ol>
      </nav>

      <form class="files-go" onSubmit={onGo} noValidate>
        <label class="field files-go-field">
          <span class="sr-only">前往路徑</span>
          <input
            class="input"
            aria-label="前往路徑"
            placeholder="workspace/報告"
            autocapitalize="off"
            autocomplete="off"
            spellcheck={false}
            value={goValue}
            aria-invalid={goError ? 'true' : undefined}
            aria-describedby={goError ? 'files-go-error' : undefined}
            onInput={(event) => {
              setGoValue((event.currentTarget as HTMLInputElement).value);
              if (goError) setGoError(null);
            }}
          />
        </label>
        <Button type="submit" variant="secondary" aria-label="前往">
          前往
        </Button>
      </form>
      <InlineError id="files-go-error" text={goError} />

      {areaInfo?.writable ? (
        <div class="files-actions">
          <Button variant="primary" block haptic="tap" aria-label="上傳檔案" busyLabel="上傳中" onPress={onUpload}>
            上傳檔案
          </Button>
          <p class="files-hint">單檔上限 100MB，會放在目前資料夾。</p>
        </div>
      ) : (
        <p class="files-hint files-readonly">收到的檔案是唯讀的，可以下載或在對話中使用。</p>
      )}
      <InlineError text={uploadError} />

      {uploaded.length > 0 ? (
        <div class="upload-done card list-enter" role="status">
          <strong>已上傳 {uploaded.length} 個檔案</strong>
          {lastVersion ? (
            <span>
              工作區版本 <code>{lastVersion.slice(0, 12)}</code>
              {pendingWorkspaceVersion.value === lastVersion ? '，下一則訊息會帶這個版本。' : '。'}
            </span>
          ) : null}
        </div>
      ) : null}

      {loadError ? (
        <ErrorState text={loadError} onRetry={() => setReloadKey((value) => value + 1)} />
      ) : entries === null ? (
        <div aria-busy="true">
          <Skeleton lines={3} />
        </div>
      ) : entries.length === 0 ? (
        <EmptyState icon={<IconFolder />} title="這裡還沒有檔案" detail={areaInfo?.writable ? '上傳檔案後會出現在這裡。' : '別人交付給你的檔案會出現在這裡。'} />
      ) : (
        <ul class="list file-list" aria-label="檔案列表">
          {entries.map((entry) => (
            <li key={entry.path} class="list-item file-row list-enter">
              <span class="file-icon" aria-hidden="true">
                {(entry.name.split('.').pop() ?? '').slice(0, 4).toUpperCase() || '檔'}
              </span>
              <span class="file-body">
                <span class="file-name">{entry.name}</span>
                <span class="file-meta">
                  {formatBytes(entry.size)}
                  {entry.mtime ? ` · ${formatDateTime(entry.mtime)}` : ''}
                </span>
                <span class="file-path">{displayPath(entry)}</span>
              </span>
            </li>
          ))}
        </ul>
      )}
    </div>
  );
};

export default FilesPage;
