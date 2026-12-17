CREATE TABLE sharing_file_grants (
    id TEXT PRIMARY KEY,
    request_id TEXT NOT NULL UNIQUE REFERENCES sharing_access_requests(id),
    owner_user_id TEXT NOT NULL,
    grantee_user_id TEXT NOT NULL,
    scope_paths_json TEXT NOT NULL,
    mode TEXT NOT NULL CHECK (mode IN ('until', 'standing')),
    expires_unix INTEGER,
    created_unix INTEGER NOT NULL,
    revoked_unix INTEGER,
    CHECK ((mode = 'until' AND expires_unix > created_unix) OR
           (mode = 'standing' AND expires_unix IS NULL))
);
