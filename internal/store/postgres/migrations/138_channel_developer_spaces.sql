-- The Developer Spaces a person's channel runs use: space is the one the
-- dev_* tools default to ('' = the person's default space), spaces the
-- further ones the model may address with the tools' space argument. Kept on
-- the channel-level row (thread_root_id ''), so every thread uses them.
ALTER TABLE ${TABLE_PREFIX}channel_developer_state
    ADD COLUMN space TEXT NOT NULL DEFAULT '',
    ADD COLUMN spaces JSONB NOT NULL DEFAULT '[]';
