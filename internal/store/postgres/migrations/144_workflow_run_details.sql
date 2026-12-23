-- What a workflow run did: the version and entry steps it used, its trace, a
-- summary per step and, while body capture is on, inputs and outputs.
-- steps and data are JSON kept as text: jsonb refuses the NUL characters that
-- step output may contain.
ALTER TABLE ${TABLE_PREFIX}workflow_runs
    ADD COLUMN version INTEGER,
    ADD COLUMN entry_node_ids JSONB NOT NULL DEFAULT '[]',
    ADD COLUMN trace_id TEXT NOT NULL DEFAULT '',
    ADD COLUMN steps TEXT NOT NULL DEFAULT '',
    ADD COLUMN data TEXT NOT NULL DEFAULT '';
