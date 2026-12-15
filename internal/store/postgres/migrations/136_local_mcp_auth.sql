-- OAuth sign-in for workspace local MCP servers. auth is the JSON sign-in
-- configuration (type, scopes, client_id, authorization_server). It holds no
-- secret: every member signs in with their own account in their browser and
-- the tokens live encrypted in that member's preferences.
ALTER TABLE ${TABLE_PREFIX}workspace_local_mcp_servers
    ADD COLUMN auth TEXT NOT NULL DEFAULT '';
