import type { DeveloperMCPServer } from '../api/developer-spaces';

/** The form the "Add MCP server" editor edits. */
export interface DeveloperMCPForm {
  name: string;
  transport: 'stdio' | 'http';
  /** The whole command line for stdio, e.g. `npx -y @modelcontextprotocol/server-filesystem .` */
  commandLine: string;
  project: string;
  /** KEY=value per line. */
  env: string;
  port: string;
  path: string;
  /** Header: value per line. */
  headers: string;
}

export function emptyDeveloperMCPForm(): DeveloperMCPForm {
  return { name: '', transport: 'stdio', commandLine: '', project: '', env: '', port: '', path: '/mcp', headers: '' };
}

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
  const port = Number(form.port);
  if (!Number.isInteger(port) || port < 1 || port > 65535) throw new Error('Port: the port the server listens on inside the space');
  const path = form.path.trim() || '/mcp';
  if (!path.startsWith('/')) throw new Error('Path starts with /, e.g. /mcp');
  const headers = parsePairs(form.headers, ':', 'Header');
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
    headers: Object.keys(s.headers ?? {}).map(k => `${k}: `).join('\n'),
  };
}

/** One-line summary for lists. */
export function developerMCPSummary(s: DeveloperMCPServer): string {
  if (s.transport === 'http') return `http://127.0.0.1:${s.port}${s.path || '/mcp'} in the space`;
  return [s.command ?? '', ...(s.args ?? [])].map(quoteWord).join(' ') + (s.project ? `  (in ${s.project})` : '');
}
