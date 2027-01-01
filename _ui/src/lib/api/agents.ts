import axios from 'axios';
import type { ListResult, ListParams } from './types';

const api = axios.create({ baseURL: 'api/v1' });

/**
 * A skill attachment. Plain strings and {id, connections?} objects are both
 * accepted by the backend (see service.SkillRef). The UI normalizes to the
 * object form so per-skill connection overrides can be edited uniformly.
 */
export interface SkillRef {
  id: string;
  /** provider name → connection ID (overrides AgentConfig.connections) */
  connections?: Record<string, string>;
}

export interface AgentConfig {
  description: string;
  /** Free-form label to organize agents in the UI (filter/sort only). */
  group?: string;
  provider: string;
  model: string;
  /** Empty or omitted uses provider/model defaults. */
  reasoning_effort?: string;
  system_prompt: string;
  /** Accepts either plain skill names/IDs (legacy) or SkillRef objects. */
  skills: Array<string | SkillRef>;
  mcp_sets: string[];
  developer_mcp?: string[];
  /** Offer MCP tools through code_execute instead of listing each one. */
  mcp_code_mode?: boolean;
  /** Offer the dev_* Developer Space tools when the agent answers in a channel. */
  developer_tools?: boolean;
  /** Offer them in Sessions, organization tasks and workflows too. */
  developer_runs?: boolean;
  mcp_urls: string[];
  /** Workflow NAMES exposed to the agent as callable wf_<name> tools. */
  workflows?: string[];
  builtin_tools: string[];
  /** Agents this agent may launch through the agent_run built-in. */
  subagents?: string[];
  max_iterations: number;
  tool_timeout: number;
  confirmation_required_tools?: string[];
  avatar_seed?: string;
  /** provider name → connection ID (agent-level default binding) */
  connections?: Record<string, string>;
  /**
   * Default-workspace agents visible from every workspace (the provider
   * sharing pattern). Only a platform administrator may set it.
   */
  shared_with_all_workspaces?: boolean;
}

/** Agent ownership tier: derived on read, requested via `scope` on create. */
export type AgentScope = 'workspace' | 'personal' | 'global';

export interface Agent {
  id: string;
  workspace_id?: string;
  /** Non-empty = personal agent owned by that account. */
  owner_user_id?: string;
  /** Tier derived by the server ("workspace" | "personal" | "global"). */
  scope?: AgentScope;
  name: string;
  config: AgentConfig;
  created_at: string;
  updated_at: string;
  created_by: string;
  updated_by: string;
}

export async function listAgents(params?: ListParams): Promise<ListResult<Agent>> {
  const res = await api.get<ListResult<Agent>>('/agents', { params });
  return res.data;
}

export async function getAgent(id: string): Promise<Agent> {
  const res = await api.get<Agent>(`/agents/${id}`);
  return res.data;
}

export async function createAgent(data: Partial<Agent>): Promise<Agent> {
  const res = await api.post<Agent>('/agents', data);
  return res.data;
}

export async function updateAgent(id: string, data: Partial<Agent>): Promise<Agent> {
  const res = await api.put<Agent>(`/agents/${id}`, data);
  return res.data;
}

export async function deleteAgent(id: string): Promise<void> {
  await api.delete(`/agents/${id}`);
}

export async function publishAgent(id: string): Promise<Agent> {
  const res = await api.post<Agent>(`/agents/${id}/publish`);
  return res.data;
}

// ─── Import / Export ───

export async function exportAgent(id: string): Promise<string> {
  const res = await api.get<string>(`/agents/${id}/export`, { responseType: 'text' as any });
  return res.data;
}

export async function exportAgentJSON(id: string): Promise<Partial<Agent>> {
  const res = await api.get<Partial<Agent>>(`/agents/${id}/export-json`);
  return res.data;
}

export async function importAgent(markdownContent: string, scope: AgentScope = 'personal'): Promise<Agent> {
  const res = await api.post<Agent>('/agents/import', markdownContent, {
    params: { scope },
    headers: { 'Content-Type': 'text/markdown' },
  });
  return res.data;
}

export async function previewImportAgent(markdownContent: string): Promise<Partial<Agent>> {
  const res = await api.post<Partial<Agent>>('/agents/import/preview', markdownContent, {
    headers: { 'Content-Type': 'text/markdown' },
  });
  return res.data;
}
