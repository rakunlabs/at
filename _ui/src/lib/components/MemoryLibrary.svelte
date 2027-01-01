<script lang="ts">
  import { onMount } from 'svelte';
  import {
    Bot, BookOpen, ChevronDown, ChevronRight, FileText, Folder, Link2, Loader2, Pencil, Plus, RefreshCw,
    Search, Sparkles, Trash2, User, Users, X,
  } from 'lucide-svelte';
  import {
    deleteMemoryNote, getMemoryNote, listMemoryNotes, listMemoryVaults, meditateMemory, memoryLearnSummary, putMemoryNote, ruminateMemory, resolveMemoryLink,
    type MemoryNoteDetail, type MemoryNoteSummary, type MemoryVault,
  } from '@/lib/api/memory';
  import { memoryTree, renderMemoryMarkdown, type MemoryTreeNode } from '@/lib/helper/memory-markdown';
  import { addToast } from '@/lib/store/toast.svelte';
  import { getInfo } from '@/lib/api/gateway';
  import MemoryProposals from '@/lib/components/MemoryProposals.svelte';
  import MarkdownEditor from '@/lib/components/MarkdownEditor.svelte';

  const controlClass = 'inline-flex h-7 shrink-0 items-center justify-center gap-1.5 border border-dark-border px-2 text-xs text-dark-text-secondary hover:bg-dark-elevated hover:text-dark-text focus-visible:outline-2 focus-visible:outline-offset-2 focus-visible:outline-accent disabled:opacity-40 disabled:cursor-not-allowed';
  const iconClass = 'inline-flex size-7 shrink-0 items-center justify-center text-dark-text-secondary hover:bg-dark-elevated hover:text-dark-text focus-visible:outline-2 focus-visible:outline-accent disabled:opacity-40';

  let vaults = $state<MemoryVault[]>([]);
  let showAllAgents = $state(false);
  let vaultId = $state('me');
  const vault = $derived(vaults.find(v => v.id === vaultId));

  let notes = $state<MemoryNoteSummary[]>([]);
  let total = $state(0);
  let loading = $state(false);
  let error = $state('');
  let query = $state('');
  let tagFilter = $state('');
  let searched = $state(false);
  let collapsed = $state<Record<string, boolean>>({});

  let detail = $state<MemoryNoteDetail | null>(null);
  let openScope = $state('');
  let loadingNote = $state(false);
  let editing = $state(false);
  let draft = $state('');
  let draftName = $state('');
  let creating = $state(false);
  let saving = $state(false);
  let deleteConfirm = $state(false);
  let version = 0;

  const tree = $derived(memoryTree(notes.map(n => n.note)));
  const byName = $derived(new Map(notes.map(n => [n.note, n])));
  const html = $derived(detail?.note.body ? renderMemoryMarkdown(detail.note.body) : '');
  const frontmatter = $derived(Object.entries(detail?.note.frontmatter ?? {}).filter(([k]) => !['tags', 'aliases', 'title'].includes(k)));

  function err(e: any, fallback: string): string {
    return e?.response?.data?.message || e?.message || fallback;
  }

  function formatDate(value?: string): string {
    if (!value) return '';
    const date = new Date(value);
    return Number.isNaN(date.getTime()) ? value : date.toLocaleString();
  }

  function vaultIcon(v: MemoryVault) {
    return v.kind === 'me' ? User : v.kind === 'shared' ? Users : Bot;
  }

  async function loadVaults() {
    try {
      vaults = await listMemoryVaults(showAllAgents);
      if (!vaults.some(v => v.id === vaultId)) vaultId = 'me';
    } catch (e) {
      error = err(e, 'Could not load memory.');
    }
  }

  async function loadNotes() {
    const request = ++version;
    loading = true;
    error = '';
    try {
      const res = await listMemoryNotes(vaultId, { q: query.trim(), tag: tagFilter });
      if (request !== version) return;
      notes = res.notes;
      total = res.total;
      searched = !!(query.trim() || tagFilter);
    } catch (e) {
      if (request === version) { error = err(e, 'Could not load notes.'); notes = []; }
    } finally {
      if (request === version) loading = false;
    }
  }

  async function selectVault(id: string) {
    vaultId = id;
    closeNote();
    query = '';
    tagFilter = '';
    await loadNotes();
  }

  async function openNote(name: string, scope?: string) {
    loadingNote = true;
    editing = false;
    creating = false;
    deleteConfirm = false;
    try {
      detail = await getMemoryNote(vaultId, name, scope && scope !== vaultId ? scope : undefined);
      openScope = detail.note.scope;
    } catch (e) {
      addToast(err(e, 'Could not open the note.'), 'alert');
    } finally {
      loadingNote = false;
    }
  }

  function closeNote() {
    detail = null;
    editing = false;
    creating = false;
    deleteConfirm = false;
  }

  function startEdit() {
    if (!detail) return;
    draft = detail.raw;
    editing = true;
  }

  function startCreate() {
    closeNote();
    creating = true;
    editing = true;
    draftName = '';
    draft = '# \n';
  }

  async function save() {
    if (saving) return;
    const name = creating ? draftName.trim() : detail?.note.note ?? '';
    if (!name) { addToast('Give the note a name', 'alert'); return; }
    const scope = creating ? vaultId : openScope;
    saving = true;
    try {
      await putMemoryNote(vaultId, scope, name, draft, creating ? '' : detail?.raw ?? null);
      addToast('Saved', 'info');
      creating = false;
      editing = false;
      await loadNotes();
      await openNote(name, scope);
    } catch (e: any) {
      if (e?.response?.status === 409) {
        addToast(creating ? 'A note with this name already exists.' : 'The note changed since you opened it (perhaps an agent updated it). Copy your edits, then reopen it.', 'alert');
      } else {
        addToast(err(e, 'Save failed'), 'alert');
      }
    } finally {
      saving = false;
    }
  }

  async function remove() {
    if (!detail) return;
    try {
      await deleteMemoryNote(vaultId, openScope, detail.note.note);
      addToast('Deleted', 'info');
      closeNote();
      await loadNotes();
      void loadVaults();
    } catch (e) {
      addToast(err(e, 'Delete failed'), 'alert');
    }
  }

  async function onBodyClick(event: MouseEvent) {
    const el = (event.target as HTMLElement).closest('a[data-memory-link], a[data-memory-tag]') as HTMLAnchorElement | null;
    if (!el) return;
    event.preventDefault();
    if (el.dataset.memoryTag) {
      tagFilter = el.dataset.memoryTag;
      query = '';
      await loadNotes();
      return;
    }
    const target = el.dataset.memoryLink ?? '';
    try {
      const res = await resolveMemoryLink(vaultId, openScope, target);
      if (res.found && res.note) await openNote(res.note, res.scope);
      else addToast(`"${target}" does not exist yet`, 'info');
    } catch (e) {
      addToast(err(e, 'Could not follow the link.'), 'alert');
    }
  }

  let proposalsVersion = $state(0);
  let tidyOpen = $state(false);
  let tidying = $state(false);
  let models = $state<string[]>([]);
  let tidyModel = $state('');

  async function openTidy() {
    tidyOpen = !tidyOpen;
    if (!tidyOpen || models.length) return;
    try {
      const info = await getInfo();
      models = info.providers.flatMap(p => (p.models?.length ? p.models : [p.default_model]).filter(Boolean).map(m => `${p.reference || p.key}/${m}`));
      tidyModel = models[0] ?? '';
    } catch (e) {
      addToast(err(e, 'Could not load models.'), 'alert');
    }
  }

  // Past chats are read newest first, a part at a time.
  let olderChats = $state('');
  let chatsRead = $state(0);
  async function readChats() {
    if (!tidyModel || tidying) return;
    tidying = true;
    try {
      const result = await ruminateMemory(tidyModel, olderChats);
      chatsRead += result.read ?? 0;
      olderChats = result.before ?? '';
      addToast(memoryLearnSummary(result), 'info');
      proposalsVersion++;
    } catch (e) {
      addToast(err(e, 'Could not read the chats.'), 'alert');
    } finally {
      tidying = false;
    }
  }

  async function tidy() {
    if (!tidyModel || tidying) return;
    tidying = true;
    try {
      const result = await meditateMemory(vaultId, tidyModel);
      addToast(result.proposed ? memoryLearnSummary(result) : 'These notes need no changes.', 'info');
      tidyOpen = false;
      proposalsVersion++;
    } catch (e) {
      addToast(err(e, 'Could not review the notes.'), 'alert');
    } finally {
      tidying = false;
    }
  }

  function toggle(path: string) {
    collapsed = { ...collapsed, [path]: !collapsed[path] };
  }

  onMount(() => {
    void loadVaults().then(loadNotes);
    return () => { ++version; };
  });
</script>

{#snippet treeNodes(nodes: MemoryTreeNode[], depth: number)}
  {#each nodes as node (node.path + (node.note ? ':n' : ':d'))}
    {#if node.note}
      {@const summary = byName.get(node.note)}
      <li>
        <button
          onclick={() => void openNote(node.note!)}
          style:padding-left={`${0.75 + depth * 0.9}rem`}
          class={['flex w-full items-center gap-1.5 py-1 pr-2 text-left text-xs', detail?.note.note === node.note && openScope === vaultId ? 'bg-dark-elevated text-dark-text' : 'text-dark-text-secondary hover:bg-dark-elevated hover:text-dark-text']}
          title={node.note}
        >
          <FileText size={13} class="shrink-0" />
          <span class="min-w-0 flex-1 truncate">{summary?.title && summary.title !== node.name ? summary.title : node.name}</span>
        </button>
      </li>
    {:else}
      <li>
        <button onclick={() => toggle(node.path)} style:padding-left={`${0.75 + depth * 0.9}rem`} class="flex w-full items-center gap-1.5 py-1 pr-2 text-left text-xs text-dark-text-secondary hover:bg-dark-elevated hover:text-dark-text">
          {#if collapsed[node.path]}<ChevronRight size={13} class="shrink-0" />{:else}<ChevronDown size={13} class="shrink-0" />{/if}
          <Folder size={13} class="shrink-0 text-oc-peach" />
          <span class="min-w-0 flex-1 truncate">{node.name}</span>
        </button>
        {#if !collapsed[node.path]}<ul>{@render treeNodes(node.children, depth + 1)}</ul>{/if}
      </li>
    {/if}
  {/each}
{/snippet}

<div class="flex h-full min-h-0 min-w-0 flex-col">
<MemoryProposals refresh={proposalsVersion} vaultLabel={id => vaults.find(v => v.id === id)?.label ?? 'another vault'} onapplied={() => { closeNote(); void loadVaults().then(loadNotes); }} />
<div class="flex min-h-0 min-w-0 flex-1">
  <!-- Vaults -->
  <nav aria-label="Memory vaults" class="hidden md:flex w-52 shrink-0 flex-col border-r border-dark-border">
    <div class="flex items-center justify-between px-3 py-2 border-b border-dark-border">
      <span class="text-xs text-dark-text-secondary">Vaults</span>
      <button onclick={() => void loadVaults()} class={iconClass} title="Refresh vaults" aria-label="Refresh vaults"><RefreshCw size={13} /></button>
    </div>
    <ul class="flex-1 overflow-y-auto py-1">
      {#each vaults as v (v.id)}
        {@const Icon = vaultIcon(v)}
        <li>
          <button onclick={() => void selectVault(v.id)} class={['flex w-full items-center gap-2 px-3 py-1.5 text-left text-xs', v.id === vaultId ? 'bg-dark-elevated text-dark-text' : 'text-dark-text-secondary hover:bg-dark-elevated hover:text-dark-text']}>
            <Icon size={13} class={`shrink-0 ${v.id === vaultId ? 'text-oc-peach' : v.kind === 'agent' ? 'text-oc-violet' : ''}`} />
            <span class="min-w-0 flex-1 truncate">{v.label}</span>
            <span class="shrink-0 text-[10px] text-dark-text-muted">{v.notes}</span>
          </button>
        </li>
      {/each}
    </ul>
    <label class="flex items-center gap-2 border-t border-dark-border px-3 py-2 text-[11px] text-dark-text-muted">
      <input type="checkbox" bind:checked={showAllAgents} onchange={() => void loadVaults()} />
      Show agents without notes
    </label>
  </nav>

  <!-- Notes -->
  <div class={[detail || creating ? 'hidden xl:flex' : 'flex', 'w-full xl:w-72 shrink-0 flex-col min-h-0 border-r border-dark-border']}>
    <header class="flex flex-col gap-1.5 px-3 py-2 border-b border-dark-border shrink-0">
      <div class="flex items-center gap-1.5">
        <select class="md:hidden min-w-0 flex-1 border border-dark-border bg-dark-base px-2 py-1 text-xs" value={vaultId} onchange={(e) => void selectVault((e.currentTarget as HTMLSelectElement).value)} aria-label="Vault">
          {#each vaults as v (v.id)}<option value={v.id}>{v.label}</option>{/each}
        </select>
        <span class="hidden md:block min-w-0 flex-1 truncate text-xs text-dark-text">{vault?.label ?? ''}</span>
        {#if vault?.writable && (vault.notes > 0 || vault.kind === 'me')}<button onclick={() => void openTidy()} aria-expanded={tidyOpen} class={iconClass} title="Have a model improve these notes" aria-label="Improve notes"><Sparkles size={13} /></button>{/if}
        {#if vault?.writable}<button onclick={startCreate} class={iconClass} title="New note" aria-label="New note"><Plus size={14} /></button>{/if}
        <button onclick={() => void loadNotes()} disabled={loading} class={iconClass} title="Refresh" aria-label="Refresh notes"><RefreshCw size={13} /></button>
      </div>
      {#if tidyOpen}
        <div class="space-y-1.5 border border-dark-border p-2 text-[11px] text-dark-text-muted">
          <p>A model reads these notes and proposes changes. Nothing changes until you approve it.</p>
          <div class="flex items-center gap-1">
            <select bind:value={tidyModel} disabled={tidying} aria-label="Model" class="min-w-0 flex-1 border border-dark-border bg-dark-base px-1 py-1 text-xs">
              {#each models as m (m)}<option value={m}>{m}</option>{/each}
            </select>
            <button type="button" onclick={() => void tidy()} disabled={tidying || !tidyModel || !vault?.notes} class={controlClass}>{#if tidying}<Loader2 size={12} class="animate-spin motion-reduce:animate-none" />Reading…{:else}Tidy{/if}</button>
          </div>
          {#if vault?.kind === 'me'}
            <p>It can also look through your past chats for things you keep repeating. What you wrote in them is sent to this model.</p>
            <button type="button" onclick={() => void readChats()} disabled={tidying || !tidyModel} class={controlClass}>{olderChats ? 'Read older chats' : 'Learn from past chats'}</button>
            {#if chatsRead}<span>{chatsRead} read</span>{/if}
          {/if}
        </div>
      {/if}
      <form class="flex items-center gap-1" onsubmit={(e) => { e.preventDefault(); void loadNotes(); }}>
        <div class="relative min-w-0 flex-1">
          <Search size={12} class="pointer-events-none absolute left-2 top-1/2 -translate-y-1/2 text-dark-text-muted" />
          <input bind:value={query} placeholder="Search notes or #tag" aria-label="Search notes" class="w-full border border-dark-border bg-dark-base py-1 pl-6 pr-2 text-xs" />
        </div>
      </form>
      {#if tagFilter || searched}
        <div class="flex items-center gap-1 text-[11px] text-dark-text-muted">
          {#if tagFilter}<span class="text-accent">#{tagFilter}</span>{/if}
          <span>{total} found</span>
          <button onclick={() => { tagFilter = ''; query = ''; void loadNotes(); }} class="ml-auto underline hover:text-dark-text">Clear</button>
        </div>
      {/if}
    </header>
    <div class="flex-1 min-h-0 overflow-y-auto" aria-busy={loading}>
      {#if error}<p role="alert" class="m-3 text-xs text-red-300">{error}</p>{/if}
      {#if loading && notes.length === 0}
        <p role="status" class="flex items-center gap-2 p-3 text-xs text-dark-text-secondary"><Loader2 size={13} class="animate-spin motion-reduce:animate-none" />Loading…</p>
      {:else if notes.length === 0 && !error}
        <div class="space-y-2 p-4 text-xs text-dark-text-secondary">
          {#if searched}<p>No notes match.</p>{:else}
            <p>No notes yet.</p>
            <p class="text-dark-text-muted">Agents write here with the <code>memory_*</code> tools when those are enabled for them. Notes are Markdown with [[links]] and #tags, as in Obsidian.</p>
          {/if}
        </div>
      {:else if searched}
        <ul>
          {#each notes as n (n.scope + n.note)}
            <li>
              <button onclick={() => void openNote(n.note)} class="block w-full border-b border-dark-border-subtle px-3 py-2 text-left hover:bg-dark-elevated">
                <span class="block truncate text-xs text-dark-text">{n.title}</span>
                <span class="block truncate text-[10px] text-dark-text-muted">{n.note}</span>
                {#if n.snippet}<span class="mt-0.5 block line-clamp-2 text-[11px] text-dark-text-secondary">{n.snippet}</span>{/if}
              </button>
            </li>
          {/each}
        </ul>
      {:else}
        <ul class="py-1">{@render treeNodes(tree, 0)}</ul>
      {/if}
    </div>
  </div>

  <!-- Note -->
  <section aria-label="Note" class={[detail || creating ? 'flex' : 'hidden xl:flex', 'min-w-0 flex-1 flex-col min-h-0']}>
    {#if creating}
      <header class="flex items-center gap-2 px-3 py-2 border-b border-dark-border shrink-0">
        <input bind:value={draftName} placeholder="Folder/Note name" aria-label="Note name" class="min-w-0 flex-1 border border-dark-border bg-dark-base px-2 py-1 text-xs" />
        <button onclick={() => void save()} disabled={saving} class={controlClass}>{saving ? 'Saving…' : 'Create'}</button>
        <button onclick={closeNote} class={iconClass} aria-label="Cancel"><X size={14} /></button>
      </header>
      <div class="flex-1 min-h-0"><MarkdownEditor value={draft} onchange={(v) => { draft = v; }} onsave={() => void save()} onclose={closeNote} render={renderMemoryMarkdown} label="Note content" placeholder="Write Markdown. [[Note]] links, #tags, --- frontmatter --- at the top." /></div>
    {:else if loadingNote && !detail}
      <p role="status" class="flex items-center gap-2 p-4 text-xs text-dark-text-secondary"><Loader2 size={13} class="animate-spin motion-reduce:animate-none" />Opening…</p>
    {:else if detail}
      <header class="flex flex-wrap items-center gap-2 px-3 py-2 border-b border-dark-border shrink-0">
        <button onclick={closeNote} class={`${iconClass} xl:hidden`} aria-label="Back to notes"><X size={14} /></button>
        <div class="min-w-0 flex-1">
          <h2 class="truncate text-sm text-dark-text">{detail.note.title}</h2>
          <p class="truncate text-[11px] text-dark-text-muted">
            {#if openScope !== vaultId}<span class="text-oc-violet">shared/</span>{/if}{detail.note.note}{#if detail.note.updated} · updated {formatDate(detail.note.updated)}{/if}
          </p>
        </div>
        {#if detail.writable}
          {#if editing}
            <button onclick={() => void save()} disabled={saving} class={controlClass}>{saving ? 'Saving…' : 'Save'}</button>
            <button onclick={() => { editing = false; }} class={controlClass}>Cancel</button>
          {:else}
            <button onclick={startEdit} class={iconClass} title="Edit" aria-label="Edit note"><Pencil size={13} /></button>
            <button onclick={() => { deleteConfirm = true; }} class={`${iconClass} hover:!text-red-400`} title="Delete" aria-label="Delete note"><Trash2 size={13} /></button>
          {/if}
        {/if}
      </header>
      {#if deleteConfirm}
        <div class="flex flex-wrap items-center gap-2 border-b border-dark-border bg-dark-surface px-3 py-2 text-xs">
          <span class="min-w-0 flex-1">Delete this note? Links to it will point nowhere.</span>
          <button onclick={() => { deleteConfirm = false; }} class={controlClass}>Cancel</button>
          <button onclick={() => void remove()} class="inline-flex h-7 items-center bg-red-600 px-2 text-xs text-white hover:bg-red-700">Delete</button>
        </div>
      {/if}
      {#if editing}
        <div class="flex-1 min-h-0"><MarkdownEditor value={draft} onchange={(v) => { draft = v; }} onsave={() => void save()} onclose={() => { editing = false; }} render={renderMemoryMarkdown} label="Note content" /></div>
      {:else}
        <div class="flex-1 min-h-0 overflow-y-auto">
          {#if detail.note.tags.length || frontmatter.length || detail.note.aliases?.length}
            <dl class="grid grid-cols-[6rem_minmax(0,1fr)] gap-x-2 gap-y-1 border-b border-dark-border px-4 py-3 text-xs">
              {#if detail.note.tags.length}
                <dt class="text-dark-text-muted">Tags</dt>
                <dd class="flex flex-wrap gap-1">
                  {#each detail.note.tags as t (t)}
                    <button onclick={() => { tagFilter = t; query = ''; void loadNotes(); }} class="border border-dark-border px-1.5 text-[11px] text-accent hover:bg-dark-elevated">#{t}</button>
                  {/each}
                </dd>
              {/if}
              {#if detail.note.aliases?.length}<dt class="text-dark-text-muted">Aliases</dt><dd class="text-dark-text-secondary">{detail.note.aliases.join(', ')}</dd>{/if}
              {#each frontmatter as [key, value] (key)}
                <dt class="truncate text-dark-text-muted" title={key}>{key}</dt>
                <dd class="break-words text-dark-text-secondary">{typeof value === 'string' ? (['created', 'updated'].includes(key) ? formatDate(value) : value) : JSON.stringify(value)}</dd>
              {/each}
            </dl>
          {/if}
          <!-- svelte-ignore a11y_click_events_have_key_events, a11y_no_static_element_interactions -->
          <div class="markdown-body memory-note px-4 py-3 text-sm" onclick={(e) => void onBodyClick(e)}>{@html html}</div>

          <div class="grid gap-4 border-t border-dark-border px-4 py-3 text-xs sm:grid-cols-2">
            <div>
              <h3 class="mb-1.5 flex items-center gap-1.5 text-dark-text-secondary"><Link2 size={12} />Links ({detail.links.outgoing.length + detail.links.unresolved.length})</h3>
              <ul class="space-y-1">
                {#each detail.links.outgoing as l (l.scope + ':' + l.note)}
                  <li><button onclick={() => void openNote(l.note!, l.scope)} class="text-left text-accent hover:underline">{l.note}</button>{#if l.scope !== vaultId}<span class="ml-1 text-[10px] text-oc-violet">shared</span>{/if}</li>
                {/each}
                {#each detail.links.unresolved as u (u)}
                  <li class="text-dark-text-muted" title="No note with this name yet">{u} <span class="text-[10px]">(not created)</span></li>
                {/each}
                {#if !detail.links.outgoing.length && !detail.links.unresolved.length}<li class="text-dark-text-muted">None</li>{/if}
              </ul>
            </div>
            <div>
              <h3 class="mb-1.5 flex items-center gap-1.5 text-dark-text-secondary"><BookOpen size={12} />Backlinks ({detail.links.backlinks.length})</h3>
              <ul class="space-y-1">
                {#each detail.links.backlinks as b (b.scope + ':' + b.note)}
                  <li><button onclick={() => void openNote(b.note, b.scope)} class="text-left text-accent hover:underline">{b.title}</button>{#if b.scope !== vaultId}<span class="ml-1 text-[10px] text-oc-violet">shared</span>{/if}</li>
                {:else}
                  <li class="text-dark-text-muted">None</li>
                {/each}
              </ul>
            </div>
          </div>
        </div>
      {/if}
    {:else}
      <div class="flex flex-1 items-center justify-center p-6 text-center text-xs text-dark-text-muted">
        <p>Select a note. Click [[links]] to follow them and #tags to filter.</p>
      </div>
    {/if}
  </section>
</div>
</div>

<style>
  :global(.memory-note a.memory-wikilink) { color: var(--color-oc-violet); text-decoration: none; border-bottom: 1px dashed currentColor; }
  :global(.memory-note a.memory-tag) { color: var(--color-accent); text-decoration: none; }
</style>
