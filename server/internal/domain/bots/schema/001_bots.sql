CREATE TABLE bots_bots(
	id TEXT PRIMARY KEY,
	owner_id TEXT NOT NULL,
	name TEXT NOT NULL,
	kind TEXT NOT NULL CHECK(kind IN('main','worker')),
	avatar TEXT NOT NULL,
	specialty TEXT NOT NULL,
	model TEXT NOT NULL,
	engine_pref TEXT NOT NULL,
	credential_pref TEXT NOT NULL,
	tools_json TEXT NOT NULL,
	skills_json TEXT NOT NULL,
	instruction_version TEXT NOT NULL,
	created_at TEXT NOT NULL,
	archived_at TEXT,
	UNIQUE(owner_id, id)
);
CREATE UNIQUE INDEX bots_one_active_main ON bots_bots(owner_id) WHERE kind = 'main' AND archived_at IS NULL;
