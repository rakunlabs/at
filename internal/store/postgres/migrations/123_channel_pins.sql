-- Pinned channel messages: a timeline message any member pinned stays
-- listed in the channel's Pinned panel. pinned_by is the person who pinned.
ALTER TABLE ${TABLE_PREFIX}channel_messages
    ADD COLUMN pinned_at TIMESTAMPTZ,
    ADD COLUMN pinned_by TEXT NOT NULL DEFAULT '';
CREATE INDEX ${TABLE_PREFIX}channel_messages_pinned
    ON ${TABLE_PREFIX}channel_messages(channel_id, pinned_at DESC) WHERE pinned_at IS NOT NULL;
