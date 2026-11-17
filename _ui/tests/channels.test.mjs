import assert from 'node:assert/strict';
import { test } from 'node:test';
import { moduleURL } from './typescript-module.mjs';

const {
  ChannelSocket, reconnectDelay, parseMentions, mentionQueryAt, filterMentionCandidates,
  continuesGroup, startsNewDay, mergeMessages, channelTitle, mentionHandle,
} = await import(await moduleURL(new URL('../src/lib/helper/channels.ts', import.meta.url)));

class FakeSocket {
  constructor(url) { this.url = url; this.readyState = 0; this.sent = []; this.onopen = this.onmessage = this.onclose = this.onerror = null; }
  send(data) { this.sent.push(JSON.parse(data)); }
  close() { this.readyState = 3; this.onclose?.({}); }
  open() { this.readyState = 1; this.onmessage({ data: JSON.stringify({ type: 'ready' }) }); }
  emit(ev) { this.onmessage({ data: JSON.stringify(ev) }); }
}

function harness() {
  const sockets = [], timers = [], events = [], status = [];
  let resyncs = 0;
  const socket = new ChannelSocket({
    url: () => 'ws://x/api/v1/channels/ws',
    create: url => { const s = new FakeSocket(url); sockets.push(s); return s; },
    onEvent: ev => events.push(ev),
    onResync: () => { resyncs++; },
    onStatus: ok => status.push(ok),
    setTimer: (fn, ms) => { timers.push({ fn, ms }); return timers.length; },
    clearTimer: () => {},
  });
  return { socket, sockets, timers, events, status, resyncs: () => resyncs };
}

test('subscriptions are sent on ready and re-sent after a reconnect, which resyncs', () => {
  const h = harness();
  h.socket.start();
  h.socket.subscribe(['c1']); // not open yet: remembered, not sent
  assert.equal(h.sockets[0].sent.length, 0);
  h.sockets[0].open();
  assert.deepEqual(h.sockets[0].sent, [{ type: 'subscribe', channels: ['c1'] }]);
  assert.equal(h.resyncs(), 0, 'the first connection is not a resync');
  h.socket.subscribe(['c1', 'c2']);
  assert.deepEqual(h.sockets[0].sent.at(-1), { type: 'subscribe', channels: ['c2'] });

  h.sockets[0].emit({ type: 'message.created', channel: 'c1', message: 'm1' });
  assert.deepEqual(h.events.map(e => e.type), ['message.created']);

  h.sockets[0].close();
  assert.equal(h.timers.length, 1);
  h.timers[0].fn();
  h.sockets[1].open();
  assert.deepEqual(h.sockets[1].sent, [{ type: 'subscribe', channels: ['c1', 'c2'] }]);
  assert.equal(h.resyncs(), 1);
  h.sockets[1].emit({ type: 'resync' });
  assert.equal(h.resyncs(), 2);
  assert.deepEqual(h.status, [true, false, true]);
});

test('stop prevents reconnects; unsubscribe is sent once', () => {
  const h = harness();
  h.socket.start();
  h.sockets[0].open();
  h.socket.subscribe(['a']);
  h.socket.unsubscribe(['a', 'never']);
  assert.deepEqual(h.sockets[0].sent.at(-1), { type: 'unsubscribe', channels: ['a'] });
  h.socket.stop();
  assert.equal(h.timers.length, 0);
});

test('reconnect backoff grows and is capped', () => {
  assert.deepEqual([0, 1, 2, 3, 10].map(reconnectDelay), [500, 1000, 2000, 4000, 15000]);
});

const members = [
  { kind: 'agent', id: 'a1', name: 'reviewer' },
  { kind: 'agent', id: 'a2', name: 'Release Bot' },
  { kind: 'user', id: 'u1', name: 'ayse' },
];

test('mentions resolve whole handles of members, once each', () => {
  assert.equal(mentionHandle('Release Bot'), 'Release-Bot');
  const got = parseMentions('@reviewer and @release-bot, also @Reviewer. email a@reviewer.com @nobody', members);
  assert.deepEqual(got, [{ kind: 'agent', id: 'a1' }, { kind: 'agent', id: 'a2' }]);
  assert.deepEqual(parseMentions('hi @ayse.', members), [{ kind: 'user', id: 'u1' }]);
});

test('autocomplete finds the @word at the caret and ranks agents and prefixes first', () => {
  assert.deepEqual(mentionQueryAt('hello @rev', 10), { start: 6, query: 'rev' });
  assert.equal(mentionQueryAt('mail a@b', 8), null);
  assert.equal(mentionQueryAt('@rev done', 9), null);
  assert.deepEqual(filterMentionCandidates(members, 'r').map(m => m.id), ['a2', 'a1']);
  assert.deepEqual(filterMentionCandidates(members, '').map(m => m.id), ['a2', 'a1', 'u1']);
});

test('grouping, day separators and merging', () => {
  const a = { id: '01', author_kind: 'user', author_id: 'u', created_at: '2026-11-15T10:00:00Z' };
  const b = { id: '02', author_kind: 'user', author_id: 'u', created_at: '2026-11-15T10:03:00Z' };
  const c = { id: '03', author_kind: 'user', author_id: 'u', created_at: '2026-11-15T10:30:00Z' };
  const d = { id: '04', author_kind: 'agent', author_id: 'u', created_at: '2026-11-15T10:31:00Z' };
  assert.equal(continuesGroup(a, b), true);
  assert.equal(continuesGroup(b, c), false);
  assert.equal(continuesGroup(c, d), false);
  assert.equal(startsNewDay(undefined, a), true);
  assert.equal(startsNewDay(a, b), false);
  const merged = mergeMessages([a, c], [{ ...c, content: 'edited' }, b]);
  assert.deepEqual(merged.map(m => m.id), ['01', '02', '03']);
  assert.equal(merged[2].content, 'edited');
});

test('DM titles name the other members', () => {
  const dm = { kind: 'dm', name: '', members: [{ kind: 'user', id: 'me', name: 'me' }, { kind: 'agent', id: 'a', name: 'reviewer' }] };
  assert.equal(channelTitle(dm, 'me'), 'reviewer');
  assert.equal(channelTitle({ kind: 'public', name: 'dev' }, 'me'), 'dev');
});

test('routing notes explain who answers', async () => {
  const { routingNote } = await import(await moduleURL(new URL('../src/lib/helper/channels.ts', import.meta.url)));
  const nameOf = (_k, id) => ({ a: 'atlas', b: 'ada' })[id] || id;
  const a = { kind: 'agent', id: 'a' }, b = { kind: 'agent', id: 'b' };
  assert.equal(routingNote({ author_kind: 'user', mentions: [a, b], referenced: [b], routing: { by: 'judge', picked: [a] } }, nameOf), 'Only mentioned: @ada');
  assert.equal(routingNote({ author_kind: 'user', mentions: [a] }, nameOf), '');
  assert.equal(routingNote({ author_kind: 'user', mentions: [], routing: { by: 'judge', picked: [a] } }, nameOf), 'Answering: @atlas (picked by the judge)');
  assert.equal(routingNote({ author_kind: 'user', mentions: [], routing: { by: 'none', picked: [], reason: 'no judge configured; mention an agent with @' } }, nameOf), 'No agent will answer — no judge configured; mention an agent with @');
  assert.equal(routingNote({ author_kind: 'user', mentions: [], routing: { by: 'none', picked: [], reason: 'no agent here answers unmentioned messages' } }, nameOf), '');
  assert.equal(routingNote({ author_kind: 'agent', mentions: [] }, nameOf), '');
});

test('channel file limits refuse empty, oversized and excess files', async () => {
  const { admitChannelFiles, formatFileSize, isPreviewableImage, CHANNEL_FILE_MAX_BYTES } =
    await import(await moduleURL(new URL('../src/lib/helper/channels.ts', import.meta.url)));
  const files = [{ name: 'a', size: 10 }, { name: 'empty', size: 0 }, { name: 'big', size: CHANNEL_FILE_MAX_BYTES + 1 }, { name: 'b', size: 5 }];
  const res = admitChannelFiles(8, files);
  assert.deepEqual(res.accepted, [0, 3]);
  assert.equal(res.refused.length, 2);
  assert.equal(admitChannelFiles(10, [{ name: 'c', size: 1 }]).accepted.length, 0);
  assert.equal(formatFileSize(2048), '2 KB');
  assert.equal(formatFileSize(3 << 20), '3.0 MB');
  assert.ok(isPreviewableImage('image/png'));
  assert.ok(!isPreviewableImage('image/svg+xml'));
});

test('reactions toggle optimistically', async () => {
  const { toggleReaction } = await import(await moduleURL(new URL('../src/lib/helper/channels.ts', import.meta.url)));
  let list = toggleReaction([], '👍', 'me', true);
  assert.deepEqual(list, [{ emoji: '👍', count: 1, users: ['me'] }]);
  list = toggleReaction(list, '👍', 'me', true);
  assert.equal(list[0].count, 1);
  list = toggleReaction([{ emoji: '👍', count: 1, users: ['you'] }], '👍', 'me', true);
  assert.equal(list[0].count, 2);
  list = toggleReaction(list, '👍', 'you', false);
  list = toggleReaction(list, '👍', 'me', false);
  assert.deepEqual(list, []);
});

test('search snippets render matches without HTML', async () => {
  const { snippetParts } = await import(await moduleURL(new URL('../src/lib/helper/channels.ts', import.meta.url)));
  assert.deepEqual(snippetParts('the «billing» run <b>'), [
    { text: 'the ', hit: false }, { text: 'billing', hit: true }, { text: ' run <b>', hit: false },
  ]);
  assert.deepEqual(snippetParts('plain'), [{ text: 'plain', hit: false }]);
});

test('an agent answer names the agents it consulted', async () => {
  const { routingNote } = await import(await moduleURL(new URL('../src/lib/helper/channels.ts', import.meta.url)));
  const nameOf = (_k, id) => ({ a2: 'critic' })[id] || id;
  assert.equal(routingNote({ author_kind: 'agent', mentions: [], referenced: [{ kind: 'agent', id: 'a2' }] }, nameOf), 'Asked @critic privately');
  assert.equal(routingNote({ author_kind: 'agent', mentions: [], referenced: [] }, nameOf), '');
});

test('channel routes match the server form', async () => {
  const { channelRoute, channelPlace } = await import(await moduleURL(new URL('../src/lib/helper/channels.ts', import.meta.url)));
  assert.equal(channelRoute('c1'), '/channels/c1');
  assert.equal(channelRoute('c1', { thread: 't1' }), '/channels/c1?thread=t1');
  assert.equal(channelRoute('c1', { thread: 't', message: 'm' }), '/channels/c1?thread=t&message=m');
  assert.equal(channelPlace({ kind: 'dm', name: 'x' }), 'Direct message');
  assert.equal(channelPlace({ kind: 'public', name: 'ops' }), '#ops');
});

test('judge choices say how each provider answers', async () => {
  const { judgeChoices } = await import(await moduleURL(new URL('../src/lib/helper/channels.ts', import.meta.url)));
  const got = judgeChoices([
    { key: 'codex', type: 'openai', auth_type: 'chatgpt', models: ['gpt-5.5-mini'] },
    { key: 'openai', type: 'openai', models: ['gpt-6-luna'] },
    { key: 'laya', type: 'systemone' },
  ]);
  assert.deepEqual(got.map(c => [c.value, c.label]), [
    ['laya', 'decision service'],
    ['openai', 'OpenAI Decisions API'],
    ['codex/gpt-5.5-mini', 'chat model (chatgpt sign-in)'],
  ]);
});
