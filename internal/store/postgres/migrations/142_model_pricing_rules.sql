-- Conditional rates (long context, peak hours) next to the base prices.
ALTER TABLE ${TABLE_PREFIX}model_pricing
    ADD COLUMN IF NOT EXISTS rules JSONB NOT NULL DEFAULT '[]'::jsonb,
    ADD COLUMN IF NOT EXISTS source_rules JSONB NOT NULL DEFAULT '[]'::jsonb;
