CREATE TABLE identity_devices(
	id TEXT PRIMARY KEY,
	user_id TEXT NOT NULL,
	name TEXT NOT NULL,
	kind TEXT NOT NULL CHECK(kind IN('mac','pwa')),
	token_hash TEXT NOT NULL UNIQUE,
	ts_node_id TEXT,
	created_at TEXT NOT NULL,
	last_seen_at TEXT NOT NULL,
	expires_at TEXT NOT NULL,
	revoked_at TEXT,
	UNIQUE(user_id,id),
	FOREIGN KEY(user_id) REFERENCES identity_users(id)
);

CREATE TABLE identity_pair_codes(
	code_hash TEXT PRIMARY KEY,
	user_id TEXT NOT NULL,
	purpose TEXT NOT NULL CHECK(purpose IN('invite','add_device')),
	created_by TEXT NOT NULL,
	expires_at TEXT NOT NULL,
	attempts INTEGER NOT NULL,
	used_at TEXT,
	FOREIGN KEY(user_id) REFERENCES identity_users(id)
);

CREATE TABLE identity_pair_attempts(
	attempt_key TEXT PRIMARY KEY,
	failures INTEGER NOT NULL,
	locked_until TEXT,
	expires_at TEXT NOT NULL
);
