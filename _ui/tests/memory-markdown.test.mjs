import assert from 'node:assert/strict';
import { test } from 'node:test';
import { readFile } from 'node:fs/promises';
import { createRequire } from 'node:module';
import { pathToFileURL } from 'node:url';
import ts from 'typescript';

const marked = pathToFileURL(createRequire(import.meta.url).resolve('marked')).href;
const source = ts.transpileModule(await readFile(new URL('../src/lib/helper/memory-markdown.ts', import.meta.url), 'utf8'), {
  compilerOptions: { target: ts.ScriptTarget.ES2022, module: ts.ModuleKind.ES2022 },
}).outputText.replace(/from ['"]marked['"]/, `from '${marked}'`);
const { renderMemoryMarkdown, parseWikilink, memoryTree } = await import(`data:text/javascript;base64,${Buffer.from(source).toString('base64')}`);

test('wikilinks become in-page links with their label', () => {
  const html = renderMemoryMarkdown('See [[Projects/AT#Roadmap|the plan]] and [[Turna]].');
  assert.match(html, /data-memory-link="Projects\/AT">the plan<\/a>/);
  assert.match(html, /data-memory-link="Turna">Turna<\/a>/);
  assert.deepEqual(parseWikilink('Note#Heading'), { target: 'Note', label: 'Note › Heading' });
});

test('tags become filters, headings stay headings', () => {
  const html = renderMemoryMarkdown('# Title\n\nWorks on #project/at, not a#tag.');
  assert.match(html, /<h1>Title<\/h1>/);
  assert.match(html, /data-memory-tag="project\/at">#project\/at<\/a>/);
  assert.doesNotMatch(html, /data-memory-tag="tag"/);
});

test('notes written by agents cannot inject HTML', () => {
  for (const payload of ['<img src=x onerror=alert(1)>', '[x](javascript:alert(1))', '![t](https://tracker.example/p.png)', '[[<b>x</b>]]']) {
    const html = renderMemoryMarkdown(payload);
    assert.doesNotMatch(html, /<img|<b>|href="javascript:|<[^>]+ onerror=/, payload);
  }
});

test('note names become a sorted folder tree', () => {
  const tree = memoryTree(['b', 'Projects/AT', 'Projects/Old/x', 'a']);
  assert.deepEqual(tree.map(n => n.name), ['Projects', 'a', 'b']);
  assert.deepEqual(tree[0].children.map(n => n.name), ['Old', 'AT']);
});
