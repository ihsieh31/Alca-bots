CREATE TABLE credentials_credentials(
	id TEXT PRIMARY KEY,
	owner TEXT NOT NULL CHECK(owner IN('org','user')),
	user_id TEXT NOT NULL,
	kind TEXT NOT NULL,
	label TEXT NOT NULL,
	vault_ref TEXT NOT NULL,
	status TEXT NOT NULL CHECK(status IN('active','expired','error')),
	created_at TEXT NOT NULL,
	last_used_at TEXT,
	last_checked_at TEXT,
	UNIQUE(user_id, id)
);

CREATE TABLE credentials_logins(
	id TEXT PRIMARY KEY,
	owner_user_id TEXT NOT NULL,
	kind TEXT NOT NULL,
	state TEXT NOT NULL,
	expires_at TEXT NOT NULL,
	credential_id TEXT
);

CREATE TABLE credentials_receipts(
	id TEXT PRIMARY KEY,
	target_user_id TEXT NOT NULL,
	payload_json TEXT NOT NULL
);
CREATE INDEX credentials_receipts_cursor ON credentials_receipts(id);
