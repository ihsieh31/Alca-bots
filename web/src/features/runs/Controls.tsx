import { useEffect, useState } from 'preact/hooks';
import { navigate } from '../../app/router';
import type { Run } from '../../protocol/types';
import { cancelRun, describeActionError, isStopping, resumeRun, settleStopping } from '../../sync/actions';
import { ApiError, describeError } from '../../sync/client';
import { previewText, terminalRunStates } from '../../sync/store';
import { Button } from '../../ui/Button';
import { confirm } from '../../ui/Confirm';
import { haptic } from '../../ui/haptics';
import { useSmoothText } from '../../ui/motion';
import { InlineError, RunStateBadge } from '../../ui/Status';

export function runIsStopping(run: Run): boolean {
  return isStopping(run) || (run.state as string) === 'cancel_requested';
}

export function runIsTerminal(run: Run): boolean {
  return terminalRunStates.includes(run.state);
}

function runErrorText(code: string): string {
  return describeError(new ApiError(0, code, `errors.${code}`));
}

function confirmFreshAttempt(): Promise<boolean> {
  return confirm({
    title: '從頭重新執行？',
    detail: '這次執行沒有可接續的進度。重新執行會用同一份輸入開始新的一輪，先前未完成的步驟不會保留。',
    confirmLabel: '重新執行',
    cancelLabel: '先不要',
  });
}

export function RunCard({ run, botName }: { run: Run; botName?: string }) {
  const [errorText, setErrorText] = useState<string | null>(null);
  const stopping = runIsStopping(run);
  const terminal = runIsTerminal(run);
  const preview = run.id && !terminal ? previewText(run.id) : null;
  const smoothPreview = useSmoothText(preview ?? '');

  useEffect(() => {
    settleStopping(run);
  }, [run.state, run.id]);

  async function onCancel() {
    setErrorText(null);
    try {
      await cancelRun(run);
      haptic('success');
    } catch (error) {
      haptic('error');
      setErrorText(describeActionError(error));
    }
  }

  async function onResume() {
    setErrorText(null);
    try {
      const updated = await resumeRun(run, confirmFreshAttempt);
      if (updated) haptic('success');
    } catch (error) {
      haptic('error');
      setErrorText(describeActionError(error));
    }
  }

  const errorId = run.id ? `run-error-${run.id}` : undefined;
  return (
    <section class={`run-card ${terminal ? 'is-terminal' : 'is-live'}`} aria-label="執行狀態" data-run-state={run.state}>
      {botName ? <p class="group-author">{botName}</p> : null}
      <div class="run-card-head">
        {stopping ? (
          <span class="badge badge-warning" role="status">
            <span class="badge-pulse" aria-hidden="true" />
            停止中
          </span>
        ) : (
          <span role="status">
            <RunStateBadge state={run.state} />
          </span>
        )}
        <div class="run-card-actions">
          {!terminal ? (
            <Button
              size="sm"
              variant="secondary"
              aria-label={stopping ? '停止中' : '停止'}
              busy={stopping}
              busyLabel="停止中"
              haptic="tap"
              onPress={onCancel}
            >
              停止
            </Button>
          ) : null}
          {run.id ? (
            <Button size="sm" variant="ghost" aria-label="從這個工作請求檔案" onPress={() => navigate(`/inbox?source_run_id=${encodeURIComponent(run.id ?? '')}`)}>
              請求檔案
            </Button>
          ) : null}
          {run.resume_available && !stopping ? (
            <Button size="sm" variant="primary" aria-label="續跑" busyLabel="續跑中" haptic="tap" onPress={onResume}>
              續跑
            </Button>
          ) : null}
        </div>
      </div>
      {run.error_code && terminal && run.state !== 'completed' ? (
        <p class="run-card-error">{runErrorText(run.error_code)}</p>
      ) : null}
      {preview ? (
        <p class="run-card-preview" aria-live="off">
          {smoothPreview}
          <span class="caret" aria-hidden="true" />
        </p>
      ) : !terminal && !stopping ? (
        <p class="run-card-hint">
          <span class="typing" aria-hidden="true">
            <i />
            <i />
            <i />
          </span>
          <span>{run.state === 'queued' ? '排隊等待中' : run.state === 'waiting_approval' ? '等待你核准後繼續' : '正在處理'}</span>
        </p>
      ) : null}
      <InlineError id={errorId} text={errorText} />
    </section>
  );
}
