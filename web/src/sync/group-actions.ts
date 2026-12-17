import type { Bot, Room } from '../protocol/types';
import { newClientId, pendingWorkspaceVersion } from './actions';
import { postJSON, scheduleRefresh } from './client';
import { groupPreviewState, previewBots } from './group-preview';
import { rooms, session, sessionEpoch } from './store';

export async function createPreviewBot(name: string, specialty: string): Promise<Bot> {
  const epoch = sessionEpoch();
  const bot = await postJSON<Bot>('/preview/bots', { name, ...(specialty ? { specialty } : {}) });
  if (epoch === sessionEpoch() && groupPreviewState.peek() === 'enabled' && bot.id) {
    previewBots.value = [...previewBots.peek().filter((item) => item.id !== bot.id), bot];
  }
  return bot;
}

export interface PreviewGroupIntent {
  title: string;
  botIds: string[];
  leadBotId: string;
  workspaceVersion: string;
}

export function preparePreviewGroup(title: string, botIds: string[], leadBotId: string): PreviewGroupIntent {
  return { title: title.trim(), botIds: [...new Set(botIds)].sort(), leadBotId, workspaceVersion: pendingWorkspaceVersion.peek() ?? '' };
}

export function newGroupRequestKey(): string {
  return newClientId();
}

export async function createPreviewGroup(intent: PreviewGroupIntent, clientId: string): Promise<Room> {
  const epoch = sessionEpoch();
  const room = await postJSON<Room>('/group-rooms', {
    client_id: clientId,
    title: intent.title,
    bot_ids: intent.botIds,
    ...(intent.leadBotId ? { lead_bot_id: intent.leadBotId } : {}),
    ...(intent.workspaceVersion ? { workspace_version: intent.workspaceVersion } : {}),
  });
  if (epoch === sessionEpoch() && session.peek() === 'signed_in' && room.id && room.kind === 'group') {
    // The POST has committed. Let the room open even before the next snapshot.
    rooms.value = [...rooms.peek().filter((item) => item.id !== room.id), room];
    void scheduleRefresh('rooms');
  }
  return room;
}
