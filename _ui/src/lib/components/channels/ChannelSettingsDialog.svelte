<script lang="ts">
  import { onMount } from 'svelte';
  import { Loader2 } from 'lucide-svelte';
  import { getChannelSettings, saveChannelSettings } from '@/lib/api/channels';
  import { getInfo } from '@/lib/api/gateway';
  import { channelErrorMessage, judgeChoices, type JudgeChoice } from '@/lib/helper/channels';
  import { isNativeAdmin } from '@/lib/store/auth.svelte';
  import { addToast } from '@/lib/store/toast.svelte';
  import { can } from '@/lib/store/workspace.svelte';

  // How agents answer in this workspace: the judge and the router.
  let { onclose }: { onclose: () => void } = $props();

  let loading = $state(true);
  let judgeDraft = $state('');
  let routerDraft = $state(true);
  let judgeOptions = $state<JudgeChoice[]>([]);
  let savingSettings = $state(false);
  const selectedJudge = $derived(judgeOptions.find(o => o.value === judgeDraft));
  const canConfigure = $derived(isNativeAdmin() || can('workspace.write'));

  onMount(async () => {
    try {
      const settings = await getChannelSettings();
      judgeDraft = settings.judge_provider;
      routerDraft = settings.router_enabled;
      loading = false;
    } catch (e) {
      addToast(channelErrorMessage(e, 'Could not load the answer settings.'), 'alert');
      onclose();
      return;
    }
    try {
      // Decision providers first: they answer in one fast call; any other
      // provider answers through its chat model.
      judgeOptions = judgeChoices((await getInfo()).providers || []);
    } catch (e) {
      // Without the list the form would claim no provider is configured.
      addToast(channelErrorMessage(e, 'Could not list the providers; the judge list is incomplete.'), 'alert');
    }
  });

  async function submit() {
    savingSettings = true;
    try {
      await saveChannelSettings({ judge_provider: judgeDraft, router_enabled: routerDraft });
      addToast('Channel settings saved.', 'info');
      onclose();
    } catch (e) {
      addToast(channelErrorMessage(e, 'Could not save the settings.'), 'alert');
    } finally {
      savingSettings = false;
    }
  }
</script>

{#if loading}
  <div class="flex justify-center py-6"><Loader2 size={16} class="animate-spin text-dark-text-muted" /></div>
{:else}
<form class="space-y-4" onsubmit={(e) => { e.preventDefault(); void submit(); }}>
  <div class="space-y-1 text-xs text-dark-text-secondary">
    <p><span class="text-dark-text">Mentioned agents</span> always answer. When a message mentions several, the judge decides which are asked to act and which are only named.</p>
    <p><span class="text-dark-text">Agents</span> may hand work to each other by mentioning one; after 4 hand-offs without a person, mentions stop waking agents.</p>
    <p><span class="text-dark-text">Messages that mention nobody</span> go to agent members marked <em>auto</em> in the member list, if the judge reads the message as theirs. Without a judge, only a reply in a thread an agent answered, or a person alone with one auto agent, gets an answer. Agents picked this way may stay silent.</p>
  </div>
  <label class="block space-y-1"><span class="text-xs text-dark-text-secondary">Judge</span>
    <select bind:value={judgeDraft} disabled={!canConfigure} class="h-9 w-full border border-dark-border bg-dark-base px-2 text-sm text-dark-text">
      <option value="">None — rules only</option>
      {#each judgeOptions as o (o.value)}<option value={o.value}>{o.value} — {o.label}</option>{/each}
      {#if judgeDraft && !judgeOptions.some(o => o.value === judgeDraft)}<option value={judgeDraft}>{judgeDraft}</option>{/if}
    </select>
    <span class="text-[11px] text-dark-text-muted">Fastest with a decision provider: type <code>systemone</code> (Laya or TypeSafe Jev), or an OpenAI provider with an API key (gpt-6-luna). Any other provider or model works too: it answers through a short chat call, so pick a small, fast model. Each judgement is billed like any other call.{judgeOptions.length ? '' : ' No provider is configured yet; add one under Model Providers.'}{#if selectedJudge} <span class="block mt-1 text-dark-text-secondary">{selectedJudge.label}: {selectedJudge.hint}</span>{/if}</span>
  </label>
  <label class="flex items-start gap-2 text-sm">
    <input type="checkbox" bind:checked={routerDraft} disabled={!canConfigure} class="mt-1" />
    <span><span class="text-dark-text">Answer messages that mention nobody</span><span class="block text-xs text-dark-text-muted">Off: agents answer only when mentioned.</span></span>
  </label>
  {#if !canConfigure}<p class="text-xs text-dark-text-muted">Only workspace administrators can change these settings.</p>{/if}
  <div class="flex justify-end gap-2">
    <button type="button" onclick={onclose} class="border border-dark-border px-3 py-1.5 text-dark-text">Close</button>
    {#if canConfigure}<button type="submit" disabled={savingSettings} class="border border-accent bg-accent px-3 py-1.5 text-dark-base disabled:opacity-40">{savingSettings ? 'Saving…' : 'Save'}</button>{/if}
  </div>
</form>
{/if}
