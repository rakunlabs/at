<script lang="ts">
  import { onMount } from 'svelte';
  import { listMyTemporaryAccess, revokeTemporaryAccess, type TemporaryGrant } from '../api/workspaces';
  import { authErrorMessage } from '../api/auth';
  import { remaining } from '../helper/temporary-access';

  let items = $state<TemporaryGrant[]>([]);
  let busy = $state(false);
  let error = $state('');

  async function load() {
    try { items = await listMyTemporaryAccess(); error = ''; }
    // Without a selected workspace there is nothing to show; stay quiet.
    catch { items = []; }
  }

  async function giveUp(g: TemporaryGrant) {
    if (busy || !confirm(`Give up ${what(g)} now? Only an administrator can grant it again.`)) return;
    busy = true; error = '';
    try { await revokeTemporaryAccess(g.id); await load(); }
    catch (e) { error = authErrorMessage(e, 'Could not end this access. Reload and retry.'); }
    finally { busy = false; }
  }

  function what(g: TemporaryGrant) { return g.kind === 'role' ? `the ${g.role} role` : 'this permission bundle'; }

  onMount(load);
</script>

{#if items.length || error}
  <section class="settings-section" aria-labelledby="account-temporary-title">
    <h2 id="account-temporary-title" class="settings-section-title">Temporary access</h2>
    <p class="settings-note">Access granted to you in this workspace for a limited time. It ends by itself; you can also give it up early.</p>
    {#if error}<p role="alert" class="settings-error">{error}</p>{/if}
    <ul class="settings-list">
      {#each items as g (g.id)}
        <li class="flex flex-wrap justify-between gap-3">
          <div class="min-w-0">
            <p>{g.kind === 'role' ? `${g.role} role` : `Bundle ${g.permission_name || g.permission_id}`}</p>
            <p class="settings-note">{remaining(g.expires_at)} · until {new Date(g.expires_at).toLocaleString()}{g.reason ? ` · ${g.reason}` : ''}</p>
          </div>
          <button class="settings-button" disabled={busy} onclick={() => giveUp(g)}>Give up now</button>
        </li>
      {/each}
    </ul>
  </section>
{/if}
