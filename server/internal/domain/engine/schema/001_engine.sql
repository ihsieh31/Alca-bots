CREATE TABLE engine_sessions(
	owner_user_id TEXT,
	bot_id TEXT,
	room_id TEXT,
	engine TEXT NOT NULL,
	credential_source TEXT NOT NULL,
	session_id TEXT NOT NULL,
	updated_at TEXT NOT NULL,
	PRIMARY KEY(owner_user_id, bot_id, room_id)
);

CREATE TABLE engine_checkpoints(
	owner_user_id TEXT,
	run_id TEXT,
	attempt_id TEXT,
	snapshot_id TEXT NOT NULL,
	workspace_version TEXT NOT NULL,
	session_id TEXT NOT NULL,
	confirmed INTEGER NOT NULL,
	PRIMARY KEY(owner_user_id, run_id, attempt_id)
);
