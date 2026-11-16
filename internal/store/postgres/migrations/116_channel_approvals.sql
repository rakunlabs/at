-- In-channel approvals: an agent answering in a channel asks the person it
-- runs for before a tool that requires confirmation. The card is the agent's
-- running message (channel_messages.approval holds a display copy); the row
-- here is authoritative. A decision is taken once (pending → approved |
-- denied), bound to the exact tool call by args_hash.
ALTER TABLE ${TABLE_PREFIX}channel_messages
    ADD COLUMN approval JSONB;

CREATE TABLE ${TABLE_PREFIX}channel_approvals (
    id TEXT PRIMARY KEY,
    workspace_id TEXT NOT NULL REFERENCES ${TABLE_PREFIX}workspaces(id) ON DELETE CASCADE,
    channel_id TEXT NOT NULL REFERENCES ${TABLE_PREFIX}channels(id) ON DELETE CASCADE,
    message_id TEXT NOT NULL REFERENCES ${TABLE_PREFIX}channel_messages(id) ON DELETE CASCADE,
    agent_id TEXT NOT NULL,
    run_by_user_id TEXT NOT NULL,
    tool_name TEXT NOT NULL CHECK (tool_name <> ''),
    arguments JSONB NOT NULL DEFAULT '{}',
    args_hash TEXT NOT NULL,
    status TEXT NOT NULL DEFAULT 'pending' CHECK (status IN ('pending', 'approved', 'denied', 'expired', 'cancelled')),
    decided_by TEXT NOT NULL DEFAULT '',
    decided_at TIMESTAMPTZ,
    created_at TIMESTAMPTZ NOT NULL DEFAULT clock_timestamp(),
    expires_at TIMESTAMPTZ NOT NULL
);
CREATE INDEX ${TABLE_PREFIX}channel_approvals_pending_user
    ON ${TABLE_PREFIX}channel_approvals(workspace_id, run_by_user_id) WHERE status = 'pending';
CREATE INDEX ${TABLE_PREFIX}channel_approvals_message
    ON ${TABLE_PREFIX}channel_approvals(message_id);
