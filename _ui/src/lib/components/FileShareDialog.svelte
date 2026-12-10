<script lang="ts">
  import { onMount } from 'svelte';
  import { Copy, Loader2, Trash2, X } from 'lucide-svelte';
  import { createFileShare, deleteFileShare, listFileShares, type FileShareLink } from '@/lib/api/files';
  import { deploymentUrl } from '@/lib/helper/deployment-url';
  import { addToast } from '@/lib/store/toast.svelte';

  interface Props {
    path: string;
    onclose: () => void;
  }

  let { path, onclose }: Props = $props();

  const expiryOptions = [
    { label: '1 hour', seconds: 3600 },
    { label: '1 day', seconds: 86400 },
    { label: '7 days', seconds: 7 * 86400 },
    { label: '30 days', seconds: 30 * 86400 },
  ];

  let links = $state<FileShareLink[]>([]);
  let loading = $state(true);
  let creating = $state(false);
  let expiry = $state(7 * 86400);
  // The key is returned once; the link cannot be shown again after closing.
  let createdUrl = $state('');
  let panel = $state<HTMLElement>();

  const controlClass = 'inline-flex h-7 shrink-0 items-center justify-center gap-1.5 border border-dark-border px-2 text-xs text-dark-text-secondary hover:bg-dark-elevated focus-visible:outline-2 focus-visible:outline-offset-2 focus-visible:outline-accent disabled:opacity-40 disabled:cursor-not-allowed';

  function errorText(e: any, fallback: string): string {
    return e?.response?.data?.message || (typeof e?.response?.data === 'string' ? e.response.data : fallback);
  }

  async function load() {
    loading = true;
    try {
      links = await listFileShares(path);
    } catch (e: any) {
      addToast(errorText(e, 'Could not load share links'), 'alert');
    } finally {
      loading = false;
    }
  }

  async function create() {
    creating = true;
    try {
      const result = await createFileShare(path, expiry);
      createdUrl = deploymentUrl(result.url_path);
      await load();
    } catch (e: any) {
      addToast(errorText(e, 'Could not create the link'), 'alert');
    } finally {
      creating = false;
    }
  }

  async function revoke(id: string) {
    try {
      await deleteFileShare(id);
      links = links.filter((link) => link.id !== id);
      addToast('Link revoked', 'info');
    } catch (e: any) {
      addToast(errorText(e, 'Could not revoke the link'), 'alert');
    }
  }

  async function copy() {
    try {
      await navigator.clipboard.writeText(createdUrl);
      addToast('Link copied', 'info');
    } catch {
      addToast('Copy failed; select the link and copy it manually', 'alert');
    }
  }

  function formatDate(value: string): string {
    const date = new Date(value);
    return Number.isNaN(date.getTime()) ? value : date.toLocaleString();
  }

  onMount(() => {
    panel?.focus();
    void load();
  });
</script>

<div class="fixed inset-0 z-50 flex items-start justify-center bg-black/60 p-3 pt-[10vh]" role="presentation" onclick={(e) => { if (e.target === e.currentTarget) onclose(); }}>
  <div
    bind:this={panel}
    tabindex="-1"
    role="dialog"
    aria-modal="true"
    aria-labelledby="file-share-title"
    class="w-full max-w-lg border border-dark-border bg-dark-surface text-dark-text focus:outline-none"
    onkeydown={(e) => { if (e.key === 'Escape') onclose(); }}
  >
    <div class="flex items-center justify-between gap-2 border-b border-dark-border px-4 py-3">
      <div class="min-w-0">
        <h2 id="file-share-title" class="text-sm font-medium">Share link</h2>
        <p class="truncate text-xs text-dark-text-secondary" title={path}>{path}</p>
      </div>
      <button class={controlClass} onclick={onclose} aria-label="Close"><X size={14} /></button>
    </div>
    <div class="space-y-4 p-4 text-xs">
      <p class="text-dark-text-secondary">Anyone with the link can download this file without signing in, until it expires or you revoke it.</p>
      <div class="flex flex-wrap items-center gap-2">
        <label for="file-share-expiry" class="text-dark-text-secondary">Expires in</label>
        <select id="file-share-expiry" bind:value={expiry} class="h-7 border border-dark-border bg-dark-base px-2 text-xs text-dark-text">
          {#each expiryOptions as option}<option value={option.seconds}>{option.label}</option>{/each}
        </select>
        <button class="inline-flex h-7 items-center gap-1.5 bg-accent px-3 text-xs font-medium text-dark-base disabled:opacity-50" disabled={creating} onclick={() => void create()}>
          {#if creating}<Loader2 size={13} class="animate-spin motion-reduce:animate-none" />{/if}Create link
        </button>
      </div>
      {#if createdUrl}
        <div class="space-y-1.5 border border-dark-border p-3">
          <p class="text-dark-text-secondary">Copy it now: it cannot be shown again.</p>
          <div class="flex gap-1.5">
            <input readonly value={createdUrl} aria-label="Share link" class="h-7 min-w-0 flex-1 border border-dark-border bg-dark-base px-2 font-mono text-xs text-dark-text" onfocus={(e) => e.currentTarget.select()} />
            <button class={controlClass} onclick={() => void copy()}><Copy size={13} />Copy</button>
          </div>
        </div>
      {/if}
      <div>
        <h3 class="mb-1.5 text-dark-text-secondary">Active links</h3>
        {#if loading}
          <p role="status" class="flex items-center gap-2 text-dark-text-secondary"><Loader2 size={13} class="animate-spin motion-reduce:animate-none" />Loading…</p>
        {:else if links.length === 0}
          <p class="text-dark-text-faint">No active links.</p>
        {:else}
          <ul class="divide-y divide-dark-border border border-dark-border">
            {#each links as link (link.id)}
              <li class="flex items-center gap-2 px-3 py-1.5">
                <span class="min-w-0 flex-1">
                  <span class="block">Expires {formatDate(link.expires_at)}</span>
                  <span class="block text-dark-text-secondary">Created {formatDate(link.created_at)} · {link.downloads} download{link.downloads === 1 ? '' : 's'}</span>
                </span>
                <button class={`${controlClass} hover:!text-red-400`} onclick={() => void revoke(link.id)} aria-label="Revoke link"><Trash2 size={13} />Revoke</button>
              </li>
            {/each}
          </ul>
        {/if}
      </div>
    </div>
  </div>
</div>
