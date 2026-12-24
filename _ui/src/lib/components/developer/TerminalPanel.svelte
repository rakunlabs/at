<script lang="ts">
  import { ChevronDown, ChevronUp, Maximize2, Minimize2, Plus, RotateCw, TerminalSquare, X } from 'lucide-svelte';
  import HostTerminal from '@/lib/components/HostTerminal.svelte';
  import { developerTerminalURL } from '@/lib/api/developer-spaces';
  import type { DeveloperTerminalTab } from '@/lib/helper/developer-space';

  interface Props {
    tabs: DeveloperTerminalTab[];
    active: string;
    onselect: (id: string) => void;
    onclose: (id: string) => void;
    onnew: () => void;
    onreconnect: (id: string) => void;
    minimized?: boolean;
    ontoggleminimize?: () => void;
    maximized?: boolean;
    ontogglemaximize?: () => void;
  }
  let { tabs, active, onselect, onclose, onnew, onreconnect, minimized = false, ontoggleminimize, maximized = false, ontogglemaximize }: Props = $props();
  let statuses = $state<Record<string, { status: string; message: string }>>({});
  // A soft keyboard has no Esc, Ctrl or arrows, which full-screen programs need.
  const touchOnly = window.matchMedia('(pointer: coarse)').matches;
  const maximizeLabel = $derived(maximized ? 'Exit full screen' : 'Full screen terminal');
  const panelButton = 'shrink-0 p-1 text-dark-text-muted hover:bg-dark-elevated hover:text-dark-text pointer-coarse:p-2';
</script>

<div data-terminal-panel class="flex h-full min-h-0 flex-col bg-[#1e1e1e]">
  <div class="flex h-8 shrink-0 items-center gap-0.5 border-b border-dark-border bg-dark-surface px-1 text-xs">
    <!-- Only the tabs scroll, so many of them never push the panel controls away. -->
    <div class="flex min-w-0 flex-1 items-center gap-0.5 overflow-x-auto">
    {#each tabs as tab, index (tab.id)}
      {@const state = statuses[tab.id]?.status}
      <div class={['group flex h-7 shrink-0 items-center gap-1 pl-2 pr-1', tab.id === active ? 'bg-dark-base text-dark-text' : 'text-dark-text-muted hover:bg-dark-elevated']}>
        <button type="button" class="inline-flex items-center gap-1.5" onclick={() => { onselect(tab.id); if (minimized) ontoggleminimize?.(); }} title={`/workspace${tab.cwd ? `/${tab.cwd}` : ''}`}>
          <TerminalSquare size={12} class={state === 'connected' ? 'text-green-600' : state === 'error' || state === 'disconnected' ? 'text-red-500' : ''} />
          <span class="max-w-40 truncate">{tab.cwd || 'workspace'} {tabs.length > 1 ? index + 1 : ''}</span>
        </button>
        <button type="button" class="p-0.5 opacity-60 hover:opacity-100" onclick={() => onclose(tab.id)} aria-label="Close terminal"><X size={12} /></button>
      </div>
    {/each}
    <button type="button" onclick={onnew} class={['ml-1', panelButton]} title="New terminal in the current project" aria-label="New terminal"><Plus size={13} /></button>
    </div>
    {#if statuses[active] && statuses[active].status !== 'connected' && statuses[active].status !== 'connecting'}
      <span class="max-w-[40%] truncate px-2 text-dark-text-muted" title={statuses[active].message}>{statuses[active].message}</span>
      <button type="button" onclick={() => onreconnect(active)} class="inline-flex shrink-0 items-center gap-1 px-2 py-0.5 text-dark-text-secondary hover:bg-dark-elevated"><RotateCw size={12} /> Reconnect</button>
    {/if}
    {#if ontogglemaximize && tabs.length}
      <!-- Keeping the press from moving focus leaves the shell ready for typing. -->
      <button type="button" onmousedown={event => event.preventDefault()} onclick={ontogglemaximize} class={panelButton} title={touchOnly ? maximizeLabel : `${maximizeLabel} (Ctrl/Cmd + Shift + F)`} aria-label={maximizeLabel}>
        {#if maximized}<Minimize2 size={14} />{:else}<Maximize2 size={14} />{/if}
      </button>
    {/if}
    {#if ontoggleminimize && !maximized}
      <button type="button" onclick={ontoggleminimize} class={panelButton} title={minimized ? 'Restore terminal' : 'Minimize terminal'} aria-label={minimized ? 'Restore terminal' : 'Minimize terminal'} aria-expanded={!minimized}>
        {#if minimized}<ChevronUp size={14} />{:else}<ChevronDown size={14} />{/if}
      </button>
    {/if}
  </div>
  <div class="relative min-h-0 flex-1">
    {#each tabs as tab (tab.id)}
      <div class={['absolute inset-0', tab.id === active ? '' : 'invisible']}>
        {#key tab.generation}
          <HostTerminal id={tab.id} socketUrl={developerTerminalURL(tab.cwd)} persistentShell={false} keyBar={touchOnly} onstatus={(status, message) => { statuses = { ...statuses, [tab.id]: { status, message } }; }} />
        {/key}
      </div>
    {:else}
      <div class="flex h-full items-center justify-center">
        <button type="button" onclick={onnew} class="inline-flex items-center gap-2 border border-dark-text-faint px-3 py-1.5 text-xs text-dark-text-muted hover:bg-dark-surface/5"><Plus size={13} /> Open a terminal</button>
      </div>
    {/each}
  </div>
</div>
