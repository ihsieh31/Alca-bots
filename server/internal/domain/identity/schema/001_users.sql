CREATE TABLE identity_users(
	id TEXT PRIMARY KEY,
	name TEXT NOT NULL UNIQUE,
	display_name TEXT NOT NULL,
	role TEXT NOT NULL CHECK(role IN('owner','admin','member')),
	unix_user TEXT NOT NULL UNIQUE,
	unix_uid INTEGER UNIQUE,
	state TEXT NOT NULL CHECK(state IN('provisioning','active','disabled')),
	created_at TEXT NOT NULL,
	disabled_at TEXT,
	client_id TEXT NOT NULL,
	created_by TEXT NOT NULL,
	request_hash TEXT NOT NULL,
	disable_pending INTEGER NOT NULL DEFAULT 0,
	UNIQUE(created_by, client_id)
);
CREATE UNIQUE INDEX identity_one_owner ON identity_users((1)) WHERE role = 'owner';
CREATE UNIQUE INDEX identity_active_unix_uid ON identity_users(unix_uid) WHERE unix_uid IS NOT NULL;
CREATE INDEX identity_pending_disables ON identity_users(state, disable_pending);

CREATE TABLE identity_receipts(
	id TEXT PRIMARY KEY,
	actor_user_id TEXT NOT NULL,
	target_user_id TEXT NOT NULL,
	payload_json TEXT NOT NULL
);
CREATE INDEX identity_receipts_cursor ON identity_receipts(id);
