import assert from 'node:assert/strict';
import { test } from 'node:test';
import { readFile } from 'node:fs/promises';
import { createHash } from 'node:crypto';
import { moduleURL } from './typescript-module.mjs';

const { urlBase64ToBytes, bytesEqual, deviceLabel, notificationRoute, endpointHash } =
  await import(await moduleURL(new URL('../src/lib/helper/channel-push.ts', import.meta.url)));

test('VAPID key decodes from unpadded base64url', () => {
  const raw = Buffer.from(Array.from({ length: 65 }, (_, i) => (i * 37) & 0xff));
  const key = raw.toString('base64url');
  const bytes = urlBase64ToBytes(key);
  assert.equal(bytes.length, 65);
  assert.deepEqual(Buffer.from(bytes), raw);
  assert.ok(bytesEqual(bytes.buffer, bytes));
  assert.ok(!bytesEqual(new Uint8Array(65).buffer, bytes));
  assert.ok(!bytesEqual(null, bytes));
});

test('device labels name browser and system', () => {
  assert.equal(deviceLabel('Mozilla/5.0 (Macintosh; Intel Mac OS X 14_0) AppleWebKit/605 Version/17 Safari/605'), 'Safari on macOS');
  assert.equal(deviceLabel('Mozilla/5.0 (Linux; Android 14) AppleWebKit/537 Chrome/130 Mobile Safari/537'), 'Chrome on Android');
  assert.equal(deviceLabel('Mozilla/5.0 (Windows NT 10.0) Chrome/130 Safari/537 Edg/130'), 'Edge on Windows');
  assert.equal(deviceLabel('curl'), 'Browser');
});

test('notification routes stay inside Channels and Chats', () => {
  assert.deepEqual(notificationRoute('/channels/abc?thread=x', 'w1'), { route: '/channels/abc?thread=x', workspace: 'w1' });
  assert.deepEqual(notificationRoute('/chats/c1', 'w1'), { route: '/chats/c1', workspace: 'w1' });
  assert.equal(notificationRoute('/chatsevil', '').route, '/channels');
  assert.equal(notificationRoute('https://evil.example/', '').route, '/channels');
  assert.equal(notificationRoute('/settings/users', '').route, '/channels');
  assert.equal(notificationRoute(undefined, undefined).workspace, '');
});

test('endpoint hash matches the server', async () => {
  const endpoint = 'https://push.example.com/abc';
  assert.equal(await endpointHash(endpoint), createHash('sha256').update(endpoint).digest('hex'));
});

test('the notification settings open above the workbench that launches them', async () => {
  const chat = await readFile(new URL('../src/pages/Chat.svelte', import.meta.url), 'utf8');
  const layer = condition => {
    const at = chat.indexOf(`{#if ${condition}}`);
    assert.ok(at >= 0, condition);
    return Number(chat.slice(at).match(/class="fixed inset-0 z-\[?(\d+)\]?/)[1]);
  };
  assert.ok(layer('showChatNotifications') > layer('showWorkbench'));
});

test('service worker shows pushes and opens only channel routes', async () => {
  const source = await readFile(new URL('../public/workspace-media.js', import.meta.url), 'utf8');
  const listeners = {};
  const shown = [];
  const opened = [];
  const posted = [];
  const self = {
    registration: { scope: 'https://at.example/app/', showNotification: async (title, opts) => shown.push({ title, opts }) },
    clients: { matchAll: async () => globalThis.__windows, openWindow: async url => opened.push(url), claim: async () => {} },
    addEventListener: (type, fn) => { listeners[type] = fn; },
    skipWaiting: async () => {},
  };
  new Function('self', 'caches', 'fetch', source)(self, {}, async () => { throw new Error('no network'); });
  let waited;
  listeners.push({ data: { json: () => ({ title: 'ops needs your approval', body: 'Wants to run deploy', tag: 'approval-1', url: '/channels/c1', workspace_id: 'w1', kind: 'approval' }) }, waitUntil: p => { waited = p; } });
  await waited;
  assert.equal(shown[0].title, 'ops needs your approval');
  assert.equal(shown[0].opts.requireInteraction, true);
  assert.equal(shown[0].opts.data.url, '/channels/c1');

  globalThis.__windows = [];
  const click = data => ({ notification: { data, close() {} }, waitUntil: p => { waited = p; } });
  listeners.notificationclick(click({ url: 'https://evil.example', workspace_id: 'w1' }));
  await waited;
  assert.equal(opened[0], 'https://at.example/app/#/channels?ws=w1');

  const other = [];
  globalThis.__windows = [
    { url: 'https://at.example/other-app/', postMessage: m => other.push(m), focus: async () => {} },
    { url: 'https://at.example/app/#/chats', postMessage: m => posted.push(m), focus: async () => {} },
  ];
  listeners.notificationclick(click({ url: '/channels/c1?thread=t', workspace_id: 'w2' }));
  await waited;
  assert.deepEqual(posted[0], { type: 'at-open-route', route: '/channels/c1?thread=t', workspace_id: 'w2' });
  assert.equal(other.length, 0, 'a window outside the scope was targeted');

  // A Chats question keeps its notification until it is opened, and opens
  // the conversation.
  listeners.push({ data: { json: () => ({ title: 'A question is waiting for you', body: 'Deploy', tag: 'chat-c9', url: '/chats/c9', workspace_id: 'w1', kind: 'chat_waiting' }) }, waitUntil: p => { waited = p; } });
  await waited;
  assert.equal(shown[1].opts.requireInteraction, true);
  assert.equal(shown[1].opts.data.url, '/chats/c9');
  globalThis.__windows = [];
  listeners.notificationclick(click({ url: '/chats/c9', workspace_id: 'w1' }));
  await waited;
  assert.equal(opened[1], 'https://at.example/app/#/chats/c9?ws=w1');
});
