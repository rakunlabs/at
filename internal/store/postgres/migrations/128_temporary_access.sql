-- Temporary workspace access: a permission bundle or an elevated role granted to
-- an existing member until expires_at. The member's stored role is never
-- rewritten, so expiry needs nothing to restore: access resolution ignores rows
-- past expires_at, and the janitor deletes them and bumps the membership
-- version so runs started under the grant stop at their next check.
CREATE TABLE ${TABLE_PREFIX}workspace_temporary_grants (
    id TEXT PRIMARY KEY,
    workspace_id TEXT NOT NULL,
    user_id TEXT NOT NULL,
    kind TEXT NOT NULL CHECK (kind IN ('role','permission')),
    role TEXT NOT NULL DEFAULT '' CHECK (role IN ('','viewer','member','admin')),
    permission_id TEXT,
    reason TEXT NOT NULL DEFAULT '' CHECK (length(reason) <= 500),
    granted_by TEXT NOT NULL,
    created_at TIMESTAMPTZ NOT NULL DEFAULT now(),
    expires_at TIMESTAMPTZ NOT NULL,
    CHECK ((kind = 'role' AND role <> '' AND permission_id IS NULL) OR (kind = 'permission' AND role = '' AND permission_id IS NOT NULL)),
    FOREIGN KEY (workspace_id, user_id) REFERENCES ${TABLE_PREFIX}workspace_memberships(workspace_id, user_id),
    FOREIGN KEY (workspace_id, permission_id) REFERENCES ${TABLE_PREFIX}workspace_permissions(workspace_id, id) ON DELETE CASCADE
);
CREATE INDEX ON ${TABLE_PREFIX}workspace_temporary_grants (workspace_id, user_id, expires_at);
CREATE INDEX ON ${TABLE_PREFIX}workspace_temporary_grants (expires_at);
