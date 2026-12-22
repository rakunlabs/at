import assert from 'node:assert/strict';
import { readFile } from 'node:fs/promises';
import { test } from 'node:test';
import ts from 'typescript';

async function load(path) {
  const source = await readFile(new URL(path, import.meta.url), 'utf8');
  const code = ts.transpileModule(source, {
    compilerOptions: { target: ts.ScriptTarget.ES2022, module: ts.ModuleKind.ES2022 },
  }).outputText;

  return import(`data:text/javascript;base64,${Buffer.from(code).toString('base64')}`);
}

const helper = await load('../src/lib/helper/local-mcp.ts');
const client = await load('../src/lib/helper/local-mcp-client.ts');

// The browser dials the URL, so any http(s) host is the user's choice; only
// the shape is checked. The endpoint path is used verbatim.
test('any http(s) endpoint is accepted', () => {
  for (const ok of [
    'http://127.0.0.1:3000/mcp',
    'http://[::1]:3000/mcp',
    'http://192.168.1.20:3000/mcp',
    'https://mcp.example.com/mcp',
    'http://8.8.8.8/mcp',
    'http://host.docker.internal:3000/mcp',
    'https://at.example.com/gateway/v1/mcp/tools',
    'http://127.0.0.1:3000/mcp/api',
    'http://127.0.0.1:3000/sse',
  ]) {
    assert.equal(helper.localMCPUrlProblem(ok), '', ok);
  }

  for (const bad of [
    'ws://127.0.0.1:3000/mcp',
    'http://user:pass@127.0.0.1:3000/mcp',
    'not a url',
    '',
  ]) {
    assert.notEqual(helper.localMCPUrlProblem(bad), '', bad);
  }
});

test('a local tool never displaces an existing tool name', () => {
  const taken = new Set(['search', 'laptop__search']);
  const has = name => taken.has(name);
  const plan = helper.planLocalMCPToolNames([
    { key: 'a', name: 'laptop', tools: ['search', 'notes'] },
    { key: 'b', name: 'desk', tools: ['todo'] },
    { key: 'c', name: 'My Desk!', tools: ['search'] },
  ], has);
  // A server sharing any name is prefixed for all its tools, numbered past a taken prefix.
  assert.deepEqual([...plan.get('a')], [['search', 'laptop2__search'], ['notes', 'laptop2__notes']]);
  assert.deepEqual([...plan.get('b')], [['todo', 'todo']]);
  assert.deepEqual([...plan.get('c')], [['search', 'my_desk__search']]);
});

test('servers sharing a tool name are all prefixed, whatever their order', () => {
  const sources = [
    { key: 'p', name: 'dataport-prod', tools: ['dataport_query', 'dataport_tables'] },
    { key: 's', name: 'dataport-staging', tools: ['dataport_query', 'dataport_tables'] },
    { key: 'n', name: 'notes', tools: ['note_read'] },
  ];
  for (const order of [sources, [...sources].reverse()]) {
    const plan = helper.planLocalMCPToolNames(order, () => false);
    assert.equal(plan.get('p').get('dataport_query'), 'dataport-prod__dataport_query');
    assert.equal(plan.get('s').get('dataport_query'), 'dataport-staging__dataport_query');
    assert.equal(plan.get('s').get('dataport_tables'), 'dataport-staging__dataport_tables');
    assert.equal(plan.get('n').get('note_read'), 'note_read');
  }

  // Same display name: one prefix per server, numbered, never shared.
  const twins = helper.planLocalMCPToolNames([
    { key: 'x', name: 'dataport', tools: ['q'] },
    { key: 'y', name: 'dataport', tools: ['q'] },
  ], () => false);
  assert.deepEqual([twins.get('x').get('q'), twins.get('y').get('q')], ['dataport__q', 'dataport2__q']);

  // A plain name another server keeps is not reused as a prefixed name.
  const nested = helper.planLocalMCPToolNames([
    { key: 'k', name: 'a', tools: ['a__b'] },
    { key: 'l', name: 'a', tools: ['b', 'x'] },
  ], name => name === 'x');
  assert.equal(nested.get('k').get('a__b'), 'a__b');
  assert.equal(nested.get('l').get('b'), 'a2__b');
});

test('scripts get structuredContent and an over-limit error instead of a clipped result', () => {
  const result = { text: 'rows: 1', isError: false, structured: { rows: [1] } };
  assert.equal(helper.localToolResultText(result, true), '{"rows":[1]}');
  assert.equal(helper.localToolResultText(result, false), 'rows: 1');
  assert.equal(helper.localToolResultText({ ...result, isError: true }, true), 'rows: 1');
  assert.equal(helper.localToolResultText({ text: 't', isError: false }, true), 't');

  assert.equal(helper.SCRIPT_TOOL_RESULT_MAX, 256 * 1024);
  assert.equal(helper.scriptToolResultProblem('x'.repeat(helper.SCRIPT_TOOL_RESULT_MAX)), '');
  assert.match(helper.scriptToolResultProblem('x'.repeat(helper.SCRIPT_TOOL_RESULT_MAX + 1)), /262145 bytes, over the 262144-byte limit for scripts; ask for less/);
  // Bytes, as the server counts them.
  assert.notEqual(helper.scriptToolResultProblem('é'.repeat(helper.SCRIPT_TOOL_RESULT_MAX / 2 + 1)), '');
});

test('results are bounded with a notice that names the original size', () => {
  const big = 'x'.repeat(helper.LOCAL_TOOL_RESULT_MAX + 10);
  const clipped = helper.clipLocalToolResult(big);
  assert.ok(clipped.length < big.length + 200);
  assert.match(clipped, /truncated: the tool returned \d+ characters/);
  assert.equal(helper.clipLocalToolResult('short'), 'short');
});

// Approval is per device because the same loopback URL is a different program
// on each machine; a synced approval would authorize something never inspected.
test('approval is stored per device and reports tools added since', () => {
  const store = new Map();
  const storage = {
    getItem: k => (store.has(k) ? store.get(k) : null),
    setItem: (k, v) => store.set(k, v),
  };

  assert.equal(helper.approvalFor('srv-1', storage), null);
  helper.approveLocalMCP('srv-1', ['a', 'b'], storage);
  const approval = helper.approvalFor('srv-1', storage);
  assert.deepEqual(approval.tools, ['a', 'b']);
  assert.deepEqual(helper.toolsAddedSinceApproval(approval, ['a', 'b', 'c']), ['c']);
  assert.deepEqual(helper.toolsAddedSinceApproval(null, ['a']), [], 'an unapproved server has nothing to compare');

  helper.revokeLocalMCP('srv-1', storage);
  assert.equal(helper.approvalFor('srv-1', storage), null);

  // A second device has its own storage and starts unapproved.
  assert.equal(helper.approvalFor('srv-1', undefined), null);
});

function stubResponse({ status = 200, body = '', headers = {} } = {}) {
  const map = new Map(Object.entries(headers).map(([k, v]) => [k.toLowerCase(), v]));

  return {
    ok: status >= 200 && status < 300,
    status,
    headers: { get: k => map.get(String(k).toLowerCase()) ?? null },
    text: async () => body,
  };
}

function rpc(id, result) {
  return JSON.stringify({ jsonrpc: '2.0', id, result });
}

test('the configured path is dialled and JSON results are read', async () => {
  const seen = [];
  const fetchImpl = async (url, init) => {
    const req = JSON.parse(init.body);
    seen.push({ url, method: req.method, headers: init.headers });
    if (req.method === 'initialize') {
      return stubResponse({
        body: rpc(req.id, { protocolVersion: '2025-03-26' }),
        headers: { 'Content-Type': 'application/json', 'Mcp-Session-Id': 'sess-1' },
      });
    }
    if (req.method === 'tools/list') {
      return stubResponse({ body: rpc(req.id, { tools: [{ name: 't1', description: 'd' }] }), headers: { 'Content-Type': 'application/json' } });
    }
    if (req.method === 'tools/call') {
      return stubResponse({ body: rpc(req.id, { content: [{ type: 'text', text: 'done' }] }), headers: { 'Content-Type': 'application/json' } });
    }

    return stubResponse({ status: 202 });
  };

  const c = new client.LocalMCPClient('http://127.0.0.1:3000/mcp/api', { fetchImpl, headers: { Authorization: 'Bearer x' } });
  const tools = await c.listTools();
  assert.deepEqual(tools.map(t => t.name), ['t1']);
  assert.deepEqual(await c.callTool('t1', {}), { text: 'done', isError: false });

  assert.ok(seen.every(s => s.url === 'http://127.0.0.1:3000/mcp/api'), 'the configured path must not be rewritten');
  assert.equal(seen[0].headers.Authorization, 'Bearer x');
  const listCall = seen.find(s => s.method === 'tools/list');
  assert.equal(listCall.headers['Mcp-Session-Id'], 'sess-1', 'an exposed session id is used on later requests');
  assert.equal(listCall.headers['MCP-Protocol-Version'], '2025-03-26');
});

// Without Access-Control-Expose-Headers the session cannot be read. Failing
// there would look like a protocol fault; proceeding statelessly is what the
// server asked for by not exposing it.
test('a server that exposes no session id is used statelessly', async () => {
  const seen = [];
  const fetchImpl = async (_url, init) => {
    const req = JSON.parse(init.body);
    seen.push(init.headers);
    if (req.method === 'initialize') {
      return stubResponse({ body: rpc(req.id, {}), headers: { 'Content-Type': 'application/json' } });
    }

    return stubResponse({ body: rpc(req.id, { tools: [] }), headers: { 'Content-Type': 'application/json' } });
  };

  const c = new client.LocalMCPClient('http://127.0.0.1:3000/mcp', { fetchImpl });
  assert.deepEqual(await c.listTools(), []);
  assert.ok(seen.every(h => !('Mcp-Session-Id' in h)));
});

test('an SSE response body is parsed', async () => {
  const fetchImpl = async (_url, init) => {
    const req = JSON.parse(init.body);
    if (req.method === 'initialize') {
      return stubResponse({ body: rpc(req.id, {}), headers: { 'Content-Type': 'application/json' } });
    }

    return stubResponse({
      body: `event: message\ndata: ${rpc(req.id, { tools: [{ name: 'sse-tool' }] })}\n\n`,
      headers: { 'Content-Type': 'text/event-stream' },
    });
  };

  const c = new client.LocalMCPClient('http://127.0.0.1:3000/mcp', { fetchImpl });
  assert.deepEqual((await c.listTools()).map(t => t.name), ['sse-tool']);
  assert.equal(client.parseSSE('data: {"result":{"ok":1}}\n\n').result.ok, 1);
  assert.equal(client.parseSSE(': keep-alive\n\n'), null);
});

// "Failed to fetch" is an error the user cannot act on. A no-cors probe tells
// "nothing is listening" from "listening but refusing this page", and only the
// latter gets the CORS header advice.
test('a CORS refusal reports the headers the MCP server must send', async () => {
  const fetchImpl = async (_url, init) => {
    if (init.mode === 'no-cors') return stubResponse({ body: '' });
    throw new TypeError('Failed to fetch');
  };
  const c = new client.LocalMCPClient('http://127.0.0.1:3000/mcp', { fetchImpl });
  await assert.rejects(() => c.listTools(), err => {
    assert.equal(err.kind, 'blocked');
    assert.match(err.message, /CORS/);
    assert.match(err.hint, /Access-Control-Allow-Origin/);
    assert.match(err.hint, /Access-Control-Expose-Headers/);
    assert.match(err.hint, /Access-Control-Allow-Private-Network/);

    return true;
  });
});

test('a server that is not running is not blamed on CORS', async () => {
  const fetchImpl = async () => { throw new TypeError('Failed to fetch'); };
  const c = new client.LocalMCPClient('http://127.0.0.1:3000/mcp', { fetchImpl });
  await assert.rejects(() => c.listTools(), err => {
    assert.equal(err.kind, 'unreachable');
    assert.match(err.message, /Nothing answered/);
    assert.doesNotMatch(err.hint, /Access-Control/);

    return true;
  });
});

test('mixed content and timeouts are named as such', async () => {
  const d = await client.diagnoseFetchFailure('http://mcp.example.com/mcp', async () => ({}), 'https:');
  assert.match(d.message, /mixed content/);
  const local = await client.diagnoseFetchFailure('http://localhost:3000/mcp', async () => { throw new TypeError('x'); }, 'https:');
  assert.equal(local.kind, 'unreachable');
  const bad = await client.diagnoseFetchFailure('not a url');
  assert.match(bad.message, /not a valid URL/);

  const hang = (_url, init) => new Promise((_, reject) => init.signal.addEventListener('abort', () => reject(Object.assign(new Error('aborted'), { name: 'AbortError' }))));
  const c = new client.LocalMCPClient('http://127.0.0.1:3000/mcp', { fetchImpl: hang, timeoutMs: 10 });
  await assert.rejects(() => c.listTools(), err => /did not answer within/.test(err.message) && !/Access-Control/.test(err.hint));
});

test('HTTP refusals carry an actionable hint', async () => {
  const fetchImpl = async () => stubResponse({ status: 401, body: 'unauthorized' });
  const c = new client.LocalMCPClient('http://127.0.0.1:3000/mcp', { fetchImpl });
  await assert.rejects(() => c.listTools(), err => /HTTP 401/.test(err.message) && /Authorization/.test(err.hint));
});

test('an MCP error is a tool failure, not a transport failure', async () => {
  const fetchImpl = async (_url, init) => {
    const req = JSON.parse(init.body);
    if (req.method === 'initialize') {
      return stubResponse({ body: rpc(req.id, {}), headers: { 'Content-Type': 'application/json' } });
    }

    return stubResponse({
      body: JSON.stringify({ jsonrpc: '2.0', id: req.id, error: { code: -32000, message: 'no such tool' } }),
      headers: { 'Content-Type': 'application/json' },
    });
  };

  const c = new client.LocalMCPClient('http://127.0.0.1:3000/mcp', { fetchImpl });
  await assert.rejects(() => c.callTool('nope', {}), err => err.kind === 'tool' && /no such tool/.test(err.message));
});

test('a cancelled turn aborts the call', async () => {
  const controller = new AbortController();
  const fetchImpl = async (_url, init) => new Promise((_resolve, reject) => {
    init.signal.addEventListener('abort', () => reject(Object.assign(new Error('aborted'), { name: 'AbortError' })));
  });
  const c = new client.LocalMCPClient('http://127.0.0.1:3000/mcp', { fetchImpl, signal: controller.signal });
  const pending = c.listTools();
  controller.abort();
  await assert.rejects(() => pending, err => err.message === 'cancelled');
});

test('a tool result keeps isError and structuredContent', async () => {
  const fetchImpl = async (url, init) => {
    const req = JSON.parse(init.body);
    if (req.method === 'initialize') {
      return stubResponse({ body: rpc(req.id, {}), headers: { 'Content-Type': 'application/json' } });
    }
    if (req.method === 'tools/call' && req.params.name === 'bad') {
      return stubResponse({ body: rpc(req.id, { isError: true, content: [{ type: 'text', text: 'relation does not exist' }] }), headers: { 'Content-Type': 'application/json' } });
    }
    if (req.method === 'tools/call') {
      return stubResponse({ body: rpc(req.id, { content: [{ type: 'text', text: '1 row' }], structuredContent: { rows: [[1]] } }), headers: { 'Content-Type': 'application/json' } });
    }

    return stubResponse({ status: 202 });
  };

  const c = new client.LocalMCPClient('http://127.0.0.1:3000/mcp', { fetchImpl });
  assert.deepEqual(await c.callTool('bad', {}), { text: 'relation does not exist', isError: true });
  assert.deepEqual(await c.callTool('good', {}), { text: '1 row', isError: false, structured: { rows: [[1]] } });
});
