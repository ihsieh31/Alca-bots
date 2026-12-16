CREATE TABLE files_file_index(
	user_id TEXT NOT NULL,
	path TEXT NOT NULL,
	size INTEGER NOT NULL,
	mtime TEXT NOT NULL,
	sha256 TEXT NOT NULL,
	area TEXT NOT NULL,
	indexed_at TEXT NOT NULL,
	PRIMARY KEY(user_id, path),
	CHECK(area IN('workspace','library_private','library_team','inbox'))
);

CREATE TABLE files_workspace_versions(
	version TEXT NOT NULL,
	owner_user_id TEXT NOT NULL,
	logical_path TEXT NOT NULL,
	manifest_sha256 TEXT NOT NULL,
	manifest_json TEXT NOT NULL,
	created_at TEXT NOT NULL,
	PRIMARY KEY(owner_user_id, version),
	CHECK(length(logical_path) > 0 AND length(manifest_sha256) > 0 AND length(manifest_json) > 0 AND length(created_at) > 0)
);
