import assert from 'node:assert/strict';
import { readFile } from 'node:fs/promises';
import { test } from 'node:test';
import { moduleURL } from './typescript-module.mjs';

const names = await import(await moduleURL(new URL('../src/lib/helper/mcp-tool-names.ts', import.meta.url)));
const { mcpSetToolNames } = await import(await moduleURL(new URL('../src/lib/helper/chat-tools.ts', import.meta.url)));

// The same vectors TestMCPToolNameVectors checks in Go: a code_execute
// script reaches the page's MCP sets on the server, so both sides must
// produce identical names.
const vectors = JSON.parse(await readFile(new URL('../../internal/service/testdata/mcp-tool-names.json', import.meta.url), 'utf8'));

test('names match the Go implementation', () => {
  for (const c of vectors.prefixes) assert.equal(names.mcpToolPrefix(c.label), c.want, c.label);
  for (const c of vectors.qualified) assert.equal(names.mcpQualifiedToolName(c.prefix, c.tool), c.want, `${c.prefix}/${c.tool}`);
  for (const c of vectors.plans) {
    const plan = names.planMCPToolNames(c.groups.map(g => ({ key: g.Key, label: g.Label, local: g.Local, tools: g.Tools ?? [] })));
    assert.deepEqual(plan.names, c.want.Names, c.name);
    assert.deepEqual(plan.prefixes, c.want.Prefixes ?? {}, c.name);
    assert.deepEqual(plan.shared, c.want.Shared ?? {}, c.name);
  }
});

test('sha256 matches the standard digest', () => {
  assert.equal(names.sha256Hex('abc'), 'ba7816bf8f01cfea414140de5dae2223b00361a396177a9cb410ff61f20015ad');
  assert.equal(names.sha256Hex(''), 'e3b0c44298fc1c149afbf4c8996fb92427ae41e4649b934ca495991b7852b855');
  assert.equal(names.sha256Hex('a'.repeat(1000)).length, 64);
});

test('two sets sharing a tool are both qualified, whatever the selection order', () => {
  const warehouse = { setName: 'warehouse', tools: [{ name: 'dataport_query' }, { name: 'set_only' }, { name: 'list_mcp_resources' }] };
  const lake = { setName: 'lake', tools: [{ name: 'dataport_query' }, { name: 'list_mcp_resources' }] };
  for (const order of [[warehouse, lake], [lake, warehouse]]) {
    const plan = mcpSetToolNames(order);
    assert.equal(plan.get('warehouse').get('dataport_query'), 'warehouse__dataport_query');
    assert.equal(plan.get('lake').get('dataport_query'), 'lake__dataport_query');
    assert.equal(plan.get('warehouse').get('set_only'), 'set_only');
    // Resource tools stay plain (first set wins, as before).
    assert.equal(plan.get('warehouse').get('list_mcp_resources'), undefined);
  }
  assert.equal(mcpSetToolNames([warehouse]).get('warehouse').get('dataport_query'), 'dataport_query');
});
