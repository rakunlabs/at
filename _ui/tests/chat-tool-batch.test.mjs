import assert from 'node:assert/strict';
import { readFile } from 'node:fs/promises';
import { test } from 'node:test';
import { moduleURL } from './typescript-module.mjs';

const { runToolBatches, toolBatchSize, parallelToolsPrompt } = await import(await moduleURL(new URL('../src/lib/helper/chat-tool-batch.ts', import.meta.url)));
const vectors = JSON.parse(await readFile(new URL('../../internal/server/testdata/chat-tool-batches.json', import.meta.url), 'utf8'));

for (const vector of vectors) {
  test(`batches: ${vector.name}`, () => {
    const calls = vector.calls.map(c => ({ ...c, readOnly: c.read_only }));
    const sizes = [];
    for (let i = 0; i < calls.length;) { sizes.push(toolBatchSize(calls, i)); i += sizes.at(-1); }
    assert.deepEqual(sizes, vector.batches);
  });
}

const read = name => ({ kind: 'builtin', name: 'whoami', args: {}, id: name });
const handlers = (log, run, alone = () => false) => ({
  describe: c => c, alone, run,
  onStart: batch => log.push(`start ${batch.map(c => c.id)}`),
  onSettled: c => log.push(`settled ${c.id}`),
  onResult: (c, result) => log.push(`result ${c.id}=${result}`),
});

test('calls overlap and results arrive in call order', async () => {
  const log = [], open = {};
  const done = runToolBatches([read('a'), read('b')], handlers(log, c => new Promise(resolve => { open[c.id] = resolve; })));
  assert.deepEqual(Object.keys(open), ['a', 'b'], 'both started before either finished');
  open.b('2');
  await new Promise(resolve => setTimeout(resolve, 0));
  assert.deepEqual(log, ['start a,b', 'settled b']);
  open.a('1');
  await done;
  assert.deepEqual(log, ['start a,b', 'settled b', 'settled a', 'result a=1', 'result b=2']);
});

test('a call waiting for the reader runs alone; Stop keeps finished results', async () => {
  const log = [];
  await runToolBatches([read('a'), read('b'), read('c')], handlers(log, async () => 'x', c => c.id === 'b'));
  assert.deepEqual(log.filter(l => l.startsWith('start')), ['start a', 'start b', 'start c']);

  const stopped = [];
  await assert.rejects(runToolBatches([read('a'), read('b')], handlers(stopped, async c => {
    if (c.id === 'b') return 'done';
    await new Promise(resolve => setTimeout(resolve, 5));
    throw new DOMException('Stopped', 'AbortError');
  })), { name: 'AbortError' });
  assert.equal(stopped.at(-1), 'result b=done');
});

test('the prompt mentions only offered tools', () => {
  assert.equal(parallelToolsPrompt(['whoami']), '');
  assert.doesNotMatch(parallelToolsPrompt(['whoami', 'url_fetch']), /dev_bash|batch_execute/);
  assert.match(parallelToolsPrompt(['dev_bash', 'batch_execute']), /session name.*batch_execute/);
});
