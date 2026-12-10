-- Chats local MCP servers shared inside one workspace. The browser dials them,
-- never the server. Every member admitted to Chats may list them, reveal the
-- headers and enable them on their own device; owner_user_id is the immutable
-- creator and alone may change or delete one. headers is the JSON header map,
-- encrypted with the installation key when one is configured.
CREATE TABLE ${TABLE_PREFIX}workspace_local_mcp_servers (
    id TEXT PRIMARY KEY,
    workspace_id TEXT NOT NULL REFERENCES ${TABLE_PREFIX}workspaces(id) ON DELETE CASCADE,
    owner_user_id TEXT NOT NULL REFERENCES ${TABLE_PREFIX}auth_users(id) ON DELETE CASCADE,
    name TEXT NOT NULL CHECK (length(name) BETWEEN 1 AND 256),
    url TEXT NOT NULL CHECK (length(url) BETWEEN 1 AND 2048),
    headers TEXT NOT NULL DEFAULT '',
    created_at TIMESTAMPTZ NOT NULL DEFAULT clock_timestamp(),
    updated_at TIMESTAMPTZ NOT NULL DEFAULT clock_timestamp()
);
CREATE UNIQUE INDEX ${TABLE_PREFIX}workspace_local_mcp_servers_workspace_name
    ON ${TABLE_PREFIX}workspace_local_mcp_servers(workspace_id, lower(name));
