import assert from 'node:assert/strict';
import { test } from 'node:test';
import { moduleURL } from './typescript-module.mjs';

const { developerProviderAvailable, developerProviderURLProblem } = await import(await moduleURL(new URL('../src/lib/helper/developer-provider.ts', import.meta.url)));

test('only personal OpenAI-compatible providers without OAuth can run in a space', () => {
  const base = { type: 'openai', authType: '', personal: true, featureOn: true };
  assert.equal(developerProviderAvailable(base), true);
  assert.equal(developerProviderAvailable({ ...base, personal: false }), false);
  assert.equal(developerProviderAvailable({ ...base, type: 'anthropic' }), false);
  assert.equal(developerProviderAvailable({ ...base, authType: 'copilot' }), false);
  assert.equal(developerProviderAvailable({ ...base, featureOn: false }), false);
});

test('base URL must be http on the space loopback with a port', () => {
  assert.equal(developerProviderURLProblem('http://127.0.0.1:11434/v1/chat/completions'), '');
  assert.equal(developerProviderURLProblem('http://localhost:8000/v1/chat/completions'), '');
  for (const bad of ['', 'https://127.0.0.1:1/x', 'http://10.0.0.2:80/x', 'http://127.0.0.1/x', 'http://u:p@127.0.0.1:1/x', 'not a url']) {
    assert.notEqual(developerProviderURLProblem(bad), '', bad);
  }
});
