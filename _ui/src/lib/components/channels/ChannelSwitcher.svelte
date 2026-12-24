<script lang="ts" module>
  export interface SwitcherItem { key: string; label: string; unread: number; kind: 'public' | 'private' | 'dm' | 'user' | 'agent'; id: string }
</script>

<script lang="ts">
  import { onMount } from 'svelte';
  import { Bot, Hash, Lock, MessageSquare, Users } from 'lucide-svelte';
  import { filterSwitcher } from '@/lib/helper/channels';

  // Ctrl+K: jump to a conversation, or start one with a person or agent.
  interface Props { items: SwitcherItem[]; onpick: (item: SwitcherItem) => void; onclose: () => void }
  let { items, onpick, onclose }: Props = $props();
  let query = $state('');
  let index = $state(0);
  let input: HTMLInputElement;
  // The autofocus attribute does nothing while another field has focus. The
  // field left behind gets it back unless picking moved on.
  onMount(() => {
    const before = document.activeElement as HTMLElement | null;
    input.focus();
    return () => before?.isConnected && before.focus();
  });
  const shown = $derived(filterSwitcher(items, query));
  const icons = { public: Hash, private: Lock, dm: MessageSquare, user: Users, agent: Bot };

  function keydown(e: KeyboardEvent) {
    if (e.key === 'Escape') { e.preventDefault(); onclose(); return; }
    if (!shown.length || e.isComposing) return;
    if (e.key === 'ArrowDown') { e.preventDefault(); index = (index + 1) % shown.length; }
    else if (e.key === 'ArrowUp') { e.preventDefault(); index = (index - 1 + shown.length) % shown.length; }
    else if (e.key === 'Enter') { e.preventDefault(); onpick(shown[Math.min(index, shown.length - 1)]); }
  }
</script>

<div class="fixed inset-0 z-50 flex items-start justify-center bg-black/60 p-4 pt-[12vh]" role="presentation" onclick={(e) => { if (e.target === e.currentTarget) onclose(); }}>
  <div role="dialog" aria-modal="true" aria-label="Go to a conversation" class="w-full max-w-md border border-dark-border bg-dark-surface">
    <input bind:this={input} bind:value={query} role="combobox" aria-expanded="true" aria-controls="channel-switcher-list" aria-activedescendant={shown.length ? `channel-switch-${Math.min(index, shown.length - 1)}` : undefined} oninput={() => { index = 0; }} onkeydown={keydown} placeholder="Go to a channel, person or agent…" aria-label="Go to a channel, person or agent" class="h-11 w-full border-b border-dark-border bg-transparent px-3 text-base text-dark-text outline-none sm:text-sm" />
    <ul id="channel-switcher-list" role="listbox" class="max-h-80 overflow-y-auto py-1">
      {#each shown as item, i (item.key)}
        {@const Icon = icons[item.kind]}
        <li id={`channel-switch-${i}`} role="option" aria-selected={i === index}>
          <button type="button" tabindex="-1" onclick={() => onpick(item)} onmouseenter={() => { index = i; }} class={['flex w-full items-center gap-2 px-3 py-1.5 text-left text-sm', i === index ? 'bg-dark-elevated text-dark-text' : 'text-dark-text-secondary']}>
            <Icon size={14} class="shrink-0" /><span class="min-w-0 flex-1 truncate">{item.label}</span>
            {#if item.unread}<span class="bg-accent px-1 text-[10px] font-semibold text-dark-base">{item.unread > 99 ? '99+' : item.unread}</span>
            {:else if item.kind === 'user' || item.kind === 'agent'}<span class="text-[11px] text-dark-text-muted">new message</span>{/if}
          </button>
        </li>
      {:else}
        <li class="px-3 py-4 text-center text-xs text-dark-text-muted">Nothing matches.</li>
      {/each}
    </ul>
  </div>
</div>
