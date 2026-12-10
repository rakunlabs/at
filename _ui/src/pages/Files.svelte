<script lang="ts">
  import { authFetch as fetch } from '@/lib/api/transport';
  import { onMount, untrack } from 'svelte';
  import { router } from 'svelte-spa-router';
  import { updateRouteQuery } from '@/lib/helper/route-query';
  import { storeNavbar } from '@/lib/store/store.svelte';
  import { addToast } from '@/lib/store/toast.svelte';
  import {
    Folder, File, ArrowLeft, RefreshCw, Trash2, Play, Image, FileText, Upload,
    FileCode, FileAudio, Download, X, ChevronRight, Home, Search, Loader2, FolderPlus, Share2,
  } from 'lucide-svelte';
  import { browseFiles, browseStorageFiles, createStorageFolder, deleteStorageFile, fileServeUrl, storageFileServeUrl, uploadStorageFile, type FileEntry } from '@/lib/api/files';
  import { FEATURE_MEMORY, FEATURE_PLAYGROUND } from '@/lib/api/features';
  import { isFeatureEnabled } from '@/lib/store/features.svelte';
  import MediaLibrary from '@/lib/components/MediaLibrary.svelte';
  import MemoryLibrary from '@/lib/components/MemoryLibrary.svelte';
  import FileShareDialog from '@/lib/components/FileShareDialog.svelte';

  storeNavbar.title = 'Files';

  // Chat media lives in the same storage backend under a different key layout,
  // so it is listed from its catalog rather than browsed as a folder.
  const mediaAvailable = $derived(isFeatureEnabled(FEATURE_PLAYGROUND));
  // Agent memory notes live in the asset library, outside the Files tree.
  const memoryAvailable = $derived(isFeatureEnabled(FEATURE_MEMORY));
  const view = $derived.by(() => {
    const requested = new URLSearchParams(router.querystring).get('view');
    if (requested === 'assets') return 'assets';
    if (requested === 'media' && mediaAvailable) return 'media';
    if (requested === 'memory' && memoryAvailable) return 'memory';
    return 'files';
  });
  const tabClass = (active: boolean) => [
    'inline-flex h-8 items-center px-3 text-xs border-b-2 focus-visible:outline-2 focus-visible:outline-accent',
    active ? 'border-accent text-dark-text' : 'border-transparent text-dark-text-secondary hover:text-dark-text',
  ];

  // All paths are relative to the selected workspace's rooted file API.
  let currentPath = $state('');
  let parentPath = $state('');
  // Relative path within the selected workspace.
  let pathInput = $state('');
  let entries = $state<FileEntry[]>([]);
  let loading = $state(false);
  let deleteConfirm = $state<string | null>(null);
  let deleting = $state(false);
  let browseError = $state('');
  let browseVersion = 0;
  let uploading = $state(false);
  let uploadInput = $state<HTMLInputElement>();
  interface UploadStatus {
    index: number;
    count: number;
    name: string;
    loaded: number;
    total: number;
    doneBytes: number;
    allBytes: number;
    startedAt: number;
    failed: number;
  }
  let upload = $state<UploadStatus | null>(null);

  function formatBytes(n: number): string {
    if (!Number.isFinite(n) || n <= 0) return '0 B';
    const units = ['B', 'KB', 'MB', 'GB'];
    let i = 0;
    while (n >= 1024 && i < units.length - 1) { n /= 1024; i++; }
    return `${n < 10 && i > 0 ? n.toFixed(1) : Math.round(n)} ${units[i]}`;
  }

  function formatDuration(s: number): string {
    if (!Number.isFinite(s) || s < 0) return '';
    if (s < 60) return `${Math.max(1, Math.round(s))}s`;
    const m = Math.floor(s / 60);
    return m < 60 ? `${m}m ${Math.round(s % 60)}s` : `${Math.floor(m / 60)}h ${m % 60}m`;
  }

  let uploadView = $derived.by(() => {
    if (!upload) return null;
    const sent = upload.doneBytes + upload.loaded;
    const percent = upload.allBytes > 0 ? Math.min(100, Math.round((sent / upload.allBytes) * 100)) : 0;
    const elapsed = (Date.now() - upload.startedAt) / 1000;
    const speed = elapsed > 0.5 ? sent / elapsed : 0;
    const remaining = speed > 0 ? (upload.allBytes - sent) / speed : NaN;
    const processing = upload.total > 0 && upload.loaded >= upload.total;
    return { sent, percent, speed, remaining, processing };
  });
  let dragActive = $state(false);
  let dragDepth = 0;
  let newFolderName = $state<string | null>(null);
  let creatingFolder = $state(false);
  let shareTarget = $state<string | null>(null);
  let previewController: AbortController | null = null;
  const controlClass = 'inline-flex h-7 shrink-0 items-center justify-center gap-1.5 border border-dark-border px-2 text-xs text-dark-text-secondary hover:bg-dark-elevated focus-visible:outline-2 focus-visible:outline-offset-2 focus-visible:outline-accent disabled:opacity-40 disabled:cursor-not-allowed';
  const iconClass = 'inline-flex size-7 shrink-0 items-center justify-center text-dark-text-secondary hover:bg-dark-elevated hover:text-dark-text focus-visible:outline-2 focus-visible:outline-accent disabled:opacity-40';
  const inputClass = 'h-7 w-full min-w-0 border border-dark-border bg-dark-surface px-2 text-base sm:text-xs text-dark-text placeholder:text-dark-text-faint focus:outline-none focus:ring-1 focus:ring-accent';

  // Search & Sort & Hidden
  let searchQuery = $state('');
  let sortField = $state<'name' | 'size' | 'mod_time'>('name');
  let sortDesc = $state(false);
  let showHidden = $state(false);

  let filteredEntries = $derived.by(() => {
    let result = entries;

    // Filter hidden files
    if (!showHidden) {
      result = result.filter(e => !e.name.startsWith('.'));
    }

    // Filter by search
    if (searchQuery) {
      const q = searchQuery.toLowerCase();
      result = result.filter(e => e.name.toLowerCase().includes(q));
    }

    // Sort
    result = [...result].sort((a, b) => {
      // Directories always first
      if (a.is_dir !== b.is_dir) return a.is_dir ? -1 : 1;

      let cmp = 0;
      if (sortField === 'name') {
        cmp = a.name.localeCompare(b.name);
      } else if (sortField === 'size') {
        cmp = a.size - b.size;
      } else if (sortField === 'mod_time') {
        cmp = a.mod_time.localeCompare(b.mod_time);
      }
      return sortDesc ? -cmp : cmp;
    });

    return result;
  });

  function toggleSort(field: 'name' | 'size' | 'mod_time') {
    if (sortField === field) {
      sortDesc = !sortDesc;
    } else {
      sortField = field;
      sortDesc = false;
    }
  }

  function sortIndicator(field: string): string {
    if (sortField !== field) return '';
    return sortDesc ? ' ↓' : ' ↑';
  }

  // Preview state
  let previewFile = $state<FileEntry | null>(null);
  let previewType = $state<string | null>(null);
  let previewText = $state('');
  let previewLoading = $state(false);
  let previewError = $state('');
  let previewTruncated = $state(false);

  const localAssets = $derived(view === 'assets');
  const rootPath = $derived(localAssets ? 'assets' : '.');
  const routePath = $derived(new URLSearchParams(router.querystring).get('path') || rootPath);
  const serveUrl = $derived(localAssets ? fileServeUrl : storageFileServeUrl);

  $effect(() => {
    const path = routePath;
    const source = view;
    untrack(() => {
      if (source === 'files' || source === 'assets') {
        void browse(path, true);
      } else {
        ++browseVersion;
        closePreview();
      }
    });
  });

  async function browse(path: string, fromURL = false) {
    path = path || rootPath;
    if (!fromURL && path !== routePath) {
      updateRouteQuery({ path: path === rootPath ? null : path });
      return;
    }
    const request = ++browseVersion;
    loading = true;
    browseError = '';
    currentPath = path;
    pathInput = path;
    parentPath = path.split('/').slice(0, -1).join('/') || '.';
    entries = [];
    deleteConfirm = null;
    closePreview();
    try {
      if (localAssets && path !== 'assets' && !path.startsWith('assets/')) {
        browseError = 'Enter a workspace path starting with assets/.';
        return;
      }
      const result = await (localAssets ? browseFiles(path) : browseStorageFiles(path));
      if (request !== browseVersion) return;
      currentPath = result.path;
      parentPath = result.parent || '.';
      pathInput = result.path;
      entries = result.entries || [];
    } catch (e: any) {
      if (request === browseVersion) browseError = e?.response?.data?.message || (typeof e?.response?.data === 'string' ? e.response.data : 'Could not open this directory. Check your path and workspace access.');
    } finally {
      if (request === browseVersion) loading = false;
    }
  }

  function goToPathInput(e: KeyboardEvent) {
    if (e.key === 'Enter') {
      browse(pathInput.trim() || '.');
    }
  }

  async function handleDelete(path: string) {
    if (localAssets || deleting) return;
    deleting = true;
    try {
      await deleteStorageFile(path);
      addToast('Deleted', 'info');
      deleteConfirm = null;
      if (previewFile?.path === path) closePreview();
      if (view === 'files') await browse(currentPath);
    } catch (e: any) {
      addToast(e?.response?.data?.message || (typeof e?.response?.data === 'string' ? e.response.data : 'Delete failed'), 'alert');
    } finally { deleting = false; }
  }

  async function handleUpload(files: FileList | globalThis.File[] | null) {
    const list = files ? Array.from(files) : [];
    if (localAssets || list.length === 0 || uploading) return;
    uploading = true;
    const dir = currentPath === '.' ? undefined : currentPath;
    const failed: string[] = [];
    upload = {
      index: 0, count: list.length, name: list[0].name, loaded: 0, total: list[0].size,
      doneBytes: 0, allBytes: list.reduce((sum, f) => sum + f.size, 0), startedAt: Date.now(), failed: 0,
    };
    try {
      for (const [i, file] of list.entries()) {
        upload = { ...upload!, index: i, name: file.name, loaded: 0, total: file.size };
        try {
          await uploadStorageFile(file, dir, undefined, (loaded, total) => {
            if (upload) upload = { ...upload, loaded, total };
          });
        } catch (e: any) {
          if (upload) upload = { ...upload, failed: upload.failed + 1 };
          failed.push(`${file.name}: ${e?.response?.data?.message || (typeof e?.response?.data === 'string' ? e.response.data.trim() : 'upload failed')}`);
        }
        if (upload) upload = { ...upload, doneBytes: upload.doneBytes + file.size, loaded: 0 };
      }
      const uploaded = list.length - failed.length;
      if (uploaded > 0) addToast(uploaded === 1 && list.length === 1 ? `Uploaded ${list[0].name}` : `Uploaded ${uploaded} of ${list.length} files`, 'info');
      if (failed.length > 0) addToast(failed.join('\n'), 'alert');
      if (view === 'files') await browse(currentPath);
    } finally {
      uploading = false;
      upload = null;
      if (uploadInput) uploadInput.value = '';
    }
  }

  function hasFiles(e: DragEvent): boolean {
    return !!e.dataTransfer && Array.from(e.dataTransfer.types).includes('Files');
  }

  function onDragEnter(e: DragEvent) {
    if (localAssets || !hasFiles(e)) return;
    e.preventDefault();
    dragDepth++;
    dragActive = true;
  }

  function onDragOver(e: DragEvent) {
    if (localAssets || !hasFiles(e)) return;
    e.preventDefault();
    if (e.dataTransfer) e.dataTransfer.dropEffect = 'copy';
  }

  function onDragLeave() {
    dragDepth = Math.max(0, dragDepth - 1);
    if (dragDepth === 0) dragActive = false;
  }

  function onDrop(e: DragEvent) {
    if (localAssets || !hasFiles(e)) return;
    e.preventDefault();
    dragDepth = 0;
    dragActive = false;
    // Dropped folders arrive as zero-byte entries the browser cannot read.
    const files = Array.from(e.dataTransfer?.files ?? []).filter((file) => file.size > 0 || file.type !== '');
    if (files.length === 0) {
      addToast('Folders cannot be dropped; drop the files inside them', 'alert');
      return;
    }
    void handleUpload(files);
  }

  async function submitNewFolder() {
    const name = (newFolderName ?? '').trim();
    if (!name || creatingFolder) return;
    if (name.includes('/') || name === '.' || name === '..') {
      addToast('Folder names cannot contain / or be . or ..', 'alert');
      return;
    }
    creatingFolder = true;
    try {
      const target = currentPath === '.' || !currentPath ? name : `${currentPath}/${name}`;
      await createStorageFolder(target);
      newFolderName = null;
      await browse(target);
    } catch (e: any) {
      addToast(e?.response?.data?.message || (typeof e?.response?.data === 'string' ? e.response.data : 'Could not create the folder'), 'alert');
    } finally {
      creatingFolder = false;
    }
  }

  function getFileType(name: string): string {
    const ext = name.split('.').pop()?.toLowerCase() || '';
    if (['mp4', 'mov', 'webm', 'avi'].includes(ext)) return 'video';
    if (['png', 'jpg', 'jpeg', 'gif', 'webp', 'svg', 'bmp'].includes(ext)) return 'image';
    if (['mp3', 'wav', 'ogg', 'aac', 'm4a', 'flac'].includes(ext)) return 'audio';
    if (['txt', 'log', 'json', 'py', 'sh', 'js', 'ts', 'md', 'csv', 'xml', 'yaml', 'yml', 'toml', 'env', 'cfg'].includes(ext)) return 'text';
    return 'other';
  }

  function getFileIcon(entry: FileEntry) {
    if (entry.is_dir) return Folder;
    const type = getFileType(entry.name);
    if (type === 'video') return Play;
    if (type === 'image') return Image;
    if (type === 'audio') return FileAudio;
    if (type === 'text') return FileCode;
    return File;
  }

  function formatSize(bytes: number): string {
    if (bytes === 0) return '-';
    if (bytes < 1024) return `${bytes} B`;
    if (bytes < 1024 * 1024) return `${(bytes / 1024).toFixed(1)} KB`;
    if (bytes < 1024 * 1024 * 1024) return `${(bytes / (1024 * 1024)).toFixed(1)} MB`;
    return `${(bytes / (1024 * 1024 * 1024)).toFixed(1)} GB`;
  }

  async function openPreview(entry: FileEntry) {
    if (entry.is_dir) {
      browse(entry.path);
      return;
    }

    closePreview();
    previewFile = entry;
    previewType = getFileType(entry.name);
    if (previewType === 'text') {
      const controller = new AbortController();
      previewController = controller;
      previewLoading = true;
      try {
        const res = await fetch(serveUrl(entry.path, entry.mod_time), { headers: { Range: 'bytes=0-1048575' }, signal: controller.signal });
        if (!res.ok) throw new Error((await res.text()).slice(0, 300) || 'File unavailable');
        const text = await res.text();
        if (controller.signal.aborted) return;
        previewText = text;
        previewTruncated = entry.size > 1048576;
      } catch (e) {
        if (!controller.signal.aborted) previewError = e instanceof Error ? e.message : 'Could not load this file.';
      } finally { if (!controller.signal.aborted) previewLoading = false; }
    }
  }

  function closePreview() {
    previewController?.abort();
    previewController = null;
    previewFile = null;
    previewType = null;
    previewText = '';
    previewLoading = false;
    previewError = '';
    previewTruncated = false;
  }

  // Breadcrumb parts
  let breadcrumbs = $derived.by(() => {
    const parts = (currentPath || '').split('/').filter(part => part && part !== '.');
    const crumbs = [{ name: localAssets ? 'Studio assets' : 'Workspace', path: rootPath }];
    let acc = localAssets ? rootPath : '';
    for (const part of localAssets ? parts.slice(1) : parts) {
      acc = acc ? acc + '/' + part : part;
      crumbs.push({ name: part, path: acc });
    }
    return crumbs;
  });

  // URL changes drive loading; invalidate pending work when leaving the page.
  onMount(() => {
    return () => { ++browseVersion; previewController?.abort(); };
  });
</script>

<svelte:head><title>AT | Files</title></svelte:head>
<div class="flex h-full min-h-0 min-w-0 flex-col bg-dark-base text-dark-text">
   <div role="tablist" aria-label="File sources" class="flex shrink-0 flex-wrap items-end gap-1 border-b border-dark-border px-2">
     <button role="tab" aria-selected={view === 'files'} class={tabClass(view === 'files')} onclick={() => { if (view !== 'files') updateRouteQuery({ view: null, path: null }); }}>Files</button>
     <button role="tab" aria-selected={localAssets} class={tabClass(localAssets)} onclick={() => { if (!localAssets) updateRouteQuery({ view: 'assets', path: null }); }}>Studio assets</button>
    {#if mediaAvailable}<button role="tab" aria-selected={view === 'media'} class={tabClass(view === 'media')} onclick={() => updateRouteQuery({ view: 'media', path: null })}>Chat media</button>{/if}
    {#if memoryAvailable}<button role="tab" aria-selected={view === 'memory'} class={tabClass(view === 'memory')} onclick={() => updateRouteQuery({ view: 'memory', path: null })}>Memory</button>{/if}
  </div>
{#if view === 'media'}
  <div class="flex-1 min-h-0"><MediaLibrary /></div>
{:else if view === 'memory'}
  <div class="flex-1 min-h-0"><MemoryLibrary /></div>
{:else}
<div class="flex flex-1 min-h-0 min-w-0 bg-dark-base text-dark-text">
  <!-- Main content -->
  <div
    class={[previewFile ? 'hidden xl:flex' : 'flex', 'relative flex-1 flex-col min-h-0 min-w-0']}
    role="region"
    aria-label="Files"
    ondragenter={onDragEnter}
    ondragover={onDragOver}
    ondragleave={onDragLeave}
    ondrop={onDrop}
  >
    {#if dragActive}
      <div class="pointer-events-none absolute inset-0 z-20 flex items-center justify-center border-2 border-dashed border-accent bg-dark-base/80 text-sm text-dark-text">
        Drop files to upload to {currentPath === '.' ? 'the workspace root' : currentPath}
      </div>
    {/if}
    <!-- Header -->
    <header class="flex flex-col gap-1.5 px-3 py-2 border-b border-dark-border bg-dark-surface shrink-0">
      <div class="flex items-center gap-2 min-w-0">
        <button
          onclick={() => browse(parentPath)}
          disabled={loading || currentPath === rootPath || !parentPath || parentPath === currentPath}
          class={iconClass}
          title="Go up"
          aria-label="Go to parent directory"
        >
          <ArrowLeft size={14} />
        </button>

        <!-- Breadcrumbs -->
        <nav aria-label="File path" class="flex items-center gap-1 text-xs min-w-0 overflow-x-auto">
          {#each breadcrumbs as crumb, i}
            {#if i > 0}
              <ChevronRight size={10} class="text-dark-text-faint shrink-0" />
            {/if}
            <button
              onclick={() => browse(crumb.path)}
              class={[
                'shrink-0 min-h-7 truncate max-w-40 px-1 focus-visible:outline-2 focus-visible:outline-accent ',
                i === breadcrumbs.length - 1
                  ? 'text-dark-text font-medium'
                  : 'text-dark-text-secondary hover:text-dark-text'
              ]}
              aria-current={i === breadcrumbs.length - 1 ? 'location' : undefined}
              aria-label={i === 0 ? `${crumb.name} root` : crumb.name}
              title={crumb.path}
            >
              {#if i === 0}
                  <Home size={14} />
              {:else}
                {crumb.name}
              {/if}
            </button>
          {/each}
        </nav>
        <button onclick={() => browse(currentPath)} disabled={loading} class={`${iconClass} ml-auto`} title="Refresh" aria-label="Refresh directory"><RefreshCw size={16} /></button>
      </div>

      <div class="flex flex-wrap items-center gap-1.5 min-w-0">
        <!-- Paths are rooted in the selected workspace and checked by the server. -->
        <input
          type="text"
          bind:value={pathInput}
          onkeydown={goToPathInput}
          placeholder={localAssets ? 'Asset path (e.g. assets/series)' : 'Workspace storage path'}
          aria-label="Workspace directory path"
          class={`${inputClass} basis-full lg:basis-64 lg:flex-1 font-mono`}
        />
        <!-- Search -->
        <div class="relative min-w-0 flex-1 basis-40">
          <Search size={13} class="absolute left-2 top-1/2 -translate-y-1/2 text-dark-text-secondary" />
          <input
            type="text"
            bind:value={searchQuery}
            placeholder="Filter files…"
            aria-label="Filter files"
            class={`${inputClass} pl-7`}
          />
        </div>
        <button
          onclick={() => browse(rootPath)}
          class={controlClass}
        >{localAssets ? 'Assets root' : 'Workspace root'}</button>
        {#if !localAssets}
          <input bind:this={uploadInput} type="file" multiple class="hidden" onchange={(e) => void handleUpload(e.currentTarget.files)} />
          <button type="button" onclick={() => uploadInput?.click()} disabled={uploading} class={controlClass} title="Upload files (or drop them on the list)">
            {#if uploading}<Loader2 size={13} class="animate-spin motion-reduce:animate-none" />{:else}<Upload size={13} />{/if}
            {uploading ? `Uploading${uploadView ? ` ${uploadView.percent}%` : ''}…` : 'Upload'}
          </button>
          <button type="button" onclick={() => { newFolderName = ''; }} disabled={newFolderName !== null} class={controlClass}>
            <FolderPlus size={13} />New folder
          </button>
        {/if}
        <!-- Hidden files toggle -->
        <button
          onclick={() => { showHidden = !showHidden; }}
          class={`${controlClass} ${showHidden ? 'bg-gray-100 !text-gray-950' : ''}`}
          title={showHidden ? 'Hide dotfiles' : 'Show dotfiles'}
          aria-pressed={showHidden}
        >.hidden</button>
      </div>
      {#if upload && uploadView}
        <div class="border border-dark-border px-3 py-2 text-xs" role="status" aria-live="polite">
          <div class="flex flex-wrap items-center gap-x-3 gap-y-1">
            <span class="min-w-0 flex-1 truncate text-dark-text" title={upload.name}>
              {upload.count > 1 ? `File ${upload.index + 1} of ${upload.count}: ` : ''}<span class="font-mono">{upload.name}</span>
            </span>
            <span class="text-dark-text-secondary tabular-nums">
              {formatBytes(uploadView.sent)} / {formatBytes(upload.allBytes)} · {uploadView.percent}%
            </span>
          </div>
          <div class="mt-1.5 h-1.5 w-full bg-dark-elevated" aria-hidden="true">
            <div class="h-full bg-accent" style={`width: ${uploadView.percent}%`}></div>
          </div>
          <div class="mt-1 flex flex-wrap gap-x-3 text-dark-text-muted tabular-nums">
            {#if uploadView.processing}
              <span>Sent, waiting for the server to save the file…</span>
            {:else if uploadView.speed > 0}
              <span>{formatBytes(uploadView.speed)}/s</span>
              {#if Number.isFinite(uploadView.remaining)}<span>about {formatDuration(uploadView.remaining)} left</span>{/if}
            {:else}
              <span>Starting…</span>
            {/if}
            {#if upload.failed > 0}<span class="text-oc-red">{upload.failed} failed</span>{/if}
          </div>
        </div>
      {/if}
      {#if newFolderName !== null}
        <form class="flex items-center gap-1.5" onsubmit={(e) => { e.preventDefault(); void submitNewFolder(); }}>
          <!-- svelte-ignore a11y_autofocus -->
          <input
            bind:value={newFolderName}
            autofocus
            placeholder="Folder name"
            aria-label="New folder name"
            class={`${inputClass} max-w-64`}
            onkeydown={(e) => { if (e.key === 'Escape') newFolderName = null; }}
          />
          <button type="submit" class={controlClass} disabled={creatingFolder || !newFolderName?.trim()}>{creatingFolder ? 'Creating…' : 'Create'}</button>
          <button type="button" class={controlClass} onclick={() => { newFolderName = null; }}>Cancel</button>
        </form>
      {/if}
    </header>
    {#if browseError}<div role="alert" class="m-3 border border-red-900 p-3 text-sm text-red-300">{browseError}</div>{/if}

    <!-- File list -->
    <div class="flex-1 min-h-0 overflow-y-auto bg-dark-surface" aria-busy={loading}>
      {#if loading}
        <div role="status" class="flex items-center justify-center gap-2 py-12 text-sm text-dark-text-secondary"><Loader2 size={16} class="animate-spin motion-reduce:animate-none" />Loading files…</div>
      {:else if !browseError && filteredEntries.length === 0}
        <div class="text-center py-12 text-sm text-dark-text-secondary">
          {entries.length > 0 ? 'No matches' : 'Empty directory'}
          {#if !localAssets && entries.length === 0}<p class="mt-2 text-xs">Drop files here or use Upload.</p>{/if}
          {#if !localAssets && entries.length === 0 && currentPath === '.'}
            <p class="mt-2 text-xs">Looking for generated videos or images? <button class="text-accent hover:underline" onclick={() => updateRouteQuery({ view: 'assets', path: null })}>Open Studio assets</button></p>
          {/if}
          {#if entries.length === 0 && mediaAvailable && (currentPath === '.' || currentPath === '')}
            <p class="mt-2 text-xs">Images and files from Chats are not stored here. <button class="text-accent hover:underline" onclick={() => updateRouteQuery({ view: 'media', path: null })}>Open Chat media</button></p>
          {/if}
        </div>
      {:else if !browseError}
        <table class="w-full table-fixed text-xs">
          <thead>
            <tr class="border-b border-dark-border bg-dark-base text-xs text-dark-text-secondary">
              <th class="text-left px-3 py-1.5 font-medium">
                <button onclick={() => toggleSort('name')} class="hover:text-dark-text-secondary">Name{sortIndicator('name')}</button>
              </th>
              <th class="hidden md:table-cell text-right px-3 py-1.5 font-medium w-24">
                <button onclick={() => toggleSort('size')} class="hover:text-dark-text-secondary">Size{sortIndicator('size')}</button>
              </th>
              <th class="hidden 2xl:table-cell text-right px-3 py-1.5 font-medium w-40">
                <button onclick={() => toggleSort('mod_time')} class="hover:text-dark-text-secondary">Modified{sortIndicator('mod_time')}</button>
              </th>
              <th class="text-right px-2 py-1.5 font-medium w-20"><span class="sr-only">Actions</span></th>
            </tr>
          </thead>
          <tbody class="divide-y divide-dark-border">
            {#each filteredEntries as entry}
              {@const FileIcon = getFileIcon(entry)}
              <tr class={[
                'group',
                previewFile?.path === entry.path
                  ? 'bg-dark-elevated'
                  : 'hover:bg-dark-elevated'
              ]}>
                <td class="px-3 py-0.5">
                  <button
                    onclick={() => openPreview(entry)}
                    class="flex min-h-7 min-w-0 items-center gap-2 text-left w-full focus-visible:outline-2 focus-visible:outline-accent"
                    title={entry.name}
                  >
                    <span class="inline-flex size-4 shrink-0 items-center justify-center text-dark-text-secondary">
                      <FileIcon size={14} />
                    </span>
                    <span class="min-w-0"><span class="block truncate text-dark-text">{entry.name}</span><span class="block text-xs text-dark-text-secondary md:hidden">{entry.is_dir ? 'Folder' : formatSize(entry.size)}</span></span>
                  </button>
                </td>
                <td class="hidden md:table-cell px-3 py-0.5 text-right text-xs text-dark-text-secondary tabular-nums">
                  {entry.is_dir ? '-' : formatSize(entry.size)}
                </td>
                <td class="hidden 2xl:table-cell px-3 py-0.5 text-right text-xs text-dark-text-secondary tabular-nums">
                  {entry.mod_time}
                </td>
                <td class="px-2 py-0.5 text-right">
                  <div class="flex items-center justify-end">
                    {#if !entry.is_dir}
                      <a
                        href={serveUrl(entry.path, entry.mod_time)}
                        download={entry.name}
                        class={iconClass}
                        title={`Download ${entry.name}`}
                        aria-label={`Download ${entry.name}`}
                      >
                        <Download size={14} />
                      </a>
                    {/if}
                    {#if !localAssets && !entry.is_dir}
                      <button
                        onclick={() => (shareTarget = entry.path)}
                        class={iconClass}
                        title={`Share ${entry.name}`}
                        aria-label={`Create share link for ${entry.name}`}
                      >
                        <Share2 size={14} />
                      </button>
                    {/if}
                    {#if !localAssets}
                      <button
                        onclick={() => (deleteConfirm = entry.path)}
                        class={`${iconClass} hover:!text-red-400`}
                        title={`Delete ${entry.name}`}
                        aria-label={`Delete ${entry.name}`}
                      >
                        <Trash2 size={14} />
                      </button>
                    {/if}
                  </div>
                </td>
              </tr>
            {/each}
          </tbody>
        </table>
      {/if}
    </div>
  </div>

  <!-- Preview panel -->
  {#if previewFile}
    <section aria-label="File preview" class="w-full xl:w-[28rem] min-w-0 min-h-0 xl:border-l border-dark-border bg-dark-surface flex flex-col shrink-0">
      <!-- Preview header -->
      <div class="flex flex-wrap items-center justify-between gap-2 px-3 py-2 border-b border-dark-border shrink-0">
        <div class="min-w-0">
          <h2 class="text-sm font-medium text-dark-text break-all">{previewFile.name}</h2>
          <div class="text-xs text-dark-text-secondary">{formatSize(previewFile.size)} · {previewFile.mod_time}</div>
        </div>
        <div class="flex items-center gap-1 shrink-0">
          <a
            href={serveUrl(previewFile.path, previewFile.mod_time)}
            download={previewFile.name}
            class={iconClass}
            title="Download"
            aria-label="Download previewed file"
          >
            <Download size={14} />
          </a>
          {#if !localAssets}
          <button
            onclick={() => { shareTarget = previewFile?.path ?? null; }}
            class={iconClass}
            title="Share"
            aria-label="Create share link for previewed file"
          >
            <Share2 size={14} />
          </button>
          <button
            onclick={() => { deleteConfirm = previewFile?.path ?? null; }}
            class={`${iconClass} hover:!text-red-600`}
            title="Delete"
            aria-label="Delete previewed file"
          >
            <Trash2 size={14} />
          </button>
          {/if}
          <button
            onclick={closePreview}
            class={controlClass}
            aria-label="Close preview"
          >
            <X size={16} /><span class="xl:hidden">Back to files</span>
          </button>
        </div>
      </div>

      <!-- Preview content -->
      <div class="flex-1 min-h-0 overflow-auto p-3 sm:p-4 bg-dark-base">
        {#if previewLoading}<p role="status" class="flex items-center gap-2 text-sm text-dark-text-secondary"><Loader2 size={16} class="animate-spin motion-reduce:animate-none" />Loading preview…</p>
        {:else if previewError}<p role="alert" class="text-sm text-red-300">{previewError} Download the file to open it on your device.</p>
        {:else if previewType === 'video'}
          <!-- svelte-ignore a11y_media_has_caption -->
          <video
            src={serveUrl(previewFile.path, previewFile.mod_time)}
            controls
            preload="metadata"
            class="w-full max-h-full bg-black"
            onerror={() => { previewError = 'The video could not be played in this browser.'; }}
          ></video>
        {:else if previewType === 'image'}
          <img
            src={serveUrl(previewFile.path, previewFile.mod_time)}
            alt={previewFile.name}
            class="mx-auto max-w-full max-h-full object-contain"
            onerror={() => { previewError = 'The image could not be loaded.'; }}
          />
        {:else if previewType === 'audio'}
          <div class="w-full pt-8">
            <div class="text-center mb-4">
              <FileAudio size={40} class="mx-auto text-dark-text-secondary mb-2" />
              <div class="text-sm text-dark-text-secondary">{previewFile.name}</div>
            </div>
            <!-- svelte-ignore a11y_media_has_caption -->
            <audio
              src={serveUrl(previewFile.path, previewFile.mod_time)}
              controls
              preload="metadata"
              class="w-full"
              onerror={() => { previewError = 'The audio could not be played in this browser.'; }}
            ></audio>
          </div>
        {:else if previewType === 'text'}
          {#if previewTruncated}<p class="mb-3 text-sm text-dark-text-secondary">Showing the first 1 MB. Download the file for the full content.</p>{/if}
          <pre class="w-full text-sm font-mono text-dark-text whitespace-pre-wrap break-all bg-dark-surface p-3 border border-dark-border">{previewText}</pre>
        {:else}
          <div class="space-y-3 py-8 text-center text-sm text-dark-text-secondary"><FileText size={32} class="mx-auto" /><p>No browser preview for this file type.</p><a class={controlClass} href={serveUrl(previewFile.path, previewFile.mod_time)} download={previewFile.name}><Download size={16} />Download file</a></div>
        {/if}
      </div>
    </section>
  {/if}
</div>
{/if}
</div>

{#if deleteConfirm}
  <section class="fixed inset-x-3 bottom-3 z-50 mx-auto max-w-xl border border-dark-border bg-dark-surface p-4 shadow-lg" aria-label="Confirm file deletion" aria-live="polite">
    <p id="file-delete-description" class="mb-3 break-all text-sm text-dark-text">Delete {deleteConfirm}? Only files and empty folders can be deleted.</p>
    <div class="flex flex-wrap justify-end gap-2"><button class={controlClass} disabled={deleting} onclick={() => { deleteConfirm = null; }}>Cancel</button><button class="inline-flex h-10 items-center bg-red-600 px-4 text-sm font-medium text-white hover:bg-red-700 focus-visible:outline-2 focus-visible:outline-offset-2 focus-visible:outline-red-600 disabled:opacity-50" disabled={deleting} onclick={() => { if (deleteConfirm) void handleDelete(deleteConfirm); }}>{deleting ? 'Deleting…' : 'Delete'}</button></div>
  </section>
{/if}

{#if shareTarget}
  <FileShareDialog path={shareTarget} onclose={() => { shareTarget = null; }} />
{/if}
