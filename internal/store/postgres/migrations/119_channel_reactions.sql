-- Emoji reactions on channel messages: one row per message, emoji and
-- person. channel_messages.reactions holds the aggregated display copy
-- ([{emoji, count, users}]) so timelines need no extra query.
CREATE TABLE ${TABLE_PREFIX}channel_reactions (
    message_id TEXT NOT NULL REFERENCES ${TABLE_PREFIX}channel_messages(id) ON DELETE CASCADE,
    workspace_id TEXT NOT NULL REFERENCES ${TABLE_PREFIX}workspaces(id) ON DELETE CASCADE,
    user_id TEXT NOT NULL,
    emoji TEXT NOT NULL CHECK (emoji <> '' AND length(emoji) <= 64),
    created_at TIMESTAMPTZ NOT NULL DEFAULT clock_timestamp(),
    PRIMARY KEY (message_id, emoji, user_id)
);

ALTER TABLE ${TABLE_PREFIX}channel_messages
    ADD COLUMN reactions JSONB NOT NULL DEFAULT '[]';
