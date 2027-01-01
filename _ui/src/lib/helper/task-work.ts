// What a task's work looks like and what its owner can do next. Pure, so the
// task page, the queue and the card in a channel thread say the same thing.

export type TaskKind = 'software' | 'media' | 'document' | 'general';

export interface TaskWorkSpec {
  kind: TaskKind;
  criteria: string[];
  scenarios: string[];
  checks: string[];
  space?: string;
  project?: string;
  base_branch?: string;
  planner_agent_id?: string;
  producer_agent_id: string;
  verifier_agent_id: string;
  approve_plan?: boolean;
  keep_whole?: boolean;
  budget_cents?: number;
}

export interface TaskEvidence { name: string; ok: boolean; detail?: string; hidden?: boolean }

export interface TaskWorkStage {
  stage: string;
  round: number;
  status: 'running' | 'passed' | 'failed' | 'interrupted';
  agent_id?: string;
  summary?: string;
  evidence?: TaskEvidence[];
  trace_id?: string;
  cost_cents?: number;
  unpriced?: number;
  started_at: string;
  ended_at?: string;
}

export interface TaskDeliverable {
  version: string;
  text?: string;
  branch?: string;
  base?: string;
  commit?: string;
  stat?: string;
  diff?: string;
  files?: { name: string; content_type: string; size_bytes: number }[];
  folder?: string;
}

export interface TaskWorkPart { title: string; description: string; criteria: string[]; after: number[] | null; task_id?: string; status?: TaskWork['status'] }

export interface TaskWork {
  /** Set on a part: the main task that runs it. */
  parent?: { task_id: string; title: string; part: number };
  parts?: TaskWorkPart[];
  parts_done?: boolean;
  task_id: string;
  title: string;
  owner_user_id: string;
  mine: boolean;
  status: 'draft' | 'running' | 'waiting' | 'done' | 'cancelled';
  spec: TaskWorkSpec;
  stage?: string;
  waiting_for?: 'question' | 'plan' | 'approval' | 'problem' | '';
  message?: string;
  activity?: string;
  plan?: string;
  /** Small findings of the verifier that did not send the work back. */
  remarks?: string[];
  criteria?: string[];
  round?: number;
  cost_cents?: number;
  unpriced?: number;
  notes: string[];
  stages?: TaskWorkStage[];
  deliverable?: TaskDeliverable;
  channel_id?: string;
  thread_root_id?: string;
  updated_at: string;
}

export const TASK_KINDS: { id: TaskKind; label: string; help: string }[] = [
  { id: 'software', label: 'Software', help: 'Works in its own Git branch. Approving merges it; nothing is pushed.' },
  { id: 'media', label: 'Images, audio, video', help: 'The result is files. Approving saves them in Files.' },
  { id: 'document', label: 'Document', help: 'The result is text or files such as a report or a presentation.' },
  { id: 'general', label: 'Something else', help: 'The result is an answer, files or both.' },
];

export const STAGES = ['plan', 'produce', 'check', 'verify', 'approve', 'deliver'] as const;

export const STAGE_LABELS: Record<string, string> = {
  plan: 'Plan', produce: 'Produce', check: 'Check', verify: 'Verify', approve: 'Approve', deliver: 'Deliver',
};

export type StageState = 'todo' | 'running' | 'passed' | 'failed' | 'waiting';

/** One state per stage, from its latest attempt. */
export function stageStates(work: TaskWork): Record<string, StageState> {
  const out: Record<string, StageState> = {};
  const at = work.status === 'done' ? STAGES.length : STAGES.indexOf((work.stage || 'plan') as typeof STAGES[number]);
  STAGES.forEach((stage, i) => {
    if (work.status === 'draft' || i > at) { out[stage] = 'todo'; return; }
    if (i < at) { out[stage] = 'passed'; return; }
    const last = work.stages?.findLast(s => s.stage === stage);
    out[stage] = work.status === 'running' ? 'running' : last?.status === 'failed' ? 'failed' : 'waiting';
  });
  return out;
}

/** One line on where the work stands. */
export function workLine(work: TaskWork): string {
  switch (work.status) {
    case 'draft': return work.parent ? 'Waits for its turn' : 'Not started';
    case 'done': return 'Done';
    case 'cancelled': return 'Stopped';
    case 'running': {
      const stage = STAGE_LABELS[work.stage || 'plan'] || 'Working';
      const again = (work.round || 0) > 1 && work.stage !== 'plan' ? `, attempt ${work.round}` : '';
      return `${stage}${again}${work.activity ? ` · ${work.activity}` : ''}`;
    }
  }
  switch (work.waiting_for) {
    case 'question': return 'Has a question for you';
    case 'plan': return 'The plan needs your approval';
    case 'approval': return work.spec.kind === 'software' ? 'Ready to merge' : 'Ready for your approval';
    default: return 'Stopped at a problem';
  }
}

export interface WorkActions { start: boolean; stop: boolean; note: boolean; approve: boolean; reject: boolean; continue: boolean; edit: boolean }

/** What the owner may do; the server checks the same rules. */
export function workActions(work: TaskWork): WorkActions {
  const mine = work.mine;
  const waiting = mine && work.status === 'waiting';
  const result = !!work.deliverable?.version;
  const approval = work.waiting_for === 'approval';
  const problem = work.waiting_for === 'problem';
  return {
    start: mine && ((work.status === 'draft' && !work.parent) || work.status === 'cancelled'),
    stop: mine && (work.status === 'running' || work.status === 'waiting'),
    note: mine && work.status === 'running',
    approve: waiting && (work.waiting_for === 'plan' || (result && (approval || (problem && work.stage === 'verify')))),
    reject: waiting && (approval || work.waiting_for === 'plan' || (problem && result)),
    continue: waiting && (work.waiting_for === 'question' || problem),
    edit: mine && work.status !== 'running' && work.status !== 'done',
  };
}

export function approveLabel(work: TaskWork): string {
  if (work.waiting_for === 'plan') return work.parts?.length ? `Approve and start ${work.parts.length} parts` : 'Approve plan';
  const overrule = work.waiting_for === 'problem' ? ' anyway' : '';
  return (work.spec.kind === 'software' ? 'Approve and merge' : 'Approve and deliver') + overrule;
}

/** The queue, most urgent first. Only the owner can act, so the rest is listed apart. */
export function workGroups(list: TaskWork[]): { id: string; label: string; items: TaskWork[] }[] {
  // A running part is shown by its main task; one that waits needs its owner.
  const live = list.filter(w => w.status === 'waiting' || (w.status === 'running' && !w.parent));
  return [
    { id: 'you', label: 'Waiting for you', items: live.filter(w => w.mine && w.status === 'waiting' && w.waiting_for !== 'approval') },
    { id: 'ready', label: 'Ready to approve', items: live.filter(w => w.mine && w.status === 'waiting' && w.waiting_for === 'approval') },
    { id: 'running', label: 'Running', items: live.filter(w => w.status === 'running') },
    { id: 'others', label: 'Waiting for others', items: live.filter(w => !w.mine && w.status === 'waiting') },
  ].filter(g => g.items.length);
}

/** What a part is doing, and which earlier parts it waits for. */
export function partLine(part: TaskWorkPart, parts: TaskWorkPart[]): string {
  switch (part.status) {
    case 'done': return 'done';
    case 'running': return 'running';
    case 'waiting': return 'needs you';
    case 'cancelled': return 'stopped';
  }
  const open = (part.after || []).filter(n => parts[n - 1]?.status !== 'done');
  return open.length ? `after part ${open.join(', ')}` : 'not started';
}

export const lines = (text: string): string[] => text.split('\n').map(l => l.trim()).filter(Boolean);

export function diffLineClass(line: string): string {
  if (/^(diff --git|index |--- |\+\+\+ |new file|deleted file|similarity|rename )/.test(line)) return 'text-dark-text-muted';
  if (line.startsWith('@@')) return 'text-oc-violet';
  if (line.startsWith('+')) return 'text-oc-green';
  if (line.startsWith('-')) return 'text-oc-red';
  return 'text-dark-text-secondary';
}

export function formatCents(cents = 0, unpriced = 0): string {
  const cost = `$${(cents / 100).toFixed(cents > 0 && cents < 1 ? 4 : 2)}`;
  return unpriced ? `${cost} + ${unpriced} unpriced ${unpriced === 1 ? 'call' : 'calls'}` : cost;
}
