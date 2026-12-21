import assert from 'node:assert/strict';
import { readFile } from 'node:fs/promises';
import { test } from 'node:test';
import ts from 'typescript';

const source = await readFile(new URL('../src/pages/Chat.svelte', import.meta.url), 'utf8');

const helperSource = await readFile(new URL('../src/lib/helper/chat-tool-selections.ts', import.meta.url), 'utf8');
const code = ts.transpileModule(helperSource, {
  compilerOptions: { target: ts.ScriptTarget.ES2022, module: ts.ModuleKind.ES2022 },
}).outputText;
const { initialWorkbenchSetup, newWorkbenchSetup, normalizeWorkbenchSetup, ownedDeveloperSpaces, workbenchSetupsEqual, maxIterationsFromInput, maxIterationsInput, effectiveMaxIterations } = await import(`data:text/javascript;base64,${Buffer.from(code).toString('base64')}`);

test('shipped setup enables whoami and copies browser defaults', () => {
  const frontend = ['question'];
  const setup = initialWorkbenchSetup(frontend);
  assert.deepEqual(setup.builtin_tools, ['whoami']);
  assert.deepEqual(setup.frontend_tools, frontend);
  setup.frontend_tools.push('todo_read');
  assert.deepEqual(frontend, ['question']);
});

test('normalization preserves explicit none, migrates todos and copies selections', () => {
  const input = { model: 'p/m', reasoning_effort: 'high', system_prompt: 'Prompt', mcp_sets: ['ops', 'ops'], skills: ['docs'], builtin_tools: ['todo_read', 'whoami', 'whoami'], frontend_tools: [] };
  const setup = normalizeWorkbenchSetup(input, ['question']);
  assert.deepEqual(setup, { ...input, mcp_sets: ['ops'], builtin_tools: ['whoami'], frontend_tools: ['todo_read'], mcp_code_mode: true, developer_tools: false, developer_mode: 'ask', developer_space: '', developer_spaces: [], background: false, max_iterations: 0 });
  assert.deepEqual(normalizeWorkbenchSetup({ builtin_tools: [], frontend_tools: [] }, ['question']).frontend_tools, []);
  assert.deepEqual(normalizeWorkbenchSetup({}, ['question']).builtin_tools, []);
  assert.deepEqual(normalizeWorkbenchSetup({}, ['question']).frontend_tools, ['question']);
  setup.skills.push('another');
  assert.deepEqual(input.skills, ['docs']);
  assert.equal(workbenchSetupsEqual(setup, normalizeWorkbenchSetup(setup)), true);
});

test('foreign config values cannot become prompts or tool selections', () => {
  const setup = normalizeWorkbenchSetup({ model: false, reasoning_effort: 3, system_prompt: {}, skills: 'docs', mcp_sets: [null, 'ops', 3], builtin_tools: ['whoami', false], frontend_tools: {} });
  assert.deepEqual(setup, { model: '', reasoning_effort: '', system_prompt: '', skills: [], mcp_sets: ['ops'], builtin_tools: ['whoami'], frontend_tools: [], mcp_code_mode: true, developer_tools: false, developer_mode: 'ask', developer_space: '', developer_spaces: [], background: false, max_iterations: 0 });
});

test('new chat restores the entire account setup without re-enabling disabled tools', () => {
  const defaults = normalizeWorkbenchSetup({ model: 'p/m', reasoning_effort: 'high', system_prompt: 'Saved prompt', skills: ['docs'], builtin_tools: [], frontend_tools: [] });
  const next = newWorkbenchSetup(defaults, ['p/other', 'p/m']);
  assert.deepEqual(next, defaults);
  next.skills.push('changed');
  assert.deepEqual(defaults.skills, ['docs']);
  assert.equal(newWorkbenchSetup(defaults, ['p/other']).model, 'p/other');
  assert.equal(newWorkbenchSetup(defaults, []).model, '');
});

test('preset equality ignores selection order but detects every setup field', () => {
  const setup = normalizeWorkbenchSetup({ model: 'p/m', reasoning_effort: 'high', system_prompt: 'Prompt', skills: ['one', 'two'], mcp_sets: ['ops'], builtin_tools: ['whoami'], frontend_tools: ['question'] });
  assert.equal(workbenchSetupsEqual(setup, { ...setup, skills: ['two', 'one'] }), true);
  for (const field of ['model', 'reasoning_effort', 'system_prompt']) {
    assert.equal(workbenchSetupsEqual(setup, { ...setup, [field]: 'different' }), false, field);
  }
  for (const field of ['skills', 'mcp_sets', 'builtin_tools', 'frontend_tools']) {
    assert.equal(workbenchSetupsEqual(setup, { ...setup, [field]: [] }), false, field);
  }
});

test('MCP-only setups preserve an explicit empty selection across new chats', () => {
  const setup = normalizeWorkbenchSetup({ developer_mcp: ['box/echo', 'box/echo'], local_mcp: [] });
  assert.equal(setup.developer_tools, false);
  assert.deepEqual(setup.developer_mcp, ['box/echo']);
  assert.deepEqual(newWorkbenchSetup(setup, []).local_mcp, []);
  assert.equal(workbenchSetupsEqual(setup, normalizeWorkbenchSetup({ developer_mcp: ['box/echo'] })), false);
});

test('Chats configures documentation skills directly without an agent binding', () => {
  assert.doesNotMatch(source, /agent_id|boundAgent|Choose an agent/);
  assert.match(source, /type WorkbenchTab = 'prompt' \| 'skills' \| 'tools' \| 'providers' \| 'commands'/);
  assert.match(source, /\{ id: 'skills', label: 'Skills' \}/);
  assert.match(source, /Add reusable Markdown instructions and reference resources\. Skills do not grant tools\./);
  assert.match(source, /skills: \[\.\.\.selectedSkillNames\]/);
});

test('Workbench is top-aligned and grows downward within the viewport', () => {
  assert.match(source, /fixed inset-0[^"\n]*items-start[^"\n]*overflow-y-auto/);
  assert.match(source, /max-h-\[calc\(100dvh-2rem\)\]/);
});

test('max_iterations is normalized and part of setup equality', () => {
  assert.equal(normalizeWorkbenchSetup({ max_iterations: 50 }).max_iterations, 50);
  assert.equal(normalizeWorkbenchSetup({ max_iterations: 9999 }).max_iterations, 240);
  assert.equal(normalizeWorkbenchSetup({ max_iterations: -3 }).max_iterations, 0);
  assert.equal(normalizeWorkbenchSetup({ max_iterations: 'x' }).max_iterations, 0);
  // -1 is "no limit" and survives a round trip through the saved setup.
  assert.equal(normalizeWorkbenchSetup({ max_iterations: -1 }).max_iterations, -1);
  assert.equal(workbenchSetupsEqual(normalizeWorkbenchSetup({ max_iterations: 30 }), normalizeWorkbenchSetup({})), false);
});

test('background run is part of the setup, so presets and new chats carry it', () => {
  assert.equal(normalizeWorkbenchSetup({ background: true }).background, true);
  assert.equal(normalizeWorkbenchSetup({ background: 'yes' }).background, false);
  assert.equal(normalizeWorkbenchSetup({}).background, false);
  const defaults = normalizeWorkbenchSetup({ model: 'p/m', background: true });
  assert.equal(newWorkbenchSetup(defaults, ['p/m']).background, true);
  assert.equal(workbenchSetupsEqual(defaults, { ...defaults, background: false }), false);
  // Chat.svelte saves it with the setup and restores it from one.
  assert.match(source, /background: backgroundMode,/);
  assert.match(source, /backgroundMode = setup\.background && !backgroundBlockedBy;/);
});

test('the step field: empty is the default 60, 0 is no limit', () => {
  assert.equal(maxIterationsFromInput(''), 0);
  assert.equal(effectiveMaxIterations(maxIterationsFromInput('')), 60);
  assert.equal(maxIterationsFromInput('0'), -1);
  assert.equal(effectiveMaxIterations(maxIterationsFromInput('0')), Infinity);
  assert.equal(maxIterationsInput(-1), '0');
  assert.equal(maxIterationsInput(0), '');
  assert.equal(maxIterationsFromInput('75'), 75);
  assert.equal(maxIterationsInput(75), '75');
  assert.equal(maxIterationsFromInput('9999'), 240);
});

test('presets carry the shell approval mode; new chats always start at ask', () => {
  const setup = normalizeWorkbenchSetup({ developer_tools: true, developer_mode: 'all' });
  assert.equal(setup.developer_mode, 'all');
  assert.equal(normalizeWorkbenchSetup({ developer_tools: true, developer_mode: 'auto' }).developer_mode, 'auto');
  assert.equal(normalizeWorkbenchSetup({ developer_tools: true, developer_mode: 'yolo' }).developer_mode, 'ask');
  // Without the Developer Space tools the mode means nothing and never differs.
  assert.equal(normalizeWorkbenchSetup({ developer_tools: false, developer_mode: 'all' }).developer_mode, 'ask');
  assert.equal(workbenchSetupsEqual(setup, { ...setup, developer_mode: 'ask' }), false);
  // The account default seeds new chats: they never inherit a looser mode.
  assert.equal(newWorkbenchSetup(setup, []).developer_mode, 'ask');
  assert.equal(newWorkbenchSetup(setup, []).developer_tools, true);
  // Chat.svelte saves the mode with the setup and restores it from one.
  assert.match(source, /developer_mode: developerMode,/);
  assert.match(source, /developerMode = setup\.developer_mode;/);
});

test('a changed preset can be saved under its own name or discarded', () => {
  assert.match(source, /const modifiedPreset = \$derived\.by\(\(\) => \{\s*if \(!appliedPresetId \|\| activePresetId\) return undefined;/);
  assert.match(source, /async function saveChangesToPreset\(\)[\s\S]*?await writePreset\(preset\.scope, preset\.name, preset\);/);
  assert.match(source, /function discardPresetChanges\(\)[\s\S]*?applySetup\(normalizeWorkbenchSetup\(preset, FRONTEND_TOOL_NAMES\)\);/);
  // Clicking the changed preset asks before dropping the edits; cycling does not.
  assert.match(source, /if \(confirmDiscard && modifiedPreset\?\.id === preset\.id/);
  assert.match(source, /if \(next\) applyPreset\(next, false\);/);
  assert.match(source, />Save changes<\/button>/);
});

test('presets carry the Developer Space choice, and only the reader\'s own spaces apply', () => {
  const setup = normalizeWorkbenchSetup({ developer_tools: true, developer_space: 'laptop', developer_spaces: ['server', 'laptop', 'server'] });
  assert.equal(setup.developer_space, 'laptop');
  assert.deepEqual(setup.developer_spaces, ['server']);
  assert.equal(workbenchSetupsEqual(setup, { ...setup, developer_space: '' }), false);
  assert.equal(workbenchSetupsEqual(setup, { ...setup, developer_spaces: [] }), false);
  // Without the tools the choice means nothing and never makes setups differ.
  const off = normalizeWorkbenchSetup({ developer_space: 'laptop', developer_spaces: ['server'] });
  assert.equal(off.developer_space, '');
  assert.deepEqual(off.developer_spaces, []);
  const spaces = [{ id: 'def', is_default: true }, { id: 'laptop', is_default: false }, { id: 'server', is_default: false }];
  assert.deepEqual(ownedDeveloperSpaces(setup, spaces), { space: 'laptop', extra: ['server'] });
  // Someone else's (or a deleted) space falls back to the default one.
  assert.deepEqual(ownedDeveloperSpaces({ developer_space: 'theirs', developer_spaces: ['laptop', 'gone', 'def'] }, spaces), { space: '', extra: ['laptop'] });
  // The default space is stored as ''.
  assert.deepEqual(ownedDeveloperSpaces({ developer_space: 'def', developer_spaces: [] }, spaces), { space: '', extra: [] });
  // Before the list loads nothing is dropped.
  assert.deepEqual(ownedDeveloperSpaces(setup, []), { space: 'laptop', extra: ['server'] });
});
