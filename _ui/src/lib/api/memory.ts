import axios from 'axios';

const api = axios.create({ baseURL: 'api/v1' });

export interface MemoryVault {
  /** "me", "shared" or "agent:<id>". */
  id: string;
  label: string;
  kind: 'me' | 'shared' | 'agent';
  writable: boolean;
  notes: number;
}

export interface MemoryNoteSummary {
  scope: string;
  note: string;
  title: string;
  tags: string[];
  updated?: string;
  snippet?: string;
}

export interface MemoryNote {
  scope: string;
  note: string;
  title: string;
  frontmatter?: Record<string, unknown>;
  body?: string;
  tags: string[];
  aliases?: string[];
  links: string[];
  created?: string;
  updated?: string;
}

export interface MemoryLinks {
  scope: string;
  note: string;
  outgoing: { scope?: string; note?: string; target: string }[];
  unresolved: string[];
  backlinks: MemoryNoteSummary[];
}

export interface MemoryNoteDetail {
  note: MemoryNote;
  raw: string;
  links: MemoryLinks;
  writable: boolean;
}

export async function listMemoryVaults(all = false): Promise<MemoryVault[]> {
  const res = await api.get<{ vaults: MemoryVault[] }>('memory/vaults', { params: all ? { all: 'true' } : {} });
  return res.data.vaults ?? [];
}

export async function listMemoryNotes(vault: string, params: { q?: string; tag?: string; folder?: string } = {}): Promise<{ notes: MemoryNoteSummary[]; total: number; vault: MemoryVault }> {
  const clean: Record<string, string> = { vault };
  for (const [k, v] of Object.entries(params)) if (v) clean[k] = v;
  const res = await api.get('memory/notes', { params: clean });
  return { notes: res.data.notes ?? [], total: res.data.total ?? 0, vault: res.data.vault };
}

export async function getMemoryNote(vault: string, note: string, scope?: string): Promise<MemoryNoteDetail> {
  const res = await api.get<MemoryNoteDetail>('memory/note', { params: { vault, note, ...(scope ? { scope } : {}) } });
  return res.data;
}

/** expect is the content the editor opened, '' for a new note. */
export async function putMemoryNote(vault: string, scope: string, note: string, content: string, expect: string | null): Promise<{ note: MemoryNote; raw: string }> {
  const res = await api.put('memory/note', { vault, scope, note, content, expect });
  return res.data;
}

export async function deleteMemoryNote(vault: string, scope: string, note: string): Promise<void> {
  await api.delete('memory/note', { params: { vault, scope, note } });
}

export async function resolveMemoryLink(vault: string, from: string, target: string): Promise<{ found: boolean; scope?: string; note?: string }> {
  const res = await api.get('memory/resolve', { params: { vault, from, target } });
  return res.data;
}

export interface MemoryProposal {
  id: string;
  vault: string;
  action: 'create' | 'append' | 'replace' | 'delete';
  note: string;
  content?: string;
  reason?: string;
  /** The note as it was when the change was proposed. */
  current?: string;
  source: string;
  created_at: string;
}

export interface MemoryLearnResult {
  /** Notes written to the person's own memory. */
  saved: string[];
  /** Changes waiting for approval. */
  proposed: number;
  skipped: number;
  partial?: boolean;
  /** Past chats read, and where the older ones start. */
  read?: number;
  before?: string;
}

/** The prompt section listing the notes, '' when there are none. */
export async function getMemoryIndex(): Promise<string> {
  const res = await api.get<{ prompt: string }>('memory/index');
  return res.data.prompt ?? '';
}

export async function reflectMemory(body: { conversation_id: string } | { channel_id: string; thread_root_id?: string; agent_id?: string }): Promise<MemoryLearnResult> {
  const res = await api.post<MemoryLearnResult>('memory/reflect', body);
  return res.data;
}

/** model is provider/model. */
export async function meditateMemory(vault: string, model: string): Promise<MemoryLearnResult> {
  const res = await api.post<MemoryLearnResult>('memory/meditate', { vault, model });
  return res.data;
}

/** Looks through past chats for what no note holds; only proposes changes. */
export async function ruminateMemory(model: string, before = ''): Promise<MemoryLearnResult> {
  const res = await api.post<MemoryLearnResult>('memory/ruminate', { model, before });
  return res.data;
}

export async function listMemoryProposals(): Promise<MemoryProposal[]> {
  const res = await api.get<{ proposals: MemoryProposal[] }>('memory/proposals');
  return res.data.proposals ?? [];
}

export async function decideMemoryProposal(id: string, approve: boolean): Promise<void> {
  await api.post(`memory/proposals/${id}`, { approve });
}

/** What a reflect or tidy run did, in one sentence. */
export function memoryLearnSummary(r: MemoryLearnResult): string {
  const parts: string[] = [];
  if (r.saved.length) parts.push(`Saved to your notes: ${r.saved.join(', ')}.`);
  if (r.proposed) parts.push(`${r.proposed} ${r.proposed === 1 ? 'change waits' : 'changes wait'} for your approval in Files → Memory.`);
  if (!parts.length) parts.push('Nothing worth keeping was found.');
  if (r.partial) parts.push('Only the newest part was read.');
  return parts.join(' ');
}
