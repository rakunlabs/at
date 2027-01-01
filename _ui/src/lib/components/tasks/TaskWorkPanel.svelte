<script lang="ts">
  import { Check, ExternalLink, Pencil, Play, Square, X } from 'lucide-svelte';
  import Markdown from '@/lib/components/Markdown.svelte';
  import type { Agent } from '@/lib/api/agents';
  import { actOnTaskWork, getTaskWork, taskWorkFileURL, type TaskWorkAction } from '@/lib/api/task-work';
  import { workspaceTransport } from '@/lib/api/transport';
  import { formatSize } from '@/lib/helper/developer-space';
  import { approveLabel, diffLineClass, formatCents, partLine, STAGE_LABELS, workActions, workLine, type TaskWork } from '@/lib/helper/task-work';
  import { addToast } from '@/lib/store/toast.svelte';
  import TaskStageLine from './TaskStageLine.svelte';
  import TaskWorkForm from './TaskWorkForm.svelte';

  interface Props {
    taskId: string;
    agents: Agent[];
    defaultAgent?: string;
    /** The task's own status follows its work. */
    onstatus?: () => void;
    /** The panel shows the task's result itself. */
    showsResult?: boolean;
  }
  let { taskId, agents, defaultAgent = '', onstatus, showsResult = $bindable(false) }: Props = $props();

  let work = $state<TaskWork | null>(null);
  let loaded = $state(false);
  let failed = $state('');
  let editing = $state(false);
  let text = $state('');
  let busy = $state(false);

  const can = $derived(work ? workActions(work) : null);
  const d = $derived(work?.deliverable);
  $effect(() => { showsResult = !!d?.version; });
  const history = $derived([...(work?.stages || [])].reverse());
  const agentName = (id?: string) => agents.find(a => a.id === id)?.name || (id ? 'Agent' : 'AT');

  function adopt(next: TaskWork | null) {
    const before = work?.status;
    work = next;
    if (before && next && before !== next.status) onstatus?.();
  }

  // The page follows the work while it is visible; a slow answer for another
  // task is dropped.
  $effect(() => {
    const id = taskId;
    let gone = false;
    let timer: ReturnType<typeof setTimeout>;
    work = null; loaded = false; editing = false; text = '';
    const load = async () => {
      if (!document.hidden) {
        try {
          const next = await getTaskWork(id);
          if (gone) return;
          if (!busy) adopt(next);
          failed = '';
        } catch (e: any) {
          if (gone) return;
          failed = e?.response?.data?.message || 'The work could not be loaded.';
        }
        loaded = true;
      }
      if (!gone) timer = setTimeout(load, work?.status === 'running' ? 3000 : 15000);
    };
    void load();
    return () => { gone = true; clearTimeout(timer); };
  });

  async function act(action: TaskWorkAction) {
    if (!work || busy) return;
    const id = taskId;
    busy = true;
    try {
      const next = await actOnTaskWork(id, action, text.trim(), work.deliverable?.version);
      if (id !== taskId) return;
      adopt(next);
      if (action === 'note') addToast('The agent reads it before its next step.');
      text = '';
      editing = false;
    } catch (e: any) {
      addToast(e?.response?.data?.message || 'That did not work', 'alert');
      if (id === taskId) getTaskWork(id).then(w => { if (id === taskId) adopt(w); }).catch(() => {});
    } finally {
      busy = false;
    }
  }

  const button = 'inline-flex items-center gap-1.5 border border-dark-border px-3 py-1.5 text-xs text-dark-text hover:bg-dark-elevated disabled:opacity-50';
  const primary = 'inline-flex items-center gap-1.5 bg-accent px-3 py-1.5 text-xs text-dark-base hover:bg-accent-hover disabled:opacity-50';
</script>

<section class="border border-dark-border" aria-labelledby="task-work-title">
  <header class="flex flex-wrap items-center gap-x-3 gap-y-1 border-b border-dark-border px-4 py-3">
    <h2 id="task-work-title" class="text-sm font-medium text-dark-text">Work</h2>
    {#if work}
      <span class={['text-xs', work.status === 'waiting' ? 'text-oc-peach' : 'text-dark-text-secondary']} role="status">{workLine(work)}</span>
      <span class="ml-auto text-xs text-dark-text-muted">{work.cost_cents || work.unpriced ? formatCents(work.cost_cents, work.unpriced) : ''}{work.spec.budget_cents ? ` of ${formatCents(work.spec.budget_cents)}` : ''}</span>
      {#if can?.edit && !editing && work.status !== 'draft'}<button onclick={() => { editing = true; }} class="inline-flex items-center gap-1 text-xs text-dark-text-secondary hover:text-dark-text"><Pencil size={11} /> Change</button>{/if}
    {/if}
  </header>

  {#if failed && !work}
    <p class="p-4 text-xs text-oc-red" role="alert">{failed}</p>
  {:else if !loaded}
    <p class="p-4 text-xs text-dark-text-muted">Loading…</p>
  {:else if !work || editing || (work.status === 'draft' && work.mine && !work.parent)}
    {#if !work}<p class="px-4 pt-4 text-xs text-dark-text-secondary">Have agents do this task: one plans and does it, AT runs the checks, another verifies the result, and you approve it.</p>{/if}
    {#key taskId}
      <TaskWorkForm {taskId} {work} {agents} {defaultAgent} onsaved={w => { adopt(w); editing = false; }} onstart={() => act('start')} oncancel={editing ? () => { editing = false; } : undefined} />
    {/key}
  {:else}
    <div class="space-y-4 p-4">
      <TaskStageLine {work} />
      {#if work.parent}<p class="text-xs text-dark-text-muted">Part {work.parent.part} of <a href={`#/tasks/${work.parent.task_id}`} class="text-accent hover:underline">{work.parent.title}</a>, which runs it and takes its result.</p>{/if}

      {#if work.message && work.status === 'waiting'}
        <div class={['border-l-2 pl-3', work.waiting_for === 'problem' ? 'border-oc-red' : 'border-oc-peach']}><Markdown source={work.message} safe class="text-sm text-dark-text [overflow-wrap:anywhere]" /></div>
      {/if}

      {#if work.plan}
        <details open={work.waiting_for === 'plan'}>
          <summary class="cursor-pointer text-xs text-dark-text-secondary hover:text-dark-text">Plan and criteria</summary>
          <div class="mt-2 space-y-2">
            <Markdown source={work.plan} safe class="text-sm text-dark-text-secondary" />
            <ul class="list-disc space-y-1 pl-5 text-sm text-dark-text-secondary">{#each work.criteria || [] as c, i (i)}<li>{c}</li>{/each}</ul>
          </div>
        </details>
      {/if}

      {#if work.parts?.length}
        <div>
          <h3 class="text-xs font-medium text-dark-text">Parts</h3>
          <ol class="mt-2 divide-y divide-dark-border-subtle border border-dark-border text-xs">
            {#each work.parts as part, i (i)}
              <li class="px-3 py-2">
                <div class="flex items-baseline gap-2">
                  <span class="text-dark-text-muted">{i + 1}</span>
                  {#if part.task_id}<a href={`#/tasks/${part.task_id}`} class="min-w-0 flex-1 text-accent hover:underline">{part.title}</a>{:else}<span class="min-w-0 flex-1 text-dark-text">{part.title}</span>{/if}
                  <span class={['shrink-0', part.status === 'done' ? 'text-oc-green' : part.status === 'running' || part.status === 'waiting' ? 'text-oc-peach' : 'text-dark-text-muted']}>{partLine(part, work.parts)}</span>
                </div>
                {#if work.waiting_for === 'plan'}<Markdown source={part.description} safe class="mt-1 pl-4 text-xs text-dark-text-secondary [overflow-wrap:anywhere]" />{/if}
              </li>
            {/each}
          </ol>
        </div>
      {/if}

      {#if d?.version}
        <div class="space-y-3">
          <h3 class="text-xs font-medium text-dark-text">Result{#if d.commit}<span class="ml-2 font-mono font-normal text-dark-text-muted">{d.branch} · {d.commit.slice(0, 10)}</span>{/if}</h3>
          {#if d.text}<Markdown source={d.text} safe class="text-sm text-dark-text [overflow-wrap:anywhere]" />{/if}
          {#if d.files?.length}
            <ul class="flex flex-wrap gap-3">
              {#each d.files as file (file.name)}
                {@const url = taskWorkFileURL(taskId, file.name, workspaceTransport.selected)}
                <li class="max-w-full text-xs">
                  {#if /^image\/(png|jpeg|gif|webp)$/.test(file.content_type)}
                    <a href={url} target="_blank" rel="noopener noreferrer"><img src={url} alt={file.name} loading="lazy" class="max-h-64 max-w-full border border-dark-border object-contain" /></a>
                  {:else if file.content_type.startsWith('video/')}
                    <!-- svelte-ignore a11y_media_has_caption -->
                    <video controls preload="metadata" src={url} class="max-h-64 max-w-full border border-dark-border"></video>
                  {:else if file.content_type.startsWith('audio/')}
                    <audio controls preload="none" src={url} class="h-9 max-w-full"></audio>
                  {/if}
                  <a href={url} target="_blank" rel="noopener noreferrer" class="mt-1 block text-accent hover:underline">{file.name} <span class="text-dark-text-muted">{formatSize(file.size_bytes)}</span></a>
                </li>
              {/each}
            </ul>
          {/if}
          {#if d.diff}
            <details open={work.waiting_for === 'approval'}>
              <summary class="cursor-pointer text-xs text-dark-text-secondary hover:text-dark-text">Changes</summary>
              <pre class="mt-2 max-h-[32rem] overflow-auto border border-dark-border p-3 text-[11px] leading-5">{#each d.diff.split('\n') as line, i (i)}<span class={diffLineClass(line)}>{line}{'\n'}</span>{/each}</pre>
            </details>
          {/if}
          {#if work.remarks?.length}
            <div class="text-xs text-dark-text-secondary"><p class="text-dark-text">The verifier also noted</p><ul class="mt-1 list-disc space-y-1 pl-5">{#each work.remarks as note, i (i)}<li class="[overflow-wrap:anywhere]">{note}</li>{/each}</ul></div>
          {/if}
          {#if d.folder}<a href={`#/files?${new URLSearchParams({ path: d.folder })}`} class="inline-flex items-center gap-1 text-xs text-accent hover:underline">Open in Files <ExternalLink size={11} /></a>{/if}
        </div>
      {/if}

      {#if can && (can.note || can.reject || can.continue || can.start || can.stop || can.approve)}
        <div class="space-y-2 border-t border-dark-border pt-4">
          {#if can.note || can.reject || can.continue}
            <label for="task-work-text" class="block text-xs text-dark-text-secondary">{can.note ? 'Tell the agent something' : work.waiting_for === 'question' ? 'Your answer' : 'What should change'}</label>
            <textarea id="task-work-text" bind:value={text} rows="2" class="w-full border border-dark-border bg-dark-base px-3 py-2 text-sm text-dark-text focus-visible:outline-2 focus-visible:outline-accent"></textarea>
          {/if}
          <div class="flex flex-wrap gap-2">
            {#if can.start}<button onclick={() => act('start')} disabled={busy} class={primary}><Play size={12} /> {work.stages?.length ? 'Start again' : 'Start'}</button>{/if}
            {#if can.approve}<button onclick={() => act('approve')} disabled={busy || !!text.trim()} title={text.trim() ? 'You wrote a change: send it back, or clear the text' : undefined} class={primary}><Check size={12} /> {approveLabel(work)}</button>{/if}
            {#if can.reject}<button onclick={() => act('reject')} disabled={busy || !text.trim()} class={button}><X size={12} /> Send back</button>{/if}
            {#if can.continue}<button onclick={() => act('continue')} disabled={busy || (work.waiting_for === 'question' && !text.trim())} class={work.waiting_for === 'question' ? primary : button}>{work.waiting_for === 'question' ? 'Answer' : 'Try again'}</button>{/if}
            {#if can.note}<button onclick={() => act('note')} disabled={busy || !text.trim()} class={button}>Send</button>{/if}
            {#if can.stop}<button onclick={() => act('stop')} disabled={busy} class={[button, 'ml-auto']}><Square size={11} /> Stop</button>{/if}
          </div>
        </div>
      {:else if !work.mine && work.status === 'waiting'}
        <p class="text-xs text-dark-text-muted">Only the person who started this work can answer or approve it: it runs with their access.</p>
      {/if}

      {#if history.length}
        <details>
          <summary class="cursor-pointer text-xs text-dark-text-secondary hover:text-dark-text">What happened ({history.length})</summary>
          <ol class="mt-2 divide-y divide-dark-border-subtle border border-dark-border">
            {#each history as st, i (history.length - i)}
              <li class="space-y-1 px-3 py-2 text-xs">
                <div class="flex flex-wrap items-center gap-x-2">
                  <span class="text-dark-text">{STAGE_LABELS[st.stage] || st.stage}</span>
                  <span class={st.status === 'failed' ? 'text-oc-red' : st.status === 'passed' ? 'text-oc-green' : 'text-dark-text-muted'}>{st.status}</span>
                  <span class="text-dark-text-muted">{agentName(st.agent_id)}{st.cost_cents || st.unpriced ? ` · ${formatCents(st.cost_cents, st.unpriced)}` : ''}</span>
                  {#if st.agent_id && st.trace_id}<a href={`#/traces/${st.trace_id}`} class="ml-auto text-accent hover:underline">Trace</a>{/if}
                </div>
                {#if st.summary}<Markdown source={st.summary} safe class="text-xs text-dark-text-secondary [overflow-wrap:anywhere]" />{/if}
                {#each st.evidence || [] as e, j (j)}
                  <details class="pl-2">
                    <summary class="cursor-pointer"><span class={e.ok ? 'text-oc-green' : 'text-oc-red'}>{e.ok ? 'OK' : 'Not met'}</span> <span class="text-dark-text-secondary">{e.name}</span>{#if e.hidden}<span class="text-dark-text-muted"> (hidden scenario)</span>{/if}</summary>
                    {#if e.detail}<pre class="mt-1 max-h-64 overflow-auto whitespace-pre-wrap border border-dark-border p-2 text-[11px] text-dark-text-secondary [overflow-wrap:anywhere]">{e.detail}</pre>{/if}
                  </details>
                {/each}
              </li>
            {/each}
          </ol>
        </details>
      {/if}
      {#if work.channel_id}<a href={`#/channels/${work.channel_id}?thread=${work.thread_root_id}`} class="inline-flex items-center gap-1 text-xs text-accent hover:underline">Discussed in its channel thread <ExternalLink size={11} /></a>{/if}
    </div>
  {/if}
</section>
