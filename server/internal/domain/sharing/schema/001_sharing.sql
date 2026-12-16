CREATE TABLE sharing_access_requests(
	id TEXT PRIMARY KEY,
	client_id TEXT NOT NULL,
	requester_user_id TEXT NOT NULL,
	requester_bot_id TEXT,
	owner_user_id TEXT NOT NULL,
	description TEXT NOT NULL,
	paths_json TEXT NOT NULL,
	reason TEXT NOT NULL,
	source_run_id TEXT,
	state TEXT NOT NULL CHECK(state IN('pending','approved','denied','expired','cancelled')),
	decided_at TEXT,
	grant_id TEXT,
	created_at TEXT NOT NULL,
	expires_at TEXT NOT NULL,
	request_hash TEXT NOT NULL,
	decision_key TEXT,
	decision_hash TEXT,
	delivery_id TEXT,
	UNIQUE(requester_user_id, client_id)
);

CREATE TABLE sharing_deliveries(
	id TEXT PRIMARY KEY,
	request_id TEXT NOT NULL UNIQUE,
	from_user_id TEXT NOT NULL,
	to_user_id TEXT NOT NULL,
	files_json TEXT NOT NULL,
	published_at TEXT,
	FOREIGN KEY(request_id) REFERENCES sharing_access_requests(id)
);

CREATE TABLE sharing_access_receipts(
	id TEXT PRIMARY KEY,
	request_id TEXT NOT NULL,
	delivery_id TEXT,
	kind TEXT NOT NULL,
	actor_user_id TEXT NOT NULL,
	target_user_id TEXT NOT NULL,
	ts TEXT NOT NULL,
	payload_json TEXT NOT NULL,
	FOREIGN KEY(request_id) REFERENCES sharing_access_requests(id)
);
