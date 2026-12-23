<script lang="ts">
  import { untrack } from 'svelte';
  import { X } from 'lucide-svelte';
  import type { WorkflowSettings } from '@/lib/api/workflows';

  let { settings = {}, readonly = false, onapply, onclose }: {
    settings?: WorkflowSettings;
    readonly?: boolean;
    onapply: (settings: WorkflowSettings) => void;
    onclose: () => void;
  } = $props();

  let parallel = $state(untrack(() => !!settings.parallel));
  let durable = $state(untrack(() => !!settings.durable));
  let minutes = $state<number | null>(untrack(() => settings.timeout_seconds ? settings.timeout_seconds / 60 : null));
  let invalid = $derived(minutes != null && (!(minutes > 0) || minutes > 10080));
  let panel: HTMLDivElement | undefined = $state();
  $effect(() => { panel?.focus(); });

  function apply() {
    const next: WorkflowSettings = {};
    if (parallel) next.parallel = true;
    if (durable) next.durable = true;
    if (minutes) next.timeout_seconds = Math.max(1, Math.round(minutes * 60));
    onapply(next);
  }
</script>

<svelte:window onkeydown={event => { if (event.key === 'Escape') onclose(); }} />
<!-- svelte-ignore a11y_no_static_element_interactions, a11y_click_events_have_key_events -->
<div class="fixed inset-0 z-[100] flex items-start justify-center bg-black/50 p-4 sm:pt-20" onclick={event => { if (event.target === event.currentTarget) onclose(); }}>
  <div bind:this={panel} role="dialog" aria-modal="true" aria-label="Workflow settings" tabindex="-1" class="w-full max-w-lg border border-dark-border bg-dark-surface outline-none">
    <header class="flex items-center justify-between border-b border-dark-border px-4 py-3">
      <h2 class="text-sm font-medium text-dark-text">Workflow settings</h2>
      <button onclick={onclose} aria-label="Close" class="p-1 text-dark-text-secondary hover:text-dark-text"><X size={16} /></button>
    </header>
    <fieldset disabled={readonly} class="space-y-5 p-4 text-sm text-dark-text">
      <label class="flex items-start gap-3">
        <input type="checkbox" bind:checked={parallel} class="mt-1" />
        <span>Run independent steps at the same time
          <span class="mt-1 block text-xs leading-relaxed text-dark-text-secondary">Faster when branches do not depend on each other. Leave off if the order of side effects in separate branches matters.</span></span>
      </label>
      <label class="flex items-start gap-3">
        <input type="checkbox" bind:checked={durable} class="mt-1" />
        <span>Survive restarts
          <span class="mt-1 block text-xs leading-relaxed text-dark-text-secondary">Saves progress after every step and continues after a server restart. If the server stops in the middle of a step, the run is blocked for you to check, because repeating the step could send something twice. Steps run one at a time and there is no time limit. Such runs appear under Runs → Durable. Calls that wait for the result are not affected.</span></span>
      </label>
      <label class="block">Time limit (minutes)
        <input type="number" min="0.1" max="10080" step="any" bind:value={minutes} placeholder="No limit" class="mt-1 w-full border border-dark-border-subtle bg-dark-elevated px-2 py-1.5 text-sm" />
        <span class="mt-1 block text-xs {invalid ? 'text-red-400' : 'text-dark-text-secondary'}">The run fails when it takes longer. Up to 7 days (10080 minutes).</span>
      </label>
    </fieldset>
    <footer class="flex items-center justify-between gap-2 border-t border-dark-border px-4 py-3">
      <p class="text-xs text-dark-text-muted">Saved with the workflow.</p>
      <div class="flex gap-2">
        <button onclick={onclose} class="border border-dark-border-subtle px-3 py-1.5 text-xs text-dark-text">Cancel</button>
        {#if !readonly}<button onclick={apply} disabled={invalid} class="bg-accent px-3 py-1.5 text-xs text-dark-base disabled:opacity-50">Apply</button>{/if}
      </div>
    </footer>
  </div>
</div>
