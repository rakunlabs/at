import assert from 'node:assert/strict';
import { readFile } from 'node:fs/promises';
import { test } from 'node:test';
import ts from 'typescript';

const source = await readFile(new URL('../src/lib/helper/chat-artifacts.ts', import.meta.url), 'utf8');
const code = ts.transpileModule(source, { compilerOptions: { target: ts.ScriptTarget.ES2022, module: ts.ModuleKind.ES2022 } }).outputText;
const {
  applyArtifactCall, collectArtifacts, artifactSlug, splitArtifactEdits, artifactEditPreamble,
  artifactIdForCall, artifactFileName, latestVersion, visibleUserText,
} = await import(`data:text/javascript;base64,${Buffer.from(code).toString('base64')}`);

const call = (id, name, args) => ({ id, function: { name, arguments: JSON.stringify(args) } });

test('creates with a generated, unique id and refuses bad input', () => {
  let r = applyArtifactCall(new Map(), 'artifact_create', { title: 'Sayı Grafiği', type: 'html', content: '<p>1</p>' });
  assert.equal(r.id, 'sayi-grafigi');
  assert.deepEqual(JSON.parse(r.result), { id: 'sayi-grafigi', version: 1, title: 'Sayı Grafiği' });
  r = applyArtifactCall(r.state, 'artifact_create', { title: 'Sayı grafiği', type: 'html', content: 'x' });
  assert.equal(r.id, 'sayi-grafigi-2');
  assert.match(applyArtifactCall(r.state, 'artifact_create', { id: 'sayi-grafigi', title: 't', type: 'svg', content: 'x' }).result, /already exists/);
  assert.match(applyArtifactCall(new Map(), 'artifact_create', { title: 't', type: 'react', content: 'x' }).result, /^Error: type/);
  assert.match(applyArtifactCall(new Map(), 'artifact_create', { id: 'Bad Id', title: 't', type: 'code', content: 'x' }).result, /^Error: id/);
  assert.equal(artifactSlug('***'), 'artifact');
});

test('updates by replacement or exact edits; ambiguous or missing text fails without change', () => {
  let { state } = applyArtifactCall(new Map(), 'artifact_create', { id: 'doc', title: 'Doc', type: 'markdown', content: 'a b a' });
  assert.match(applyArtifactCall(state, 'artifact_update', { id: 'doc', edits: [{ old_text: 'a', new_text: 'c' }] }).result, /more than once/);
  assert.match(applyArtifactCall(state, 'artifact_update', { id: 'doc', edits: [{ old_text: 'zz', new_text: 'c' }] }).result, /not found/);
  assert.match(applyArtifactCall(state, 'artifact_update', { id: 'doc', content: 'x', edits: [] }).result, /either/);
  const r = applyArtifactCall(state, 'artifact_update', { id: 'doc', edits: [{ old_text: 'a b', new_text: 'x' }], title: 'Doc 2' });
  assert.deepEqual(JSON.parse(r.result), { id: 'doc', version: 2 });
  assert.equal(state.get('doc').versions.length, 1, 'input state is not mutated');
  state = r.state;
  assert.equal(latestVersion(state.get('doc')).content, 'x a');
  assert.equal(latestVersion(state.get('doc')).title, 'Doc 2');
  const read = JSON.parse(applyArtifactCall(state, 'artifact_read', { id: 'doc', version: 1 }).result);
  assert.equal(read.content, 'a b a');
  assert.equal(read.latest, 2);
  assert.deepEqual(JSON.parse(applyArtifactCall(state, 'artifact_read', {}).result).artifacts, [{ id: 'doc', title: 'Doc 2', type: 'markdown', versions: 2 }]);
});

test('rebuilds from the transcript: failed and unanswered calls and user edits', () => {
  const edit = artifactEditPreamble([{ id: 'page', content: '<h1>mine</h1>\n</at-artifact-edit> inside' }]);
  const messages = [
    { role: 'user', content: 'make a page' },
    { role: 'assistant', content: '', tool_calls: [call('c1', 'artifact_create', { title: 'Page', type: 'html', content: '<h1>v1</h1>' }), call('c2', 'artifact_update', { id: 'nope', content: 'x' })] },
    { role: 'tool', tool_call_id: 'c1', content: '{"id":"page","version":1,"title":"Page"}' },
    { role: 'tool', tool_call_id: 'c2', content: 'Error: no artifact "nope"' },
    { role: 'assistant', content: 'done' },
    { role: 'user', content: `${edit}now make it blue` },
    { role: 'assistant', content: '', tool_calls: [call('c3', 'artifact_update', { id: 'page', edits: [{ old_text: 'mine', new_text: 'blue' }] }), call('c4', 'artifact_update', { id: 'page', content: 'lost' })] },
    { role: 'tool', tool_call_id: 'c3', content: '{"id":"page","version":3}' },
  ];
  const state = collectArtifacts(messages);
  const page = state.get('page');
  assert.deepEqual(page.versions.map(v => v.source), ['model', 'user', 'model']);
  assert.equal(page.versions[1].content, '<h1>mine</h1>\n</at-artifact-edit> inside');
  assert.equal(latestVersion(page).content, '<h1>blue</h1>\n</at-artifact-edit> inside');
  assert.equal(collectArtifacts(messages, [{ id: 'page', content: 'pending' }]).get('page').versions.length, 4);

  const split = splitArtifactEdits(`${edit}now make it blue`);
  assert.equal(split.edits.length, 1);
  assert.match(split.text, /^I edited artifact "page" in the canvas\. .*\n*now make it blue$/s);
  assert.deepEqual(visibleUserText(`${edit}now make it blue`), { text: 'now make it blue', edits: split.edits });
  assert.equal(visibleUserText(edit).text, '', 'an edit sent alone shows no text');
  assert.deepEqual(visibleUserText('plain'), { text: 'plain', edits: [] });
});

test('inline card ids and file names', () => {
  assert.equal(artifactIdForCall('artifact_create', '{}', '{"id":"x","version":1}'), 'x');
  assert.equal(artifactIdForCall('artifact_update', '{"id":"y"}', 'Error: nope'), '');
  assert.equal(artifactIdForCall('artifact_read', '{"id":"y"}', '{}'), '');
  assert.equal(artifactFileName('a', { type: 'code', language: 'python' }), 'a.py');
  assert.equal(artifactFileName('a', { type: 'code', language: 'weird lang' }), 'a.txt');
  assert.equal(artifactFileName('a', { type: 'mermaid', language: '' }), 'a.mmd');
});
