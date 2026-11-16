import assert from 'node:assert/strict';
import { test } from 'node:test';
import { readFile } from 'node:fs/promises';
import { createRequire } from 'node:module';
import { pathToFileURL } from 'node:url';
import ts from 'typescript';

// safe-markdown imports a package, which a data: module cannot resolve, so
// point it at the installed file.
const marked = pathToFileURL(createRequire(import.meta.url).resolve('marked')).href;
const source = ts.transpileModule(await readFile(new URL('../src/lib/helper/safe-markdown.ts', import.meta.url), 'utf8'), {
  compilerOptions: { target: ts.ScriptTarget.ES2022, module: ts.ModuleKind.ES2022 },
}).outputText.replace(/from ['"]marked['"]/, `from '${marked}'`);
const { safeMarkdown } = await import(`data:text/javascript;base64,${Buffer.from(source).toString('base64')}`);

// Channel messages are written by any member (or a prompt-injected agent)
// and rendered for everyone, so they go through the safe renderer.
test('channel message markdown cannot inject HTML', () => {
  for (const payload of [
    '<img src=x onerror=alert(1)>',
    '<script>alert(1)</script>',
    '[x](javascript:alert(1))',
    '![t](https://tracker.example/p.png)',
    '<a href="javascript:alert(1)">x</a>',
  ]) {
    const html = safeMarkdown(payload);
    assert.ok(!/<(img|script|a href="javascript)/i.test(html), `${payload} → ${html}`);
  }
  assert.match(safeMarkdown('**@alice** see [docs](https://example.com)'), /<strong>@alice<\/strong>.*href="https:\/\/example\.com"/);
});
