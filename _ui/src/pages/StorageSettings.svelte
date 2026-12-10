<script lang="ts">
  import { onMount } from 'svelte';
  import { SquareCheck, Loader2, SquareX } from 'lucide-svelte';
  import { storeNavbar } from '@/lib/store/store.svelte';
  import { isNativeAdmin } from '@/lib/store/auth.svelte';
  import {
    MEDIA_ALLOWED_LABEL,
    emptyStorageSettings,
    getStorageSettings,
    isStorageSettingsConflict,
    mediaErrorMessage,
    storageSettingsErrorMessage,
    putStorageSettings,
    testStorageSettings,
    type StorageBackend,
    type StorageSettings,
  } from '@/lib/api/media';

  storeNavbar.title = 'Storage';

  let settings = $state<StorageSettings | null>(null);
  let busy = $state(false);
  let testing = $state(false);
  let error = $state('');
  let notice = $state('');
  /** A 409 means the stored version moved on; offer a reload, never clobber. */
  let conflict = $state(false);
  let testResult = $state<{ ok: boolean; message: string } | null>(null);

  /** The secret is write-only: the server always returns `''`. */
  let secretInput = $state('');
  let replacingSecret = $state(false);
  let secretEditable = $derived(!settings?.secret_access_key_set || replacingSecret);

  /** The GCS key is write-only too; removing it falls back to the server's ADC. */
  let gcsKeyInput = $state('');
  let replacingGCSKey = $state(false);
  let clearingGCSKey = $state(false);
  let gcsKeyEditable = $derived(!settings?.gcs_credentials_set || replacingGCSKey || clearingGCSKey);
  let gcsKeyFile = $state<HTMLInputElement>();

  async function loadGCSKeyFile(files: FileList | null) {
    const file = files?.[0];
    if (!file) return;
    if (file.size > 64 * 1024) { error = 'That file is too large to be a service-account key.'; return; }
    gcsKeyInput = await file.text();
    clearingGCSKey = false;
    if (gcsKeyFile) gcsKeyFile.value = '';
  }

  function resetGCSKey() {
    gcsKeyInput = '';
    replacingGCSKey = false;
    clearingGCSKey = false;
  }

  /** Client-side guard for the shapes the server rejects with a 400. */
  function checkForm(s: StorageSettings): string {
    if (s.backend === 'filesystem') {
      const root = s.filesystem.root.trim();
      if (!root) return 'Enter the folder durable objects are written to.';
      if (!root.startsWith('/')) return 'The folder must be an absolute path, starting with "/".';
      return '';
    }
    if (s.backend === 's3') {
      if (!s.s3.endpoint.trim()) return 'Enter the S3 endpoint URL.';
      if (!/^https?:\/\//i.test(s.s3.endpoint.trim())) return 'The endpoint must start with http:// or https://.';
      if (!s.s3.bucket.trim()) return 'Enter the bucket name.';
      return '';
    }
    if (s.backend === 'gcs') {
      if (!s.gcs.bucket.trim()) return 'Enter the bucket name.';
      if (s.gcs.bucket.includes('/')) return 'Enter only the bucket name, without gs:// or a folder; use Key prefix for folders.';
      if (s.gcs.endpoint.trim() && !/^https?:\/\//i.test(s.gcs.endpoint.trim())) return 'The endpoint must start with http:// or https://.';
      const key = gcsKeyInput.trim();
      if (key) {
        try {
          const parsed = JSON.parse(key);
          if (parsed?.type !== 'service_account' && parsed?.type !== 'authorized_user') return 'The key must be a service-account JSON key file.';
        } catch {
          return 'The key is not valid JSON. Paste the whole downloaded key file.';
        }
      }
      return '';
    }
    return '';
  }

  let problem = $derived(settings ? checkForm(settings) : '');

  /** The document to submit: the typed secret, or `''` to keep the stored one. */
  function formSettings(): StorageSettings {
    const s = settings!;
    return {
      ...s,
      s3: { ...s.s3, secret_access_key: secretEditable ? secretInput : '' },
      gcs: { ...s.gcs, credentials_json: gcsKeyEditable && !clearingGCSKey ? gcsKeyInput : '' },
    };
  }

  async function load() {
    busy = true;
    error = notice = '';
    conflict = false;
    testResult = null;
    try {
      settings = await getStorageSettings();
      settings.gcs ??= { bucket: '', prefix: '', credentials_json: '', endpoint: '' };
      secretInput = '';
      replacingSecret = false;
      resetGCSKey();
    } catch (e) {
      // A never-configured installation still deserves a usable form.
      settings ??= emptyStorageSettings();
      error = mediaErrorMessage(e, 'Could not load storage settings. Retry when the server is available.');
    } finally {
      busy = false;
    }
  }

  onMount(() => {
    if (isNativeAdmin()) void load();
    return () => { secretInput = ''; gcsKeyInput = ''; };
  });

  function selectBackend(value: string) {
    if (!settings) return;
    settings.backend = value as StorageBackend;
    if (value === 's3' && !settings.s3.region.trim()) {
      settings.s3.region = 'us-east-1';
      settings.s3.use_path_style = true;
    }
    testResult = null;
    notice = error = '';
  }

  async function save(e: SubmitEvent) {
    e.preventDefault();
    if (!settings || busy) return;
    const invalid = checkForm(settings);
    if (invalid) { error = invalid; return; }
    busy = true;
    error = notice = '';
    conflict = false;
    try {
      settings = await putStorageSettings(formSettings(), { clearGCSCredentials: clearingGCSKey });
      secretInput = '';
      replacingSecret = false;
      resetGCSKey();
      notice = settings.backend
        ? 'Storage settings saved. New images in Chats use this durable backend.'
        : 'Storage is now disabled. New images in Chats will not be saved to conversation history.';
    } catch (err) {
      conflict = isStorageSettingsConflict(err);
      error = storageSettingsErrorMessage(err);
    } finally {
      busy = false;
    }
  }

  /** Probes the submitted values, so it works before the first save. */
  async function runTest() {
    if (!settings || testing) return;
    const invalid = checkForm(settings);
    if (invalid) { testResult = { ok: false, message: invalid }; return; }
    testing = true;
    testResult = null;
    try {
      const res = await testStorageSettings(formSettings(), { clearGCSCredentials: clearingGCSKey });
      testResult = { ok: res?.ok === true, message: res?.message || '' };
    } catch (err) {
      testResult = { ok: false, message: mediaErrorMessage(err, storageSettingsErrorMessage(err)) };
    } finally {
      testing = false;
    }
  }
</script>

<svelte:head><title>AT | Storage</title></svelte:head>

<div class="settings-page settings-form">
  <header>
    <h1 class="settings-title">Storage</h1>
    <p class="settings-subtitle">
      The shared durable object backend for AT. Chat images use it today; Files, assets and developer-space snapshots
      will move onto the same backend without exposing its credentials to those consumers.
    </p>
  </header>

  {#if !isNativeAdmin()}
    <p class="settings-note">Only installation administrators can configure storage.</p>
  {:else}
    {#if error}
      <p role="alert" class="settings-error">
        {error}
        {#if conflict}
          <button type="button" class="settings-button ml-2 align-middle" disabled={busy} onclick={load}>Reload saved settings</button>
        {/if}
      </p>
    {/if}
    {#if notice}<p role="status" class="settings-note">{notice}</p>{/if}

    <button class="settings-button" disabled={busy} onclick={load}>{busy ? 'Working…' : 'Reload settings'}</button>

    {#if settings}
      <form class="settings-section" onsubmit={save}>
        <fieldset disabled={!isNativeAdmin() || busy} class="space-y-5">
          <h2 class="settings-section-title">Backend</h2>
          <label>
            Storage backend
            <select value={settings.backend} onchange={e => selectBackend(e.currentTarget.value)}>
              <option value="">Disabled — do not store durable objects</option>
              <option value="filesystem">Local folder on the server</option>
              <option value="s3">S3-compatible object storage</option>
              <option value="gcs">Google Cloud Storage bucket</option>
            </select>
          </label>

          {#if settings.backend === ''}
            <p class="settings-note">
              Storage is off. Images in Chats are still sent to the model for the turn you send them in, but
              conversation history keeps only a “not saved to history” placeholder, so reopening the conversation — or
              re-sending it to a model — will not include the image. Pick a backend to keep them.
            </p>
          {:else if settings.backend === 'filesystem'}
            <label>
              Folder
              <input
                bind:value={settings.filesystem.root}
                placeholder="/var/lib/at/storage"
                spellcheck="false"
                autocomplete="off"
                aria-describedby="media-root-help"
              />
            </label>
            <p class="settings-note" id="media-root-help">
              Must be an <strong>absolute path</strong> that is writable by the user the AT service runs as. A relative
              path is resolved against the process working directory, which changes with how the service is started —
              so objects could land somewhere you did not expect, or fail to write at all. Put the folder on a volume
              that persists across restarts and is included in your backups.
            </p>
          {:else if settings.backend === 'gcs'}
            <div class="grid sm:grid-cols-2 gap-3">
              <label>
                Bucket
                <input bind:value={settings.gcs.bucket} placeholder="my-at-bucket" spellcheck="false" autocomplete="off" />
              </label>
              <label>
                Key prefix (optional)
                <input bind:value={settings.gcs.prefix} placeholder="at/" spellcheck="false" autocomplete="off" />
              </label>
            </div>

            <div class="space-y-2">
              <span class="block">Service-account key (optional)</span>
              {#if gcsKeyEditable && !clearingGCSKey}
                <textarea
                  bind:value={gcsKeyInput}
                  rows="4"
                  spellcheck="false"
                  autocomplete="off"
                  class="w-full font-mono text-xs"
                  placeholder={settings.gcs_credentials_set ? 'Paste the replacement JSON key' : 'Paste the JSON key, or leave empty to use the server identity'}
                  aria-label="Service-account JSON key"
                  aria-describedby="gcs-key-help"
                ></textarea>
                <input bind:this={gcsKeyFile} type="file" accept="application/json,.json" class="hidden" onchange={(e) => void loadGCSKeyFile(e.currentTarget.files)} />
                <button type="button" class="settings-button" onclick={() => gcsKeyFile?.click()}>Load key file…</button>
              {:else if clearingGCSKey}
                <input value="The stored key will be removed on save" readonly aria-describedby="gcs-key-help" />
              {:else}
                <input value="•••••• (stored)" readonly aria-describedby="gcs-key-help" />
              {/if}
              {#if settings.gcs_credentials_set}
                <div class="flex flex-wrap gap-2">
                  {#if replacingGCSKey || clearingGCSKey}
                    <button type="button" class="settings-button" onclick={resetGCSKey}>Keep the stored key</button>
                  {:else}
                    <button type="button" class="settings-button" onclick={() => { replacingGCSKey = true; gcsKeyInput = ''; }}>Replace stored key</button>
                    <button type="button" class="settings-button" onclick={() => { clearingGCSKey = true; gcsKeyInput = ''; }}>Remove key, use server identity</button>
                  {/if}
                </div>
              {/if}
            </div>
            <p class="settings-note" id="gcs-key-help">
              Without a key, AT uses the server's Google identity (Application Default Credentials):
              <code class="font-mono">GOOGLE_APPLICATION_CREDENTIALS</code>, <code class="font-mono">gcloud auth application-default login</code>,
              or the attached service account / workload identity on GCE, Cloud Run and GKE. The identity needs
              <strong>Storage Object Admin</strong> (or object create, get, list and delete) on the bucket. A stored key is
              encrypted and never sent back to this page.
            </p>

            <details>
              <summary class="cursor-pointer text-xs text-dark-text-secondary">Advanced</summary>
              <label class="mt-2 block">
                Endpoint URL (optional)
                <input bind:value={settings.gcs.endpoint} type="url" placeholder="https://storage.googleapis.com" spellcheck="false" autocomplete="off" />
              </label>
              <p class="settings-note">
                Only for an emulator such as fake-gcs-server. With an endpoint and no key, requests are sent without credentials.
              </p>
            </details>
          {:else}
            <div class="grid sm:grid-cols-2 gap-3">
              <label>
                Endpoint URL
                <input bind:value={settings.s3.endpoint} type="url" placeholder="https://s3.us-east-1.amazonaws.com" spellcheck="false" autocomplete="off" />
              </label>
              <label>
                Region (optional)
                <input bind:value={settings.s3.region} placeholder="us-east-1" spellcheck="false" autocomplete="off" />
              </label>
              <label>
                Bucket
                <input bind:value={settings.s3.bucket} placeholder="at-media" spellcheck="false" autocomplete="off" />
              </label>
              <label>
                Key prefix
                <input bind:value={settings.s3.prefix} placeholder="playground/" spellcheck="false" autocomplete="off" />
              </label>
              <label>
                Access key ID
                <input bind:value={settings.s3.access_key_id} spellcheck="false" autocomplete="off" />
              </label>
              <label>
                Secret access key
                {#if secretEditable}
                  <input
                    bind:value={secretInput}
                    type="password"
                    autocomplete="new-password"
                    placeholder={settings.secret_access_key_set ? 'Enter the replacement secret' : 'Enter the secret access key'}
                    aria-describedby="media-secret-help"
                  />
                {:else}
                  <input value="•••••• (stored)" readonly aria-describedby="media-secret-help" />
                {/if}
              </label>
            </div>

            <p class="settings-note" id="media-secret-help">
              {#if settings.secret_access_key_set}
                A secret access key is stored. It is never sent back to this page, so it cannot be shown or copied.
                {#if secretEditable}
                  Leave this field <strong>blank</strong> to keep the stored secret; type a new value to replace it.
                {:else}
                  Saving keeps the stored secret unchanged.
                {/if}
              {:else}
                No secret access key is stored yet.
              {/if}
            </p>
            <p class="settings-note">
              MinIO defaults to <code class="font-mono">us-east-1</code>. Leave Region blank to use that value;
              enter another region only when your MinIO server was explicitly configured with one. SigV4 includes the
              region in its signature, so an arbitrary value is rejected with a 400 response.
            </p>
            {#if settings.secret_access_key_set}
              <button
                type="button"
                class="settings-button"
                onclick={() => { replacingSecret = !replacingSecret; secretInput = ''; }}
              >
                {replacingSecret ? 'Keep the stored secret' : 'Replace stored secret'}
              </button>
            {/if}

            <label><input type="checkbox" bind:checked={settings.s3.use_path_style} />Use path-style URLs</label>
            <p class="settings-note">
              Path-style addressing (<code class="font-mono">endpoint/bucket/key</code>) is required for MinIO and
              Cloudflare R2, and is the safer default for self-hosted gateways. Leave it off for AWS S3, which uses
              virtual-hosted addressing. Any S3-compatible provider works — Backblaze B2, Wasabi, Ceph, DigitalOcean
              Spaces — as long as the endpoint, region and credentials match what that provider expects.
            </p>
          {/if}

          <p class="settings-note">
            Chat attachments use this backend and stream without an application-level storage size limit. It stores
            {MEDIA_ALLOWED_LABEL}; the type is detected from the file contents, not its name. Configuration version
            {settings.version}.
          </p>

          <div class="flex flex-wrap items-center gap-3">
            <button class="settings-primary" disabled={busy || !!problem}>Save storage settings</button>
            <button type="button" class="settings-button" disabled={testing || !settings.backend} onclick={runTest}>
              {testing ? 'Testing…' : 'Test connection'}
            </button>
            {#if problem}<span class="settings-error">{problem}</span>{/if}
          </div>

          <div aria-live="polite" class="min-h-6">
            {#if testing}
              <p class="settings-note flex items-center gap-2"><Loader2 size={14} class="animate-spin shrink-0" />Testing the settings in this form…</p>
            {:else if testResult?.ok}
              <p class="settings-note flex items-center gap-2 text-green-300">
                <SquareCheck size={14} class="shrink-0" />Connection succeeded. These settings are not saved yet.
              </p>
            {:else if testResult}
              <p class="settings-error flex items-start gap-2">
                <SquareX size={14} class="shrink-0 mt-1" />
                <span>Connection failed: <span class="break-all">{testResult.message || 'the server did not report a reason.'}</span></span>
              </p>
            {/if}
          </div>

          <p class="settings-note">
            Test connection probes the values currently in this form without saving them, so credentials can be
            verified before the first save.
          </p>
        </fieldset>
      </form>
    {/if}
  {/if}
</div>
