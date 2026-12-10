-- Credential-free download links for workspace Files. key_hash is the SHA-256
-- of the random link key, which is shown once and never stored.
CREATE TABLE ${TABLE_PREFIX}file_shares (
    id TEXT PRIMARY KEY,
    workspace_id TEXT NOT NULL REFERENCES ${TABLE_PREFIX}workspaces(id) ON DELETE CASCADE,
    path TEXT NOT NULL CHECK (length(path) BETWEEN 1 AND 1024),
    created_by TEXT NOT NULL DEFAULT '',
    key_hash TEXT NOT NULL UNIQUE,
    downloads BIGINT NOT NULL DEFAULT 0,
    created_at TIMESTAMPTZ NOT NULL DEFAULT clock_timestamp(),
    expires_at TIMESTAMPTZ NOT NULL
);
CREATE INDEX ${TABLE_PREFIX}file_shares_workspace_path
    ON ${TABLE_PREFIX}file_shares(workspace_id, path);
