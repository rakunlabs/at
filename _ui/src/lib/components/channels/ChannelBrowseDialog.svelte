<script lang="ts">
  import { onMount } from 'svelte';
  import { Hash, Loader2 } from 'lucide-svelte';
  import { joinChannel, listChannels, type Channel } from '@/lib/api/channels';
  import { channelErrorMessage } from '@/lib/helper/channels';
  import { addToast } from '@/lib/store/toast.svelte';

  // Public channels of the workspace, joined or not.
  interface Props { onclose: () => void; onjoined: (channel: Channel) => void }
  let { onclose, onjoined }: Props = $props();
  let browsable = $state<Channel[] | null>(null);

  onMount(async () => {
    try {
      browsable = (await listChannels(true)).filter(c => c.kind === 'public');
    } catch (e) {
      // An empty list would read as "no public channels".
      addToast(channelErrorMessage(e, 'Could not list the channels.'), 'alert');
      onclose();
    }
  });

  async function join(ch: Channel) {
    try {
      await joinChannel(ch.id);
      onjoined(ch);
    } catch (e) {
      addToast(channelErrorMessage(e, 'Could not join the channel.'), 'alert');
    }
  }
</script>

{#if !browsable}
  <div class="flex justify-center py-6"><Loader2 size={16} class="animate-spin text-dark-text-muted" /></div>
{:else}
<ul class="max-h-96 overflow-y-auto border border-dark-border">
  {#each browsable as ch (ch.id)}
    <li class="flex items-center gap-2 border-b border-dark-border-subtle px-3 py-2 last:border-b-0">
      <Hash size={14} class="shrink-0 text-dark-text-muted" />
      <div class="min-w-0 flex-1">
        <p class="truncate text-dark-text">{ch.name}</p>
        <p class="truncate text-xs text-dark-text-muted">{ch.member_count} {ch.member_count === 1 ? 'member' : 'members'}{ch.topic ? ' · ' + ch.topic : ''}</p>
      </div>
      {#if ch.is_member}
        <a href={`#/channels/${ch.id}`} onclick={onclose} class="text-xs text-accent hover:underline">Open</a>
      {:else}
        <button onclick={() => join(ch)} class="border border-dark-border px-2 py-1 text-xs text-dark-text hover:bg-dark-elevated">Join</button>
      {/if}
    </li>
  {:else}
    <li class="px-3 py-6 text-center text-xs text-dark-text-muted">No public channels yet.</li>
  {/each}
</ul>
{/if}
