<script lang="ts">
  import { Hash, Lock } from 'lucide-svelte';
  import { createChannel, type Channel, type ChannelDirectoryEntry, type ChannelRef } from '@/lib/api/channels';
  import { channelErrorMessage } from '@/lib/helper/channels';
  import { addToast } from '@/lib/store/toast.svelte';
  import ChannelPicker from './ChannelPicker.svelte';

  interface Props { entries: ChannelDirectoryEntry[]; onclose: () => void; oncreated: (channel: Channel) => void }
  let { entries, onclose, oncreated }: Props = $props();

  let newKind = $state<'public' | 'private'>('public');
  let newName = $state('');
  let newTopic = $state('');
  let newMembers = $state<ChannelRef[]>([]);
  let creating = $state(false);

  async function submit() {
    if (creating) return;
    creating = true;
    try {
      oncreated(await createChannel({ kind: newKind, name: newName, topic: newTopic, members: newMembers }));
    } catch (e) {
      addToast(channelErrorMessage(e, 'Could not create the channel.'), 'alert');
    } finally {
      creating = false;
    }
  }
</script>

<form class="space-y-3" onsubmit={(e) => { e.preventDefault(); void submit(); }}>
  <label class="block space-y-1"><span class="text-xs text-dark-text-secondary">Name</span>
    <div class="flex h-9 items-center gap-1 border border-dark-border bg-dark-base px-2 focus-within:border-accent">
      {#if newKind === 'private'}<Lock size={13} class="text-dark-text-muted" />{:else}<Hash size={13} class="text-dark-text-muted" />{/if}
      <!-- svelte-ignore a11y_autofocus -->
      <input bind:value={newName} required autofocus maxlength="80" placeholder="release-planning" class="w-full bg-transparent text-sm text-dark-text outline-none" />
    </div>
    <span class="text-[11px] text-dark-text-muted">Lowercase letters, digits, '.', '_' and '-'. Spaces become dashes.</span>
  </label>
  <label class="block space-y-1"><span class="text-xs text-dark-text-secondary">Topic (optional)</span>
    <input bind:value={newTopic} maxlength="1024" class="h-9 w-full border border-dark-border bg-dark-base px-2 text-sm text-dark-text focus-visible:outline-2 focus-visible:outline-accent" />
  </label>
  <fieldset class="space-y-1">
    <legend class="text-xs text-dark-text-secondary">Visibility</legend>
    <label class="flex items-start gap-2"><input type="radio" bind:group={newKind} value="public" class="mt-1" /><span><span class="text-dark-text">Public</span><span class="block text-xs text-dark-text-muted">Anyone in the workspace can find and join it.</span></span></label>
    <label class="flex items-start gap-2"><input type="radio" bind:group={newKind} value="private" class="mt-1" /><span><span class="text-dark-text">Private</span><span class="block text-xs text-dark-text-muted">Only members can see it, including its messages.</span></span></label>
  </fieldset>
  <div class="space-y-1">
    <span class="text-xs text-dark-text-secondary">Members (optional)</span>
    <ChannelPicker {entries} selected={newMembers} onpick={(e) => {
      const i = newMembers.findIndex(m => m.kind === e.kind && m.id === e.id);
      newMembers = i >= 0 ? newMembers.filter((_, j) => j !== i) : [...newMembers, { kind: e.kind, id: e.id }];
    }} />
    <span class="text-[11px] text-dark-text-muted">Personal agents can only join your direct messages.</span>
  </div>
  <div class="flex justify-end gap-2 pt-1">
    <button type="button" onclick={onclose} class="border border-dark-border px-3 py-1.5 text-dark-text">Cancel</button>
    <button type="submit" disabled={creating || !newName.trim()} class="border border-accent bg-accent px-3 py-1.5 text-dark-base disabled:opacity-40">{creating ? 'Creating…' : 'Create channel'}</button>
  </div>
</form>
