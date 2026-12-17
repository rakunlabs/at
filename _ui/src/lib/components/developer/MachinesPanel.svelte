<script lang="ts">
  import { onMount } from 'svelte';
  import { Copy, LoaderCircle, Monitor, Plus, RefreshCw, Trash2, X } from 'lucide-svelte';
  import { addToast } from '@/lib/store/toast.svelte';
  import {
    createDeveloperMachine, deleteDeveloperMachine, listDeveloperMachines, renameDeveloperMachine, renewDeveloperMachinePairing,
    type DeveloperMachine, type DeveloperMachinePairing,
  } from '@/lib/api/developer-spaces';
  import { machineConnectCommands, machineLastSeen } from '@/lib/helper/developer-machines';

  interface Props {
    onclose: () => void;
    /** Called when the list changes, so the space picker can refresh. */
    onchange?: (machines: DeveloperMachine[]) => void;
    /** Opens (or creates) a space on a paired computer. */
    onuse?: (machine: DeveloperMachine) => void;
    /** Label of the use button for a computer ("Open space" when one exists). */
    uselabel?: (machine: DeveloperMachine) => string;
  }

  let { onclose, onchange, onuse, uselabel }: Props = $props();

  let machines = $state<DeveloperMachine[]>([]);
  let loading = $state(true);
  let name = $state('');
  let adding = $state(false);
  let pairing = $state<DeveloperMachinePairing | null>(null);
  let poll: ReturnType<typeof setInterval> | undefined;

  async function load() {
    try {
      machines = await listDeveloperMachines();
      onchange?.(machines);
      // The pairing box closes once the computer has connected.
      if (pairing && machines.some(m => m.id === pairing!.machine.id && m.online)) {
        addToast(`${pairing.machine.name} is connected.`, 'info');
        pairing = null;
      }
    } catch (e: any) {
      addToast(e?.response?.data?.message || 'Could not load your computers', 'alert');
    } finally {
      loading = false;
    }
  }

  onMount(() => {
    void load();
    poll = setInterval(() => { if (!document.hidden) void load(); }, 5000);
    return () => clearInterval(poll);
  });

  async function add(event: SubmitEvent) {
    event.preventDefault();
    if (!name.trim() || adding) return;
    adding = true;
    try {
      pairing = await createDeveloperMachine(name.trim());
      name = '';
      await load();
    } catch (e: any) {
      addToast(e?.response?.data?.message || 'Could not add the computer', 'alert');
    } finally {
      adding = false;
    }
  }

  async function pairAgain(m: DeveloperMachine) {
    try {
      pairing = await renewDeveloperMachinePairing(m.id);
    } catch (e: any) {
      addToast(e?.response?.data?.message || 'Could not create a pairing command', 'alert');
    }
  }

  async function rename(m: DeveloperMachine) {
    const next = prompt('Name of this computer', m.name)?.trim();
    if (!next || next === m.name) return;
    try {
      await renameDeveloperMachine(m.id, next);
      await load();
    } catch (e: any) {
      addToast(e?.response?.data?.message || 'Could not rename the computer', 'alert');
    }
  }

  async function remove(m: DeveloperMachine) {
    if (!confirm(`Remove ${m.name}? Its connection is closed and its credential stops working. Files on the computer are not touched; spaces on it stay listed until you delete them.`)) return;
    try {
      await deleteDeveloperMachine(m.id);
      if (pairing?.machine.id === m.id) pairing = null;
      await load();
    } catch (e: any) {
      addToast(e?.response?.data?.message || 'Could not remove the computer', 'alert');
    }
  }

  async function copy(text: string) {
    try {
      await navigator.clipboard.writeText(text);
      addToast('Copied.', 'info');
    } catch {
      addToast('Copy failed; select the text instead.', 'alert');
    }
  }

  const commands = $derived(pairing ? machineConnectCommands(pairing) : []);
</script>

<section aria-label="Your computers" class="border-b border-dark-border bg-dark-surface px-3 py-2 text-xs">
  <div class="flex items-center gap-2">
    <Monitor size={14} class="text-dark-text-muted" />
    <h2 class="font-medium text-dark-text">Your computers</h2>
    <span class="text-dark-text-muted">— connect your own machine (home PC, laptop, a server) and create spaces on it. It needs no open port. <a href="#/docs?g=developer-computers" class="underline underline-offset-2 hover:text-dark-text">How it works</a></span>
    <span class="flex-1"></span>
    <button type="button" onclick={onclose} class="p-1 text-dark-text-muted hover:text-dark-text hover:bg-dark-elevated" aria-label="Close"><X size={14} /></button>
  </div>

  {#if loading}
    <p class="mt-2 text-dark-text-muted"><LoaderCircle size={12} class="inline animate-spin motion-reduce:animate-none" /> Loading…</p>
  {:else}
    {#if machines.length}
      <ul class="mt-2 divide-y divide-dark-border border-y border-dark-border">
        {#each machines as m (m.id)}
          <li class="flex flex-wrap items-center gap-x-3 gap-y-1 py-1.5">
            <span class={['size-2 shrink-0', m.online ? 'bg-green-500' : m.paired ? 'bg-dark-text-faint' : 'bg-[var(--oc-peach)]']} title={m.online ? 'Online' : m.paired ? 'Offline' : 'Waiting for pairing'}></span>
            <button type="button" onclick={() => rename(m)} class="font-medium text-dark-text hover:underline" title="Rename">{m.name}</button>
            <span class="text-dark-text-muted">
              {#if !m.paired}waiting for <code class="font-mono">at machine connect</code>
              {:else}{m.online ? 'online' : `offline · ${machineLastSeen(m.last_seen_at)}`}{#if m.os} · {m.os}/{m.arch}{/if}{#if m.hostname} · {m.hostname}{/if}{/if}
            </span>
            {#if m.default_root}<code class="truncate font-mono text-dark-text-faint" title="Shared folder">{m.default_root}</code>{/if}
            <span class="flex-1"></span>
            {#if m.paired && onuse}
              <button type="button" onclick={() => onuse(m)} class="inline-flex items-center gap-1 bg-accent px-2 py-0.5 text-dark-base hover:bg-dark-highest" title="Work in a space on this computer">{uselabel?.(m) || 'Create space'}</button>
            {/if}
            <button type="button" onclick={() => pairAgain(m)} class="inline-flex items-center gap-1 px-1.5 py-0.5 text-dark-text-muted hover:text-dark-text hover:bg-dark-elevated" title="New pairing command (e.g. after reinstalling)"><RefreshCw size={12} /> Pair again</button>
            <button type="button" onclick={() => remove(m)} class="p-1 text-dark-text-muted hover:text-red-300 hover:bg-dark-elevated" aria-label={`Remove ${m.name}`}><Trash2 size={13} /></button>
          </li>
        {/each}
      </ul>
    {:else}
      <p class="mt-2 text-dark-text-muted">No computers yet.</p>
    {/if}

    {#if pairing}
      <div class="mt-2 border border-accent/60 bg-dark-base p-2">
        <p class="text-dark-text">Run this on <strong>{pairing.machine.name}</strong> (works once, for 15 minutes). It shares <code class="font-mono">~/at-workspace</code>; add <code class="font-mono">--root</code> for another folder.</p>
        {#each commands as c (c.label)}
          <p class="mt-2 text-dark-text-muted">{c.label}</p>
          <div class="mt-0.5 flex items-start gap-1">
            <pre class="min-w-0 flex-1 overflow-x-auto whitespace-pre-wrap break-all border border-dark-border bg-dark-surface px-2 py-1 font-mono text-[11px] text-dark-text">{c.command}</pre>
            <button type="button" onclick={() => copy(c.command)} class="p-1 text-dark-text-muted hover:text-dark-text hover:bg-dark-elevated" aria-label={`Copy: ${c.label}`}><Copy size={13} /></button>
          </div>
        {/each}
        <p class="mt-2 text-dark-text-muted">Once it shows online, press <strong>Create space</strong> on its row to work on it. Later runs need only <code class="font-mono">at machine connect</code>. Commands the agents run there execute as the account running it — keep the approval mode in Chats in mind.</p>
      </div>
    {/if}

    <form class="mt-2 flex items-center gap-2" onsubmit={add}>
      <input bind:value={name} placeholder="Name, e.g. Home PC" maxlength="64" class="w-56 border border-dark-border bg-dark-base px-2 py-1 text-sm text-dark-text" />
      <button type="submit" disabled={!name.trim() || adding} class="inline-flex items-center gap-1 bg-accent px-2.5 py-1 text-dark-base disabled:opacity-50">{#if adding}<LoaderCircle size={12} class="animate-spin motion-reduce:animate-none" />{:else}<Plus size={12} />{/if} Add computer</button>
    </form>
  {/if}
</section>
