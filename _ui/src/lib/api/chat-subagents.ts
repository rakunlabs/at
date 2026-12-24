import axios from 'axios';

const api = axios.create({ baseURL: 'api/v1' });

/** Chats subagents: child runs a turn starts through the `subagent` tool. */

export type ChatSubagentStatus = 'queued' | 'running' | 'completed' | 'failed' | 'cancelled';

export interface ChatSubagentArtifact {
  media_id: string;
  name: string;
  content_type: string;
  size_bytes: number;
  markdown?: string;
}

export interface ChatSubagentRun {
  id: string;
  conversation_id?: string;
  continues_run_id?: string;
  agent_id?: string;
  agent_name: string;
  description?: string;
  task?: string;
  model?: string;
  status: ChatSubagentStatus;
  result?: string;
  error?: string;
  artifacts?: ChatSubagentArtifact[] | null;
  artifacts_note?: string;
  trace_id?: string;
  parent_trace_id?: string;
  event_count: number;
  reported: boolean;
  activity?: string;
  created_at: string;
  started_at?: string;
  completed_at?: string;
  /** Model calls of the run, agents it started included. */
  model_calls?: number;
  /** Calls of models without a price; not in cost_cents. */
  unpriced_calls?: number;
  input_tokens?: number;
  output_tokens?: number;
  cost_cents?: number;
}

export interface ChatSubagentEvent {
  seq: number;
  kind: 'text' | 'tool_call' | 'tool_result' | 'progress' | 'error';
  data: Record<string, any>;
  created_at: string;
}

export interface ChatSubagentAgent {
  id?: string;
  name: string;
  description: string;
}

export interface StartChatSubagent {
  agent: string;
  description: string;
  prompt: string;
  session_id?: string;
  conversation_id?: string;
  trace_id?: string;
  model?: string;
  timeout_seconds?: number;
  max_steps?: number;
  setup: {
    reasoning_effort?: string;
    mcp_sets?: string[];
    skills?: string[];
    builtin_tools?: string[];
    mcp_code_mode?: boolean;
    max_iterations?: number;
  };
}

export async function listChatSubagentAgents(): Promise<ChatSubagentAgent[]> {
  const res = await api.get<{ agents: ChatSubagentAgent[] }>('/chats/subagents/agents');
  return res.data.agents ?? [];
}

export async function startChatSubagent(body: StartChatSubagent, signal?: AbortSignal): Promise<ChatSubagentRun> {
  const res = await api.post<ChatSubagentRun>('/chats/subagents', body, { signal });
  return res.data;
}

/**
 * One run and its steps after `after`. With wait it long-polls until a new
 * step arrives or the status changes (`until: 'done'`: until it is final).
 */
export async function getChatSubagent(
  id: string,
  options: { after?: number; wait?: number; until?: 'done' } = {},
  signal?: AbortSignal,
): Promise<{ run: ChatSubagentRun; events: ChatSubagentEvent[] }> {
  const res = await api.get<{ run: ChatSubagentRun; events: ChatSubagentEvent[] }>(`/chats/subagents/${encodeURIComponent(id)}`, {
    params: { after: options.after || undefined, wait: options.wait || undefined, until: options.until },
    signal,
  });
  return { run: res.data.run, events: res.data.events ?? [] };
}

export async function listChatSubagents(params: { conversation_id?: string; ids?: string[] }): Promise<ChatSubagentRun[]> {
  if (!params.conversation_id && !params.ids?.length) return [];
  const res = await api.get<{ runs: ChatSubagentRun[] }>('/chats/subagents', {
    params: { conversation_id: params.conversation_id || undefined, ids: params.ids?.length ? params.ids.join(',') : undefined },
  });
  return res.data.runs ?? [];
}

export async function stopChatSubagent(id: string): Promise<void> {
  await api.delete(`/chats/subagents/${encodeURIComponent(id)}`);
}

export async function markChatSubagentsReported(ids: string[]): Promise<void> {
  if (ids.length === 0) return;
  await api.post('/chats/subagents/reported', { ids });
}

/**
 * Take the finished, unreported runs of a conversation (or of ids, for an
 * unsaved chat) and mark them reported. A run is returned to exactly one
 * caller, so a report never reaches the conversation twice.
 */
export async function claimChatSubagentReports(params: { conversation_id?: string; ids?: string[] }, signal?: AbortSignal): Promise<ChatSubagentRun[]> {
  if (!params.conversation_id && !params.ids?.length) return [];
  const res = await api.post<{ runs: ChatSubagentRun[] }>('/chats/subagents/claim', {
    conversation_id: params.conversation_id || undefined,
    ids: params.ids?.length ? params.ids : undefined,
  }, { signal });
  return res.data.runs ?? [];
}

export async function linkChatSubagents(conversationId: string, ids: string[]): Promise<void> {
  if (ids.length === 0) return;
  await api.post('/chats/subagents/link', { conversation_id: conversationId, ids });
}
