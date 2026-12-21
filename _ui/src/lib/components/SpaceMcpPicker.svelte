<script lang="ts">
  import { onMount } from 'svelte';
  import { listDeveloperSpaces, listSpacePublications, type DeveloperSpace, type SpacePublication } from '@/lib/api/developer-spaces';
  import { FEATURE_DEVELOPER_SPACES } from '@/lib/api/features';
  import { isFeatureEnabled } from '@/lib/store/features.svelte';
  import { can } from '@/lib/store/workspace.svelte';
  import { isNativeAdmin } from '@/lib/store/auth.svelte';

  interface Props {
    personal: boolean;
    selected: string[];
    disabled?: boolean;
    onchange: (refs: string[]) => void;
  }
  let { personal, selected, disabled = false, onchange }: Props = $props();
  const available = $derived(isFeatureEnabled(FEATURE_DEVELOPER_SPACES) && (isNativeAdmin() || can('agents.execute')));
  let spaces = $state<DeveloperSpace[]>([]);
  let shared = $state<SpacePublication[]>([]);
  let error = $state('');
  let loading = $state(false);
  const choices = $derived([
    ...(personal ? spaces.flatMap(space => (space.config.mcp_servers ?? []).map(server => ({
      id: `${space.id}/${server.name}`, name: server.name, detail: `${space.name} · ${server.transport}`,
    }))) : []),
    ...shared.map(pub => ({ id: `shared:${pub.id}`, name: pub.name, detail: `Workspace · ${pub.tools?.map(t => t.name).join(', ')} · ${pub.mine ? 'You' : pub.owner}` })),
  ]);
  async function load() {
    if (!available) return;
    loading = true;
    error = '';
    const [own, publications] = await Promise.allSettled([listDeveloperSpaces(), listSpacePublications()]);
    if (own.status === 'fulfilled') spaces = own.value;
    if (publications.status === 'fulfilled') shared = publications.value.filter(p => p.kind === 'live');
    if ((personal && own.status === 'rejected') || publications.status === 'rejected') error = 'Some MCP servers could not be loaded.';
    loading = false;
  }
  onMount(() => { void load(); });
</script>

{#if available || selected.length}
  <fieldset class="mt-3 space-y-1 text-xs" disabled={disabled}>
    <legend class="mb-1 text-dark-text-muted">Developer Space MCPs</legend>
    {#if loading}<p>Loading…</p>{:else}
      {#if error}<p class="text-oc-peach">{error} <button type="button" class="underline" onclick={load}>Retry</button></p>{/if}
      {#each choices as item (item.id)}
        <label class="flex items-start gap-2 break-all">
          <input type="checkbox" class="mt-0.5" checked={selected.includes(item.id)} onchange={e => onchange(e.currentTarget.checked ? [...selected, item.id] : selected.filter(id => id !== item.id))} />
          <span>{item.name} <span class="text-dark-text-muted">{item.detail}</span></span>
        </label>
      {:else}
        {#if !error && available}<p class="text-dark-text-muted">No {personal ? 'personal or shared' : 'shared'} servers available.</p>{/if}
      {/each}
      {#each selected.filter(id => !choices.some(c => c.id === id)) as ref}
        <p class="break-all text-oc-peach">Unavailable: {ref} <button type="button" class="underline" onclick={() => onchange(selected.filter(id => id !== ref))}>Remove</button></p>
      {/each}
    {/if}
    <p class="text-dark-text-muted">{personal ? 'Personal servers run in your space.' : 'Only live workspace publications can be shared.'} Browser MCPs require an open Chat.</p>
  </fieldset>
{/if}
