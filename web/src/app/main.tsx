import { effect } from '@preact/signals';
import { render } from 'preact';
import { refreshAll } from '../sync/client';
import { checkGroupPreview, resetGroupPreview } from '../sync/group-preview';
import { session } from '../sync/store';
import { connectStream } from '../sync/stream';
import { AppShell } from './router';
import './style.css';

let stopStream: (() => void) | null = null;

effect(() => {
  const state = session.value;
  if (state === 'signed_in' && !stopStream) {
    stopStream = connectStream(() => undefined);
    void checkGroupPreview();
  } else if (state === 'signed_out' && stopStream) {
    const stop = stopStream;
    stopStream = null;
    stop();
    resetGroupPreview();
  }
});

const root = document.getElementById('app');
if (root) render(<AppShell />, root);

void refreshAll();
