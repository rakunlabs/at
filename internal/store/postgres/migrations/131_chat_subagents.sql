-- Chats subagents: child runs a Chats turn starts through the `subagent`
-- tool. The run row is what the parent waits for and what the reader opens to
-- watch the child; events are the child's steps (text, tool calls, results)
-- in order. history keeps the child's transcript so a later call can continue
-- it. conversation_id is NULL for runs started from an unsaved chat.
CREATE TABLE ${TABLE_PREFIX}chat_subagent_runs (
    id TEXT PRIMARY KEY,
    workspace_id TEXT NOT NULL REFERENCES ${TABLE_PREFIX}workspaces(id) ON DELETE CASCADE,
    owner_user_id TEXT NOT NULL REFERENCES ${TABLE_PREFIX}auth_users(id) ON DELETE CASCADE,
    conversation_id TEXT REFERENCES ${TABLE_PREFIX}playground_conversations(id) ON DELETE CASCADE,
    continues_run_id TEXT NOT NULL DEFAULT '',
    agent_id TEXT NOT NULL DEFAULT '',
    agent_name TEXT NOT NULL,
    description TEXT NOT NULL DEFAULT '',
    task TEXT NOT NULL DEFAULT '',
    model TEXT NOT NULL DEFAULT '',
    status TEXT NOT NULL DEFAULT 'queued',
    result TEXT NOT NULL DEFAULT '',
    error TEXT NOT NULL DEFAULT '',
    artifacts JSONB NOT NULL DEFAULT '[]',
    artifacts_note TEXT NOT NULL DEFAULT '',
    trace_id TEXT NOT NULL DEFAULT '',
    parent_trace_id TEXT NOT NULL DEFAULT '',
    history JSONB,
    event_count INTEGER NOT NULL DEFAULT 0,
    -- One line on what the run is doing now ("read_file src/x.go").
    activity TEXT NOT NULL DEFAULT '',
    cancel_requested BOOLEAN NOT NULL DEFAULT FALSE,
    -- The parent conversation has received this run's final report.
    reported BOOLEAN NOT NULL DEFAULT FALSE,
    created_at TIMESTAMPTZ NOT NULL DEFAULT clock_timestamp(),
    started_at TIMESTAMPTZ,
    completed_at TIMESTAMPTZ,
    heartbeat_at TIMESTAMPTZ NOT NULL DEFAULT clock_timestamp()
);
CREATE INDEX ON ${TABLE_PREFIX}chat_subagent_runs (owner_user_id, workspace_id, created_at);
CREATE INDEX ON ${TABLE_PREFIX}chat_subagent_runs (conversation_id) WHERE conversation_id IS NOT NULL;

CREATE TABLE ${TABLE_PREFIX}chat_subagent_events (
    run_id TEXT NOT NULL REFERENCES ${TABLE_PREFIX}chat_subagent_runs(id) ON DELETE CASCADE,
    seq INTEGER NOT NULL,
    kind TEXT NOT NULL,
    data JSONB NOT NULL DEFAULT '{}',
    created_at TIMESTAMPTZ NOT NULL DEFAULT clock_timestamp(),
    PRIMARY KEY (run_id, seq)
);
