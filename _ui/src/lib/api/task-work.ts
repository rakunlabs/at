import axios from 'axios';
import type { Task } from './tasks';
import type { TaskWork, TaskWorkSpec } from '../helper/task-work';

const api = axios.create({ baseURL: 'api/v1' });

export async function listTaskWork(): Promise<TaskWork[]> {
  return (await api.get<{ work: TaskWork[] }>('/task-work')).data.work;
}

export async function getTaskWork(id: string): Promise<TaskWork | null> {
  return (await api.get<{ work: TaskWork | null }>(`/tasks/${id}/work`)).data.work;
}

export async function saveTaskWork(id: string, spec: TaskWorkSpec): Promise<TaskWork> {
  return (await api.put<{ work: TaskWork }>(`/tasks/${id}/work`, spec)).data.work;
}

export type TaskWorkAction = 'start' | 'approve' | 'reject' | 'continue' | 'stop' | 'note';

/** version names the result the person looked at; approving needs it. */
export async function actOnTaskWork(id: string, action: TaskWorkAction, text = '', version = ''): Promise<TaskWork> {
  return (await api.post<{ work: TaskWork }>(`/tasks/${id}/work`, { action, text, version })).data.work;
}

export function taskWorkFileURL(id: string, name: string, workspace: string): string {
  const q = new URLSearchParams({ name });
  if (workspace) q.set('workspace_id', workspace);
  return `api/v1/tasks/${encodeURIComponent(id)}/work/file?${q}`;
}

export async function taskFromMessage(channelId: string, messageId: string): Promise<Task> {
  return (await api.post<{ task: Task }>(`/channels/${channelId}/messages/${messageId}/task`, {})).data.task;
}

/** Top-level folders of one of the caller's Developer Spaces. */
export async function listSpaceProjects(space: string): Promise<string[]> {
  const res = await api.get<{ entries: { name: string; type: string }[] }>('/developer-space/files', { params: { path: '' }, headers: { 'X-AT-Developer-Space': space } });
  return (res.data.entries || []).filter(e => e.type === 'dir' && !e.name.startsWith('.')).map(e => e.name);
}
