CREATE TABLE audit_log (
	id             INTEGER PRIMARY KEY AUTOINCREMENT,
	receipt_id     TEXT NOT NULL UNIQUE,
	ts             TEXT NOT NULL,
	actor_kind     TEXT NOT NULL,
	actor_user_id  TEXT NOT NULL,
	actor_bot_id   TEXT NOT NULL,
	action         TEXT NOT NULL,
	target_user_id TEXT NOT NULL,
	target_ref     TEXT NOT NULL,
	detail_json    TEXT NOT NULL,
	prev_hash      TEXT NOT NULL,
	hash           TEXT NOT NULL
);

CREATE INDEX audit_log_target_id_idx ON audit_log(target_user_id, id);
