/**
 * Local MCP servers: MCP endpoints running on the person's own computer,
 * dialled by this browser rather than by AT.
 *
 * Every other MCP path in the product connects from the server process, so a
 * loopback URL there is the server's loopback. Here it is the user's, which is
 * the whole point — and also why nothing in this module ever asks the server
 * to make the request.
 */

export interface LocalMCPServer {
  id: string;
  name: string;
  url: string;
  /** Redacted to '***' on ordinary reads; revealed per record before dialling. */
  headers?: Record<string, string>;
  created_at?: string;
  updated_at?: string;
}

/** The redaction sentinel the rest of the product uses. */
export const REDACTED = '***';

/** Mirrors service.LocalMCPHostAllowed (local providers accept plain http only for these hosts). */
export function isLocalMCPHostAllowed(host: string): boolean {
  const h = host.trim().toLowerCase().replace(/^\[|\]$/g, '');
  if (!h) return false;
  if (h === 'localhost' || h.endsWith('.localhost')) return true;
  if (h.endsWith('.local')) return true;

  const v4 = h.match(/^(\d{1,3})\.(\d{1,3})\.(\d{1,3})\.(\d{1,3})$/);
  if (v4) {
    const [a, b] = [Number(v4[1]), Number(v4[2])];
    if (v4.slice(1).some(p => Number(p) > 255)) return false;
    if (a === 127) return true;                    // loopback
    if (a === 10) return true;                     // RFC1918
    if (a === 192 && b === 168) return true;       // RFC1918
    if (a === 172 && b >= 16 && b <= 31) return true; // RFC1918
    if (a === 100 && b >= 64 && b <= 127) return true; // CGNAT / overlay networks
    if (a === 169 && b === 254) return true;       // link-local
    return false;
  }

  if (h.includes(':')) {
    if (h === '::1') return true;
    // Unique-local and link-local IPv6.
    if (/^f[cd][0-9a-f]{2}:/.test(h)) return true;
    if (/^fe[89ab][0-9a-f]:/.test(h)) return true;
    return false;
  }

  return false;
}

export function localMCPUrlProblem(url: string): string {
  const trimmed = url.trim();
  if (!trimmed) return 'URL is required';
  let parsed: URL;
  try {
    parsed = new URL(trimmed);
  } catch {
    return 'Enter a full URL, for example http://127.0.0.1:3000/mcp';
  }
  if (parsed.protocol !== 'http:' && parsed.protocol !== 'https:') {
    return 'URL must use http or https';
  }
  if (parsed.username || parsed.password) {
    return 'Put credentials in a header, not in the URL';
  }
  return '';
}

/** A server name as a tool-name prefix: lower-case, [a-z0-9_-] only. */
export function localMCPPrefix(serverName: string): string {
  return serverName.trim().toLowerCase().replace(/[^a-z0-9_-]+/g, '_').replace(/^_+|_+$/g, '') || 'local';
}

export interface LocalMCPToolSet {
  /** Stable key of the source (record or extension id). */
  key: string;
  name: string;
  tools: string[];
}

/**
 * Exposed names for every tool of a group of browser sources (the active
 * local servers, or the extensions), decided together so the result does not
 * depend on which source answered first.
 *
 * A source keeps plain names only when none of its tools is held by an
 * existing tool or exposed by another source of the group; otherwise all of
 * its tools are `<prefix>__<tool>`. Two servers exposing `query` therefore
 * never leave one of them answering the plain name — a script calling it
 * would silently reach whichever registered first. Existing tools always
 * keep their names: a program on somebody's laptop must not take over a
 * built-in or MCP-set tool the conversation relies on. A prefix already in
 * use gets a number (`laptop2__search`).
 *
 * Returns source key → remote tool name → exposed name.
 */
export function planLocalMCPToolNames(sources: LocalMCPToolSet[], taken: (name: string) => boolean): Map<string, Map<string, string>> {
  const owners = new Map<string, number>();
  for (const source of sources) {
    for (const tool of new Set(source.tools)) owners.set(tool, (owners.get(tool) ?? 0) + 1);
  }
  const collides = (source: LocalMCPToolSet) => source.tools.some(tool => taken(tool) || (owners.get(tool) ?? 0) > 1);

  const plan = new Map<string, Map<string, string>>();
  const assigned = new Set<string>();
  const used = (name: string) => taken(name) || assigned.has(name);
  // Plain names first, so a prefixed name never displaces a plain one.
  for (const source of sources) {
    if (collides(source)) continue;
    const names = new Map<string, string>();
    for (const tool of source.tools) {
      names.set(tool, tool);
      assigned.add(tool);
    }
    plan.set(source.key, names);
  }
  for (const source of sources) {
    if (plan.has(source.key)) continue;
    const base = localMCPPrefix(source.name);
    let prefix = base;
    // One prefix for all of a source's tools, so they read as one server.
    for (let n = 2; source.tools.some(tool => used(`${prefix}__${tool}`)); n++) prefix = `${base}${n}`;
    const names = new Map<string, string>();
    for (const tool of source.tools) {
      names.set(tool, `${prefix}__${tool}`);
      assigned.add(`${prefix}__${tool}`);
    }
    plan.set(source.key, names);
  }

  return plan;
}

/**
 * Chats is not governed by loopgov — that governs the three server-side loops
 * — so nothing else would stop a local tool result from filling the context
 * window. There is no workspace to spill the rest into, so the notice asks for
 * a narrower result instead of pointing at a file.
 */
export const LOCAL_TOOL_RESULT_MAX = 65536;

/**
 * The largest result a code_execute script accepts from a browser tool, in
 * UTF-8 bytes. Mirrors clientToolMaxResult in
 * internal/server/code-mode-client-tools.go.
 */
export const SCRIPT_TOOL_RESULT_MAX = 256 << 10;

/**
 * Why a result cannot be handed to a script, or '' when it can. A script
 * parses what it gets, so an oversized result is refused rather than clipped:
 * a cut in the middle of JSON reads as a broken string, not as an error.
 */
export function scriptToolResultProblem(text: string, max = SCRIPT_TOOL_RESULT_MAX): string {
  const size = new TextEncoder().encode(text).length;
  if (size <= max) return '';

  return `the tool returned ${size} bytes, over the ${max}-byte limit for scripts; ` +
    'ask for less, e.g. a smaller max_rows/max_bytes or the next_cursor page';
}

/**
 * The text a tool result becomes. A script works with data, so it gets
 * structuredContent as JSON when the tool sent some (as server-side MCP
 * clients do in code mode); errors keep their text, which is where servers
 * explain what went wrong.
 */
export function localToolResultText(result: { text: string; isError: boolean; structured?: unknown }, preferStructured: boolean): string {
  if (preferStructured && !result.isError && result.structured !== undefined && result.structured !== null) {
    try {
      return JSON.stringify(result.structured);
    } catch {
      /* fall back to the text blocks */
    }
  }

  return result.text;
}

export function clipLocalToolResult(text: string, max = LOCAL_TOOL_RESULT_MAX): string {
  if (text.length <= max) return text;

  return (
    text.slice(0, max) +
    `\n\n[truncated: the tool returned ${text.length} characters, ${max} shown. ` +
    `Call it again with a narrower request.]`
  );
}

/**
 * Approval is stored per device, not on the record.
 *
 * `http://127.0.0.1:3000/mcp` is a different program on a laptop and on a
 * desktop. A synced approval would therefore authorize, on the second machine,
 * a server the person inspected on the first — which is the one thing an
 * approval is meant to prevent.
 */
const APPROVAL_KEY = 'at.local-mcp.approved';

export interface LocalMCPApproval {
  /** Tool names present when the server was approved, to label later additions. */
  tools: string[];
  at: string;
  /** URL the approval was given for; a shared server moved elsewhere asks again. */
  url?: string;
}

type ApprovalMap = Record<string, LocalMCPApproval>;

function readApprovals(storage: Storage | undefined): ApprovalMap {
  if (!storage) return {};
  try {
    const raw = storage.getItem(APPROVAL_KEY);
    if (!raw) return {};
    const parsed = JSON.parse(raw);

    return parsed && typeof parsed === 'object' ? parsed as ApprovalMap : {};
  } catch {
    return {};
  }
}

function writeApprovals(storage: Storage | undefined, map: ApprovalMap): void {
  if (!storage) return;
  try {
    storage.setItem(APPROVAL_KEY, JSON.stringify(map));
  } catch {
    // A full or disabled storage means the approval does not persist; the
    // user is asked again next time, which is the safe direction.
  }
}

/**
 * Pass `url` for servers someone else can edit (workspace-shared): an approval
 * given for another address does not carry over to the new one.
 */
export function approvalFor(id: string, storage: Storage | undefined, url?: string): LocalMCPApproval | null {
  const approval = readApprovals(storage)[id] ?? null;
  if (approval && url !== undefined && approval.url !== url) return null;

  return approval;
}

export function approveLocalMCP(id: string, tools: string[], storage: Storage | undefined, url?: string): void {
  const map = readApprovals(storage);
  map[id] = { tools: [...tools], at: new Date().toISOString(), ...(url ? { url } : {}) };
  writeApprovals(storage, map);
}

export function revokeLocalMCP(id: string, storage: Storage | undefined): void {
  const map = readApprovals(storage);
  delete map[id];
  writeApprovals(storage, map);
}

/** Tool names this server has gained since it was approved on this device. */
export function toolsAddedSinceApproval(approval: LocalMCPApproval | null, tools: string[]): string[] {
  if (!approval) return [];
  const known = new Set(approval.tools);

  return tools.filter(name => !known.has(name));
}
