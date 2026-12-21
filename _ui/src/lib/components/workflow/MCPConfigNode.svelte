<script lang="ts">
  import { Handle, type NodeProps } from 'kaykay';
  import WorkflowNode from './WorkflowNode.svelte';

  let { id, data, selected }: NodeProps<Record<string, any>> = $props();
  let sets = $derived<string[]>(Array.isArray(data.mcp_sets) ? data.mcp_sets : []);
  let spaceCount = $derived(data.developer_mcp?.length ?? 0);
  let legacyURLs = $derived<string[]>(Array.isArray(data.mcp_urls) ? data.mcp_urls : []);
</script>

<WorkflowNode {id} type="mcp_config" {data} {selected} setup={sets.length || spaceCount || legacyURLs.length ? '' : 'Select MCP servers'}>
  {#snippet extra()}<Handle id="mcp_urls" type="output" port="config" position="top" label="mcp" />{/snippet}
  {#if sets.length || spaceCount || legacyURLs.length}
    <ul class="space-y-0.5 text-xs">
      {#if spaceCount}<li class="text-dark-text-secondary">Developer Space MCPs · {spaceCount}</li>{/if}
      {#each sets as name}<li class="truncate font-mono text-dark-text-secondary" title={name}>{name}</li>{/each}
      {#if legacyURLs.length}
        <li class="truncate text-amber-400" title={legacyURLs.join('\n')}>{legacyURLs.length} legacy URL{legacyURLs.length === 1 ? '' : 's'}</li>
      {/if}
    </ul>
  {/if}
</WorkflowNode>
