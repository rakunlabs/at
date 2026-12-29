// The Developer Space tool source of Chats: tools that run in the reader's
// own Developer Space container. This module holds what the page needs and a
// test can check without a browser: which calls ask first, what a standing
// approval covers, and how a stored result carries its diff.

import type { DeveloperInstructions, DeveloperSpace, DeveloperToolResult } from '../api/developer-spaces';

/**
 * The further spaces a conversation attaches next to its own: deduplicated,
 * never the primary space itself (`''` means the default space), and only
 * spaces that still exist once the list is known.
 */
export function attachedDeveloperSpaces(ids: readonly string[], primary: string, spaces: readonly Pick<DeveloperSpace, 'id' | 'is_default'>[]): string[] {
  const primaryId = primary || spaces.find(s => s.is_default)?.id || '';
  const known = new Set(spaces.map(s => s.id));
  const out: string[] = [];
  for (const raw of ids) {
    const id = raw.trim();
    if (!id || id === primaryId || out.includes(id)) continue;
    if (spaces.length && !known.has(id)) continue;
    out.push(id);
  }
  return out;
}

/** `primary` is `''` for the default space; `extra` are the other ticked ones. */
export interface DeveloperSpaceChoice { primary: string; extra: string[] }
type SpaceRef = Pick<DeveloperSpace, 'id' | 'is_default'>;

export function mainDeveloperSpaceId(primary: string, spaces: readonly SpaceRef[]): string {
  return (spaces.find(s => s.id === primary) ?? spaces.find(s => s.is_default))?.id ?? primary;
}

/** Makes a space the main one; the previous main space stays ticked. */
export function setMainDeveloperSpace(id: string, choice: DeveloperSpaceChoice, spaces: readonly SpaceRef[]): DeveloperSpaceChoice {
  const primary = spaces.find(s => s.id === id)?.is_default ? '' : id;
  return { primary, extra: attachedDeveloperSpaces([mainDeveloperSpaceId(choice.primary, spaces), ...choice.extra], primary, spaces) };
}

/** Ticks or unticks a space. Unticking the main one promotes the next ticked space; the last one stays. */
export function toggleDeveloperSpace(id: string, on: boolean, choice: DeveloperSpaceChoice, spaces: readonly SpaceRef[]): DeveloperSpaceChoice {
  if (on) return { ...choice, extra: attachedDeveloperSpaces([...choice.extra, id], choice.primary, spaces) };
  if (id !== mainDeveloperSpaceId(choice.primary, spaces)) return { ...choice, extra: choice.extra.filter(s => s !== id) };
  const next = attachedDeveloperSpaces(choice.extra, choice.primary, spaces)[0];
  if (!next) return choice;
  const promoted = setMainDeveloperSpace(next, choice, spaces);
  return { ...promoted, extra: promoted.extra.filter(s => s !== id) };
}

/**
 * A standing approval for one conversation: `<first word> *` for a command
 * ("npm *"), or the exact command when its first word is shell syntax.
 */
export function developerApprovalFor(command: string): string {
  const first = command.trim().split(/\s+/)[0] ?? '';
  if (first && !/[|;&$`()<>]/.test(first)) return `${first} *`;
  return command.trim();
}

/**
 * Whether a standing approval covers this command. A prefix grant never
 * covers a command that chains, pipes, substitutes or redirects into
 * something else, so `go *` does not allow `go test && rm -rf /`.
 */
export function developerCommandApproved(approvals: readonly string[], command: string): boolean {
  const trimmed = command.trim();
  for (const grant of approvals) {
    if (grant === trimmed && !grant.endsWith(' *')) return true;
    if (!grant.endsWith(' *')) continue;
    if (/[|;&$`()<>\n]/.test(trimmed)) continue;
    const prefix = grant.slice(0, -2);
    if (trimmed === prefix || trimmed.startsWith(`${prefix} `)) return true;
  }
  return false;
}

/**
 * How a conversation approves Developer Space commands. `ask` asks for every
 * command an approval does not cover; `auto` runs commands unless they look
 * risky; `all` never asks. Per conversation; a named preset carries it too,
 * but the account default for new chats never does.
 */
export type DeveloperMode = 'ask' | 'auto' | 'all';

export const DEVELOPER_MODES: readonly { id: DeveloperMode; label: string; description: string }[] = [
  { id: 'ask', label: 'Ask', description: 'Every shell command asks first, unless you allowed it for this chat.' },
  { id: 'auto', label: 'Auto', description: 'Commands run without asking. Risky ones still ask: pushing or publishing, sudo, deleting outside the project, piping a download into a shell, rewriting Git history, remote shells.' },
  { id: 'all', label: 'Allow all', description: 'Nothing asks. The model can run any command in your space, including git push with your keys.' },
];

export function parseDeveloperMode(value: unknown): DeveloperMode {
  return value === 'auto' || value === 'all' ? value : 'ask';
}

// Each rule names why a command still asks in auto mode. They are a guard
// against the obvious, not a sandbox: the container's limits are the boundary.
const RISKY_COMMANDS: readonly [RegExp, string][] = [
  [/\bgit\s+(?:\S+\s+)*push\b/, 'pushes to a remote'],
  [/\bgit\s+(?:\S+\s+)*(?:reset\s+--hard|clean\s+-\S*f|filter-branch|filter-repo|branch\s+-D\b|reflog\s+expire|update-ref\s+-d)/, 'discards or rewrites Git history'],
  [/\bgit\s+(?:\S+\s+)*(?:checkout|restore)\s+(?:--\s+)?\.(?:\s|$)/, 'discards uncommitted changes'],
  [/(?:^|[\s;&|(])(?:sudo|su|doas)(?:\s|$)/, 'runs as another user'],
  [/\b(?:curl|wget)\b[^|\n]*\|\s*(?:sudo\s+)?(?:ba|z|da)?sh\b|\b(?:curl|wget)\b[^|\n]*\|\s*(?:python\d?|node|perl|ruby)\b/, 'runs a downloaded script'],
  [/(?:ba|z)?sh\s+<\(\s*(?:curl|wget)|\$\(\s*(?:curl|wget)/, 'runs a downloaded script'],
  [/(?:^|[\s;&|(])(?:ssh|scp|sftp)(?:\s|$)|\brsync\b[^\n]*\s\S+:/, 'connects to another machine'],
  [/(?:^|[\s;&|(])(?:dd|mkfs(?:\.\w+)?|shred|wipefs|fdisk|parted)(?:\s|$)|>\s*\/dev\/(?:sd|nvme|vd|hd)/, 'writes to disks directly'],
  [/\b(?:npm|pnpm|yarn|cargo|gem|twine|poetry)\s+(?:\S+\s+)*publish\b|\bdocker\s+push\b|\bgh\s+(?:release|pr\s+merge|repo\s+(?:delete|edit))\b/, 'publishes outside the space'],
  [/:\(\)\s*\{\s*:\s*\|\s*:\s*&\s*\}/, 'is a fork bomb'],
  [/\.ssh\/|\.gnupg\/|\.git-credentials|\.netrc/, 'touches credentials'],
  [/\bchmod\s+(?:-\S+\s+)*[0-7]*7[0-7]{0,2}\s+\/(?:\s|$)|\bch(?:own|mod)\s+-\S*R\S*\s+\S+\s+\/(?:\s|$)/, 'changes permissions of the whole system'],
];

/** Paths an `rm` may not reach in auto mode: absolute, home, parent, or everything. */
function riskyRemoval(command: string): boolean {
  for (const match of command.matchAll(/(?:^|[\s;&|(])rm\s+([^;&|\n]*)/g)) {
    const words = match[1].trim().split(/\s+/);
    const recursive = words.some(w => /^-[a-zA-Z]*[rR]/.test(w) || w === '--recursive');
    if (words.some(w => w === '--no-preserve-root')) return true;
    for (const word of words) {
      if (word.startsWith('-')) continue;
      const path = word.replace(/^['"]|['"]$/g, '');
      if (path.startsWith('/') || path.startsWith('~') || path.startsWith('$HOME') || path.split('/').includes('..')) return true;
      if (recursive && (path === '*' || path === '.' || path === './' || path === '.*')) return true;
    }
  }
  return false;
}

/** Why auto mode still asks for this command, or '' when it runs at once. */
export function developerCommandRisk(command: string): string {
  const text = command.trim();
  if (!text) return '';
  if (riskyRemoval(text)) return 'deletes outside the project';
  for (const [pattern, reason] of RISKY_COMMANDS) if (pattern.test(text)) return reason;
  // `eval` and a shell re-reading a variable hide the real command from the rules above.
  if (/(?:^|[\s;&|(])eval\s|(?:ba|z)?sh\s+-c\s+["']?\$/.test(text)) return 'builds the command at run time';
  return '';
}

/** Tools that change the MCP servers of a space. */
export const DEVELOPER_MCP_EDITS = ['dev_add_mcp', 'dev_remove_mcp'];

/** Tools of MCP servers in a space (its own, attached or shared ones). */
export function isSpaceMCPTool(name: string): boolean {
  return /^dev_mcp[xs]?_/.test(name);
}

/**
 * What an approval card shows for a call. Every argument of an MCP change is
 * listed, so nothing the server will run with is hidden from the reader.
 */
export function developerCallSummary(name: string, args: Record<string, unknown>): string {
  if (name === 'dev_bash_kill') return `stop background job ${String(args.job_id ?? '')}`;
  if (name === 'dev_remove_mcp') return `remove MCP server ${String(args.name ?? '')}`;
  if (name !== 'dev_add_mcp') return String(args.command ?? '');
  const shown = (value: unknown) => typeof value === 'string' && !/[\r\n]/.test(value) ? value : JSON.stringify(value);
  return [`add MCP server ${shown(args.name ?? '')}`, ...Object.entries(args)
    .filter(([key]) => key !== 'name' && key !== 'space')
    .map(([key, value]) => `${key}: ${shown(value)}`)].join('\n');
}

/** A conversation's MCP selection after a call changed the space's servers; undefined follows every server. */
export function updatedMCPSelection(refs: string[] | undefined, result: Pick<DeveloperToolResult, 'mcp_added' | 'mcp_removed'>): string[] | undefined {
  if (!refs) return refs;
  const kept = refs.filter(ref => ref !== result.mcp_added && ref !== result.mcp_removed);
  return result.mcp_added ? [...kept, result.mcp_added] : kept;
}

/** Calls that need the reader's yes before they run. */
export function developerCallNeedsApproval(name: string, args: Record<string, unknown>, approvals: readonly string[], mode: DeveloperMode = 'ask'): boolean {
  if (mode === 'all') return false;
  if (name === 'dev_bash_kill') return mode === 'ask';
  // Auto mode asks too: the change stays in the space and the server's tools run without asking.
  if (DEVELOPER_MCP_EDITS.includes(name)) return true;
  if (name !== 'dev_bash') return false;
  const command = String(args.command ?? '');
  if (mode === 'auto') return developerCommandRisk(command) !== '' && !approvals.includes(command.trim());
  return !developerCommandApproved(approvals, command);
}

const DIFF_OPEN = '\n\n<at-developer-diff>\n';
const DIFF_CLOSE = '\n</at-developer-diff>';

export interface DeveloperResultView {
  /** What the model saw, without the diff block. */
  text: string;
  project: string;
  /** Set when the call ran in another attached space than the chat's own. */
  space: string;
  changed: string[];
  diff: string;
  truncated: boolean;
}

/**
 * The stored tool result: the output the model reads, then the changed files
 * and diff in a marked block the page renders. The model sees the block too,
 * which is useful — it is the edit it just made — and bounded server-side.
 */
export function developerResultText(result: DeveloperToolResult): string {
  let text = result.error ? `Error: ${result.error}${result.output?.trim() ? `\n${result.output}` : ''}` : (result.output?.trim() ? result.output : '(no output)');
  if (result.changed?.length || result.diff) {
    const meta = JSON.stringify({ project: result.project ?? '', ...(result.space ? { space: result.space } : {}), changed: result.changed ?? [], truncated: !!result.diff_truncated });
    text += `${DIFF_OPEN}${meta}\n${result.diff ?? ''}${DIFF_CLOSE}`;
  }
  return text;
}

/** Reads a stored result back; results without a diff block pass through. */
export function parseDeveloperResult(stored: string): DeveloperResultView {
  const open = stored.lastIndexOf(DIFF_OPEN);
  const close = stored.lastIndexOf(DIFF_CLOSE);
  if (open < 0 || close < open) return { text: stored, project: '', space: '', changed: [], diff: '', truncated: false };
  const body = stored.slice(open + DIFF_OPEN.length, close);
  const newline = body.indexOf('\n');
  let meta: { project?: unknown; space?: unknown; changed?: unknown; truncated?: unknown } = {};
  try { meta = JSON.parse(newline < 0 ? body : body.slice(0, newline)); } catch { /* shown as plain text */ }
  return {
    text: stored.slice(0, open),
    project: typeof meta.project === 'string' ? meta.project : '',
    space: typeof meta.space === 'string' ? meta.space : '',
    changed: Array.isArray(meta.changed) ? meta.changed.filter((p): p is string => typeof p === 'string') : [],
    diff: newline < 0 ? '' : body.slice(newline + 1),
    truncated: meta.truncated === true,
  };
}

/** Per-line class for a unified diff, matching the Developer Spaces viewer. */
export function diffLineClass(line: string): string {
  if (line.startsWith('+++') || line.startsWith('---')) return 'text-dark-text-muted';
  if (line.startsWith('+')) return 'bg-green-950/40 text-green-300';
  if (line.startsWith('-')) return 'bg-red-950/40 text-red-300';
  if (line.startsWith('@@')) return 'text-blue-300';
  return 'text-dark-text-secondary';
}

/** The system-prompt note that tells the model where these tools work. */
export function developerSystemPrompt(project: string, environment = ''): string {
  const where = project ? `the project "${project}" (/workspace/${project})` : 'the whole space (/workspace)';
  return `You have Developer Space tools (dev_*). They work in ${environment || 'the user\'s own persistent Linux container'}, ` +
    `currently on ${where}; pass project to address another one, and use dev_projects to list them. ` +
    'When the user attached more spaces (other containers or computers), dev_spaces lists them and the space argument runs a tool there; each space has its own projects. ' +
    'Use dev_clone to bring a Git repository in, dev_glob/dev_search/dev_read_file to read it, dev_edit_file/dev_write_file/dev_patch to change it, ' +
    'dev_lsp to check a change for errors or follow definitions and references, and dev_git_commit to commit. Commits are made as the user. Tools named dev_mcp_<server>__<tool> belong to MCP servers the user runs inside the space; dev_list_mcp, dev_add_mcp and dev_remove_mcp manage those servers. The user approves each dev_bash command. ' +
    'dev_bash works like a terminal kept for this conversation: the directory and exported variables carry over between calls, so cd once and do not repeat it in every command; pass session for a separate tab. ' +
    'Pushing is not a tool: when work is ready, tell the user to push it from the Developer Spaces page.';
}

/**
 * The project's AGENTS.md (or CLAUDE.md) as a system-prompt section, the way
 * OpenCode and Claude Code load it. Mirrors developerInstructionsPrompt on
 * the server, which does the same for background runs and channels.
 */
export function developerInstructionsPrompt(instructions: DeveloperInstructions | undefined | null): string {
  if (!instructions?.content && !instructions?.truncated) return '';
  let text = `## Project instructions (${instructions.project}/${instructions.path})\n` +
    'The project\'s own guidance for coding agents. Follow it unless the user says otherwise.';
  if (instructions.truncated) {
    text += ` The file is ${instructions.size} bytes; only the beginning is shown. Read the rest with dev_search or dev_read_file on ${instructions.path} when a task touches it.`;
  }
  return `${text}\n\n<project_instructions>\n${instructions.content}\n</project_instructions>`;
}
