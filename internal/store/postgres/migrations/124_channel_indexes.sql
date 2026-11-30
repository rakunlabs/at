-- Indexes for channel cascades, workspace deletion and the hourly file
-- sweep, which otherwise scan whole tables.
CREATE INDEX IF NOT EXISTS ${TABLE_PREFIX}channel_files_channel ON ${TABLE_PREFIX}channel_files(channel_id);
CREATE INDEX IF NOT EXISTS ${TABLE_PREFIX}channel_approvals_channel ON ${TABLE_PREFIX}channel_approvals(channel_id);
CREATE INDEX IF NOT EXISTS ${TABLE_PREFIX}channel_reactions_workspace ON ${TABLE_PREFIX}channel_reactions(workspace_id);
CREATE INDEX IF NOT EXISTS ${TABLE_PREFIX}channel_messages_deleted
    ON ${TABLE_PREFIX}channel_messages(id) WHERE deleted_at IS NOT NULL;
CREATE INDEX IF NOT EXISTS ${TABLE_PREFIX}channel_messages_channel_id
    ON ${TABLE_PREFIX}channel_messages(channel_id, id);
