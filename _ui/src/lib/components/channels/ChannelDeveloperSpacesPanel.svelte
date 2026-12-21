<script lang="ts">
  import { onMount } from 'svelte';
  import SpaceMcpPicker from '@/lib/components/SpaceMcpPicker.svelte';
  import { listMCPSets, type MCPSet } from '@/lib/api/mcp-sets';
  import { routeAllowed } from '@/lib/helper/navigation';
  import { routeFeatureEnabled } from '@/lib/helper/feature-routes';
  import { Loader2, TerminalSquare, X } from 'lucide-svelte';
  import { addToast } from '@/lib/store/toast.svelte';
  import { getChannelDeveloperSpaces, saveChannelDeveloperSpaces, type Channel } from '@/lib/api/channels';
  import { listDeveloperSpaces, type DeveloperSpace } from '@/lib/api/developer-spaces';
  import { attachedDeveloperSpaces } from '@/lib/helper/chat-developer';
  import { channelErrorMessage } from '@/lib/helper/channels';

  // Which of your own Developer Spaces agents use when they answer you in this
  // channel. Agents with Developer Space tools act as the person whose message
  // started the run, so each member chooses for themselves.
  interface Props {
    channel: Channel;
    onclose: () => void;
  }

  let { channel, onclose }: Props = $props();

  let spaces = $state<DeveloperSpace[]>([]);
  let primary = $state('');
  let extra = $state<string[]>([]);
  let mcp = $state<string[] | null>(null);
  let sets = $state<MCPSet[]>([]);
  let selectedSets = $state<string[]>([]);
  let loadFailed = $state(false);
  const canListSets = $derived(routeAllowed('/mcps') && routeFeatureEnabled('/mcps'));
  let loading = $state(true);
  let saving = $state(false);

  onMount(async () => {
    try {
      const [own, chosen] = await Promise.all([listDeveloperSpaces(), getChannelDeveloperSpaces(channel.id)]);
      spaces = own;
      primary = chosen.space;
      mcp = chosen.developer_mcp ?? null;
      selectedSets = chosen.mcp_sets ?? [];
      extra = attachedDeveloperSpaces(chosen.spaces, chosen.space, own);
      if (canListSets) {
        try { sets = (await listMCPSets({ _limit: 500 })).data ?? []; }
        catch { addToast('Could not load MCP sets', 'alert'); }
      }
    } catch (e) {
      loadFailed = true;
      addToast(channelErrorMessage(e, 'Could not load your Developer Spaces'), 'alert');
    } finally {
      loading = false;
    }
  });

  async function save(nextPrimary: string, nextExtra: string[], nextMcp: string[] | null = mcp, nextSets = selectedSets) {
    const previous = { primary, extra };
    primary = nextPrimary;
    extra = attachedDeveloperSpaces(nextExtra, nextPrimary, spaces);
    saving = true;
    try {
      const saved = await saveChannelDeveloperSpaces(channel.id, { space: primary, spaces: extra, developer_mcp: nextMcp, mcp_sets: nextSets });
      selectedSets = saved.mcp_sets ?? [];
      mcp = saved.developer_mcp ?? null;
      primary = saved.space;
      extra = saved.spaces;
    } catch (e) {
      ({ primary, extra } = previous);
      addToast(channelErrorMessage(e, 'Could not save your Developer Spaces'), 'alert');
    } finally {
      saving = false;
    }
  }

  const primaryId = $derived(primary || spaces.find(s => s.is_default)?.id || '');
</script>

<header class="flex h-11 shrink-0 items-center justify-between border-b border-dark-border px-3">
  <h2 class="flex items-center gap-1.5 text-sm font-medium text-dark-text"><TerminalSquare size={14} /> My spaces & MCPs</h2>
  <button onclick={onclose} aria-label="Close Developer Spaces" class="flex size-8 items-center justify-center text-dark-text-secondary hover:bg-dark-elevated"><X size={15} /></button>
</header>
<div class="min-h-0 flex-1 space-y-4 overflow-y-auto p-4 text-xs">
  <p class="text-dark-text-muted">Agents with Developer Space tools work in your own spaces when they answer you here. This choice is yours only; other members choose their own.</p>
  {#if loading}
    <div class="flex justify-center py-6"><Loader2 size={14} class="animate-spin text-dark-text-muted" /></div>
  {:else if loadFailed}
    <p role="alert" class="text-oc-peach">Could not load your selections. Reopen this panel to retry.</p>
  {:else}
    {#if canListSets || selectedSets.length}
      <fieldset disabled={saving} class="space-y-1">
        <legend>Additional MCP sets · AT server</legend>
        <p class="text-dark-text-muted">Agents answering you can use these sets alongside their own. Results may appear in this channel.</p>
        {#each sets as set (set.id)}
          <label class="flex gap-2"><input type="checkbox" checked={selectedSets.includes(set.name)} onchange={e => save(primary, extra, mcp, e.currentTarget.checked ? [...selectedSets, set.name] : selectedSets.filter(n => n !== set.name))} />{set.name} · {set.owner_user_id ? 'Personal' : 'Workspace'}</label>
        {/each}
        {#each selectedSets.filter(name => !sets.some(s => s.name === name)) as name}
          <button class="text-oc-peach" onclick={() => save(primary, extra, mcp, selectedSets.filter(n => n !== name))}>Remove unavailable set: {name}</button>
        {/each}
      </fieldset>
    {/if}
    <label class="block text-dark-text-muted">Main space
      <select value={primary} disabled={saving} onchange={e => save(e.currentTarget.value, extra)} class="mt-1 block w-full border border-dark-border-subtle bg-dark-elevated px-3 py-1.5 text-sm text-dark-text">
        {#each spaces as s (s.id)}
          <option value={s.is_default ? '' : s.id}>{s.name}{s.kind === 'machine' ? ' (my computer)' : ''}{s.is_default ? ' — default' : ''}</option>
        {/each}
      </select>
    </label>
    {#if spaces.length > 1}
      <fieldset>
        <legend class="text-dark-text-muted">Also let agents work in</legend>
        <div class="mt-1 space-y-1">
          {#each spaces.filter(s => s.id !== primaryId) as s (s.id)}
            <label class="flex items-center gap-1.5 text-dark-text-secondary">
              <input type="checkbox" disabled={saving} checked={extra.includes(s.id)} onchange={e => save(primary, e.currentTarget.checked ? [...extra, s.id] : extra.filter(id => id !== s.id))} />
              {s.name}{s.kind === 'machine' ? ' (my computer)' : ''}
            </label>
          {/each}
        </div>
        <p class="mt-1 text-dark-text-muted">Every shell command still asks you with a card.</p>
      </fieldset>
    {/if}
    <div class="border-t border-dark-border pt-3">
      <label class="flex items-start gap-2"><input type="checkbox" disabled={saving} checked={mcp !== null} onchange={e => save(primary, extra, e.currentTarget.checked ? [] : null)} />Choose MCP servers for my messages</label>
      <p class="mt-1 text-dark-text-muted">{mcp === null ? 'Use each agent’s space MCP selection, or all attached servers for agents with Developer Space tools.' : 'Replaces the space MCP selection for agents answering you here. Tool results may appear in the channel.'}</p>
      {#if mcp !== null}<SpaceMcpPicker personal selected={mcp} disabled={saving} onchange={refs => save(primary, extra, refs)} />{/if}
    </div>
    <a href="#/developer-spaces" class="inline-block text-accent underline-offset-2 hover:underline">Manage spaces</a>
  {/if}
</div>
