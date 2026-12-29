<script lang="ts">
  import { onMount } from 'svelte';
  import AuthenticatorEnrollment from '../lib/components/AuthenticatorEnrollment.svelte';
  import NotificationEmail from '../lib/components/NotificationEmail.svelte';
  import RecentAuth from '../lib/components/RecentAuth.svelte';
  import MyTemporaryAccess from '../lib/components/MyTemporaryAccess.svelte';
  import { identityAPI, type AuthenticatorEnrollment as Enrollment, type IdentityLink } from '../lib/api/identity';
  import { listAuthPasskeys, passwordPolicyError, type AuthPasskey } from '../lib/api/auth';
  import { externalPopup } from '../lib/helper/auth-popup';
  import { isWebAuthnSupported, passkeyCreationErrorMessage, startRegistration } from '../lib/helper/webauthn';
  import { storeAuth, returnToLogin, securityCodes } from '../lib/store/auth.svelte';
  import { storeNavbar } from '../lib/store/store.svelte';
  import { Copy } from 'lucide-svelte';
  import { getTraceOptOut, setTraceOptOut, type TracePrivacyOptOut } from '../lib/api/trace-privacy';
  storeNavbar.title = 'Account security';
  let traceOptOut = $state<TracePrivacyOptOut | null>(null); let traceBusy = $state(false);
  async function loadTraceOptOut() { try { traceOptOut = await getTraceOptOut(); } catch { traceOptOut = null; } }
  async function toggleTraceOptOut(value: boolean) {
    traceBusy = true; error = notice = '';
    try { traceOptOut = await setTraceOptOut(value); notice = value ? 'Your new activity will not be traced.' : 'Tracing is on again for your activity.'; }
    catch (e: any) { error = e?.response?.data?.message || 'Could not change the tracing preference.'; await loadTraceOptOut(); }
    finally { traceBusy = false; }
  }
  let status = $state<{enabled: boolean; available?: boolean; backup_codes_remaining: number} | null>(null);
  let keys = $state<AuthPasskey[]>([]); let links = $state<IdentityLink[]>([]); let providers = $state<{id: string; label: string}[]>([]);
  let error = $state(''); let busy = $state(false); let loaded = $state(false); let notice = $state('');
  let purpose = $state(''); let action: ((proof: string) => Promise<void>) | undefined;
  let password = $state(''); let confirm = $state(''); let keyName = $state(''); let code = $state('');
  let enrollment = $state<Enrollment | null>(null);
  let passkeyOptions = $state.raw<PublicKeyCredentialCreationOptionsJSON | null>(null);
  let passkeyError = $state(''); let passkeyNotice = $state('');
  let linkProof = $state(''); let provider = $state('');
  let factorProof = $state(''); let factorPath = $state('');
  const controller = new AbortController();
  async function load() { busy = true; error = ''; try {
    const [s, l, p, k] = await Promise.all([identityAPI.get('totp/status'), identityAPI.get('identities'), identityAPI.get('login-providers'), storeAuth.passkeys ? listAuthPasskeys() : Promise.resolve({items: []})]);
    status = s.data; links = l.data || []; providers = p.data || []; keys = k.items || []; loaded = true;
  } catch { error = 'Cannot load account security. Check your connection and reload.'; } finally { busy = false; } }
  onMount(() => { void load(); void loadTraceOptOut(); return () => { controller.abort(); password = confirm = code = linkProof = factorProof = ''; enrollment = null; }; });
  function authorize(p: string, fn: (proof: string) => Promise<void>) { purpose = p; action = fn; error = notice = passkeyError = passkeyNotice = ''; }
  async function authorized(proof: string) { await action?.(proof); purpose = ''; action = undefined; }
  function holdBackup(codes: string[]) { securityCodes.values = codes; enrollment = null; code = ''; storeAuth.securityHold = true; }
  async function mutateFactor(path: string, proof: string) {
    storeAuth.securityHold = true;
    try { const { data } = await identityAPI.post(path, { proof, code }); code = ''; if (data?.backup_codes) holdBackup(data.backup_codes); else returnToLogin(); }
    catch (e) { storeAuth.securityHold = false; throw e; }
  }
  async function finishFactor(e: SubmitEvent) {
    e.preventDefault(); if (busy) return; busy = true; error = '';
    try { await mutateFactor(factorPath, factorProof); }
    catch { error = 'The authenticator change failed. Verify again, then use a fresh authenticator code or unused backup code.'; }
    finally { factorProof = code = ''; busy = false; }
  }
  async function beginPasskey(proof: string) {
    const { data } = await identityAPI.post('passkeys/enroll/begin', { name: keyName, proof });
    passkeyOptions = data.publicKey;
  }
  // Runs straight from its own click: Safari refuses a passkey prompt that follows other requests or prompts.
  async function createPasskey() {
    if (!passkeyOptions || busy) return;
    busy = true; passkeyError = passkeyNotice = '';
    let credential: Awaited<ReturnType<typeof startRegistration>> = null;
    try {
      credential = await startRegistration(passkeyOptions, controller.signal);
      if (!credential) passkeyError = 'No passkey was created. Try again.';
    } catch (e) { passkeyError = passkeyCreationErrorMessage(e); }
    if (!credential) { busy = false; return; }
    passkeyOptions = null;
    try {
      await identityAPI.post('passkeys/enroll/finish', credential);
      keyName = ''; passkeyNotice = 'Passkey added.';
      await load();
    } catch (e: any) { passkeyError = `The passkey could not be saved${e?.response?.data?.message ? `: ${e.response.data.message}` : ''}. Add it again.`; }
    finally { busy = false; }
  }
  function link() {
    const popup = externalPopup(provider, { purpose: 'link', recent_proof: linkProof }, controller.signal); linkProof = ''; busy = true;
    popup.then(async () => { notice = 'Account linked.'; await load(); }).catch((e) => { error = e instanceof Error ? e.message + ' Verify again to retry linking.' : 'Linking failed. Verify again and retry.'; }).finally(() => busy = false);
  }
  async function copyUserID() {
    if (!storeAuth.identity?.subject) return;
    try { await navigator.clipboard.writeText(storeAuth.identity.subject); notice = 'User ID copied.'; }
    catch { error = 'Could not copy the user ID. Select the field and copy it manually.'; }
  }
</script>
<svelte:head><title>AT | Account security</title></svelte:head>
<div class="settings-page settings-form">
  <header><h1 class="settings-title">Account security</h1><p class="settings-subtitle">Manage sign-in methods for {storeAuth.identity?.name || 'your account'}.</p></header>
  {#if storeAuth.identity}
    <section class="settings-section" aria-labelledby="account-identity-title">
      <h2 id="account-identity-title" class="settings-section-title">Your account</h2>
      <p class="settings-note">{storeAuth.identity.name} · {storeAuth.identity.roles?.includes('admin') ? 'Administrator' : 'Member'}</p>
      <div class="flex flex-wrap items-end gap-2">
        <label class="min-w-0 flex-1 basis-56">User ID<input readonly value={storeAuth.identity.subject} class="font-mono" onclick={e => e.currentTarget.select()} /></label>
        <button type="button" class="settings-button inline-flex items-center gap-2" onclick={copyUserID}><Copy size={16} />Copy ID</button>
      </div>
      <p class="settings-note">Use this ID when requesting workspace access or contacting your administrator.</p>
    </section>
  {/if}
  {#if traceOptOut?.allowed || traceOptOut?.opted_out}
    <section class="settings-section" aria-labelledby="account-tracing-title">
      <h2 id="account-tracing-title" class="settings-section-title">Tracing</h2>
      <label class="flex items-start gap-2 text-sm">
        <input type="checkbox" class="mt-0.5" checked={traceOptOut.opted_out} disabled={traceBusy || (!traceOptOut.allowed && !traceOptOut.opted_out)} onchange={e => toggleTraceOptOut(e.currentTarget.checked)} />
        <span>Do not record traces of my activity<span class="settings-note block mt-1">Covers your browser use, Sessions and personal API tokens. Usage and cost are still recorded. Existing traces are kept.{#if !traceOptOut.allowed} Your administrator has turned this option off, so it currently has no effect.{/if}</span></span>
      </label>
    </section>
  {/if}
  <MyTemporaryAccess />
    {#if error}<p role="alert" class="settings-error">{error}</p>{/if}{#if notice}<p role="status" class="settings-note">{notice}</p>{/if}
    {#if !loaded}<button class="settings-button" onclick={load} disabled={busy}>{busy ? 'Loading security…' : 'Reload security'}</button>{:else}
    {#snippet verification(prefix: string)}{#if purpose.startsWith(prefix)}<RecentAuth {purpose} onproof={authorized} oncancel={() => { purpose = ''; action = undefined; }} />{/if}{/snippet}
    <section class="settings-section"><h2 class="settings-section-title">Authenticator</h2>
      <p class="settings-note">{status?.enabled ? `Enabled · ${status.backup_codes_remaining} backup codes remaining` : 'Add a second step to password, passkey and identity-provider sign-in.'}</p>
      {#if enrollment}
        <AuthenticatorEnrollment {enrollment} oncancel={() => { enrollment = null; }} />
      {:else if status?.enabled}
        <p class="settings-note">Regenerating codes or removing the authenticator ends all sessions.</p>
        {#if factorProof}<form class="space-y-4 max-w-md" onsubmit={finishFactor}><label>Fresh authenticator or unused backup code<input bind:value={code} required autocomplete="one-time-code" /></label><p class="settings-note">If you just used an authenticator code during verification, wait for the next code.</p><button class="settings-primary" disabled={busy}>{factorPath === 'totp/remove' ? 'Remove authenticator and sign out' : 'Generate new backup codes'}</button><button type="button" class="settings-button" disabled={busy} onclick={() => { factorProof = code = ''; }}>Cancel</button></form>
        {:else}<div class="flex flex-wrap gap-2"><button class="settings-button" disabled={!!purpose || busy} onclick={() => authorize('totp.backup-codes', async proof => { factorProof = proof; factorPath = 'totp/backup-codes/regenerate'; code = ''; })}>Regenerate backup codes</button><button class="settings-button" disabled={!!purpose || busy} onclick={() => authorize('totp.remove', async proof => { factorProof = proof; factorPath = 'totp/remove'; code = ''; })}>Remove authenticator</button></div>{/if}
      {:else if status?.available === false}<p class="settings-note">Not available yet: this installation has no encryption key, so authenticator secrets cannot be stored safely. An administrator must set <code>store.encryption_key</code> in the server configuration and restart AT.</p>
      {:else}<button class="settings-primary" disabled={!!purpose || busy} onclick={() => authorize('totp.enroll', async proof => { const { data } = await identityAPI.post('totp/enroll', { proof }); enrollment = data; })}>Set up authenticator</button>{/if}
      {@render verification('totp.')}
    </section>
    <NotificationEmail />
    <section class="settings-section"><h2 class="settings-section-title">Password</h2><p class="settings-note">Set or change a local password using any current sign-in method. This ends all sessions.</p>
      <form class="space-y-4 max-w-md" onsubmit={e => { e.preventDefault(); error = passwordPolicyError(password) || (password !== confirm ? 'Passwords do not match.' : ''); if (!error) authorize('password.change', async proof => { await identityAPI.post('password', { new_password: password, proof }); password = confirm = ''; returnToLogin(); }); }}>
        <label>New password<input type="password" bind:value={password} required autocomplete="new-password" /><span class="settings-note">At least 8 characters.</span></label><label>Confirm password<input type="password" bind:value={confirm} required autocomplete="new-password" /></label><button class="settings-button" disabled={!!purpose || busy}>Change password</button>
      </form>
      {@render verification('password.')}
    </section>
    <section class="settings-section"><h2 class="settings-section-title">Passkeys</h2>
      {#if !storeAuth.passkeys}<p class="settings-note">Passkeys are unavailable on this server.</p>{:else}
      {#if keys.length === 0}<p class="settings-note">No passkeys saved yet.</p>{/if}
      <ul class="settings-list">{#each keys as key}<li class="flex flex-wrap items-center justify-between gap-3"><div><strong>{key.name}</strong><p class="settings-note">Last used: {key.last_used_at ? new Date(key.last_used_at).toLocaleString() : 'Never'}</p></div><button class="settings-button" disabled={!!purpose || busy} onclick={() => authorize('passkey.delete', async proof => { await identityAPI.post(`passkeys/${encodeURIComponent(key.id)}/delete`, { proof }); returnToLogin(); })}>Delete and sign out</button></li>{/each}</ul>
      {#if passkeyOptions}
        <p class="settings-note">You are verified. Create "{keyName}" within five minutes; your browser asks where to save it.</p>
        <div class="flex flex-wrap gap-2"><button class="settings-primary" disabled={busy} onclick={createPasskey}>{busy ? 'Waiting for your browser…' : 'Create passkey'}</button><button class="settings-button" disabled={busy} onclick={() => { passkeyOptions = null; passkeyError = ''; }}>Cancel</button></div>
      {:else}
        <form class="flex flex-wrap items-end gap-3" onsubmit={e => { e.preventDefault(); authorize('passkey.enroll', beginPasskey); }}><label class="flex-1">Passkey name<input bind:value={keyName} required maxlength="80" disabled={purpose === 'passkey.enroll'} placeholder="Personal laptop" /></label><button class="settings-button" disabled={!!purpose || busy || !isWebAuthnSupported() || keys.length >= 20}>Add passkey</button></form>
        {#if !isWebAuthnSupported()}<p class="settings-note">Adding a passkey needs a supported browser and an HTTPS address.</p>{/if}
      {/if}
      {@render verification('passkey.')}
      {#if passkeyError}<p role="alert" class="settings-error">{passkeyError}</p>{/if}{#if passkeyNotice}<p role="status" class="settings-note">{passkeyNotice}</p>{/if}
      {/if}
    </section>
    <section class="settings-section"><h2 class="settings-section-title">Linked accounts</h2><p class="settings-note">Link explicitly to use an external account for this identity. Matching email addresses do not merge accounts. A last usable sign-in method cannot be removed.</p>
      {#if !links.length}<p class="settings-note">No external accounts linked.</p>{/if}
      <ul class="settings-list">{#each links as link}<li class="space-y-2"><div class="flex flex-wrap justify-between gap-3"><strong>{providers.find(p => p.id === link.provider_id)?.label || link.provider_id}</strong><button class="settings-button" disabled={!!purpose || busy} onclick={() => authorize('identity.unlink', async proof => { await identityAPI.delete(`identities/${encodeURIComponent(link.id)}`, { data: { recent_proof: proof } }); returnToLogin(); })}>Unlink account</button></div><p class="settings-note break-all">{link.issuer} · {link.subject}</p>{#if link.email}<p class="settings-note">{link.email} {link.email_verified ? '(verified)' : '(unverified)'}</p>{/if}</li>{/each}</ul>
      <label class="max-w-md">Identity provider<select bind:value={provider}><option value="">Choose provider</option>{#each providers as p}<option value={p.id}>{p.label}</option>{/each}</select></label>
      {#if linkProof}<button class="settings-primary" disabled={!provider || busy} onclick={link}>Open provider and link account</button>{:else}<button class="settings-button" disabled={!provider || !!purpose || busy} onclick={() => authorize('identity.link', async proof => { linkProof = proof; })}>Verify to link account</button>{/if}
      {@render verification('identity.')}
    </section>
    {/if}
</div>
