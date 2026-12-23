<script lang="ts">
  import AuthShell from './AuthShell.svelte';
  import AuthenticatorEnrollment from './AuthenticatorEnrollment.svelte';
  import RecentAuth from './RecentAuth.svelte';
  import { identityAPI, type AuthenticatorEnrollment as Enrollment } from '../api/identity';

  let { onlogout }: { onlogout: () => void } = $props();
  let enrollment = $state<Enrollment | null>(null);
</script>

<AuthShell title="Set up an authenticator" subtitle="This installation requires a second sign-in step." width="md">
  {#if enrollment}
    <AuthenticatorEnrollment {enrollment} oncancel={() => enrollment = null} />
  {:else}
    <p class="settings-note">Use an authenticator app such as Google Authenticator, 1Password or Aegis. You will save backup codes and sign in again at the end.</p>
    <RecentAuth purpose="totp.enroll" onproof={async proof => { enrollment = (await identityAPI.post<Enrollment>('totp/enroll', { proof })).data; }} oncancel={onlogout} cancelLabel="Sign out" />
  {/if}
</AuthShell>
