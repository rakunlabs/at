-- JSON null inherits the agent setup; [] explicitly disables space MCP.
ALTER TABLE ${TABLE_PREFIX}channel_developer_state
    ADD COLUMN developer_mcp JSONB NOT NULL DEFAULT 'null'::jsonb,
    ADD COLUMN mcp_sets JSONB NOT NULL DEFAULT '[]'::jsonb;
