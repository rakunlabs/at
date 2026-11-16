-- Files shared in channels. Bytes live in the configured storage backend
-- (storage_objects, namespace 'channels'); a file is uploaded first (pending,
-- message_id NULL, visible only to its uploader) and then attached to one
-- message by the uploader. Access follows the channel's visibility.
CREATE TABLE ${TABLE_PREFIX}channel_files (
    id TEXT PRIMARY KEY,
    workspace_id TEXT NOT NULL REFERENCES ${TABLE_PREFIX}workspaces(id) ON DELETE CASCADE,
    channel_id TEXT NOT NULL REFERENCES ${TABLE_PREFIX}channels(id) ON DELETE CASCADE,
    message_id TEXT REFERENCES ${TABLE_PREFIX}channel_messages(id) ON DELETE CASCADE,
    uploaded_by TEXT NOT NULL,
    name TEXT NOT NULL CHECK (name <> ''),
    content_type TEXT NOT NULL,
    size_bytes BIGINT NOT NULL,
    storage_object_id TEXT NOT NULL,
    created_at TIMESTAMPTZ NOT NULL DEFAULT clock_timestamp()
);
CREATE INDEX ${TABLE_PREFIX}channel_files_message ON ${TABLE_PREFIX}channel_files(message_id);
CREATE INDEX ${TABLE_PREFIX}channel_files_pending ON ${TABLE_PREFIX}channel_files(created_at) WHERE message_id IS NULL;

-- Display copy of a message's files (id, name, type, size).
ALTER TABLE ${TABLE_PREFIX}channel_messages
    ADD COLUMN attachments JSONB NOT NULL DEFAULT '[]';
CREATE INDEX ${TABLE_PREFIX}channel_files_object ON ${TABLE_PREFIX}channel_files(storage_object_id);
