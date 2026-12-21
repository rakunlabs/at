<script lang="ts">
  import { publishSpaceServer, type DeveloperMCPServer, type DeveloperMCPServerStatus } from '@/lib/api/developer-spaces';
  import { addToast } from '@/lib/store/toast.svelte';
  let { space, server }: { space: string; server: DeveloperMCPServerStatus } = $props();
  let kind = $state<'template' | 'live'>('template');
  let selected = $state<string[]>([]);
  let busy = $state(false);
  let open = $state(false);
  const template = $derived<DeveloperMCPServer>({
    name: server.name, transport: server.transport, command: server.command, args: server.args,
    port: server.port, project: server.project, path: server.path?.split('?')[0], url: server.url?.split('?')[0],
  });
  async function publish() {
    busy = true;
    try {
      await publishSpaceServer(space, server.name, kind, selected, kind === 'template' ? template : undefined);
      addToast('Published in Workspace MCPs', 'info');
      open = false;
      selected = [];
    } catch (e: any) { addToast(e?.response?.data?.message || 'Could not publish', 'alert'); }
    finally { busy = false; }
  }
</script>

<details bind:open class="mt-1 text-xs">
  <summary class="cursor-pointer text-accent">Share with workspace</summary>
  <div class="mt-2 space-y-2 border border-dark-border p-3">
    <select aria-label="Sharing mode" class="bg-dark-elevated p-1" bind:value={kind}>
      <option value="template">Installation template</option>
      <option value="live" disabled={!!server.auth}>Live service{server.auth ? ' (personal OAuth unavailable)' : ''}</option>
    </select>
    {#if kind === 'template'}
      <p>Members can install this in their own space. Check the command, arguments and paths for secrets. Only the following fields will be shared:</p>
      <pre class="whitespace-pre-wrap break-all text-dark-text-secondary">{JSON.stringify(template, null, 2)}</pre>
    {:else}
      <p>Workspace members can call the selected tools in your space using this server’s credentials. Review what each tool can access. Revoke access in Workspace MCPs.</p>
      {#each server.tools as tool}
        <label class="flex gap-2"><input type="checkbox" bind:group={selected} value={tool} />{tool}</label>
      {:else}<p>Click Check above to load this server’s tools first.</p>{/each}
    {/if}
    <button class="border border-accent px-3 py-1 text-accent disabled:opacity-50" disabled={busy || (kind === 'live' && (!selected.length || !!server.auth))} onclick={publish}>{kind === 'live' ? 'Share selected tools' : 'Publish template'}</button>
  </div>
</details>
