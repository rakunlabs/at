<script lang="ts">
  import { ClipboardList } from 'lucide-svelte';
  import { getTaskWork } from '@/lib/api/task-work';
  import { workLine, type TaskWork } from '@/lib/helper/task-work';
  import TaskStageLine from './TaskStageLine.svelte';

  // The live state of a task inside a channel thread. Deciding happens on the
  // task, where the result can be seen.
  let { taskId, title }: { taskId: string; title: string } = $props();
  let work = $state<TaskWork | null>(null);
  let hidden = $state(false);

  $effect(() => {
    const id = taskId;
    let gone = false;
    let timer: ReturnType<typeof setTimeout>;
    const load = async () => {
      if (!document.hidden) {
        try {
          const next = await getTaskWork(id);
          if (gone) return;
          work = next;
          hidden = false;
        } catch (e: any) {
          if (gone) return;
          hidden = [403, 404].includes(e?.response?.status);
          if (hidden) return;
        }
      }
      if (!gone) timer = setTimeout(load, work?.status === 'running' ? 4000 : 15000);
    };
    void load();
    return () => { gone = true; clearTimeout(timer); };
  });
</script>

{#if !hidden}
  <a href={`#/tasks/${taskId}`} class="my-1 block max-w-2xl border border-dark-border hover:border-accent focus-visible:outline-2 focus-visible:outline-accent">
    <span class="flex items-center gap-2 border-b border-dark-border px-3 py-1.5 text-xs"><ClipboardList size={13} class="shrink-0 text-dark-text-muted" /><span class="min-w-0 flex-1 truncate text-dark-text">{work?.title || title}</span>
      {#if work}<span class={['max-w-64 truncate', work.status === 'waiting' ? 'text-oc-peach' : 'text-dark-text-muted']}>{workLine(work)}</span>{/if}</span>
    <span class="block px-3 py-2">{#if work}<TaskStageLine {work} />{:else}<span class="text-xs text-dark-text-muted">Open the task</span>{/if}</span>
  </a>
{/if}
