import assert from 'node:assert/strict';
import { test } from 'node:test';
import { moduleURL } from './typescript-module.mjs';

const toolsURL = await moduleURL(new URL('../src/lib/helper/chat-tools.ts', import.meta.url));
const { MCP_FEATURE_TOOLS } = await import(toolsURL);

// MCP code mode keeps these in the tool list; must match isMCPFeatureTool
// in internal/server/mcp-resources.go.
test('MCP code mode keeps resource and skill tools direct', () => {
  assert.deepEqual([...MCP_FEATURE_TOOLS].sort(), ['list_mcp_resources', 'list_mcp_skills', 'read_mcp_resource', 'read_mcp_skill']);
  assert.equal(MCP_FEATURE_TOOLS.has('search_docs'), false);
});
