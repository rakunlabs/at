<script lang="ts">
  import { Bot, Search, Users } from 'lucide-svelte';
  import type { ChannelDirectoryEntry, ChannelRef } from '@/lib/api/channels';

  // Searchable list of people and agents.
  interface Props { entries: ChannelDirectoryEntry[]; selected?: ChannelRef[]; onpick: (entry: ChannelDirectoryEntry) => void }
  let { entries, selected, onpick }: Props = $props();
  let query = $state('');
  const shown = $derived(entries.filter(e => e.name.toLowerCase().includes(query.trim().toLowerCase())));
</script>

<label class="mb-2 flex h-8 items-center gap-2 border border-dark-border px-2 text-dark-text-secondary focus-within:border-accent">
  <Search size={13} /><input bind:value={query} placeholder="Find people and agents…" aria-label="Find people and agents" class="w-full bg-transparent text-sm text-dark-text outline-none" />
</label>
<ul class="max-h-72 overflow-y-auto border border-dark-border">
  {#each shown as e (e.kind + e.id)}
    {@const isSelected = selected?.some(s => s.kind === e.kind && s.id === e.id)}
    <li>
      <button type="button" onclick={() => onpick(e)} class={['flex w-full items-center gap-2 px-3 py-2 text-left text-sm hover:bg-dark-surface', isSelected ? 'bg-dark-elevated' : '']}>
        {#if e.kind === 'agent'}<Bot size={14} class="shrink-0 text-oc-violet" />{:else}<Users size={14} class="shrink-0 text-dark-text-muted" />{/if}
        <span class="min-w-0 flex-1">
          <span class="block truncate text-dark-text">{e.name}{e.personal ? ' (personal)' : ''}</span>
          {#if e.description}<span class="block truncate text-xs text-dark-text-muted">{e.description}</span>{/if}
        </span>
        {#if isSelected}<span class="text-xs text-oc-green">Added</span>{/if}
      </button>
    </li>
  {:else}
    <li class="px-3 py-4 text-center text-xs text-dark-text-muted">Nobody to add.</li>
  {/each}
</ul>
