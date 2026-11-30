<script lang="ts">
  import { onMount } from 'svelte';
  import { Loader2, NotebookPen, Pencil, X } from 'lucide-svelte';
  import { getChannelNotes, saveChannelNotes, type Channel, type ChannelNotes } from '@/lib/api/channels';
  import { safeMarkdown } from '@/lib/helper/safe-markdown';
  import { formatMessageTime } from '@/lib/helper/format';
  import { channelErrorMessage } from '@/lib/helper/channels';
  import { addToast } from '@/lib/store/toast.svelte';
  import MarkdownEditor from '@/lib/components/MarkdownEditor.svelte';

  // The channel's standing context for agents (its "AGENTS.md"). Members
  // and agents write it, so it renders through the safe renderer.

  interface Props {
    channel: Channel;
    /** Bumped by the page on every channel.updated event of this channel. */
    refresh?: number;
    onclose: () => void;
  }
  let { channel, refresh = 0, onclose }: Props = $props();

  let notes = $state<ChannelNotes | null>(null);
  let loading = $state(true);
  let error = $state('');
  let editing = $state(false);
  let draft = $state('');
  let openedVersion = 0;
  let saving = $state(false);
  let changedWhileEditing = $state(false);

  const canEdit = $derived(channel.is_member && !channel.archived_at);
  const html = $derived(notes?.content.trim() ? safeMarkdown(notes.content) : '');

  const template = `## Purpose
What this channel is for.

## Conventions
- How agents should answer here (language, format, length).

## Decisions
- 

## Links
- `;

  async function load() {
    try {
      const next = await getChannelNotes(channel.id);
      if (editing && next.version !== openedVersion) changedWhileEditing = true;
      notes = next;
      error = '';
    } catch (e: any) {
      error = channelErrorMessage(e, 'Could not load the notes.');
    } finally {
      loading = false;
    }
  }

  function startEdit() {
    draft = notes?.content.trim() ? notes.content : template;
    openedVersion = notes?.version ?? 0;
    changedWhileEditing = false;
    editing = true;
  }

  async function save() {
    if (saving) return;
    saving = true;
    try {
      notes = await saveChannelNotes(channel.id, draft, openedVersion);
      editing = false;
      changedWhileEditing = false;
      addToast('Channel notes saved', 'info');
    } catch (e: any) {
      if (e?.response?.status === 409) {
        changedWhileEditing = true;
        addToast('Someone (or an agent) changed the notes meanwhile. Copy your edits, then reload.', 'alert');
      } else {
        addToast(channelErrorMessage(e, 'Save failed'), 'alert');
      }
    } finally {
      saving = false;
    }
  }

  let seen = -1;
  $effect(() => {
    const n = refresh;
    if (seen >= 0 && n !== seen) void load();
    seen = n;
  });

  onMount(() => { void load(); });
</script>

<header class="flex h-11 shrink-0 items-center gap-2 border-b border-dark-border px-3">
  <NotebookPen size={14} class="text-oc-peach" />
  <h2 class="min-w-0 flex-1 truncate text-sm font-medium text-dark-text">Channel notes</h2>
  {#if editing}
    <button onclick={() => void save()} disabled={saving} class="inline-flex h-7 items-center bg-accent px-2 text-xs text-dark-base disabled:opacity-50">{saving ? 'Saving…' : 'Save'}</button>
    <button onclick={() => { editing = false; }} class="inline-flex h-7 items-center border border-dark-border px-2 text-xs text-dark-text-secondary hover:bg-dark-elevated">Cancel</button>
  {:else if canEdit && notes}
    <button onclick={startEdit} class="flex size-8 items-center justify-center text-dark-text-secondary hover:bg-dark-elevated" title="Edit notes" aria-label="Edit notes"><Pencil size={13} /></button>
  {/if}
  <button onclick={onclose} aria-label="Close notes" class="flex size-8 items-center justify-center text-dark-text-secondary hover:bg-dark-elevated"><X size={15} /></button>
</header>

{#if editing}
  {#if changedWhileEditing}
    <div class="flex items-center gap-2 border-b border-dark-border bg-dark-surface px-3 py-1.5 text-[11px] text-oc-peach">
      <span class="min-w-0 flex-1">The notes changed since you started editing.</span>
      <button onclick={() => { if (notes) { draft = notes.content; openedVersion = notes.version; changedWhileEditing = false; } }} class="underline">Load theirs</button>
    </div>
  {/if}
  <div class="min-h-0 flex-1">
    <MarkdownEditor value={draft} onchange={(v) => { draft = v; }} onsave={() => void save()} onclose={() => { editing = false; }} render={safeMarkdown} label="Channel notes" />
  </div>
{:else}
  <div class="min-h-0 flex-1 overflow-y-auto">
    <p class="border-b border-dark-border-subtle px-4 py-2 text-[11px] text-dark-text-muted">
      Every agent answering in this channel reads these notes, and can update them when asked to remember something.
    </p>
    {#if loading}
      <div class="flex justify-center py-8"><Loader2 size={16} class="animate-spin text-dark-text-muted" /></div>
    {:else if error}
      <p role="alert" class="p-4 text-xs text-red-300">{error}</p>
    {:else if html}
      <div class="markdown-body px-4 py-3 text-sm">{@html html}</div>
      {#if notes?.updated_at}
        <p class="px-4 pb-4 text-[11px] text-dark-text-muted">
          Updated {formatMessageTime(notes.updated_at)}{#if notes.updated_by_name} by {notes.updated_by_name}{#if notes.updated_by_kind === 'agent'} (agent){/if}{/if}
        </p>
      {/if}
    {:else}
      <div class="space-y-3 p-4 text-xs text-dark-text-secondary">
        <p>No notes yet. Write down what agents should always know here: the channel's purpose, conventions, decisions.</p>
        {#if canEdit}<button onclick={startEdit} class="inline-flex h-7 items-center border border-dark-border px-2 text-xs hover:bg-dark-elevated">Write notes</button>{/if}
      </div>
    {/if}
  </div>
{/if}
