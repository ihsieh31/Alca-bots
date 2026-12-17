import { postJSON, request } from '../../sync/client';

interface ReviewedScope {
  operation: string;
  destination: string;
  note: string;
}
export type Decision = 'approved' | 'denied';

export interface Approval {
  id: string;
  run_id: string;
  kind: string;
  fingerprint: string;
  summary: string;
  state: string;
  expires_at: string;
  reviewed_scope?: ReviewedScope;
}

function decodeApproval(value: unknown): Approval {
  if (typeof value !== 'object' || value === null) throw new Error('Invalid approval');
  const item = value as Record<string, unknown>;
  if (
    typeof item.id !== 'string' || !item.id ||
    typeof item.run_id !== 'string' || !item.run_id ||
    typeof item.kind !== 'string' || !item.kind ||
    typeof item.fingerprint !== 'string' || !/^[a-f0-9]{64}$/.test(item.fingerprint) ||
    typeof item.summary !== 'string' ||
    typeof item.state !== 'string' ||
    typeof item.expires_at !== 'string' || !Number.isFinite(Date.parse(item.expires_at))
  ) throw new Error('Invalid approval');
  const scope = item.reviewed_scope as Partial<ReviewedScope> | undefined;
  const reviewed =
    item.kind === 'preview.record_note.v1' &&
    scope?.operation === 'Record synthetic note (preview)' &&
    typeof scope.destination === 'string' && /^preview:[a-z0-9-]{1,48}$/.test(scope.destination) &&
    scope.note === 'Synthetic approval fixture'
      ? { operation: scope.operation, destination: scope.destination, note: scope.note }
      : undefined;
  return { ...item, reviewed_scope: reviewed } as unknown as Approval;
}

export async function listPending(signal?: AbortSignal): Promise<Approval[]> {
  const result = await request<{ items: unknown[] }>('/approvals', { signal });
  if (!Array.isArray(result?.items)) throw new Error('Invalid approvals list');
  return result.items.map(decodeApproval).filter((item) => item.state === 'pending');
}

export async function getApproval(id: string, signal?: AbortSignal): Promise<Approval> {
  const item = decodeApproval(await request<unknown>(`/approvals/${encodeURIComponent(id)}`, { signal }));
  if (item.id !== id) throw new Error('Mismatched approval');
  return item;
}

export async function decideApproval(item: Approval, decision: Decision): Promise<Approval> {
  if (decision === 'approved' && !item.reviewed_scope) throw new Error('Unreviewable scope');
  const result = decodeApproval(await postJSON<unknown>(`/approvals/${encodeURIComponent(item.id)}/decide`, {
    decision,
    fingerprint: item.fingerprint,
  }));
  if (result.id !== item.id || result.fingerprint !== item.fingerprint || ![decision, 'expired'].includes(result.state)) {
    throw new Error('Mismatched decision');
  }
  return result;
}
