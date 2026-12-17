import type { StreamLine } from '../protocol/types';
import { apiPath, handleUnauthorized, refreshAll, scheduleRefresh } from './client';
import { connection, findRun, messages, previews, resources, type Resource, type RunPreview } from './store';

const backoffSteps = [1000, 2000, 4000, 8000, 16000, 30000];
const watchdogMs = 75000;
const foregroundPollMs = 15000;

export function applyDelta(line: StreamLine): void {
  if (!line.run_id || !line.attempt_id) return;
  const runId = line.run_id;
  const run = findRun(runId);
  if (run?.final_message_id && run.room_id) {
    const present = (messages.peek()[run.room_id] ?? []).some((item) => item.id === run.final_message_id);
    if (present) return;
  }
  const current = previews.peek();
  const existing = current[runId];
  let next: RunPreview;
  if (!existing || existing.attemptId !== line.attempt_id) {
    next =
      line.seq === 1
        ? { runId, attemptId: line.attempt_id, seq: 1, text: line.text, broken: false }
        : { runId, attemptId: line.attempt_id, seq: line.seq, text: '', broken: true };
  } else if (existing.broken) {
    return;
  } else if (line.seq <= existing.seq) {
    return;
  } else if (line.seq === existing.seq + 1) {
    next = { ...existing, seq: line.seq, text: existing.text + line.text };
  } else {
    next = { ...existing, seq: line.seq, text: '', broken: true };
  }
  previews.value = { ...current, [runId]: next };
}

function parseLine(raw: string): StreamLine | null {
  if (raw === '') return null;
  try {
    const parsed = JSON.parse(raw) as StreamLine;
    return parsed && typeof parsed.type === 'string' ? parsed : null;
  } catch {
    return null;
  }
}

function asResource(value: string): Resource {
  return (resources as readonly string[]).includes(value) ? (value as Resource) : 'all';
}

export function connectStream(onLine: (line: StreamLine) => void): () => void {
  let stopped = false;
  let attempt = 0;
  let controller: AbortController | null = null;
  let reconnectTimer: ReturnType<typeof setTimeout> | null = null;
  let watchdogTimer: ReturnType<typeof setTimeout> | null = null;
  let pollTimer: ReturnType<typeof setInterval> | null = null;

  function clearWatchdog() {
    if (watchdogTimer) clearTimeout(watchdogTimer);
    watchdogTimer = null;
  }

  function armWatchdog() {
    clearWatchdog();
    watchdogTimer = setTimeout(() => controller?.abort(), watchdogMs);
  }

  function scheduleReconnect(immediate: boolean) {
    if (stopped) return;
    if (reconnectTimer) clearTimeout(reconnectTimer);
    const wait = immediate ? 0 : backoffSteps[Math.min(attempt, backoffSteps.length - 1)];
    attempt += 1;
    if (connection.peek() !== 'offline') connection.value = 'reconnecting';
    reconnectTimer = setTimeout(() => {
      reconnectTimer = null;
      void open();
    }, wait);
  }

  function handle(line: StreamLine) {
    switch (line.type) {
      case 'ready':
        attempt = 0;
        connection.value = 'live';
        void refreshAll();
        break;
      case 'refresh':
        void scheduleRefresh(asResource(line.resource));
        break;
      case 'run.delta':
        applyDelta(line);
        break;
      default:
        break;
    }
    onLine(line);
  }

  async function open() {
    if (stopped) return;
    controller?.abort();
    const current = new AbortController();
    controller = current;
    if (connection.peek() !== 'reconnecting' && connection.peek() !== 'offline') connection.value = 'connecting';
    armWatchdog();
    try {
      const response = await fetch(apiPath('/stream'), {
        credentials: 'same-origin',
        cache: 'no-store',
        headers: { Accept: 'application/x-ndjson' },
        signal: current.signal,
      });
      if (stopped || current !== controller || current.signal.aborted) return;
      if (response.status === 401) {
        stop();
        handleUnauthorized();
        return;
      }
      if (!response.ok || !response.body) throw new Error(`stream ${response.status}`);
      const reader = response.body.pipeThrough(new TextDecoderStream()).getReader();
      let buffer = '';
      for (;;) {
        const { value, done } = await reader.read();
        if (stopped || current !== controller || current.signal.aborted) return;
        if (done) break;
        armWatchdog();
        buffer += value;
        let newline = buffer.indexOf('\n');
        while (newline >= 0) {
          const raw = buffer.slice(0, newline).trim();
          buffer = buffer.slice(newline + 1);
          const line = parseLine(raw);
          if (line) handle(line);
          newline = buffer.indexOf('\n');
        }
      }
    } catch {
      if (stopped) return;
    } finally {
      if (controller === current) clearWatchdog();
    }
    if (stopped || controller !== current) return;
    scheduleReconnect(false);
  }

  function onVisibility() {
    if (document.visibilityState !== 'visible') return;
    void refreshAll();
    if (connection.peek() !== 'live') {
      attempt = 0;
      scheduleReconnect(true);
    }
  }

  function onOnline() {
    attempt = 0;
    connection.value = 'reconnecting';
    scheduleReconnect(true);
  }

  function onOffline() {
    connection.value = 'offline';
  }

  function stop() {
    if (stopped) return;
    stopped = true;
    document.removeEventListener('visibilitychange', onVisibility);
    window.removeEventListener('online', onOnline);
    window.removeEventListener('offline', onOffline);
    if (reconnectTimer) clearTimeout(reconnectTimer);
    if (pollTimer) clearInterval(pollTimer);
    clearWatchdog();
    controller?.abort();
    controller = null;
    connection.value = 'stopped';
  }

  document.addEventListener('visibilitychange', onVisibility);
  window.addEventListener('online', onOnline);
  window.addEventListener('offline', onOffline);
  pollTimer = setInterval(() => {
    if (document.visibilityState === 'visible') void scheduleRefresh('all');
  }, foregroundPollMs);
  if (typeof navigator !== 'undefined' && navigator.onLine === false) connection.value = 'offline';
  void open();
  return stop;
}
