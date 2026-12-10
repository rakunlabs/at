<script lang="ts">
  import { storeNavbar, storeInfo } from '@/lib/store/store.svelte';
  import { getInfo } from '@/lib/api/gateway';
  import { ChevronLeft, Menu, PanelLeft, PanelRight } from 'lucide-svelte';
  import AccountMenu from './AccountMenu.svelte';
  import { workspaceState } from '../store/workspace.svelte';
  import { workspaceTransport, switchWorkspace } from '../api/transport';
  import { isFeatureEnabled } from '../store/features.svelte';
  import { FEATURE_WORKSPACE_MANAGEMENT } from '../api/features';
  let workspaceError = $state('');
  // Single-workspace mode pins every request to Default, so a switcher would
  // only offer the workspace already in use.
  let maySwitch = $derived(isFeatureEnabled(FEATURE_WORKSPACE_MANAGEMENT));

  interface Props { onlogout?: () => Promise<void>; loggingOut?: boolean }
  let { onlogout, loggingOut = false }: Props = $props();

  $effect(() => {
    getInfo().then((info) => {
      storeInfo.name = info.name || 'AT';
      storeInfo.version = info.version || '';
      storeInfo.commit = info.commit || '';
      storeInfo.build_date = info.build_date || '';
      storeInfo.user = info.user || '';
      storeInfo.store_type = info.store_type || '';
      storeInfo.workspace_root = info.workspace_root || '';
      storeInfo.assets_root = info.assets_root || '';
    }).catch(() => {});
  });
</script>

<div class="app-navbar min-h-9 min-w-0 max-w-full bg-dark-base border-b border-dark-border flex items-stretch">
  <button
    aria-label="Toggle navigation"
    aria-expanded={storeNavbar.sideBarOpen}
    class="inline-flex shrink-0 items-center justify-center py-2 px-2 hover:bg-dark-elevated text-dark-text-muted hover:text-dark-text focus-visible:outline-2 focus-visible:outline-accent"
    onclick={() => (storeNavbar.sideBarOpen = !storeNavbar.sideBarOpen)}
  >
    {#if storeNavbar.sideBarOpen}
      <ChevronLeft size={16} />
    {:else}
      <Menu size={16} />
    {/if}
  </button>
  {#if storeNavbar.chatPanels}
    <button
      aria-label={storeNavbar.chatPanels.conversationsOpen ? 'Hide chats sidebar' : 'Show chats sidebar'}
      aria-expanded={storeNavbar.chatPanels.conversationsOpen}
      title="Chats (ctrl+b)"
      class={['inline-flex min-h-11 min-w-11 sm:min-h-0 sm:min-w-8 shrink-0 items-center justify-center hover:bg-dark-elevated focus-visible:outline-2 focus-visible:outline-accent', storeNavbar.chatPanels.conversationsOpen ? 'text-oc-peach' : 'text-dark-text-muted hover:text-dark-text']}
      onclick={() => storeNavbar.chatPanels?.toggleConversations()}
    ><PanelLeft size={16} /></button>
  {/if}
  <span class="ml-2 min-w-0 flex-1 self-center truncate text-sm font-medium text-dark-text">
    {storeNavbar.title}
  </span>

  <div class="ml-auto flex shrink-0 items-stretch gap-1 sm:gap-4">
    {#if maySwitch && workspaceState.items.length}<label class="flex items-stretch text-xs"><span class="sr-only">Workspace</span><select aria-label="Workspace" value={workspaceTransport.selected} class="max-w-32 sm:max-w-56 border-l border-r border-dark-border bg-dark-base px-2 py-1" onchange={async e => { try { await switchWorkspace(e.currentTarget.value); } catch { workspaceError = 'Could not switch workspaces. Check your access and browser storage.'; } }}>
      {#each workspaceState.items.filter(w => !w.archived) as workspace}<option value={workspace.id}>{workspace.name}</option>{/each}
    </select></label>{/if}
    {#if workspaceError}<span role="alert" class="settings-error self-center">{workspaceError}</span>{/if}
    <div class="flex items-stretch">
      {#if storeNavbar.chatPanels}
        <button
          aria-label={storeNavbar.chatPanels.sessionOpen ? 'Hide session sidebar' : 'Show session sidebar'}
          aria-expanded={storeNavbar.chatPanels.sessionOpen}
          title="Session (ctrl+.)"
          class={['inline-flex min-h-11 min-w-11 sm:min-h-0 sm:min-w-8 shrink-0 items-center justify-center hover:bg-dark-elevated focus-visible:outline-2 focus-visible:outline-accent', storeNavbar.chatPanels.sessionOpen ? 'text-oc-peach' : 'text-dark-text-muted hover:text-dark-text']}
          onclick={() => storeNavbar.chatPanels?.toggleSession()}
        ><PanelRight size={16} /></button>
      {/if}
      <AccountMenu {onlogout} {loggingOut} />
    </div>
  </div>
</div>
