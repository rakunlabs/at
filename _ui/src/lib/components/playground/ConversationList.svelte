<script lang="ts">
  import { onMount } from 'svelte';
  import { Check, GitBranch, Pencil, RefreshCw, Trash2, X } from 'lucide-svelte';
  import type { PlaygroundConversation } from '@/lib/api/playground';
  import type { ChatActivity } from '@/lib/api/chat-agents';

  interface Props {
    conversations: PlaygroundConversation[];
    activeId: string;
    loading: boolean;
    hasMore: boolean;
    /** True while an unsaved scratch buffer holds messages. */
    scratchDirty?: boolean;
    /** Current search text; owned by the parent so it survives hiding the sidebar. */
    query?: string;
    /** True while the list shows server search results rather than the browsing list. */
    searching?: boolean;
    /** Running / finished-unread conversations and agent inboxes. */
    activity?: ChatActivity;
    onSelect: (id: string) => void;
    onNew: () => void;
    /** Link target of a conversation ('' = new chat), so Ctrl/⌘/middle
     * click opens it in a new tab. */
    href: (id: string) => string;
    onRename: (id: string, title: string) => void;
    onDelete: (id: string) => void;
    onLoadMore: () => void;
    /** Rereads the list, e.g. for chats another tab created. */
    onRefresh: () => void;
    /** Called on every edit of the search box; the parent searches the server. */
    onSearch: (query: string) => void;
  }

  let {
    conversations,
    activeId,
    loading,
    hasMore,
    scratchDirty = false,
    query = $bindable(''),
    searching = false,
    activity = { running: [], unread: [], inbox: {} },
    onSelect,
    onNew,
    href,
    onRename,
    onDelete,
    onLoadMore,
    onRefresh,
    onSearch,
  }: Props = $props();

  let editingId = $state('');
  let editingTitle = $state('');
  let confirmingId = $state('');

  function startRename(c: PlaygroundConversation) {
    confirmingId = '';
    editingId = c.id;
    editingTitle = c.title;
  }

  function commitRename() {
    const id = editingId;
    const title = editingTitle.trim();
    editingId = '';
    if (id && title) onRename(id, title);
  }

  /** Plain clicks navigate in place; modified clicks (new tab/window) are
   * left to the browser. Middle click raises auxclick and never gets here. */
  function inPlace(e: MouseEvent, run: () => void) {
    if (e.button !== 0 || e.ctrlKey || e.metaKey || e.shiftKey || e.altKey) return;
    e.preventDefault();
    run();
  }

  function handleRenameKeydown(e: KeyboardEvent) {
    if (e.key === 'Enter') { e.preventDefault(); commitRename(); }
    if (e.key === 'Escape') { e.preventDefault(); editingId = ''; }
  }

  function handleScroll(e: Event) {
    const el = e.currentTarget as HTMLElement;
    showScrollThumb();
    if (!hasMore || loading) return;
    if (el.scrollTop + el.clientHeight >= el.scrollHeight - 48) onLoadMore();
  }

  // Like the app and settings sidebars: the native scrollbar is hidden (so it
  // never takes width from the titles) and an overlay thumb shows only while
  // the list scrolls.
  let scroller = $state<HTMLElement | null>(null);
  let scrollThumbVisible = $state(false);
  let scrollThumbHeight = $state(0);
  let scrollThumbTop = $state(0);
  let scrollHideTimer: ReturnType<typeof setTimeout> | null = null;

  function updateScrollThumb() {
    if (!scroller) return;
    const { clientHeight, scrollHeight, scrollTop } = scroller;
    if (scrollHeight <= clientHeight + 1) {
      scrollThumbHeight = 0;
      scrollThumbTop = 0;
      scrollThumbVisible = false;
      return;
    }
    scrollThumbHeight = Math.max(24, (clientHeight / scrollHeight) * clientHeight);
    const maxThumbTop = clientHeight - scrollThumbHeight;
    scrollThumbTop = (scrollTop / (scrollHeight - clientHeight)) * maxThumbTop;
  }

  function showScrollThumb() {
    updateScrollThumb();
    if (scrollThumbHeight === 0) return;
    scrollThumbVisible = true;
    if (scrollHideTimer) clearTimeout(scrollHideTimer);
    scrollHideTimer = setTimeout(() => {
      scrollThumbVisible = false;
      scrollHideTimer = null;
    }, 700);
  }

  onMount(() => {
    let frame = requestAnimationFrame(updateScrollThumb);
    const refresh = () => {
      cancelAnimationFrame(frame);
      frame = requestAnimationFrame(updateScrollThumb);
    };
    const observer = new ResizeObserver(refresh);
    if (scroller) observer.observe(scroller);
    // Rows arrive with paging, search results and activity updates.
    const mutations = new MutationObserver(refresh);
    if (scroller) mutations.observe(scroller, { childList: true, subtree: true });
    return () => {
      mutations.disconnect();
      cancelAnimationFrame(frame);
      observer.disconnect();
      if (scrollHideTimer) clearTimeout(scrollHideTimer);
    };
  });

  function relativeTime(iso: string): string {
    const at = Date.parse(iso);
    if (Number.isNaN(at)) return '';
    const minutes = Math.round((Date.now() - at) / 60000);
    if (minutes < 1) return 'just now';
    if (minutes < 60) return `${minutes}m ago`;
    const hours = Math.round(minutes / 60);
    if (hours < 24) return `${hours}h ago`;
    const days = Math.round(hours / 24);
    if (days < 30) return `${days}d ago`;
    return new Date(at).toLocaleDateString();
  }

  const titleOf = (c: PlaygroundConversation) => c.title?.trim() || 'Untitled conversation';

  let running = $derived(new Set(activity.running));
  let unread = $derived(new Set(activity.unread));

  /** Row state beside the title: a run answers it, or one finished unseen. */
  function rowState(c: PlaygroundConversation): 'running' | 'done' | '' {
    if (running.has(c.id)) return 'running';
    if (unread.has(c.id) && activeId !== c.id) return 'done';
    return '';
  }

  function rowClass(c: PlaygroundConversation): string {
    const state = rowState(c);
    if (activeId === c.id) return 'border-accent bg-dark-surface text-dark-text';
    if (state === 'done') return 'border-[var(--oc-green)] bg-[color-mix(in_srgb,var(--oc-green)_12%,transparent)] text-dark-text hover:bg-[color-mix(in_srgb,var(--oc-green)_18%,transparent)]';
    if (state === 'running') return 'border-[var(--oc-peach)] text-dark-text hover:bg-dark-surface';
    return 'border-transparent text-dark-text-muted hover:bg-dark-surface hover:text-dark-text';
  }

  function rowTitle(c: PlaygroundConversation): string {
    const state = rowState(c);
    const suffix = state === 'running' ? ' · running' : state === 'done' ? ' · finished, not seen yet' : '';
    const inbox = activity.inbox[c.id] ? ` · ${activity.inbox[c.id]} agent message(s) waiting` : '';
    return `${titleOf(c)} · ${relativeTime(c.updated_at)}${suffix}${inbox}`;
  }

  function dayGroup(iso: string): string {
    const at = Date.parse(iso);
    if (Number.isNaN(at)) return 'Older';
    const today = new Date();
    today.setHours(0, 0, 0, 0);
    const days = Math.floor((today.getTime() - new Date(at).setHours(0, 0, 0, 0)) / 86400000);
    if (days <= 0) return 'Today';
    if (days === 1) return 'Yesterday';
    if (days < 7) return 'This week';
    if (days < 30) return 'This month';
    return 'Older';
  }

  // The parent supplies either the browsing list or the server's search
  // results, so nothing is filtered here.
  // Grouped by created_at, the field the list is sorted by: grouping by
  // updated_at split one label into several runs, and the duplicate each-key
  // aborted rendering with the list stuck on "loading…".
  let groups = $derived.by(() => {
    const out: Array<{ label: string; items: PlaygroundConversation[] }> = [];
    const byLabel = new Map<string, { label: string; items: PlaygroundConversation[] }>();
    for (const c of conversations) {
      const label = dayGroup(c.created_at);
      let group = byLabel.get(label);
      if (!group) {
        group = { label, items: [] };
        byLabel.set(label, group);
        out.push(group);
      }
      group.items.push(c);
    }
    return out;
  });
</script>

<aside class="w-64 shrink-0 border-r border-dark-border bg-dark-base flex flex-col h-full">
  <div class="px-3 pt-3 pb-2 shrink-0 space-y-2">
    <a
      href={href('')}
      onclick={e => inPlace(e, onNew)}
      class="flex h-9 w-full items-center justify-between bg-dark-surface px-3 text-dark-text no-underline hover:bg-dark-elevated focus-visible:outline-1 focus-visible:outline-accent"
    >
      <span>+ new chat</span>
    </a>
    <label class="flex items-center gap-[1ch] border-b border-dark-border px-1 py-1.5 text-dark-text-muted">
      <span aria-hidden="true">/</span>
      <input
        bind:value={query}
        oninput={() => onSearch(query)}
        onkeydown={(e) => { if (e.key === 'Escape' && query) { e.preventDefault(); e.stopPropagation(); query = ''; onSearch(''); } }}
        placeholder="search chats"
        aria-label="Search chats"
        class="min-w-0 flex-1 bg-transparent text-dark-text placeholder:text-dark-text-muted focus:outline-none"
      />
      {#if query}
        <button onclick={() => { query = ''; onSearch(''); }} aria-label="Clear search" class="p-0.5 text-dark-text-muted hover:text-dark-text focus-visible:outline-1 focus-visible:outline-accent">
          <X size={12} />
        </button>
      {/if}
    </label>
  </div>

  <div class="relative flex flex-1 min-h-0 flex-col">
  <nav
    bind:this={scroller}
    class="sidebar-scroller flex-1 min-h-0 overflow-y-auto overscroll-contain pb-3"
    aria-label="Chats conversations"
    onscroll={handleScroll}
  >
    {#if scratchDirty && !activeId}
      <p class="mx-3 my-2 border-l border-[var(--oc-peach)] bg-dark-surface px-3 py-1.5 text-[var(--oc-peach)]">
        unsaved scratch — sending a message saves it
      </p>
    {/if}

    {#snippet refreshButton()}
      <button
        onclick={onRefresh}
        disabled={loading}
        aria-label="Refresh chats"
        title="Refresh chats (shows chats created in other tabs)"
        class="p-1 text-dark-text-faint hover:text-dark-text disabled:opacity-50 focus-visible:outline-1 focus-visible:outline-accent"
      >
        <RefreshCw size={11} class={loading ? 'animate-spin' : ''} />
      </button>
    {/snippet}

    {#each groups as group, i (group.label)}
      <div class="flex items-center justify-between pt-3 pb-1 pl-4 pr-2 text-dark-text-faint">
        <span>{group.label}</span>
        {#if i === 0}{@render refreshButton()}{/if}
      </div>
      {#each group.items as c (c.id)}
        <div class="group relative">
          {#if editingId === c.id}
            <div class="flex items-center gap-1 px-3 py-1">
              <!-- svelte-ignore a11y_autofocus -->
              <input
                bind:value={editingTitle}
                onkeydown={handleRenameKeydown}
                autofocus
                aria-label="Conversation title"
                class="flex-1 min-w-0 border-b border-accent bg-transparent px-1 py-0.5 text-dark-text focus:outline-none"
              />
              <button onclick={commitRename} aria-label="Save title" class="p-1 text-dark-text-muted hover:text-[var(--oc-green)] focus-visible:outline-1 focus-visible:outline-accent">
                <Check size={12} />
              </button>
              <button onclick={() => (editingId = '')} aria-label="Cancel rename" class="p-1 text-dark-text-muted hover:text-dark-text focus-visible:outline-1 focus-visible:outline-accent">
                <X size={12} />
              </button>
            </div>
          {:else if confirmingId === c.id}
            <div class="mx-3 my-1 border-l border-[var(--oc-red)] bg-dark-surface px-3 py-2">
              <div class="mb-1.5 leading-snug text-[var(--oc-red)]">delete “{titleOf(c)}” and its transcript?</div>
              <div class="flex gap-[2ch]">
                <button onclick={() => { confirmingId = ''; onDelete(c.id); }} class="text-[var(--oc-red)] underline-offset-4 hover:underline focus-visible:outline-1 focus-visible:outline-accent">delete</button>
                <button onclick={() => (confirmingId = '')} class="text-dark-text-muted hover:text-dark-text focus-visible:outline-1 focus-visible:outline-accent">cancel</button>
              </div>
            </div>
          {:else}
            <a
              href={href(c.id)}
              onclick={e => inPlace(e, () => onSelect(c.id))}
              aria-current={activeId === c.id ? 'page' : undefined}
              title={rowTitle(c)}
              class={['flex w-full items-center gap-[1ch] border-l-2 py-1 pl-3.5 pr-12 text-left no-underline focus-visible:outline-1 focus-visible:-outline-offset-1 focus-visible:outline-accent', rowClass(c)]}
            >
              {#if rowState(c) === 'running'}
                <span class="chat-running shrink-0 text-[var(--oc-peach)]" role="img" aria-label="running"></span>
              {:else if rowState(c) === 'done'}
                <span class="shrink-0 text-[var(--oc-green)]" role="img" aria-label="finished, not seen yet">■</span>
              {:else if c.forked_from_sequence}
                <GitBranch size={11} class="shrink-0 text-[var(--oc-violet)]" />
              {:else}
                <span class="shrink-0 text-dark-text-faint" aria-hidden="true">#</span>
              {/if}
              <span class={['truncate', rowState(c) === 'done' && 'font-medium']}>{titleOf(c)}</span>
              {#if activity.inbox[c.id]}
                <span class="ml-auto shrink-0 rounded-sm bg-[var(--oc-violet)] px-1 text-[10px] leading-4 text-dark-base" aria-label={`${activity.inbox[c.id]} agent messages waiting`}>✉ {activity.inbox[c.id]}</span>
              {/if}
            </a>
            <div class="absolute right-2 top-1/2 flex -translate-y-1/2 opacity-0 group-hover:opacity-100 group-has-[:focus-visible]:opacity-100">
              <button onclick={() => startRename(c)} aria-label={`Rename ${titleOf(c)}`} class="p-1 text-dark-text-muted hover:text-dark-text focus-visible:opacity-100 focus-visible:outline-1 focus-visible:outline-accent">
                <Pencil size={11} />
              </button>
              <button onclick={() => { editingId = ''; confirmingId = c.id; }} aria-label={`Delete ${titleOf(c)}`} class="p-1 text-dark-text-muted hover:text-[var(--oc-red)] focus-visible:opacity-100 focus-visible:outline-1 focus-visible:outline-accent">
                <Trash2 size={11} />
              </button>
            </div>
          {/if}
        </div>
      {/each}
    {/each}

    {#if conversations.length === 0}
      {#if !loading}
        <div class="flex justify-end pt-2 pr-2">{@render refreshButton()}</div>
      {/if}
      {#if loading}
        <p class="px-4 py-3 text-dark-text-muted">{searching ? 'searching…' : 'loading…'}</p>
      {:else if searching}
        <p class="px-4 py-4 text-dark-text-muted">no chats match “{query.trim()}”</p>
      {:else}
        <p class="px-4 py-4 leading-relaxed text-dark-text-muted">No saved conversations yet. Send a message to start one.</p>
      {/if}
    {:else if loading}
      <p class="px-4 py-3 text-dark-text-muted">{searching ? 'searching…' : 'loading…'}</p>
    {/if}
    {#if !loading && hasMore}
      <button onclick={onLoadMore} class="w-full px-4 py-2 text-left text-dark-text-muted hover:text-dark-text focus-visible:outline-1 focus-visible:outline-accent">
        {searching ? 'load more results' : 'load older conversations'}
      </button>
    {/if}
  </nav>
  {#if scrollThumbHeight > 0}
    <div
      aria-hidden="true"
      class={['pointer-events-none absolute top-0 right-0 z-10 w-1 bg-dark-text-muted/70 transition-opacity duration-200', scrollThumbVisible ? 'opacity-100' : 'opacity-0']}
      style={`height: ${scrollThumbHeight}px; transform: translateY(${scrollThumbTop}px);`}
    ></div>
  {/if}
  </div>
</aside>

<style>
  /* A braille spinner like OpenCode's session list; still under reduced motion. */
  .chat-running::before {
    content: '⠋';
    display: inline-block;
    width: 1ch;
    animation: chat-running 0.8s steps(1) infinite;
  }
  @keyframes chat-running {
    0% { content: '⠋'; }
    12.5% { content: '⠙'; }
    25% { content: '⠹'; }
    37.5% { content: '⠸'; }
    50% { content: '⠼'; }
    62.5% { content: '⠴'; }
    75% { content: '⠦'; }
    87.5% { content: '⠧'; }
  }
  @media (prefers-reduced-motion: reduce) {
    .chat-running::before { animation: none; content: '◌'; }
  }
</style>
