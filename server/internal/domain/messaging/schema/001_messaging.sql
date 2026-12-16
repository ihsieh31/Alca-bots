CREATE TABLE messaging_rooms(
	id TEXT PRIMARY KEY,
	owner_id TEXT NOT NULL,
	kind TEXT NOT NULL,
	title TEXT NOT NULL,
	lead_bot_id TEXT NOT NULL,
	parent_room_id TEXT,
	task_id TEXT,
	workspace_version TEXT NOT NULL,
	last_seq INTEGER NOT NULL DEFAULT 0,
	created_at TEXT NOT NULL,
	archived_at TEXT,
	client_id TEXT NOT NULL,
	request_hash TEXT NOT NULL,
	UNIQUE(owner_id, client_id),
	UNIQUE(owner_id, id)
);

CREATE TABLE messaging_room_members(
	owner_user_id TEXT,
	room_id TEXT,
	member_kind TEXT,
	member_id TEXT,
	joined_at TEXT NOT NULL,
	PRIMARY KEY(owner_user_id, room_id, member_kind, member_id),
	FOREIGN KEY(owner_user_id, room_id) REFERENCES messaging_rooms(owner_id, id)
);

CREATE TABLE messaging_messages(
	id TEXT PRIMARY KEY,
	owner_user_id TEXT NOT NULL,
	room_id TEXT NOT NULL,
	seq INTEGER NOT NULL,
	client_id TEXT NOT NULL,
	author_kind TEXT NOT NULL,
	author_id TEXT NOT NULL,
	kind TEXT NOT NULL,
	body_json TEXT NOT NULL,
	mentions_json TEXT NOT NULL,
	run_id TEXT,
	chain_id TEXT,
	workspace_version TEXT NOT NULL,
	request_hash TEXT NOT NULL,
	created_at TEXT NOT NULL,
	edited_at TEXT,
	UNIQUE(room_id, seq),
	UNIQUE(owner_user_id, room_id, client_id),
	FOREIGN KEY(owner_user_id, room_id) REFERENCES messaging_rooms(owner_id, id)
);
