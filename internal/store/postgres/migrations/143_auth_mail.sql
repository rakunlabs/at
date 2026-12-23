-- Outgoing email settings. TEXT because the blob is encrypted with the
-- installation key when one is configured (it carries the provider secret).
CREATE TABLE ${TABLE_PREFIX}mail_settings (
    singleton BOOLEAN PRIMARY KEY DEFAULT TRUE CHECK(singleton),
    version BIGINT NOT NULL CHECK(version > 0),
    config TEXT NOT NULL
);

-- Only an address the account confirmed with an emailed code is stored here.
ALTER TABLE ${TABLE_PREFIX}auth_users ADD COLUMN notify_email TEXT NOT NULL DEFAULT '';

-- Browsers an account signed in from, by the hash of a random device cookie.
CREATE TABLE ${TABLE_PREFIX}auth_known_devices (
    user_id TEXT NOT NULL REFERENCES ${TABLE_PREFIX}auth_users(id) ON DELETE CASCADE,
    device_hash TEXT NOT NULL,
    first_seen TIMESTAMPTZ NOT NULL DEFAULT clock_timestamp(),
    last_seen TIMESTAMPTZ NOT NULL DEFAULT clock_timestamp(),
    PRIMARY KEY (user_id, device_hash)
);
CREATE INDEX ON ${TABLE_PREFIX}auth_known_devices(last_seen);
