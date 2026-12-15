import assert from 'node:assert/strict';
import { readFile } from 'node:fs/promises';
import { beforeEach, test } from 'node:test';
import ts from 'typescript';

// The harness compiles a single `.ts` module to a data URL, so the module under
// test must not import another relative module at runtime.
let calls = [];
let response;
let failure;
globalThis.playgroundAxiosMock = {
  create(config) {
    assert.deepEqual(config, { baseURL: 'api/v1' });
    return Object.fromEntries(['get', 'post', 'put', 'patch', 'delete'].map(method => [method, async (...args) => {
      calls.push([method, ...args]);
      if (failure) throw failure;
      return { data: response };
    }]));
  },
};

const source = await readFile(new URL('../src/lib/api/playground.ts', import.meta.url), 'utf8');
assert.ok(source.includes("import axios from 'axios';"));
assert.doesNotMatch(source, /^import\s+(?!type\b)[^;]*from\s+'\.\.?\//m, 'playground.ts must stay free of runtime relative imports');
const code = ts.transpileModule(source.replace("import axios from 'axios';", 'const axios = globalThis.playgroundAxiosMock;'), {
  compilerOptions: { target: ts.ScriptTarget.ES2022, module: ts.ModuleKind.ES2022 },
}).outputText;
const api = await import(`data:text/javascript;base64,${Buffer.from(code).toString('base64')}`);
delete globalThis.playgroundAxiosMock;

beforeEach(() => { calls = []; response = undefined; failure = undefined; });

test('append preserves stable client IDs for ambiguous network retries', async () => {
  response = { data: [] };
  const input = { role: 'user', provider_key: 'p', model: 'm', data: { content: 'hi' }, client_id: 'stable-123' };
  await api.appendPlaygroundMessages('c1', [input]);
  await api.appendPlaygroundMessages('c1', [input]);
  assert.deepEqual(calls[0][2], { messages: [input] });
  assert.deepEqual(calls[0], calls[1]);
});

test('transcript writes name the writing tab once it is set', async () => {
  response = { data: [] };
  api.setPlaygroundWriter('tab-1');
  try {
    await api.appendPlaygroundMessages('c1', [{ role: 'user', provider_key: 'p', model: 'm', data: {} }]);
    await api.truncatePlaygroundMessages('c1', 3, true);
    await api.activatePlaygroundBranch('c1', 'b1');
    const header = { headers: { 'X-AT-Chat-Client': 'tab-1' } };
    assert.deepEqual(calls.map(c => c.at(-1)), [header, header, header]);
    assert.deepEqual(calls.map(c => c[1]), [
      '/chats/conversations/c1/messages',
      '/chats/conversations/c1/messages?from_sequence=3&archive=true',
      '/chats/conversations/c1/branches/b1/activate',
    ]);
  } finally {
    api.setPlaygroundWriter('');
  }
});

test('reasoning effort survives defaults and both preset write paths', async () => {
  const setup = { model: 'p/m', reasoning_effort: 'high', builtin_tools: [], frontend_tools: [] };
  response = setup;
  assert.deepEqual(await api.savePlaygroundDefaults(setup), setup);
  response = { presets: [] };
  await api.saveChatPresets([{ id: 'preset-1', name: 'Reasoning', ...setup }]);
  response = { id: 'workspace-1', name: 'Reasoning', ...setup };
  await api.createWorkspaceChatPreset({ name: 'Reasoning', ...setup });
  await api.updateWorkspaceChatPreset('workspace-1', { name: 'Reasoning', ...setup });
  assert.deepEqual(calls, [
    ['put', '/chats/defaults', setup],
    ['put', '/chats/presets', { presets: [{ id: 'preset-1', name: 'Reasoning', ...setup }] }],
    ['post', '/chats/workspace-presets', { name: 'Reasoning', ...setup }],
    ['put', '/chats/workspace-presets/workspace-1', { name: 'Reasoning', ...setup }],
  ]);
});

test('presets carry the shell approval mode; the account default never does', async () => {
  const setup = { model: 'p/m', developer_tools: true, developer_mode: 'all' };
  response = {};
  await api.savePlaygroundDefaults(setup);
  response = { presets: [] };
  await api.saveChatPresets([{ id: '', name: 'Unattended', ...setup }]);
  response = { id: 'w1', name: 'Unattended', ...setup };
  await api.createWorkspaceChatPreset({ name: 'Unattended', ...setup });
  assert.deepEqual(calls, [
    ['put', '/chats/defaults', { model: 'p/m', developer_tools: true }],
    ['put', '/chats/presets', { presets: [{ id: '', name: 'Unattended', ...setup }] }],
    ['post', '/chats/workspace-presets', { name: 'Unattended', ...setup }],
  ]);
});

const conversation = (overrides = {}) => ({
  id: 'c1', owner_user_id: 'u1', title: 'Hello', system_prompt: '', provider_key: 'openai', model: 'gpt-4o',
  config: {}, created_at: '2026-09-10T00:00:00Z', updated_at: '2026-09-10T00:00:00Z', ...overrides,
});
const message = (overrides = {}) => ({
  id: 'm1', conversation_id: 'c1', sequence: 1, role: 'user', provider_key: 'openai', model: 'gpt-4o',
  data: { content: 'hi' }, created_at: '2026-09-10T00:00:00Z', ...overrides,
});

test('conversation reads use the creation cursor and preserve the DTO verbatim', async () => {
  response = { data: [conversation(), conversation({ id: 'c2', forked_from_id: 'c1', forked_from_sequence: 4 })], meta: { limit: 50, next_before: 'c2' } };
  assert.deepEqual(await api.listPlaygroundConversations({ limit: 50 }), response);
  // `before` is a conversation id and is omitted when empty, never sent blank.
  await api.listPlaygroundConversations({ limit: 200, before: 'c2' });
  await api.listPlaygroundConversations({ before: '' });
  await api.listPlaygroundConversations();
  // Title search is trimmed, encoded and never sent blank.
  await api.listPlaygroundConversations({ limit: 50, q: ' 100% deploy ', before: 'c2' });
  await api.listPlaygroundConversations({ q: '   ' });
  response = conversation();
  assert.deepEqual(await api.getPlaygroundConversation('a/b'), response);
  assert.deepEqual(calls, [
    ['get', '/chats/conversations?limit=50', { timeout: 30000 }],
    ['get', '/chats/conversations?limit=200&before=c2', { timeout: 30000 }],
    ['get', '/chats/conversations', { timeout: 30000 }],
    ['get', '/chats/conversations', { timeout: 30000 }],
    ['get', '/chats/conversations?limit=50&before=c2&q=100%25+deploy', { timeout: 30000 }],
    ['get', '/chats/conversations', { timeout: 30000 }],
    ['get', '/chats/conversations/a%2Fb'],
  ]);
});

test('conversation ordering stays newest-created first after local merges', () => {
  const oldest = conversation({ id: 'c1', created_at: '2026-09-08T00:00:00Z', updated_at: '2026-09-12T00:00:00Z' });
  const newest = conversation({ id: 'c3', created_at: '2026-09-10T00:00:00Z' });
  const middle = conversation({ id: 'c2', created_at: '2026-09-09T00:00:00Z' });
  assert.deepEqual(api.sortPlaygroundConversations([oldest, newest, middle]).map(c => c.id), ['c3', 'c2', 'c1']);
});

test('chat share APIs pin the target workspace and version', async () => {
  const options = { include_system_prompt: false, include_tool_outputs: true, include_attachments: false };
  response = { id: 'share/1', version: 2, payload: { messages: [] }, options };
  await api.previewChatShare('c/1', 8, options, 'workspace-2');
  await api.publishChatShare('c/1', 8, options, 'workspace-2');
  await api.updateChatShare('share/1', 10, options, 'workspace-2');
  await api.importChatShare('share/1', 2, { provider_key: 'provider:p1', model: 'm1' });
  await api.revokeChatShare('share/1', 'workspace-2');
  assert.deepEqual(calls, [
    ['post', '/chats/conversations/c%2F1/shares/preview', { through_sequence: 8, options }, { headers: { 'X-AT-Workspace-ID': 'workspace-2' } }],
    ['post', '/chats/conversations/c%2F1/shares', { through_sequence: 8, options }, { headers: { 'X-AT-Workspace-ID': 'workspace-2' } }],
    ['put', '/chats/shares/share%2F1', { through_sequence: 10, options }, { headers: { 'X-AT-Workspace-ID': 'workspace-2' } }],
    ['post', '/chats/shares/share%2F1/import', { version: 2, provider_key: 'provider:p1', model: 'm1' }, undefined],
    ['delete', '/chats/shares/share%2F1', { headers: { 'X-AT-Workspace-ID': 'workspace-2' } }],
  ]);
  assert.equal(api.chatShareRoute('share/1'), '/chats/shared/share%2F1');
});

test('missing conversation share is represented as null', async () => {
  failure = { response: { status: 404 } };
  assert.equal(await api.getConversationShare('c1', 'w1'), null);
});

test('absent fork lineage stays absent — never null', async () => {
  response = { data: [conversation()], meta: {} };
  const [plain] = (await api.listPlaygroundConversations()).data;
  assert.equal('forked_from_id' in plain, false);
  assert.equal('forked_from_sequence' in plain, false);
  // A parent deleted after the fork drops the id but keeps the branch point.
  response = { data: [conversation({ forked_from_sequence: 7 })], meta: {} };
  const [orphan] = (await api.listPlaygroundConversations()).data;
  assert.equal(orphan.forked_from_id, undefined);
  assert.equal(orphan.forked_from_sequence, 7);
});

test('meta.next_before is only trusted when the server sends it', async () => {
  for (const meta of [{}, { limit: 50 }, undefined]) {
    response = { data: [], meta };
    const page = await api.listPlaygroundConversations();
    assert.equal(page.meta?.next_before, undefined);
  }
});

test('create and patch send only allowlisted keys, and never an empty patch', async () => {
  response = conversation();
  await api.createPlaygroundConversation({ title: 'T', system_prompt: 'S', provider_key: 'p', model: 'm', config: { skills: ['a'] } });
  // Unknown keys are dropped: the backend decodes with DisallowUnknownFields.
  await api.createPlaygroundConversation({ title: 'T', id: 'nope', owner_user_id: 'nope', forked_from_id: 'nope', created_at: 'nope' });
  // Undefined values collapse away rather than serialising as null.
  await api.createPlaygroundConversation({ title: 'T', model: undefined });
  await api.createPlaygroundConversation();
  await api.patchPlaygroundConversation('c1', { title: 'Renamed' });
  await api.patchPlaygroundConversation('a/b', { config: {}, provider_key: 'p', bogus: 1 });
  assert.deepEqual(calls, [
    ['post', '/chats/conversations', { title: 'T', system_prompt: 'S', provider_key: 'p', model: 'm', config: { skills: ['a'] } }],
    ['post', '/chats/conversations', { title: 'T' }],
    ['post', '/chats/conversations', { title: 'T' }],
    ['post', '/chats/conversations', {}],
    ['patch', '/chats/conversations/c1', { title: 'Renamed' }],
    ['patch', '/chats/conversations/a%2Fb', { config: {}, provider_key: 'p' }],
  ]);
});

test('a no-op patch is skipped entirely: PATCH {} is a 400', async () => {
  assert.equal(await api.patchPlaygroundConversation('c1', {}), null);
  assert.equal(await api.patchPlaygroundConversation('c1', { title: undefined, model: undefined }), null);
  assert.equal(await api.patchPlaygroundConversation('c1', { bogus: 1 }), null);
  assert.deepEqual(calls, []);
  assert.equal(api.playgroundConversationBody({}), null);
  // An empty string is a real value and must still be sent.
  assert.deepEqual(api.playgroundConversationBody({ title: '' }), { title: '' });
});

test('delete, fork and truncate carry exact paths and bodies', async () => {
  assert.equal(await api.deletePlaygroundConversation('a/b'), undefined);
  response = conversation({ id: 'c2', forked_from_id: 'c1', forked_from_sequence: 4 });
  assert.deepEqual(await api.forkPlaygroundConversation('c1', 4), response);
  await api.forkPlaygroundConversation('c1', 4, 'Branch');
  assert.equal(await api.truncatePlaygroundMessages('a/b', 12), undefined);
  assert.deepEqual(calls, [
    ['delete', '/chats/conversations/a%2Fb'],
    ['post', '/chats/conversations/c1/fork', { from_sequence: 4 }],
    ['post', '/chats/conversations/c1/fork', { from_sequence: 4, title: 'Branch' }],
    ['delete', '/chats/conversations/a%2Fb/messages?from_sequence=12'],
  ]);
});

test('message reads page upward from the oldest returned id', async () => {
  response = { data: [message(), message({ id: 'm2', sequence: 2, role: 'assistant' })], meta: { limit: 200, next_before: 'm1' } };
  const page = await api.listPlaygroundMessages('c1', { limit: 200 });
  assert.deepEqual(page, response);
  // The cursor is the OLDEST message, so the next page is strictly older.
  await api.listPlaygroundMessages('c1', { limit: 200, before: page.meta.next_before });
  await api.listPlaygroundMessages('a/b');
  assert.deepEqual(calls, [
    ['get', '/chats/conversations/c1/messages?limit=200'],
    ['get', '/chats/conversations/c1/messages?limit=200&before=m1'],
    ['get', '/chats/conversations/a%2Fb/messages'],
  ]);
});

test('append sends role, provider, model and data only, in order', async () => {
  const stored = [message(), message({ id: 'm2', sequence: 2, role: 'assistant' }), message({ id: 'm3', sequence: 3, role: 'tool' })];
  response = { data: stored, meta: {} };
  const result = await api.appendPlaygroundMessages('a/b', [
    { role: 'user', provider_key: 'openai', model: 'gpt-4o', data: { content: 'hi' } },
    { role: 'assistant', provider_key: 'anthropic', model: 'claude', data: { content: '', tool_calls: [{ id: 't1' }] }, sequence: 99, id: 'nope' },
    { role: 'tool', provider_key: 'anthropic', model: 'claude', data: { content: 'ok', tool_call_id: 't1' } },
  ]);
  assert.deepEqual(result, stored);
  assert.deepEqual(calls, [['post', '/chats/conversations/a%2Fb/messages', { messages: [
    { role: 'user', provider_key: 'openai', model: 'gpt-4o', data: { content: 'hi' } },
    { role: 'assistant', provider_key: 'anthropic', model: 'claude', data: { content: '', tool_calls: [{ id: 't1' }] } },
    { role: 'tool', provider_key: 'anthropic', model: 'claude', data: { content: 'ok', tool_call_id: 't1' } },
  ] }]]);
  // A 201 with no body must not explode the caller.
  response = undefined;
  assert.deepEqual(await api.appendPlaygroundMessages('c1', [{ role: 'user', provider_key: 'p', model: 'm', data: {} }]), []);
  assert.equal(api.PLAYGROUND_MESSAGE_BATCH_MAX, 200);
});

test('image data-URIs are replaced by a descriptor, never silently dropped', () => {
  const png = `data:image/png;base64,${'A'.repeat(64)}`;
  const jpeg = 'data:image/jpeg;base64,BBBB';
  const data = { content: [
    { type: 'image_url', image_url: { url: png } },
    { type: 'image_url', image_url: { url: jpeg } },
    { type: 'text', text: 'describe these' },
  ] };
  const stripped = api.stripPlaygroundImages(data, ['shot.png']);
  assert.deepEqual(stripped.content, [
    { type: 'image', name: 'shot.png', bytes: png.length, omitted: true },
    { type: 'image', name: 'image-2.jpeg', bytes: jpeg.length, omitted: true },
    { type: 'text', text: 'describe these' },
  ]);
  // The in-memory transcript keeps its images: the input is never mutated.
  assert.equal(data.content[0].image_url.url, png);
  assert.notEqual(stripped, data);
  assert.ok(api.isOmittedImage(stripped.content[0]));
  assert.equal(api.isOmittedImage(stripped.content[2]), false);
  assert.equal(api.isOmittedImage(null), false);
  assert.equal(api.isOmittedImage('image'), false);
});

test('stripping leaves remote URLs, plain strings and foreign shapes alone', () => {
  const remote = { content: [{ type: 'image_url', image_url: { url: 'https://cdn.example/a.png' } }] };
  assert.deepEqual(api.stripPlaygroundImages(remote).content, remote.content);
  assert.deepEqual(api.stripPlaygroundImages({ content: 'plain text' }), { content: 'plain text' });
  assert.deepEqual(api.stripPlaygroundImages({ content: 'x', tool_call_id: 't1' }), { content: 'x', tool_call_id: 't1' });
  assert.deepEqual(api.stripPlaygroundImages({}), {});
  // Already-restored descriptors survive a second round trip unchanged.
  const restored = { content: [{ type: 'image', name: 'a.png', bytes: 12, omitted: true }] };
  assert.deepEqual(api.stripPlaygroundImages(restored), restored);
  // Non-content keys are preserved verbatim alongside the rewritten content.
  const mixed = api.stripPlaygroundImages({ content: [{ type: 'image_url', image_url: { url: 'data:image/webp;base64,AA' } }], tool_calls: [{ id: 't' }] });
  assert.deepEqual(mixed.tool_calls, [{ id: 't' }]);
  assert.equal(mixed.content[0].name, 'image-1.webp');
});

test('a stored image keeps a media reference, and only an unstorable one is omitted', async () => {
  const png = `data:image/png;base64,${'A'.repeat(64)}`;
  const jpeg = 'data:image/jpeg;base64,BBBB';
  const data = () => ({ content: [
    { type: 'image_url', image_url: { url: png } },
    { type: 'image_url', image_url: { url: jpeg } },
    { type: 'text', text: 'describe these' },
  ] });

  const uploaded = [];
  const source = data();
  const stored = await api.persistPlaygroundImages(source, ['shot.png'], async (url, name) => {
    uploaded.push([url, name]);
    return `01MEDIA${uploaded.length}`;
  });
  assert.deepEqual(stored.content, [
    { type: 'image', media_id: '01MEDIA1', name: 'shot.png', bytes: png.length },
    { type: 'image', media_id: '01MEDIA2', name: 'image-2.jpeg', bytes: jpeg.length },
    { type: 'text', text: 'describe these' },
  ]);
  // The uploader sees the original bytes and the positional name, in order.
  assert.deepEqual(uploaded, [[png, 'shot.png'], [jpeg, 'image-2.jpeg']]);
  // The in-memory transcript keeps its inline images: the input is never mutated.
  assert.equal(source.content[0].image_url.url, png);
  assert.notEqual(stored, source);
  assert.ok(api.isStoredImage(stored.content[0]));
  assert.equal(api.isOmittedImage(stored.content[0]), false);

  // 503 (storage disabled) must not lose the turn: fall back to the descriptor.
  const disabled = await api.persistPlaygroundImages(data(), ['shot.png'], async () => { throw { response: { status: 503, data: { message: 'media storage is disabled' } } }; });
  assert.deepEqual(disabled.content, [
    { type: 'image', name: 'shot.png', bytes: png.length, omitted: true },
    { type: 'image', name: 'image-2.jpeg', bytes: jpeg.length, omitted: true },
    { type: 'text', text: 'describe these' },
  ]);
  assert.ok(api.isOmittedImage(disabled.content[0]));
  assert.equal(api.isStoredImage(disabled.content[0]), false);

  // A reported-and-swallowed failure (413/415) is the same empty-id fallback.
  const rejected = await api.persistPlaygroundImages(data(), [], async () => '');
  assert.deepEqual(rejected.content.map(p => p.omitted ?? null), [true, true, null]);
  assert.deepEqual(rejected.content[0], { type: 'image', name: 'image-1.png', bytes: png.length, omitted: true });

  // A partial outcome keeps each image's own result — never all-or-nothing.
  const partial = await api.persistPlaygroundImages(data(), ['a.png', 'b.jpeg'], async (_, name) => (name === 'a.png' ? '01OK' : ''));
  assert.deepEqual(partial.content, [
    { type: 'image', media_id: '01OK', name: 'a.png', bytes: png.length },
    { type: 'image', name: 'b.jpeg', bytes: jpeg.length, omitted: true },
    { type: 'text', text: 'describe these' },
  ]);
});

test('persisting leaves remote URLs, plain strings and restored parts unuploaded', async () => {
  let uploads = 0;
  const upload = async () => { uploads += 1; return '01NOPE'; };
  const remote = { content: [{ type: 'image_url', image_url: { url: 'https://cdn.example/a.png' } }] };
  assert.deepEqual((await api.persistPlaygroundImages(remote, [], upload)).content, remote.content);
  assert.deepEqual(await api.persistPlaygroundImages({ content: 'plain text' }, [], upload), { content: 'plain text' });
  assert.deepEqual(await api.persistPlaygroundImages({}, [], upload), {});
  // Already-persisted parts survive a second round trip untouched, either shape.
  const restored = { content: [{ type: 'image', media_id: '01OLD', name: 'a.png', bytes: 12 }, { type: 'image', name: 'b.png', bytes: 12, omitted: true }] };
  assert.deepEqual(await api.persistPlaygroundImages(restored, [], upload), restored);
  assert.equal(uploads, 0, 'nothing without an inline data-URI is ever uploaded');
  // Non-content keys ride along verbatim.
  const mixed = await api.persistPlaygroundImages({ content: [{ type: 'image_url', image_url: { url: 'data:image/webp;base64,AA' } }], tool_calls: [{ id: 't' }] }, [], async () => '01W');
  assert.deepEqual(mixed.tool_calls, [{ id: 't' }]);
  assert.deepEqual(mixed.content, [{ type: 'image', media_id: '01W', name: 'image-1.webp', bytes: 25 }]);
  // Without an uploader it degrades to the strip-and-omit behaviour exactly.
  const noUploader = await api.persistPlaygroundImages({ content: [{ type: 'image_url', image_url: { url: 'data:image/png;base64,AA' } }] }, ['x.png']);
  assert.deepEqual(noUploader, api.stripPlaygroundImages({ content: [{ type: 'image_url', image_url: { url: 'data:image/png;base64,AA' } }] }, ['x.png']));
});

test('image guards reject foreign shapes rather than half-matching them', () => {
  for (const value of [null, undefined, 'image', 42, {}, { type: 'text' }, { type: 'image' }, { type: 'image', media_id: '' }, { type: 'image', media_id: 5 }, { type: 'image', media_id: '01K', omitted: true }]) {
    assert.equal(api.isStoredImage(value), false, JSON.stringify(value) ?? String(value));
  }
  assert.equal(api.isStoredImage({ type: 'image', media_id: '01K' }), true);
  assert.equal(api.isOmittedImage({ type: 'image', media_id: '01K' }), false);
});

test('errors surface the backend message and status, with a fallback otherwise', () => {
  for (const status of [400, 401, 403, 404, 409, 413, 503]) {
    const error = { response: { status, data: { message: `failure ${status}` } } };
    assert.equal(api.playgroundErrorMessage(error, 'fallback'), `failure ${status}`);
    assert.equal(api.playgroundErrorStatus(error), status);
  }
  for (const error of [new Error('network'), undefined, null, {}, { response: {} }, { response: { data: {} } }, { response: { data: { message: '' } } }, { response: { data: { message: 42 } } }]) {
    assert.equal(api.playgroundErrorMessage(error, 'Try again'), 'Try again');
    assert.equal(api.playgroundErrorStatus(error), 0);
  }
});

test('failures propagate without retrying or swallowing the request', async () => {
  failure = { response: { status: 503, data: { message: 'store unavailable' } } };
  const operations = [
    () => api.listPlaygroundConversations(),
    () => api.createPlaygroundConversation({ title: 'T' }),
    () => api.getPlaygroundConversation('c1'),
    () => api.patchPlaygroundConversation('c1', { title: 'T' }),
    () => api.deletePlaygroundConversation('c1'),
    () => api.forkPlaygroundConversation('c1', 2),
    () => api.listPlaygroundMessages('c1'),
    () => api.appendPlaygroundMessages('c1', [{ role: 'user', provider_key: 'p', model: 'm', data: {} }]),
    () => api.truncatePlaygroundMessages('c1', 2),
  ];
  assert.equal(operations.length, 9, 'all nine endpoints are covered');
  for (const operation of operations) {
    const before = calls.length;
    await assert.rejects(operation, error => error === failure);
    assert.equal(calls.length, before + 1);
  }
});

test('per-account defaults round-trip and carry no user id', async () => {
  // An account that never saved a preset reads `{}`, not a 404 — the page
  // always asks, so "no preset" must not be an error path.
  response = undefined;
  assert.deepEqual(await api.getPlaygroundDefaults(), {});
  response = { model: 'openai/gpt-4o', mcp_sets: ['ops'] };
  assert.deepEqual(await api.getPlaygroundDefaults(), response);

  // Bodies are rebuilt from the allowlist: the endpoint rejects unknown
  // fields, and the owner is the authenticated account server-side, so no
  // user id is ever put on the wire.
  await api.savePlaygroundDefaults({ model: 'openai/gpt-4o', skills: ['research'], user_id: 'someone-else', nope: 1 });
  await api.savePlaygroundDefaults({});
  assert.deepEqual(calls, [
    ['get', '/chats/defaults'],
    ['get', '/chats/defaults'],
    ['put', '/chats/defaults', { model: 'openai/gpt-4o', skills: ['research'] }],
    ['put', '/chats/defaults', {}],
  ]);
});

test('named presets send the whole list and carry only allowlisted fields', async () => {
  // A list is never `null`: the page iterates it without a nil check, and an
  // account that never saved one is not an error path.
  response = undefined;
  assert.deepEqual(await api.listChatPresets(), []);
  response = { presets: [] };
  assert.deepEqual(await api.listChatPresets(), []);
  response = { presets: [{ id: 'p1', name: 'Research', model: 'openai/gpt-4o', skills: ['web'] }] };
  assert.deepEqual(await api.listChatPresets(), [{ ...response.presets[0], scope: 'personal', can_edit: true }]);

  // The body is rebuilt from the allowlist — the endpoint rejects unknown
  // fields — and the owner is the authenticated account server-side, so no
  // user id reaches the wire. A new entry sends `id: ''`; identity is the
  // server's to assign.
  response = { presets: [] };
  await api.saveChatPresets([
    { id: '', name: 'New', model: 'openai/gpt-4o', owner_user_id: 'someone-else', nope: 1 },
    { id: 'p1', name: 'Research', frontend_tools: [] },
  ]);
  // Deleting is the same call with the entry left out.
  await api.saveChatPresets([]);
  assert.deepEqual(calls, [
    ['get', '/chats/presets'],
    ['get', '/chats/presets'],
    ['get', '/chats/presets'],
    ['put', '/chats/presets', { presets: [
      { id: '', name: 'New', model: 'openai/gpt-4o' },
      // An explicit empty selection survives; it means "no browser tools",
      // which is not the same as leaving the field out.
      { id: 'p1', name: 'Research', frontend_tools: [] },
    ] }],
    ['put', '/chats/presets', { presets: [] }],
  ]);
});

test('workspace presets expose ownership and use item CRUD', async () => {
  response = { presets: [{ id: 'w1', name: 'Shared', can_edit: false, owner_user_id: 'u1' }] };
  assert.deepEqual(await api.listWorkspaceChatPresets(), [{ ...response.presets[0], scope: 'workspace' }]);

  response = { id: 'w2', name: 'Derived', can_edit: true };
  assert.deepEqual(
    await api.createWorkspaceChatPreset({ name: 'Derived', model: 'openai/gpt-4o', scope: 'personal', nope: 1 }),
    { ...response, scope: 'workspace' },
  );
  response = { id: 'w2', name: 'Derived v2', can_edit: true };
  await api.updateWorkspaceChatPreset('w/2', { name: 'Derived v2', frontend_tools: [] });
  await api.deleteWorkspaceChatPreset('w/2');

  assert.deepEqual(calls, [
    ['get', '/chats/workspace-presets'],
    ['post', '/chats/workspace-presets', { name: 'Derived', model: 'openai/gpt-4o' }],
    ['put', '/chats/workspace-presets/w%2F2', { name: 'Derived v2', frontend_tools: [] }],
    ['delete', '/chats/workspace-presets/w%2F2'],
  ]);
});

test('routes and derived titles stay bounded and URL safe', () => {
  assert.equal(api.playgroundRoute('c1'), '/chats/c1');
  assert.equal(api.playgroundRoute('a/b'), '/chats/a%2Fb');
  assert.equal(api.playgroundTitleFrom('  hello   there \n world '), 'hello there world');
  assert.equal(api.playgroundTitleFrom(''), 'Untitled conversation');
  assert.equal(api.playgroundTitleFrom('   '), 'Untitled conversation');
  assert.equal(api.playgroundTitleFrom(undefined), 'Untitled conversation');
  const long = api.playgroundTitleFrom('x'.repeat(500));
  assert.equal(long.length, 60);
  assert.ok(long.endsWith('…'));
  assert.equal(api.playgroundTitleFrom('x'.repeat(60)).length, 60);
});

test('PDF, audio and video attachments persist as stored file parts', async () => {
  const pdf = 'data:application/pdf;base64,JVBE';
  const data = () => ({ content: [
    { type: 'file', file: { filename: 'report.pdf', file_data: pdf } },
    { type: 'input_audio', input_audio: { data: 'AUDIO', format: 'mp3' } },
    { type: 'video_url', video_url: { url: 'data:video/mp4;base64,VID' } },
    { type: 'text', text: '<file name="q.sql">\nselect 1\n</file>' },
  ] });
  const uploaded = [];
  const stored = await api.persistPlaygroundImages(data(), ['report.pdf', 'talk.mp3', 'clip.mp4'], async (url, name) => {
    uploaded.push([url, name]);
    return `01F${uploaded.length}`;
  });
  assert.deepEqual(uploaded.map(u => u[1]), ['report.pdf', 'talk.mp3', 'clip.mp4']);
  assert.equal(uploaded[1][0], 'data:audio/mpeg;base64,AUDIO');
  assert.deepEqual(stored.content[0], { type: 'file', media_id: '01F1', name: 'report.pdf', bytes: pdf.length, mime_type: 'application/pdf', attachment: true });
  assert.equal(stored.content[1].mime_type, 'audio/mpeg');
  assert.equal(stored.content[2].mime_type, 'video/mp4');
  // Text files are already text: nothing to upload, stored verbatim.
  assert.deepEqual(stored.content[3], data().content[3]);

  // Without storage they degrade to visible descriptors, never inline bytes.
  const stripped = api.stripPlaygroundImages(data(), ['report.pdf']);
  assert.deepEqual(stripped.content[0], { type: 'file', name: 'report.pdf', bytes: pdf.length, mime_type: 'application/pdf', attachment: true, omitted: true });
  assert.ok(!JSON.stringify(stripped).includes('AUDIO'));
});
