<script lang="ts">
  import { onMount } from 'svelte';
  import { Loader2, Trash2, BellRing, BellOff } from 'lucide-svelte';
  import { addToast } from '@/lib/store/toast.svelte';
  import {
    getChannelPushKey, listChannelPushDevices, saveChannelPushDevice, updateChannelPushDevice,
    deleteChannelPushDevice, unsubscribeChannelPush, type ChannelPushDevice, type ChannelPushKind,
  } from '@/lib/api/channels';
  import { CHANNEL_PUSH_KINDS, CHAT_PUSH_KINDS, PUSH_KIND_LABELS, currentPushSubscription, deviceLabel, endpointHash, pushSupport, subscribePush } from '@/lib/helper/channel-push';
  import { formatMessageTime } from '@/lib/helper/format';
  import { channelErrorMessage } from '@/lib/helper/channels';

  /** scope picks the kinds shown: Channels or Chats. Devices are shared, so
   * turning a device on in one place turns it on for both. */
  interface Props { onclose: () => void; scope?: 'channels' | 'chats' }
  let { onclose, scope = 'channels' }: Props = $props();

  const kinds: ChannelPushKind[] = $derived(scope === 'chats' ? [...CHAT_PUSH_KINDS] : [...CHANNEL_PUSH_KINDS]);
  const support = pushSupport();
  let loading = $state(true);
  let busy = $state(false);
  let devices = $state<ChannelPushDevice[]>([]);
  // The endpoint of this browser's subscription, if any.
  let endpoint = $state('');
  let thisDevice = $derived(devices.find(d => d.id === thisDeviceID) || null);
  let thisDeviceID = $state('');
  let permission = $state(typeof Notification === 'undefined' ? 'default' : Notification.permission);

  async function load() {
    loading = true;
    try {
      const sub = await currentPushSubscription().catch(() => null);
      endpoint = sub?.endpoint || '';
      devices = await listChannelPushDevices();
      const hash = endpoint ? await endpointHash(endpoint) : '';
      // A subscription this browser holds but the server no longer lists
      // (removed from another device) stays off until turned on again.
      thisDeviceID = (hash && devices.find(d => d.endpoint_hash === hash)?.id) || '';
    } catch (e: any) {
      addToast(channelErrorMessage(e, 'Could not load notification settings.'), 'alert');
    } finally {
      loading = false;
    }
  }

  async function enable() {
    busy = true;
    try {
      const key = await getChannelPushKey();
      const sub = await subscribePush(key);
      permission = Notification.permission;
      const saved = await saveChannelPushDevice(sub.toJSON(), deviceLabel(navigator.userAgent));
      endpoint = sub.endpoint;
      thisDeviceID = saved.id;
      devices = [...devices.filter(d => d.id !== saved.id), saved];
      addToast('Notifications are on for this device.', 'info');
    } catch (e: any) {
      permission = typeof Notification === 'undefined' ? 'default' : Notification.permission;
      addToast(e?.response?.data?.message || e?.message || 'Could not turn notifications on.', 'alert');
    } finally {
      busy = false;
    }
  }

  async function disable() {
    busy = true;
    try {
      const sub = await currentPushSubscription();
      if (sub) {
        await unsubscribeChannelPush(sub.endpoint);
        await sub.unsubscribe();
      }
      devices = devices.filter(d => d.id !== thisDeviceID);
      thisDeviceID = '';
      endpoint = '';
    } catch (e: any) {
      addToast(channelErrorMessage(e, 'Could not turn notifications off.'), 'alert');
    } finally {
      busy = false;
    }
  }

  async function toggleKind(d: ChannelPushDevice, kind: ChannelPushKind) {
    const next = d.kinds.includes(kind) ? d.kinds.filter(k => k !== kind) : [...d.kinds, kind];
    await update(d, next, d.preview);
  }

  async function update(d: ChannelPushDevice, nextKinds: ChannelPushKind[], preview: boolean) {
    try {
      const saved = await updateChannelPushDevice(d.id, nextKinds, preview);
      devices = devices.map(x => (x.id === saved.id ? saved : x));
    } catch (e: any) {
      addToast(channelErrorMessage(e, 'Could not save.'), 'alert');
    }
  }

  async function remove(d: ChannelPushDevice) {
    try {
      await deleteChannelPushDevice(d.id);
      devices = devices.filter(x => x.id !== d.id);
      if (d.id === thisDeviceID) {
        thisDeviceID = '';
        const sub = await currentPushSubscription().catch(() => null);
        await sub?.unsubscribe().catch(() => {});
        endpoint = '';
      }
    } catch (e: any) {
      addToast(channelErrorMessage(e, 'Could not remove the device.'), 'alert');
    }
  }

  onMount(() => {
    if (support === 'supported') void load();
    else loading = false;
  });
</script>

<div class="space-y-4 text-sm">
  {#if scope === 'chats'}
    <p class="text-xs text-dark-text-secondary">Get a notification on this device when a background run finishes or asks you something (a question or a command approval), even with AT closed. Nothing is sent while this conversation is open in front of you. Background mode must be on for the conversation. Each device is set up separately, only for this workspace, and shares its settings with Channels notifications.</p>
  {:else}
    <p class="text-xs text-dark-text-secondary">Get a notification on this device when something in Channels waits for you, even with AT closed. Each device is set up separately and only for this workspace.</p>
  {/if}

  {#if support === 'insecure'}
    <p class="border border-dark-border px-3 py-2 text-xs text-dark-text-secondary">Notifications need AT to be opened over HTTPS.</p>
  {:else if support === 'install'}
    <p class="border border-dark-border px-3 py-2 text-xs text-dark-text-secondary">On iPhone and iPad, add AT to the home screen first (Share → Add to Home Screen), then open it from there to turn notifications on.</p>
  {:else if support === 'unsupported'}
    <p class="border border-dark-border px-3 py-2 text-xs text-dark-text-secondary">This browser does not support push notifications.</p>
  {:else if loading}
    <div class="flex justify-center py-4"><Loader2 size={16} class="animate-spin text-dark-text-muted" /></div>
  {:else}
    <div class="flex flex-wrap items-center gap-2 border border-dark-border px-3 py-2">
      {#if thisDevice}
        <BellRing size={14} class="text-oc-green" />
        <span class="flex-1 text-dark-text">On for this device</span>
        <button onclick={disable} disabled={busy} class="border border-dark-border px-2 py-1 text-xs text-dark-text hover:bg-dark-elevated disabled:opacity-40">Turn off</button>
      {:else}
        <BellOff size={14} class="text-dark-text-muted" />
        <span class="flex-1 text-dark-text-secondary">{permission === 'denied' ? 'Blocked in this browser. Allow notifications for this site in its settings, then try again.' : 'Off for this device'}</span>
        <button onclick={enable} disabled={busy} class="border border-accent bg-accent px-2 py-1 text-xs text-dark-base disabled:opacity-40">{busy ? 'Turning on…' : endpoint ? 'Turn on again' : 'Turn on'}</button>
      {/if}
    </div>

    {#if devices.length}
      <ul class="border border-dark-border">
        {#each devices as d (d.id)}
          <li class="space-y-2 border-b border-dark-border px-3 py-2 last:border-b-0">
            <div class="flex items-center gap-2">
              <span class="min-w-0 flex-1 truncate text-dark-text">{d.label || d.host}{#if d.id === thisDeviceID}<span class="ml-1 text-xs text-dark-text-muted">(this device)</span>{/if}</span>
              <span class="text-[11px] text-dark-text-muted">{d.last_success_at ? 'Last delivered ' + formatMessageTime(d.last_success_at) : 'Nothing delivered yet'}</span>
              <button onclick={() => remove(d)} aria-label={`Remove ${d.label || d.host}`} title="Remove" class="flex size-6 items-center justify-center text-dark-text-muted hover:text-oc-red"><Trash2 size={13} /></button>
            </div>
            <div class="grid gap-1 sm:grid-cols-2">
              {#each kinds as kind (kind)}
                <label class="flex items-center gap-2 text-xs text-dark-text-secondary">
                  <input type="checkbox" checked={d.kinds.includes(kind)} onchange={() => toggleKind(d, kind)} />{PUSH_KIND_LABELS[kind]}
                </label>
              {/each}
            </div>
            <label class="flex items-start gap-2 text-xs text-dark-text-secondary">
              <input type="checkbox" checked={d.preview} onchange={() => update(d, d.kinds, !d.preview)} class="mt-0.5" />
              <span>Show message text<span class="block text-[11px] text-dark-text-muted">Off: only who wrote and where. The text then never leaves AT through the browser's push service.</span></span>
            </label>
          </li>
        {/each}
      </ul>
    {/if}
  {/if}

  <div class="flex justify-end">
    <button type="button" onclick={onclose} class="border border-dark-border px-3 py-1.5 text-dark-text">Close</button>
  </div>
</div>
