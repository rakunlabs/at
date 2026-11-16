-- Message search: a generated tsvector with the language-neutral 'simple'
-- configuration (channels mix languages), indexed with GIN.
ALTER TABLE ${TABLE_PREFIX}channel_messages
    ADD COLUMN search tsvector GENERATED ALWAYS AS (to_tsvector('simple', content)) STORED;
CREATE INDEX ${TABLE_PREFIX}channel_messages_search
    ON ${TABLE_PREFIX}channel_messages USING GIN (search);
