<script lang="ts">
  import type { DeveloperSpace } from '@/lib/api/developer-spaces';
  import { mainDeveloperSpaceId, setMainDeveloperSpace, toggleDeveloperSpace, type DeveloperSpaceChoice } from '@/lib/helper/chat-developer';

  // One list for every space in use: ticked spaces are available, and one of
  // them is the main space, used when a tool call names none.
  interface Props {
    spaces: DeveloperSpace[];
    primary: string;
    extra: string[];
    disabled?: boolean;
    onchange: (choice: DeveloperSpaceChoice) => void;
  }

  let { spaces, primary, extra, disabled = false, onchange }: Props = $props();

  const mainId = $derived(mainDeveloperSpaceId(primary, spaces));
  const choice = $derived({ primary, extra });
</script>

<fieldset {disabled} class="text-xs">
  <legend class="text-dark-text-muted">Spaces to work in</legend>
  <ul class="mt-1 max-h-52 divide-y divide-dark-border-subtle overflow-y-auto border border-dark-border-subtle">
    {#each spaces as s (s.id)}
      {@const main = s.id === mainId}
      {@const ticked = main || extra.includes(s.id)}
      <li class="flex items-center gap-2 pr-2 hover:bg-dark-surface">
        <label class="flex min-w-0 flex-1 items-center gap-2 px-3 py-2" title={main && !extra.length ? 'At least one space stays selected' : undefined}>
          <input type="checkbox" checked={ticked} disabled={main && !extra.length} onchange={e => onchange(toggleDeveloperSpace(s.id, e.currentTarget.checked, choice, spaces))} />
          <span class={['truncate', ticked ? 'text-dark-text' : 'text-dark-text-secondary']}>{s.name}</span>
          <span class="shrink-0 text-dark-text-muted">{s.kind === 'machine' ? 'my computer' : 'server'}{s.is_default ? ' · default' : ''}</span>
        </label>
        {#if main}
          <span class="shrink-0 px-2 py-1 text-[var(--oc-peach)]">main</span>
        {:else if ticked}
          <button type="button" class="shrink-0 px-2 py-1 text-dark-text-muted hover:text-dark-text disabled:opacity-50" aria-label={`Make ${s.name} the main space`} onclick={() => onchange(setMainDeveloperSpace(s.id, choice, spaces))}>make main</button>
        {/if}
      </li>
    {/each}
  </ul>
</fieldset>
