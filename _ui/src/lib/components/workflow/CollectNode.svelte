<script lang="ts">
  import type { NodeProps } from 'kaykay';
  import WorkflowNode from './WorkflowNode.svelte';

  let { id, data, selected }: NodeProps<Record<string, any>> = $props();
</script>

<WorkflowNode {id} type="collect" {data} {selected}
  inputs={[{ id: 'item', accept: undefined }]}
  outputs={[{ id: 'data', label: 'results' }, { id: 'errors', optional: true }, { id: 'count', optional: true }]}
  empty="Waits for every Loop item, then continues once"
/>
