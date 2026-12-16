import { safeRelativePath, type UploadItem } from './developer-space';

/** Bounds a single drop so a mistaken drag of a huge tree cannot run away. */
export const MAX_UPLOAD_FILES = 5000;

interface FsEntry { isFile: boolean; isDirectory: boolean; name: string; fullPath: string }
interface FsFileEntry extends FsEntry { file(ok: (f: File) => void, fail: (e: unknown) => void): void }
interface FsDirEntry extends FsEntry { createReader(): { readEntries(ok: (e: FsEntry[]) => void, fail: (e: unknown) => void): void } }

function readAll(dir: FsDirEntry): Promise<FsEntry[]> {
  const reader = dir.createReader();
  const out: FsEntry[] = [];
  // readEntries returns batches (100 in Chrome) until an empty one.
  return new Promise((resolve, reject) => {
    const next = () => reader.readEntries(batch => {
      if (!batch.length) { resolve(out); return; }
      out.push(...batch);
      next();
    }, reject);
    next();
  });
}

/**
 * Files of a drop, including everything inside dropped folders, with their
 * path relative to the drop. Plain file drops (and browsers without the
 * entries API) keep just the file name.
 */
export async function droppedItems(transfer: DataTransfer): Promise<{ items: UploadItem[]; truncated: boolean }> {
  const entries = [...transfer.items]
    .map(item => (item.kind === 'file' && 'webkitGetAsEntry' in item ? (item.webkitGetAsEntry() as FsEntry | null) : null));
  if (!entries.some(e => e?.isDirectory)) {
    return { items: [...transfer.files].map(file => ({ file, relativePath: file.name })), truncated: false };
  }
  const items: UploadItem[] = [];
  let truncated = false;
  const walk = async (entry: FsEntry, prefix: string) => {
    if (items.length >= MAX_UPLOAD_FILES) { truncated = true; return; }
    const path = prefix ? `${prefix}/${entry.name}` : entry.name;
    if (!safeRelativePath(path)) return;
    if (entry.isFile) {
      const file = await new Promise<File>((ok, fail) => (entry as FsFileEntry).file(ok, fail));
      items.push({ file, relativePath: path });
    } else if (entry.isDirectory) {
      for (const child of await readAll(entry as FsDirEntry)) await walk(child, path);
    }
  };
  for (const entry of entries) if (entry) await walk(entry, '');
  return { items, truncated };
}

/** Files picked with <input webkitdirectory>: each carries its folder path. */
export function pickedItems(files: FileList | File[]): UploadItem[] {
  return [...files]
    .map(file => ({ file, relativePath: (file as File & { webkitRelativePath?: string }).webkitRelativePath || file.name }))
    .filter(item => safeRelativePath(item.relativePath));
}
