<script lang="ts">
  import { onMount } from 'svelte';
  import { getMailSettings, saveMailSettings, testMailSettings, type MailSettings } from '@/lib/api/mail';
  import { authErrorMessage } from '@/lib/api/auth';
  import { isNativeAdmin } from '@/lib/store/auth.svelte';
  import { storeNavbar } from '@/lib/store/store.svelte';

  storeNavbar.title = 'Email';
  let settings = $state<MailSettings | null>(null);
  let busy = $state(false);
  let error = $state('');
  let notice = $state('');
  let testAddress = $state('');
  let result = $state<{ ok: boolean; message: string } | null>(null);

  async function run(action: () => Promise<void>, fallback: string) {
    if (busy) return;
    busy = true;
    error = notice = '';
    result = null;
    try { await action(); }
    catch (e) { error = authErrorMessage(e, fallback); }
    finally { busy = false; }
  }
  const load = () => run(async () => { settings = await getMailSettings(); }, 'Could not load email settings. Retry when the server is available.');
  function save(event: SubmitEvent) {
    event.preventDefault();
    void run(async () => { settings = await saveMailSettings($state.snapshot(settings!)); notice = 'Changes saved.'; }, 'Could not save email settings.');
  }
  const test = () => run(async () => { result = await testMailSettings($state.snapshot(settings!), testAddress.trim()); }, 'The test could not be completed.');
  // The usual port of each mode; a custom port is left alone.
  function securityChanged() {
    if (settings && [25, 465, 587].includes(settings.smtp.port)) settings.smtp.port = { tls: 465, starttls: 587, none: 25 }[settings.smtp.security];
  }
  onMount(() => { if (isNativeAdmin()) void load(); });
</script>

<svelte:head><title>AT | Email</title></svelte:head>
<div class="settings-page settings-form">
  <header><h1 class="settings-title">Email</h1><p class="settings-subtitle">How this installation sends security notices: new sign-ins, password and authenticator changes. Email servers for agents and workflows are under <a class="underline" href="#/node-configs">Node configurations</a>.</p></header>
  {#if !isNativeAdmin()}<p class="settings-note">Only installation administrators can configure email.</p>
  {:else}
    {#if error}<p role="alert" class="settings-error">{error}</p>{/if}
    {#if notice}<p role="status" class="settings-note">{notice}</p>{/if}
    {#if !settings}<button class="settings-button" disabled={busy} onclick={load}>{busy ? 'Loading…' : 'Reload settings'}</button>
    {:else}
      <form class="settings-section" onsubmit={save}>
        <h2 class="settings-section-title">Outgoing email</h2>
        <label><input type="checkbox" bind:checked={settings.enabled} />Send email</label>
        <label>Provider<select bind:value={settings.provider}><option value="smtp">SMTP server</option><option value="nightmail">Nightmail</option></select></label>
        <div class="grid sm:grid-cols-2 gap-3">
          <label>Sender address<input type="email" bind:value={settings.from} required={settings.enabled} placeholder="at@example.com" /></label>
          <label>Sender name<input bind:value={settings.from_name} maxlength="200" placeholder="AT" /></label>
        </div>
        {#if settings.provider === 'smtp'}
          <label>Host<input bind:value={settings.smtp.host} required={settings.enabled} placeholder="smtp.example.com" spellcheck="false" /></label>
          <div class="grid sm:grid-cols-2 gap-3">
            <label>Security<select bind:value={settings.smtp.security} onchange={securityChanged}><option value="starttls">STARTTLS</option><option value="tls">TLS</option><option value="none">None (no sign-in)</option></select></label>
            <label>Port<input type="number" min="1" max="65535" bind:value={settings.smtp.port} required /></label>
          </div>
          <div class="grid sm:grid-cols-2 gap-3">
            <label>Username<input bind:value={settings.smtp.username} autocomplete="off" spellcheck="false" /></label>
            <label>Password<input type="password" bind:value={settings.smtp.password} autocomplete="new-password" /></label>
          </div>
          <p class="settings-note">Leave username and password empty for a relay that needs no sign-in.</p>
        {:else}
          <label>Address<input type="url" bind:value={settings.nightmail.base_url} required={settings.enabled} placeholder="https://nightmail.dev" spellcheck="false" /><span class="settings-note">The hosted service, or the public URL of your own <a class="underline" href="https://github.com/anomalyco/nightmail" target="_blank" rel="noopener noreferrer">Nightmail</a> installation.</span></label>
          <label>API key<input type="password" bind:value={settings.nightmail.api_key} autocomplete="new-password" /><span class="settings-note">A send-only key is enough. The sender's domain must be verified there.</span></label>
        {/if}
        <button class="settings-primary" disabled={busy}>{busy ? 'Working…' : 'Save email settings'}</button>
      </form>
      <section class="settings-section">
        <h2 class="settings-section-title">Test</h2>
        <p class="settings-note">Sends one email with the settings above, saved or not.</p>
        <label>Send to<input type="email" bind:value={testAddress} placeholder="you@example.com" /></label>
        <button type="button" class="settings-button" disabled={busy || !testAddress.trim()} onclick={test}>Send test email</button>
        {#if result}<p role="status" class={result.ok ? 'settings-note' : 'settings-error'}>{result.message}</p>{/if}
      </section>
    {/if}
  {/if}
</div>
