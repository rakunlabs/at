import type { Extension } from '@codemirror/state';

export interface DeveloperTerminalTab { id: string; cwd: string; generation: number }

/** Parent folder of a space path ("" for top level). */
export function parentPath(path: string): string {
  const index = path.lastIndexOf('/');
  return index === -1 ? '' : path.slice(0, index);
}

export function baseName(path: string): string {
  return path.slice(path.lastIndexOf('/') + 1);
}

export function joinPath(folder: string, name: string): string {
  return folder ? `${folder}/${name}` : name;
}

/** The project a path belongs to: its first segment. */
export function projectOf(path: string): string {
  const index = path.indexOf('/');
  return index === -1 ? path : path.slice(0, index);
}

/** True when `path` is `folder` or inside it. */
export function isWithin(path: string, folder: string): boolean {
  return folder === '' || path === folder || path.startsWith(folder + '/');
}

/** Rewrites `path` after `from` was renamed to `to`; unrelated paths are unchanged. */
export function renamedPath(path: string, from: string, to: string): string {
  if (path === from) return to;
  if (path.startsWith(from + '/')) return to + path.slice(from.length);
  return path;
}

/**
 * Validates a name typed into the tree. A name is one segment; nesting is
 * expressed by creating inside a folder, so "a/b" here is a mistake.
 */
export function validEntryName(name: string): string | null {
  const trimmed = name.trim();
  if (!trimmed) return 'Enter a name.';
  if (trimmed === '.' || trimmed === '..') return 'That name is reserved.';
  if (/[/\\\0]/.test(trimmed)) return 'Names cannot contain slashes.';
  return null;
}

const IMAGE_EXT = new Set(['png', 'jpg', 'jpeg', 'gif', 'webp', 'bmp', 'ico', 'avif']);
const VIDEO_EXT = new Set(['mp4', 'webm', 'mov', 'm4v', 'ogv', 'mkv']);
const AUDIO_EXT = new Set(['mp3', 'wav', 'ogg', 'oga', 'flac', 'm4a', 'aac', 'opus']);

/** How the editor area shows a file: as text, or with a media viewer. */
export type PreviewKind = 'image' | 'video' | 'audio' | 'pdf' | 'text';

export function previewKind(path: string): PreviewKind {
  const ext = extensionOf(path);
  if (IMAGE_EXT.has(ext)) return 'image';
  if (VIDEO_EXT.has(ext)) return 'video';
  if (AUDIO_EXT.has(ext)) return 'audio';
  if (ext === 'pdf') return 'pdf';
  return 'text';
}

/** One file of a dropped or picked folder, with its path inside the upload. */
export interface UploadItem { file: File; relativePath: string }

/**
 * The folders an upload needs, shallowest first, so each can be created
 * before the files inside it. `relativePath` is the browser's
 * webkitRelativePath ("dir/sub/a.txt").
 */
export function uploadFolders(items: Pick<UploadItem, 'relativePath'>[]): string[] {
  const folders = new Set<string>();
  for (const item of items) {
    const parts = item.relativePath.split('/').filter(Boolean);
    for (let i = 1; i < parts.length; i++) folders.add(parts.slice(0, i).join('/'));
  }
  return [...folders].sort((a, b) => a.split('/').length - b.split('/').length || a.localeCompare(b));
}

/** Rejects path segments a hostile archive or drop could carry. */
export function safeRelativePath(path: string): boolean {
  const parts = path.split('/');
  return parts.length > 0 && parts.every(p => p !== '' && p !== '.' && p !== '..' && !p.includes('\\') && !p.includes('\0'));
}

export function extensionOf(path: string): string {
  const name = baseName(path).toLowerCase();
  const dot = name.lastIndexOf('.');
  return dot <= 0 ? name : name.slice(dot + 1);
}

export function isImagePath(path: string): boolean {
  return IMAGE_EXT.has(extensionOf(path));
}

export function isMarkdownFile(path: string): boolean {
  return ['md', 'markdown', 'mdx'].includes(extensionOf(path));
}

type LegacyMode = Parameters<typeof import('@codemirror/language').StreamLanguage.define>[0];

async function legacy(load: () => Promise<LegacyMode>): Promise<Extension> {
  const [{ StreamLanguage }, mode] = await Promise.all([import('@codemirror/language'), load()]);
  return StreamLanguage.define(mode);
}

/** Syntax mode for a file, loaded lazily. Unknown types get plain text. */
export async function languageFor(path: string): Promise<Extension> {
  const ext = extensionOf(path);
  const name = baseName(path).toLowerCase();
  switch (ext) {
    case 'js': case 'mjs': case 'cjs': case 'jsx':
      return (await import('@codemirror/lang-javascript')).javascript({ jsx: true });
    case 'ts': case 'mts': case 'cts': case 'tsx':
      return (await import('@codemirror/lang-javascript')).javascript({ typescript: true, jsx: ext === 'tsx' });
    case 'svelte': case 'vue': case 'html': case 'htm': case 'xml': case 'svg':
      return legacy(async () => (await import('@codemirror/legacy-modes/mode/xml')).html);
    case 'json': case 'jsonc':
      return (await import('@codemirror/lang-json')).json();
    case 'py':
      return (await import('@codemirror/lang-python')).python();
    case 'go':
      return legacy(async () => (await import('@codemirror/legacy-modes/mode/go')).go);
    case 'rs':
      return legacy(async () => (await import('@codemirror/legacy-modes/mode/rust')).rust);
    case 'sh': case 'bash': case 'zsh':
      return legacy(async () => (await import('@codemirror/legacy-modes/mode/shell')).shell);
    case 'yml': case 'yaml':
      return legacy(async () => (await import('@codemirror/legacy-modes/mode/yaml')).yaml);
    case 'toml':
      return legacy(async () => (await import('@codemirror/legacy-modes/mode/toml')).toml);
    case 'css': case 'scss': case 'less':
      return legacy(async () => (await import('@codemirror/legacy-modes/mode/css')).css);
    case 'sql':
      return legacy(async () => (await import('@codemirror/legacy-modes/mode/sql')).standardSQL);
    case 'rb':
      return legacy(async () => (await import('@codemirror/legacy-modes/mode/ruby')).ruby);
    case 'lua':
      return legacy(async () => (await import('@codemirror/legacy-modes/mode/lua')).lua);
    case 'java': case 'kt':
      return legacy(async () => (await import('@codemirror/legacy-modes/mode/clike')).java);
    case 'c': case 'h': case 'cpp': case 'hpp': case 'cc':
      return legacy(async () => (await import('@codemirror/legacy-modes/mode/clike')).cpp);
    case 'md': case 'markdown': case 'mdx':
      return [];
    case 'diff': case 'patch':
      return legacy(async () => (await import('@codemirror/legacy-modes/mode/diff')).diff);
  }
  if (name === 'dockerfile' || name.startsWith('dockerfile.')) {
    return legacy(async () => (await import('@codemirror/legacy-modes/mode/dockerfile')).dockerFile);
  }
  if (name === 'makefile') {
    return legacy(async () => (await import('@codemirror/legacy-modes/mode/shell')).shell);
  }
  return [];
}

/** Top-level folder that held the removed chat's undo snapshots (internal/devfs.SnapshotDir). */
export const SNAPSHOT_DIR = '.at-snapshots';

/** Dotfiles and dot-folders (.env, .github, .git, …). */
export function isHiddenName(name: string): boolean {
  return name.startsWith('.');
}

/** An inline input in the file tree: a new entry in `folder`, or a rename of `path`. */
export type TreeDraft = { mode: 'create'; folder: string; type: 'file' | 'dir' } | { mode: 'rename'; path: string };

/**
 * What the tree shows of one listing: hidden entries only on request, and
 * an optional name filter (case-insensitive substring). Folders always stay
 * visible while filtering so a match deeper down can still be reached.
 */
export function visibleEntries<T extends { name: string; type: string }>(entries: T[], showHidden: boolean, filter = ''): T[] {
  const q = filter.trim().toLowerCase();
  return entries.filter(e => (showHidden || !isHiddenName(e.name)) && (!q || e.type === 'dir' || e.name.toLowerCase().includes(q)));
}

/** "1.2 KB" style sizes for the tree's details. */
export function formatSize(bytes: number): string {
  if (!Number.isFinite(bytes) || bytes < 0) return '';
  if (bytes < 1024) return `${bytes} B`;
  const units = ['KB', 'MB', 'GB', 'TB'];
  let value = bytes / 1024;
  let unit = 0;
  while (value >= 1024 && unit < units.length - 1) { value /= 1024; unit++; }
  return `${value < 10 ? value.toFixed(1) : Math.round(value)} ${units[unit]}`;
}

/**
 * A free name next to `path` for a pasted or duplicated entry: "a.go" →
 * "a copy.go", then "a copy 2.go"; folders and dotfiles keep their whole name
 * as the stem.
 */
export function copyName(name: string, taken: Set<string>, isDir = false): string {
  const dot = isDir ? -1 : name.lastIndexOf('.');
  const stem = dot > 0 ? name.slice(0, dot) : name;
  const ext = dot > 0 ? name.slice(dot) : '';
  if (!taken.has(name)) return name;
  for (let i = 1; ; i++) {
    const candidate = `${stem} copy${i === 1 ? '' : ` ${i}`}${ext}`;
    if (!taken.has(candidate)) return candidate;
  }
}

/** Icon family the tree draws for a file; the component maps it to an icon and colour. */
export type FileKind = 'code' | 'json' | 'markdown' | 'image' | 'archive' | 'config' | 'secret' | 'lock' | 'shell' | 'style' | 'data' | 'media' | 'video' | 'pdf' | 'text' | 'git' | 'file';

const KIND_BY_EXT: Record<string, FileKind> = {
  ts: 'code', tsx: 'code', js: 'code', jsx: 'code', mjs: 'code', cjs: 'code', mts: 'code', cts: 'code',
  go: 'code', rs: 'code', py: 'code', rb: 'code', java: 'code', kt: 'code', c: 'code', h: 'code', cpp: 'code', hpp: 'code', cc: 'code',
  cs: 'code', swift: 'code', php: 'code', lua: 'code', svelte: 'code', vue: 'code', html: 'code', htm: 'code', sql: 'code', zig: 'code', ex: 'code', exs: 'code',
  json: 'json', jsonc: 'json', json5: 'json',
  md: 'markdown', markdown: 'markdown', mdx: 'markdown',
  png: 'image', jpg: 'image', jpeg: 'image', gif: 'image', webp: 'image', svg: 'image', ico: 'image', bmp: 'image', avif: 'image',
  zip: 'archive', gz: 'archive', tgz: 'archive', tar: 'archive', xz: 'archive', bz2: 'archive', '7z': 'archive', rar: 'archive', zst: 'archive',
  yml: 'config', yaml: 'config', toml: 'config', ini: 'config', conf: 'config', cfg: 'config', xml: 'config', properties: 'config',
  pem: 'secret', key: 'secret', crt: 'secret', cer: 'secret', p12: 'secret', pfx: 'secret',
  lock: 'lock',
  sh: 'shell', bash: 'shell', zsh: 'shell', fish: 'shell', ps1: 'shell', bat: 'shell', cmd: 'shell',
  css: 'style', scss: 'style', sass: 'style', less: 'style',
  csv: 'data', tsv: 'data', xlsx: 'data', xls: 'data', parquet: 'data', db: 'data', sqlite: 'data',
  mp3: 'media', wav: 'media', ogg: 'media', flac: 'media', m4a: 'media', aac: 'media', opus: 'media',
  mp4: 'video', mov: 'video', webm: 'video', mkv: 'video', m4v: 'video', ogv: 'video',
  pdf: 'pdf',
  txt: 'text', log: 'text', rst: 'text',
};

export function fileKind(name: string): FileKind {
  const lower = name.toLowerCase();
  if (lower === '.env' || lower.startsWith('.env.') || lower === 'id_rsa' || lower === 'id_ed25519') return 'secret';
  if (lower === '.gitignore' || lower === '.gitattributes' || lower === '.gitmodules') return 'git';
  if (lower === 'dockerfile' || lower.startsWith('dockerfile.') || lower === 'makefile' || lower.startsWith('.') ) return 'config';
  if (lower.endsWith('.lock') || lower === 'go.sum' || lower === 'package-lock.json' || lower === 'pnpm-lock.yaml') return 'lock';
  return KIND_BY_EXT[extensionOf(name)] ?? 'file';
}

/**
 * Whether a folder should stay visible while the tree is filtered: its own
 * name matches, or something already loaded below it does. Unloaded folders
 * cannot be searched without listing them, so only loaded ones count; the
 * Search tab covers contents across the whole project.
 */
export function subtreeMatches(listings: Record<string, { name: string; path: string; type: string }[] | undefined>, folder: string, query: string, showHidden: boolean, depth = 0): boolean {
  const q = query.trim().toLowerCase();
  if (!q) return true;
  if (baseName(folder).toLowerCase().includes(q)) return true;
  if (depth > 32) return false;
  for (const e of listings[folder] ?? []) {
    if (!showHidden && isHiddenName(e.name)) continue;
    if (e.name.toLowerCase().includes(q)) return true;
    if (e.type === 'dir' && subtreeMatches(listings, e.path, q, showHidden, depth + 1)) return true;
  }
  return false;
}

/**
 * The rows the tree currently shows, in display order: what arrow keys walk.
 * Mirrors FileTree's rendering (hidden entries, filter, expanded folders).
 */
export function flattenTree<T extends { name: string; path: string; type: string }>(listings: Record<string, T[] | undefined>, expanded: Record<string, boolean>, folder: string, showHidden: boolean, filter = '', depth = 0): T[] {
  const out: T[] = [];
  if (depth > 64) return out;
  for (const e of visibleEntries(listings[folder] ?? [], showHidden, filter)) {
    if (e.type === 'dir' && filter.trim() && !subtreeMatches(listings, e.path, filter, showHidden)) continue;
    out.push(e);
    if (e.type === 'dir' && (expanded[e.path] || (filter.trim() && listings[e.path]))) {
      out.push(...flattenTree(listings, expanded, e.path, showHidden, filter, depth + 1));
    }
  }
  return out;
}

/** Chats with the Developer Space tools on and this project selected. */
export function chatProjectLink(project: string): string {
  const query = new URLSearchParams({ developer: '1' });
  if (project) query.set('project', project);
  return `#/chats?${query}`;
}

/** The Developer Spaces editor opened at a project file, from Chats. */
export function developerFileLink(project: string, file: string, space = ''): string {
  const query = new URLSearchParams();
  if (space) query.set('space', space);
  query.set('project', project);
  query.set('file', joinPath(project, file));
  return `#/developer-spaces?${query}`;
}
