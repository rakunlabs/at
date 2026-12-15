import assert from 'node:assert/strict';
import { test } from 'node:test';
import { moduleURL } from './typescript-module.mjs';

const mcp = await import(await moduleURL(new URL('../src/lib/helper/developer-mcp.ts', import.meta.url)));

test('command lines split like a shell, without expansion', () => {
  assert.deepEqual(mcp.splitCommandLine('npx -y @scope/server  "my dir" \'$HOME\' a\\ b'), ['npx', '-y', '@scope/server', 'my dir', '$HOME', 'a b']);
  assert.deepEqual(mcp.splitCommandLine('cmd ""'), ['cmd', '']);
  assert.throws(() => mcp.splitCommandLine('cmd "open'), /unclosed/);
});

test('the form becomes the API body and back', () => {
  const stdio = mcp.developerMCPFromForm({ ...mcp.emptyDeveloperMCPForm(), name: 'Files', commandLine: 'npx -y server "a b"', project: 'app', env: 'TOKEN=x\n\nDEBUG=1' });
  assert.deepEqual(stdio, { name: 'files', transport: 'stdio', command: 'npx', args: ['-y', 'server', 'a b'], project: 'app', env: { TOKEN: 'x', DEBUG: '1' } });
  assert.equal(mcp.developerMCPToForm(stdio).commandLine, "npx -y server 'a b'");
  const http = mcp.developerMCPFromForm({ ...mcp.emptyDeveloperMCPForm(), name: 'web', transport: 'http', port: '8080', path: '', headers: 'Authorization: Bearer t' });
  assert.deepEqual(http, { name: 'web', transport: 'http', port: 8080, path: '/mcp', headers: { Authorization: 'Bearer t' } });
  // Stored header values never come back; the names do, with empty values.
  assert.equal(mcp.developerMCPToForm({ ...http, headers: { Authorization: '' } }).headers, 'Authorization: ');
  assert.throws(() => mcp.developerMCPFromForm({ ...mcp.emptyDeveloperMCPForm(), name: 'a__b', commandLine: 'x' }), /Name/);
  assert.throws(() => mcp.developerMCPFromForm({ ...mcp.emptyDeveloperMCPForm(), name: 'w', transport: 'http', port: '0' }), /Port/);
  assert.throws(() => mcp.developerMCPFromForm({ ...mcp.emptyDeveloperMCPForm(), name: 'e', commandLine: 'x', env: 'novalue' }), /KEY=value/);
});

test('summaries say where the server runs', () => {
  assert.equal(mcp.developerMCPSummary({ name: 'w', transport: 'http', port: 3000 }), 'http://127.0.0.1:3000/mcp in the space');
  assert.equal(mcp.developerMCPSummary({ name: 's', transport: 'stdio', command: 'uvx', args: ['mcp-server-git'], project: 'repo' }), 'uvx mcp-server-git  (in repo)');
});
