<script lang="ts">
  import type { ChannelDirectoryEntry, ChannelSearchHit } from '@/lib/api/channels';
  import { channelPlace, snippetParts } from '@/lib/helper/channels';
  import { formatMessageTime } from '@/lib/helper/format';

  // Message search results in the sidebar. The page runs the search; this
  // lists the hits and the "only here" scope switch.
  interface Props {
    hits: ChannelSearchHit[];
    query: string;
    /** Label of the open channel for the scope switch; '' hides it. */
    scopeLabel: string;
    onlyHere: boolean;
    nameOf: (kind: string, id: string) => string;
    onopen: (hit: ChannelSearchHit) => void;
    onclear: () => void;
    onscope: (onlyHere: boolean) => void;
    /** Who can be picked as the author. */
    people: ChannelDirectoryEntry[];
    /** "user:<id>", "agent:<id>" or '' for anyone. */
    from: string;
    onlyFiles: boolean;
    onfrom: (from: string) => void;
    onfiles: (onlyFiles: boolean) => void;
  }

  let { hits, query, scopeLabel, onlyHere, nameOf, onopen, onclear, onscope, people, from, onlyFiles, onfrom, onfiles }: Props = $props();
</script>

<div class="flex-1 overflow-y-auto border-t border-dark-border" aria-label="Search results">
  <div class="flex items-center justify-between gap-2 px-3 py-2 text-[11px] text-dark-text-muted">
    <span class="truncate">{hits.length === 50 ? '50+' : hits.length} {hits.length === 1 ? 'result' : 'results'} {query ? `for “${query}”` : ''}</span>
    <button class="shrink-0 hover:text-dark-text" onclick={onclear}>Clear</button>
  </div>
  {#if scopeLabel}
    <label class="flex items-center gap-2 px-3 pb-2 text-[11px] text-dark-text-secondary"><input type="checkbox" checked={onlyHere} onchange={(e) => onscope(e.currentTarget.checked)} /> Only in {scopeLabel}</label>
  {/if}
  <div class="flex items-center gap-3 px-3 pb-2 text-[11px] text-dark-text-secondary">
    <select value={from} onchange={(e) => onfrom(e.currentTarget.value)} aria-label="From" class="h-7 min-w-0 flex-1 border border-dark-border bg-dark-base px-1 text-[11px] text-dark-text">
      <option value="">From anyone</option>
      {#each people as p (p.kind + p.id)}<option value={`${p.kind}:${p.id}`}>{p.name}{p.kind === 'agent' ? ' (agent)' : ''}</option>{/each}
    </select>
    <label class="flex shrink-0 items-center gap-1.5"><input type="checkbox" checked={onlyFiles} onchange={(e) => onfiles(e.currentTarget.checked)} /> With files</label>
  </div>
  {#if !hits.length}
    <p class="px-3 py-6 text-center text-xs text-dark-text-muted">No messages match. Search looks for whole words and word beginnings.</p>
  {:else}
    <ul>
      {#each hits as hit (hit.message.id)}
        <li>
          <button onclick={() => onopen(hit)} class="block w-full px-3 py-2 text-left hover:bg-dark-surface">
            <span class="flex items-baseline gap-1 text-xs">
              <span class="truncate font-medium text-dark-text">{nameOf(hit.message.author_kind, hit.message.author_id)}</span>
              <span class="truncate text-dark-text-muted">· {channelPlace(hit.channel)}</span>
              <span class="ml-auto shrink-0 text-[10px] text-dark-text-faint">{formatMessageTime(hit.message.created_at)}</span>
            </span>
            <span class="mt-0.5 line-clamp-3 block text-xs text-dark-text-secondary">{#each snippetParts(hit.snippet) as part, i (i)}{#if part.hit}<mark class="bg-oc-peach/25 text-dark-text">{part.text}</mark>{:else}{part.text}{/if}{/each}</span>
          </button>
        </li>
      {/each}
    </ul>
  {/if}
</div>
