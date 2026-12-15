import axios from 'axios';
import type { LocalMCPAuthConfig, LocalMCPOAuthCredential } from '@/lib/helper/local-mcp-oauth';

const api = axios.create({
  baseURL: 'api/v1',
});

/**
 * An MCP endpoint running on the account holder's own machine.
 *
 * The server stores and validates these records. It never opens a connection
 * to one — the browser does, which is what makes a loopback address mean the
 * user's machine rather than the server's.
 */
export interface LocalMCPServer {
  id: string;
  name: string;
  url: string;
  /** Header values read back as '***'; reveal returns the stored ones. */
  headers?: Record<string, string>;
  /** Sign in with OAuth in the browser instead of a header. No secret. */
  auth?: LocalMCPAuthConfig;
  created_at?: string;
  updated_at?: string;
  /** Set on servers shared with the workspace; absent on personal ones. */
  workspace_id?: string;
  owner_user_id?: string;
  can_edit?: boolean;
}

/** Shared with the workspace rather than personal. */
export function isWorkspaceLocalMCP(server: LocalMCPServer): boolean {
  return !!server.workspace_id;
}

export async function listLocalMCPServers(): Promise<LocalMCPServer[]> {
  const res = await api.get<{ servers: LocalMCPServer[] | null }>('/chats/local-mcp-servers');

  return res.data?.servers ?? [];
}

/** Saves the personal registry; workspace entries are never sent here. */
export async function saveLocalMCPServers(servers: LocalMCPServer[]): Promise<LocalMCPServer[]> {
  const personal = servers.filter(s => !isWorkspaceLocalMCP(s));
  const res = await api.put<{ servers: LocalMCPServer[] | null }>('/chats/local-mcp-servers', { servers: personal });

  return res.data?.servers ?? [];
}

export async function listWorkspaceLocalMCPServers(): Promise<LocalMCPServer[]> {
  const res = await api.get<{ servers: LocalMCPServer[] | null }>('/chats/workspace-local-mcp-servers');

  return res.data?.servers ?? [];
}

export async function createWorkspaceLocalMCPServer(server: Pick<LocalMCPServer, 'name' | 'url' | 'headers' | 'auth'>): Promise<LocalMCPServer> {
  const res = await api.post<LocalMCPServer>('/chats/workspace-local-mcp-servers', server);

  return res.data;
}

export async function updateWorkspaceLocalMCPServer(id: string, server: Pick<LocalMCPServer, 'name' | 'url' | 'headers' | 'auth'>): Promise<LocalMCPServer> {
  const res = await api.put<LocalMCPServer>(`/chats/workspace-local-mcp-servers/${encodeURIComponent(id)}`, server);

  return res.data;
}

export async function deleteWorkspaceLocalMCPServer(id: string): Promise<void> {
  await api.delete(`/chats/workspace-local-mcp-servers/${encodeURIComponent(id)}`);
}

/**
 * Returns the stored header values for one record, at the point the browser is
 * about to dial it — so the page does not hold every credential for the whole
 * session.
 */
export async function revealLocalMCPHeaders(id: string, workspace = false): Promise<Record<string, string>> {
  const base = workspace ? 'workspace-local-mcp-servers' : 'local-mcp-servers';
  const res = await api.post<{ headers: Record<string, string> | null }>(
    `/chats/${base}/${encodeURIComponent(id)}/reveal`,
  );

  return res.data?.headers ?? {};
}

/** One account's sign-in state for a server; never carries a token. */
export interface LocalMCPOAuthStatus {
  signed_in: boolean;
  needs_reauth?: boolean;
  expires_at?: string;
  issuer?: string;
  client_id?: string;
  redirect_uri?: string;
  mcp_url?: string;
  scopes?: string[];
  can_refresh?: boolean;
  updated_at?: string;
}

/** The caller's OAuth sign-ins to local MCP servers, keyed by server id. */
export async function listLocalMCPOAuth(): Promise<Record<string, LocalMCPOAuthStatus>> {
  const res = await api.get<{ servers: Record<string, LocalMCPOAuthStatus> | null }>('/chats/local-mcp-oauth');

  return res.data?.servers ?? {};
}

/** Stores a sign-in (or a refresh) the browser obtained. */
export async function saveLocalMCPOAuth(id: string, credential: LocalMCPOAuthCredential): Promise<LocalMCPOAuthStatus> {
  const res = await api.put<LocalMCPOAuthStatus>(`/chats/local-mcp-oauth/${encodeURIComponent(id)}`, credential);

  return res.data;
}

export async function deleteLocalMCPOAuth(id: string): Promise<void> {
  await api.delete(`/chats/local-mcp-oauth/${encodeURIComponent(id)}`);
}

/** The tokens, fetched at the point the browser is about to dial. */
export async function revealLocalMCPOAuth(id: string): Promise<LocalMCPOAuthCredential | null> {
  try {
    const res = await api.post<LocalMCPOAuthCredential>(`/chats/local-mcp-oauth/${encodeURIComponent(id)}/reveal`);
    return res.data;
  } catch (e: any) {
    if (e?.response?.status === 404) return null;
    throw e;
  }
}

export interface LocalToolObservation {
  trace_id: string;
  session_id?: string;
  name: string;
  server?: string;
  status: 'ok' | 'error';
  latency_ms: number;
  error?: string;
  input?: string;
  output?: string;
}

/**
 * Reports one local tool call to Traces.
 *
 * Without it a conversation's trace would show its generations with the tool
 * steps between them missing — not as an absence, but as an unexplained gap.
 * The server marks the row as client-asserted because it did not do the work.
 *
 * Never throws: a trace is bookkeeping, and a turn must not fail because
 * bookkeeping did.
 */
export async function reportLocalToolObservation(obs: LocalToolObservation): Promise<void> {
  try {
    await api.post('/chats/tool-observations', obs);
  } catch {
    /* ignored by design */
  }
}
