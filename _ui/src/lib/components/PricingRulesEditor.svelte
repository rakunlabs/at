<script lang="ts">
  import { Plus, X } from 'lucide-svelte';
  import { emptyRuleForm, ruleDays, type PricingRuleForm } from '@/lib/helper/pricing-rules';

  let { rules = $bindable() }: { rules: PricingRuleForm[] } = $props();

  const priceLabels = { input: 'Input $/M', output: 'Output $/M', cache_read: 'Cache Read $/M', cache_write: 'Cache Write $/M' } as const;
  const priceKeys = Object.keys(priceLabels) as (keyof typeof priceLabels)[];
  const inputClass = 'w-full min-w-0 border border-dark-border-subtle bg-dark-elevated text-dark-text placeholder:text-dark-text-muted px-2.5 py-1.5 text-sm focus:outline-none focus:border-dark-border-subtle';

  function toggleDay(rule: PricingRuleForm, day: string) {
    rule.days = rule.days.includes(day) ? rule.days.filter((d) => d !== day) : [...rule.days, day];
  }
</script>

<div class="space-y-2">
  <div class="flex items-center justify-between gap-2">
    <span class="text-xs text-dark-text-muted">Conditional rates</span>
    <button type="button" onclick={() => (rules = [...rules, emptyRuleForm()])} class="flex items-center gap-1 px-2 py-1 text-xs border border-dark-border-subtle text-dark-text-secondary hover:bg-dark-elevated">
      <Plus size={12} /> Add rule
    </button>
  </div>
  {#if rules.length > 0}
    <p class="text-xs text-dark-text-muted">The first matching rule prices the whole request instead of the base prices above. Hours are UTC and use the request's start time.</p>
  {/if}
  {#each rules as rule, i}
    <fieldset class="border border-dark-border p-2.5 space-y-2 min-w-0">
      <div class="flex items-center justify-between">
        <span class="text-xs font-medium text-dark-text-secondary">Rule {i + 1}</span>
        <button type="button" aria-label={`Remove rule ${i + 1}`} onclick={() => (rules = rules.filter((_, index) => index !== i))} class="p-1 text-dark-text-faint hover:text-red-400"><X size={13} /></button>
      </div>
      <label class="block">
        <span class="block text-xs text-dark-text-muted mb-1">Above input tokens (cache included)</span>
        <input type="number" min="1" step="1" bind:value={rule.input_tokens_over} placeholder="e.g. 272000" class={inputClass} />
      </label>
      <div>
        <span class="block text-xs text-dark-text-muted mb-1">Days (none = every day)</span>
        <div class="flex flex-wrap gap-1">
          {#each ruleDays as day}
            <button type="button" aria-pressed={rule.days.includes(day)} onclick={() => toggleDay(rule, day)} class={['px-1.5 py-0.5 text-xs border', rule.days.includes(day) ? 'bg-accent text-dark-base border-accent' : 'border-dark-border-subtle text-dark-text-muted hover:bg-dark-elevated']}>{day}</button>
          {/each}
        </div>
      </div>
      <label class="block">
        <span class="block text-xs text-dark-text-muted mb-1">UTC hours</span>
        <input type="text" bind:value={rule.utc} placeholder="01:00-04:00, 06:00-10:00" class={inputClass} />
      </label>
      <label class="block">
        <span class="block text-xs text-dark-text-muted mb-1">Except dates (UTC)</span>
        <textarea rows="2" bind:value={rule.except_dates} placeholder="2027-01-01, 2027-10-01" class={inputClass}></textarea>
      </label>
      <div class="grid grid-cols-2 gap-2">
        {#each priceKeys as field}
          <label class="block min-w-0">
            <span class="block text-xs text-dark-text-muted mb-1">{priceLabels[field]}</span>
            <input type="number" step="0.000001" min="0" bind:value={rule[field]} class={inputClass} />
          </label>
        {/each}
      </div>
    </fieldset>
  {/each}
</div>
