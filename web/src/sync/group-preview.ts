import { batch, signal } from '@preact/signals';
import type { Bot, Items } from '../protocol/types';
import { ApiError, request } from './client';
import { session, sessionEpoch } from './store';

export const groupPreviewState = signal<'idle' | 'checking' | 'enabled' | 'unavailable' | 'error'>('idle');
export const previewBots = signal<Bot[]>([]);

let generation = 0;

export function resetGroupPreview(): void {
  generation += 1;
  batch(() => {
    previewBots.value = [];
    groupPreviewState.value = 'idle';
  });
}

/** Route registration is the capability signal; the M1 default returns 404. */
export async function checkGroupPreview(): Promise<void> {
  if (session.peek() !== 'signed_in' || groupPreviewState.peek() === 'checking') return;
  const current = ++generation;
  const epoch = sessionEpoch();
  groupPreviewState.value = 'checking';
  try {
    const result = await request<Items<Bot>>('/preview/bots');
    if (current !== generation || epoch !== sessionEpoch()) return;
    batch(() => {
      previewBots.value = (result.items ?? []).filter((bot) => Boolean(bot.id));
      groupPreviewState.value = 'enabled';
    });
  } catch (error) {
    if (current !== generation || epoch !== sessionEpoch()) return;
    batch(() => {
      previewBots.value = [];
      groupPreviewState.value =
        error instanceof ApiError && (error.status === 404 || error.status === 403)
          ? 'unavailable'
          : 'error';
    });
  }
}
