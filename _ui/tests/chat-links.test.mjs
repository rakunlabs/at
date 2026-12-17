import assert from 'node:assert/strict';
import { test } from 'node:test';
import { readFile } from 'node:fs/promises';

// playground.ts pulls in axios; the link helper is pure, so evaluate it alone.
const source = await readFile(new URL('../src/lib/api/playground.ts', import.meta.url), 'utf8');
const start = source.indexOf('export const playgroundRoute');
const end = source.indexOf('\n}\n', source.indexOf('export function playgroundHref')) + 3;
const snippet = source.slice(start, end).replace(/: string/g, '');
const { playgroundRoute, playgroundHref } = await import(`data:text/javascript;base64,${Buffer.from(snippet).toString('base64')}`);

test('chat links carry the workspace so a new tab opens the same chat', () => {
  assert.equal(playgroundRoute('a b'), '/chats/a%20b');
  assert.equal(playgroundHref('c1', 'ws 1'), '#/chats/c1?ws=ws%201');
  assert.equal(playgroundHref('', 'w'), '#/chats?ws=w');
  assert.equal(playgroundHref('c1', ''), '#/chats/c1');
});

test('the new-tab workspace is taken from chat routes only', async () => {
  const listener = await readFile(new URL('../src/lib/helper/channel-push-listener.ts', import.meta.url), 'utf8');
  assert.match(listener, /isNotificationRoute\(route\) \|\| route === '\/chats'/);
});
