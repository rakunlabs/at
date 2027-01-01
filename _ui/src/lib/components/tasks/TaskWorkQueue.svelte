<script lang="ts">
  import { listTaskWork } from '@/lib/api/task-work';
  import { workGroups, workLine, type TaskWork } from '@/lib/helper/task-work';
  import TaskStageLine from './TaskStageLine.svelte';

  // What agents are working on and what waits for a person. Empty, it shows
  // nothing; the task list below is complete without it.
  let list = $state<TaskWork[]>([]);
  const groups = $derived(workGroups(list));

  $effect(() => {
    let gone = false;
    let timer: ReturnType<typeof setTimeout>;
    const load = async () => {
      if (!document.hidden) {
        try {
          const next = await listTaskWork();
          if (!gone) list = next;
        } catch { /* keep what is shown */ }
      }
      if (!gone) timer = setTimeout(load, 8000);
    };
    void load();
    return () => { gone = true; clearTimeout(timer); };
  });
</script>

{#if groups.length}
  <div class="mb-4 max-h-64 shrink-0 overflow-y-auto border border-dark-border">
    {#each groups as group (group.id)}
      <section aria-label={group.label}>
        <h3 class="border-b border-dark-border-subtle px-4 py-1.5 text-xs font-medium text-dark-text-secondary">{group.label} ({group.items.length})</h3>
        <ul>
          {#each group.items as work (work.task_id)}
            <li class="border-b border-dark-border-subtle">
              <a href={`#/tasks/${work.task_id}`} class="flex flex-wrap items-center gap-x-4 gap-y-1 px-4 py-2 hover:bg-dark-surface focus-visible:outline-2 focus-visible:-outline-offset-2 focus-visible:outline-accent">
                <span class="min-w-0 flex-1 truncate text-sm text-dark-text">{work.title}</span>
                <span class={['max-w-72 truncate text-xs', work.status === 'waiting' ? 'text-oc-peach' : 'text-dark-text-secondary']}>{workLine(work)}</span>
                <TaskStageLine {work} />
              </a>
            </li>
          {/each}
        </ul>
      </section>
    {/each}
  </div>
{/if}
