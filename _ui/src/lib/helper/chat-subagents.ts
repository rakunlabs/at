import type { ChatSubagentAgent, ChatSubagentEvent, ChatSubagentRun } from '../api/chat-subagents';
import type { ToolCall, ToolDefinition } from './chat';

/**
 * Chats subagents (OpenCode's `subagent` tool). The model starts a child in a
 * fresh context on the server; the turn waits for foreground children and is
 * told when background children finish. The reader can open any child and
 * watch its steps.
 */

export const SUBAGENT_TOOL = 'subagent';
export const GENERAL_SUBAGENT = 'general';

/** Placeholder shown in the tools list before the agent list loads (Assistant tools). */
export const SUBAGENT_TOOL_PLACEHOLDER: ToolDefinition = subagentToolDefinition([]);

export function subagentToolDefinition(agents: ChatSubagentAgent[]): ToolDefinition {
  const list = agents.length > 0 ? agents : [{ name: GENERAL_SUBAGENT, description: 'General-purpose agent for research and multi-step tasks.' }];
  const catalog = list.map(a => `- ${a.name}: ${(a.description || '(no description)').split(/\s+/).join(' ').slice(0, 300)}`).join('\n');
  return {
    type: 'function',
    function: {
      name: SUBAGENT_TOOL,
      description: [
        'Spawns an agent in a child session to work on the specified task.',
        'The output includes a session_id you can pass back later to continue that specific conversation with the subagent.',
        "New child sessions start with fresh context, so include all relevant context and instructions when you don't pass a session_id.",
        'Foreground (default) runs the subagent to completion and returns its final response.',
        'Background mode (background=true) launches it asynchronously and returns immediately; you are notified when it finishes.',
        'Use background for independent work that can run while you continue elsewhere; start several in one step to run them in parallel.',
        '',
        'Available agents:',
        catalog,
      ].join('\n'),
      parameters: {
        type: 'object',
        properties: {
          agent: { type: 'string', enum: list.map(a => a.name), description: 'The agent to use for this task.' },
          description: { type: 'string', description: 'A short 3-5 word label for the task, displayed to the user' },
          prompt: { type: 'string', description: 'The task for the subagent to perform' },
          session_id: { type: 'string', description: 'Continue a previous subagent conversation by passing its session_id. Calls without a session_id start a new conversation.' },
          background: { type: 'boolean', description: 'Run the subagent in the background and return immediately. You will be notified when it completes. DO NOT sleep, poll, or proactively check on its progress.' },
          timeout_seconds: { type: 'integer', minimum: 0, description: 'Optional. Stop the subagent after this many seconds. Omit (or 0) for no time limit; set it only when the task must finish within a known time.' },
          max_steps: { type: 'integer', minimum: 1, description: "Optional. The subagent's budget of model/tool steps. Omit to use the default; raise it for long, many-step tasks." },
        },
        required: ['agent', 'description', 'prompt'],
      },
    },
  };
}

export function backgroundStartedResult(run: ChatSubagentRun): string {
  return [
    `The subagent is working in the background (session_id: ${run.id}). You will be notified automatically when it finishes.`,
    "DO NOT sleep, poll for progress, ask the subagent for status, or duplicate this subagent's work; avoid working with the same files or topics it is using.",
    'Work on non-overlapping tasks, or briefly tell the user what you launched and end your response.',
  ].join('\n');
}

function artifactLines(run: ChatSubagentRun): string {
  const files = run.artifacts ?? [];
  const lines = files.length
    ? `\nDelivered files (to show one, copy its markdown into your answer; never write a server path):\n${files.map(a => `- ${a.name}${a.markdown ? `: ${a.markdown}` : ''}`).join('\n')}`
    : '';
  return lines + (run.artifacts_note ? `\n${run.artifacts_note}` : '');
}

/** The tool result of a foreground run. */
export function foregroundResult(run: ChatSubagentRun): string {
  if (run.status === 'completed') return `session_id: ${run.id}\n\n${run.result || '(no reply)'}${artifactLines(run)}`;
  if (run.status === 'cancelled') return `Error: subagent cancelled (session_id: ${run.id})`;
  return `Error: subagent failed (session_id: ${run.id}): ${run.error || 'unknown error'}`;
}

const REPORT_OPEN = '<subagent-report';

function attr(value: string): string {
  return value.replace(/[&"<>\n]/g, c => ({ '&': '&amp;', '"': '&quot;', '<': '&lt;', '>': '&gt;', '\n': ' ' }[c]!));
}

/**
 * The message that tells the model background children finished. It is a
 * user message (that is how the model receives it), marked so the page
 * renders it as a compact "agent finished" line instead of a user bubble.
 */
export function backgroundReport(finished: ChatSubagentRun[], stillRunning: ChatSubagentRun[]): string {
  const blocks = finished.map(run => {
    const body = run.status === 'completed' ? (run.result || '(no reply)') + artifactLines(run) : run.status === 'cancelled' ? 'Cancelled before it finished.' : `Error: ${run.error || 'unknown error'}`;
    return `${REPORT_OPEN} id="${attr(run.id)}" agent="${attr(run.agent_name)}" status="${run.status}" description="${attr(run.description ?? '')}">\n${body}\n</subagent-report>`;
  });
  const running = stillRunning.length
    ? `\n\nBackground work still running:\n${stillRunning.map(r => `- ${r.agent_name} (session_id: ${r.id}): ${r.description ?? ''}`).join('\n')}\nYou will be notified when it finishes.`
    : '';
  return `${blocks.join('\n\n')}${running}\n\nContinue with these results.`;
}

export interface ParsedReport {
  id: string;
  agent: string;
  status: string;
  description: string;
  body: string;
}

function unattr(value: string): string {
  return value.replace(/&(amp|quot|lt|gt);/g, (_, e) => ({ amp: '&', quot: '"', lt: '<', gt: '>' }[e as 'amp']!));
}

/** The reports in a report message, or null when the text is not one. */
export function parseBackgroundReport(text: string): { reports: ParsedReport[]; stillRunning: string } | null {
  if (!text.startsWith(REPORT_OPEN)) return null;
  const reports: ParsedReport[] = [];
  const pattern = /<subagent-report id="([^"]*)" agent="([^"]*)" status="([^"]*)" description="([^"]*)">\n([\s\S]*?)\n<\/subagent-report>/g;
  let match: RegExpExecArray | null;
  while ((match = pattern.exec(text))) {
    reports.push({ id: unattr(match[1]), agent: unattr(match[2]), status: match[3], description: unattr(match[4]), body: match[5] });
  }
  if (reports.length === 0) return null;
  const running = /Background work still running:\n([\s\S]*?)\nYou will be notified/.exec(text);
  return { reports, stillRunning: running ? running[1] : '' };
}

/** The session_id a subagent tool result or call names, if any. */
export function subagentIdFrom(text: string | undefined): string {
  return /session_id: (sub_[0-9A-Z]+)/.exec(text ?? '')?.[1] ?? '';
}

export type TranscriptItem =
  | { type: 'text'; text: string; final: boolean; seq: number }
  | { type: 'tool'; call: ToolCall; result?: string; progress?: string; seq: number }
  | { type: 'error'; text: string; seq: number };

/** Folds stored steps into a transcript: results join their calls. */
export function subagentTranscript(events: ChatSubagentEvent[]): TranscriptItem[] {
  const items: TranscriptItem[] = [];
  const calls = new Map<string, Extract<TranscriptItem, { type: 'tool' }>>();
  for (const event of events) {
    const data = event.data ?? {};
    switch (event.kind) {
      case 'text':
        items.push({ type: 'text', text: String(data.text ?? ''), final: data.final === true, seq: event.seq });
        break;
      case 'tool_call': {
        const id = String(data.id || `step-${event.seq}`);
        const item = { type: 'tool' as const, seq: event.seq, call: { id, type: 'function' as const, function: { name: String(data.name ?? 'tool'), arguments: typeof data.arguments === 'string' ? data.arguments : '{}' } } };
        calls.set(id, item);
        items.push(item);
        break;
      }
      case 'tool_result': {
        const call = calls.get(String(data.id ?? ''));
        if (call) call.result = String(data.result ?? '');
        else items.push({ type: 'tool', seq: event.seq, call: { id: `step-${event.seq}`, type: 'function', function: { name: String(data.name ?? 'tool'), arguments: '{}' } }, result: String(data.result ?? '') });
        break;
      }
      case 'progress': {
        const call = calls.get(String(data.id ?? ''));
        if (call) call.progress = String(data.text ?? '');
        break;
      }
      case 'error':
        items.push({ type: 'error', text: String(data.error ?? 'error'), seq: event.seq });
        break;
    }
  }
  return items;
}

export function subagentTerminal(status: string): boolean {
  return status === 'completed' || status === 'failed' || status === 'cancelled';
}

/** Short status word shown next to a child. */
export function subagentStatusLabel(run: Pick<ChatSubagentRun, 'status'>): string {
  switch (run.status) {
    case 'completed': return 'finished';
    case 'failed': return 'failed';
    case 'cancelled': return 'stopped';
    case 'queued': return 'starting';
    default: return 'running';
  }
}

/** Elapsed time of a run ("42s", "3m 05s"); running runs count to now. */
export function subagentElapsed(run: Pick<ChatSubagentRun, 'started_at' | 'created_at' | 'completed_at'>, now = Date.now()): string {
  const start = Date.parse(run.started_at || run.created_at);
  const end = run.completed_at ? Date.parse(run.completed_at) : now;
  if (!Number.isFinite(start) || !Number.isFinite(end)) return '';
  const seconds = Math.max(0, Math.round((end - start) / 1000));
  if (seconds < 60) return `${seconds}s`;
  const minutes = Math.floor(seconds / 60);
  if (minutes < 60) return `${minutes}m ${String(seconds % 60).padStart(2, '0')}s`;
  return `${Math.floor(minutes / 60)}h ${String(minutes % 60).padStart(2, '0')}m`;
}

export interface SubagentSpend { calls: number; priced: number; unpriced: number; cents: number; input: number; output: number }

/** What runs spent together. Runs from before spending was kept add nothing. */
export function subagentSpend(runs: ChatSubagentRun[]): SubagentSpend {
  const sum: SubagentSpend = { calls: 0, priced: 0, unpriced: 0, cents: 0, input: 0, output: 0 };
  for (const r of runs) {
    sum.calls += r.model_calls ?? 0;
    sum.unpriced += r.unpriced_calls ?? 0;
    sum.cents += r.cost_cents ?? 0;
    sum.input += r.input_tokens ?? 0;
    sum.output += r.output_tokens ?? 0;
  }
  sum.priced = sum.calls - sum.unpriced;
  return sum;
}

/** Children ordered for the picker: running first, then newest finished. */
export function orderSubagents(runs: ChatSubagentRun[]): ChatSubagentRun[] {
  const running = runs.filter(r => !subagentTerminal(r.status));
  const finished = runs.filter(r => subagentTerminal(r.status)).sort((a, b) => (b.completed_at || b.created_at).localeCompare(a.completed_at || a.created_at));
  return [...running, ...finished];
}

/** Display name: agent names are capitalised the way OpenCode shows them. */
export function subagentTitle(run: Pick<ChatSubagentRun, 'agent_name'>): string {
  const name = run.agent_name || 'agent';
  return name.charAt(0).toUpperCase() + name.slice(1);
}
