import type { WorkflowRunRecord } from '@/lib/api/workflows';
import type { NodeRunState } from '@/lib/workflow/run-events';

/** Turns a recorded run into the canvas state the live stream produces, so the
 * step dialogs and cards show it the same way. */
export function recordedNodeStates(run: WorkflowRunRecord): Record<string, NodeRunState> {
  const states: Record<string, NodeRunState> = {};
  for (const step of run.steps ?? []) {
    const data = run.data?.steps?.[step.node_id];
    states[step.node_id] = {
      status: step.status === 'completed' ? 'completed' : step.status === 'skipped' ? 'idle' : 'error',
      skipped: step.status === 'skipped',
      invocations: step.runs,
      duration_ms: step.duration_ms,
      error: step.error || (step.status === 'running' ? 'The run ended before this step finished' : undefined),
      error_policy: step.status === 'handled' ? 'continue' : undefined,
      data: data?.output,
      data_omitted: data?.omitted,
    };
  }
  return states;
}

export function rerunInputs(run: WorkflowRunRecord): Record<string, any> {
  return { ...(run.data?.inputs ?? {}) };
}
