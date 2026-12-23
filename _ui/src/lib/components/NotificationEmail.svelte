<script lang="ts">
  import { onMount } from 'svelte';
  import RecentAuth from './RecentAuth.svelte';
  import { identityAPI } from '../api/identity';
  import { authErrorMessage } from '../api/auth';

  interface Status { mail_enabled: boolean; email: string; provider_email: string }
  let status = $state<Status | null>(null);
  let email = $state('');
  let code = $state('');
  let challenge = $state('');
  let verifying = $state<'' | 'change' | 'remove'>('');
  let busy = $state(false);
  let error = $state('');
  let notice = $state('');

  async function load() { try { status = (await identityAPI.get<Status>('notification-email')).data; } catch { status = null; } }
  onMount(() => { void load(); });

  async function verified(proof: string) {
    if (verifying === 'remove') {
      await identityAPI.post('notification-email/remove', { proof });
      notice = 'Notification address removed.';
      await load();
    } else challenge = (await identityAPI.post('notification-email/begin', { proof, email: email.trim() })).data.challenge;
    verifying = '';
  }
  async function confirm(event: SubmitEvent) {
    event.preventDefault();
    if (busy) return;
    busy = true;
    error = '';
    try {
      await identityAPI.post('notification-email/confirm', { challenge, code: code.trim() });
      challenge = email = '';
      notice = 'Notification address confirmed.';
      await load();
    } catch (e) { error = authErrorMessage(e, 'The code could not be verified.'); }
    finally { busy = false; code = ''; }
  }
</script>

{#if status && (status.mail_enabled || status.email)}
  <section class="settings-section">
    <h2 class="settings-section-title">Security notices</h2>
    <p class="settings-note">
      {#if status.email}Sent to <strong class="break-all">{status.email}</strong>.
      {:else if status.provider_email}Sent to <strong class="break-all">{status.provider_email}</strong>, the verified address of your linked account.
      {:else}Add an address to be told about new sign-ins and changes to your password, passkeys and authenticator.{/if}
      {#if !status.mail_enabled} Email is currently turned off on this installation.{/if}
    </p>
    {#if error}<p role="alert" class="settings-error">{error}</p>{/if}
    {#if notice}<p role="status" class="settings-note">{notice}</p>{/if}
    {#if verifying}<RecentAuth purpose="email.change" onproof={verified} oncancel={() => verifying = ''} />
    {:else if challenge}
      <form class="space-y-4 max-w-md" onsubmit={confirm}>
        <label>Code sent to {email}<input bind:value={code} inputmode="numeric" required autocomplete="one-time-code" /></label>
        <button class="settings-primary" disabled={busy}>Confirm address</button>
        <button type="button" class="settings-button" disabled={busy} onclick={() => { challenge = code = error = ''; }}>Cancel</button>
      </form>
    {:else}
      {#if status.mail_enabled}
        <form class="flex flex-wrap items-end gap-3" onsubmit={e => { e.preventDefault(); error = notice = ''; verifying = 'change'; }}>
          <label class="flex-1">{status.email ? 'New address' : 'Email address'}<input type="email" bind:value={email} required maxlength="254" /></label>
          <button class="settings-button">Send code</button>
        </form>
      {/if}
      {#if status.email}<button class="settings-button" onclick={() => { error = notice = ''; verifying = 'remove'; }}>Remove address</button>{/if}
    {/if}
  </section>
{/if}
