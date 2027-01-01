import assert from 'node:assert/strict';
import { readFile } from 'node:fs/promises';
import { test } from 'node:test';
import ts from 'typescript';

const source = await readFile(new URL('../src/lib/helper/task-work.ts', import.meta.url), 'utf8');
const code = ts.transpileModule(source, { compilerOptions: { target: ts.ScriptTarget.ES2022, module: ts.ModuleKind.ES2022 } }).outputText;
const { stageStates, workLine, workActions, approveLabel, workGroups, formatCents, lines, partLine } = await import(`data:text/javascript;base64,${Buffer.from(code).toString('base64')}`);

const work = over => ({ task_id: 't', title: 'T', mine: true, status: 'waiting', waiting_for: 'approval', stage: 'approve', spec: { kind: 'software' }, deliverable: { version: 'v' }, notes: [], stages: [], ...over });

test('stages follow the current stage and its latest attempt', () => {
  assert.deepEqual(Object.values(stageStates(work({ status: 'draft' }))), Array(6).fill('todo'));
  assert.deepEqual(stageStates(work({ status: 'running', stage: 'check' })), { plan: 'passed', produce: 'passed', check: 'running', verify: 'todo', approve: 'todo', deliver: 'todo' });
  assert.equal(stageStates(work({ waiting_for: 'problem', stage: 'verify', stages: [{ stage: 'verify', status: 'failed' }] })).verify, 'failed');
  assert.deepEqual(Object.values(stageStates(work({ status: 'done', stage: 'deliver' }))), Array(6).fill('passed'));
});

test('only the owner decides, and failed checks cannot be approved', () => {
  assert.ok(workActions(work({})).approve);
  assert.ok(workActions(work({ waiting_for: 'problem', stage: 'verify' })).approve);
  assert.ok(!workActions(work({ waiting_for: 'problem', stage: 'check' })).approve);
  assert.ok(!workActions(work({ deliverable: undefined })).approve);
  assert.ok(workActions(work({ waiting_for: 'plan', deliverable: undefined })).approve);
  assert.ok(!Object.values(workActions(work({ mine: false }))).some(Boolean));
  assert.deepEqual(workActions(work({ status: 'running' })), { start: false, stop: true, note: true, approve: false, reject: false, continue: false, edit: false });
});

test('labels say what approving does', () => {
  assert.equal(approveLabel(work({})), 'Approve and merge');
  assert.equal(approveLabel(work({ spec: { kind: 'media' }, waiting_for: 'problem' })), 'Approve and deliver anyway');
  assert.equal(workLine(work({})), 'Ready to merge');
  assert.equal(workLine(work({ status: 'running', stage: 'produce', round: 2, activity: 'dev_bash' })), 'Produce, attempt 2 · dev_bash');
});

test('the queue separates what waits for me from what waits for others', () => {
  const groups = workGroups([work({ task_id: 'a' }), work({ task_id: 'b', waiting_for: 'question' }), work({ task_id: 'c', status: 'running' }), work({ task_id: 'd', mine: false }), work({ task_id: 'e', status: 'done' })]);
  assert.deepEqual(groups.map(g => [g.id, g.items.map(i => i.task_id)]), [['you', ['b']], ['ready', ['a']], ['running', ['c']], ['others', ['d']]]);
});

test('unpriced calls are not shown as free', () => {
  assert.equal(formatCents(250), '$2.50');
  assert.equal(formatCents(0, 2), '$0.00 + 2 unpriced calls');
  assert.deepEqual(lines(' a \n\n b'), ['a', 'b']);
});

test('parts say what they wait for, and only a stuck one enters the queue', () => {
  const parts = [{ title: 'a', status: 'done' }, { title: 'b', status: 'running' }, { title: 'c', status: 'draft', after: [1, 2] }, { title: 'd', after: null }];
  assert.deepEqual(parts.map(p => partLine(p, parts)), ['done', 'running', 'after part 2', 'not started']);
  const parent = { task_id: 't', title: 'T', part: 1 };
  assert.deepEqual(workGroups([work({ status: 'running', parent }), work({ task_id: 'p', waiting_for: 'problem', parent })]).map(g => g.items.map(i => i.task_id)), [['p']]);
  assert.ok(!workActions(work({ status: 'draft', parent })).start);
  assert.equal(approveLabel(work({ waiting_for: 'plan', parts })), 'Approve and start 4 parts');
});
