<script lang="ts">
  import { onDestroy, onMount } from 'svelte';
  import PublishSpaceServer from './PublishSpaceServer.svelte';
  import { Copy, LoaderCircle, LogIn, LogOut, Monitor, Pencil, Plug, Plus, RefreshCw, Trash2 } from 'lucide-svelte';
  import { addToast } from '@/lib/store/toast.svelte';
  import {
    cancelDeveloperMCPSignIn, deleteDeveloperMCPServer, developerMCPSignInStatus, listDeveloperMCPServers, saveDeveloperMCPServer, signOutDeveloperMCP,
    startDeveloperMCPOAuth, startDeveloperMCPOAuthOnComputer, type DeveloperMCPServerStatus,
  } from '@/lib/api/developer-spaces';
  import { runMCPOAuthPopup } from '@/lib/api/connections';
  import { deploymentUrl } from '@/lib/helper/deployment-url';
  import {
    DEVELOPER_MCP_TRANSPORTS, developerMCPFromForm, developerMCPSummary, developerMCPToForm, emptyDeveloperMCPForm, type DeveloperMCPForm,
  } from '@/lib/helper/developer-mcp';

  interface Props {
    /** The space ('' = the default one). */
    space: string;
    template?: DeveloperMCPServerStatus;
    /** How the space is shown, e.g. "Laptop · my computer (offline)". */
    spaceLabel?: string;
    /** The space runs on a connected computer, which can open sign-ins itself. */
    machine?: boolean;
    /** Servers the last tool discovery reported (with errors), if any. */
    reported?: DeveloperMCPServerStatus[];
    /** Called after a change so the caller can rediscover tools. */
    onchange?: () => void;
  }

  let { space, spaceLabel = '', machine = false, reported, onchange, template }: Props = $props();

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
      addToast(e?.response?.data?.message || 'Could not reach the servers', 'alert');
    } finally {
      loading = false;
    }
  }

  onMount(() => {
    if (template) editing = developerMCPToForm(template);
    void load();
  });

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
        addToast(`${body.name}: ${saved?.tools.length ?? 0} tools available in this space.`, 'info');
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
    if (!confirm(`Remove the MCP server "${name}" from this space? Its process is stopped and your sign-in to it is forgotten; files are not touched.`)) return;
    try {
      servers = await deleteDeveloperMCPServer(name, space);
      onchange?.();
    } catch (e: any) {
      addToast(e?.response?.data?.message || 'Could not remove the server', 'alert');
    }
  }

  let signingIn = $state('');

  /** Opens the provider's sign-in page; must run from the click itself (popup). */
  function signIn(name: string) {
    signingIn = name;
    runMCPOAuthPopup(() => startDeveloperMCPOAuth(name, space))
      .then(async () => {
        addToast(`Signed in to ${name}.`, 'info');
        await load(true);
        onchange?.();
      })
      .catch((e: any) => addToast(e?.message || 'Sign-in failed', 'alert'))
      .finally(() => { signingIn = ''; });
  }

  /** A sign-in waiting on the computer's own browser. */
  let computerSignIn = $state<{ id: string; name: string; url: string; opened: boolean; openError: string } | null>(null);
  let signInPoll: AbortController | null = null;

  async function signInOnComputer(name: string) {
    signingIn = name;
    try {
      const started = await startDeveloperMCPOAuthOnComputer(name, space);
      computerSignIn = { id: started.sign_in_id, name, url: started.authorize_url, opened: started.opened, openError: started.open_error ?? '' };
      void pollComputerSignIn(started.sign_in_id);
    } catch (e: any) {
      addToast(e?.response?.data?.message || 'Could not start the sign-in on the computer', 'alert');
      signingIn = '';
    }
  }

  async function pollComputerSignIn(id: string) {
    signInPoll?.abort();
    const ctrl = new AbortController();
    signInPoll = ctrl;
    while (!ctrl.signal.aborted && computerSignIn?.id === id) {
      await new Promise(r => setTimeout(r, 1500));
      if (ctrl.signal.aborted || computerSignIn?.id !== id) return;
      try {
        const st = await developerMCPSignInStatus(id, ctrl.signal);
        if (st.status === 'waiting') continue;
        const name = computerSignIn.name;
        computerSignIn = null;
        signingIn = '';
        if (st.status === 'signed_in') {
          addToast(`Signed in to ${name} on the computer.`, 'info');
          await load(true);
          onchange?.();
        } else if (st.status === 'failed') {
          addToast(st.message || 'Sign-in failed', 'alert');
        }
        return;
      } catch (e: any) {
        if (ctrl.signal.aborted) return;
        if (e?.response?.status === 404) {
          computerSignIn = null;
          signingIn = '';
          addToast('The sign-in is no longer known to the server; start it again.', 'alert');
          return;
        }
      }
    }
  }

  async function cancelComputerSignIn() {
    const current = computerSignIn;
    computerSignIn = null;
    signingIn = '';
    signInPoll?.abort();
    if (current) await cancelDeveloperMCPSignIn(current.id).catch(() => {});
  }

  onDestroy(() => signInPoll?.abort());

  async function copySignInLink() {
    if (!computerSignIn) return;
    try {
      await navigator.clipboard.writeText(computerSignIn.url);
      addToast('Sign-in link copied. Open it in a browser on that computer.', 'info');
    } catch {
      addToast('Copy failed; select the link and copy it by hand.', 'alert');
    }
  }

  async function signOut(name: string) {
    if (!confirm(`Sign out of "${name}"? The model loses its tools until you sign in again.`)) return;
    try {
      servers = await signOutDeveloperMCP(name, space);
      onchange?.();
    } catch (e: any) {
      addToast(e?.response?.data?.message || 'Could not sign out', 'alert');
    }
  }
</script>

<div role="group" aria-label="MCP servers in the space" class="space-y-2 border-t border-dark-border pt-3 text-xs">
  <div class="flex items-center gap-2">
    <Plug size={13} class="text-dark-text-muted" />
    <span class="font-medium text-dark-text">MCP servers{#if spaceLabel} in <span class="text-[var(--oc-peach)]">{spaceLabel}</span>{:else} in the space{/if}</span>
    <span class="flex-1"></span>
    {#if servers.length}
      <button type="button" onclick={check} disabled={checking} class="inline-flex items-center gap-1 px-1.5 py-0.5 text-dark-text-muted hover:text-dark-text hover:bg-dark-elevated disabled:opacity-50" title="Start or reach every server and list its tools">
        <RefreshCw size={12} class={checking ? 'animate-spin motion-reduce:animate-none' : ''} /> Check
      </button>
    {/if}
    <button type="button" onclick={startAdd} class="inline-flex items-center gap-1 px-1.5 py-0.5 text-dark-text-muted hover:text-dark-text hover:bg-dark-elevated"><Plus size={12} /> Add server</button>
  </div>
  <p class="text-dark-text-muted">
    Each space keeps its own servers, so the same chat reaches different ones depending on the space (another computer can have its own). The model gets their tools as <code class="font-mono">dev_mcp_&lt;name&gt;__&lt;tool&gt;</code>. Every request goes through the space: a command runs inside it, a local port is its own <code class="font-mono">127.0.0.1</code>, and a URL is fetched from there with the space's network (LAN, VPN, proxy) — never from the AT server.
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
            <span class="text-dark-text-faint">{DEVELOPER_MCP_TRANSPORTS.find(t => t.id === s.transport)?.label ?? s.transport}</span>
            {#if s.auth_status}
              <span class={['truncate', s.auth_status.state === 'signed_in' ? 'text-[var(--oc-green)]' : 'text-[var(--oc-peach)]']}>
                {s.auth_status.state === 'signed_in' ? `signed in${s.auth_status.account ? ` · ${s.auth_status.account}` : ''}` : s.auth_status.state === 'reauth_required' ? 'sign in again' : 'not signed in'}
              </span>
            {/if}
            <span class="flex-1"></span>
            {#if s.auth_status}
              {#if s.auth_status.state === 'signed_in'}
                <button type="button" onclick={() => signOut(s.name)} class="p-1 text-dark-text-muted hover:text-dark-text hover:bg-dark-elevated" aria-label={`Sign out of ${s.name}`} title="Sign out"><LogOut size={12} /></button>
              {:else}
                <button type="button" onclick={() => signIn(s.name)} disabled={!!signingIn} class="inline-flex items-center gap-1 border border-accent px-1.5 py-0.5 text-accent hover:bg-dark-elevated disabled:opacity-50" title="Open the sign-in page here, in this browser">
                  {#if signingIn === s.name && !computerSignIn}<LoaderCircle size={12} class="animate-spin motion-reduce:animate-none" />{:else}<LogIn size={12} />{/if} Sign in
                </button>
                {#if machine}
                  <button type="button" onclick={() => signInOnComputer(s.name)} disabled={!!signingIn} class="inline-flex items-center gap-1 border border-dark-border-subtle px-1.5 py-0.5 text-dark-text-secondary hover:bg-dark-elevated disabled:opacity-50" title="Open the sign-in page in the computer's own browser, for sign-in pages only that computer can reach">
                    <Monitor size={12} /> On the computer
                  </button>
                {/if}
              {/if}
            {/if}
            <button type="button" onclick={() => startEdit(s)} class="p-1 text-dark-text-muted hover:text-dark-text hover:bg-dark-elevated" aria-label={`Edit ${s.name}`}><Pencil size={12} /></button>
            <button type="button" onclick={() => remove(s.name)} class="p-1 text-dark-text-muted hover:text-red-300 hover:bg-dark-elevated" aria-label={`Remove ${s.name}`}><Trash2 size={12} /></button>
          </div>
          <code class="block truncate font-mono text-dark-text-muted" title={developerMCPSummary(s)}>{developerMCPSummary(s)}</code>
          {#if computerSignIn?.name === s.name}
            <div role="status" class="mt-1 space-y-1 border border-dark-border p-2">
              <p class="text-dark-text">
                <LoaderCircle size={12} class="mr-1 inline animate-spin motion-reduce:animate-none" />
                {computerSignIn.opened ? 'The sign-in page is open in the browser of the computer. Finish it there; this updates by itself.' : `The computer could not open a browser${computerSignIn.openError ? ` (${computerSignIn.openError})` : ''}. Open this link in a browser on that computer:`}
              </p>
              <div class="flex items-center gap-1">
                <code class="min-w-0 flex-1 truncate font-mono text-dark-text-muted" title={computerSignIn.url}>{computerSignIn.url}</code>
                <button type="button" onclick={copySignInLink} class="inline-flex shrink-0 items-center gap-1 px-1.5 py-0.5 text-dark-text-muted hover:bg-dark-elevated hover:text-dark-text"><Copy size={12} /> Copy</button>
                <button type="button" onclick={cancelComputerSignIn} class="shrink-0 px-1.5 py-0.5 text-dark-text-muted hover:bg-dark-elevated hover:text-dark-text">Cancel</button>
              </div>
              <p class="text-dark-text-faint">The link only works on that computer: it returns to its own 127.0.0.1. Waits up to 10 minutes.</p>
            </div>
          {/if}
          {#if s.error && !(s.auth_status && s.auth_status.state !== 'signed_in')}
            <p role="alert" class="mt-0.5 text-red-400">{s.error}</p>
          {:else if s.auth_status && s.auth_status.state !== 'signed_in'}
            <p class="mt-0.5 text-dark-text-muted">Sign in to give the model its tools. <span class="text-dark-text-secondary">Sign in</span> opens the page in this browser{#if machine}; <span class="text-dark-text-secondary">On the computer</span> opens it in that computer's browser, for sign-in pages only it can reach{/if}. Everything else goes through the space.</p>
          {:else if s.tools.length}
            <p class="mt-0.5 text-dark-text-muted">{s.tools.length} tools: {s.tools.slice(0, 8).join(', ')}{s.tools.length > 8 ? '…' : ''}</p>
          {/if}
          <PublishSpaceServer {space} server={s} />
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
        <div role="radiogroup" aria-label="How AT reaches it" class="flex flex-wrap items-center gap-3 py-1.5 text-dark-text">
          {#each DEVELOPER_MCP_TRANSPORTS as t (t.id)}
            <label class="flex items-center gap-1.5" title={t.description}><input type="radio" name="mcp-transport" checked={editing.transport === t.id} onchange={() => (editing!.transport = t.id)} /> {t.label}</label>
          {/each}
        </div>
      </div>
      <p class="text-dark-text-muted">{DEVELOPER_MCP_TRANSPORTS.find(t => t.id === editing!.transport)?.description}</p>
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
      {:else if editing.transport === 'remote'}
        <div class="flex flex-wrap gap-2">
          <label class="min-w-64 flex-[2] text-dark-text-muted">URL
            <input bind:value={editing.url} required type="url" placeholder="https://mcp.example.com/mcp" spellcheck="false" class="mt-1 block w-full border border-dark-border-subtle bg-dark-elevated px-2 py-1 font-mono text-sm text-dark-text" />
          </label>
          <label class="min-w-48 flex-1 text-dark-text-muted">Headers (Header: value per line)
            <textarea bind:value={editing.headers} rows="2" spellcheck="false" placeholder={editing.oauth ? 'optional, not Authorization' : 'Authorization: Bearer …'} class="mt-1 block w-full border border-dark-border-subtle bg-dark-elevated px-2 py-1 font-mono text-sm text-dark-text"></textarea>
            {#if editingExisting}<span class="mt-0.5 block">Stored values are hidden; leave a value empty to keep it.</span>{/if}
          </label>
        </div>
        <label class="flex items-start gap-2 text-dark-text">
          <input type="checkbox" class="mt-0.5" bind:checked={editing.oauth} />
          <span>Sign in with OAuth <span class="text-dark-text-muted">— for servers that ask you to log in (GitHub, Linear, Atlassian…). After saving, press Sign in: the provider's page opens in a popup, and discovery, the token exchange and every refresh go through this space. The account is yours alone and is listed under Connections.</span></span>
        </label>
        {#if editing.oauth}
          <div class="flex flex-wrap gap-2">
            <label class="min-w-40 flex-1 text-dark-text-muted">Scopes (optional)
              <input bind:value={editing.scopes} placeholder="what the server advertises" spellcheck="false" class="mt-1 block w-full border border-dark-border-subtle bg-dark-elevated px-2 py-1 font-mono text-sm text-dark-text" />
            </label>
            <label class="min-w-40 flex-1 text-dark-text-muted">Client ID (optional)
              <input bind:value={editing.clientId} placeholder="registered automatically" spellcheck="false" class="mt-1 block w-full border border-dark-border-subtle bg-dark-elevated px-2 py-1 font-mono text-sm text-dark-text" />
            </label>
            <label class="min-w-56 flex-[2] text-dark-text-muted">Authorization server (optional)
              <input bind:value={editing.authorizationServer} placeholder="discovered from the server" spellcheck="false" class="mt-1 block w-full border border-dark-border-subtle bg-dark-elevated px-2 py-1 font-mono text-sm text-dark-text" />
            </label>
          </div>
          <p class="text-dark-text-faint">Leave the client ID empty when the server supports dynamic registration (most MCP servers do). A pre-registered client must be a public client with redirect URI <code class="font-mono">{deploymentUrl('api/v1/mcp/oauth/callback')}</code>.</p>
        {/if}
        <p class="text-dark-text-muted">For https the space needs CA certificates (<code class="font-mono">ca-certificates</code> on slim images). Proxy variables of the space apply.</p>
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
