-- Team channels: shared conversations inside a workspace whose members are
-- accounts and agents. Message IDs are ULIDs, so id order is creation order
-- and doubles as the pagination cursor and the per-member read position.
CREATE TABLE ${TABLE_PREFIX}channels (
    id TEXT PRIMARY KEY,
    workspace_id TEXT NOT NULL REFERENCES ${TABLE_PREFIX}workspaces(id) ON DELETE CASCADE,
    kind TEXT NOT NULL CHECK (kind IN ('public', 'private', 'dm')),
    name TEXT NOT NULL DEFAULT '',
    topic TEXT NOT NULL DEFAULT '' CHECK (length(topic) <= 1024),
    dm_key TEXT NOT NULL DEFAULT '',
    created_by TEXT NOT NULL DEFAULT '',
    created_at TIMESTAMPTZ NOT NULL DEFAULT clock_timestamp(),
    updated_at TIMESTAMPTZ NOT NULL DEFAULT clock_timestamp(),
    archived_at TIMESTAMPTZ,
    CHECK ((kind = 'dm' AND dm_key <> '') OR (kind <> 'dm' AND name ~ '^[a-z0-9][a-z0-9._-]{0,79}$'))
);
CREATE UNIQUE INDEX ${TABLE_PREFIX}channels_workspace_name
    ON ${TABLE_PREFIX}channels(workspace_id, lower(name)) WHERE kind <> 'dm';
CREATE UNIQUE INDEX ${TABLE_PREFIX}channels_workspace_dm
    ON ${TABLE_PREFIX}channels(workspace_id, dm_key) WHERE kind = 'dm';

CREATE TABLE ${TABLE_PREFIX}channel_members (
    channel_id TEXT NOT NULL REFERENCES ${TABLE_PREFIX}channels(id) ON DELETE CASCADE,
    workspace_id TEXT NOT NULL REFERENCES ${TABLE_PREFIX}workspaces(id) ON DELETE CASCADE,
    member_kind TEXT NOT NULL CHECK (member_kind IN ('user', 'agent')),
    member_id TEXT NOT NULL CHECK (member_id <> ''),
    role TEXT NOT NULL DEFAULT 'member' CHECK (role IN ('owner', 'member')),
    -- Agents only: answer messages nobody mentioned when the router picks it.
    auto_reply BOOLEAN NOT NULL DEFAULT FALSE,
    last_read_message_id TEXT NOT NULL DEFAULT '',
    added_by TEXT NOT NULL DEFAULT '',
    joined_at TIMESTAMPTZ NOT NULL DEFAULT clock_timestamp(),
    PRIMARY KEY (channel_id, member_kind, member_id)
);
CREATE INDEX ${TABLE_PREFIX}channel_members_member
    ON ${TABLE_PREFIX}channel_members(workspace_id, member_kind, member_id);

CREATE TABLE ${TABLE_PREFIX}channel_messages (
    id TEXT PRIMARY KEY,
    channel_id TEXT NOT NULL REFERENCES ${TABLE_PREFIX}channels(id) ON DELETE CASCADE,
    workspace_id TEXT NOT NULL REFERENCES ${TABLE_PREFIX}workspaces(id) ON DELETE CASCADE,
    thread_root_id TEXT REFERENCES ${TABLE_PREFIX}channel_messages(id) ON DELETE CASCADE,
    author_kind TEXT NOT NULL CHECK (author_kind IN ('user', 'agent', 'system')),
    author_id TEXT NOT NULL DEFAULT '',
    content TEXT NOT NULL DEFAULT '' CHECK (length(content) <= 65536),
    mentions JSONB NOT NULL DEFAULT '[]',
    -- Mentioned agents the addressee judge read as only referenced (no run).
    referenced JSONB NOT NULL DEFAULT '[]',
    -- How a message nobody mentioned was routed: {by, picked, reason}.
    routing JSONB NOT NULL DEFAULT '{}',
    -- 0 for a person's message, trigger hop + 1 for an agent's answer; bounds
    -- agents waking each other.
    hop INTEGER NOT NULL DEFAULT 0 CHECK (hop >= 0),
    -- running → posted | failed | passed (an agent not called by name that
    -- had nothing to add; hidden in the timeline).
    status TEXT NOT NULL DEFAULT 'posted' CHECK (status IN ('posted', 'running', 'failed', 'passed')),
    error TEXT NOT NULL DEFAULT '',
    run_by_user_id TEXT NOT NULL DEFAULT '',
    run_heartbeat_at TIMESTAMPTZ,
    trace_id TEXT NOT NULL DEFAULT '',
    reply_count INTEGER NOT NULL DEFAULT 0,
    last_reply_at TIMESTAMPTZ,
    created_at TIMESTAMPTZ NOT NULL DEFAULT clock_timestamp(),
    edited_at TIMESTAMPTZ,
    deleted_at TIMESTAMPTZ
);
CREATE INDEX ${TABLE_PREFIX}channel_messages_timeline
    ON ${TABLE_PREFIX}channel_messages(channel_id, id) WHERE thread_root_id IS NULL;
CREATE INDEX ${TABLE_PREFIX}channel_messages_thread
    ON ${TABLE_PREFIX}channel_messages(thread_root_id, id) WHERE thread_root_id IS NOT NULL;
CREATE INDEX ${TABLE_PREFIX}channel_messages_running
    ON ${TABLE_PREFIX}channel_messages(run_heartbeat_at) WHERE status = 'running';

-- Per-workspace channel behaviour. judge_provider names a systemone provider
-- (provider or provider/model) that decides who a message is for; empty turns
-- the judge off and every rule falls back to code.
CREATE TABLE ${TABLE_PREFIX}channel_settings (
    workspace_id TEXT PRIMARY KEY REFERENCES ${TABLE_PREFIX}workspaces(id) ON DELETE CASCADE,
    judge_provider TEXT NOT NULL DEFAULT '' CHECK (length(judge_provider) <= 200),
    router_enabled BOOLEAN NOT NULL DEFAULT TRUE,
    updated_by TEXT NOT NULL DEFAULT '',
    updated_at TIMESTAMPTZ NOT NULL DEFAULT clock_timestamp()
);
-- Inbox lookups: messages mentioning a person, and workspace-wide scans.
CREATE INDEX ${TABLE_PREFIX}channel_messages_mentions
    ON ${TABLE_PREFIX}channel_messages USING GIN (mentions jsonb_path_ops);
CREATE INDEX ${TABLE_PREFIX}channel_messages_workspace
    ON ${TABLE_PREFIX}channel_messages(workspace_id, id);
