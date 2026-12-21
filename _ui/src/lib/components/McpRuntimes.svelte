<script lang="ts">
  import { onMount } from 'svelte';
  import { FEATURE_CHAT_LOCAL_MCP, FEATURE_DEVELOPER_SPACES } from '@/lib/api/features';
  import { isFeatureEnabled } from '@/lib/store/features.svelte';
  import { isNativeAdmin } from '@/lib/store/auth.svelte';
  import { can } from '@/lib/store/workspace.svelte';
  import { listDeveloperSpaces, listSpacePublications, unpublishSpaceServer, type SpacePublication, type DeveloperSpace } from '@/lib/api/developer-spaces';
  import { deleteWorkspaceLocalMCPServer, isWorkspaceLocalMCP, listLocalMCPServers, listWorkspaceLocalMCPServers, saveLocalMCPServers, type LocalMCPServer } from '@/lib/api/local-mcp';
  import { revokeLocalMCP } from '@/lib/helper/local-mcp';
  import LocalMCPServerEditor from './playground/LocalMCPServerEditor.svelte';
  import MCPServersPanel from './developer/MCPServersPanel.svelte';

  let { workspace }: { workspace: boolean } = $props();
  const browser = $derived(isFeatureEnabled(FEATURE_CHAT_LOCAL_MCP) && (isNativeAdmin() || can('models.use')));
  const developer = $derived(isFeatureEnabled(FEATURE_DEVELOPER_SPACES) && (isNativeAdmin() || can('agents.execute')));
  let servers = $state<LocalMCPServer[]>([]);
  const visible = $derived(servers.filter(s => isWorkspaceLocalMCP(s) === workspace));
  let editing = $state<LocalMCPServer | 'new' | null>(null);
  let copying = $state<LocalMCPServer | undefined>();
  let spaces = $state<DeveloperSpace[]>([]);
  let selected = $state('');
  let publications = $state<SpacePublication[]>([]);
  let installing = $state<SpacePublication | null>(null);
  const space = $derived(spaces.find(s => s.id === selected));
  let localError = $state('');
  let spaceError = $state('');
  let busy = $state(true);

  async function loadLocal() {
    busy = true;
    localError = '';
    try {
      const [personal, shared] = await Promise.all([listLocalMCPServers(), listWorkspaceLocalMCPServers()]);
      servers = [...personal, ...shared];
    } catch (e: any) {
      localError = e?.response?.data?.message || 'Could not load browser servers';
    } finally { busy = false; }
  }

  async function loadSpaces() {
    spaceError = '';
    try {
      spaces = await listDeveloperSpaces();
      if (workspace) publications = await listSpacePublications();
      selected = spaces.find(s => s.is_default)?.id ?? spaces[0]?.id ?? '';
    } catch (e: any) { spaceError = e?.response?.data?.message || 'Could not load Developer Spaces'; }
  }

  onMount(() => {
    if (browser) void loadLocal();
    if (developer) void loadSpaces();
  });

  async function revoke(pub: SpacePublication) {
    if (!confirm(`Remove ${pub.name} (${pub.kind}) from the workspace?`)) return;
    try {
      await unpublishSpaceServer(pub.id);
      publications = publications.filter(p => p.id !== pub.id);
      if (installing?.id === pub.id) installing = null;
    } catch { spaceError = 'Could not remove publication'; }
  }

  async function remove(server: LocalMCPServer) {
    if (!confirm(`Remove ${server.name}${workspace ? ' for the whole workspace' : ''}?`)) return;
    busy = true;
    try {
      if (workspace) await deleteWorkspaceLocalMCPServer(server.id);
      else await saveLocalMCPServers(servers.filter(s => s.id !== server.id));
      servers = servers.filter(s => s.id !== server.id);
      revokeLocalMCP(server.id, localStorage);
    } catch (e: any) { localError = e?.response?.data?.message || 'Could not remove server'; }
    finally { busy = false; }
  }
</script>

{#if browser}
  <details class="mb-3 border border-dark-border text-xs">
    <summary class="cursor-pointer px-4 py-3">Browser · Local MCPs ({visible.length})</summary>
    <div class="space-y-2 border-t border-dark-border p-4">
      <p class="text-dark-text-muted">Runs in each member’s browser. Sign in and approve tools on this device in Chats → Tools.</p>
      {#if localError}
        <p role="alert" class="text-oc-red">{localError} <button class="underline" onclick={loadLocal}>Retry</button></p>
      {:else if busy}Loading…
      {:else if editing}
        {#if copying}<p>New {workspace ? 'personal' : 'workspace'} copy. Headers, query parameters and sign-in details are omitted. Check the URL before saving.</p>{/if}
        <LocalMCPServerEditor {workspace} {servers} template={copying} server={editing === 'new' ? undefined : editing}
          onsaved={next => { servers = next; editing = null; copying = undefined; }} oncancel={() => { editing = null; copying = undefined; }} />
      {:else}
        {#each visible as server (server.id)}
          <div class="flex flex-wrap items-center gap-3 border-b border-dark-border-subtle py-2">
            <span>{server.name}</span><span class="min-w-0 flex-1 truncate text-dark-text-muted">{server.url}</span>
            {#if server.auth}OAuth{/if}
            <button class="text-accent" onclick={() => { copying = server; editing = 'new'; }}>{workspace ? 'Copy to My MCPs' : 'Share as template'}</button>
            {#if !workspace || server.can_edit}
              <button class="text-accent" onclick={() => editing = server}>Edit</button>
              <button class="text-dark-text-muted hover:text-oc-red" onclick={() => remove(server)}>Remove</button>
            {/if}
          </div>
        {/each}
        <button class="border border-dark-border px-3 py-1.5 hover:bg-dark-elevated" onclick={() => editing = 'new'}>Add browser server</button>
      {/if}
    </div>
  </details>
{/if}
{#if developer}
  <details class="mb-3 border border-dark-border text-xs">
    <summary class="cursor-pointer px-4 py-3">Developer Space MCPs</summary>
    <div class="space-y-3 border-t border-dark-border p-4">
      {#if spaceError}<p role="alert" class="text-oc-red">{spaceError} <button onclick={loadSpaces}>Retry</button></p>
      {:else}
        {#if workspace}
          {#each publications as pub (pub.id)}
            <div class="space-y-2 border-b border-dark-border py-2">
              <div class="flex flex-wrap gap-3">
                <span>{pub.name} · {pub.kind === 'live' ? 'Live service' : 'Template'}</span>
                <span class="text-dark-text-muted">{pub.mine ? 'You' : pub.owner}</span>
                {#if pub.template}<button class="text-accent" onclick={() => installing = pub}>Review & install</button>{/if}
                {#if pub.mine}<button class="text-oc-red" onclick={() => revoke(pub)}>Remove</button>{/if}
              </div>
              {#if pub.tools}<p class="text-dark-text-muted">{pub.tools.map(t => t.name).join(', ')}</p>{/if}
            </div>
          {:else}<p>Publish a template or share selected tools from My MCPs → Developer Space MCPs.</p>{/each}
          {#if installing}<p>Review {installing.name} before saving. Commands run in your space. <button class="underline" onclick={() => installing = null}>Cancel</button></p>{/if}
        {/if}
        {#if space && (!workspace || installing)}
        <label>Run in <select class="border border-dark-border bg-dark-elevated px-2 py-1" bind:value={selected}>
          {#each spaces as s}<option value={s.id}>{s.name} · {s.kind === 'machine' ? 'Computer' : 'Container'}</option>{/each}
        </select></label>
        {#key space.id + installing?.id}<MCPServersPanel space={space.id} spaceLabel={space.name} machine={space.kind === 'machine'} template={installing?.template ? { ...installing.template, tools: [] } : undefined} />{/key}
        {/if}
      {/if}
    </div>
  </details>
{/if}
