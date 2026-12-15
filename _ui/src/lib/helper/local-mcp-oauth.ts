/**
 * OAuth sign-in to a local MCP server, entirely in the browser.
 *
 * A local MCP server is dialled by this page, never by AT, so its OAuth
 * ceremony runs here too (the MCP authorization spec, client side):
 * protected-resource discovery, authorization-server metadata, dynamic client
 * registration, the authorization popup with PKCE, the code exchange and
 * every refresh. AT stores the resulting tokens per account (encrypted) so a
 * sign-in survives a reload; it never sends a request with them.
 *
 * Every request here is a cross-origin fetch, so the MCP server and its
 * authorization server must allow this origin (CORS). Most hosted ones do,
 * because browser-based MCP clients need exactly this.
 *
 * Pure protocol: no Svelte, no axios, so it is testable with a fake fetch.
 */

export interface LocalMCPAuthConfig {
  type: 'oauth2';
  scopes?: string[];
  client_id?: string;
  authorization_server?: string;
}

/** What AT stores for one account and server (service.LocalMCPOAuthCredential). */
export interface LocalMCPOAuthCredential {
  access_token?: string;
  refresh_token?: string;
  expires_at?: string;
  client_id: string;
  issuer: string;
  token_endpoint: string;
  redirect_uri?: string;
  resource?: string;
  scopes?: string[];
  mcp_url: string;
  needs_reauth?: boolean;
  updated_at?: string;
}

export interface OAuthMetadata {
  resource: string;
  issuer: string;
  authorization_endpoint: string;
  token_endpoint: string;
  registration_endpoint?: string;
  scopes_supported?: string[];
  challenge_scope?: string;
}

export class LocalMCPOAuthError extends Error {
  hint: string;
  /** The refresh token is no longer accepted: sign in again. */
  reauth: boolean;

  constructor(message: string, hint = '', reauth = false) {
    super(message);
    this.name = 'LocalMCPOAuthError';
    this.hint = hint;
    this.reauth = reauth;
  }
}

export const OAUTH_CORS_HINT =
  'The browser signs in directly, so the MCP server and its authorization server must allow this site (CORS) ' +
  'on their metadata, registration and token endpoints. If they do not, use an API token in a header instead.';

const PROTOCOL_VERSION = '2025-06-18';
const REFRESH_SKEW_MS = 60_000;

type Fetch = typeof fetch;

/** RFC 8707 form: lowercase scheme and host, no fragment, no lone "/". */
export function canonicalResource(raw: string): string {
  try {
    const u = new URL(raw.trim());
    u.hash = '';
    let s = `${u.protocol.toLowerCase()}//${u.host.toLowerCase()}${u.pathname === '/' ? '' : u.pathname}${u.search}`;
    s = s.replace(/\/$/, '');
    return s;
  } catch {
    return raw.trim();
  }
}

export function sameResource(a: string, b: string): boolean {
  return !!a && canonicalResource(a) === canonicalResource(b);
}

/** Loopback, private, link-local, CGNAT and .local hosts (service.LocalMCPHostAllowed). */
function localHost(host: string): boolean {
  const h = host.toLowerCase().replace(/^\[|\]$/g, '');
  if (h === 'localhost' || h.endsWith('.localhost') || h.endsWith('.local') || h === '::1') return true;
  const v4 = h.match(/^(\d{1,3})\.(\d{1,3})\.\d{1,3}\.\d{1,3}$/);
  if (v4) {
    const [a, b] = [Number(v4[1]), Number(v4[2])];
    return a === 127 || a === 10 || (a === 192 && b === 168) || (a === 172 && b >= 16 && b <= 31) || (a === 100 && b >= 64 && b <= 127) || (a === 169 && b === 254);
  }
  return /^f[cd][0-9a-f]{2}:/.test(h) || /^fe[89ab][0-9a-f]:/.test(h);
}

/** Tokens travel to these endpoints: https, or http on this machine/network. */
export function endpointAllowed(raw: string): boolean {
  try {
    const u = new URL(raw);
    if (u.username || u.password) return false;
    if (u.protocol === 'https:') return true;
    return u.protocol === 'http:' && localHost(u.hostname);
  } catch {
    return false;
  }
}

/** Reads the auth-params of a `Bearer` WWW-Authenticate challenge. */
export function parseBearerChallenge(header: string): Record<string, string> {
  const out: Record<string, string> = {};
  const m = header.match(/Bearer\s+(.*)$/i);
  if (!m) return out;
  const re = /([a-zA-Z0-9_-]+)\s*=\s*(?:"((?:[^"\\]|\\.)*)"|([^\s,]+))/g;
  let part: RegExpExecArray | null;
  while ((part = re.exec(m[1])) !== null) {
    out[part[1].toLowerCase()] = part[2] !== undefined ? part[2].replace(/\\(.)/g, '$1') : part[3];
  }
  return out;
}

async function fetchOrExplain(fetchImpl: Fetch, url: string, init: RequestInit, what: string): Promise<Response> {
  try {
    return await fetchImpl(url, { ...init, credentials: 'omit', mode: 'cors' });
  } catch {
    throw new LocalMCPOAuthError(`Could not reach ${what} at ${url}`, OAUTH_CORS_HINT);
  }
}

async function getJSON<T>(fetchImpl: Fetch, url: string, what: string): Promise<T | null> {
  const res = await fetchOrExplain(fetchImpl, url, { headers: { Accept: 'application/json', 'MCP-Protocol-Version': PROTOCOL_VERSION } }, what);
  if (res.status === 404 || res.status === 405 || res.status === 400 || res.status === 401) return null;
  if (!res.ok) throw new LocalMCPOAuthError(`${what} at ${url} answered HTTP ${res.status}`);
  try {
    return (await res.json()) as T;
  } catch {
    throw new LocalMCPOAuthError(`${what} at ${url} is not JSON`);
  }
}

/** Sends an unauthenticated initialize and returns the 401 challenge, if any. */
async function probeChallenge(fetchImpl: Fetch, mcpURL: string): Promise<string> {
  let res: Response;
  try {
    res = await fetchImpl(mcpURL, {
      method: 'POST',
      credentials: 'omit',
      mode: 'cors',
      headers: { 'Content-Type': 'application/json', Accept: 'application/json, text/event-stream' },
      body: JSON.stringify({ jsonrpc: '2.0', id: 1, method: 'initialize', params: { protocolVersion: PROTOCOL_VERSION, capabilities: {}, clientInfo: { name: 'at-chats', version: '1' } } }),
    });
  } catch {
    // A server that does not expose its 401 cross-origin still publishes
    // well-known metadata; discovery continues with those.
    return '';
  }
  if (res.status !== 401) return '';
  return res.headers.get('WWW-Authenticate') || '';
}

/** Resolves the authorization metadata for an MCP server URL. */
export async function discoverOAuth(mcpURL: string, override = '', fetchImpl: Fetch = fetch): Promise<OAuthMetadata> {
  let resource = canonicalResource(mcpURL);
  let scopes: string[] | undefined;
  let challengeScope = '';
  let issuer = override.trim();

  if (!issuer) {
    const header = await probeChallenge(fetchImpl, mcpURL);
    const candidates: string[] = [];
    if (header) {
      const params = parseBearerChallenge(header);
      challengeScope = params.scope || '';
      if (params.resource_metadata) candidates.push(params.resource_metadata);
    }
    const u = new URL(mcpURL);
    const path = u.pathname.replace(/\/$/, '');
    if (path) candidates.push(`${u.origin}/.well-known/oauth-protected-resource${path}`);
    candidates.push(`${u.origin}/.well-known/oauth-protected-resource`);

    for (const candidate of candidates) {
      const prm = await getJSON<{ resource?: string; authorization_servers?: string[]; scopes_supported?: string[] }>(fetchImpl, candidate, 'protected resource metadata');
      if (!prm) continue;
      if (prm.resource && !sameResource(prm.resource, mcpURL)) {
        throw new LocalMCPOAuthError(`The MCP server's metadata names ${prm.resource}, which does not match ${mcpURL}`);
      }
      if (prm.resource) resource = canonicalResource(prm.resource);
      scopes = prm.scopes_supported;
      issuer = prm.authorization_servers?.[0] || '';
      break;
    }
    if (!issuer) {
      throw new LocalMCPOAuthError(
        'This MCP server publishes no OAuth authorization server.',
        'Set the authorization server (issuer) under Advanced, or use an API token in a header instead.',
      );
    }
  }

  const as = await discoverAuthorizationServer(fetchImpl, issuer);
  if (!as.authorization_endpoint || !as.token_endpoint) {
    throw new LocalMCPOAuthError(`The authorization server ${issuer} publishes no authorization or token endpoint`);
  }
  if (!(as.code_challenge_methods_supported ?? []).includes('S256')) {
    throw new LocalMCPOAuthError(`The authorization server ${issuer} does not support PKCE (S256)`);
  }
  for (const endpoint of [as.authorization_endpoint, as.token_endpoint, as.registration_endpoint]) {
    if (endpoint && !endpointAllowed(endpoint)) {
      throw new LocalMCPOAuthError(`The authorization server endpoint ${endpoint} must use https (plain http only on this machine or network)`);
    }
  }
  return {
    resource,
    issuer,
    authorization_endpoint: as.authorization_endpoint,
    token_endpoint: as.token_endpoint,
    registration_endpoint: as.registration_endpoint,
    scopes_supported: scopes?.length ? scopes : as.scopes_supported,
    challenge_scope: challengeScope,
  };
}

interface ASMetadata {
  issuer?: string;
  authorization_endpoint?: string;
  token_endpoint?: string;
  registration_endpoint?: string;
  scopes_supported?: string[];
  code_challenge_methods_supported?: string[];
}

async function discoverAuthorizationServer(fetchImpl: Fetch, issuer: string): Promise<ASMetadata & { authorization_endpoint: string; token_endpoint: string }> {
  const u = new URL(issuer);
  const path = u.pathname.replace(/\/$/, '');
  const candidates = path
    ? [`${u.origin}/.well-known/oauth-authorization-server${path}`, `${u.origin}/.well-known/openid-configuration${path}`, `${u.origin}${path}/.well-known/openid-configuration`]
    : [`${u.origin}/.well-known/oauth-authorization-server`, `${u.origin}/.well-known/openid-configuration`];
  for (const candidate of candidates) {
    const meta = await getJSON<ASMetadata>(fetchImpl, candidate, 'authorization server metadata');
    if (!meta) continue;
    if (meta.issuer && meta.issuer.replace(/\/$/, '') !== issuer.replace(/\/$/, '')) {
      throw new LocalMCPOAuthError(`Authorization server metadata at ${candidate} names issuer ${meta.issuer}, expected ${issuer}`);
    }
    return meta as ASMetadata & { authorization_endpoint: string; token_endpoint: string };
  }
  throw new LocalMCPOAuthError(`The authorization server ${issuer} publishes no metadata`, OAUTH_CORS_HINT);
}

/** Scopes to request: configured, else the challenge's, else advertised. */
export function scopesFor(config: LocalMCPAuthConfig | undefined, meta: OAuthMetadata): string[] {
  if (config?.scopes?.length) return config.scopes;
  if (meta.challenge_scope) return meta.challenge_scope.split(/\s+/).filter(Boolean);
  return meta.scopes_supported ?? [];
}

/** Dynamic client registration for a public (PKCE) client. */
export async function registerClient(meta: OAuthMetadata, redirectURI: string, fetchImpl: Fetch = fetch): Promise<string> {
  if (!meta.registration_endpoint) {
    throw new LocalMCPOAuthError(
      'The authorization server does not support dynamic client registration.',
      'Register an OAuth app (public client, PKCE) with this redirect URL and enter its client ID under Advanced: ' + redirectURI,
    );
  }
  const res = await fetchOrExplain(fetchImpl, meta.registration_endpoint, {
    method: 'POST',
    headers: { 'Content-Type': 'application/json', Accept: 'application/json' },
    body: JSON.stringify({
      client_name: 'AT Chats',
      redirect_uris: [redirectURI],
      grant_types: ['authorization_code', 'refresh_token'],
      response_types: ['code'],
      token_endpoint_auth_method: 'none',
    }),
  }, 'client registration');
  if (!res.ok) throw new LocalMCPOAuthError(`Client registration failed (HTTP ${res.status})`);
  const body = (await res.json().catch(() => ({}))) as { client_id?: string };
  if (!body.client_id) throw new LocalMCPOAuthError('Client registration returned no client_id');
  return body.client_id;
}

function base64url(bytes: Uint8Array): string {
  let s = '';
  for (const b of bytes) s += String.fromCharCode(b);
  return btoa(s).replace(/\+/g, '-').replace(/\//g, '_').replace(/=+$/, '');
}

export async function createPKCE(): Promise<{ verifier: string; challenge: string }> {
  const bytes = new Uint8Array(32);
  crypto.getRandomValues(bytes);
  const verifier = base64url(bytes);
  const digest = await crypto.subtle.digest('SHA-256', new TextEncoder().encode(verifier));
  return { verifier, challenge: base64url(new Uint8Array(digest)) };
}

export function randomState(): string {
  const bytes = new Uint8Array(24);
  crypto.getRandomValues(bytes);
  return base64url(bytes);
}

export function authorizeURL(meta: OAuthMetadata, clientID: string, redirectURI: string, scopes: string[], state: string, challenge: string): string {
  const u = new URL(meta.authorization_endpoint);
  u.searchParams.set('response_type', 'code');
  u.searchParams.set('client_id', clientID);
  u.searchParams.set('redirect_uri', redirectURI);
  u.searchParams.set('state', state);
  u.searchParams.set('code_challenge', challenge);
  u.searchParams.set('code_challenge_method', 'S256');
  if (meta.resource) u.searchParams.set('resource', meta.resource);
  if (scopes.length) u.searchParams.set('scope', scopes.join(' '));
  return u.toString();
}

interface TokenResponse {
  access_token?: string;
  refresh_token?: string;
  expires_in?: number;
  scope?: string;
  error?: string;
}

async function tokenRequest(fetchImpl: Fetch, endpoint: string, form: Record<string, string>): Promise<TokenResponse> {
  const res = await fetchOrExplain(fetchImpl, endpoint, {
    method: 'POST',
    headers: { 'Content-Type': 'application/x-www-form-urlencoded', Accept: 'application/json' },
    body: new URLSearchParams(form).toString(),
  }, 'the token endpoint');
  const body = (await res.json().catch(() => ({}))) as TokenResponse;
  if (!res.ok || body.error) {
    const code = (body.error || '').replace(/[^a-z_]/g, '').slice(0, 64);
    throw new LocalMCPOAuthError(`The authorization server refused the token request${code ? ` (${code})` : ` (HTTP ${res.status})`}`, '', code === 'invalid_grant');
  }
  if (!body.access_token) throw new LocalMCPOAuthError('The token response carries no access_token');
  return body;
}

function expiresAt(expiresIn: number | undefined, now: number): string | undefined {
  return typeof expiresIn === 'number' && expiresIn > 0 ? new Date(now + expiresIn * 1000).toISOString().replace(/\.\d{3}Z$/, 'Z') : undefined;
}

export async function exchangeCode(
  meta: OAuthMetadata, clientID: string, code: string, redirectURI: string, verifier: string, mcpURL: string, scopes: string[],
  fetchImpl: Fetch = fetch, now = Date.now(),
): Promise<LocalMCPOAuthCredential> {
  const form: Record<string, string> = { grant_type: 'authorization_code', code, redirect_uri: redirectURI, client_id: clientID, code_verifier: verifier };
  if (meta.resource) form.resource = meta.resource;
  const tok = await tokenRequest(fetchImpl, meta.token_endpoint, form);
  return {
    access_token: tok.access_token,
    refresh_token: tok.refresh_token,
    expires_at: expiresAt(tok.expires_in, now),
    client_id: clientID,
    issuer: meta.issuer,
    token_endpoint: meta.token_endpoint,
    redirect_uri: redirectURI,
    resource: meta.resource,
    scopes: tok.scope ? tok.scope.split(/\s+/).filter(Boolean) : scopes,
    mcp_url: mcpURL,
  };
}

/** True when the access token can be used without refreshing. */
export function credentialFresh(c: LocalMCPOAuthCredential | undefined, now = Date.now()): boolean {
  if (!c?.access_token || c.needs_reauth) return false;
  if (!c.expires_at) return true;
  return now + REFRESH_SKEW_MS < Date.parse(c.expires_at);
}

/** Refreshes a credential. Throws LocalMCPOAuthError with reauth on invalid_grant. */
export async function refreshCredential(c: LocalMCPOAuthCredential, fetchImpl: Fetch = fetch, now = Date.now()): Promise<LocalMCPOAuthCredential> {
  if (!c.refresh_token) throw new LocalMCPOAuthError('The sign-in has expired; sign in again.', '', true);
  const form: Record<string, string> = { grant_type: 'refresh_token', refresh_token: c.refresh_token, client_id: c.client_id };
  if (c.resource) form.resource = c.resource;
  const tok = await tokenRequest(fetchImpl, c.token_endpoint, form);
  return {
    ...c,
    access_token: tok.access_token,
    refresh_token: tok.refresh_token || c.refresh_token,
    expires_at: expiresAt(tok.expires_in, now),
    scopes: tok.scope ? tok.scope.split(/\s+/).filter(Boolean) : c.scopes,
    needs_reauth: false,
  };
}

/** Where the authorization server returns; a static page on AT's own origin. */
export function localMCPRedirectURI(loc: Pick<Location, 'origin' | 'pathname'> = location): string {
  const base = loc.pathname.replace(/[^/]*$/, '');
  return `${loc.origin}${base}mcp-oauth-callback.html`;
}

export interface CallbackResult { type: 'at-local-mcp-oauth'; state: string; code: string; error: string }

export function validCallbackMessage(data: unknown, state: string): data is CallbackResult {
  const d = data as CallbackResult | null;
  return !!d && d.type === 'at-local-mcp-oauth' && typeof d.state === 'string' && d.state === state;
}

export interface SignInOptions {
  serverURL: string;
  config?: LocalMCPAuthConfig;
  /** A client registered earlier for the same issuer and redirect URI. */
  previous?: Pick<LocalMCPOAuthCredential, 'client_id' | 'issuer' | 'redirect_uri'>;
  fetchImpl?: Fetch;
}

/**
 * Runs the whole sign-in. Call it straight from a click: the popup must open
 * before any await, or the browser blocks it.
 */
export function signInLocalMCP(opts: SignInOptions): Promise<LocalMCPOAuthCredential> {
  const popup = window.open('about:blank', '_blank', 'popup,width=560,height=760');
  if (!popup) return Promise.reject(new LocalMCPOAuthError('Allow popups for this site, then try again.'));
  try { popup.document.title = 'Signing in…'; } catch { /* cross-origin later */ }
  const fetchImpl = opts.fetchImpl ?? ((...a: Parameters<Fetch>) => fetch(...a));
  const redirectURI = localMCPRedirectURI();
  const state = randomState();

  return new Promise<LocalMCPOAuthCredential>((resolve, reject) => {
    let settled = false;
    let channel: BroadcastChannel | undefined;
    let pending: { meta: OAuthMetadata; clientID: string; verifier: string; scopes: string[] } | undefined;
    let early: CallbackResult | undefined;

    const finish = (error?: unknown, cred?: LocalMCPOAuthCredential) => {
      if (settled) return;
      settled = true;
      window.removeEventListener('message', onMessage);
      clearInterval(closedTimer);
      clearTimeout(deadline);
      channel?.close();
      try { if (!popup.closed) popup.close(); } catch { /* ignore */ }
      if (error) reject(error instanceof LocalMCPOAuthError ? error : new LocalMCPOAuthError((error as Error)?.message || 'Sign-in failed.'));
      else resolve(cred!);
    };

    const complete = (result: CallbackResult) => {
      if (!pending) { early = result; return; }
      if (result.error) { finish(new LocalMCPOAuthError(`The authorization server refused the sign-in (${result.error.replace(/[^a-z_]/g, '').slice(0, 64) || 'error'}).`)); return; }
      if (!result.code) { finish(new LocalMCPOAuthError('The authorization response carried no code.')); return; }
      const p = pending;
      exchangeCode(p.meta, p.clientID, result.code, redirectURI, p.verifier, opts.serverURL, p.scopes, fetchImpl)
        .then(cred => finish(undefined, cred), e => finish(e));
    };

    const onMessage = (event: MessageEvent) => {
      if (event.origin !== location.origin || !validCallbackMessage(event.data, state)) return;
      complete(event.data);
    };
    window.addEventListener('message', onMessage);
    try {
      channel = new BroadcastChannel(`at-local-mcp-oauth:${state}`);
      channel.onmessage = (event: MessageEvent) => { if (validCallbackMessage(event.data, state)) complete(event.data); };
    } catch { /* opener path only */ }
    // With a BroadcastChannel the popup's closed flag is unreliable (COOP).
    const closedTimer = window.setInterval(() => { if (!channel && popup.closed) finish(new LocalMCPOAuthError('The sign-in window closed before completion.')); }, 500);
    const deadline = window.setTimeout(() => finish(new LocalMCPOAuthError('Sign-in expired. Start again.')), 600_000);

    (async () => {
      const meta = await discoverOAuth(opts.serverURL, opts.config?.authorization_server || '', fetchImpl);
      let clientID = opts.config?.client_id || '';
      if (!clientID && opts.previous?.client_id && opts.previous.issuer === meta.issuer && opts.previous.redirect_uri === redirectURI) {
        clientID = opts.previous.client_id;
      }
      if (!clientID) clientID = await registerClient(meta, redirectURI, fetchImpl);
      const scopes = scopesFor(opts.config, meta);
      const pkce = await createPKCE();
      pending = { meta, clientID, verifier: pkce.verifier, scopes };
      if (settled) return;
      popup.location.replace(authorizeURL(meta, clientID, redirectURI, scopes, state, pkce.challenge));
      if (early) complete(early);
    })().catch(e => finish(e));
  });
}
