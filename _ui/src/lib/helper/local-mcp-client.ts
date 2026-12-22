/**
 * A minimal Streamable HTTP MCP client that runs in the page.
 *
 * It speaks the same four messages the Go client does — initialize,
 * notifications/initialized, tools/list, tools/call — because that is the
 * whole surface AT uses. The difference is who dials: this one runs on the
 * user's machine, which is what makes a loopback MCP server reachable at all.
 */

export interface LocalMCPTool {
  name: string;
  description?: string;
  inputSchema?: Record<string, unknown>;
}

/** A tools/call result: its text blocks, the error flag and structuredContent when sent. */
export interface LocalMCPToolResult {
  text: string;
  isError: boolean;
  structured?: unknown;
}

export type LocalMCPFailure = 'unreachable' | 'blocked' | 'protocol' | 'tool';

/**
 * A browser reports a refused connection and a refused cross-origin request
 * identically, as `TypeError: Failed to fetch`. `hint` therefore names the
 * probable causes rather than pretending to have determined one — "failed to
 * fetch" on its own is an error the user cannot act on.
 */
export class LocalMCPError extends Error {
  kind: LocalMCPFailure;
  hint: string;
  /** HTTP status of a refused request, when there was one. */
  status = 0;

  constructor(kind: LocalMCPFailure, message: string, hint = '') {
    super(message);
    this.name = 'LocalMCPError';
    this.kind = kind;
    this.hint = hint;
  }
}

export const CORS_HINT =
  'The MCP server must allow this page: Access-Control-Allow-Origin for this origin, ' +
  'Access-Control-Allow-Headers including content-type, mcp-session-id and mcp-protocol-version, ' +
  'Access-Control-Expose-Headers: Mcp-Session-Id, and — because this page is not on a local ' +
  'address — Access-Control-Allow-Private-Network: true on the preflight.';

interface RPCRequest {
  jsonrpc: '2.0';
  id?: number;
  method: string;
  params?: unknown;
}

const PROTOCOL_VERSION = '2025-03-26';

export interface LocalMCPClientOptions {
  headers?: Record<string, string>;
  signal?: AbortSignal;
  /** Per-call deadline. A local server that hangs must not hang the turn. */
  timeoutMs?: number;
  fetchImpl?: typeof fetch;
  /**
   * Bearer token for OAuth sign-in. Called before every request; `rejected`
   * is the token the server just answered 401 for, so the source refreshes
   * instead of returning it again. The request is retried once.
   */
  accessToken?: LocalMCPAccessTokenSource;
}

export type LocalMCPAccessTokenSource = (rejected?: string) => Promise<string>;

export class LocalMCPClient {
  readonly url: string;
  private headers: Record<string, string>;
  private fetchImpl: typeof fetch;
  private timeoutMs: number;
  private signal?: AbortSignal;
  private accessToken?: LocalMCPAccessTokenSource;
  private sessionId = '';
  private protocolVersion = '';
  private nextId = 1;
  private initialized = false;

  constructor(url: string, opts: LocalMCPClientOptions = {}) {
    this.url = url.trim();
    this.headers = opts.headers ?? {};
    this.fetchImpl = opts.fetchImpl ?? ((...args) => fetch(...args));
    this.timeoutMs = opts.timeoutMs ?? 30_000;
    this.signal = opts.signal;
    this.accessToken = opts.accessToken;
  }

  async initialize(): Promise<void> {
    if (this.initialized) return;
    const result = await this.request({
      jsonrpc: '2.0',
      id: this.nextId++,
      method: 'initialize',
      params: {
        protocolVersion: PROTOCOL_VERSION,
        capabilities: {},
        clientInfo: { name: 'at-chats', version: '1' },
      },
    });
    const version = (result as { protocolVersion?: string } | null)?.protocolVersion;
    // The negotiated version is echoed on later requests; a server that
    // reports none keeps the one we asked for.
    this.protocolVersion = version || PROTOCOL_VERSION;
    this.initialized = true;
    // A notification: no id, no response expected. A server that rejects it
    // is not a reason to abandon a working session.
    try {
      await this.request({ jsonrpc: '2.0', method: 'notifications/initialized' });
    } catch {
      /* ignored */
    }
  }

  async listTools(): Promise<LocalMCPTool[]> {
    await this.initialize();
    const result = await this.request({ jsonrpc: '2.0', id: this.nextId++, method: 'tools/list' });
    const tools = (result as { tools?: LocalMCPTool[] } | null)?.tools;

    return Array.isArray(tools) ? tools : [];
  }

  async callTool(name: string, args: Record<string, unknown>): Promise<LocalMCPToolResult> {
    await this.initialize();
    const result = await this.request({
      jsonrpc: '2.0',
      id: this.nextId++,
      method: 'tools/call',
      params: { name, arguments: args ?? {} },
    });
    const body = result as { content?: Array<{ type?: string; text?: string }>; isError?: boolean; structuredContent?: unknown } | null;
    const content = body?.content;
    const text = Array.isArray(content)
      ? content
        .map(part => (typeof part?.text === 'string' ? part.text : ''))
        .filter(Boolean)
        .join('\n')
      : '';
    const out: LocalMCPToolResult = { text, isError: body?.isError === true };
    if (body?.structuredContent !== undefined && body.structuredContent !== null) out.structured = body.structuredContent;

    return out;
  }

  private async request(body: RPCRequest): Promise<unknown> {
    if (!this.accessToken) return this.send(body, '');
    let token = '';
    try {
      token = await this.accessToken();
    } catch (e: unknown) {
      throw signInError(e);
    }
    try {
      return await this.send(body, token);
    } catch (e: unknown) {
      if (!(e instanceof LocalMCPError) || e.status !== 401) throw e;
    }
    let renewed = '';
    try {
      renewed = await this.accessToken(token);
    } catch (e: unknown) {
      throw signInError(e);
    }
    return this.send(body, renewed);
  }

  private async send(body: RPCRequest, bearer: string): Promise<unknown> {
    const headers: Record<string, string> = {
      'Content-Type': 'application/json',
      // Streamable HTTP requires clients to accept both shapes.
      Accept: 'application/json, text/event-stream',
      ...this.headers,
    };
    if (bearer) headers.Authorization = `Bearer ${bearer}`;
    if (this.sessionId) headers['Mcp-Session-Id'] = this.sessionId;
    if (this.protocolVersion) headers['MCP-Protocol-Version'] = this.protocolVersion;

    const controller = new AbortController();
    const abort = () => controller.abort();
    this.signal?.addEventListener('abort', abort, { once: true });
    const timer = setTimeout(abort, this.timeoutMs);

    let res: Response;
    try {
      res = await this.fetchImpl(this.url, {
        method: 'POST',
        headers,
        body: JSON.stringify(body),
        signal: controller.signal,
        // The page must not send AT's cookies to a third program.
        credentials: 'omit',
        mode: 'cors',
      });
    } catch (e: unknown) {
      if (this.signal?.aborted) {
        throw new LocalMCPError('unreachable', 'cancelled');
      }
      if ((e as Error)?.name === 'AbortError') {
        throw new LocalMCPError('unreachable', `${this.url} did not answer within ${Math.round(this.timeoutMs / 1000)}s`, 'Check that the server is running and not stuck; a long-running tool may need a longer timeout.');
      }
      const d = await diagnoseFetchFailure(this.url, this.fetchImpl);
      throw new LocalMCPError(d.kind, d.message, d.hint);
    } finally {
      clearTimeout(timer);
      this.signal?.removeEventListener('abort', abort);
    }

    // Present only when the server exposes it cross-origin. Without it the
    // session cannot be read, so a stateful server is used statelessly rather
    // than failing in a way that looks like a protocol fault.
    const session = res.headers.get('Mcp-Session-Id') || res.headers.get('X-Session-ID');
    if (session) this.sessionId = session;

    if (res.status === 202 || res.status === 204) return null;
    if (!res.ok) {
      const text = await safeText(res);
      const hint = res.status === 401 && this.accessToken
        ? 'The server refused the sign-in: sign in again.'
        : res.status === 401 || res.status === 403
        ? 'The server refused the credentials: check the Authorization header or token configured for this server.'
        : res.status === 404 || res.status === 405
          ? 'The URL is used exactly as entered: check the endpoint path (often ends in /mcp).'
          : '';
      const err = new LocalMCPError('protocol', `HTTP ${res.status} from ${this.url}${text ? `: ${text.slice(0, 500)}` : ''}`, hint);
      err.status = res.status;
      throw err;
    }

    const message = await decodeBody(res);
    if (!message) return null;
    if (message.error) {
      throw new LocalMCPError('tool', message.error.message || 'MCP error', '');
    }

    return message.result ?? null;
  }
}

/** A token source failure (not signed in, refresh refused) as a client error. */
function signInError(e: unknown): LocalMCPError {
  if (e instanceof LocalMCPError) return e;
  const err = e as { message?: string; hint?: string } | null;
  return new LocalMCPError('protocol', err?.message || 'Sign-in failed', err?.hint || 'Sign in to this server under Tools → Browser · Local MCPs.');
}

interface RPCMessage {
  result?: unknown;
  error?: { code?: number; message?: string };
}

async function decodeBody(res: Response): Promise<RPCMessage | null> {
  const type = (res.headers.get('Content-Type') || '').toLowerCase();
  const text = await safeText(res);
  if (!text.trim()) return null;

  if (type.includes('text/event-stream')) {
    return parseSSE(text);
  }
  try {
    return JSON.parse(text) as RPCMessage;
  } catch {
    // Some servers answer SSE without saying so.
    const sse = parseSSE(text);
    if (sse) return sse;
    throw new LocalMCPError('protocol', 'the response was not JSON-RPC');
  }
}

/**
 * Returns the last JSON-RPC message carried by an SSE body. Exported for
 * tests: the framing is the part most likely to differ between servers.
 */
export function parseSSE(body: string): RPCMessage | null {
  let last: RPCMessage | null = null;
  for (const line of body.split(/\r?\n/)) {
    if (!line.startsWith('data:')) continue;
    const payload = line.slice(5).trim();
    if (!payload || payload === '[DONE]') continue;
    try {
      last = JSON.parse(payload) as RPCMessage;
    } catch {
      /* a comment or keep-alive frame */
    }
  }

  return last;
}

async function safeText(res: Response): Promise<string> {
  try {
    return await res.text();
  } catch {
    return '';
  }
}

/**
 * Distinguishes "nothing is listening" from "listening but refusing this
 * page", which a normal fetch failure cannot. An opaque `no-cors` request is
 * a simple request: it reaches the server without a preflight and resolves
 * regardless of the response headers, so only a transport failure rejects it.
 *
 * Used by the connection test, never on the tool-calling path.
 */
export async function probeReachable(url: string, fetchImpl: typeof fetch = fetch): Promise<boolean> {
  try {
    await fetchImpl(url, { method: 'POST', mode: 'no-cors', credentials: 'omit' });

    return true;
  } catch {
    return false;
  }
}

function isLoopbackHost(host: string): boolean {
  const h = host.replace(/^\[|\]$/g, '').toLowerCase();
  return h === 'localhost' || h.endsWith('.localhost') || h === '::1' || /^127\./.test(h);
}

export interface FetchFailureDiagnosis {
  kind: LocalMCPFailure;
  message: string;
  hint: string;
}

/**
 * Turns a bare `TypeError: Failed to fetch` into the actual cause where the
 * browser lets us tell: an invalid URL, mixed content (an https page calling
 * plain http), nothing answering at the address, or a server that answered but
 * refused this page (CORS). Only the last case gets the CORS header advice.
 */
export async function diagnoseFetchFailure(
  rawUrl: string,
  fetchImpl: typeof fetch = fetch,
  pageProtocol: string = typeof location !== 'undefined' ? location.protocol : 'https:',
): Promise<FetchFailureDiagnosis> {
  let url: URL;
  try {
    url = new URL(rawUrl);
  } catch {
    return { kind: 'unreachable', message: `"${rawUrl}" is not a valid URL`, hint: 'Use the full address, e.g. http://localhost:3000/mcp.' };
  }
  if (pageProtocol === 'https:' && url.protocol === 'http:' && !isLoopbackHost(url.hostname)) {
    return {
      kind: 'blocked',
      message: `${rawUrl} uses plain http, which the browser blocks on this https page (mixed content)`,
      hint: 'Serve the MCP server over https, or use localhost/127.0.0.1 if it runs on this computer.',
    };
  }
  if (!(await probeReachable(rawUrl, fetchImpl))) {
    const cert = url.protocol === 'https:'
      ? ' If it uses a self-signed certificate, open the URL in a new tab and accept it, or trust it on this device.'
      : '';
    return {
      kind: 'unreachable',
      message: `Nothing answered at ${rawUrl}`,
      hint: `Check that the server is running and that the host, port and path are correct.${cert}`,
    };
  }
  return {
    kind: 'blocked',
    message: `${rawUrl} answered but the browser blocked the response (CORS)`,
    hint: CORS_HINT,
  };
}
