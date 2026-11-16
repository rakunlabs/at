-- Developer Space state of a channel conversation: which project the dev_*
-- tools address and the commands the person allowed for the rest of the
-- thread. Keyed per person, because the tools run in the poster's own
-- Developer Space; '' is the timeline of a direct message.
CREATE TABLE ${TABLE_PREFIX}channel_developer_state (
    workspace_id TEXT NOT NULL REFERENCES ${TABLE_PREFIX}workspaces(id) ON DELETE CASCADE,
    channel_id TEXT NOT NULL REFERENCES ${TABLE_PREFIX}channels(id) ON DELETE CASCADE,
    thread_root_id TEXT NOT NULL DEFAULT '',
    user_id TEXT NOT NULL,
    project TEXT NOT NULL DEFAULT '',
    approvals JSONB NOT NULL DEFAULT '[]',
    updated_at TIMESTAMPTZ NOT NULL DEFAULT clock_timestamp(),
    PRIMARY KEY (channel_id, thread_root_id, user_id)
);
CREATE INDEX ${TABLE_PREFIX}channel_developer_state_user
    ON ${TABLE_PREFIX}channel_developer_state(workspace_id, user_id);

-- An approval card may offer a standing grant ("go *") the person can allow
-- for the rest of the thread; remember records that they chose it.
ALTER TABLE ${TABLE_PREFIX}channel_approvals
    ADD COLUMN allow_grant TEXT NOT NULL DEFAULT '',
    ADD COLUMN remember BOOLEAN NOT NULL DEFAULT false;
