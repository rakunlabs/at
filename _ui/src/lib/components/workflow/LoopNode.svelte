<script lang="ts">
  import type { NodeProps } from 'kaykay';
  import WorkflowNode from './WorkflowNode.svelte';

  let { id, data, selected }: NodeProps<Record<string, any>> = $props();
</script>

<WorkflowNode {id} type="loop" {data} {selected}
  inputs={[{ id: 'input', label: 'data' }]}
  outputs={[{ id: 'item' }]}
  fields={[
    { label: 'At once', value: data.concurrency ?? 10 },
    { label: 'Failed item', value: data.on_item_error === 'continue' ? 'continue with the others' : null },
  ]}
  code={data.expression}
  setup={!data.expression ? 'Choose the items to iterate' : ''}
/>
