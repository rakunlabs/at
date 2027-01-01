<script lang="ts">
  import { Check, CircleAlert, Loader2 } from 'lucide-svelte';
  import { STAGES, STAGE_LABELS, stageStates, type TaskWork } from '@/lib/helper/task-work';

  let { work }: { work: TaskWork } = $props();
  const states = $derived(stageStates(work));
  const tone = { todo: 'text-dark-text-faint', running: 'text-oc-peach', passed: 'text-oc-green', failed: 'text-oc-red', waiting: 'text-oc-peach' };
  const words = { todo: 'not started', running: 'running', passed: 'passed', failed: 'failed', waiting: 'waiting' };
</script>

<ol class="flex flex-wrap items-center gap-x-2 gap-y-1 text-xs" aria-label="Stages">
  {#each STAGES as stage, i (stage)}
    {@const state = states[stage]}
    {#if i}<li aria-hidden="true" class="h-px w-3 bg-dark-border"></li>{/if}
    <li class={['inline-flex items-center gap-1', tone[state]]} aria-current={state === 'running' || state === 'waiting' ? 'step' : undefined}>
      {#if state === 'running'}<Loader2 size={11} class="animate-spin motion-reduce:animate-none" />{:else if state === 'passed'}<Check size={11} />{:else if state === 'failed'}<CircleAlert size={11} />{/if}
      {STAGE_LABELS[stage]}<span class="sr-only">: {words[state]}</span>
    </li>
  {/each}
</ol>
