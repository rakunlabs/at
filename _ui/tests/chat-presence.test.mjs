import assert from 'node:assert/strict';
import { readFile } from 'node:fs/promises';
import { beforeEach, test } from 'node:test';
import ts from 'typescript';

// The harness compiles one `.ts` module to a data URL with axios replaced.
let calls = [];
let response;
let failure;
globalThis.presenceAxiosMock = {
  create(config) {
    assert.deepEqual(config, { baseURL: 'api/v1' });
    return Object.fromEntries(['get', 'put', 'delete'].map(method => [method, async (...args) => {
      calls.push([method, ...args]);
      if (failure) throw failure;
      return { data: response };
    }]));
  },
};

const source = await readFile(new URL('../src/lib/api/chat-presence.ts', import.meta.url), 'utf8');
assert.doesNotMatch(source, /^import\s+(?!type\b)[^;]*from\s+'\.\.?\//m, 'chat-presence.ts must stay free of runtime relative imports');
const code = ts.transpileModule(source.replace("import axios from 'axios';", 'const axios = globalThis.presenceAxiosMock;'), {
  compilerOptions: { target: ts.ScriptTarget.ES2022, module: ts.ModuleKind.ES2022 },
}).outputText;
const presence = await import(`data:text/javascript;base64,${Buffer.from(code).toString('base64')}`);
delete globalThis.presenceAxiosMock;

beforeEach(() => { calls = []; response = undefined; failure = undefined; });

const holder = (over = {}) => ({ client_id: 'laptop', device: 'Linux · Firefox', since: '', heartbeat_at: '', draft: '', status: 'thinking', ...over });

test('one tab id per page load', () => {
  const id = presence.chatTabId();
  assert.match(id, /^[0-9a-f-]{36}$/);
  assert.equal(presence.chatTabId(), id);
});

test('device labels are short and never empty', () => {
  assert.equal(presence.deviceLabel('Mozilla/5.0 (Linux; Android 14) AppleWebKit/537.36 Chrome/126.0 Mobile Safari/537.36'), 'Android · Chrome');
  assert.equal(presence.deviceLabel('Mozilla/5.0 (X11; Linux x86_64; rv:128.0) Gecko/20100101 Firefox/128.0'), 'Linux · Firefox');
  assert.equal(presence.deviceLabel('Mozilla/5.0 (iPhone; CPU iPhone OS 17_5 like Mac OS X) AppleWebKit/605.1.15 Version/17.5 Mobile/15E148 Safari/604.1'), 'iOS · Safari');
  assert.equal(presence.deviceLabel('Mozilla/5.0 (Windows NT 10.0) AppleWebKit/537.36 Chrome/126.0 Safari/537.36 Edg/126.0'), 'Windows · Edge');
  assert.equal(presence.deviceLabel(''), 'another device');
});

test('the published draft is the tail of a long answer', () => {
  assert.equal(presence.presenceDraft('short'), 'short');
  const long = 'a'.repeat(50) + 'END';
  const tail = presence.presenceDraft(long, 10);
  assert.equal(tail.length, 10);
  assert.ok(tail.startsWith('…') && tail.endsWith('END'));
});

test('watch transitions: start, step changes, end', () => {
  // Nothing held: nothing to do.
  assert.deepEqual(presence.watchTransition(null, { holder: null, you: false }), { watch: null, reload: false });
  // This tab holds it: never watch itself.
  assert.deepEqual(presence.watchTransition(null, { holder: holder(), you: true }), { watch: null, reload: false });
  // Another device starts: watch, reload saved rows.
  const first = presence.watchTransition(null, { holder: holder({ draft: 'Hel' }), you: false });
  assert.equal(first.watch.draft, 'Hel');
  assert.equal(first.reload, true);
  // The answer grows: no reload.
  assert.equal(presence.watchTransition(first.watch, { holder: holder({ draft: 'Hello' }), you: false }).reload, false);
  // A tool runs or a new step restarts the draft: reload.
  assert.equal(presence.watchTransition(holder({ draft: 'Hello' }), { holder: holder({ draft: 'Hello', status: 'running dev_bash' }), you: false }).reload, true);
  assert.equal(presence.watchTransition(holder({ draft: 'Hello' }), { holder: holder({ draft: 'N' }), you: false }).reload, true);
  // The turn ends: stop watching and reload.
  assert.deepEqual(presence.watchTransition(holder(), { holder: null, you: false }), { watch: null, reload: true });
});

test('claims carry the tab, device, draft and intent', async () => {
  response = { holder: holder({ client_id: 'tab-1' }), you: true };
  await presence.claimChatPresence('a/b', { clientId: 'tab-1', device: 'Phone', draft: 'x', status: 'writing', renew: true });
  await presence.claimChatPresence('c1', { clientId: 'tab-1', device: 'Phone', force: true });
  assert.deepEqual(calls, [
    ['put', '/chats/conversations/a%2Fb/presence', { client_id: 'tab-1', device: 'Phone', draft: 'x', status: 'writing', renew: true, force: false }],
    ['put', '/chats/conversations/c1/presence', { client_id: 'tab-1', device: 'Phone', draft: '', status: '', renew: false, force: true }],
  ]);
});

test('a refused claim is a PresenceConflict with the holder', async () => {
  failure = { response: { status: 409, data: { holder: holder({ device: 'Laptop' }), you: false, revoked: true, message: 'this page was taken over by another device' } } };
  await assert.rejects(presence.claimChatPresence('c1', { clientId: 't' }), e => {
    assert.ok(e instanceof presence.PresenceConflict);
    assert.equal(e.state.holder.device, 'Laptop');
    assert.equal(e.state.revoked, true);
    assert.match(e.message, /taken over/);
    return true;
  });
  // Other failures pass through unchanged.
  const network = new Error('offline');
  failure = network;
  await assert.rejects(presence.claimChatPresence('c1', { clientId: 't' }), e => e === network);
});

test('read and release name the tab', async () => {
  response = { holder: null, you: false };
  assert.deepEqual(await presence.getChatPresence('c1', 'tab-1'), { holder: null, you: false });
  await presence.releaseChatPresence('c1', 'tab-1');
  assert.deepEqual(calls, [
    ['get', '/chats/conversations/c1/presence', { params: { client_id: 'tab-1' } }],
    ['delete', '/chats/conversations/c1/presence', { params: { client_id: 'tab-1' } }],
  ]);
});
