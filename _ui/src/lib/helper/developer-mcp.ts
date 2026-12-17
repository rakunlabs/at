import type { DeveloperMCPServer } from '../api/developer-spaces';

export type DeveloperMCPTransport = DeveloperMCPServer['transport'];

/** The form the "Add MCP server" editor edits. */
export interface DeveloperMCPForm {
  name: string;
  transport: DeveloperMCPTransport;
  /** The whole command line for stdio, e.g. `npx -y @modelcontextprotocol/server-filesystem .` */
  commandLine: string;
  project: string;
  /** KEY=value per line. */
  env: string;
  port: string;
  path: string;
  /** The address of a remote server. */
  url: string;
  /** Header: value per line. */
  headers: string;
  /** Remote servers: sign in with OAuth instead of a static token. */
  oauth: boolean;
  /** Space-separated scopes; empty uses what the server advertises. */
  scopes: string;
  /** A pre-registered public client; empty registers one dynamically. */
  clientId: string;
  /** Issuer override for servers that publish no metadata. */
  authorizationServer: string;
}

export function emptyDeveloperMCPForm(): DeveloperMCPForm {
  return { name: '', transport: 'stdio', commandLine: '', project: '', env: '', port: '', path: '/mcp', url: '', headers: '', oauth: false, scopes: '', clientId: '', authorizationServer: '' };
}

/** Explains each transport in the editor. */
export const DEVELOPER_MCP_TRANSPORTS: { id: DeveloperMCPTransport; label: string; description: string }[] = [
  { id: 'stdio', label: 'Command', description: 'AT starts the command inside the space and talks to it over stdin/stdout.' },
  { id: 'http', label: 'Local port', description: 'A server you started yourself, listening on 127.0.0.1 inside the space.' },
  { id: 'remote', label: 'URL', description: 'Any http(s) MCP server. The request leaves from inside the space, so it reaches what that space reaches (a computer\'s LAN or VPN).' },
];

/**
 * Splits a command line like a POSIX shell does for words: whitespace
 * separates, single quotes are literal, double quotes group, backslash
 * escapes. No expansion: the server runs `exec "$@"` with these words.
 */
export function splitCommandLine(line: string): string[] {
  const words: string[] = [];
  let word = '';
  let inWord = false;
  let quote: '' | "'" | '"' = '';
  for (let i = 0; i < line.length; i++) {
    const c = line[i];
    if (quote === "'") {
      if (c === "'") quote = ''; else word += c;
      continue;
    }
    if (quote === '"') {
      if (c === '"') quote = '';
      else if (c === '\\' && i + 1 < line.length && '"\\$`'.includes(line[i + 1])) word += line[++i];
      else word += c;
      continue;
    }
    if (c === "'" || c === '"') { quote = c; inWord = true; continue; }
    if (c === '\\' && i + 1 < line.length) { word += line[++i]; inWord = true; continue; }
    if (/\s/.test(c)) {
      if (inWord) { words.push(word); word = ''; inWord = false; }
      continue;
    }
    word += c;
    inWord = true;
  }
  if (quote) throw new Error('unclosed quote in the command');
  if (inWord) words.push(word);
  return words;
}

function quoteWord(w: string): string {
  return /^[A-Za-z0-9_@%+=:,./-]+$/.test(w) ? w : `'${w.replace(/'/g, `'\\''`)}'`;
}

function parsePairs(text: string, sep: '=' | ':', what: string): Record<string, string> {
  const out: Record<string, string> = {};
  for (const raw of text.split('\n')) {
    const line = raw.trim();
    if (!line) continue;
    const i = line.indexOf(sep);
    if (i <= 0) throw new Error(`${what} lines look like ${sep === '=' ? 'KEY=value' : 'Header: value'}`);
    out[line.slice(0, i).trim()] = line.slice(i + 1).trim();
  }
  return out;
}

/** Checks a remote server address the way the server does. */
export function developerMCPURLProblem(raw: string): string {
  const text = raw.trim();
  if (!text) return 'Enter the server URL, e.g. https://mcp.example.com/mcp';
  let u: URL;
  try { u = new URL(text); } catch { return 'URL: an http:// or https:// address, e.g. https://mcp.example.com/mcp'; }
  if (u.protocol !== 'http:' && u.protocol !== 'https:') return 'URL must start with http:// or https://';
  if (!u.hostname) return 'URL needs a host';
  if (u.username || u.password) return 'Put credentials in a header, not in the URL';
  if (u.hash) return 'URL must not have a #fragment';
  return '';
}

/** Turns the form into the API body; throws a readable error. */
export function developerMCPFromForm(form: DeveloperMCPForm): DeveloperMCPServer {
  const name = form.name.trim().toLowerCase();
  if (!/^[a-z0-9][a-z0-9_-]{0,23}$/.test(name) || name.includes('__')) {
    throw new Error('Name: 1-24 lowercase letters, digits, - or _ (it prefixes the tools)');
  }
  const project = form.project.trim();
  if (form.transport === 'stdio') {
    const words = splitCommandLine(form.commandLine.trim());
    if (!words.length) throw new Error('Enter the command that starts the server');
    const env = parsePairs(form.env, '=', 'Environment');
    return { name, transport: 'stdio', command: words[0], args: words.slice(1), ...(project ? { project } : {}), ...(Object.keys(env).length ? { env } : {}) };
  }
  const headers = parsePairs(form.headers, ':', 'Header');
  if (form.transport === 'remote') {
    const problem = developerMCPURLProblem(form.url);
    if (problem) throw new Error(problem);
    let auth: DeveloperMCPServer['auth'];
    if (form.oauth) {
      if (Object.keys(headers).some(k => k.toLowerCase() === 'authorization')) throw new Error('Remove the Authorization header to sign in with OAuth');
      const scopes = [...new Set(form.scopes.split(/[\s,]+/).filter(Boolean))];
      const issuer = form.authorizationServer.trim();
      if (issuer && developerMCPURLProblem(issuer)) throw new Error('Authorization server: an http(s) issuer URL');
      auth = { type: 'oauth2', ...(scopes.length ? { scopes } : {}), ...(form.clientId.trim() ? { client_id: form.clientId.trim() } : {}), ...(issuer ? { authorization_server: issuer } : {}) };
    }
    return { name, transport: 'remote', url: form.url.trim(), ...(Object.keys(headers).length ? { headers } : {}), ...(auth ? { auth } : {}) };
  }
  const port = Number(form.port);
  if (!Number.isInteger(port) || port < 1 || port > 65535) throw new Error('Port: the port the server listens on inside the space');
  const path = form.path.trim() || '/mcp';
  if (!path.startsWith('/')) throw new Error('Path starts with /, e.g. /mcp');
  return { name, transport: 'http', port, path, ...(Object.keys(headers).length ? { headers } : {}) };
}

/** Fills the form from a stored server (header values are never sent back). */
export function developerMCPToForm(s: DeveloperMCPServer): DeveloperMCPForm {
  return {
    name: s.name,
    transport: s.transport,
    commandLine: s.command ? [s.command, ...(s.args ?? [])].map(quoteWord).join(' ') : '',
    project: s.project ?? '',
    env: Object.entries(s.env ?? {}).map(([k, v]) => `${k}=${v}`).join('\n'),
    port: s.port ? String(s.port) : '',
    path: s.path ?? '/mcp',
    url: s.url ?? '',
    headers: Object.keys(s.headers ?? {}).map(k => `${k}: `).join('\n'),
    oauth: !!s.auth,
    scopes: (s.auth?.scopes ?? []).join(' '),
    clientId: s.auth?.client_id ?? '',
    authorizationServer: s.auth?.authorization_server ?? '',
  };
}

/** One-line summary for lists. */
export function developerMCPSummary(s: DeveloperMCPServer): string {
  if (s.transport === 'remote') return (s.url ?? '') + (s.auth ? '  (OAuth)' : '');
  if (s.transport === 'http') return `http://127.0.0.1:${s.port}${s.path || '/mcp'} in the space`;
  return [s.command ?? '', ...(s.args ?? [])].map(quoteWord).join(' ') + (s.project ? `  (in ${s.project})` : '');
}
