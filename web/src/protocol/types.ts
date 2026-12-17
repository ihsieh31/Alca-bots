// 此檔由 web/scripts/verify-protocol.mjs 從 server/pkg/protocol 的 Go 結構與 JSON tag 產生，請勿手改。
// 更新：npm --prefix web run protocol:gen；CI 以 protocol:check 比對。

/** MinClientVersion 是 M1 客戶端的最低版本識別。 */
export const MinClientVersion = "m1";

export type RunState = "queued" | "starting" | "running" | "waiting_approval" | "parked" | "completed" | "failed" | "cancelled" | "interrupted";

/** Principal 是通過驗證的呼叫者身分與能力集合。 */
export interface Principal {
  user_id?: string;
  device_id?: string;
  role: string;
  capabilities: string[];
}

/** Error 是跨 HTTP 與 RPC 的穩定錯誤形狀；內部原因不進對外訊息。 */
export interface Error {
  code: string;
  message_key: string;
  detail: Record<string, string>;
}

export interface User {
  id?: string;
  name: string;
  display_name: string;
  role: string;
  unix_user: string;
  unix_uid: number;
  state: string;
  created_at: string;
  disabled_at: string | null;
}

/** TeamMember is the limited directory entry visible to signed-in members. */
export interface TeamMember {
  id: string;
  display_name: string;
}

export interface UserSpec {
  client_id?: string;
  name: string;
  display_name: string;
  role: string;
}

export interface Device {
  id?: string;
  user_id?: string;
  name: string;
  kind: string;
  current: boolean;
  created_at: string;
  expires_at: string;
  revoked_at: string | null;
}

export interface DeviceInfo {
  name: string;
  kind: string;
}

export interface PairResult {
  device: Device;
  expires_at: string;
}

export interface Invite {
  code: string;
  expires_at: string;
}

export interface RunLimits {
  max_minutes: number;
  max_tool_calls: number;
}

export interface Policy {
  allowed_sources: string[];
  allowed_models: string[];
  max_concurrent_runs: number;
  run_limits: RunLimits;
}

export interface PolicyPatch {
  allowed_sources: string[] | null;
  allowed_models: string[] | null;
  max_concurrent_runs: number | null;
  run_limits: RunLimits | null;
}

export interface UsageRecord {
  receipt_id?: string;
  user_id?: string;
  bot_id?: string;
  source: string;
  model: string;
  purpose: string;
  runs: number;
  run_seconds: number;
  tokens_in: number;
  tokens_out: number;
}

export interface Bot {
  id?: string;
  owner_id?: string;
  name: string;
  kind: string;
  model: string;
  engine_pref: string;
  credential_pref: string;
  instruction_version: string;
  tools: string[];
  skills: string[];
  created_at: string;
}

export interface Room {
  id?: string;
  owner_id?: string;
  kind: string;
  title: string;
  lead_bot_id?: string;
  workspace_version: string;
  last_seq: number;
  last_message: RoomLastMessage | null;
  bot_name: string;
  active_run: RoomActiveRun | null;
}

/** RoomLastMessage 是房間投影中的最後一則可見訊息摘要；Preview 是純文字且不超過 140 字。 */
export interface RoomLastMessage {
  id: string;
  author_kind: string;
  preview: string;
  created_at: string;
}

/** RoomActiveRun 是房間目前的活動執行摘要；狀態使用既有 RunState 列舉。 */
export interface RoomActiveRun {
  id: string;
  status: RunState;
}

export interface Message {
  id?: string;
  owner_user_id?: string;
  room_id?: string;
  client_id?: string;
  author_kind: string;
  author_id?: string;
  kind: string;
  text: string;
  run_id?: string;
  workspace_version: string;
  seq: number;
  created_at: string;
}

export interface NewMessage {
  client_id?: string;
  text: string;
  workspace_version: string;
}

export interface Run {
  id?: string;
  owner_user_id?: string;
  bot_id?: string;
  room_id?: string;
  trigger_message_id?: string;
  input_snapshot_id?: string;
  current_attempt_id?: string;
  final_message_id?: string;
  error_code: string;
  trigger_seq: number;
  state: RunState;
  resume_available: boolean;
}

export interface ResumeIntent {
  client_id?: string;
  expected_attempt_id?: string;
  allow_fresh_attempt: boolean;
}

export interface InputPart {
  kind: string;
  text: string;
}

export interface FixedTokens {
  rules: number;
  catalog: number;
  tools: number;
  skills: number;
  total: number;
}

export interface Bundle {
  instruction_files: Record<string, string>;
  append_prompt: string;
  input: InputPart[];
  skill_dirs: string[];
  fixed_tokens: FixedTokens;
}

export interface Snapshot {
  id?: string;
  owner_user_id?: string;
  run_id?: string;
  trigger_message_id?: string;
  workspace_version: string;
  bot_version: string;
  instruction_version: string;
  from_seq: number;
  to_seq: number;
  bundle: Bundle;
}

export interface FileEntry {
  path: string;
  name: string;
  area: string;
  sha256: string;
  workspace_version: string;
  size: number;
  mtime: string;
}

export interface FileHash {
  name: string;
  sha256: string;
  size: number;
}

export interface Workspace {
  version: string;
  owner_user_id?: string;
  manifest_sha256: string;
}

export interface RequestSpec {
  client_id?: string;
  owner_user_id?: string;
  description: string;
  reason: string;
  source_run_id?: string;
  paths: string[];
}

export interface AccessRequest {
  id?: string;
  requester_user_id?: string;
  requester_name: string;
  owner_user_id?: string;
  owner_name: string;
  description: string;
  reason: string;
  source_run_id?: string;
  state: string;
  delivery_id?: string;
  paths: string[];
  created_at: string;
  expires_at: string;
  delivery: Delivery | null;
}

export interface Decision {
  client_id?: string;
  mode: string;
  approve: boolean;
  selection: string[];
}

export interface Delivery {
  id?: string;
  request_id?: string;
  from_user_id?: string;
  to_user_id?: string;
  files: FileHash[];
  published_at: string | null;
}

export interface Receipt {
  id?: string;
  actor_kind: string;
  actor_user_id?: string;
  actor_bot_id?: string;
  target_user_id?: string;
  action: string;
  target_ref: string;
  ts: string;
  detail_json: unknown;
}

export interface Credential {
  id?: string;
  user_id?: string;
  kind: string;
  label: string;
  status: string;
}

export interface LoginSession {
  id?: string;
  user_id?: string;
  url: string;
  state: string;
  expires_at: string;
}

/**
 * EngineEvent 是各引擎轉接器共用的正規化事件。每種事件只序列化
 * contracts/engine-events.md 為該事件定義的欄位（見 engine_json.go）。
 */
export interface EngineEvent {
  type: string;
  session_id?: string;
  text?: string;
  call_id?: string;
  name?: string;
  category?: string;
  input_summary?: string;
  output_summary?: string;
  output_ref?: string;
  approval_id?: string;
  level?: string;
  status?: string;
  final_text?: string;
  code?: string;
  message?: string;
  input?: unknown;
  paths?: string[];
  ok?: boolean;
  retryable?: boolean;
  tokens_in?: number;
  tokens_out?: number;
  cached_in?: number;
}

export interface AttemptEvent {
  run_id?: string;
  attempt_id?: string;
  seq: number;
  event: EngineEvent;
}

export interface StreamLine {
  type: string;
  resource: string;
  run_id?: string;
  attempt_id?: string;
  text: string;
  seq: number;
}

export interface Health {
  state: string;
  helper: string;
  engine: string;
  tailnet: string;
  sessiond: string;
}

/** Items 是所有 HTTP 列表回應的固定外層：{"items":[...]}。 */
export interface Items<T> {
  items: T[];
}

/** MeResponse 是 GET /me 的固定回應形狀。 */
export interface MeResponse {
  user: User;
  policy: Policy;
  min_client_version: string;
}

/** MessageAck 是 POST /rooms/{id}/messages 提交後的固定回應形狀。 */
export interface MessageAck {
  id?: string;
  seq: number;
}

/** ErrorResponse 是所有 HTTP 錯誤的固定外層：{"error":Error}。 */
export interface ErrorResponse {
  error: Error | null;
}
