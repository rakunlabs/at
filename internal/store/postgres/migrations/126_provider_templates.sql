-- Provider templates: prefilled provider configurations offered in the
-- Providers "From Template" picker. workspace_id NULL = every workspace
-- (platform administrators only). Config never holds credentials.
CREATE TABLE ${TABLE_PREFIX}provider_templates (
    id TEXT PRIMARY KEY,
    workspace_id TEXT REFERENCES ${TABLE_PREFIX}workspaces(id) ON DELETE CASCADE,
    name TEXT NOT NULL CHECK (length(trim(name)) BETWEEN 1 AND 80),
    description TEXT NOT NULL DEFAULT '',
    key TEXT NOT NULL DEFAULT '',
    config JSONB NOT NULL DEFAULT '{}'::jsonb,
    created_by TEXT NOT NULL DEFAULT '',
    created_at TIMESTAMPTZ NOT NULL DEFAULT clock_timestamp(),
    updated_at TIMESTAMPTZ NOT NULL DEFAULT clock_timestamp()
);
CREATE UNIQUE INDEX ${TABLE_PREFIX}provider_templates_scope_name
    ON ${TABLE_PREFIX}provider_templates(COALESCE(workspace_id, ''), lower(name));
