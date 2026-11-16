-- Web Push for channels. One VAPID key pair per installation (the private
-- key encrypted with the installation key when one is configured), and one
-- subscription per browser and workspace. The subscription's endpoint and
-- keys are capabilities, so they travel in the encrypted `data` blob; the
-- hash keeps a device from being registered twice in one workspace.
CREATE TABLE ${TABLE_PREFIX}web_push_keys (
    id SMALLINT PRIMARY KEY CHECK (id = 1),
    private_key TEXT NOT NULL,
    public_key TEXT NOT NULL,
    created_at TIMESTAMPTZ NOT NULL DEFAULT clock_timestamp()
);

CREATE TABLE ${TABLE_PREFIX}channel_push_subscriptions (
    id TEXT PRIMARY KEY,
    workspace_id TEXT NOT NULL REFERENCES ${TABLE_PREFIX}workspaces(id) ON DELETE CASCADE,
    user_id TEXT NOT NULL,
    endpoint_hash TEXT NOT NULL,
    data TEXT NOT NULL,
    label TEXT NOT NULL DEFAULT '',
    kinds JSONB NOT NULL DEFAULT '["approval","mention","dm","answer"]',
    preview BOOLEAN NOT NULL DEFAULT TRUE,
    failures INTEGER NOT NULL DEFAULT 0,
    last_success_at TIMESTAMPTZ,
    created_at TIMESTAMPTZ NOT NULL DEFAULT clock_timestamp(),
    updated_at TIMESTAMPTZ NOT NULL DEFAULT clock_timestamp(),
    UNIQUE (workspace_id, endpoint_hash)
);
CREATE INDEX ${TABLE_PREFIX}channel_push_subscriptions_user
    ON ${TABLE_PREFIX}channel_push_subscriptions(workspace_id, user_id);
