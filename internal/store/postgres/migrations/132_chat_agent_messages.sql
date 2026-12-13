-- Chats activity: when a background run last finished and when the person
-- last opened the conversation, so the list can mark finished, unread runs.
ALTER TABLE ${TABLE_PREFIX}playground_conversations
    ADD COLUMN last_run_finished_at TIMESTAMPTZ,
    ADD COLUMN last_seen_at TIMESTAMPTZ;

-- Agent messages between one owner's chats working on the same Developer
-- Space project. delivered_at is set when the recipient's turn takes them.
CREATE TABLE ${TABLE_PREFIX}chat_agent_messages (
    id TEXT PRIMARY KEY,
    owner_user_id TEXT NOT NULL CHECK (owner_user_id <> ''),
    from_conversation_id TEXT REFERENCES ${TABLE_PREFIX}playground_conversations(id) ON DELETE SET NULL,
    from_title TEXT NOT NULL DEFAULT '',
    to_conversation_id TEXT NOT NULL REFERENCES ${TABLE_PREFIX}playground_conversations(id) ON DELETE CASCADE,
    body TEXT NOT NULL,
    created_at TIMESTAMPTZ NOT NULL DEFAULT clock_timestamp(),
    delivered_at TIMESTAMPTZ
);
CREATE INDEX ON ${TABLE_PREFIX}chat_agent_messages (to_conversation_id, created_at) WHERE delivered_at IS NULL;
CREATE INDEX ON ${TABLE_PREFIX}chat_agent_messages (owner_user_id) WHERE delivered_at IS NULL;
CREATE INDEX ON ${TABLE_PREFIX}chat_agent_messages (from_conversation_id, created_at);
