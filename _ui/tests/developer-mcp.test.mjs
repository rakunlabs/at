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

test('remote servers take a URL and headers, reached from inside the space', () => {
  const remote = mcp.developerMCPFromForm({ ...mcp.emptyDeveloperMCPForm(), name: 'gh', transport: 'remote', url: ' https://mcp.example.com/mcp ', headers: 'Authorization: Bearer t' });
  assert.deepEqual(remote, { name: 'gh', transport: 'remote', url: 'https://mcp.example.com/mcp', headers: { Authorization: 'Bearer t' } });
  assert.equal(mcp.developerMCPToForm(remote).url, 'https://mcp.example.com/mcp');
  assert.equal(mcp.developerMCPSummary(remote), 'https://mcp.example.com/mcp');
  for (const bad of ['', 'mcp.example.com', 'ftp://x/', 'https://u:p@x/mcp', 'https://x/#a']) {
    assert.throws(() => mcp.developerMCPFromForm({ ...mcp.emptyDeveloperMCPForm(), name: 'gh', transport: 'remote', url: bad }), undefined, bad);
  }
  assert.equal(mcp.developerMCPURLProblem('http://10.0.0.5:8080/mcp'), '');
});

test('remote servers can sign in with OAuth instead of a static token', () => {
  const form = { ...mcp.emptyDeveloperMCPForm(), name: 'gh', transport: 'remote', url: 'https://api.githubcopilot.com/mcp/', oauth: true, scopes: 'repo, read:user repo', clientId: ' ', authorizationServer: '' };
  const server = mcp.developerMCPFromForm(form);
  assert.deepEqual(server, { name: 'gh', transport: 'remote', url: 'https://api.githubcopilot.com/mcp/', auth: { type: 'oauth2', scopes: ['repo', 'read:user'] } });
  const back = mcp.developerMCPToForm(server);
  assert.equal(back.oauth, true);
  assert.equal(back.scopes, 'repo read:user');
  assert.match(mcp.developerMCPSummary(server), /\(OAuth\)$/);
  assert.throws(() => mcp.developerMCPFromForm({ ...form, headers: 'Authorization: Bearer x' }), /Authorization header/);
  assert.throws(() => mcp.developerMCPFromForm({ ...form, authorizationServer: 'not a url' }), /Authorization server/);
  assert.equal(mcp.developerMCPFromForm({ ...form, oauth: false }).auth, undefined);
});
