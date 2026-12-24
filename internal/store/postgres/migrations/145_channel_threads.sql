-- Threads have their own read position and followers. Agents answer in
-- threads, so one channel-wide position both hid new answers from everyone
-- but the person who asked and marked unopened threads read. A person
-- follows a thread by starting it, replying, being mentioned in it or having
-- an agent answer them there; following = FALSE is an explicit opt-out.
CREATE TABLE ${TABLE_PREFIX}channel_thread_state (
    thread_root_id TEXT NOT NULL REFERENCES ${TABLE_PREFIX}channel_messages(id) ON DELETE CASCADE,
    user_id TEXT NOT NULL,
    channel_id TEXT NOT NULL REFERENCES ${TABLE_PREFIX}channels(id) ON DELETE CASCADE,
    workspace_id TEXT NOT NULL REFERENCES ${TABLE_PREFIX}workspaces(id) ON DELETE CASCADE,
    following BOOLEAN NOT NULL DEFAULT TRUE,
    last_read_message_id TEXT NOT NULL DEFAULT '',
    updated_at TIMESTAMPTZ NOT NULL DEFAULT clock_timestamp(),
    PRIMARY KEY (thread_root_id, user_id)
);
CREATE INDEX ${TABLE_PREFIX}channel_thread_state_user
    ON ${TABLE_PREFIX}channel_thread_state(workspace_id, user_id, channel_id);
CREATE INDEX ${TABLE_PREFIX}channel_thread_state_channel
    ON ${TABLE_PREFIX}channel_thread_state(channel_id);

-- Existing threads: their participants follow them, read up to the
-- channel-wide position they had.
INSERT INTO ${TABLE_PREFIX}channel_thread_state (thread_root_id, user_id, channel_id, workspace_id, last_read_message_id)
SELECT part.root, part.user_id, mem.channel_id, mem.workspace_id, mem.last_read_message_id
FROM (
    SELECT thread_root_id AS root, channel_id, author_id AS user_id
        FROM ${TABLE_PREFIX}channel_messages WHERE thread_root_id IS NOT NULL AND author_kind = 'user'
    UNION
    SELECT id, channel_id, author_id
        FROM ${TABLE_PREFIX}channel_messages WHERE thread_root_id IS NULL AND reply_count > 0 AND author_kind = 'user'
    UNION
    SELECT thread_root_id, channel_id, run_by_user_id
        FROM ${TABLE_PREFIX}channel_messages WHERE thread_root_id IS NOT NULL AND run_by_user_id <> ''
    UNION
    SELECT msg.thread_root_id, msg.channel_id, ref->>'id'
        FROM ${TABLE_PREFIX}channel_messages msg, jsonb_array_elements(msg.mentions) ref
        WHERE msg.thread_root_id IS NOT NULL AND jsonb_typeof(msg.mentions) = 'array' AND ref->>'kind' = 'user'
) part
JOIN ${TABLE_PREFIX}channel_members mem
    ON mem.channel_id = part.channel_id AND mem.member_kind = 'user' AND mem.member_id = part.user_id
ON CONFLICT DO NOTHING;

-- What a person is notified about in one channel: every message, only what
-- is meant for them, or (mute) nothing but approvals.
ALTER TABLE ${TABLE_PREFIX}channel_members
    ADD COLUMN notify TEXT NOT NULL DEFAULT 'mentions' CHECK (notify IN ('all', 'mentions', 'mute'));

-- steps: the tools an answer used ({tool, status, ms}; never arguments or
-- results, which the asking person may see but other members may not).
-- via: set when automation (a workflow or an agent) posted for the author.
ALTER TABLE ${TABLE_PREFIX}channel_messages
    ADD COLUMN steps JSONB NOT NULL DEFAULT '[]',
    ADD COLUMN via JSONB NOT NULL DEFAULT '{}';

-- Channels set to "all" notify through a new device kind; devices already
-- set up get it, since it fires only where the person chose "all".
ALTER TABLE ${TABLE_PREFIX}channel_push_subscriptions
    ALTER COLUMN kinds SET DEFAULT '["approval","mention","dm","answer","message","chat_waiting","chat_answer"]';
UPDATE ${TABLE_PREFIX}channel_push_subscriptions
    SET kinds = kinds || '["message"]'::jsonb WHERE NOT kinds @> '["message"]'::jsonb;
