CREATE TABLE ${TABLE_PREFIX}developer_mcp_publications (
    id TEXT PRIMARY KEY,
    workspace_id TEXT NOT NULL REFERENCES ${TABLE_PREFIX}workspaces(id) ON DELETE CASCADE,
    owner_user_id TEXT NOT NULL REFERENCES ${TABLE_PREFIX}auth_users(id) ON DELETE CASCADE,
    space_id TEXT NOT NULL REFERENCES ${TABLE_PREFIX}developer_spaces(id) ON DELETE CASCADE,
    name TEXT NOT NULL,
    kind TEXT NOT NULL CHECK (kind IN ('template', 'live')),
    payload JSONB NOT NULL,
    UNIQUE (workspace_id, space_id, name, kind)
);

-- Recreating an identically named server must never revive an old grant.
CREATE FUNCTION ${TABLE_PREFIX}revoke_changed_space_mcp() RETURNS trigger
LANGUAGE plpgsql AS '
BEGIN
    DELETE FROM ${TABLE_PREFIX}developer_mcp_publications p
    WHERE p.workspace_id = NEW.workspace_id AND p.space_id = NEW.id AND p.kind = ''live''
      AND NOT EXISTS (
        SELECT 1 FROM jsonb_array_elements(OLD.config->''mcp_servers'') AS a(prior_server)
        JOIN jsonb_array_elements(NEW.config->''mcp_servers'') AS b(current_server) ON current_server = prior_server
        WHERE prior_server->>''name'' = p.name
      );
    RETURN NEW;
END;
';
CREATE TRIGGER revoke_changed_space_mcp AFTER UPDATE OF config ON ${TABLE_PREFIX}developer_spaces
    FOR EACH ROW WHEN (OLD.config IS DISTINCT FROM NEW.config)
    EXECUTE FUNCTION ${TABLE_PREFIX}revoke_changed_space_mcp();
