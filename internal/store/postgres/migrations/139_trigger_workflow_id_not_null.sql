-- Organization-targeted triggers were written with workflow_id NULL, which the
-- trigger read scope (workflow_id = '' OR the workflow is visible) never
-- matched: such crons vanished from listings and the scheduler. '' is the one
-- value for "no workflow" from now on.
UPDATE ${TABLE_PREFIX}triggers SET workflow_id = '' WHERE workflow_id IS NULL;
ALTER TABLE ${TABLE_PREFIX}triggers ALTER COLUMN workflow_id SET DEFAULT '';
ALTER TABLE ${TABLE_PREFIX}triggers ALTER COLUMN workflow_id SET NOT NULL;
