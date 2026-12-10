import axios from 'axios';
import { workspaceTransport } from './transport';

const api = axios.create({ baseURL: 'api/v1' });

export interface FileEntry {
  name: string;
  path: string;
  is_dir: boolean;
  size: number;
  mod_time: string;
}

export interface BrowseResult {
  path: string;
  parent?: string;
  entries: FileEntry[];
}

export async function browseFiles(path: string): Promise<BrowseResult> {
  const res = await api.get<BrowseResult>('/files/browse', { params: { path } });
  return res.data;
}

/** Explicit, nonsecret workspace selection also works in native media and new tabs. */
export function fileServeUrl(path: string, cacheKey?: string): string {
  const bust = cacheKey ? `&v=${encodeURIComponent(cacheKey)}` : '';
  const workspace = workspaceTransport.selected ? `&workspace_id=${encodeURIComponent(workspaceTransport.selected)}` : '';
  return `api/v1/files/serve?path=${encodeURIComponent(path)}${workspace}${bust}`;
}

/** Fetch a small server-side file (e.g. a JSON manifest) as text. */
export async function fetchFileText(path: string): Promise<string> {
  const res = await api.get('/files/serve', { params: { path }, responseType: 'text', transformResponse: [(d) => d] });
  return res.data as string;
}

export async function uploadFile(file: File, dir?: string, name?: string): Promise<{ path: string; size: number }> {
  const form = new FormData();
  form.append('file', file);
  if (dir) form.append('path', dir);
  if (name) form.append('name', name);
  const res = await api.post<{ path: string; size: number }>('/files/upload', form);
  return res.data;
}

export async function deleteFile(path: string): Promise<void> {
  await api.delete('/files', { params: { path } });
}

// Durable Files-page operations. The older exports above intentionally remain
// the local execution plane used by Studio and workflow artifacts.
export async function browseStorageFiles(path: string): Promise<BrowseResult> {
  const res = await api.get<BrowseResult>('/storage/files/browse', { params: { path } });
  return res.data;
}

export function storageFileServeUrl(path: string, cacheKey?: string): string {
  const bust = cacheKey ? `&v=${encodeURIComponent(cacheKey)}` : '';
  const workspace = workspaceTransport.selected ? `&workspace_id=${encodeURIComponent(workspaceTransport.selected)}` : '';
  return `api/v1/storage/files/serve?path=${encodeURIComponent(path)}${workspace}${bust}`;
}

export async function uploadStorageFile(
  file: File,
  dir?: string,
  name?: string,
  onProgress?: (loaded: number, total: number) => void,
): Promise<{ path: string; size: number }> {
  const form = new FormData();
  form.append('file', file);
  if (dir && dir !== '.') form.append('path', dir);
  if (name) form.append('name', name);
  const res = await api.post<{ path: string; size: number }>('/storage/files/upload', form, {
    onUploadProgress: onProgress ? (e) => onProgress(e.loaded, e.total || file.size) : undefined,
  });
  return res.data;
}

export async function deleteStorageFile(path: string): Promise<void> {
  await api.delete('/storage/files', { params: { path } });
}

export async function createStorageFolder(path: string): Promise<void> {
  await api.post('/storage/files/folder', { path });
}

export interface FileShareLink {
  id: string;
  path: string;
  created_by: string;
  created_at: string;
  expires_at: string;
  downloads: number;
}

export async function listFileShares(path: string): Promise<FileShareLink[]> {
  const res = await api.get<{ data: FileShareLink[] }>('/storage/files/shares', { params: { path } });
  return res.data.data ?? [];
}

/** The returned url_path holds the key and is shown only once. */
export async function createFileShare(path: string, expiresInSeconds: number): Promise<{ share: FileShareLink; url_path: string }> {
  const res = await api.post<{ share: FileShareLink; url_path: string }>('/storage/files/shares', { path, expires_in_seconds: expiresInSeconds });
  return res.data;
}

export async function deleteFileShare(id: string): Promise<void> {
  await api.delete(`/storage/files/shares/${encodeURIComponent(id)}`);
}
