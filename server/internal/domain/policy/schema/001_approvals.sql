CREATE TABLE policy_approvals (
  id TEXT PRIMARY KEY,
  user_id TEXT NOT NULL,
  run_id TEXT NOT NULL,
  action_id TEXT NOT NULL,
  kind TEXT NOT NULL,
  fingerprint TEXT NOT NULL CHECK (length(fingerprint) = 64),
  summary TEXT NOT NULL,
  state TEXT NOT NULL CHECK (state IN ('pending','approved','denied','expired','claimed','completed','unknown')),
  created_at_ms INTEGER NOT NULL,
  expires_at_ms INTEGER NOT NULL,
  decided_by_device TEXT NOT NULL DEFAULT '',
  claim_key TEXT NOT NULL DEFAULT '',
  UNIQUE (user_id, run_id, action_id),
  CHECK (expires_at_ms >= created_at_ms),
  CHECK (state NOT IN ('approved','denied','claimed','completed','unknown') OR decided_by_device <> ''),
  CHECK (
    (state IN ('claimed','completed','unknown') AND claim_key <> '') OR
    (state IN ('pending','approved','denied','expired') AND claim_key = '')
  )
);
