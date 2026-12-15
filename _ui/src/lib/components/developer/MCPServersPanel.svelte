<script lang="ts">
  import { onMount } from 'svelte';
  import { LoaderCircle, Pencil, Plug, Plus, RefreshCw, Trash2 } from 'lucide-svelte';
  import { addToast } from '@/lib/store/toast.svelte';
  import {
    deleteDeveloperMCPServer, listDeveloperMCPServers, saveDeveloperMCPServer, type DeveloperMCPServerStatus,
  } from '@/lib/api/developer-spaces';
  import {
    developerMCPFromForm, developerMCPSummary, developerMCPToForm, emptyDeveloperMCPForm, type DeveloperMCPForm,
  } from '@/lib/helper/developer-mcp';

  interface Props {
    /** The space ('' = the default one). */
    space: string;
    /** Servers the last tool discovery reported (with errors), if any. */
    reported?: DeveloperMCPServerStatus[];
    /** Called after a change so the caller can rediscover tools. */
    onchange?: () => void;
  }

  let { space, reported, onchange }: Props = $props();

  let servers = $state<DeveloperMCPServerStatus[]>([]);
  let loading = $state(true);
  let checking = $state(false);
  let editing = $state<DeveloperMCPForm | null>(null);
  let editingExisting = $state(false);
  let saving = $state(false);
  let formError = $state('');

  // Statuses from tool discovery are fresher than the plain list.
  const shown = $derived(servers.map(s => reported?.find(r => r.name === s.name) ?? s));

  async function load(check = false) {
    try {
      servers = await listDeveloperMCPServers(space, check);
    } catch (e: any) {
      if (check) addToast(e?.response?.data?.message || 'Could not reach the servers', 'alert');
    } finally {
      loading = false;
    }
  }

  onMount(() => { void load(); });

  async function check() {
    checking = true;
    await load(true);
    checking = false;
    onchange?.();
  }

  function startAdd() {
    editing = emptyDeveloperMCPForm();
    editingExisting = false;
    formError = '';
  }

  function startEdit(s: DeveloperMCPServerStatus) {
    editing = developerMCPToForm(s);
    editingExisting = true;
    formError = '';
  }

  async function save(event: SubmitEvent) {
    event.preventDefault();
    if (!editing || saving) return;
    let body;
    try {
      body = developerMCPFromForm(editing);
    } catch (e: any) {
      formError = e.message;
      return;
    }
    if (!editingExisting && servers.some(s => s.name === body.name) && !confirm(`Replace the server "${body.name}"?`)) return;
    saving = true;
    formError = '';
    try {
      servers = await saveDeveloperMCPServer(body, space, true);
      const saved = servers.find(s => s.name === body.name);
      if (saved?.error) {
        formError = `Saved, but it did not answer: ${saved.error}`;
      } else {
        addToast(`${body.name}: ${saved?.tools.length ?? 0} tools available in this chat.`, 'info');
        editing = null;
      }
      onchange?.();
    } catch (e: any) {
      formError = e?.response?.data?.message || 'Could not save the server';
    } finally {
      saving = false;
    }
  }

  async function remove(name: string) {
    if (!confirm(`Remove the MCP server "${name}" from this space? Its process is stopped; files are not touched.`)) return;
    try {
      servers = await deleteDeveloperMCPServer(name, space);
      onchange?.();
    } catch (e: any) {
      addToast(e?.response?.data?.message || 'Could not remove the server', 'alert');
    }
  }
</script>

<div role="group" aria-label="MCP servers in the space" class="space-y-2 border-t border-dark-border pt-3 text-xs">
  <div class="flex items-center gap-2">
    <Plug size={13} class="text-dark-text-muted" />
    <span class="font-medium text-dark-text">MCP servers in the space</span>
    <span class="flex-1"></span>
    {#if servers.length}
      <button type="button" onclick={check} disabled={checking} class="inline-flex items-center gap-1 px-1.5 py-0.5 text-dark-text-muted hover:text-dark-text hover:bg-dark-elevated disabled:opacity-50" title="Start or reach every server and list its tools">
        <RefreshCw size={12} class={checking ? 'animate-spin motion-reduce:animate-none' : ''} /> Check
      </button>
    {/if}
    <button type="button" onclick={startAdd} class="inline-flex items-center gap-1 px-1.5 py-0.5 text-dark-text-muted hover:text-dark-text hover:bg-dark-elevated"><Plus size={12} /> Add server</button>
  </div>
  <p class="text-dark-text-muted">
    The model gets their tools as <code class="font-mono">dev_mcp_&lt;name&gt;__&lt;tool&gt;</code>. AT starts a command server inside the space, or reaches one already listening on the space's own <code class="font-mono">127.0.0.1</code> — through the space, so no port is opened.
  </p>

  {#if loading}
    <p class="text-dark-text-muted"><LoaderCircle size={12} class="inline animate-spin motion-reduce:animate-none" /> Loading…</p>
  {:else if shown.length}
    <ul class="divide-y divide-dark-border border-y border-dark-border">
      {#each shown as s (s.name)}
        <li class="py-1.5">
          <div class="flex items-center gap-2">
            <span class={['size-2 shrink-0', s.error ? 'bg-red-500' : s.tools.length ? 'bg-green-500' : 'bg-dark-text-faint']} title={s.error ? 'Not answering' : s.tools.length ? 'Answering' : 'Not checked yet'}></span>
            <span class="font-medium text-dark-text">{s.name}</span>
            <span class="text-dark-text-faint">{s.transport}</span>
            <span class="flex-1"></span>
            <button type="button" onclick={() => startEdit(s)} class="p-1 text-dark-text-muted hover:text-dark-text hover:bg-dark-elevated" aria-label={`Edit ${s.name}`}><Pencil size={12} /></button>
            <button type="button" onclick={() => remove(s.name)} class="p-1 text-dark-text-muted hover:text-red-300 hover:bg-dark-elevated" aria-label={`Remove ${s.name}`}><Trash2 size={12} /></button>
          </div>
          <code class="block truncate font-mono text-dark-text-muted" title={developerMCPSummary(s)}>{developerMCPSummary(s)}</code>
          {#if s.error}
            <p role="alert" class="mt-0.5 text-red-400">{s.error}</p>
          {:else if s.tools.length}
            <p class="mt-0.5 text-dark-text-muted">{s.tools.length} tools: {s.tools.slice(0, 8).join(', ')}{s.tools.length > 8 ? '…' : ''}</p>
          {/if}
        </li>
      {/each}
    </ul>
  {:else if !editing}
    <p class="text-dark-text-faint">None yet.</p>
  {/if}

  {#if editing}
    <form class="space-y-2 border border-dark-border p-2" onsubmit={save}>
      <div class="flex flex-wrap items-end gap-2">
        <label class="w-36 text-dark-text-muted">Name
          <input bind:value={editing.name} disabled={editingExisting} required maxlength="24" placeholder="e.g. files" spellcheck="false" class="mt-1 block w-full border border-dark-border-subtle bg-dark-elevated px-2 py-1 font-mono text-sm text-dark-text disabled:opacity-60" />
        </label>
        <div role="radiogroup" aria-label="How AT reaches it" class="flex items-center gap-3 py-1.5 text-dark-text">
          <label class="flex items-center gap-1.5"><input type="radio" name="mcp-transport" checked={editing.transport === 'stdio'} onchange={() => (editing!.transport = 'stdio')} /> Command (stdio)</label>
          <label class="flex items-center gap-1.5"><input type="radio" name="mcp-transport" checked={editing.transport === 'http'} onchange={() => (editing!.transport = 'http')} /> Running server (HTTP)</label>
        </div>
      </div>
      {#if editing.transport === 'stdio'}
        <label class="block text-dark-text-muted">Command
          <input bind:value={editing.commandLine} required placeholder="npx -y @modelcontextprotocol/server-filesystem ." spellcheck="false" class="mt-1 block w-full border border-dark-border-subtle bg-dark-elevated px-2 py-1 font-mono text-sm text-dark-text" />
          <span class="mt-0.5 block">Runs in the space the way the terminal would, with your PATH (npx, uvx, ./server…).</span>
        </label>
        <div class="flex flex-wrap gap-2">
          <label class="w-40 text-dark-text-muted">Starts in project
            <input bind:value={editing.project} placeholder="(the whole space)" spellcheck="false" class="mt-1 block w-full border border-dark-border-subtle bg-dark-elevated px-2 py-1 font-mono text-sm text-dark-text" />
          </label>
          <label class="min-w-48 flex-1 text-dark-text-muted">Environment (KEY=value per line)
            <textarea bind:value={editing.env} rows="2" spellcheck="false" class="mt-1 block w-full border border-dark-border-subtle bg-dark-elevated px-2 py-1 font-mono text-sm text-dark-text"></textarea>
          </label>
        </div>
      {:else}
        <div class="flex flex-wrap gap-2">
          <label class="w-28 text-dark-text-muted">Port in the space
            <input bind:value={editing.port} required inputmode="numeric" placeholder="3000" class="mt-1 block w-full border border-dark-border-subtle bg-dark-elevated px-2 py-1 font-mono text-sm text-dark-text" />
          </label>
          <label class="w-32 text-dark-text-muted">Path
            <input bind:value={editing.path} placeholder="/mcp" spellcheck="false" class="mt-1 block w-full border border-dark-border-subtle bg-dark-elevated px-2 py-1 font-mono text-sm text-dark-text" />
          </label>
          <label class="min-w-48 flex-1 text-dark-text-muted">Headers (Header: value per line)
            <textarea bind:value={editing.headers} rows="2" spellcheck="false" class="mt-1 block w-full border border-dark-border-subtle bg-dark-elevated px-2 py-1 font-mono text-sm text-dark-text"></textarea>
            {#if editingExisting}<span class="mt-0.5 block">Stored values are hidden; leave a value empty to keep it.</span>{/if}
          </label>
        </div>
        <p class="text-dark-text-muted">Start the server yourself (terminal or a background command) so it listens on <code class="font-mono">127.0.0.1</code> inside the space.</p>
      {/if}
      {#if formError}<p role="alert" class="text-red-400">{formError}</p>{/if}
      <div class="flex gap-2">
        <button type="submit" disabled={saving} class="inline-flex items-center gap-1.5 bg-accent px-3 py-1 font-medium text-dark-base disabled:opacity-50">{#if saving}<LoaderCircle size={12} class="animate-spin motion-reduce:animate-none" />{/if}{saving ? 'Connecting…' : 'Save & connect'}</button>
        <button type="button" onclick={() => (editing = null)} class="px-2 py-1 text-dark-text-secondary hover:bg-dark-elevated">Cancel</button>
      </div>
    </form>
  {/if}
</div>
