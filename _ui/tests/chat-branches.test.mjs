import assert from 'node:assert/strict';
import { readFile } from 'node:fs/promises';
import { test } from 'node:test';
import ts from 'typescript';

const source = await readFile(new URL('../src/lib/helper/chat-branches.ts', import.meta.url), 'utf8');
const code = ts.transpileModule(source, { compilerOptions: { target: ts.ScriptTarget.ES2022, module: ts.ModuleKind.ES2022 } }).outputText;
const { branchPosition, branchTarget } = await import(`data:text/javascript;base64,${Buffer.from(code).toString('base64')}`);

test('orders alternatives by when they were written, active included', () => {
  const branches = [
    { id: 'b2', from_sequence: 4, started_at: '2026-01-01T10:05:00.5Z' },
    { id: 'b1', from_sequence: 4, started_at: '2026-01-01T10:00:00.123Z' },
    { id: 'other', from_sequence: 2, started_at: '2026-01-01T09:00:00Z' },
  ];
  const pos = branchPosition(branches, 4, '2026-01-01T10:03:00Z');
  assert.deepEqual(pos, { order: ['b1', '', 'b2'], index: 1 });
  assert.equal(branchTarget(pos, -1), 'b1');
  assert.equal(branchTarget(pos, 1), 'b2');
  assert.equal(branchTarget(pos, 2), '');
  assert.equal(branchPosition(branches, 3, ''), null);
  assert.equal(branchPosition(branches, null, ''), null, 'unsaved messages have no alternatives yet');
});

test('same-second times keep archived branches before the active one', () => {
  const pos = branchPosition([{ id: 'b', from_sequence: 1, started_at: '2026-01-01T10:00:00.900Z' }], 1, '2026-01-01T10:00:00Z');
  assert.deepEqual(pos.order, ['b', '']);
  const later = branchPosition([{ id: 'b', from_sequence: 1, started_at: '2026-01-01T10:00:01.100Z' }], 1, '2026-01-01T10:00:00Z');
  assert.deepEqual(later.order, ['', 'b']);
});
