import assert from 'node:assert/strict';
import { readFile } from 'node:fs/promises';
import { test } from 'node:test';
import ts from 'typescript';

const read = file => readFile(new URL(file, import.meta.url), 'utf8');
const code = ts.transpileModule(await read('../src/lib/helper/terminal-touch.ts'), { compilerOptions: { target: ts.ScriptTarget.ES2022, module: ts.ModuleKind.ES2022 } }).outputText;
const touch = await import(`data:text/javascript;base64,${Buffer.from(code).toString('base64')}`);

test('a swipe goes to the program that asked for the mouse, else to scrollback or arrows', () => {
  for (const mode of ['vt200', 'drag', 'any']) {
    assert.equal(touch.touchScrollTarget(mode, 'alternate'), 'mouse');
    assert.equal(touch.touchScrollTarget(mode, 'normal'), 'mouse');
  }
  assert.equal(touch.touchScrollTarget('none', 'normal'), 'scrollback');
  assert.equal(touch.touchScrollTarget('none', 'alternate'), 'arrows');
  assert.equal(touch.touchScrollTarget('x10', 'alternate'), 'arrows');
});

test('slow movement adds up to whole steps in both directions', () => {
  assert.deepEqual(touch.takeSteps(10, 17), { steps: 0, rest: 10 });
  assert.deepEqual(touch.takeSteps(40, 17), { steps: 2, rest: 6 });
  assert.deepEqual(touch.takeSteps(-40, 17), { steps: -2, rest: -6 });
  // Before the first render the cell has no height.
  assert.deepEqual(touch.takeSteps(40, 0), { steps: 0, rest: 0 });
  assert.deepEqual(touch.takeSteps(40, NaN), { steps: 0, rest: 0 });
});

test('full screen restyles the running terminal instead of mounting another one', async () => {
  const page = await read('../src/pages/DeveloperSpaces.svelte');
  assert.equal(page.match(/<TerminalPanel /g).length, 1);
  assert.match(page, /class=\{terminalMaximized \? 'fixed inset-0/);
  assert.match(page, /onkeydowncapture=\{terminalFullScreenKey\}/);
  // A reload must not open the page inside full screen.
  assert.doesNotMatch(page.match(/const layout = \{[^}]*\}/)[0], /terminalMaximized/);
});
