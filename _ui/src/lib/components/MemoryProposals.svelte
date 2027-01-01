<script lang="ts">
  import { untrack } from 'svelte';
  import { Check, Loader2, X } from 'lucide-svelte';
  import { decideMemoryProposal, listMemoryProposals, type MemoryProposal } from '@/lib/api/memory';
  import { renderMemoryMarkdown } from '@/lib/helper/memory-markdown';
  import { addToast } from '@/lib/store/toast.svelte';

  interface Props {
    /** Changes when new proposals may exist. */
    refresh: number;
    vaultLabel: (id: string) => string;
    /** A change was applied; the notes list is stale. */
    onapplied: () => void;
  }

  let { refresh, vaultLabel, onapplied }: Props = $props();

  let proposals = $state<MemoryProposal[]>([]);
  let open = $state('');
  let busy = $state('');

  const actionLabel = { create: 'New note', append: 'Add to', replace: 'Rewrite', delete: 'Delete' } as const;

  async function load() {
    try {
      proposals = await listMemoryProposals();
    } catch (e: any) {
      addToast(e?.response?.data?.message || 'Could not load proposed memory changes.', 'alert');
    }
  }

  async function decide(p: MemoryProposal, approve: boolean) {
    busy = p.id;
    try {
      await decideMemoryProposal(p.id, approve);
      if (approve) onapplied();
    } catch (e: any) {
      addToast(e?.response?.status === 409
        ? 'The note changed since this was proposed. Reject it, or edit the note yourself.'
        : e?.response?.data?.message || 'Could not apply the change.', 'alert');
    } finally {
      busy = '';
      await load();
    }
  }

  $effect(() => { void refresh; untrack(() => void load()); });
</script>

{#if proposals.length}
  <section aria-label="Proposed memory changes" class="max-h-[45%] shrink-0 overflow-y-auto border-b border-dark-border">
    <h2 class="px-3 py-2 text-xs text-oc-peach">{proposals.length} proposed {proposals.length === 1 ? 'change' : 'changes'} waiting for you</h2>
    <ul>
      {#each proposals as p (p.id)}
        <li class="border-t border-dark-border-subtle px-3 py-2 text-xs">
          <div class="flex flex-wrap items-center gap-2">
            <button type="button" aria-expanded={open === p.id} onclick={() => (open = open === p.id ? '' : p.id)} class="min-w-0 flex-1 text-left">
              <span class={p.action === 'delete' ? 'text-oc-red' : 'text-dark-text-secondary'}>{actionLabel[p.action]}</span>
              <span class="break-words text-dark-text">{p.note}</span>
              <span class="text-dark-text-muted">in {vaultLabel(p.vault)}</span>
              <span class="block text-[11px] text-dark-text-muted">{p.reason || p.source}</span>
            </button>
            <button type="button" disabled={!!busy} onclick={() => void decide(p, true)} class="inline-flex min-h-8 items-center gap-1 border border-dark-border px-2 text-dark-text hover:bg-dark-elevated disabled:opacity-40">
              {#if busy === p.id}<Loader2 size={12} class="animate-spin motion-reduce:animate-none" />{:else}<Check size={12} />{/if}Approve
            </button>
            <button type="button" disabled={!!busy} onclick={() => void decide(p, false)} class="inline-flex min-h-8 items-center gap-1 border border-dark-border px-2 text-dark-text-secondary hover:bg-dark-elevated disabled:opacity-40"><X size={12} />Reject</button>
          </div>
          {#if open === p.id}
            <div class="mt-2 grid gap-3 md:grid-cols-2">
              {#if p.current}
                <div class="min-w-0">
                  <h3 class="mb-1 text-[11px] text-dark-text-muted">Now</h3>
                  <div class="markdown-body max-h-72 overflow-y-auto border border-dark-border-subtle p-2">{@html renderMemoryMarkdown(p.current)}</div>
                </div>
              {/if}
              {#if p.content}
                <div class="min-w-0">
                  <h3 class="mb-1 text-[11px] text-dark-text-muted">{p.action === 'append' ? 'Text to add' : 'Proposed'}</h3>
                  <div class="markdown-body max-h-72 overflow-y-auto border border-dark-border-subtle p-2">{@html renderMemoryMarkdown(p.content)}</div>
                </div>
              {/if}
              <p class="text-[11px] text-dark-text-muted md:col-span-2">{p.source}</p>
            </div>
          {/if}
        </li>
      {/each}
    </ul>
  </section>
{/if}
