import assert from 'node:assert/strict';
import { readFile } from 'node:fs/promises';
import { test } from 'node:test';

const chat = await readFile(new URL('../src/pages/Chat.svelte', import.meta.url), 'utf8');
const navbar = await readFile(new URL('../src/lib/components/Navbar.svelte', import.meta.url), 'utf8');

test('chat panel toggles live in the shell navbar, not the scrolling title', () => {
  assert.match(navbar, /\{#if storeNavbar\.chatPanels\}/);
  for (const panel of ['Conversations', 'Session']) {
    assert.match(navbar, new RegExp(`chatPanels\\?\\.toggle${panel}\\(\\)`));
  }
  assert.match(navbar, /aria-expanded=\{storeNavbar\.chatPanels\.conversationsOpen\}/);
  assert.match(navbar, /aria-expanded=\{storeNavbar\.chatPanels\.sessionOpen\}/);
  const title = chat.slice(chat.indexOf('<!-- Title block:'), chat.indexOf('</header>', chat.indexOf('<!-- Title block:')));
  assert.doesNotMatch(title, /PanelLeft|PanelRight|showConversations|showSessionPanel/);
  assert.match(title, /conversationTitle/);
});

test('below lg the chats list is a modal drawer that closes after a pick', () => {
  assert.match(chat, /\{#if conversationsDocked\}\s*\{@render conversationList\(\)\}\s*\{:else\}/);
  assert.match(chat, /<dialog\s+class="chats-drawer"[\s\S]*?node\.showModal\(\)[\s\S]*?onclose=\{\(\) => \(showConversations = false\)\}/);
  assert.match(chat, /onSelect=\{id => \{ selectConversation\(id\); if \(!conversationsDocked\) showConversations = false; \}\}/);
  assert.doesNotMatch(chat, /aria-label="Close chats sidebar"/);
});

test('chat publishes reactive panel state and removes controls on destruction', () => {
  assert.match(chat, /\$effect\(\(\) => \{\s*storeNavbar\.chatPanels = \{\s*conversationsOpen: showConversations,\s*sessionOpen: showSessionPanel,/);
  assert.match(chat, /onDestroy\(\(\) => \{\s*storeNavbar\.chatPanels = null;/);
});

test('manage on the device tools strip opens the matching workbench group', () => {
  // The session sidebar is already open on wide screens, so opening it did nothing.
  const start = chat.indexOf('{#if activeBrowserTools.length > 0}');
  const strip = chat.slice(start, chat.indexOf('{/if}\n', start));
  assert.match(strip, /openToolGroup\(activeLocalServers\.length > 0 \? 'browser-mcp' : 'browser-extensions'\)/);
  assert.doesNotMatch(strip, /showSessionPanel/);
  for (const id of ['browser-mcp', 'browser-extensions']) {
    assert.match(chat, new RegExp(`<details class="text-xs" id="${id}">`));
  }
});
