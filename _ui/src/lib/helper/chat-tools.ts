import type { ToolCall } from './chat';
import { parseChatToolArguments } from './chat-turn';
import { planMCPToolNames } from './mcp-tool-names';

/** Route only validated arguments; missing or invalid calls never reach a tool. */
export async function dispatchChatTool<Source extends { type: string }>(
  call: ToolCall,
  sources: Record<string, Source>,
  handlers: Record<string, (source: Source, args: Record<string, unknown>) => Promise<string>>,
): Promise<string> {
  try {
    const args = parseChatToolArguments(call.function.arguments);
    const source = sources[call.function.name];
    if (!source) return `Error: no handler found for tool "${call.function.name}"`;
    const handler = handlers[source.type];
    if (!handler) return 'Error: unknown tool source type';
    return await handler(source, args);
  } catch (e: any) {
    if (e?.name === 'AbortError' || e?.code === 'ERR_CANCELED') throw e;
    return `Error: ${e?.response?.data?.message || e?.response?.data?.error?.message || e?.message || 'tool execution failed'}`;
  }
}

/**
 * What a `code_execute` script may call from Chats: the turn's server-side
 * built-ins and MCP sets, plus the browser tools (local MCP servers,
 * extensions), which the script reaches through this page: the page serves
 * their calls (serveClientToolCalls) while the script runs.
 */
export function codeModeSelection(sources: Record<string, CodeModeSource>, clientId = ''): CodeModeSelectionShape {
  const builtins = new Set<string>();
  const sets = new Set<string>();
  const client: ClientToolShape[] = [];
  for (const [name, source] of Object.entries(sources)) {
    if (source.type === 'builtin' && name !== 'code_execute') builtins.add(name);
    if (source.type === 'mcpset' && source.mcpSetName) sets.add(source.mcpSetName);
    if ((source.type === 'local' || source.type === 'extension') && clientId) {
      client.push({ name, ...(source.description ? { description: source.description } : {}), ...(source.parameters ? { input_schema: source.parameters } : {}) });
    }
  }
  const out: CodeModeSelectionShape = { builtin_tools: [...builtins].sort(), mcp_sets: [...sets].sort() };
  if (client.length > 0) out.client = { id: clientId, tools: client.sort((a, b) => a.name.localeCompare(b.name)) };
  return out;
}

interface CodeModeSource { type: string; mcpSetName?: string; description?: string; parameters?: Record<string, any> }
interface ClientToolShape { name: string; description?: string; input_schema?: Record<string, any> }
interface CodeModeSelectionShape { builtin_tools: string[]; mcp_sets: string[]; client?: { id: string; tools: ClientToolShape[] } }

/**
 * Exposed names of the selected MCP sets' tools: set → remote name → exposed
 * name. A name more than one set serves becomes `<set>__<tool>` in every
 * set. Sets are planned in sorted order, as code_execute's server side
 * (agentMCPTools.ConnectSets) plans the same sets, so a script sees the
 * names this page shows. Resource and skill tools stay first-wins: they are
 * kept out of code mode and every set answers them alike.
 */
export function mcpSetToolNames(sets: { setName: string; tools: { name: string }[] }[]): Map<string, Map<string, string>> {
  const sorted = [...sets].sort((a, b) => (a.setName < b.setName ? -1 : a.setName > b.setName ? 1 : 0));
  const plan = planMCPToolNames(sorted.map(s => ({
    key: s.setName,
    label: s.setName,
    tools: [...new Set(s.tools.map(t => t.name).filter(name => !MCP_FEATURE_TOOLS.has(name)))],
  })));
  const out = new Map<string, Map<string, string>>();
  for (const s of sets) {
    out.set(s.setName, new Map(Object.entries(plan.names[s.setName] ?? {})));
  }
  return out;
}

/** Whether a turn's sources include browser tools a script could call. */
export function hasClientTools(sources: Record<string, { type: string }>): boolean {
  return Object.values(sources).some(s => s.type === 'local' || s.type === 'extension');
}

/**
 * A fresh ID naming one code_execute call's page channel. crypto.randomUUID
 * exists only in secure contexts, so plain-HTTP pages use getRandomValues.
 */
export function codeModeClientId(): string {
  const bytes = new Uint8Array(16);
  crypto.getRandomValues(bytes);
  return Array.from(bytes, b => b.toString(16).padStart(2, '0')).join('');
}

export interface ServedClientCall { id: string; name: string; arguments: Record<string, any> }

/**
 * Serve the browser tool calls of one running code_execute script until
 * `signal` aborts: long-poll the server, run each call in the page and post
 * its result. `run` returns the tool's text; a text starting with `Error: `
 * (how Chats reports tool failures) is posted as an error.
 */
export async function serveClientToolCalls(opts: {
  list: (signal: AbortSignal) => Promise<ServedClientCall[]>;
  run: (call: ServedClientCall) => Promise<string>;
  answer: (id: string, answer: { result?: string; error?: string }) => Promise<void>;
  signal: AbortSignal;
  retryDelayMs?: number;
}): Promise<void> {
  const handled = new Set<string>();
  const wait = (ms: number) => new Promise<void>(resolve => {
    const timer = setTimeout(resolve, ms);
    opts.signal.addEventListener('abort', () => { clearTimeout(timer); resolve(); }, { once: true });
  });
  while (!opts.signal.aborted) {
    let calls: ServedClientCall[];
    try {
      calls = await opts.list(opts.signal);
    } catch {
      if (opts.signal.aborted) return;
      await wait(opts.retryDelayMs ?? 1000);
      continue;
    }
    for (const call of calls) {
      if (handled.has(call.id)) continue;
      handled.add(call.id);
      void (async () => {
        let answer: { result?: string; error?: string };
        try {
          const text = await opts.run(call);
          answer = text.startsWith('Error: ') ? { error: text.slice('Error: '.length) } : { result: text };
        } catch (e: any) {
          answer = { error: e?.message || 'browser tool failed' };
        }
        try { await opts.answer(call.id, answer); } catch { /* the script has ended */ }
      })();
    }
  }
}

/** The code_execute definition offered when MCP tools sit behind it. */
export const CODE_EXECUTE_TOOL = 'code_execute';

/**
 * Resource and skill tools served by MCP sets. They read instructions and
 * data, there are at most four of them and the system prompt tells the model
 * to call them directly, so MCP code mode keeps them in the tool list
 * (mirrors isMCPFeatureTool on the server).
 */
export const MCP_FEATURE_TOOLS: ReadonlySet<string> = new Set(['list_mcp_resources', 'read_mcp_resource', 'list_mcp_skills', 'read_mcp_skill']);

/**
 * System-prompt section naming the MCP tools reachable only through
 * code_execute: names and the first sentence of each description, so a large
 * catalog costs a few lines instead of every schema.
 */
export function mcpCodeModePrompt(tools: Array<{ name: string; description?: string }>, limit = 200): string {
  if (tools.length === 0) return '';
  const lines = ['## MCP tools (through code_execute)', 'These tools are not in your tool list. Call them from `code_execute`: `await tools["name"]({...})`. Use `searchTools("query")` inside the script to get a tool\'s input schema before calling it, and return only what you need.'];
  for (const [index, tool] of tools.entries()) {
    if (index === limit) { lines.push(`- … ${tools.length - index} more; find them with searchTools`); break; }
    let summary = (tool.description ?? '').split(/\s+/).join(' ').trim();
    const stop = summary.indexOf('. ');
    if (stop >= 0) summary = summary.slice(0, stop + 1);
    if (summary.length > 120) summary = summary.slice(0, 120).trim() + '…';
    lines.push(summary ? `- ${tool.name}: ${summary}` : `- ${tool.name}`);
  }
  return lines.join('\n');
}
