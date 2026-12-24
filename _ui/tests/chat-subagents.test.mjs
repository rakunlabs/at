import assert from 'node:assert/strict';
import { test } from 'node:test';
import { moduleURL } from './typescript-module.mjs';

const {
  backgroundReport, parseBackgroundReport, foregroundResult, subagentSpend, subagentTranscript, subagentElapsed,
  orderSubagents, subagentToolDefinition, subagentIdFrom, subagentStatusLabel,
} = await import(await moduleURL(new URL('../src/lib/helper/chat-subagents.ts', import.meta.url)));

const run = (over = {}) => ({ id: 'sub_01ABC', agent_name: 'explore', description: 'find auth', status: 'completed', result: 'done "here"', event_count: 0, reported: false, created_at: '2026-01-01T00:00:00Z', ...over });

test('tool definition lists the agents as an enum and in the catalog', () => {
  const def = subagentToolDefinition([{ name: 'general', description: 'General' }, { name: 'reviewer', description: 'Reviews\nchanges' }]);
  assert.equal(def.function.name, 'subagent');
  assert.deepEqual(def.function.parameters.properties.agent.enum, ['general', 'reviewer']);
  assert.match(def.function.description, /- reviewer: Reviews changes/);
  assert.deepEqual(def.function.parameters.required, ['agent', 'description', 'prompt']);
  // Without a list the general agent is still offered.
  assert.deepEqual(subagentToolDefinition([]).function.parameters.properties.agent.enum, ['general']);
});

test('background report round-trips and survives quotes and newlines', () => {
  const text = backgroundReport([run({ description: 'a "quoted"\nlabel' }), run({ id: 'sub_02', status: 'failed', error: 'boom' })], [run({ id: 'sub_03', status: 'running', description: 'still' })]);
  const parsed = parseBackgroundReport(text);
  assert.equal(parsed.reports.length, 2);
  assert.equal(parsed.reports[0].description, 'a "quoted" label');
  assert.equal(parsed.reports[0].body, 'done "here"');
  assert.equal(parsed.reports[1].status, 'failed');
  assert.match(parsed.reports[1].body, /Error: boom/);
  assert.match(parsed.stillRunning, /sub_03/);
  assert.equal(parseBackgroundReport('hello <subagent-report'), null);
  assert.equal(parseBackgroundReport('<subagent-report broken'), null);
});

test('foreground result names the session for continuation', () => {
  assert.match(foregroundResult(run()), /^session_id: sub_01ABC\n\ndone/);
  assert.match(foregroundResult(run({ status: 'failed', error: 'x' })), /^Error: subagent failed \(session_id: sub_01ABC\): x/);
  assert.equal(subagentIdFrom(foregroundResult(run())), 'sub_01ABC');
  const withFiles = foregroundResult(run({ artifacts: [{ media_id: 'm', name: 'a.png', content_type: 'image/png', size_bytes: 1, markdown: '![a](media:m)' }] }));
  assert.match(withFiles, /- a\.png: !\[a\]\(media:m\)/);
});

test('transcript pairs results and progress with their calls', () => {
  const items = subagentTranscript([
    { seq: 1, kind: 'tool_call', data: { id: 'c1', name: 'read_file', arguments: '{"path":"a"}' } },
    { seq: 2, kind: 'progress', data: { id: 'c1', text: 'reading' } },
    { seq: 3, kind: 'tool_result', data: { id: 'c1', name: 'read_file', result: 'ok' } },
    { seq: 4, kind: 'tool_result', data: { id: 'orphan', name: 'x', result: 'r' } },
    { seq: 5, kind: 'text', data: { text: 'answer', final: true } },
    { seq: 6, kind: 'error', data: { error: 'late' } },
  ]);
  assert.equal(items.length, 4);
  assert.equal(items[0].call.function.name, 'read_file');
  assert.equal(items[0].result, 'ok');
  assert.equal(items[0].progress, 'reading');
  assert.equal(items[1].result, 'r');
  assert.deepEqual([items[2].type, items[2].final], ['text', true]);
  assert.equal(items[3].type, 'error');
});

test('elapsed, order and labels', () => {
  assert.equal(subagentElapsed({ created_at: '2026-01-01T00:00:00Z', started_at: '2026-01-01T00:00:00Z', completed_at: '2026-01-01T00:03:05Z' }), '3m 05s');
  assert.equal(subagentElapsed({ created_at: '2026-01-01T00:00:00Z' }, Date.parse('2026-01-01T00:00:42Z')), '42s');
  const ordered = orderSubagents([
    run({ id: 'a', completed_at: '2026-01-01T00:01:00Z' }),
    run({ id: 'b', status: 'running' }),
    run({ id: 'c', completed_at: '2026-01-01T00:02:00Z' }),
  ]);
  assert.deepEqual(ordered.map(r => r.id), ['b', 'c', 'a']);
  assert.equal(subagentStatusLabel({ status: 'completed' }), 'finished');
  assert.equal(subagentStatusLabel({ status: 'cancelled' }), 'stopped');
});

test('subagent spending adds up and keeps unpriced calls apart', () => {
  assert.deepEqual(subagentSpend([
    { model_calls: 3, unpriced_calls: 1, input_tokens: 1000, output_tokens: 50, cost_cents: 1.5 },
    { model_calls: 2, unpriced_calls: 0, input_tokens: 500, output_tokens: 20, cost_cents: 0.5 },
    {}, // a run from before spending was kept
  ]), { calls: 5, priced: 4, unpriced: 1, cents: 2, input: 1500, output: 70 });
});
