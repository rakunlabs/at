import assert from 'node:assert/strict';
import { test } from 'node:test';
import { moduleURL } from './typescript-module.mjs';

const {
  ChannelSocket, reconnectDelay, parseMentions, mentionQueryAt, filterMentionCandidates,
  continuesGroup, startsNewDay, mergeMessages, channelTitle, mentionHandle,
  channelErrorMessage, channelReadTarget, readThreadWidth, clampThreadWidth,
  draftKey, loadDraft, saveDraft, DRAFTS_KEY, DRAFTS_MAX,
  noteTyping, clearTyping, pruneTyping, typingPlace, typingLabel, TYPING_TTL_MS, routingTitle,
  firstUnread, applyRunStep, stepsSummary, formatStepTime, filterSwitcher,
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

test('channelErrorMessage prefers the server reason, never the generic 500', () => {
  const resp = (status, message) => ({ response: { status, data: { message } } });
  assert.equal(channelErrorMessage(resp(403, 'only channel owners can rename this channel'), 'x'), 'only channel owners can rename this channel');
  assert.equal(channelErrorMessage(resp(503, 'file storage is not configured'), 'x'), 'file storage is not configured');
  assert.equal(channelErrorMessage(resp(500, 'channel operation failed'), 'Could not rename.'), 'Could not rename.');
  assert.equal(channelErrorMessage(resp(400, '  '), 'fallback'), 'fallback');
  assert.equal(channelErrorMessage({ code: 'ERR_NETWORK' }, 'Message not sent.'), 'Message not sent. The server could not be reached.');
  assert.equal(channelErrorMessage(null, 'fallback'), 'fallback');
});

test('channelReadTarget marks the newest message in view', () => {
  const list = [{ id: '01A' }, { id: '01C' }, { id: '~sending', local: 'sending' }];
  assert.equal(channelReadTarget(list, ''), '01C');
  assert.equal(channelReadTarget(list, '01A'), '01C');
  assert.equal(channelReadTarget(list, '01C'), '');
  assert.equal(channelReadTarget(list, '01A', false), '');
  assert.equal(channelReadTarget([], undefined), '');
});

test('firstUnread skips own messages but not automated ones', () => {
  const list = [
    { id: '1', author_kind: 'user', author_id: 'me' }, { id: '2', author_kind: 'user', author_id: 'me' },
    { id: '3', author_kind: 'user', author_id: 'me', via: { kind: 'workflow', name: 'n' } }, { id: '4', author_kind: 'agent', author_id: 'a' },
  ];
  assert.equal(firstUnread(list, '1', 'me'), '3');
  assert.equal(firstUnread(list, '3', 'me'), '4');
  assert.equal(firstUnread(list, '4', 'me'), '');
  assert.equal(firstUnread(list, '', 'me'), '');
});

test('run steps update in place and ignore gaps', () => {
  let steps = applyRunStep(undefined, 0, { tool: 'a', status: 'running', ms: 0 });
  steps = applyRunStep(steps, 0, { tool: 'a', status: 'ok', ms: 1200 });
  assert.deepEqual(steps, [{ tool: 'a', status: 'ok', ms: 1200 }]);
  assert.equal(applyRunStep(steps, 5, { tool: 'z', status: 'ok', ms: 1 }).length, 1);
  assert.equal(stepsSummary([...steps, { tool: 'b', status: 'error', ms: 300 }]), '2 tool calls · 1.5s · 1 failed');
  assert.equal(formatStepTime(125000), '2m 5s');
});

test('quick switcher ranks by prefix, then news', () => {
  const list = [{ key: '1', label: 'my-dev', unread: 3 }, { key: '2', label: 'dev', unread: 0 }, { key: '3', label: 'ops', unread: 1 }];
  assert.deepEqual(filterSwitcher(list, '#dev').map(e => e.key), ['2', '1']);
  assert.deepEqual(filterSwitcher(list, '').map(e => e.key), ['1', '3', '2']);
});

test('reaction emoji are unique and match what the server accepts', async () => {
  const { EMOJI_GROUPS } = await import(await moduleURL(new URL('../src/lib/helper/emoji-data.ts', import.meta.url)));
  const all = EMOJI_GROUPS.flatMap(g => g.items.map(i => i.slice(0, i.indexOf(' '))));
  assert.ok(all.length > 1000);
  assert.equal(new Set(all).size, all.length);
  for (const e of all) {
    assert.ok([...e].length <= 16 && Buffer.byteLength(e) <= 64, e);
    for (const c of e) {
      const o = c.codePointAt(0);
      assert.ok(o === 0x200d || o === 0xfe0f || (o >= 0xe0020 && o <= 0xe007f) || (o >= 0x1f000 && o <= 0x1faff) || (o >= 0x2000 && o < 0x3000 && /\p{S}/u.test(c)), e);
    }
  }
});

test('thread width is restored and clamped', () => {
  assert.equal(readThreadWidth({ getItem: () => '600' }), 600);
  assert.equal(readThreadWidth({ getItem: () => '100' }), 448);
  assert.equal(readThreadWidth({ getItem: () => 'nope' }), 448);
  assert.equal(readThreadWidth({ getItem: () => null }), 448);
  assert.equal(clampThreadWidth(900, 1000), 680);
  assert.equal(clampThreadWidth(200, 1000), 320);
  assert.equal(clampThreadWidth(500, 500), 320);
});

test('drafts are kept per account, channel and thread', () => {
  const data = new Map();
  const storage = { getItem: k => data.get(k) ?? null, setItem: (k, v) => data.set(k, v) };
  const main = draftKey('u1', 'c1');
  const reply = draftKey('u1', 'c1', 'm1');
  saveDraft(main, 'hello', storage, 1000);
  saveDraft(reply, 'in thread', storage, 1000);
  assert.equal(loadDraft(main, storage, 2000), 'hello');
  assert.equal(loadDraft(reply, storage, 2000), 'in thread');
  assert.equal(loadDraft(draftKey('u2', 'c1'), storage, 2000), '');
  // Empty text removes the draft.
  saveDraft(main, '  ', storage, 3000);
  assert.equal(loadDraft(main, storage, 3000), '');
  // Old drafts expire.
  assert.equal(loadDraft(reply, storage, 1000 + 31 * 24 * 3600 * 1000), '');
  // Bounded: the oldest drafts are dropped.
  for (let i = 0; i < DRAFTS_MAX + 5; i++) saveDraft(draftKey('u1', `c${i}`), 'x', storage, 10000 + i);
  assert.equal(Object.keys(JSON.parse(data.get(DRAFTS_KEY))).length, DRAFTS_MAX);
  assert.equal(loadDraft(draftKey('u1', 'c0'), storage, 20000), '');
  // Corrupt storage reads as empty.
  data.set(DRAFTS_KEY, 'not json');
  assert.equal(loadDraft(main, storage), '');
});

test('typing notices expire and name others only', () => {
  const name = id => ({ u1: 'Ada', u2: 'Bob', u3: 'Cem' })[id] || id;
  const here = typingPlace('c1');
  let s = noteTyping({}, here, 'u1', 1000);
  assert.equal(typingLabel(s, here, 'me', name, 1500), 'Ada is typing…');
  assert.equal(typingLabel(s, here, 'u1', name, 1500), '');
  assert.equal(typingLabel(s, typingPlace('c1', 't1'), 'me', name, 1500), '');
  s = noteTyping(s, here, 'u2', 1200);
  assert.equal(typingLabel(s, here, 'me', name, 1500), 'Ada and Bob are typing…');
  s = noteTyping(s, here, 'u3', 1300);
  assert.equal(typingLabel(s, here, 'me', name, 1500), 'Several people are typing…');
  s = clearTyping(s, here, 'u3');
  assert.equal(typingLabel(s, here, 'me', name, 1500), 'Ada and Bob are typing…');
  assert.equal(typingLabel(s, here, 'me', name, 1000 + TYPING_TTL_MS + 1), 'Bob is typing…');
  assert.deepEqual(pruneTyping(s, 10_000_000), {});
});

test('socket sends throttled typing only for subscribed channels', () => {
  const { socket, sockets } = harness();
  socket.start();
  sockets[0].open();
  socket.typing('c1', '', 1000);
  assert.equal(sockets[0].sent.filter(c => c.type === 'typing').length, 0);
  socket.subscribe(['c1']);
  socket.typing('c1', '', 1000);
  socket.typing('c1', '', 2000);
  socket.typing('c1', 't1', 2000);
  socket.typing('c1', '', 4000);
  const sent = sockets[0].sent.filter(c => c.type === 'typing');
  assert.deepEqual(sent, [{ type: 'typing', channel: 'c1', thread: '' }, { type: 'typing', channel: 'c1', thread: 't1' }, { type: 'typing', channel: 'c1', thread: '' }]);
});

test('routing title lists the reason and scores, highest first', () => {
  const nameOf = (_k, id) => ({ a1: 'billing', a2: 'infra' })[id] || id;
  assert.equal(routingTitle({}, nameOf), '');
  assert.equal(
    routingTitle({ routing: { reason: 'no agent is a clear fit', scores: { a2: 0.3, _needs_agent: 0.9, a1: 0.42 } } }, nameOf),
    'no agent is a clear fit\nNeeds an agent: 90%\n@billing: 42%\n@infra: 30%',
  );
});

test('streamed answer text appends in order and restarts per model call', async () => {
  const { applyStreamedText } = await import(await moduleURL(new URL('../src/lib/helper/channels.ts', import.meta.url)));
  let s = applyStreamedText(undefined, { call: 1, offset: 0, text: 'Let me ' });
  s = applyStreamedText(s, { call: 1, offset: 7, text: 'check.' });
  assert.deepEqual(s, { call: 1, text: 'Let me check.' });
  // A duplicate or a gap leaves the text unchanged.
  assert.equal(applyStreamedText(s, { call: 1, offset: 0, text: 'Let me ' }), s);
  assert.equal(applyStreamedText(s, { call: 1, offset: 40, text: 'x' }), s);
  // An older call is ignored; a newer one starts over (only from its start).
  assert.equal(applyStreamedText(s, { call: 0, offset: 0, text: 'old' }), s);
  assert.equal(applyStreamedText(s, { call: 2, offset: 5, text: 'mid' }), s);
  assert.deepEqual(applyStreamedText(s, { call: 2, offset: 0, text: 'Done' }), { call: 2, text: 'Done' });
  assert.equal(applyStreamedText(undefined, { call: 1, offset: 3, text: 'x' }), undefined);
});

test('thread commands are parsed only when exact', async () => {
  const { parseChannelCommand, channelCommandSuggestions } = await import(await moduleURL(new URL('../src/lib/helper/channels.ts', import.meta.url)));
  const members = [{ kind: 'agent', id: 'a1', name: 'Release Lead' }, { kind: 'user', id: 'u1', name: 'Ada' }];
  assert.deepEqual(parseChannelCommand('/summarize', members), { name: 'summarize', agentId: '', focus: '' });
  assert.deepEqual(parseChannelCommand('/summarize the release date @Release-Lead', members), { name: 'summarize', agentId: 'a1', focus: 'the release date' });
  assert.deepEqual(parseChannelCommand('  /retry @release-lead  ', members), { name: 'retry', agentId: 'a1', focus: '' });
  // A person's handle is not an agent; it stays in the focus.
  assert.deepEqual(parseChannelCommand('/summarize for @Ada', members), { name: 'summarize', agentId: '', focus: 'for @Ada' });
  assert.equal(parseChannelCommand('/retry please', members), null);
  assert.equal(parseChannelCommand('/summarized', members), null);
  assert.equal(parseChannelCommand('see /summarize', members), null);
  assert.deepEqual(channelCommandSuggestions('/').map(c => c.name), ['summarize', 'retry', 'reflect']);
  assert.deepEqual(channelCommandSuggestions('/re').map(c => c.name), ['retry', 'reflect']);
  assert.deepEqual(channelCommandSuggestions('/re x'), []);
  assert.deepEqual(channelCommandSuggestions('hi'), []);
});

test('mentions work with non-ASCII names', () => {
  const members = [{ kind: 'agent', id: 'a', name: 'Çizer' }, { kind: 'user', id: 'u', name: 'Işıl Öz' }];
  assert.deepEqual(parseMentions('@Çizer çiz, @ışıl-öz ve @Işıl-Öz.', members).map(m => m.id), ['a', 'u']);
  assert.deepEqual(parseMentions('ş@Çizer', members), []);
  assert.deepEqual(mentionQueryAt('selam @Çi', 9), { start: 6, query: 'Çi' });
});
