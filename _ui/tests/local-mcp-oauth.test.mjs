import assert from 'node:assert/strict';
import { readFile } from 'node:fs/promises';
import { test } from 'node:test';
import ts from 'typescript';

async function load(path) {
  const source = await readFile(new URL(path, import.meta.url), 'utf8');
  const code = ts.transpileModule(source, {
    compilerOptions: { target: ts.ScriptTarget.ES2022, module: ts.ModuleKind.ES2022 },
  }).outputText;

  return import(`data:text/javascript;base64,${Buffer.from(code).toString('base64')}`);
}

const oauth = await load('../src/lib/helper/local-mcp-oauth.ts');
const form = await load('../src/lib/helper/local-mcp-auth-form.ts');
const client = await load('../src/lib/helper/local-mcp-client.ts');

const MCP = 'https://mcp.example.com/mcp';
const AS = 'https://auth.example.com';

/** A fake MCP server + authorization server, as the browser would see them. */
function fakeNetwork(overrides = {}) {
  const calls = [];
  const json = (status, body, headers = {}) => new Response(JSON.stringify(body), { status, headers: { 'Content-Type': 'application/json', ...headers } });
  const routes = {
    [`POST ${MCP}`]: () => new Response('', { status: 401, headers: { 'WWW-Authenticate': `Bearer resource_metadata="https://mcp.example.com/.well-known/oauth-protected-resource/mcp", scope="read write"` } }),
    'GET https://mcp.example.com/.well-known/oauth-protected-resource/mcp': () => json(200, { resource: MCP, authorization_servers: [AS], scopes_supported: ['read', 'write', 'admin'] }),
    [`GET ${AS}/.well-known/oauth-authorization-server`]: () => json(200, {
      issuer: AS, authorization_endpoint: `${AS}/authorize`, token_endpoint: `${AS}/token`,
      registration_endpoint: `${AS}/register`, code_challenge_methods_supported: ['S256'],
    }),
    [`POST ${AS}/register`]: () => json(201, { client_id: 'dyn-client' }),
    [`POST ${AS}/token`]: (init) => {
      const form = new URLSearchParams(init.body);
      if (form.get('grant_type') === 'refresh_token' && form.get('refresh_token') === 'dead') return json(400, { error: 'invalid_grant', error_description: '<script>' });
      return json(200, { access_token: `at-${form.get('grant_type')}`, refresh_token: 'rt-2', expires_in: 3600 });
    },
    ...overrides,
  };
  const fetchImpl = async (url, init = {}) => {
    const key = `${init.method || 'GET'} ${url}`;
    calls.push({ key, init });
    assert.equal(init.credentials, 'omit', `${key} must not send AT cookies`);
    const route = routes[key];
    if (!route) return new Response('', { status: 404 });
    return route(init);
  };
  return { fetchImpl, calls };
}

test('discovery follows the 401 challenge to the authorization server', async () => {
  const { fetchImpl } = fakeNetwork();
  const meta = await oauth.discoverOAuth(MCP, '', fetchImpl);
  assert.equal(meta.issuer, AS);
  assert.equal(meta.token_endpoint, `${AS}/token`);
  assert.equal(meta.resource, MCP);
  // The challenge's scope wins over everything the server advertises.
  assert.deepEqual(oauth.scopesFor(undefined, meta), ['read', 'write']);
  assert.deepEqual(oauth.scopesFor({ type: 'oauth2', scopes: ['admin'] }, meta), ['admin']);
});

test('discovery refuses metadata for another resource and servers without PKCE', async () => {
  const other = fakeNetwork({
    'GET https://mcp.example.com/.well-known/oauth-protected-resource/mcp': () => new Response(JSON.stringify({ resource: 'https://evil.example/mcp', authorization_servers: [AS] }), { status: 200 }),
  });
  await assert.rejects(oauth.discoverOAuth(MCP, '', other.fetchImpl), /does not match/);

  const noPKCE = fakeNetwork({
    [`GET ${AS}/.well-known/oauth-authorization-server`]: () => new Response(JSON.stringify({ issuer: AS, authorization_endpoint: `${AS}/a`, token_endpoint: `${AS}/t` }), { status: 200 }),
  });
  await assert.rejects(oauth.discoverOAuth(MCP, '', noPKCE.fetchImpl), /PKCE/);
});

test('a blocked request explains CORS instead of "failed to fetch"', async () => {
  const fetchImpl = async () => { throw new TypeError('Failed to fetch'); };
  await assert.rejects(oauth.discoverOAuth(MCP, AS, fetchImpl), err => err.hint === oauth.OAUTH_CORS_HINT);
});

test('registration, authorize URL, code exchange and refresh', async () => {
  const { fetchImpl, calls } = fakeNetwork();
  const meta = await oauth.discoverOAuth(MCP, '', fetchImpl);
  const redirect = 'https://at.example.com/at/mcp-oauth-callback.html';
  const clientID = await oauth.registerClient(meta, redirect, fetchImpl);
  assert.equal(clientID, 'dyn-client');
  const reg = JSON.parse(calls.find(c => c.key === `POST ${AS}/register`).init.body);
  assert.deepEqual(reg.redirect_uris, [redirect]);
  assert.equal(reg.token_endpoint_auth_method, 'none');

  const pkce = await oauth.createPKCE();
  assert.match(pkce.verifier, /^[A-Za-z0-9_-]{43}$/);
  const url = new URL(oauth.authorizeURL(meta, clientID, redirect, ['read'], 'st', pkce.challenge));
  assert.equal(url.searchParams.get('code_challenge_method'), 'S256');
  assert.equal(url.searchParams.get('resource'), MCP);
  assert.equal(url.searchParams.get('redirect_uri'), redirect);

  const now = Date.parse('2026-12-15T12:00:00Z');
  const cred = await oauth.exchangeCode(meta, clientID, 'the-code', redirect, pkce.verifier, MCP, ['read'], fetchImpl, now);
  assert.equal(cred.access_token, 'at-authorization_code');
  assert.equal(cred.expires_at, '2026-12-15T13:00:00Z');
  assert.equal(cred.mcp_url, MCP);
  const exchange = new URLSearchParams(calls.at(-1).init.body);
  assert.equal(exchange.get('code_verifier'), pkce.verifier);
  assert.equal(exchange.get('resource'), MCP);

  assert.equal(oauth.credentialFresh(cred, now), true);
  assert.equal(oauth.credentialFresh(cred, now + 3600_000 - 30_000), false, 'refreshes before expiry');
  const refreshed = await oauth.refreshCredential(cred, fetchImpl, now);
  assert.equal(refreshed.access_token, 'at-refresh_token');
  assert.equal(refreshed.client_id, clientID);

  await assert.rejects(oauth.refreshCredential({ ...cred, refresh_token: 'dead' }, fetchImpl, now), err => err.reauth === true && !err.message.includes('<script>'));
  await assert.rejects(oauth.refreshCredential({ ...cred, refresh_token: '' }, fetchImpl, now), err => err.reauth === true);
});

test('without dynamic registration the hint names the redirect URL', async () => {
  const meta = { resource: MCP, issuer: AS, authorization_endpoint: `${AS}/a`, token_endpoint: `${AS}/t` };
  await assert.rejects(oauth.registerClient(meta, 'https://at.example.com/mcp-oauth-callback.html'), err => err.hint.includes('https://at.example.com/mcp-oauth-callback.html'));
});

test('the redirect URI is the static callback page beside the app', () => {
  assert.equal(oauth.localMCPRedirectURI({ origin: 'https://h.example', pathname: '/at/' }), 'https://h.example/at/mcp-oauth-callback.html');
  assert.equal(oauth.localMCPRedirectURI({ origin: 'https://h.example', pathname: '/index.html' }), 'https://h.example/mcp-oauth-callback.html');
});

test('a callback message must carry the ceremony state', () => {
  assert.equal(oauth.validCallbackMessage({ type: 'at-local-mcp-oauth', state: 'a', code: 'c', error: '' }, 'a'), true);
  assert.equal(oauth.validCallbackMessage({ type: 'at-local-mcp-oauth', state: 'b', code: 'c', error: '' }, 'a'), false);
  assert.equal(oauth.validCallbackMessage({ type: 'at-mcp-oauth-result', state: 'a' }, 'a'), false);
});

test('token endpoints must be https unless they are local', () => {
  assert.equal(oauth.endpointAllowed('https://auth.example.com/token'), true);
  assert.equal(oauth.endpointAllowed('http://127.0.0.1:9000/token'), true);
  assert.equal(oauth.endpointAllowed('http://auth.example.com/token'), false);
  assert.equal(oauth.endpointAllowed('https://u:p@auth.example.com/token'), false);
});

test('bearer challenges are parsed with quoted and bare values', () => {
  assert.deepEqual(oauth.parseBearerChallenge('Bearer realm="x", scope="a b", error=invalid_token'), { realm: 'x', scope: 'a b', error: 'invalid_token' });
  assert.deepEqual(oauth.parseBearerChallenge('Basic realm="x"'), {});
});

test('the editor form becomes an auth block and refuses a static Authorization header', () => {
  assert.equal(form.localMCPAuthFromForm({ useOAuth: false, scopes: 'a', clientID: '', issuer: '' }), undefined);
  assert.deepEqual(form.localMCPAuthFromForm({ useOAuth: true, scopes: 'read, write read', clientID: ' c ', issuer: '' }), { type: 'oauth2', scopes: ['read', 'write'], client_id: 'c' });
  const auth = { type: 'oauth2' };
  assert.match(form.localMCPAuthProblem(auth, { authorization: 'x' }), /Authorization header/);
  assert.equal(form.localMCPAuthProblem(auth, { 'X-Tenant': 't' }), '');
  assert.match(form.localMCPAuthProblem({ type: 'oauth2', authorization_server: 'nope' }, {}), /not a valid URL/);
});

test('the MCP client sends the bearer and retries once after a 401 with a renewed token', async () => {
  const seen = [];
  const fetchImpl = async (_url, init) => {
    seen.push(init.headers.Authorization);
    if (init.headers.Authorization === 'Bearer old') return new Response('', { status: 401 });
    const body = JSON.parse(init.body);
    if (!('id' in body)) return new Response('', { status: 202 });
    const result = body.method === 'initialize' ? { protocolVersion: '2025-03-26' } : { tools: [{ name: 'issues' }] };
    return new Response(JSON.stringify({ jsonrpc: '2.0', id: body.id, result }), { status: 200, headers: { 'Content-Type': 'application/json' } });
  };
  const rejectedSeen = [];
  const accessToken = async rejected => { rejectedSeen.push(rejected); return rejected === 'old' ? 'new' : (rejectedSeen.length === 1 ? 'old' : 'new'); };
  const c = new client.LocalMCPClient(MCP, { fetchImpl, accessToken, headers: { 'X-Tenant': 't' } });
  const tools = await c.listTools();
  assert.deepEqual(tools.map(t => t.name), ['issues']);
  assert.deepEqual(seen.slice(0, 2), ['Bearer old', 'Bearer new']);
  assert.equal(rejectedSeen[1], 'old', 'the rejected token is passed back so the source refreshes');
});

test('a sign-in failure surfaces as a client error with a hint', async () => {
  const fetchImpl = async () => { throw new Error('must not dial without a token'); };
  const accessToken = async () => { throw Object.assign(new Error('Not signed in to gh'), { hint: 'Press Sign in' }); };
  const c = new client.LocalMCPClient(MCP, { fetchImpl, accessToken });
  await assert.rejects(c.listTools(), err => err.name === 'LocalMCPError' && err.message === 'Not signed in to gh' && err.hint === 'Press Sign in');
});
