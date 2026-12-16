CREATE TABLE governance_policies(
	scope TEXT CHECK(scope IN('org','user')),
	user_id TEXT NOT NULL,
	json TEXT NOT NULL,
	updated_by TEXT NOT NULL,
	updated_at TEXT NOT NULL,
	PRIMARY KEY(scope, user_id),
	CHECK((scope='org' AND user_id='') OR (scope='user' AND user_id<>''))
);

CREATE TABLE governance_usage(
	day TEXT,
	user_id TEXT,
	bot_id TEXT,
	credential_source TEXT,
	model TEXT,
	purpose TEXT,
	tokens_in INTEGER NOT NULL,
	tokens_out INTEGER NOT NULL,
	cost_usd INTEGER NOT NULL DEFAULT 0,
	runs INTEGER NOT NULL,
	run_seconds INTEGER NOT NULL,
	PRIMARY KEY(day, user_id, bot_id, credential_source, model, purpose)
);

CREATE TABLE governance_usage_receipts(
	receipt_id TEXT PRIMARY KEY,
	user_id TEXT NOT NULL,
	bot_id TEXT NOT NULL,
	payload_json TEXT NOT NULL
);

CREATE TABLE governance_receipts(
	id TEXT PRIMARY KEY,
	target_user_id TEXT NOT NULL,
	payload_json TEXT NOT NULL
);
