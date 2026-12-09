-- Personal workflows: owner_user_id = '' is a workspace workflow (unchanged),
-- otherwise the workflow is private to that account. Names are unique per
-- scope so a personal workflow can be published under the same name.
ALTER TABLE ${TABLE_PREFIX}workflows
    ADD COLUMN owner_user_id TEXT NOT NULL DEFAULT '';

DROP INDEX IF EXISTS ${TABLE_PREFIX}workflows_workspace_name;
CREATE UNIQUE INDEX ${TABLE_PREFIX}workflows_workspace_name
    ON ${TABLE_PREFIX}workflows(workspace_id, name)
    WHERE owner_user_id = '';
CREATE UNIQUE INDEX ${TABLE_PREFIX}workflows_owner_name
    ON ${TABLE_PREFIX}workflows(workspace_id, owner_user_id, name)
    WHERE owner_user_id <> '';
CREATE INDEX ${TABLE_PREFIX}workflows_owner
    ON ${TABLE_PREFIX}workflows(workspace_id, owner_user_id);
