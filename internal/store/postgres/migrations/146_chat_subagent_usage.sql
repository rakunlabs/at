-- What a Chats subagent spent: every model call made under the run, agents it
-- started included. unpriced_calls counts calls of models without a price,
-- so an unknown cost never reads as free.
ALTER TABLE ${TABLE_PREFIX}chat_subagent_runs
    ADD COLUMN model_calls INTEGER NOT NULL DEFAULT 0,
    ADD COLUMN unpriced_calls INTEGER NOT NULL DEFAULT 0,
    ADD COLUMN input_tokens BIGINT NOT NULL DEFAULT 0,
    ADD COLUMN output_tokens BIGINT NOT NULL DEFAULT 0,
    ADD COLUMN cost_cents DOUBLE PRECISION NOT NULL DEFAULT 0;
