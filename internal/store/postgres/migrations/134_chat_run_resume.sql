-- A background run cut short by a server shutdown (deploy, restart) is
-- resumed when the server starts again. resume_run_id is the execution
-- provenance of the run that was interrupted: the resumed run acts as the
-- same person with the same session, admitted again from scratch. Cleared
-- when a run takes the conversation or the person stops it.
ALTER TABLE ${TABLE_PREFIX}playground_conversations
    ADD COLUMN resume_run_id TEXT NOT NULL DEFAULT '',
    ADD COLUMN resume_requested_at TIMESTAMPTZ;
CREATE INDEX ON ${TABLE_PREFIX}playground_conversations (resume_requested_at) WHERE resume_run_id <> '';
