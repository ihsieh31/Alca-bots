CREATE TABLE orchestrator_task_batches (
    id TEXT PRIMARY KEY,
    owner_user_id TEXT NOT NULL,
    parent_run_id TEXT NOT NULL,
    dispatch_key TEXT NOT NULL,
    request_hash TEXT NOT NULL,
    ready_at TEXT,
    consumed_at TEXT,
    UNIQUE(owner_user_id,id),
    UNIQUE(owner_user_id,parent_run_id,dispatch_key),
    FOREIGN KEY(owner_user_id,parent_run_id) REFERENCES orchestrator_runs(owner_user_id,id)
);

CREATE INDEX orchestrator_pending_task_summaries
    ON orchestrator_task_batches(owner_user_id,ready_at,id)
    WHERE ready_at IS NOT NULL AND consumed_at IS NULL;

CREATE TABLE orchestrator_tasks (
    id TEXT PRIMARY KEY,
    owner_user_id TEXT NOT NULL,
    batch_id TEXT NOT NULL,
    position INTEGER NOT NULL CHECK(position >= 0),
    assignee_bot_id TEXT NOT NULL,
    instruction TEXT NOT NULL,
    state TEXT NOT NULL CHECK(state IN('queued','running','completed','failed','cancelled')),
    child_run_id TEXT,
    result_message_id TEXT NOT NULL DEFAULT '',
    error_code TEXT NOT NULL DEFAULT '',
    UNIQUE(batch_id,position),
    UNIQUE(owner_user_id,child_run_id),
    FOREIGN KEY(owner_user_id,batch_id) REFERENCES orchestrator_task_batches(owner_user_id,id),
    FOREIGN KEY(owner_user_id,child_run_id) REFERENCES orchestrator_runs(owner_user_id,id)
);

CREATE TABLE orchestrator_handoffs (
    owner_user_id TEXT NOT NULL,
    source_run_id TEXT NOT NULL,
    source_message_id TEXT NOT NULL,
    source_seq INTEGER NOT NULL,
    targets_json TEXT NOT NULL,
    halt_reason TEXT NOT NULL DEFAULT '',
    PRIMARY KEY(owner_user_id,source_run_id),
    UNIQUE(owner_user_id,source_message_id),
    FOREIGN KEY(owner_user_id,source_run_id) REFERENCES orchestrator_runs(owner_user_id,id)
);

CREATE TABLE orchestrator_handoff_runs (
    owner_user_id TEXT NOT NULL,
    source_run_id TEXT NOT NULL,
    child_run_id TEXT NOT NULL,
    root_run_id TEXT NOT NULL,
    position INTEGER NOT NULL CHECK(position >= 0),
    hop INTEGER NOT NULL CHECK(hop > 0),
    PRIMARY KEY(owner_user_id,child_run_id),
    UNIQUE(owner_user_id,source_run_id,position),
    FOREIGN KEY(owner_user_id,source_run_id) REFERENCES orchestrator_handoffs(owner_user_id,source_run_id),
    FOREIGN KEY(owner_user_id,child_run_id) REFERENCES orchestrator_runs(owner_user_id,id),
    FOREIGN KEY(owner_user_id,root_run_id) REFERENCES orchestrator_runs(owner_user_id,id)
);
CREATE INDEX orchestrator_handoff_root ON orchestrator_handoff_runs(owner_user_id,root_run_id);
