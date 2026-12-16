CREATE TABLE orchestrator_runs(
	id TEXT PRIMARY KEY,
	owner_user_id TEXT NOT NULL,
	bot_id TEXT NOT NULL,
	room_id TEXT NOT NULL,
	chain_id TEXT,
	task_id TEXT,
	trigger_kind TEXT NOT NULL,
	trigger_ref TEXT NOT NULL,
	trigger_seq INTEGER NOT NULL,
	input_snapshot_id TEXT,
	mode TEXT NOT NULL,
	state TEXT NOT NULL CHECK(state IN('queued','starting','running','waiting_approval','parked','completed','failed','cancelled','interrupted')),
	current_attempt_id TEXT,
	engine TEXT,
	credential_source TEXT,
	engine_session_id TEXT,
	queued_at TEXT NOT NULL,
	started_at TEXT,
	ended_at TEXT,
	tokens_in INTEGER NOT NULL DEFAULT 0,
	tokens_out INTEGER NOT NULL DEFAULT 0,
	cost_usd INTEGER NOT NULL DEFAULT 0,
	error_code TEXT NOT NULL DEFAULT '',
	parked_on TEXT,
	winner TEXT CHECK(winner IN('cancel','final')),
	cancel_requested INTEGER NOT NULL DEFAULT 0,
	final_message_id TEXT,
	UNIQUE(trigger_ref,bot_id),
	UNIQUE(owner_user_id,id)
);

CREATE TABLE orchestrator_room_cursors(
	owner_user_id TEXT,
	room_id TEXT,
	last_seq INTEGER NOT NULL,
	PRIMARY KEY(owner_user_id,room_id)
);

CREATE TABLE orchestrator_run_attempts(
	id TEXT PRIMARY KEY,
	owner_user_id TEXT NOT NULL,
	run_id TEXT NOT NULL,
	n INTEGER NOT NULL,
	worker_member_id TEXT NOT NULL,
	state TEXT NOT NULL,
	started_at TEXT,
	ended_at TEXT,
	resume_key TEXT,
	expected_attempt_id TEXT,
	resume_hash TEXT,
	usage_json TEXT,
	UNIQUE(run_id,n),
	UNIQUE(owner_user_id,run_id,resume_key),
	FOREIGN KEY(owner_user_id,run_id) REFERENCES orchestrator_runs(owner_user_id,id)
);

CREATE TABLE orchestrator_input_snapshots(
	id TEXT PRIMARY KEY,
	owner_user_id TEXT NOT NULL,
	run_id TEXT NOT NULL UNIQUE,
	json TEXT NOT NULL,
	sha256 TEXT NOT NULL,
	created_at TEXT NOT NULL,
	FOREIGN KEY(owner_user_id,run_id) REFERENCES orchestrator_runs(owner_user_id,id)
);

CREATE TABLE orchestrator_finalizations(
	owner_user_id TEXT,
	run_id TEXT,
	attempt_id TEXT NOT NULL,
	text TEXT NOT NULL,
	PRIMARY KEY(owner_user_id,run_id),
	FOREIGN KEY(owner_user_id,run_id) REFERENCES orchestrator_runs(owner_user_id,id)
);
