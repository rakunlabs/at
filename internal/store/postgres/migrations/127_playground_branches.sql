-- Chats branches: retry and edit used to delete the transcript tail. They now
-- archive it here so the reader can switch back to an earlier answer. The
-- active path stays in playground_messages and stays linear, which is what
-- model requests, shares, forks, compaction and background runs read.
--
-- A branch is the tail that started at from_sequence. Branches with no parent
-- hang off the active path; archiving a tail also re-parents the branches
-- that started inside it, so a whole subtree travels with its tail and comes
-- back with it.
CREATE TABLE ${TABLE_PREFIX}playground_branches (
    id TEXT PRIMARY KEY,
    conversation_id TEXT NOT NULL REFERENCES ${TABLE_PREFIX}playground_conversations(id) ON DELETE CASCADE,
    parent_branch_id TEXT REFERENCES ${TABLE_PREFIX}playground_branches(id) ON DELETE CASCADE,
    from_sequence BIGINT NOT NULL CHECK (from_sequence > 0),
    message_count INTEGER NOT NULL,
    -- When the tail's first message was written: siblings are ordered by it.
    started_at TIMESTAMPTZ NOT NULL,
    created_at TIMESTAMPTZ NOT NULL DEFAULT clock_timestamp()
);
CREATE INDEX ON ${TABLE_PREFIX}playground_branches (conversation_id, from_sequence) WHERE parent_branch_id IS NULL;
CREATE INDEX ON ${TABLE_PREFIX}playground_branches (parent_branch_id) WHERE parent_branch_id IS NOT NULL;

CREATE TABLE ${TABLE_PREFIX}playground_branch_messages (
    branch_id TEXT NOT NULL REFERENCES ${TABLE_PREFIX}playground_branches(id) ON DELETE CASCADE,
    id TEXT NOT NULL,
    sequence BIGINT NOT NULL,
    role TEXT NOT NULL,
    provider_key TEXT NOT NULL DEFAULT '',
    model TEXT NOT NULL DEFAULT '',
    data JSONB NOT NULL DEFAULT '{}',
    client_id TEXT NOT NULL DEFAULT '',
    created_at TIMESTAMPTZ NOT NULL,
    PRIMARY KEY (branch_id, sequence)
);
