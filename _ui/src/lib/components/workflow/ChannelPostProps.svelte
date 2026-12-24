<script lang="ts">
  import { onMount } from 'svelte';
  import { listChannels, type Channel } from '@/lib/api/channels';

  let { data }: { data: Record<string, any> } = $props();

  const input = 'mt-0.5 w-full px-2 py-1 text-xs border border-dark-border-subtle font-mono focus:outline-none focus:ring-1 focus:ring-dark-border-subtle';
  let channels = $state<Channel[]>([]);
  // Suggestions only: the name can always be typed (or be a template).
  onMount(async () => {
    channels = (await listChannels(true).catch(() => [])).filter(c => c.kind !== 'dm' && !c.archived_at);
  });
</script>

<div>
  <label class="block">
    <span class="text-[11px] font-medium text-dark-text-muted">Channel (Go template)</span>
    <input type="text" bind:value={data.channel} list="channel-post-channels" class={input} placeholder="alerts" />
  </label>
  <datalist id="channel-post-channels">{#each channels as ch (ch.id)}<option value={ch.name}></option>{/each}</datalist>
  <div class="mt-0.5 text-[10px] text-dark-text-muted">The account this workflow runs as must be able to post there: any public channel, or a private one it is a member of.</div>
</div>
<div>
  <label class="block">
    <span class="text-[11px] font-medium text-dark-text-muted">Message (Markdown, Go template)</span>
    <textarea bind:value={data.message} rows={5} class={[input, 'resize-y']} placeholder={'@reviewer the build \x7B\x7B.id\x7D\x7D failed:\n\n\x7B\x7B.log\x7D\x7D'}></textarea>
  </label>
  <div class="mt-0.5 text-[10px] text-dark-text-muted">Write <span class="font-mono">@name</span> to mention a member. People are notified; a mentioned agent starts working on the message with this account's access.</div>
</div>
<div>
  <label class="block">
    <span class="text-[11px] font-medium text-dark-text-muted">Reply in thread (Go template, optional)</span>
    <input type="text" bind:value={data.thread} class={input} placeholder={'\x7B\x7B.thread_root_id\x7D\x7D'} />
  </label>
  <div class="mt-0.5 text-[10px] text-dark-text-muted">Use <span class="font-mono">thread_root_id</span> from an earlier Post to channel step to keep updates together.</div>
</div>
<div>
  <label class="block">
    <span class="text-[11px] font-medium text-dark-text-muted">Attachments (Go template)</span>
    <textarea bind:value={data.attachments} rows={2} class={[input, 'resize-y']} placeholder="report.pdf"></textarea>
  </label>
  <div class="mt-0.5 text-[10px] text-dark-text-muted">One path per line, relative to this run's workspace, added to the attachments port. Up to 10 files.</div>
</div>
<div class="mt-2 border-t border-dark-border pt-2 text-[10px] text-dark-text-muted">
  <span class="font-mono text-dark-text-secondary">success</span> and <span class="font-mono text-dark-text-secondary">always</span> carry <span class="font-mono">{'{ channel, message_id, thread_root_id }'}</span>; <span class="font-mono text-dark-text-secondary">error</span> carries <span class="font-mono">{'{ error }'}</span>.
</div>
