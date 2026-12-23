import assert from 'node:assert/strict';
import { readFile } from 'node:fs/promises';
import { test } from 'node:test';
import ts from 'typescript';

const load = async (path) => {
  const source = await readFile(new URL(path, import.meta.url), 'utf8');
  const code = ts.transpileModule(source, { compilerOptions: { target: ts.ScriptTarget.ES2022, module: ts.ModuleKind.ES2022 } }).outputText;
  return import(`data:text/javascript;base64,${Buffer.from(code).toString('base64')}`);
};
const { recordedNodeStates } = await load('../src/lib/workflow/recorded-run.ts');

test('a recorded run maps to canvas states', () => {
  const states = recordedNodeStates({
    steps: [
      { node_id: 'a', status: 'completed', runs: 3, duration_ms: 5 },
      { node_id: 'b', status: 'failed', runs: 1, duration_ms: 1, error: 'boom' },
      { node_id: 'c', status: 'skipped', runs: 0, duration_ms: 0 },
      { node_id: 'd', status: 'handled', runs: 1, duration_ms: 0, error: 'x' },
      { node_id: 'e', status: 'running', runs: 1, duration_ms: 0 },
    ],
    data: { steps: { a: { output: { data: 1 } }, b: { omitted: true } } },
  });
  assert.deepEqual(states.a.data, { data: 1 });
  assert.equal(states.a.invocations, 3);
  assert.equal(states.b.error, 'boom');
  assert.equal(states.b.data_omitted, true);
  assert.equal(states.c.skipped, true);
  assert.equal(states.d.error_policy, 'continue');
  assert.equal(states.e.status, 'error');
  assert.deepEqual(recordedNodeStates({}), {});
});

// A page's guard runs before the router sees the change, and cancelling puts
// the address back without the router noticing either event.
test('leave guard keeps the page when the reader stays', async () => {
  const listeners = {};
  globalThis.window = { addEventListener: (name, fn) => { listeners[name] = fn; } };
  globalThis.location = { hash: '#/other' };
  let answer = false;
  globalThis.confirm = () => answer;
  const script = await readFile(new URL('../public/leave-guard.js', import.meta.url), 'utf8');
  (0, eval)(script);
  const { guardLeaving } = await load('../src/lib/helper/leave-guard.ts');
  const change = (oldURL) => { let stopped = false; listeners.hashchange({ oldURL, stopImmediatePropagation: () => { stopped = true; } }); return stopped; };

  assert.equal(change('http://x/#/edit'), false, 'no guard');
  const remove = guardLeaving(() => 'Leave?');
  assert.equal(change('http://x/#/edit'), true);
  assert.equal(location.hash, '#/edit');
  assert.equal(change('http://x/#/other'), true, 'the restoring change is hidden too');
  location.hash = '#/edit?tab=2';
  assert.equal(change('http://x/#/edit'), false, 'query changes stay on the page');
  answer = true;
  location.hash = '#/other';
  assert.equal(change('http://x/#/edit'), false);
  remove();
  answer = false;
  assert.equal(change('http://x/#/edit'), false);
});
