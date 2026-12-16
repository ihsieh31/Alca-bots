CREATE TABLE files_delivery_stages(
	request_id TEXT PRIMARY KEY,
	from_user_id TEXT NOT NULL,
	to_user_id TEXT NOT NULL,
	selection_hash TEXT NOT NULL,
	files_json TEXT NOT NULL,
	state TEXT NOT NULL CHECK(state IN('staged','published')),
	created_at TEXT NOT NULL,
	UNIQUE(to_user_id, request_id)
);
