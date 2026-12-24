<script lang="ts">
  import { Check, ChevronDown, ChevronRight, Loader2, X } from 'lucide-svelte';
  import type { ChannelRunStep } from '@/lib/api/channels';
  import { formatStepTime, stepsSummary } from '@/lib/helper/channels';

  // The tools an answer used. Arguments and results are in the trace.
  let { steps }: { steps: ChannelRunStep[] } = $props();
  let open = $state(false);
</script>

<div class="mt-1 text-[11px] text-dark-text-muted">
  <button type="button" onclick={() => { open = !open; }} aria-expanded={open} class="inline-flex items-center gap-1 hover:text-dark-text focus-visible:outline-2 focus-visible:outline-accent">
    {#if open}<ChevronDown size={11} />{:else}<ChevronRight size={11} />{/if}{stepsSummary(steps)}
  </button>
  {#if open}
    <ol class="mt-1 max-h-60 max-w-lg overflow-y-auto border border-dark-border">
      {#each steps as step, i (i)}
        <li class="flex items-center gap-2 px-2 py-0.5">
          {#if step.status === 'running'}<Loader2 size={11} class="shrink-0 animate-spin text-oc-peach motion-reduce:animate-none" />
          {:else if step.status === 'error'}<X size={11} class="shrink-0 text-oc-red" />
          {:else}<Check size={11} class="shrink-0 text-oc-green" />{/if}
          <span class="min-w-0 flex-1 truncate text-dark-text-secondary">{step.tool}</span>
          <span class="sr-only">{step.status}</span>
          <span class="shrink-0">{step.status === 'running' ? '' : formatStepTime(step.ms)}</span>
        </li>
      {/each}
    </ol>
  {/if}
</div>
