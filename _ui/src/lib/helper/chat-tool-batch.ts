// Which tool calls of one model step may run at the same time. Mirrors
// internal/server/chat-tool-batch.go (background runs); both are tested
// against internal/server/testdata/chat-tool-batches.json.

/** How many calls of one step run at the same time. */
export const TOOL_BATCH_LIMIT = 8;

export interface BatchCall {
  /** builtin, mcp, developer, subagent, skill; anything else runs alone. */
  kind: string;
  name: string;
  /** The MCP server declared the tool read-only (annotations.readOnlyHint). */
  readOnly?: boolean;
  args: Record<string, unknown>;
}

const READ_BUILTINS = new Set([
  'url_fetch', 'search_web', 'file_read', 'file_glob', 'file_grep', 'lsp_query', 'current_time', 'whoami',
  'memory_read', 'memory_search', 'memory_links', 'chat_history_search', 'chat_history_read',
  'get_user_preferences', 'decide', 'generate_image', 'generate_speech',
]);
const READ_DEVELOPER = new Set([
  'dev_spaces', 'dev_projects', 'dev_read_file', 'dev_glob', 'dev_search', 'dev_lsp', 'dev_git_status', 'dev_git_diff', 'dev_bash_output', 'dev_list_mcp',
]);
const READ_MCP = new Set(['list_mcp_resources', 'read_mcp_resource', 'list_mcp_skills', 'read_mcp_skill']);

const text = (value: unknown) => (typeof value === 'string' ? value.trim() : '');

/**
 * The call's class and the resource it holds, or null when it must run
 * alone. Only neighbouring calls of one class share a batch, so a read
 * never overtakes a write the model placed before it; two calls holding the
 * same key (one terminal, one subagent conversation) never overlap.
 */
export function toolBatchClass(call: BatchCall): { group: 'read' | 'shell' | 'agent'; key: string } | null {
  const read = { group: 'read' as const, key: '' };
  switch (call.kind) {
    case 'builtin':
      if (call.name === 'agent_run') return { group: 'agent', key: text(call.args.session_id) };
      if (call.name === 'http_request') return ['', 'GET', 'HEAD'].includes(text(call.args.method).toUpperCase()) ? read : null;
      // files_get writes a local file that the next call may read.
      if (call.name === 'files_get') return null;
      return READ_BUILTINS.has(call.name) || /_(list|get)$/.test(call.name) ? read : null;
    case 'mcp':
      return call.readOnly || READ_MCP.has(call.name) ? read : null;
    case 'developer': {
      if (READ_DEVELOPER.has(call.name)) return read;
      // Commands without a session share the conversation's one terminal.
      const session = text(call.args.session);
      return call.name === 'dev_bash' && session ? { group: 'shell', key: session } : null;
    }
    case 'subagent':
      return { group: 'agent', key: text(call.args.session_id) };
    case 'skill':
      return { group: 'agent', key: '' };
  }
  return null;
}

/** How many calls, starting at `start`, run together (at least 1). */
export function toolBatchSize(calls: readonly BatchCall[], start: number, alone: (index: number) => boolean = () => false): number {
  const first = toolBatchClass(calls[start]);
  if (!first || alone(start)) return 1;
  const keys = new Set([first.key]);
  let end = start + 1;
  for (; end < calls.length && end - start < TOOL_BATCH_LIMIT; end++) {
    const next = toolBatchClass(calls[end]);
    if (!next || next.group !== first.group || alone(end)) break;
    if (next.key && keys.has(next.key)) break;
    keys.add(next.key);
  }
  return end - start;
}

/**
 * Run a step's calls batch by batch. `onResult` gets the results in call
 * order, as soon as everything before them is in. When a call rejects
 * (Stop), the results already finished are still delivered, then it throws.
 */
export async function runToolBatches<Call>(calls: readonly Call[], handlers: {
  describe: (call: Call) => BatchCall;
  /** The call waits for the reader (a question, an approval). */
  alone: (call: Call) => boolean;
  run: (call: Call) => Promise<string>;
  onStart: (batch: Call[]) => void;
  onSettled: (call: Call, result: string) => void;
  onResult: (call: Call, result: string) => void;
}): Promise<void> {
  const described = calls.map(handlers.describe);
  for (let start = 0; start < calls.length;) {
    // Asked per batch: an "always allow" given a moment ago counts already.
    const size = toolBatchSize(described, start, index => handlers.alone(calls[index]));
    const batch = calls.slice(start, start + size);
    const results: (string | undefined)[] = batch.map(() => undefined);
    let delivered = 0;
    let stopped = false;
    handlers.onStart(batch);
    try {
      await Promise.all(batch.map(async (call, i) => {
        const result = await handlers.run(call);
        if (stopped) return;
        results[i] = result;
        handlers.onSettled(call, result);
        while (delivered < batch.length && results[delivered] !== undefined) {
          handlers.onResult(batch[delivered], results[delivered]!);
          delivered++;
        }
      }));
    } catch (e) {
      stopped = true;
      for (; delivered < batch.length; delivered++) {
        if (results[delivered] !== undefined) handlers.onResult(batch[delivered], results[delivered]!);
      }
      throw e;
    }
    start += size;
  }
}

/** Tells the model which calls overlap, so it can ask for several at once. */
export function parallelToolsPrompt(toolNames: Iterable<string>): string {
  const names = new Set(toolNames);
  if (names.size < 2) return '';
  let out = 'Tool calls that do not depend on each other should be made together in one step: neighbouring reads, searches, fetches, image generations and subagents of a step run at the same time. Other calls run one after another, in order.';
  if (names.has('dev_bash')) out += ' To run several dev_bash commands at the same time, call dev_bash once per command in one step, each with its own session name.';
  if (names.has('batch_execute')) out += ' batch_execute runs only built-in tools.';
  return out;
}
