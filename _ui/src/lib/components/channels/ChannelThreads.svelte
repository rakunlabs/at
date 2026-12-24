<script lang="ts">
  import { Loader2, MessageSquareReply } from 'lucide-svelte';
  import type { ChannelThread } from '@/lib/api/channels';
  import { channelPlace } from '@/lib/helper/channels';
  import { formatMessageTime } from '@/lib/helper/format';

  // The threads the person follows, latest reply first.
  interface Props {
    threads: ChannelThread[];
    loading: boolean;
    nameOf: (kind: string, id: string) => string;
    onopen: (thread: ChannelThread) => void;
    onclose: () => void;
  }
  let { threads, loading, nameOf, onopen, onclose }: Props = $props();
  const text = (m: ChannelThread['root']) => m.deleted_at ? 'Deleted message' : m.content || (m.attachments?.length ? `Shared ${m.attachments[0].name}` : '');
</script>

<div class="flex-1 overflow-y-auto border-t border-dark-border" aria-label="Threads">
  <div class="flex items-center justify-between px-3 py-2 text-[11px] text-dark-text-muted"><span>Threads you follow</span><button class="hover:text-dark-text" onclick={onclose}>Back to channels</button></div>
  {#if loading}
    <div class="flex justify-center py-6"><Loader2 size={14} class="animate-spin text-dark-text-muted" /></div>
  {:else if !threads.length}
    <p class="px-3 py-6 text-center text-xs text-dark-text-muted">No threads yet. You follow a thread when you start it, reply, are mentioned in it or an agent answers you there.</p>
  {:else}
    <ul>
      {#each threads as t (t.root.id)}
        <li>
          <button onclick={() => onopen(t)} class={['flex w-full gap-2 px-3 py-2 text-left hover:bg-dark-surface', t.unread ? '' : 'opacity-70']}>
            <MessageSquareReply size={14} class={`mt-0.5 shrink-0 ${t.unread ? 'text-accent' : 'text-dark-text-muted'}`} />
            <span class="min-w-0 flex-1">
              <span class="flex items-baseline gap-1 text-xs"><span class="truncate font-medium text-dark-text">{text(t.root)}</span></span>
              {#if t.latest}<span class="block truncate text-xs text-dark-text-secondary">{nameOf(t.latest.author_kind, t.latest.author_id)}: {t.latest.status === 'failed' && !t.latest.content ? 'could not answer' : text(t.latest)}</span>{/if}
              <span class="block truncate text-[10px] text-dark-text-muted">{channelPlace(t.channel)}{t.root.last_reply_at ? ' · ' + formatMessageTime(t.root.last_reply_at) : ''}</span>
            </span>
            {#if t.unread}<span class="mt-0.5 h-4 min-w-5 shrink-0 bg-accent px-1 text-center text-[10px] font-semibold text-dark-base">{t.unread > 99 ? '99+' : t.unread}</span>{/if}
          </button>
        </li>
      {/each}
    </ul>
  {/if}
</div>
