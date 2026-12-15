-- Developer Spaces: an account may keep several spaces per workspace, and a
-- space may run on one of the account's own computers ("machines") instead of
-- a container on the server.
--
-- The single-space index from migration 83 becomes a per-name index, and the
-- existing space becomes the account's default one, so callers that name no
-- space keep reaching exactly the space they used before.
DROP INDEX IF EXISTS ${TABLE_PREFIX}developer_spaces_owner;

ALTER TABLE ${TABLE_PREFIX}developer_spaces
    ADD COLUMN kind TEXT NOT NULL DEFAULT 'container' CHECK (kind IN ('container', 'machine')),
    ADD COLUMN machine_id TEXT NOT NULL DEFAULT '',
    ADD COLUMN root_path TEXT NOT NULL DEFAULT '',
    ADD COLUMN is_default BOOLEAN NOT NULL DEFAULT FALSE;

UPDATE ${TABLE_PREFIX}developer_spaces SET is_default = TRUE;

CREATE UNIQUE INDEX ${TABLE_PREFIX}developer_spaces_owner_name
    ON ${TABLE_PREFIX}developer_spaces(workspace_id, owner_user_id, lower(name));
CREATE UNIQUE INDEX ${TABLE_PREFIX}developer_spaces_owner_default
    ON ${TABLE_PREFIX}developer_spaces(workspace_id, owner_user_id) WHERE is_default;

-- A machine is a computer the account connected with `at machine connect`.
-- It belongs to the account (not a workspace): the same computer can back
-- spaces in every workspace the account works in. Only a hash of its
-- credential is stored; revoking it closes the connection.
CREATE TABLE ${TABLE_PREFIX}developer_machines (
    id TEXT PRIMARY KEY,
    owner_user_id TEXT NOT NULL REFERENCES ${TABLE_PREFIX}auth_users(id) ON DELETE CASCADE,
    name TEXT NOT NULL CHECK (name <> ''),
    os TEXT NOT NULL DEFAULT '',
    arch TEXT NOT NULL DEFAULT '',
    hostname TEXT NOT NULL DEFAULT '',
    agent_version TEXT NOT NULL DEFAULT '',
    default_root TEXT NOT NULL DEFAULT '',
    credential_hash TEXT NOT NULL DEFAULT '',
    pairing_hash TEXT NOT NULL DEFAULT '',
    pairing_expires_at TIMESTAMPTZ,
    last_seen_at TIMESTAMPTZ,
    created_at TIMESTAMPTZ NOT NULL DEFAULT clock_timestamp(),
    updated_at TIMESTAMPTZ NOT NULL DEFAULT clock_timestamp()
);
CREATE UNIQUE INDEX ${TABLE_PREFIX}developer_machines_owner_name
    ON ${TABLE_PREFIX}developer_machines(owner_user_id, lower(name));
CREATE UNIQUE INDEX ${TABLE_PREFIX}developer_machines_credential
    ON ${TABLE_PREFIX}developer_machines(credential_hash) WHERE credential_hash <> '';
CREATE UNIQUE INDEX ${TABLE_PREFIX}developer_machines_pairing
    ON ${TABLE_PREFIX}developer_machines(pairing_hash) WHERE pairing_hash <> '';
