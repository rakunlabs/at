<script lang="ts">
  import { ArrowLeft, ChevronLeft, ChevronRight, Square } from 'lucide-svelte';
  import ToolActivity from '@/lib/components/ToolActivity.svelte';
  import MessageContent from '@/lib/components/playground/MessageContent.svelte';
  import { getChatSubagent, type ChatSubagentEvent, type ChatSubagentRun } from '@/lib/api/chat-subagents';
  import { subagentElapsed, subagentSpend, subagentStatusLabel, subagentTerminal, subagentTitle, subagentTranscript } from '@/lib/helper/chat-subagents';

  interface Props {
    run: ChatSubagentRun;
    /** Position among the conversation's subagents, for ←/→. */
    position: number;
    count: number;
    now: number;
    workspace: string;
    formatSize: (bytes: number) => string;
    formatCost: (cents: number) => string;
    onback: () => void;
    onstep: (delta: number) => void;
    onstop: (id: string) => void;
    onupdate: (run: ChatSubagentRun) => void;
  }
  let { run, position, count, now, workspace, formatSize, formatCost, onback, onstep, onstop, onupdate }: Props = $props();

  let events = $state<ChatSubagentEvent[]>([]);
  let error = $state('');
  let loading = $state(true);
  let scroller = $state<HTMLDivElement | null>(null);
  // Plain (not $state): the scroll effect below must run when steps arrive,
  // never because the reader scrolled. Reading reactive state there made
  // every scroll — and the elapsed-time tick — pull the view back down.
  let follow = true;
  let lastCount = 0;
  let items = $derived(subagentTranscript(events));
  let spend = $derived(subagentSpend([run]));
  let running = $derived(!subagentTerminal(run.status));
  // The last call without a result is the one running now.
  let activeCall = $derived.by(() => {
    if (!running) return '';
    for (let i = items.length - 1; i >= 0; i--) {
      const item = items[i];
      if (item.type === 'tool') return item.result === undefined ? item.call.id : '';
    }
    return '';
  });

  // Load this run's steps and keep following them while it runs. A new id
  // (←/→) starts over.
  $effect(() => {
    const id = run.id;
    let stopped = false;
    const controller = new AbortController();
    events = [];
    error = '';
    loading = true;
    follow = true;
    lastCount = 0;
    (async () => {
      let after = 0;
      let failures = 0;
      while (!stopped) {
        try {
          const page = await getChatSubagent(id, { after, wait: after > 0 ? 20 : 0 }, controller.signal);
          if (stopped) return;
          failures = 0;
          loading = false;
          if (page.events.length) {
            events = [...events, ...page.events];
            after = page.events[page.events.length - 1].seq;
          }
          onupdate(page.run);
          // A full page means more is stored; read on at once.
          if (page.events.length >= 500) continue;
          if (subagentTerminal(page.run.status)) return;
        } catch (e: any) {
          if (stopped || e?.name === 'CanceledError' || e?.name === 'AbortError') return;
          loading = false;
          if (++failures >= 5) { error = e?.response?.data?.message || 'Could not load this subagent.'; return; }
          await new Promise(resolve => setTimeout(resolve, 2000));
        }
      }
    })();
    return () => { stopped = true; controller.abort(); };
  });

  // Follow new steps unless the reader scrolled up: only a change in the
  // number of steps scrolls, and only when the reader was at the bottom.
  $effect(() => {
    const count = items.length;
    const el = scroller;
    if (!el || count === lastCount) return;
    lastCount = count;
    if (!follow) return;
    requestAnimationFrame(() => { if (follow) el.scrollTop = el.scrollHeight; });
  });

  function onscroll() {
    if (!scroller) return;
    follow = scroller.scrollHeight - scroller.scrollTop - scroller.clientHeight < 48;
  }

  const statusColor = $derived(run.status === 'failed' ? 'text-[var(--oc-red)]' : run.status === 'cancelled' ? 'text-dark-text-muted' : running ? 'text-[var(--oc-peach)]' : 'text-[var(--oc-green)]');
</script>

<section aria-label={`Subagent ${subagentTitle(run)}`} class="flex min-h-0 flex-1 flex-col">
  <!-- Breadcrumb: the conversation › this subagent. -->
  <header class="flex shrink-0 flex-wrap items-center gap-x-[1ch] gap-y-1 border-b border-dark-border px-4 py-2 sm:px-[22px]">
    <button onclick={onback} class="inline-flex items-center gap-1 text-dark-text-muted hover:text-dark-text focus-visible:outline-1 focus-visible:outline-accent" title="Back to the conversation (Esc)">
      <ArrowLeft size={12} /> conversation
    </button>
    <span class="text-dark-text-faint">›</span>
    <span class="font-bold text-dark-text">{subagentTitle(run)}</span>
    {#if run.description}<span class="min-w-0 truncate text-dark-text-secondary">{run.description}</span>{/if}
    <span class={statusColor}>· {subagentStatusLabel(run)}</span>
    <span class="tabular-nums text-dark-text-faint">· {subagentElapsed(run, now)}</span>
    {#if spend.calls > 0}
      <span class="tabular-nums text-dark-text-faint" title={`${spend.calls} model calls: ${spend.input.toLocaleString('en-US')} tokens in, ${spend.output.toLocaleString('en-US')} out${spend.unpriced ? `; ${spend.unpriced} of them on a model without a price` : ''}`}>· {(spend.input + spend.output).toLocaleString('en-US')} tokens{#if spend.priced > 0} · <span class="text-[var(--oc-peach)]">{formatCost(spend.cents)}</span>{/if}</span>
    {/if}
    <span class="flex-1"></span>
    {#if running}
      <button onclick={() => onstop(run.id)} class="inline-flex items-center gap-1 text-dark-text-muted hover:text-[var(--oc-red)] focus-visible:outline-1 focus-visible:outline-accent" title="Stop this subagent">
        <Square size={11} /> stop
      </button>
    {/if}
    {#if count > 1}
      <span class="flex items-center gap-1 text-dark-text-faint">
        <button onclick={() => onstep(-1)} aria-label="Previous subagent (←)" class="hover:text-dark-text focus-visible:outline-1 focus-visible:outline-accent"><ChevronLeft size={14} /></button>
        <span class="tabular-nums">{position + 1}/{count}</span>
        <button onclick={() => onstep(1)} aria-label="Next subagent (→)" class="hover:text-dark-text focus-visible:outline-1 focus-visible:outline-accent"><ChevronRight size={14} /></button>
      </span>
    {/if}
  </header>

  <div bind:this={scroller} {onscroll} class="min-h-0 flex-1 overflow-y-auto py-4">
    <div class="mx-4 mb-4 border-l-2 border-[var(--oc-violet)] bg-dark-surface px-4 py-3 sm:mx-[22px]">
      <p class="mb-1 text-dark-text-faint">task{run.model ? ` · ${run.model}` : ''}{run.continues_run_id ? ' · continued' : ''}</p>
      <p class="whitespace-pre-wrap break-words text-dark-text">{run.task}</p>
    </div>

    {#if loading}
      <p class="px-4 text-dark-text-muted sm:px-[22px]">loading steps…</p>
    {:else if error}
      <p role="alert" class="px-4 text-[var(--oc-red)] sm:px-[22px]">{error}</p>
    {:else if items.length === 0 && running}
      <p role="status" class="px-4 text-[var(--oc-peach)] sm:px-[22px]">~ thinking…</p>
    {/if}

    {#each items as item (item.seq)}
      <div class="min-w-0 px-4 sm:px-[22px]">
        {#if item.type === 'text'}
          <div class={['my-2 max-w-[110ch]', item.final ? 'text-dark-text' : 'text-dark-text-secondary']}>
            <MessageContent message={{ role: 'assistant', content: item.text }} {workspace} {formatSize} />
          </div>
        {:else if item.type === 'tool'}
          <ToolActivity compact call={item.call} result={item.result !== undefined ? { role: 'tool', content: item.result } : undefined} running={item.call.id === activeCall} />
          {#if item.progress && item.call.id === activeCall}<p class="ml-[2ch] truncate text-[var(--oc-peach)]">~ {item.progress}</p>{/if}
        {:else}
          <p role="alert" class="my-1 text-[var(--oc-red)]">error: {item.text}</p>
        {/if}
      </div>
    {/each}

    {#if run.event_count > events.length && !running && !loading}
      <p class="px-4 text-dark-text-faint sm:px-[22px]">{run.event_count - events.length} later steps were not stored.</p>
    {/if}
    {#if running && items.length > 0 && !activeCall}
      <p role="status" class="px-4 text-[var(--oc-peach)] sm:px-[22px]">~ {run.activity || 'working'}…</p>
    {/if}
    {#if !running}
      <div class="mt-3 flex flex-wrap items-center gap-x-[1ch] px-4 text-dark-text-faint sm:px-[22px]">
        <span class={statusColor} aria-hidden="true">▣</span>
        <span class="text-dark-text">{subagentTitle(run)}</span>
        <span>· {subagentStatusLabel(run)} in {subagentElapsed(run, now)}</span>
        {#if run.error}<span class="text-[var(--oc-red)]">· {run.error}</span>{/if}
      </div>
    {/if}
  </div>
</section>
