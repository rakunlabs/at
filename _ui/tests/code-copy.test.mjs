import test from 'node:test';
import assert from 'node:assert/strict';
import { readFile } from 'node:fs/promises';

const ts = await readFile(new URL('../src/lib/helper/markdown.ts', import.meta.url), 'utf8');
const css = await readFile(new URL('../src/style/global.css', import.meta.url), 'utf8');

test('code copy button is icon-only and shows a tick after copying', () => {
  assert.doesNotMatch(ts, /btn\.textContent = ['"]Copy/);
  assert.match(ts, /btn\.innerHTML = COPY_ICON/);
  assert.match(ts, /ok \? CHECK_ICON : FAIL_ICON/);
});

test('code copy button stays pinned while the block scrolls', () => {
  assert.match(ts, /pre\.addEventListener\('scroll'/);
  assert.match(ts, /translate\(\$\{pre\.scrollLeft\}px, \$\{pre\.scrollTop\}px\)/);
});

test('code copy button is faint by default and brightens on hover', () => {
  assert.match(css, /\.md-pre-copy \{[^}]*opacity: 0\.4/);
  assert.match(css, /\.md-pre-copy:hover[^{]*\{[^}]*opacity: 1/);
});
