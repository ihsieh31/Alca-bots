CREATE TABLE policy_approval_receipts (
  seq INTEGER PRIMARY KEY AUTOINCREMENT,
  receipt_id TEXT NOT NULL UNIQUE,
  approval_id TEXT NOT NULL REFERENCES policy_approvals(id),
  occurred_at_ms INTEGER NOT NULL,
  actor_kind TEXT NOT NULL CHECK (actor_kind IN ('user','system')),
  user_id TEXT NOT NULL,
  action TEXT NOT NULL,
  state TEXT NOT NULL CHECK (state IN ('pending','approved','denied','expired','claimed','completed','unknown'))
);

CREATE INDEX policy_approval_pending_by_owner
  ON policy_approvals(user_id, expires_at_ms, id) WHERE state = 'pending';
