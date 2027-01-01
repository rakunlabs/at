<script lang="ts">
  import { untrack } from 'svelte';
  import type { Agent } from '@/lib/api/agents';
  import { listDeveloperSpaces, type DeveloperSpace } from '@/lib/api/developer-spaces';
  import { listSpaceProjects, saveTaskWork } from '@/lib/api/task-work';
  import { TASK_KINDS, lines, type TaskWork, type TaskWorkSpec } from '@/lib/helper/task-work';
  import { addToast } from '@/lib/store/toast.svelte';
  import { isFeatureEnabled } from '@/lib/store/features.svelte';
  import { FEATURE_DEVELOPER_SPACES } from '@/lib/api/features';

  interface Props {
    taskId: string;
    work: TaskWork | null;
    agents: Agent[];
    /** The agent the task is assigned to, used as the first choice. */
    defaultAgent?: string;
    onsaved: (work: TaskWork) => void;
    onstart?: (work: TaskWork) => void;
    oncancel?: () => void;
  }

  let { taskId, work, agents, defaultAgent = '', onsaved, onstart, oncancel }: Props = $props();

  const started = $derived(work?.status === 'waiting');
  const software = $derived(isFeatureEnabled(FEATURE_DEVELOPER_SPACES));
  const first: Partial<TaskWorkSpec> = untrack(() => work?.spec) || {};
  let kind = $state(first.kind || 'general');
  let criteria = $state((first.criteria || []).join('\n'));
  let scenarios = $state((first.scenarios || []).join('\n'));
  let checks = $state((first.checks || []).join('\n'));
  let space = $state(first.space || '');
  let project = $state(first.project || '');
  let baseBranch = $state(first.base_branch || '');
  let planner = $state(first.planner_agent_id || '');
  let producer = $state(first.producer_agent_id || untrack(() => defaultAgent));
  let verifier = $state(first.verifier_agent_id || '');
  let approvePlan = $state(first.approve_plan ?? true);
  let split = $state(!first.keep_whole);
  let budget = $state((first.budget_cents || 0) / 100);
  let saving = $state(false);

  let spaces = $state<DeveloperSpace[]>([]);
  let projects = $state<string[]>([]);
  let projectsNote = $state('');

  $effect(() => {
    if (kind !== 'software' || spaces.length) return;
    void listDeveloperSpaces().then(list => {
      spaces = list;
      if (!space) space = list.find(s => s.is_default)?.id || list[0]?.id || '';
    }).catch(() => { projectsNote = 'Your Developer Spaces could not be loaded.'; });
  });

  $effect(() => {
    const id = space;
    if (kind !== 'software' || !id || started) return;
    projectsNote = '';
    void listSpaceProjects(id).then(list => {
      if (id !== space) return;
      projects = list;
      if (!list.length) projectsNote = 'This space has no projects yet.';
    }).catch(() => { if (id === space) { projects = []; projectsNote = 'Projects could not be listed; type the folder name.'; } });
  });

  const modelOf = (id: string) => { const c = agents.find(a => a.id === id)?.config; return c ? `${c.provider}/${c.model}` : ''; };
  const sameModel = $derived(!!producer && !!verifier && modelOf(producer) === modelOf(verifier));

  async function save(start: boolean) {
    saving = true;
    try {
      const saved = await saveTaskWork(taskId, {
        kind, criteria: lines(criteria), scenarios: lines(scenarios), checks: lines(checks),
        space, project: project.trim(), base_branch: baseBranch.trim(),
        planner_agent_id: planner, producer_agent_id: producer, verifier_agent_id: verifier,
        approve_plan: approvePlan, keep_whole: !split, budget_cents: Math.round((Number(budget) || 0) * 100),
      });
      onsaved(saved);
      if (start) onstart?.(saved);
    } catch (e: any) {
      addToast(e?.response?.data?.message || 'Could not save the work', 'alert');
    } finally {
      saving = false;
    }
  }

  const field = 'w-full border border-dark-border bg-dark-base px-3 py-1.5 text-sm text-dark-text focus-visible:outline-2 focus-visible:outline-accent disabled:opacity-60';
  const label = 'mb-1 block text-xs font-medium text-dark-text-secondary';
</script>

{#snippet agentSelect(id: string, name: string, value: string, set: (v: string) => void, empty: string)}
  <div>
    <label for={id} class={label}>{name}</label>
    <select {id} {value} onchange={e => set(e.currentTarget.value)} class={field}>
      <option value="">{empty}</option>
      {#each agents as agent (agent.id)}<option value={agent.id}>{agent.name}</option>{/each}
    </select>
  </div>
{/snippet}

<form class="space-y-4 p-4" onsubmit={e => { e.preventDefault(); void save(false); }}>
  <fieldset disabled={started}>
    <legend class={label}>Kind of work</legend>
    <div class="flex flex-wrap gap-2">
      {#each TASK_KINDS as k (k.id)}
        {#if k.id !== 'software' || software}
          <label class={['cursor-pointer border px-3 py-1.5 text-xs', kind === k.id ? 'border-accent text-dark-text' : 'border-dark-border text-dark-text-secondary hover:bg-dark-surface']}>
            <input type="radio" name="work-kind" value={k.id} bind:group={kind} class="sr-only" />{k.label}
          </label>
        {/if}
      {/each}
    </div>
    <p class="mt-1 text-xs text-dark-text-muted">{TASK_KINDS.find(k => k.id === kind)?.help}</p>
  </fieldset>

  {#if kind === 'software'}
    <div class="grid gap-3 sm:grid-cols-3">
      <div>
        <label for="work-space" class={label}>Developer Space</label>
        <select id="work-space" bind:value={space} disabled={started} class={field}>
          {#each spaces as s (s.id)}<option value={s.id}>{s.name}</option>{/each}
        </select>
      </div>
      <div>
        <label for="work-project" class={label}>Project</label>
        <input id="work-project" bind:value={project} list="work-projects" disabled={started} placeholder="folder name" class={field} />
        <datalist id="work-projects">{#each projects as p (p)}<option value={p}></option>{/each}</datalist>
        {#if projectsNote}<p class="mt-1 text-xs text-dark-text-muted">{projectsNote}</p>{/if}
      </div>
      <div>
        <label for="work-base" class={label}>Merge into</label>
        <input id="work-base" bind:value={baseBranch} disabled={started} placeholder="current branch" class={field} />
      </div>
    </div>
  {/if}

  <div>
    <label for="work-criteria" class={label}>It is done when</label>
    <textarea id="work-criteria" bind:value={criteria} rows="3" placeholder="One per line. The planner adds what is missing." class={field}></textarea>
  </div>

  {#if kind === 'software'}
    <div>
      <label for="work-checks" class={label}>Check commands</label>
      <textarea id="work-checks" bind:value={checks} rows="2" placeholder={'One per line, e.g.\ngo test ./...'} class={[field, 'font-mono']}></textarea>
      <p class="mt-1 text-xs text-dark-text-muted">AT runs these itself. A failing command sends the work back.</p>
    </div>
  {/if}

  <div class="grid gap-3 sm:grid-cols-3">
    {@render agentSelect('work-producer', 'Does the work', producer, v => { producer = v; }, 'Choose an agent')}
    {@render agentSelect('work-verifier', 'Verifies it', verifier, v => { verifier = v; }, 'Choose an agent')}
    {@render agentSelect('work-planner', 'Plans it', planner, v => { planner = v; }, 'Same as the worker')}
  </div>
  {#if sameModel}
    <p class="text-xs text-dark-text-muted">Both use the same model, so the verifier may miss the same things. An agent on another model finds more.</p>
  {/if}

  <details class="border border-dark-border" open={!!scenarios}>
    <summary class="cursor-pointer px-3 py-2 text-xs text-dark-text-secondary hover:bg-dark-surface">More options</summary>
    <div class="space-y-3 border-t border-dark-border p-3">
      <div>
        <label for="work-scenarios" class={label}>Hidden scenarios</label>
        <textarea id="work-scenarios" bind:value={scenarios} rows="3" placeholder="One per line. Only you and the verifier see them." class={field}></textarea>
      </div>
      <div class="flex flex-wrap items-end gap-4">
        <div>
          <label for="work-budget" class={label}>Budget in USD (0 = no limit)</label>
          <input id="work-budget" type="number" min="0" step="0.5" bind:value={budget} class={field} />
        </div>
        <label class="flex items-center gap-2 py-2 text-xs text-dark-text-secondary"><input type="checkbox" bind:checked={approvePlan} /> Show me the plan of a large task first</label>
        <label class="flex items-center gap-2 py-2 text-xs text-dark-text-secondary"><input type="checkbox" bind:checked={split} /> A large task may be split into parts (you approve the split)</label>
      </div>
    </div>
  </details>

  <div class="flex flex-wrap justify-end gap-2">
    {#if oncancel}<button type="button" onclick={oncancel} class="border border-dark-border px-3 py-1.5 text-sm text-dark-text hover:bg-dark-elevated">Cancel</button>{/if}
    <button type="submit" disabled={saving} class="border border-dark-border px-3 py-1.5 text-sm text-dark-text hover:bg-dark-elevated disabled:opacity-50">Save</button>
    {#if onstart && !started}<button type="button" onclick={() => save(true)} disabled={saving || !producer || !verifier || (kind === 'software' && !project.trim())} class="bg-accent px-3 py-1.5 text-sm text-dark-base hover:bg-accent-hover disabled:opacity-50">Save and start</button>{/if}
  </div>
</form>
