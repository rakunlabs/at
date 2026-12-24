<script lang="ts">
  import { onMount } from 'svelte';
  import { Loader2, X } from 'lucide-svelte';

  interface Props { onpick: (emoji: string) => void; onclose: () => void }
  let { onpick, onclose }: Props = $props();

  let groups = $state<{ name: string; items: { emoji: string; name: string }[] }[]>([]);
  let failed = $state(false);
  let input: HTMLInputElement;
  let query = $state('');
  let group = $state(0);
  const shown = $derived.by(() => {
    const words = query.trim().toLowerCase().split(/\s+/).filter(Boolean);
    if (!words.length) return groups[group]?.items || [];
    return groups.flatMap(g => g.items).filter(e => words.every(w => e.name.includes(w))).slice(0, 120);
  });

  onMount(async () => {
    input.focus();
    try {
      const { EMOJI_GROUPS } = await import('@/lib/helper/emoji-data');
      groups = EMOJI_GROUPS.map(g => ({ name: g.name, items: g.items.map(i => { const at = i.indexOf(' '); return { emoji: i.slice(0, at), name: i.slice(at + 1).toLowerCase() }; }) }));
    } catch {
      failed = true;
    }
  });
</script>

<!-- svelte-ignore a11y_no_static_element_interactions -->
<div class="w-72 max-w-full border border-dark-border bg-dark-surface" onkeydown={(e) => { if (e.key === 'Escape') { e.stopPropagation(); onclose(); } }}>
  <div class="flex items-center border-b border-dark-border">
    <input bind:this={input} bind:value={query} placeholder="Find an emoji…" aria-label="Find an emoji" onkeydown={(e) => { if (e.key === 'Enter' && query && shown.length) { e.preventDefault(); onpick(shown[0].emoji); } }} class="h-8 min-w-0 flex-1 bg-transparent px-2 text-base text-dark-text outline-none sm:text-xs" />
    <button type="button" onclick={onclose} aria-label="Close emoji picker" class="flex size-8 items-center justify-center text-dark-text-muted hover:text-dark-text"><X size={12} /></button>
  </div>
  {#if !query.trim() && groups.length}
    <div class="flex border-b border-dark-border" role="group" aria-label="Emoji groups">
      {#each groups as g, i (g.name)}
        <button type="button" onclick={() => { group = i; }} aria-pressed={group === i} title={g.name} aria-label={g.name} class={['flex h-7 flex-1 items-center justify-center text-sm hover:bg-dark-elevated', group === i ? 'bg-dark-elevated' : 'opacity-60']}>{g.items[0].emoji}</button>
      {/each}
    </div>
  {/if}
  <div class="grid h-48 grid-cols-8 content-start overflow-y-auto p-1">
    {#each shown as e (e.emoji)}
      <button type="button" onclick={() => onpick(e.emoji)} title={e.name} aria-label={e.name} class="flex h-8 items-center justify-center text-lg hover:bg-dark-elevated focus-visible:outline-2 focus-visible:outline-accent">{e.emoji}</button>
    {:else}
      <p class="col-span-8 py-6 text-center text-xs text-dark-text-muted">{#if failed}Could not load the emoji.{:else if groups.length}No emoji matches.{:else}<Loader2 size={14} class="mx-auto animate-spin" />{/if}</p>
    {/each}
  </div>
</div>
