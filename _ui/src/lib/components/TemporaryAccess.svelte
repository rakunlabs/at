<script lang="ts">
  import { onMount } from 'svelte';
  import { workspaceAPI, listTemporaryAccess, grantTemporaryAccess, extendTemporaryAccess, revokeTemporaryAccess, type Bundle, type Member, type TemporaryGrant } from '../api/workspaces';
  import { authErrorMessage } from '../api/auth';
  import { temporaryDurations, customDurationSeconds, remaining } from '../helper/temporary-access';

  interface Props {
    workspaceID: string;
    bundles: Bundle[];
    selfID: string;
    canRole: boolean;
    canPermission: boolean;
    onchange?: () => void;
  }
  let { workspaceID, bundles, selfID, canRole, canPermission, onchange }: Props = $props();

  let items = $state<TemporaryGrant[]>([]);
  let members = $state<Member[]>([]);
  let busy = $state(false);
  let error = $state('');
  let notice = $state('');

  let user = $state('');
  let kind = $state<'role' | 'permission'>('role');
  let role = $state<'member' | 'admin'>('admin');
  let permission = $state('');
  let preset = $state(String(7 * 86400));
  let customAmount = $state(3);
  let customUnit = $state<'hours' | 'days'>('days');
  let reason = $state('');
  let extendFor = $state(String(7 * 86400));

  let duration = $derived(preset === 'custom' ? customDurationSeconds(customAmount, customUnit) : Number(preset));
  let target = $derived(members.find(m => m.user_id === user));
  // An elevation must be above the member's own role; the server refuses it otherwise.
  let roleChoices = $derived((['member', 'admin'] as const).filter(r => !target || rank(r) > rank(target.role)));
  let valid = $derived(!!user && user !== selfID && duration > 0 && (kind === 'role' ? roleChoices.includes(role) : !!permission));

  function rank(r: string) { return ['viewer', 'member', 'admin', 'owner'].indexOf(r) + 1; }
  function bundleName(id = '') { return bundles.find(b => b.id === id)?.name || id; }
  function what(g: TemporaryGrant) { return g.kind === 'role' ? `${g.role} role` : `bundle ${g.permission_name || bundleName(g.permission_id)}`; }
  function when(iso: string) { return new Date(iso).toLocaleString(); }

  async function load() {
    error = '';
    try {
      items = await listTemporaryAccess();
    } catch (e) { error = authErrorMessage(e, 'Could not load temporary access.'); }
    try {
      members = ((await workspaceAPI.get<{ items: Member[] }>(`workspaces/${encodeURIComponent(workspaceID)}/members`)).data.items || []).filter(m => m.status === 'active');
    } catch { members = []; } // Without members.read the form falls back to a user ID field.
  }

  async function run(fn: () => Promise<void>, done: string) {
    if (busy) return;
    busy = true; error = notice = '';
    try { await fn(); notice = done; await load(); onchange?.(); }
    catch (e) { error = authErrorMessage(e, 'Temporary access change failed. Reload and retry.'); }
    finally { busy = false; }
  }

  function grant(e: SubmitEvent) {
    e.preventDefault();
    if (!valid) return;
    void run(async () => {
      await grantTemporaryAccess({ user_id: user, kind, role: kind === 'role' ? role : undefined, permission_id: kind === 'permission' ? permission : undefined, reason, duration_seconds: duration });
      reason = '';
    }, 'Temporary access granted.');
  }

  $effect(() => { if (kind === 'role' && !canRole) kind = 'permission'; else if (kind === 'permission' && !canPermission) kind = 'role'; });
  $effect(() => { if (!roleChoices.includes(role) && roleChoices.length) role = roleChoices[roleChoices.length - 1]; });
  onMount(load);
</script>

<section class="settings-section">
  <div class="flex flex-wrap justify-between gap-3">
    <h2 class="settings-section-title">Temporary access</h2>
    <button class="settings-button" disabled={busy} onclick={load}>Reload</button>
  </div>
  <p class="settings-note">Give a member a higher role or a bundle until a set time, for example admin for one week. Their own role is not changed: when the time is up the extra access ends by itself, and running work stops within a minute. Owner cannot be granted temporarily, you cannot grant yourself, and you cannot grant a role above your own permanent role.</p>
  {#if error}<p role="alert" class="settings-error">{error}</p>{/if}{#if notice}<p role="status" class="settings-note">{notice}</p>{/if}

  <form class="space-y-4" onsubmit={grant}>
    <div class="grid sm:grid-cols-2 gap-3">
      {#if members.length}
        <label>Member<select bind:value={user} required><option value="" disabled>Choose a member</option>{#each members.filter(m => m.user_id !== selfID && m.role !== 'owner') as m}<option value={m.user_id}>{m.user_id} · {m.role}</option>{/each}</select></label>
      {:else}
        <label>User ID<input bind:value={user} required /></label>
      {/if}
      <label>Grant<select bind:value={kind}>{#if canRole}<option value="role">Higher role</option>{/if}{#if canPermission}<option value="permission">Permission bundle</option>{/if}</select></label>
      {#if kind === 'role'}
        <label>Role<select bind:value={role}>{#each roleChoices as r}<option value={r}>{r}</option>{/each}</select>{#if !roleChoices.length}<span class="settings-note">This member already has the highest role that can be granted temporarily.</span>{/if}</label>
      {:else}
        <label>Bundle<select bind:value={permission} required><option value="" disabled>Choose a bundle</option>{#each bundles as b}<option value={b.id}>{b.name}</option>{/each}</select>{#if !bundles.length}<span class="settings-note">Create a permission bundle first.</span>{/if}</label>
      {/if}
      <label>For<select bind:value={preset}>{#each temporaryDurations as d}<option value={String(d.seconds)}>{d.label}</option>{/each}<option value="custom">Custom…</option></select></label>
      {#if preset === 'custom'}
        <div class="flex gap-2 items-end"><label class="flex-1">Amount<input type="number" min="1" step="1" bind:value={customAmount} /></label><label>Unit<select bind:value={customUnit}><option value="hours">hours</option><option value="days">days</option></select></label></div>
      {/if}
      <label class="sm:col-span-2">Reason (optional)<input bind:value={reason} maxlength="500" placeholder="On-call this week" /></label>
    </div>
    {#if preset === 'custom' && !duration}<p role="alert" class="settings-error">Choose between 5 minutes and 90 days.</p>{/if}
    {#if user && user === selfID}<p role="alert" class="settings-error">You cannot grant access to yourself.</p>{/if}
    <button class="settings-primary" disabled={busy || !valid}>Grant temporary access</button>
  </form>

  {#if items.length}
    <ul class="settings-list">
      {#each items as g (g.id)}
        <li class="flex flex-wrap justify-between gap-3">
          <div class="min-w-0">
            <p class="break-all"><strong>{g.user_id}</strong> · {what(g)}</p>
            <p class="settings-note">{remaining(g.expires_at)} · until {when(g.expires_at)} · granted by {g.granted_by}{g.reason ? ` · ${g.reason}` : ''}</p>
          </div>
          <div class="flex flex-wrap gap-2 items-center">
            <select bind:value={extendFor} aria-label="Extend by">{#each temporaryDurations as d}<option value={String(d.seconds)}>{d.label} from now</option>{/each}</select>
            <button class="settings-button" disabled={busy || g.user_id === selfID} onclick={() => run(() => extendTemporaryAccess(g.id, Number(extendFor)).then(() => {}), 'Expiry changed.')}>Set expiry</button>
            <button class="settings-button" disabled={busy} onclick={() => { if (confirm(`End ${what(g)} for ${g.user_id} now?`)) void run(() => revokeTemporaryAccess(g.id), 'Temporary access ended.'); }}>End now</button>
          </div>
        </li>
      {/each}
    </ul>
  {:else}
    <p class="settings-note">No active temporary access in this workspace.</p>
  {/if}
</section>
