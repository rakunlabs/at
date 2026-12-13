-- Messages the person wrote while a background run answered the
-- conversation. The run takes them at its next step; if it ends first, the
-- server starts the next run for them, so they are answered with the page
-- closed. delivered_at is set when a run claims them.
CREATE TABLE ${TABLE_PREFIX}chat_queued_messages (
    id TEXT PRIMARY KEY,
    owner_user_id TEXT NOT NULL CHECK (owner_user_id <> ''),
    conversation_id TEXT NOT NULL REFERENCES ${TABLE_PREFIX}playground_conversations(id) ON DELETE CASCADE,
    content TEXT NOT NULL,
    created_at TIMESTAMPTZ NOT NULL DEFAULT clock_timestamp(),
    delivered_at TIMESTAMPTZ
);
CREATE INDEX ON ${TABLE_PREFIX}chat_queued_messages (conversation_id, created_at) WHERE delivered_at IS NULL;
