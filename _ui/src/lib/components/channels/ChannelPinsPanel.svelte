<script lang="ts">
  import { Loader2, Pin, X } from 'lucide-svelte';
  import Markdown from '@/lib/components/Markdown.svelte';
  import { formatMessageTime } from '@/lib/helper/format';
  import type { ChannelMessage } from '@/lib/api/channels';

  // Pinned messages of a channel. The page loads them and keeps them fresh;
  // this panel only lists them.
  interface Props {
    pins: ChannelMessage[];
    loading: boolean;
    nameOf: (kind: string, id: string) => string;
    canUnpin: boolean;
    onopen: (msg: ChannelMessage) => void;
    onunpin: (msg: ChannelMessage) => void;
    onclose: () => void;
  }

  let { pins, loading, nameOf, canUnpin, onopen, onunpin, onclose }: Props = $props();
</script>

<header class="flex h-11 shrink-0 items-center justify-between border-b border-dark-border px-3">
  <h2 class="flex items-center gap-1.5 text-sm font-medium text-dark-text"><Pin size={14} /> Pinned</h2>
  <button onclick={onclose} aria-label="Close pinned messages" class="flex size-8 items-center justify-center text-dark-text-secondary hover:bg-dark-elevated"><X size={15} /></button>
</header>
<div class="min-h-0 flex-1 overflow-y-auto">
  {#if loading && !pins.length}
    <div class="flex justify-center py-6"><Loader2 size={14} class="animate-spin text-dark-text-muted" /></div>
  {:else if !pins.length}
    <p class="px-4 py-6 text-xs text-dark-text-muted">Nothing is pinned yet. Pin a message from its hover menu to keep it here for everyone.</p>
  {:else}
    <ul>
      {#each pins as msg (msg.id)}
        <li class="group relative border-b border-dark-border-subtle hover:bg-dark-surface">
          <button onclick={() => onopen(msg)} class="block w-full px-4 py-2 text-left">
            <span class="flex items-baseline gap-2 text-xs">
              <span class="truncate font-semibold text-dark-text">{nameOf(msg.author_kind, msg.author_id)}</span>
              <time class="shrink-0 text-dark-text-muted" datetime={msg.created_at}>{formatMessageTime(msg.created_at)}</time>
            </span>
            <span class="mt-0.5 line-clamp-4 block text-sm text-dark-text-secondary">
              <Markdown source={msg.content || (msg.attachments?.length ? `${msg.attachments.length} file(s)` : '')} safe class="text-sm leading-5 [overflow-wrap:anywhere]" />
            </span>
            {#if msg.pinned_by}<span class="mt-0.5 block text-[10px] text-dark-text-faint">Pinned by {nameOf('user', msg.pinned_by)}</span>{/if}
          </button>
          {#if canUnpin}
            <button onclick={() => onunpin(msg)} aria-label="Unpin" title="Unpin" class="absolute right-2 top-2 flex size-6 items-center justify-center text-dark-text-muted opacity-0 hover:text-dark-text group-hover:opacity-100 focus-visible:opacity-100 pointer-coarse:opacity-100"><X size={12} /></button>
          {/if}
        </li>
      {/each}
    </ul>
  {/if}
</div>
