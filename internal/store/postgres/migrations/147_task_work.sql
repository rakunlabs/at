-- Work on a task: what "done" means, the stages it goes through and their
-- evidence. data holds the specification, stages and deliverable and is
-- written by the run that holds run_id, or by the owner while nothing runs.
-- notes are the owner's messages to a running agent, so they are separate.
CREATE TABLE ${TABLE_PREFIX}task_work (
    task_id TEXT PRIMARY KEY REFERENCES ${TABLE_PREFIX}tasks(id) ON DELETE CASCADE,
    workspace_id TEXT NOT NULL REFERENCES ${TABLE_PREFIX}workspaces(id) ON DELETE CASCADE,
    owner_user_id TEXT NOT NULL,
    status TEXT NOT NULL DEFAULT 'draft' CHECK (status IN ('draft', 'running', 'waiting', 'done', 'cancelled')),
    data JSONB NOT NULL DEFAULT '{}',
    notes JSONB NOT NULL DEFAULT '[]',
    activity TEXT NOT NULL DEFAULT '',
    channel_id TEXT NOT NULL DEFAULT '',
    thread_root_id TEXT NOT NULL DEFAULT '',
    run_id TEXT NOT NULL DEFAULT '',
    provenance_run_id TEXT NOT NULL DEFAULT '',
    heartbeat_at TIMESTAMPTZ,
    cancel_requested BOOLEAN NOT NULL DEFAULT FALSE,
    created_at TIMESTAMPTZ NOT NULL DEFAULT clock_timestamp(),
    updated_at TIMESTAMPTZ NOT NULL DEFAULT clock_timestamp()
);
CREATE INDEX ${TABLE_PREFIX}task_work_workspace ON ${TABLE_PREFIX}task_work(workspace_id, updated_at DESC);
CREATE INDEX ${TABLE_PREFIX}task_work_running ON ${TABLE_PREFIX}task_work(heartbeat_at) WHERE status = 'running';
CREATE INDEX ${TABLE_PREFIX}task_work_thread ON ${TABLE_PREFIX}task_work(channel_id, thread_root_id) WHERE channel_id <> '';
