<script lang="ts">
  import { storeNavbar } from '@/lib/store/store.svelte';
  import { addToast } from '@/lib/store/toast.svelte';
  import {
    listNodeConfigs,
    createNodeConfig,
    updateNodeConfig,
    deleteNodeConfig,
    testNodeConfig,
    type NodeConfig,
  } from '@/lib/api/node-configs';
  import { formatDate } from '@/lib/helper/format';
  import { toggleSort, buildSortParam } from '@/lib/helper/sort';
  import DataTable from '@/lib/components/DataTable.svelte';
  import SortableHeader, { type SortEntry } from '@/lib/components/SortableHeader.svelte';
  import { Settings, Plus, Pencil, Send, Trash2, X, Save, RefreshCw, Eye, EyeOff } from 'lucide-svelte';

  storeNavbar.title = 'Node Configs';

  // ─── State ───

  let configs = $state<NodeConfig[]>([]);
  let loading = $state(true);
  
  // Pagination
  let offset = $state(0);
  let limit = $state(25);
  let total = $state(0);

  // Search & Sort
  let searchQuery = $state('');
  let sorts = $state<SortEntry[]>([]);

  let showForm = $state(false);
  let editingId = $state<string | null>(null);
  let deleteConfirm = $state<string | null>(null);

  // Form fields
  let formName = $state('');
  let formType = $state('email');

  // Email config fields
  let formProvider = $state<'smtp' | 'nightmail'>('smtp');
  let formBaseURL = $state('');
  let formAPIKey = $state('');
  let formHasStoredKey = $state(false);
  let formFromName = $state('');
  let formAllowAgents = $state(false);
  let formRecipients = $state('');
  let testing = $state<{ id: string; to: string; busy: boolean; message: string; ok: boolean } | null>(null);
  let formHost = $state('');
  let formPort = $state(587);
  let formUsername = $state('');
  let formPassword = $state('');
  let formFrom = $state('');
  let formTls = $state(false);
  let formNoTls = $state(false);
  let formInsecureSkipVerify = $state(false);
  let formProxy = $state('');
  let formShowPassword = $state(false);
  let formHasStoredPassword = $state(false);
  let saving = $state(false);

  // ─── Load ───

  async function load() {
    loading = true;
    try {
      const params: any = { _offset: offset, _limit: limit };
      if (searchQuery) params['name[like]'] = `%${searchQuery}%`;
      const sortParam = buildSortParam(sorts);
      if (sortParam) params._sort = sortParam;
      const res = await listNodeConfigs(params);
      configs = res.data || [];
      total = res.meta?.total || 0;
    } catch (e: any) {
      addToast(e?.response?.data?.message || 'Failed to load node configs', 'alert');
    } finally {
      loading = false;
    }
  }

  function handleSearch(value: string) {
    searchQuery = value;
    offset = 0;
    load();
  }

  function handleSort(field: string, multiSort: boolean) {
    sorts = toggleSort(sorts, field, multiSort);
    offset = 0;
    load();
  }

  load();

  // ─── Form ───

  function resetForm() {
    formName = '';
    formType = 'email';
    formProvider = 'smtp';
    formBaseURL = formAPIKey = formFromName = formRecipients = '';
    formHasStoredKey = formAllowAgents = false;
    formHost = '';
    formPort = 587;
    formUsername = '';
    formPassword = '';
    formFrom = '';
    formTls = false;
    formNoTls = false;
    formInsecureSkipVerify = false;
    formProxy = '';
    formShowPassword = false;
    formHasStoredPassword = false;
    editingId = null;
    showForm = false;
  }

  function openCreate() {
    resetForm();
    showForm = true;
  }

  function openEdit(config: NodeConfig) {
    resetForm();
    editingId = config.id;
    formName = config.name;
    formType = config.type;

    try {
      const data = JSON.parse(config.data);
      if (config.type === 'email') {
        formProvider = data.provider === 'nightmail' ? 'nightmail' : 'smtp';
        formBaseURL = data.base_url || '';
        formHasStoredKey = !!data.api_key;
        formFromName = data.from_name || '';
        formAllowAgents = data.allow_agents === true;
        formRecipients = (data.allowed_recipients || []).join('\n');
        formHost = data.host || '';
        formPort = data.port || 587;
        formUsername = data.username || '';
        formFrom = data.from || '';
        formTls = data.tls || false;
        formNoTls = data.no_tls || false;
        formInsecureSkipVerify = data.insecure_skip_verify || false;
        formProxy = data.proxy || '';
        formPassword = '';
        formHasStoredPassword = !!data.password;
      }
    } catch {
      // ignore parse errors
    }

    showForm = true;
  }

  function buildDataJSON(): string {
    if (formType === 'email') {
      const common = {
        provider: formProvider,
        from: formFrom.trim(),
        from_name: formFromName.trim(),
        allow_agents: formAllowAgents,
        allowed_recipients: formRecipients.split('\n').map((v) => v.trim()).filter(Boolean),
      };
      // A secret left out keeps its stored value; an empty one removes it.
      if (formProvider === 'nightmail') {
        return JSON.stringify({ ...common, base_url: formBaseURL.trim(), ...(formAPIKey ? { api_key: formAPIKey.trim() } : {}) });
      }
      const data: Record<string, any> = {
        ...common,
        host: formHost.trim(),
        port: formPort,
        username: formUsername.trim(),
        tls: formTls,
        no_tls: formNoTls,
        insecure_skip_verify: formInsecureSkipVerify,
        proxy: formProxy.trim(),
      };
      if (formPassword) {
        data.password = formPassword;
      } else if (!formUsername.trim()) {
        data.password = '';
      }
      return JSON.stringify(data);
    }
    return '{}';
  }

  async function handleSubmit() {
    if (!formName.trim()) {
      addToast('Config name is required', 'warn');
      return;
    }

    if (formType === 'email' && formProvider === 'nightmail' && !formAPIKey.trim() && !formHasStoredKey) {
      addToast('The Nightmail API key is required', 'warn');
      return;
    }

    if (formType === 'email' && formProvider === 'smtp' && !formHost.trim()) {
      addToast('SMTP host is required', 'warn');
      return;
    }

    saving = true;
    try {
      const payload = {
        name: formName.trim(),
        type: formType,
        data: buildDataJSON(),
      };

      if (editingId) {
        await updateNodeConfig(editingId, payload);
        addToast(`Config "${formName}" updated`);
      } else {
        await createNodeConfig(payload);
        addToast(`Config "${formName}" created`);
      }
      resetForm();
      await load();
    } catch (e: any) {
      addToast(e?.response?.data?.message || 'Failed to save config', 'alert');
    } finally {
      saving = false;
    }
  }

  async function handleDelete(id: string) {
    try {
      await deleteNodeConfig(id);
      addToast('Config deleted');
      deleteConfirm = null;
      await load();
    } catch (e: any) {
      addToast(e?.response?.data?.message || 'Failed to delete config', 'alert');
    }
  }

  async function sendTest(event: SubmitEvent) {
    event.preventDefault();
    if (!testing || testing.busy) return;
    const current = testing;
    current.busy = true;
    current.message = '';
    try {
      const result = await testNodeConfig(current.id, current.to.trim());
      current.ok = result.ok;
      current.message = result.message;
    } catch (e: any) {
      current.ok = false;
      current.message = e?.response?.data?.message || 'The test could not be completed.';
    } finally {
      current.busy = false;
    }
  }

  function parseConfigSummary(config: NodeConfig): string {
    try {
      const data = JSON.parse(config.data);
      if (config.type === 'email') {
        const target = data.provider === 'nightmail' ? 'Nightmail' : `${data.host || '?'}:${data.port || '?'}`;
        return data.allow_agents ? `${target} · agents may send` : target;
      }
    } catch {
      // ignore
    }
    return '-';
  }
</script>

<svelte:head>
  <title>AT | Node Configs</title>
</svelte:head>

<div class="p-4 sm:p-6 max-w-6xl mx-auto">
  <!-- Header -->
  <div class="flex items-center justify-between mb-4">
    <div class="flex items-center gap-2">
      <Settings size={16} class="text-dark-text-muted" />
      <h2 class="text-sm font-medium text-dark-text">Node Configs</h2>
      <span class="text-xs text-dark-text-faint">({total})</span>
    </div>
    <div class="flex items-center gap-2">

      <button
        onclick={load}
        class="p-1.5 hover:bg-dark-highest text-dark-text-faint hover:text-dark-text-secondary"
        title="Refresh"
      >
        <RefreshCw size={14} />
      </button>
      <button
        onclick={openCreate}
        class="flex items-center gap-1.5 px-3 py-1.5 text-xs font-medium text-dark-base bg-accent hover:bg-accent-hover"
      >
        <Plus size={12} />
        New Config
      </button>
    </div>
  </div>

  <!-- Form -->
  {#if showForm}
    <div class="border border-dark-border mb-6 bg-dark-surface overflow-hidden">
      <div class="flex items-center justify-between px-4 py-3 border-b border-dark-border bg-dark-elevated">
        <span class="text-sm font-medium text-dark-text">
          {editingId ? `Edit: ${formName}` : 'New Config'}
        </span>
        <button onclick={resetForm} class="p-1 hover:bg-dark-highest text-dark-text-faint hover:text-dark-text-secondary">
          <X size={14} />
        </button>
      </div>

      <form onsubmit={(e) => { e.preventDefault(); handleSubmit(); }} class="p-4 space-y-4">
        <!-- Name -->
        <div class="grid grid-cols-4 gap-3 items-center">
          <label for="form-name" class="text-sm font-medium text-dark-text-secondary">Name</label>
          <input
            id="form-name"
            type="text"
            bind:value={formName}
            placeholder="e.g., Production SMTP"
            class="col-span-3 border border-dark-border-subtle px-3 py-1.5 text-sm focus:outline-none focus:ring-2 focus:ring-accent/20 focus:border-dark-border-subtle bg-dark-elevated text-dark-text placeholder-dark-text-muted"
          />
        </div>

        <!-- Type -->
        <div class="grid grid-cols-4 gap-3 items-center">
          <label for="form-type" class="text-sm font-medium text-dark-text-secondary">Type</label>
          <select
            id="form-type"
            bind:value={formType}
            class="col-span-3 border border-dark-border-subtle px-3 py-1.5 text-sm bg-dark-elevated text-dark-text focus:outline-none focus:ring-2 focus:ring-accent/20 focus:border-dark-border-subtle"
          >
            <option value="email">Email server</option>
          </select>
        </div>

        <!-- Email-specific fields -->
        {#if formType === 'email'}
          <div class="grid grid-cols-4 gap-3 items-center">
            <label for="form-provider" class="text-sm font-medium text-dark-text-secondary">Provider</label>
            <select id="form-provider" bind:value={formProvider} class="col-span-3 border border-dark-border-subtle px-3 py-1.5 text-sm bg-dark-elevated text-dark-text"><option value="smtp">SMTP server</option><option value="nightmail">Nightmail</option></select>
          </div>
          {#if formProvider === 'nightmail'}
          <div class="grid grid-cols-4 gap-3 items-center">
            <label for="form-base-url" class="text-sm font-medium text-dark-text-secondary">Address</label>
            <input id="form-base-url" type="url" bind:value={formBaseURL} placeholder="https://nightmail.dev" class="col-span-3 border border-dark-border-subtle px-3 py-1.5 text-sm font-mono focus:outline-none focus:ring-2 focus:ring-accent/20 focus:border-dark-border-subtle bg-dark-elevated text-dark-text placeholder-dark-text-muted" />
          </div>
          <div class="grid grid-cols-4 gap-3 items-center">
            <label for="form-api-key" class="text-sm font-medium text-dark-text-secondary">API key</label>
            <input id="form-api-key" type="password" autocomplete="new-password" bind:value={formAPIKey} placeholder={formHasStoredKey ? '(stored - leave blank to keep)' : 'A send-only key is enough'} class="col-span-3 border border-dark-border-subtle px-3 py-1.5 text-sm font-mono focus:outline-none focus:ring-2 focus:ring-accent/20 focus:border-dark-border-subtle bg-dark-elevated text-dark-text placeholder-dark-text-muted" />
          </div>
          {:else}
          <!-- Host -->
          <div class="grid grid-cols-4 gap-3 items-center">
            <label for="form-host" class="text-sm font-medium text-dark-text-secondary">Host</label>
            <input
              id="form-host"
              type="text"
              bind:value={formHost}
              placeholder="smtp.example.com"
              class="col-span-3 border border-dark-border-subtle px-3 py-1.5 text-sm font-mono focus:outline-none focus:ring-2 focus:ring-accent/20 focus:border-dark-border-subtle bg-dark-elevated text-dark-text placeholder-dark-text-muted"
            />
          </div>

          <!-- Port -->
          <div class="grid grid-cols-4 gap-3 items-center">
            <label for="form-port" class="text-sm font-medium text-dark-text-secondary">Port</label>
            <input
              id="form-port"
              type="number"
              bind:value={formPort}
              placeholder="587"
              class="col-span-3 border border-dark-border-subtle px-3 py-1.5 text-sm font-mono focus:outline-none focus:ring-2 focus:ring-accent/20 focus:border-dark-border-subtle bg-dark-elevated text-dark-text placeholder-dark-text-muted"
            />
          </div>

          <!-- Username -->
          <div class="grid grid-cols-4 gap-3 items-center">
            <label for="form-username" class="text-sm font-medium text-dark-text-secondary">Username</label>
            <input
              id="form-username"
              type="text"
              bind:value={formUsername}
              placeholder="(optional) user@example.com"
              class="col-span-3 border border-dark-border-subtle px-3 py-1.5 text-sm font-mono focus:outline-none focus:ring-2 focus:ring-accent/20 focus:border-dark-border-subtle bg-dark-elevated text-dark-text placeholder-dark-text-muted"
            />
          </div>

          <!-- Password -->
          <div class="grid grid-cols-4 gap-3 items-center">
            <label for="form-password" class="text-sm font-medium text-dark-text-secondary">Password</label>
            <div class="col-span-3 flex gap-2">
              <input
                id="form-password"
                type={formShowPassword ? 'text' : 'password'}
                bind:value={formPassword}
                placeholder={editingId && formHasStoredPassword ? '(stored - leave blank to keep)' : '(optional) SMTP password'}
                class="flex-1 border border-dark-border-subtle px-3 py-1.5 text-sm font-mono focus:outline-none focus:ring-2 focus:ring-accent/20 focus:border-dark-border-subtle bg-dark-elevated text-dark-text placeholder-dark-text-muted"
              />
              <button
                type="button"
                onclick={() => { formShowPassword = !formShowPassword; }}
                class="p-1.5 border border-dark-border-subtle hover:bg-dark-highest text-dark-text-faint hover:text-dark-text-secondary"
                title={formShowPassword ? 'Hide password' : 'Show password'}
              >
                {#if formShowPassword}
                  <EyeOff size={14} />
                {:else}
                  <Eye size={14} />
                {/if}
              </button>
            </div>
          </div>

          {/if}
          <!-- From -->
          <div class="grid grid-cols-4 gap-3 items-center">
            <label for="form-from" class="text-sm font-medium text-dark-text-secondary">Default From</label>
            <input
              id="form-from"
              type="text"
              bind:value={formFrom}
              placeholder="noreply@example.com"
              class="col-span-3 border border-dark-border-subtle px-3 py-1.5 text-sm font-mono focus:outline-none focus:ring-2 focus:ring-accent/20 focus:border-dark-border-subtle bg-dark-elevated text-dark-text placeholder-dark-text-muted"
            />
          </div>

          <div class="grid grid-cols-4 gap-3 items-center">
            <label for="form-from-name" class="text-sm font-medium text-dark-text-secondary">Sender name</label>
            <input id="form-from-name" type="text" maxlength="200" bind:value={formFromName} placeholder="(optional) Acme Reports" class="col-span-3 border border-dark-border-subtle px-3 py-1.5 text-sm font-mono focus:outline-none focus:ring-2 focus:ring-accent/20 focus:border-dark-border-subtle bg-dark-elevated text-dark-text placeholder-dark-text-muted" />
          </div>
          {#if formProvider === 'smtp'}
          <!-- TLS toggle -->
          <div class="grid grid-cols-4 gap-3 items-center">
            <label for="form-tls" class="text-sm font-medium text-dark-text-secondary">Implicit TLS</label>
            <div class="col-span-3 flex items-center gap-2">
              <input
                id="form-tls"
                type="checkbox"
                bind:checked={formTls}
                class="w-4 h-4 text-accent border-dark-border-subtle focus:ring-accent/20"
              />
              <span class="text-xs text-dark-text-muted">
                {formTls ? 'TLS from start (port 465)' : 'STARTTLS upgrade (port 587/25)'}
              </span>
            </div>
          </div>

          <!-- No TLS toggle -->
          <div class="grid grid-cols-4 gap-3 items-center">
            <label for="form-no-tls" class="text-sm font-medium text-dark-text-secondary">No TLS</label>
            <div class="col-span-3 flex items-center gap-2">
              <input
                id="form-no-tls"
                type="checkbox"
                bind:checked={formNoTls}
                class="w-4 h-4 text-accent border-dark-border-subtle focus:ring-accent/20"
              />
              <span class="text-xs text-dark-text-muted">
                Disable TLS entirely (plain SMTP, no encryption)
              </span>
            </div>
          </div>

          <!-- Insecure Skip Verify toggle -->
          <div class="grid grid-cols-4 gap-3 items-center">
            <label for="form-insecure" class="text-sm font-medium text-dark-text-secondary">Skip Verify</label>
            <div class="col-span-3 flex items-center gap-2">
              <input
                id="form-insecure"
                type="checkbox"
                bind:checked={formInsecureSkipVerify}
                class="w-4 h-4 text-accent border-dark-border-subtle focus:ring-accent/20"
              />
              <span class="text-xs text-dark-text-muted">
                Skip TLS certificate verification (insecure)
              </span>
            </div>
          </div>

          <!-- Proxy -->
          <div class="grid grid-cols-4 gap-3 items-center">
            <label for="form-proxy" class="text-sm font-medium text-dark-text-secondary">Proxy</label>
            <input
              id="form-proxy"
              type="text"
              bind:value={formProxy}
              placeholder="(optional) http://user:pass@proxy:8080"
              class="col-span-3 border border-dark-border-subtle px-3 py-1.5 text-sm font-mono focus:outline-none focus:ring-2 focus:ring-accent/20 focus:border-dark-border-subtle bg-dark-elevated text-dark-text placeholder-dark-text-muted"
            />
          </div>
          {/if}
          <div class="grid grid-cols-4 gap-3 items-start">
            <span class="text-sm font-medium text-dark-text-secondary">Agents</span>
            <label class="col-span-3 flex items-start gap-2 text-sm">
              <input type="checkbox" bind:checked={formAllowAgents} class="mt-0.5 w-4 h-4" />
              <span>Agents may send<span class="block text-xs text-dark-text-muted">Offers this server to the <code>send_email</code> tool, in every agent and chat of this workspace that has the tool. Workflows can use it either way.</span></span>
            </label>
          </div>
          {#if formAllowAgents}
            <div class="grid grid-cols-4 gap-3 items-start">
              <label for="form-recipients" class="text-sm font-medium text-dark-text-secondary">Allowed recipients</label>
              <div class="col-span-3">
                <textarea id="form-recipients" rows="3" bind:value={formRecipients} spellcheck="false" placeholder="@example.com&#10;ada@example.org" class="w-full border border-dark-border-subtle px-3 py-1.5 text-sm font-mono focus:outline-none focus:ring-2 focus:ring-accent/20 focus:border-dark-border-subtle bg-dark-elevated text-dark-text placeholder-dark-text-muted"></textarea>
                <p class="text-xs text-dark-text-muted">One address or @domain per line; subdomains are separate. {#if !formRecipients.trim()}<span class="text-oc-peach">Empty: agents can write to anyone. A web page or file an agent reads could trick it into sending data out, so a list is recommended.</span>{/if}</p>
              </div>
            </div>
          {/if}
        {/if}

        <!-- Actions -->
        <div class="flex justify-end gap-2 pt-3 border-t border-dark-border">
          <button
            type="button"
            onclick={resetForm}
            class="px-3 py-1.5 text-sm border border-dark-border-subtle hover:bg-dark-highest text-dark-text-secondary"
          >
            Cancel
          </button>
          <button
            type="submit"
            disabled={saving}
            class="flex items-center gap-1.5 px-3 py-1.5 text-sm text-dark-base bg-accent hover:bg-accent-hover disabled:opacity-50"
          >
            <Save size={14} />
            {#if saving}
              Saving...
            {:else}
              {editingId ? 'Update' : 'Create'}
            {/if}
          </button>
        </div>
      </form>
    </div>
  {/if}

  <!-- Config list -->
  {#if loading || configs.length > 0 || !showForm}
    <DataTable
      items={configs}
      {loading}
      {total}
      bind:limit
      bind:offset
      onchange={load}
      onsearch={handleSearch}
      searchPlaceholder="Search by name..."
      emptyIcon={Settings}
      emptyTitle="No node configs configured"
      emptyDescription="Add email servers here for workflows and agents"
    >
      {#snippet header()}
        <SortableHeader field="name" label="Name" {sorts} onsort={handleSort} />
        <SortableHeader field="type" label="Type" {sorts} onsort={handleSort} />
        <th class="text-left px-4 py-2.5 font-medium text-dark-text-muted text-xs">Details</th>
        <SortableHeader field="updated_at" label="Updated" {sorts} onsort={handleSort} />
        <th class="text-right px-4 py-2.5 font-medium text-dark-text-muted text-xs w-24"></th>
      {/snippet}

      {#snippet row(config)}
        <tr class="hover:bg-dark-highest/50">
          <td class="px-4 py-2.5 font-medium text-dark-text">{config.name}</td>
          <td class="px-4 py-2.5 text-xs font-mono text-dark-text-muted">{config.type}</td>
          <td class="px-4 py-2.5 text-xs font-mono text-dark-text-muted">{parseConfigSummary(config)}</td>
          <td class="px-4 py-2.5 text-xs text-dark-text-muted">{formatDate(config.updated_at)}</td>
          <td class="px-4 py-2.5 text-right">
            <div class="flex justify-end gap-1">
              {#if config.type === 'email'}
                <button
                  onclick={() => { testing = testing?.id === config.id ? null : { id: config.id, to: '', busy: false, message: '', ok: false }; }}
                  class="p-1.5 hover:bg-dark-highest text-dark-text-faint hover:text-dark-text"
                  title="Send a test email"
                >
                  <Send size={14} />
                </button>
              {/if}
              <button
                onclick={() => openEdit(config)}
                class="p-1.5 hover:bg-dark-highest text-dark-text-faint hover:text-dark-text"
                title="Edit"
              >
                <Pencil size={14} />
              </button>
              {#if deleteConfirm === config.id}
                <button
                  onclick={() => handleDelete(config.id)}
                  class="px-2 py-1 text-xs bg-red-600 text-white hover:bg-red-700"
                >
                  Confirm
                </button>
                <button
                  onclick={() => (deleteConfirm = null)}
                  class="px-2 py-1 text-xs border border-dark-border-subtle hover:bg-dark-highest"
                >
                  Cancel
                </button>
              {:else}
                <button
                  onclick={() => (deleteConfirm = config.id)}
                  class="p-1.5 hover:bg-red-900/30 text-dark-text-faint hover:text-red-400"
                  title="Delete"
                >
                  <Trash2 size={14} />
                </button>
              {/if}
            </div>
          </td>
        </tr>
        {#if testing?.id === config.id}
          <tr><td colspan="5" class="px-4 py-3">
            <form class="flex flex-wrap items-center gap-2" onsubmit={sendTest}>
              <input type="email" required bind:value={testing.to} aria-label="Test recipient" placeholder="you@example.com" class=+inp+ />
              <button disabled={testing.busy} class="px-3 py-1.5 text-sm text-dark-base bg-accent hover:bg-accent-hover disabled:opacity-50">{testing.busy ? 'Sending…' : 'Send test email'}</button>
              {#if testing.message}<span role="status" class={['text-xs', testing.ok ? 'text-oc-green' : 'text-oc-red']}>{testing.message}</span>{/if}
            </form>
          </td></tr>
        {/if}
      {/snippet}
    </DataTable>
  {/if}
</div>
