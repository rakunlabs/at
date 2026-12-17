import assert from 'node:assert/strict';
import { test } from 'node:test';
import { moduleURL } from './typescript-module.mjs';

const toolsURL = await moduleURL(new URL('../src/lib/helper/chat-tools.ts', import.meta.url));
const { MCP_FEATURE_TOOLS, codeModeSelection, hasClientTools, serveClientToolCalls } = await import(toolsURL);

// MCP code mode keeps these in the tool list; must match isMCPFeatureTool
// in internal/server/mcp-resources.go.
test('MCP code mode keeps resource and skill tools direct', () => {
  assert.deepEqual([...MCP_FEATURE_TOOLS].sort(), ['list_mcp_resources', 'list_mcp_skills', 'read_mcp_resource', 'read_mcp_skill']);
  assert.equal(MCP_FEATURE_TOOLS.has('search_docs'), false);
});

test('code_execute offers browser tools through the page when it serves them', () => {
  const sources = {
    code_execute: { type: 'builtin' },
    search: { type: 'mcpset', mcpSetName: 'web' },
    laptop__read: { type: 'local', description: 'Read a file', parameters: { type: 'object' } },
    tab__click: { type: 'extension' },
    todo: { type: 'frontend' },
  };
  assert.equal(hasClientTools(sources), true);
  assert.equal(codeModeSelection(sources).client, undefined);
  assert.deepEqual(codeModeSelection(sources, 'page-1').client, {
    id: 'page-1',
    tools: [{ name: 'laptop__read', description: 'Read a file', input_schema: { type: 'object' } }, { name: 'tab__click' }],
  });
  assert.equal(hasClientTools({ search: { type: 'mcpset' } }), false);
});

test('the page serves each browser call once and reports failures as errors', async () => {
  const controller = new AbortController();
  const answers = [];
  const batches = [
    [{ id: '1', name: 'a', arguments: { x: 1 } }, { id: '2', name: 'b', arguments: {} }],
    [{ id: '1', name: 'a', arguments: { x: 1 } }],
  ];
  let polls = 0;
  await serveClientToolCalls({
    list: async () => {
      polls++;
      if (polls > batches.length) { controller.abort(); return []; }
      return batches[polls - 1];
    },
    run: async call => (call.name === 'a' ? `ok ${call.arguments.x}` : 'Error: no such file'),
    answer: async (id, answer) => { answers.push([id, answer]); },
    signal: controller.signal,
  });
  await new Promise(resolve => setTimeout(resolve, 0));
  assert.deepEqual(answers.sort(), [['1', { result: 'ok 1' }], ['2', { error: 'no such file' }]]);
});
