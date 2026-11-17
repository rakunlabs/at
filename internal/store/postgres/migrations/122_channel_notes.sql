-- Channel notes: a Markdown document per channel (its "AGENTS.md") that
-- every agent answering in the channel reads, and that members and agents
-- can update. version increments on every write so editors can detect a
-- concurrent change.
CREATE TABLE ${TABLE_PREFIX}channel_notes (
    channel_id TEXT PRIMARY KEY REFERENCES ${TABLE_PREFIX}channels(id) ON DELETE CASCADE,
    workspace_id TEXT NOT NULL REFERENCES ${TABLE_PREFIX}workspaces(id) ON DELETE CASCADE,
    content TEXT NOT NULL DEFAULT '',
    version BIGINT NOT NULL DEFAULT 0,
    updated_by_kind TEXT NOT NULL DEFAULT '',
    updated_by_id TEXT NOT NULL DEFAULT '',
    updated_at TIMESTAMPTZ NOT NULL DEFAULT clock_timestamp()
);
CREATE INDEX ${TABLE_PREFIX}channel_notes_workspace ON ${TABLE_PREFIX}channel_notes(workspace_id);
