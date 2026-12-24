import assert from 'node:assert/strict';
import { readFile } from 'node:fs/promises';
import { test } from 'node:test';
import { moduleURL } from './typescript-module.mjs';

const c = await import(await moduleURL(new URL('../src/lib/helper/chat-compaction.ts', import.meta.url)));
const load = async path => JSON.parse(await readFile(new URL(`../../internal/server/${path}`, import.meta.url), 'utf8'));
const vectors = await load('testdata/chat-compaction.json');
const prompts = await load('chat-compaction-prompts.json');

for (const v of vectors.cases) {
  test(`compaction: ${v.name}`, () => {
    assert.deepEqual(c.recentTail(v.messages, v.keep), v.tail);
    assert.equal(c.compactionTranscript(v.messages, v.target), v.transcript);
  });
}

test('limits, checkpoint and prompts are the ones background runs use', () => {
  for (const [window, ceiling, room] of vectors.windows) assert.deepEqual([c.compactionCeiling(window), c.summaryRoom(window)], [ceiling, room]);
  assert.equal(c.checkpointMessage('## Objective\n- ship', '[User]: earlier'), vectors.checkpoint);
  assert.equal(c.compactionPrompt(false), `${prompts.new}\n\n${prompts.shared}`);
  assert.equal(c.compactionPrompt(true), `${prompts.update}\n\n${prompts.shared}`);
  assert.equal(c.COMPACTION_NUDGE, prompts.nudge);
  assert.match(c.compactionPrompt(false, 'auth'), /focus on: auth$/);
});

test('a checkpoint splits back into its parts', () => {
  assert.deepEqual(c.checkpointParts(c.checkpointMessage('S', 'R')), { summary: 'S', recent: 'R' });
  assert.deepEqual(c.checkpointParts(c.checkpointMessage('S')), { summary: 'S', recent: '' });
  assert.deepEqual(c.checkpointParts('[Summary of the earlier conversation]\n\nold'), { summary: '[Summary of the earlier conversation]\n\nold', recent: '' });
  assert.equal(c.isStructuredSummary('## Objective\n- x'), true);
  assert.equal(c.isStructuredSummary('Sure, here is a summary'), false);
});

test('older history is marked when it could not all be read', () => {
  const messages = [{ role: 'user', text: 'a' }, { role: 'assistant', text: 'b' }];
  assert.match(c.compactionTranscript(messages, 1000, true), /^\[Earlier messages omitted\]/);
  assert.equal(c.recentTail(messages, 1000, true).start, 0);
});
