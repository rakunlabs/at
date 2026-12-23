<script lang="ts">
  let { data }: { data: Record<string, any> } = $props();
</script>

<div>
  <label class="block">
    <span class="text-[11px] font-medium text-dark-text-muted">Expression (JS)</span>
  <textarea
    bind:value={data.expression}
    rows={3}
    class="mt-0.5 w-full px-2 py-1 text-xs border border-dark-border-subtle font-mono focus:outline-none focus:ring-1 focus:ring-dark-border-subtle resize-y"
    placeholder="data.items"
  ></textarea></label>
  <div class="mt-0.5 text-[10px] text-dark-text-muted">JS expression returning an array to iterate</div>
</div>
<div>
  <label class="block">
    <span class="text-[11px] font-medium text-dark-text-muted">Items at the same time</span>
    <input type="number" min="1" max="50" step="1" value={data.concurrency ?? 10}
      oninput={event => { data.concurrency = Number(event.currentTarget.value); }}
      class="mt-0.5 w-full px-2 py-1 text-xs border border-dark-border-subtle bg-dark-elevated" />
  </label>
  <div class="mt-0.5 text-[10px] text-dark-text-muted">1 to 50. Use 1 to run items strictly one after another.</div>
</div>
<div>
  <label class="block">
    <span class="text-[11px] font-medium text-dark-text-muted">When an item fails</span>
    <select value={data.on_item_error ?? 'stop'} onchange={event => { data.on_item_error = event.currentTarget.value; }}
      class="mt-0.5 w-full px-2 py-1 text-xs border border-dark-border-subtle bg-dark-elevated">
      <option value="stop">Fail the run</option>
      <option value="continue">Continue with the other items</option>
    </select>
  </label>
  <div class="mt-0.5 text-[10px] text-dark-text-muted">Failed items are listed on the Collect step's errors output and in the run history.</div>
</div>
<p class="text-[11px] leading-relaxed text-dark-text-secondary">To continue once with all results, end the Loop with a <strong>Collect</strong> step.</p>
<!-- Port descriptions -->
<div class="border-t border-dark-border pt-2 mt-2 space-y-2">
  <div>
    <span class="text-[11px] font-medium text-dark-text-muted">Input Ports</span>
    <div class="mt-1 space-y-1">
      <div title="Upstream data exposed as 'data' variable in the JS expression.">
        <span class="text-[11px] font-mono font-medium text-dark-text-secondary">data</span>
        <span class="text-[10px] text-dark-text-muted ml-1">— Available as 'data' in JS expression</span>
        <div class="text-[10px] font-mono text-dark-text-muted ml-2 mt-0.5">any</div>
      </div>
    </div>
  </div>
  <div>
    <span class="text-[11px] font-medium text-dark-text-muted">Output Ports</span>
    <div class="mt-1 space-y-1">
      <div title="The following steps run once per item. Object items also get an 'index' field.">
        <span class="text-[11px] font-mono font-medium text-dark-text-secondary">item</span>
        <span class="text-[10px] text-dark-text-muted ml-1">— One item per run of the next steps</span>
        <div class="text-[10px] font-mono text-dark-text-muted ml-2 mt-0.5">any</div>
      </div>
    </div>
  </div>
</div>
