import axios from 'axios';
import { authFetch, workspaceTransport } from './transport';

const api = axios.create({ baseURL: 'api/v1' });

/**
 * The space the Developer Spaces page works in. Every /developer-space/*
 * request carries it as X-AT-Developer-Space (WebSockets and downloads as
 * ?space=); empty means the account's default space. Chats does not use it:
 * a conversation sends its own space with each tool call.
 */
export const developerSpaceSelection = { id: '' };

api.interceptors.request.use(config => {
  // A caller that names a space itself (Chats, even with '' for the default)
  // keeps it: only requests that name none get the page's selection.
  if (developerSpaceSelection.id && config.url?.startsWith('/developer-space') && !config.url.startsWith('/developer-spaces') && config.headers?.['X-AT-Developer-Space'] === undefined) {
    config.headers = config.headers ?? {};
    config.headers['X-AT-Developer-Space'] = developerSpaceSelection.id;
  }
  return config;
});

export interface DeveloperSpaceConfig { disable_formatter?: boolean; isolation?: '' | 'microvm' | 'sysbox'; docker_inside?: boolean; mcp_servers?: DeveloperMCPServer[] }

/**
 * An MCP server inside a Developer Space. "stdio": AT starts `command` in
 * the space. "http": a server already listening on the space's 127.0.0.1.
 * "remote": any http(s) URL, requested from inside the space, so it uses the
 * space's network (a computer's LAN or VPN). AT reaches all of them through
 * the space itself, so no port is opened.
 */
export interface DeveloperMCPServer {
  name: string;
  transport: 'stdio' | 'http' | 'remote';
  command?: string; args?: string[]; project?: string; env?: Record<string, string>;
  port?: number; path?: string;
  url?: string;
  /**
   * OAuth sign-in for a remote server. Every request (discovery,
   * registration, exchange, refresh) goes through the space; the tokens are
   * your personal connection, never part of the space settings.
   */
  auth?: { type: 'oauth2'; scopes?: string[]; client_id?: string; authorization_server?: string };
  /** Values are never sent back; an empty value keeps the stored one. */
  headers?: Record<string, string>;
}

export interface DeveloperMCPServerStatus extends DeveloperMCPServer {
  tools: string[];
  error?: string;
  /** Set for a server of another space attached to the chat. */
  space?: string;
  space_name?: string;
  /** Your sign-in to an OAuth server. */
  auth_status?: { state: 'signed_in' | 'sign_in_required' | 'reauth_required'; account?: string; connection_id?: string; expires_at?: string };
}

export const DEFAULT_DEVELOPER_IMAGE = 'debian:13.8-slim';

export interface DeveloperRuntime {
  backend: string; preserves_root_on_stop: boolean; persistent_home: boolean;
  multi_replica: boolean; notice?: string;
  /** The backend cannot run sandboxes on this server (e.g. no docker CLI); notice says why. */
  unavailable?: boolean;
  /** Kata runtime the server uses for microVM spaces; empty when unavailable. */
  microvm_runtime?: string; microvm_notice?: string;
  /** "sysbox-runc" when Sysbox is available; otherwise sysbox_notice says why. */
  sysbox_runtime?: string; sysbox_notice?: string;
}

export interface DeveloperSpace {
  id: string; workspace_id: string; owner_user_id: string;
  name: string;
  /** "container" runs on the server; "machine" on one of your computers. */
  kind: 'container' | 'machine';
  machine_id?: string; root_path?: string;
  is_default: boolean;
  status: 'pending' | 'ready' | 'stopped' | 'error'; image?: string;
  cpu_limit?: string; memory_limit?: string; disk_limit_bytes?: number;
  config: DeveloperSpaceConfig; error?: string; last_active_at?: string;
  created_at: string; updated_at: string;
  runtime?: DeveloperRuntime;
  execution_suspended?: boolean;
  active_control_id?: string;
}

export interface DeveloperFileEntry { name: string; path: string; type: 'file' | 'dir' | 'symlink'; size: number; mtime: number }
export interface DeveloperFileContent { path: string; size: number; content?: string; version?: string; binary?: boolean; too_large?: boolean }
export interface DeveloperSearchMatch { path: string; line: number; text: string }

export interface DeveloperGitFile { path: string; orig_path?: string; index: string; worktree: string }
export interface DeveloperGitChange { path: string; additions: number; deletions: number; binary?: boolean }
export interface DeveloperGitStatus {
  repository: boolean; branch?: string; upstream?: string; ahead: number; behind: number;
  staged: DeveloperGitFile[]; unstaged: DeveloperGitFile[]; untracked: string[]; conflicted: string[];
  /** Present only when requested with numstat: line counts against HEAD. */
  changes?: DeveloperGitChange[];
}
export interface DeveloperGitBranch { name: string; current: boolean; remote: boolean }

// ─── Space ───

export async function getDeveloperSpace() { return (await api.get<DeveloperSpace>('/developer-space')).data; }
export async function updateDeveloperSpace(body: Partial<DeveloperSpace>) { return (await api.put<DeveloperSpace>('/developer-space', body)).data; }
export async function startDeveloperSpace() { return (await api.post<DeveloperSpace>('/developer-space/start')).data; }
export async function stopDeveloperSpace() { return (await api.post<DeveloperSpace>('/developer-space/stop')).data; }
export async function resetDeveloperSpace() { return (await api.post<{ deleted: string; cleanup_warning?: string }>('/developer-space/reset', { confirm: true })).data; }

// ─── Several spaces ───

export async function listDeveloperSpaces() { return (await api.get<{ spaces: DeveloperSpace[] }>('/developer-spaces')).data.spaces; }
export async function createDeveloperSpace(body: { name: string; kind: 'container' | 'machine'; machine_id?: string; root_path?: string; image?: string }) {
  return (await api.post<DeveloperSpace>('/developer-spaces', body)).data;
}
export async function updateDeveloperSpaceMeta(id: string, body: { name?: string; default?: boolean }) {
  return (await api.patch<DeveloperSpace>(`/developer-spaces/${encodeURIComponent(id)}`, body)).data;
}
export async function deleteDeveloperSpace(id: string) {
  return (await api.delete<{ deleted: string }>(`/developer-spaces/${encodeURIComponent(id)}`, { params: { confirm: true } })).data;
}

// ─── Computers (`at machine connect`) ───

export interface DeveloperMachine {
  id: string; name: string; os?: string; arch?: string; hostname?: string; agent_version?: string;
  /** The folder the computer shares; spaces use folders inside it. */
  default_root?: string;
  paired: boolean; online: boolean;
  pairing_expires_at?: string; last_seen_at?: string; created_at: string;
}

export interface DeveloperMachinePairing {
  machine: DeveloperMachine; token: string; server: string; expires_at?: string;
  /** Ready to paste on the computer. */
  command: string;
}

export async function listDeveloperMachines() { return (await api.get<{ machines: DeveloperMachine[] }>('/developer-machines')).data.machines; }
export async function createDeveloperMachine(name: string) { return (await api.post<DeveloperMachinePairing>('/developer-machines', { name })).data; }
export async function renewDeveloperMachinePairing(id: string) { return (await api.post<DeveloperMachinePairing>(`/developer-machines/${encodeURIComponent(id)}/pairing`)).data; }
export async function renameDeveloperMachine(id: string, name: string) { return (await api.patch<DeveloperMachine>(`/developer-machines/${encodeURIComponent(id)}`, { name })).data; }
export async function deleteDeveloperMachine(id: string) { await api.delete(`/developer-machines/${encodeURIComponent(id)}`); }

// ─── Home (per account, shared by the account's spaces in every workspace) ───

export interface DeveloperHome { enabled: boolean; path: string; default_path: string }

export async function getDeveloperHome() { return (await api.get<DeveloperHome>('/developer-space/home')).data; }
export async function updateDeveloperHome(body: { enabled: boolean; path: string }) { return (await api.put<DeveloperHome>('/developer-space/home', body)).data; }
/** Writes one file into the home at `path` (relative to it), default mode 600. */
export async function uploadDeveloperHomeFile(file: File, path = '', mode = '') {
  const form = new FormData();
  form.append('file', file);
  if (path) form.append('path', path);
  if (mode) form.append('mode', mode);
  return (await api.post<{ path: string; size: number; mode: string }>('/developer-space/home/files', form)).data;
}
export async function resetDeveloperHome() { return (await api.post<{ deleted: boolean }>('/developer-space/home/reset', { confirm: true })).data; }

// ─── Files ───

export async function listDeveloperFiles(path: string) { return (await api.get<{ path: string; entries: DeveloperFileEntry[]; truncated: boolean }>('/developer-space/files', { params: { path } })).data; }
export async function readDeveloperFile(path: string) { return (await api.get<DeveloperFileContent>('/developer-space/files/content', { params: { path } })).data; }
export async function writeDeveloperFile(path: string, content: string, version = '') { return (await api.put<{ path: string; size: number; version: string }>('/developer-space/files/content', { path, content, version })).data; }
export async function createDeveloperFile(path: string, type: 'file' | 'dir') { return (await api.post<DeveloperFileEntry>('/developer-space/files', { path, type })).data; }
export async function renameDeveloperFile(from: string, to: string) { return (await api.post<DeveloperFileEntry>('/developer-space/files/rename', { from, to })).data; }
export async function copyDeveloperFile(from: string, to: string) { return (await api.post<DeveloperFileEntry>('/developer-space/files/copy', { from, to })).data; }
export async function deleteDeveloperFile(path: string) { await api.delete('/developer-space/files', { params: { path } }); }
export async function uploadDeveloperFile(folder: string, file: File) {
  const form = new FormData();
  form.append('path', folder);
  form.append('file', file);
  return (await api.post<{ path: string }>('/developer-space/files/upload', form)).data;
}
export async function searchDeveloperFiles(project: string, pattern: string) { return (await api.get<{ matches: DeveloperSearchMatch[]; truncated: boolean }>('/developer-space/search', { params: { path: project, pattern } })).data; }
export async function cloneDeveloperProject(remote: string, name = '', branch = '') { return (await api.post<{ path: string }>('/developer-space/clone', { remote, name, branch })).data; }

/** Raw bytes for images/downloads. Fetched (not linked) so the workspace header is sent. */
export async function fetchDeveloperFileBlob(path: string): Promise<Blob> {
  const url = new URL(`api/v1/developer-space/files/raw?path=${encodeURIComponent(path)}`, document.baseURI);
  if (developerSpaceSelection.id) url.searchParams.set('space', developerSpaceSelection.id);
  const response = await authFetch(url);
  if (!response.ok) throw new Error((await response.text()) || `download failed (${response.status})`);
  return response.blob();
}

/**
 * A URL a <video>/<audio> element or a plain link can use directly: it
 * carries the workspace and space as query selectors, because native
 * elements cannot send headers. The server streams it with Range support.
 */
export function developerFileURL(path: string, opts: { download?: boolean; folder?: boolean } = {}): string {
  const url = new URL(`api/v1/developer-space/files/${opts.folder ? 'archive' : 'raw'}`, document.baseURI);
  url.searchParams.set('path', path);
  if (workspaceTransport.selected) url.searchParams.set('workspace_id', workspaceTransport.selected);
  if (developerSpaceSelection.id) url.searchParams.set('space', developerSpaceSelection.id);
  if (opts.download) url.searchParams.set('download', '1');
  return url.toString();
}

// ─── Git ───

export async function getDeveloperGitStatus(project: string, numstat = false) { return (await api.get<DeveloperGitStatus>('/developer-space/git/status', { params: numstat ? { project, numstat: true } : { project } })).data; }
export async function getDeveloperGitDiff(project: string, file = '', opts: { staged?: boolean; untracked?: boolean; head?: boolean } = {}) {
  return (await api.get<{ diff: string }>('/developer-space/git/diff', { params: { project, file, staged: !!opts.staged, untracked: !!opts.untracked, ...(opts.head ? { head: true } : {}) } })).data;
}
export async function listDeveloperGitBranches(project: string) { return (await api.get<DeveloperGitBranch[]>('/developer-space/git/branches', { params: { project } })).data; }
export async function stageDeveloperGit(project: string, paths: string[]) { await api.post('/developer-space/git/stage', { project, paths }); }
export async function unstageDeveloperGit(project: string, paths: string[]) { await api.post('/developer-space/git/unstage', { project, paths }); }
export async function discardDeveloperGit(project: string, paths: string[]) { await api.post('/developer-space/git/discard', { project, paths, confirm: true }); }
export async function commitDeveloperGit(project: string, message: string) { return (await api.post<{ head: string }>('/developer-space/git/commit', { project, message })).data; }
export async function checkoutDeveloperGit(project: string, branch: string, create = false) { await api.post('/developer-space/git/checkout', { project, branch, create }); }
export async function pullDeveloperGit(project: string) { return (await api.post<{ output: string }>('/developer-space/git/pull', { project })).data; }
export async function pushDeveloperGit(project: string, branch: string) { return (await api.post<{ branch: string; output: string }>('/developer-space/git/push', { project, branch, confirm: true })).data; }

// ─── MCP servers inside the space ───

/** With check, every server is started (or reached) and reports its tools. */
export interface SpacePublication {
  id: string; name: string; kind: 'template' | 'live'; owner: string; mine: boolean;
  tools?: { name: string; description: string }[];
  template?: DeveloperMCPServer;
}

const publicationsPath = '/developer-space/publications';
export async function listSpacePublications() {
  return (await api.get<SpacePublication[]>(publicationsPath)).data;
}
export async function publishSpaceServer(space: string, name: string, kind: SpacePublication['kind'], tools: string[], template?: DeveloperMCPServer) {
  await api.post(publicationsPath, { name, kind, tools, template }, { headers: { 'X-AT-Developer-Space': space } });
}
export async function unpublishSpaceServer(id: string) {
  await api.delete(`${publicationsPath}/${encodeURIComponent(id)}`);
}

export async function listDeveloperMCPServers(space = '', check = false) {
  return (await api.get<{ servers: DeveloperMCPServerStatus[] }>('/developer-space/mcp-servers', { params: check ? { check: true } : undefined, headers: { 'X-AT-Developer-Space': space } })).data.servers;
}
export async function saveDeveloperMCPServer(server: DeveloperMCPServer, space = '', check = true) {
  return (await api.put<{ servers: DeveloperMCPServerStatus[] }>('/developer-space/mcp-servers', server, { params: check ? { check: true } : undefined, headers: { 'X-AT-Developer-Space': space } })).data.servers;
}
export async function deleteDeveloperMCPServer(name: string, space = '') {
  return (await api.delete<{ servers: DeveloperMCPServerStatus[] }>('/developer-space/mcp-servers', { params: { name }, headers: { 'X-AT-Developer-Space': space } })).data.servers;
}
/** Starts the OAuth sign-in of a remote server; open the URL in a popup. */
export async function startDeveloperMCPOAuth(name: string, space = '') {
  return (await api.post<{ authorize_url: string }>('/developer-space/mcp-servers/oauth/start', { name, mode: 'browser' }, { headers: { 'X-AT-Developer-Space': space } })).data;
}
export interface DeveloperComputerSignIn { sign_in_id: string; authorize_url: string; opened: boolean; open_error?: string }
/** Opens the sign-in in the space's computer's own browser (RFC 8252 loopback). */
export async function startDeveloperMCPOAuthOnComputer(name: string, space = '') {
  return (await api.post<DeveloperComputerSignIn>('/developer-space/mcp-servers/oauth/start', { name, mode: 'computer' }, { headers: { 'X-AT-Developer-Space': space } })).data;
}
export async function developerMCPSignInStatus(id: string, signal?: AbortSignal) {
  return (await api.get<{ status: 'waiting' | 'signed_in' | 'failed' | 'cancelled'; message: string }>(`/developer-space/mcp-servers/oauth/sign-ins/${encodeURIComponent(id)}`, { signal })).data;
}
export async function cancelDeveloperMCPSignIn(id: string) {
  await api.delete(`/developer-space/mcp-servers/oauth/sign-ins/${encodeURIComponent(id)}`);
}
export async function signOutDeveloperMCP(name: string, space = '') {
  return (await api.delete<{ servers: DeveloperMCPServerStatus[] }>('/developer-space/mcp-servers/oauth', { params: { name }, headers: { 'X-AT-Developer-Space': space } })).data.servers;
}

// ─── Tools for Chats ───

export interface DeveloperToolDef {
  name: string; description: string; input_schema: Record<string, unknown>;
  /** Chats asks the reader before each call. */
  confirm: boolean;
  /** The tool changes files and reports a diff. */
  edits: boolean;
  /** The tool belongs to an MCP server inside the space. */
  mcp?: boolean;
}

export interface DeveloperToolsInfo {
  tools: DeveloperToolDef[];
  space: { id?: string; name?: string; kind?: DeveloperSpace['kind']; status: DeveloperSpace['status']; execution_suspended: boolean; online?: boolean };
  /** How the system prompt should describe the space; empty for containers. */
  environment?: string;
  /** The space's MCP servers and whether they answered. */
  mcp_servers?: DeveloperMCPServerStatus[];
  /** The project's AGENTS.md (or CLAUDE.md) when a project was asked for and has one. */
  instructions?: DeveloperInstructions;
}

export interface DeveloperInstructions {
  project: string;
  path: string;
  content: string;
  truncated?: boolean;
  size: number;
}

export interface DeveloperToolResult {
  output: string; error?: string; project?: string;
  /** Set when the call ran in another attached space than the chat's own. */
  space?: string;
  changed?: string[]; diff?: string; diff_truncated?: boolean;
  /** "<space ID>/<server>": the call added or removed an MCP server of a space. */
  mcp_added?: string; mcp_removed?: string;
}

/** Chats passes its conversation's space; empty is the default space. */
export async function listDeveloperTools(project = '', signal?: AbortSignal, space = '', spaces: string[] = [], mcp?: string[], mcpOnly = false) {
  const params: Record<string, string> = {};
  if (mcpOnly) params.mcp_only = 'true';
  if (mcp) params.mcp = mcp.join(',');
  if (project) params.project = project;
  // The chat's attached spaces: their MCP servers' tools are listed too.
  if (spaces.length) params.spaces = spaces.join(',');
  return (await api.get<DeveloperToolsInfo>('/developer-space/tools', { params, signal, headers: { 'X-AT-Developer-Space': space } })).data;
}

export async function callDeveloperTool(body: { name: string; arguments: Record<string, unknown>; project: string; space?: string; spaces?: string[]; mcp?: string[]; trace_id?: string; session_id?: string }, signal?: AbortSignal) {
  return (await api.post<DeveloperToolResult>('/developer-space/tools/call', body, { signal, headers: { 'X-AT-Developer-Space': body.space ?? '' } })).data;
}

/** WebSockets cannot send X-AT-Workspace-ID, so the selection rides the query. */
export function developerTerminalURL(cwd: string) {
  const url = new URL(`api/v1/developer-space/terminal`, document.baseURI);
  if (cwd) url.searchParams.set('cwd', cwd);
  if (developerSpaceSelection.id) url.searchParams.set('space', developerSpaceSelection.id);
  if (workspaceTransport.selected) url.searchParams.set('workspace_id', workspaceTransport.selected);
  url.protocol = url.protocol === 'https:' ? 'wss:' : 'ws:';
  return url.href;
}
