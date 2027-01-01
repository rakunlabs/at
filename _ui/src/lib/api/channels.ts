import axios from 'axios';
import { workspaceTransport } from './transport';

const api = axios.create({ baseURL: 'api/v1' });

export type ChannelKind = 'public' | 'private' | 'dm';
export type MemberKind = 'user' | 'agent';

export interface ChannelRef {
  kind: MemberKind;
  id: string;
}

export interface ChannelMember {
  channel_id: string;
  kind: MemberKind;
  id: string;
  role: 'owner' | 'member';
  name?: string;
  joined_at: string;
  auto_reply: boolean;
}

export interface Channel {
  id: string;
  workspace_id: string;
  kind: ChannelKind;
  name: string;
  topic: string;
  created_by: string;
  created_at: string;
  updated_at: string;
  archived_at?: string;
  is_member: boolean;
  role?: string;
  last_read_message_id?: string;
  unread: number;
  /** Followed threads here with new replies. */
  thread_unread: number;
  /** Your own notification mode for this channel. */
  notify?: ChannelNotifyMode;
  last_activity_at?: string;
  member_count: number;
  members?: ChannelMember[];
}

export type ChannelNotifyMode = 'all' | 'mentions' | 'mute';

/** One tool call of an answer. */
export interface ChannelRunStep {
  tool: string;
  status: 'running' | 'ok' | 'error';
  ms: number;
}

export interface ChannelThread {
  channel: { id: string; kind: ChannelKind; name: string };
  root: ChannelMessage;
  latest?: ChannelMessage;
  unread: number;
}

export interface ChannelMessage {
  id: string;
  channel_id: string;
  thread_root_id?: string;
  author_kind: MemberKind | 'system';
  author_id: string;
  content: string;
  mentions: ChannelRef[];
  referenced: ChannelRef[];
  routing?: ChannelRouting;
  hop: number;
  approval?: ChannelApprovalCard;
  attachments?: ChannelAttachment[];
  reactions?: ChannelReaction[];
  status: 'posted' | 'running' | 'failed' | 'passed';
  error?: string;
  run_by_user_id?: string;
  trace_id?: string;
  reply_count: number;
  last_reply_at?: string;
  created_at: string;
  edited_at?: string;
  deleted_at?: string;
  pinned_at?: string;
  pinned_by?: string;
  steps?: ChannelRunStep[];
  /** Set when automation posted the message in its author's name. */
  via?: { kind: string; name: string; id?: string };
  thread_following?: boolean;
  thread_unread?: number;
  thread_last_read_id?: string;
  /** Set only in the browser on a message still being sent. */
  local?: 'sending';
}

export interface ChannelRouting {
  by: string;
  picked: ChannelRef[];
  scores?: Record<string, number>;
  reason?: string;
}

export interface ChannelApprovalCard {
  id: string;
  tool: string;
  arguments: string;
  status: 'pending' | 'approved' | 'denied' | 'expired' | 'cancelled';
  /** Standing grant ("go *") the person may allow for the rest of the thread. */
  allow_grant?: string;
  /** Set when the person chose to allow allow_grant in the thread. */
  remember?: boolean;
  run_by_user_id: string;
  decided_at?: string;
  expires_at: string;
}

export interface ChannelApproval {
  id: string;
  channel_id: string;
  message_id: string;
  agent_id: string;
  tool_name: string;
  arguments: Record<string, unknown>;
  status: string;
  created_at: string;
  expires_at: string;
}

export interface ChannelSettings {
  workspace_id: string;
  judge_provider: string;
  router_enabled: boolean;
  updated_by?: string;
  updated_at?: string;
}

export interface ChannelEvent {
  type: string;
  channel?: string;
  message?: string;
  thread?: string;
  member_kind?: string;
  member_id?: string;
  detail?: string;
}

export async function listChannels(browse = false): Promise<Channel[]> {
  const res = await api.get<{ channels: Channel[] }>('/channels', { params: browse ? { browse: 'true' } : undefined });
  return res.data.channels || [];
}

export async function getChannel(id: string): Promise<Channel> {
  return (await api.get<Channel>(`/channels/${id}`)).data;
}

export async function createChannel(body: { kind: 'public' | 'private'; name: string; topic?: string; members?: ChannelRef[] }): Promise<Channel> {
  return (await api.post<Channel>('/channels', body)).data;
}

export async function openDirectMessage(members: ChannelRef[]): Promise<Channel> {
  return (await api.post<Channel>('/channels/dm', { members })).data;
}

export async function updateChannel(id: string, body: { name?: string; topic?: string; archived?: boolean }): Promise<Channel> {
  return (await api.patch<Channel>(`/channels/${id}`, body)).data;
}

export interface ChannelNotes {
  channel_id: string;
  content: string;
  /** 0 while the channel has no notes. */
  version: number;
  updated_by_kind?: 'user' | 'agent';
  updated_by_id?: string;
  updated_by_name?: string;
  updated_at?: string;
}

export async function getChannelNotes(id: string): Promise<ChannelNotes> {
  return (await api.get<ChannelNotes>(`/channels/${id}/notes`)).data;
}

/** version is the one the editor opened; a stale one answers 409. */
export async function saveChannelNotes(id: string, content: string, version: number): Promise<ChannelNotes> {
  return (await api.put<ChannelNotes>(`/channels/${id}/notes`, { content, version })).data;
}

export async function joinChannel(id: string): Promise<void> {
  await api.post(`/channels/${id}/join`);
}

export async function addChannelMembers(id: string, members: ChannelRef[]): Promise<ChannelMember[]> {
  return (await api.post<{ members: ChannelMember[] }>(`/channels/${id}/members`, { members })).data.members || [];
}

export async function removeChannelMember(id: string, member: ChannelRef): Promise<void> {
  await api.delete(`/channels/${id}/members/${member.kind}/${encodeURIComponent(member.id)}`);
}

/** Returns the stored position, which stays before an answer still being written. */
export async function markChannelRead(id: string, messageId: string, thread?: string): Promise<string> {
  return (await api.post<{ last_read_message_id: string }>(`/channels/${id}/read`, { message_id: messageId, thread_root_id: thread })).data.last_read_message_id || '';
}

/** Makes a message and everything after it unread again, in its thread or the timeline. */
export async function markChannelUnread(id: string, messageId: string): Promise<void> {
  await api.post(`/channels/${id}/unread`, { message_id: messageId });
}

export async function listChannelThreads(): Promise<ChannelThread[]> {
  return (await api.get<{ threads: ChannelThread[] }>('/channels/threads')).data.threads || [];
}

export async function followChannelThread(id: string, rootId: string, on: boolean): Promise<void> {
  await api.put(`/channels/${id}/threads/${rootId}/follow`, { on });
}

export async function setChannelNotify(id: string, mode: ChannelNotifyMode): Promise<void> {
  await api.put(`/channels/${id}/notify`, { mode });
}

export async function listChannelMessages(id: string, params: { before?: string; after?: string; thread?: string; limit?: number } = {}): Promise<ChannelMessage[]> {
  const res = await api.get<{ messages: ChannelMessage[] }>(`/channels/${id}/messages`, { params });
  return res.data.messages || [];
}

export async function getChannelMessage(id: string, messageId: string): Promise<ChannelMessage> {
  return (await api.get<ChannelMessage>(`/channels/${id}/messages/${messageId}`)).data;
}

export interface ChannelReaction {
  emoji: string;
  count: number;
  users: string[];
}

export async function setChannelReaction(channelID: string, messageID: string, emoji: string, on: boolean): Promise<ChannelReaction[]> {
  return (await api.put<{ reactions: ChannelReaction[] }>(`/channels/${channelID}/messages/${messageID}/reactions`, { emoji, on })).data.reactions || [];
}

export async function setChannelPin(channelID: string, messageID: string, on: boolean): Promise<ChannelMessage> {
  return (await api.put<ChannelMessage>(`/channels/${channelID}/messages/${messageID}/pin`, { on })).data;
}

export async function listChannelPins(channelID: string): Promise<ChannelMessage[]> {
  return (await api.get<{ messages: ChannelMessage[] }>(`/channels/${channelID}/pins`)).data.messages || [];
}

/** Runs a thread command; message is the command post (summarize) or the
 *  message answered again (retry), run the agent's running answer. */
export async function runChannelCommand(channelID: string, body: { command: 'summarize' | 'retry'; thread_root_id?: string; agent_id?: string; focus?: string }): Promise<{ message: ChannelMessage; run: ChannelMessage }> {
  return (await api.post<{ message: ChannelMessage; run: ChannelMessage }>(`/channels/${channelID}/commands`, body)).data;
}

export interface ChannelAttachment {
  id: string;
  name: string;
  content_type: string;
  size_bytes: number;
}

/** Files render through <img>/<a>, which cannot send the workspace header. */
export function channelFileURL(channelID: string, fileID: string, workspace: string, download = false): string {
  const q = new URLSearchParams();
  if (workspace) q.set('workspace_id', workspace);
  if (download) q.set('download', '1');
  const qs = q.toString();
  return `api/v1/channels/${encodeURIComponent(channelID)}/files/${encodeURIComponent(fileID)}${qs ? '?' + qs : ''}`;
}

export async function uploadChannelFile(channelID: string, file: File, onProgress?: (fraction: number) => void, signal?: AbortSignal): Promise<ChannelAttachment> {
  const form = new FormData();
  form.append('file', file, file.name);
  return (await api.post<ChannelAttachment>(`/channels/${channelID}/files`, form, {
    signal,
    onUploadProgress: e => { if (onProgress && e.total) onProgress(e.loaded / e.total); },
  })).data;
}

export async function deletePendingChannelFile(channelID: string, fileID: string): Promise<void> {
  await api.delete(`/channels/${channelID}/files/${fileID}`);
}

export async function postChannelMessage(id: string, body: { content: string; thread_root_id?: string; mentions?: ChannelRef[]; file_ids?: string[] }): Promise<{ message: ChannelMessage; runs: ChannelMessage[]; deciding?: boolean }> {
  return (await api.post<{ message: ChannelMessage; runs: ChannelMessage[]; deciding?: boolean }>(`/channels/${id}/messages`, body)).data;
}

/** fileIds, when given, is the message's full new file list. */
export async function editChannelMessage(id: string, messageId: string, content: string, fileIds?: string[]): Promise<ChannelMessage> {
  const body: { content: string; file_ids?: string[] } = { content };
  if (fileIds) body.file_ids = fileIds;
  return (await api.patch<ChannelMessage>(`/channels/${id}/messages/${messageId}`, body)).data;
}

export async function deleteChannelMessage(id: string, messageId: string): Promise<void> {
  await api.delete(`/channels/${id}/messages/${messageId}`);
}

export async function stopChannelRun(id: string, messageId: string): Promise<void> {
  await api.post(`/channels/${id}/messages/${messageId}/stop`);
}

export async function setChannelAgentAutoReply(id: string, agentId: string, autoReply: boolean): Promise<void> {
  await api.put(`/channels/${id}/agents/${agentId}/auto-reply`, { auto_reply: autoReply });
}

export async function getChannelSettings(): Promise<ChannelSettings> {
  return (await api.get<ChannelSettings>('/channels/settings')).data;
}

export async function saveChannelSettings(body: { judge_provider: string; router_enabled: boolean }): Promise<ChannelSettings> {
  return (await api.put<ChannelSettings>('/channels/settings', body)).data;
}

export async function decideChannelApproval(id: string, approve: boolean, remember = false): Promise<void> {
  await api.post(`/channels/approvals/${id}`, { approve, remember });
}

export async function listChannelApprovals(): Promise<ChannelApproval[]> {
  return (await api.get<{ approvals: ChannelApproval[] }>('/channels/approvals')).data.approvals || [];
}

export interface ChannelInboxItem {
  kind: 'approval' | 'mention' | 'dm';
  channel: { id: string; kind: ChannelKind; name: string };
  message: ChannelMessage;
  unread: boolean;
}

export async function getChannelInbox(): Promise<{ items: ChannelInboxItem[]; attention: number }> {
  const res = await api.get<{ items: ChannelInboxItem[]; attention: number }>('/channels/inbox');
  return { items: res.data.items || [], attention: res.data.attention || 0 };
}

/** WebSockets cannot send X-AT-Workspace-ID, so the selection rides the query. */
export function channelSocketURL(): string {
  const url = new URL('api/v1/channels/ws', document.baseURI);
  if (workspaceTransport.selected) url.searchParams.set('workspace_id', workspaceTransport.selected);
  url.protocol = url.protocol === 'https:' ? 'wss:' : 'ws:';
  return url.href;
}

export type ChannelPushKind = 'approval' | 'mention' | 'dm' | 'answer' | 'message' | 'chat_waiting' | 'chat_answer';

export interface ChannelPushDevice {
  id: string;
  label: string;
  kinds: ChannelPushKind[];
  preview: boolean;
  host: string;
  endpoint_hash: string;
  last_success_at?: string;
  created_at: string;
}

export async function getChannelPushKey(): Promise<string> {
  return (await api.get<{ public_key: string }>('/channels/push/key')).data.public_key;
}

export async function listChannelPushDevices(): Promise<ChannelPushDevice[]> {
  return (await api.get<{ devices: ChannelPushDevice[] }>('/channels/push/devices')).data.devices || [];
}

export async function saveChannelPushDevice(subscription: PushSubscriptionJSON, label: string, kinds?: ChannelPushKind[], preview = true): Promise<ChannelPushDevice> {
  return (await api.post<ChannelPushDevice>('/channels/push/devices', { subscription, label, kinds, preview })).data;
}

export async function updateChannelPushDevice(id: string, kinds: ChannelPushKind[], preview: boolean): Promise<ChannelPushDevice> {
  return (await api.patch<ChannelPushDevice>(`/channels/push/devices/${id}`, { kinds, preview })).data;
}

export async function deleteChannelPushDevice(id: string): Promise<void> {
  await api.delete(`/channels/push/devices/${id}`);
}

export async function unsubscribeChannelPush(endpoint: string): Promise<void> {
  await api.post('/channels/push/unsubscribe', { endpoint });
}

export interface ChannelSearchHit {
  channel: { id: string; kind: ChannelKind; name: string };
  message: ChannelMessage;
  snippet: string;
}

export async function searchChannelMessages(params: { q: string; channel?: string; from?: string; has?: 'file'; before?: string; limit?: number }): Promise<ChannelSearchHit[]> {
  return (await api.get<{ results: ChannelSearchHit[] }>('/channels/search', { params })).data.results || [];
}

export interface ChannelDirectoryEntry {
  kind: 'user' | 'agent';
  id: string;
  name: string;
  description?: string;
  personal?: boolean;
  avatar_seed?: string;
}

/** People and agents of the workspace, plus the caller's own ID. */
export async function getChannelDirectory(): Promise<{ self: string; entries: ChannelDirectoryEntry[] }> {
  const res = await api.get<{ self: string; entries: ChannelDirectoryEntry[] }>('/channels/directory');
  return { self: res.data.self, entries: res.data.entries || [] };
}

/** Your own Developer Spaces for agent runs in a channel ('' = your default space). */
export interface ChannelDeveloperSpaces { space: string; spaces: string[]; developer_mcp?: string[] | null; mcp_sets?: string[] | null }

export async function getChannelDeveloperSpaces(id: string): Promise<ChannelDeveloperSpaces> {
  return (await api.get<ChannelDeveloperSpaces>(`/channels/${id}/developer-spaces`)).data;
}

export async function saveChannelDeveloperSpaces(id: string, value: ChannelDeveloperSpaces): Promise<ChannelDeveloperSpaces> {
  return (await api.put<ChannelDeveloperSpaces>(`/channels/${id}/developer-spaces`, value)).data;
}
