<script lang="ts">
  import { onMount } from 'svelte';
  import QRCode from 'qrcode';
  import { identityAPI, type AuthenticatorEnrollment } from '../api/identity';
  import { securityCodes, storeAuth } from '../store/auth.svelte';

  interface Props { enrollment: AuthenticatorEnrollment; oncancel: () => void }
  let { enrollment, oncancel }: Props = $props();
  let qr = $state('');
  let code = $state('');
  let busy = $state(false);
  let error = $state('');

  onMount(() => {
    QRCode.toDataURL(enrollment.otpauth_uri, { width: 224, margin: 4 }).then(url => qr = url).catch(() => {});
    return () => { qr = code = ''; };
  });

  async function confirm(event: SubmitEvent) {
    event.preventDefault();
    if (busy) return;
    busy = true;
    error = '';
    // Activation ends every session; hold the screen until the codes are saved.
    storeAuth.securityHold = true;
    try { securityCodes.values = (await identityAPI.post('totp/confirm', { enrollment: enrollment.enrollment, code })).data.backup_codes; }
    catch { storeAuth.securityHold = false; error = 'Could not activate the authenticator. Enter a fresh code, or start enrollment again if it expired.'; }
    finally { busy = false; code = ''; }
  }
</script>

<p class="settings-note">Scan this QR code with your authenticator. It is generated locally in your browser. Enrollment expires after five minutes.</p>
{#if qr}<img src={qr} alt="Authenticator enrollment QR code" width="224" height="224" />{/if}
<label>Manual setup key<input readonly value={enrollment.secret} class="font-mono" onclick={e => e.currentTarget.select()} /></label>
<p class="settings-note">Time-based (TOTP), 6 digits, SHA-1, 30-second period.</p>
{#if error}<p role="alert" class="settings-error">{error}</p>{/if}
<form class="space-y-4 max-w-md" onsubmit={confirm}>
  <label>Six-digit code<input bind:value={code} inputmode="numeric" pattern="[0-9]{'{6}'}" required autocomplete="one-time-code" /></label>
  <button class="settings-primary" disabled={busy}>Activate authenticator</button>
  <button type="button" class="settings-button" disabled={busy} onclick={oncancel}>Cancel enrollment</button>
</form>
