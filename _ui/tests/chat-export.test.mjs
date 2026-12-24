import assert from 'node:assert/strict';
import { test } from 'node:test';
import { moduleURL } from './typescript-module.mjs';

const { chatExportName, chatJSON, chatMarkdown } = await import(await moduleURL(new URL('../src/lib/helper/chat-export.ts', import.meta.url)));
const chat = {
  title: 'Plan', system_prompt: 'Be brief',
  entries: [
    { message: { role: 'user', content: [{ type: 'image', name: 'a.png' }, { type: 'text', text: 'Look' }] }, created_at: '2026-12-24T10:00:00Z', model: 'p/m' },
    { message: { role: 'assistant', content: '', tool_calls: [{ id: '1', type: 'function', function: { name: 'whoami', arguments: '{"a":1}' } }] }, model: 'p/m' },
    { message: { role: 'tool', content: 'has ``` inside', tool_call_id: '1' } },
    { message: { role: 'assistant', content: 'Done' }, model: 'p/m' },
  ],
};

test('Markdown keeps every message and a fence that its content cannot close', () => {
  const md = chatMarkdown(chat);
  assert.match(md, /^# Plan\n/);
  assert.match(md, /## User\n\n_2026-12-24T10:00:00Z_\n\n\[image: a\.png\]\n\nLook/);
  assert.match(md, /Tool: whoami/);
  assert.match(md, /````\nhas ``` inside\n````/);
  assert.match(md, /## Assistant\n\n_p\/m_\n\nDone/);
});

test('JSON keeps the message fields; names are safe file names', () => {
  const data = JSON.parse(chatJSON(chat));
  assert.equal(data.messages.length, 4);
  assert.equal(data.messages[2].tool_call_id, '1');
  assert.equal(chatExportName('Çalışma: a/b?', 'md'), 'Çalışma-a-b.md');
  assert.equal(chatExportName('///', 'json'), 'chat.json');
});
