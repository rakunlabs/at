<script lang="ts">
  import type { NodeProps } from 'kaykay';
  import WorkflowNode from './WorkflowNode.svelte';

  let { id, data, selected }: NodeProps<Record<string, any>> = $props();
</script>

<WorkflowNode {id} type="channel_post" {data} {selected}
  inputs={[{ id: 'data' }, { id: 'values', accept: ['data'], optional: true }, { id: 'attachments', optional: true }]}
  outputs={[{ id: 'success' }, { id: 'error' }, { id: 'always', optional: true }]}
  fields={[{ label: 'Channel', value: data.channel, mono: true }]}
  code={data.message}
  setup={!data.channel || !data.message ? 'Set the channel and message' : ''}
/>
