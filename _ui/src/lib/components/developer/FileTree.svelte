<script lang="ts" module>
  import {
    File, FileArchive, FileBraces, FileCode, FileCog, FileImage, FileKey, FileLock, FileMusic, FileSpreadsheet,
    FileTerminal, FileText, FileType, FileVideoCamera, GitBranch,
  } from 'lucide-svelte';
  import type { FileKind } from '@/lib/helper/developer-space';

  /** Icon and colour per file family; colours are the theme's own tokens. */
  export const fileIcons: Record<FileKind, { icon: typeof File; tone: string }> = {
    code: { icon: FileCode, tone: 'text-accent' },
    json: { icon: FileBraces, tone: 'text-[var(--oc-peach)]' },
    markdown: { icon: FileText, tone: 'text-[var(--oc-violet)]' },
    image: { icon: FileImage, tone: 'text-[var(--oc-green)]' },
    archive: { icon: FileArchive, tone: 'text-dark-text-secondary' },
    config: { icon: FileCog, tone: 'text-dark-text-secondary' },
    secret: { icon: FileKey, tone: 'text-[var(--oc-red)]' },
    lock: { icon: FileLock, tone: 'text-dark-text-faint' },
    shell: { icon: FileTerminal, tone: 'text-[var(--oc-green)]' },
    style: { icon: FileType, tone: 'text-[var(--oc-violet)]' },
    data: { icon: FileSpreadsheet, tone: 'text-[var(--oc-green)]' },
    media: { icon: FileMusic, tone: 'text-[var(--oc-violet)]' },
    video: { icon: FileVideoCamera, tone: 'text-[var(--oc-violet)]' },
    pdf: { icon: FileText, tone: 'text-[var(--oc-red)]' },
    text: { icon: FileText, tone: 'text-dark-text-muted' },
    git: { icon: GitBranch, tone: 'text-[var(--oc-peach)]' },
    file: { icon: File, tone: 'text-dark-text-muted' },
  };

  /** MIME type carrying a dragged tree path, so internal moves are told apart from OS file drops. */
  export const TREE_DRAG_TYPE = 'application/x-at-developer-path';
</script>

<script lang="ts">
  import { ChevronRight, Folder, FolderOpen, Link2, LoaderCircle } from 'lucide-svelte';
  import type { DeveloperFileEntry } from '@/lib/api/developer-spaces';
  import { fileKind, isHiddenName, parentPath, subtreeMatches, visibleEntries, type TreeDraft } from '@/lib/helper/developer-space';
  import FileTree from './FileTree.svelte';

  interface Props {
    /** Loaded directory listings keyed by folder path ("" is the space root). */
    listings: Record<string, DeveloperFileEntry[] | undefined>;
    expanded: Record<string, boolean>;
    loading: Record<string, boolean>;
    folder: string;
    depth?: number;
    /** The file open in the editor. */
    selected: string;
    /** The keyboard cursor / last clicked row. */
    focused: string;
    /** Path cut to the clipboard, shown dimmed until pasted. */
    cut?: string;
    showHidden: boolean;
    filter: string;
    draft: TreeDraft | null;
    /** Paths with unsaved edits, shown with a dot. */
    dirty: Set<string>;
    /** Paths changed in Git, shown tinted. */
    changed: Set<string>;
    ontoggle: (path: string) => void;
    onopen: (entry: DeveloperFileEntry) => void;
    onfocus: (path: string) => void;
    onmenu: (event: MouseEvent, entry: DeveloperFileEntry) => void;
    ondropfiles: (folder: string, transfer: DataTransfer) => void;
    onmove: (from: string, toFolder: string) => void;
    oncommit: (draft: TreeDraft, name: string) => void;
    oncanceldraft: () => void;
  }
  let {
    listings, expanded, loading, folder, depth = 0, selected, focused, cut = '', showHidden, filter, draft, dirty, changed,
    ontoggle, onopen, onfocus, onmenu, ondropfiles, onmove, oncommit, oncanceldraft,
  }: Props = $props();

  const filtering = $derived(!!filter.trim());
  const entries = $derived(
    visibleEntries(listings[folder] ?? [], showHidden, filter)
      .filter(e => e.type !== 'dir' || !filtering || subtreeMatches(listings, e.path, filter, showHidden)),
  );
  const creatingHere = $derived(draft?.mode === 'create' && draft.folder === folder);
  let dropTarget = $state('');

  const indent = (d: number) => d * 12 + 8;

  function drop(event: DragEvent, target: string) {
    event.preventDefault();
    event.stopPropagation();
    dropTarget = '';
    const moved = event.dataTransfer?.getData(TREE_DRAG_TYPE);
    if (moved) {
      if (moved !== target && parentPath(moved) !== target && !target.startsWith(moved + '/')) onmove(moved, target);
      return;
    }
    if (event.dataTransfer?.files.length) ondropfiles(target, event.dataTransfer);
  }

  function dragOver(event: DragEvent, target: string) {
    event.preventDefault();
    event.stopPropagation();
    if (event.dataTransfer) event.dataTransfer.dropEffect = event.dataTransfer.types.includes(TREE_DRAG_TYPE) ? 'move' : 'copy';
    dropTarget = target;
  }

  /** Focuses the input and selects the stem, so typing replaces the name but keeps its extension. */
  function selectStem(node: HTMLInputElement) {
    node.focus();
    const dot = node.value.lastIndexOf('.');
    node.setSelectionRange(0, dot > 0 ? dot : node.value.length);
  }

  function draftKey(event: KeyboardEvent, current: TreeDraft) {
    event.stopPropagation();
    if (event.key === 'Enter') { event.preventDefault(); oncommit(current, (event.currentTarget as HTMLInputElement).value); }
    if (event.key === 'Escape') { event.preventDefault(); oncanceldraft(); }
  }
</script>

{#snippet draftInput(current: TreeDraft, value: string, d: number, type: 'file' | 'dir')}
  {@const kind = fileIcons[fileKind(value || 'x')]}
  <div class="flex items-center gap-1.5 py-[2px] pr-2" style={`padding-left:${indent(d) + 14}px`}>
    {#if type === 'dir'}<Folder size={14} class="shrink-0 text-[var(--oc-peach)]" />{:else}<kind.icon size={14} class={`shrink-0 ${kind.tone}`} />{/if}
    <input
      use:selectStem
      {value}
      aria-label={current.mode === 'rename' ? 'New name' : type === 'dir' ? 'New folder name' : 'New file name'}
      spellcheck="false"
      autocomplete="off"
      class="min-w-0 flex-1 border border-accent bg-dark-base px-1 py-0 font-mono text-[13px] text-dark-text focus:outline-none"
      onkeydown={event => draftKey(event, current)}
      onblur={event => oncommit(current, event.currentTarget.value)}
    />
  </div>
{/snippet}

<ul role={depth === 0 ? 'tree' : 'group'} class="relative min-w-0">
  {#if depth > 0}
    <!-- Indent guide for this level. -->
    <span aria-hidden="true" class="pointer-events-none absolute inset-y-0 w-px bg-dark-border-subtle" style={`left:${indent(depth - 1) + 6}px`}></span>
  {/if}
  {#if creatingHere && draft?.mode === 'create'}
    <li>{@render draftInput(draft, '', depth, draft.type)}</li>
  {/if}
  {#each entries as entry (entry.path)}
    {@const isDir = entry.type === 'dir'}
    {@const open = isDir && (expanded[entry.path] || (filtering && !!listings[entry.path]))}
    {@const kind = fileIcons[fileKind(entry.name)]}
    {@const hidden = isHiddenName(entry.name)}
    <li role="treeitem" aria-expanded={isDir ? open : undefined} aria-selected={focused === entry.path} aria-level={depth + 1}>
      {#if draft?.mode === 'rename' && draft.path === entry.path}
        {@render draftInput(draft, entry.name, depth, isDir ? 'dir' : 'file')}
      {:else}
        <button
          type="button"
          data-tree-path={entry.path}
          tabindex={focused === entry.path ? 0 : -1}
          draggable="true"
          class={[
            'group relative flex w-full min-w-0 items-center gap-1.5 py-[3px] pr-2 text-left text-[13px] leading-5 focus-visible:outline-1 focus-visible:-outline-offset-1 focus-visible:outline-accent',
            selected === entry.path ? 'bg-dark-elevated text-dark-text' : focused === entry.path ? 'bg-dark-surface text-dark-text' : 'text-dark-text-secondary hover:bg-dark-surface hover:text-dark-text',
            dropTarget === entry.path ? 'bg-accent/15 outline outline-1 -outline-offset-1 outline-accent' : '',
            cut === entry.path || hidden ? 'opacity-60' : '',
          ]}
          style={`padding-left:${indent(depth)}px`}
          title={entry.path}
          onclick={() => { onfocus(entry.path); if (isDir) ontoggle(entry.path); else onopen(entry); }}
          oncontextmenu={event => { event.preventDefault(); onfocus(entry.path); onmenu(event, entry); }}
          ondragstart={event => { event.dataTransfer?.setData(TREE_DRAG_TYPE, entry.path); if (event.dataTransfer) event.dataTransfer.effectAllowed = 'copyMove'; }}
          ondragover={event => { if (isDir) dragOver(event, entry.path); }}
          ondragleave={() => { if (dropTarget === entry.path) dropTarget = ''; }}
          ondrop={event => { if (isDir) drop(event, entry.path); }}
        >
          {#if selected === entry.path}<span aria-hidden="true" class="absolute inset-y-0 left-0 w-0.5 bg-accent"></span>{/if}
          {#if isDir}
            <ChevronRight size={12} class={`-mr-0.5 shrink-0 text-dark-text-faint ${open ? 'rotate-90' : ''}`} />
            {#if loading[entry.path]}
              <LoaderCircle size={14} class="shrink-0 animate-spin text-dark-text-muted motion-reduce:animate-none" />
            {:else if open}
              <FolderOpen size={14} class="shrink-0 text-[var(--oc-peach)]" />
            {:else}
              <Folder size={14} class="shrink-0 text-[var(--oc-peach)]" />
            {/if}
          {:else}
            <span class="w-[12px] shrink-0"></span>
            {#if entry.type === 'symlink'}
              <Link2 size={14} class="shrink-0 text-dark-text-muted" />
            {:else}
              <kind.icon size={14} class={`shrink-0 ${kind.tone}`} />
            {/if}
          {/if}
          <span class={['min-w-0 flex-1 truncate', changed.has(entry.path) ? 'text-[var(--oc-peach)]' : '']}>{entry.name}</span>
          {#if dirty.has(entry.path)}<span class="size-1.5 shrink-0 bg-dark-text" title="Unsaved changes"></span>{/if}
          {#if changed.has(entry.path) && !isDir}<span class="shrink-0 text-[10px] font-semibold text-[var(--oc-peach)]" title="Changed in Git">M</span>{/if}
        </button>
      {/if}
      {#if open}
        <FileTree {listings} {expanded} {loading} folder={entry.path} depth={depth + 1} {selected} {focused} {cut} {showHidden} {filter} {draft} {dirty} {changed} {ontoggle} {onopen} {onfocus} {onmenu} {ondropfiles} {onmove} {oncommit} {oncanceldraft} />
      {/if}
    </li>
  {:else}
    {#if depth > 0 && listings[folder] && !creatingHere}
      <li class="py-[3px] text-xs italic text-dark-text-faint" style={`padding-left:${indent(depth) + 26}px`}>{filtering ? 'No matches' : (listings[folder]?.length ? 'Only hidden files' : 'Empty')}</li>
    {/if}
  {/each}
</ul>
