<script lang="ts">
  import { AtSign, Loader2, MessageSquare, ShieldQuestion } from 'lucide-svelte';
  import type { ChannelInboxItem } from '@/lib/api/channels';
  import { channelPlace } from '@/lib/helper/channels';

  // The sidebar's inbox: approvals waiting for the person, mentions of them
  // and unread direct messages. The page loads it and decides what opening
  // an item does.
  interface Props {
    items: ChannelInboxItem[];
    loading: boolean;
    nameOf: (kind: string, id: string) => string;
    onopen: (item: ChannelInboxItem) => void;
    onclose: () => void;
  }

  let { items, loading, nameOf, onopen, onclose }: Props = $props();

  function preview(it: ChannelInboxItem): string {
    if (it.message.content) return it.message.content;
    const files = it.message.attachments?.length || 0;
    if (!files) return '';
    return `Shared ${files === 1 ? 'a file' : files + ' files'}`;
  }
</script>

<div class="flex-1 overflow-y-auto border-t border-dark-border" aria-label="Inbox">
  <div class="flex items-center justify-between px-3 py-2 text-[11px] text-dark-text-muted"><span>Inbox</span><button class="hover:text-dark-text" onclick={onclose}>Back to channels</button></div>
  {#if loading}
    <div class="flex justify-center py-6"><Loader2 size={14} class="animate-spin text-dark-text-muted" /></div>
  {:else if !items.length}
    <p class="px-3 py-6 text-center text-xs text-dark-text-muted">Nothing waiting for you.</p>
  {:else}
    <ul>
      {#each items as it (it.kind + it.message.id)}
        <li>
          <button onclick={() => onopen(it)} class={['flex w-full gap-2 px-3 py-2 text-left hover:bg-dark-surface', it.unread || it.kind === 'approval' ? '' : 'opacity-70']}>
            {#if it.kind === 'approval'}<ShieldQuestion size={14} class="mt-0.5 shrink-0 text-oc-peach" />{:else if it.kind === 'mention'}<AtSign size={14} class="mt-0.5 shrink-0 text-accent" />{:else}<MessageSquare size={14} class="mt-0.5 shrink-0 text-dark-text-muted" />{/if}
            <span class="min-w-0 flex-1">
              <span class="flex items-baseline gap-1 text-xs">
                <span class="truncate font-medium text-dark-text">{nameOf(it.message.author_kind, it.message.author_id)}</span>
                <span class="truncate text-dark-text-muted">· {channelPlace(it.channel)}</span>
              </span>
              <span class="block truncate text-xs text-dark-text-secondary">
                {#if it.kind === 'approval'}Wants to run <code>{it.message.approval?.tool}</code> — needs your approval{:else}{preview(it)}{/if}
              </span>
            </span>
            {#if it.unread && it.kind !== 'approval'}<span class="mt-1.5 size-1.5 shrink-0 bg-accent" aria-label="Unread"></span>{/if}
          </button>
        </li>
      {/each}
    </ul>
  {/if}
</div>
