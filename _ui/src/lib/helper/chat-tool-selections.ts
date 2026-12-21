import type { PlaygroundDefaults } from '../api/playground';

/** Chats owns these tools in the browser so they update its visible todo panel. */
export function isChatTodoTool(name: string): boolean {
  return name === 'todo_write' || name === 'todo_read';
}

/** Restore old server todo selections without advertising two implementations. */
export function normalizeChatToolSelections(builtin: string[], frontend: string[]) {
  return {
    builtin_tools: builtin.filter(name => !isChatTodoTool(name)),
    frontend_tools: [...new Set([...frontend, ...builtin.filter(isChatTodoTool)])],
  };
}

export interface WorkbenchSetup extends Required<Omit<PlaygroundDefaults, 'developer_mcp' | 'local_mcp'>> {
  developer_mcp?: string[];
  local_mcp?: string[];
}

/** Step budget of a turn without a setting; the server uses the same values. */
export const CHAT_DEFAULT_MAX_ITERATIONS = 60;
export const CHAT_MAX_ITERATIONS_CEILING = 240;
/**
 * Stored value for "no step limit". 0 (or absent) is "default", so the
 * workbench maps an entered 0 to this value. Mirrors ChatUnlimitedMaxIterations.
 */
export const CHAT_UNLIMITED_MAX_ITERATIONS = -1;

/** 0 means "default", -1 "unlimited"; anything else is clamped to 1..ceiling. */
export function normalizeMaxIterations(value: unknown): number {
  const n = typeof value === 'number' ? value : typeof value === 'string' && value.trim() ? Number(value) : 0;
  if (n === CHAT_UNLIMITED_MAX_ITERATIONS) return CHAT_UNLIMITED_MAX_ITERATIONS;
  if (!Number.isFinite(n) || n <= 0) return 0;
  return Math.min(Math.floor(n), CHAT_MAX_ITERATIONS_CEILING) || 0;
}

/**
 * The workbench field: empty is "default", 0 is "no limit", a number is the
 * limit. Returns the stored value.
 */
export function maxIterationsFromInput(value: string): number {
  const text = value.trim();
  if (!text) return 0;
  const n = Number(text);
  if (n === 0) return CHAT_UNLIMITED_MAX_ITERATIONS;
  return normalizeMaxIterations(n);
}

/** The text the workbench field shows for a stored value. */
export function maxIterationsInput(value: number): string {
  if (value === CHAT_UNLIMITED_MAX_ITERATIONS) return '0';
  return value > 0 ? String(value) : '';
}

/** The budget a turn uses; Infinity when there is no limit. */
export function effectiveMaxIterations(value: number): number {
  const n = normalizeMaxIterations(value);
  if (n === CHAT_UNLIMITED_MAX_ITERATIONS) return Infinity;
  return n || CHAT_DEFAULT_MAX_ITERATIONS;
}

function names(value: unknown): string[] {
  return Array.isArray(value)
    ? [...new Set(value.filter((name): name is string => typeof name === 'string'))]
    : [];
}

function developerMode(value: unknown): 'ask' | 'auto' | 'all' {
  return value === 'auto' || value === 'all' ? value : 'ask';
}

/**
 * Saved empty selections stay empty; only absent browser tools use defaults.
 * The shell approval mode and the space choice only mean something with the
 * Developer Space tools on, so without them they are 'ask' / the default
 * space and never make two setups differ.
 */
export function normalizeWorkbenchSetup(input: PlaygroundDefaults | Record<string, unknown>, frontendDefaults: string[] = []): WorkbenchSetup {
  const tools = normalizeChatToolSelections(names(input.builtin_tools), names(input.frontend_tools ?? frontendDefaults));
  const developerTools = input.developer_tools === true;
  const developerSpace = developerTools && typeof input.developer_space === 'string' ? input.developer_space.trim() : '';
  return {
    model: typeof input.model === 'string' ? input.model : '',
    reasoning_effort: typeof input.reasoning_effort === 'string' ? input.reasoning_effort : '',
    system_prompt: typeof input.system_prompt === 'string' ? input.system_prompt : '',
    mcp_sets: names(input.mcp_sets),
    skills: names(input.skills),
    ...tools,
    // On unless explicitly turned off.
    mcp_code_mode: input.mcp_code_mode !== false,
    developer_tools: developerTools,
    ...(Array.isArray(input.developer_mcp) ? { developer_mcp: names(input.developer_mcp) } : {}),
    ...(Array.isArray(input.local_mcp) ? { local_mcp: names(input.local_mcp) } : {}),
    developer_mode: developerTools ? developerMode(input.developer_mode) : 'ask',
    developer_space: developerSpace,
    developer_spaces: developerTools ? names(input.developer_spaces).map(id => id.trim()).filter(id => id && id !== developerSpace) : [],
    background: input.background === true,
    max_iterations: normalizeMaxIterations(input.max_iterations),
  };
}

export function initialWorkbenchSetup(frontendDefaults: string[]): WorkbenchSetup {
  return normalizeWorkbenchSetup({ builtin_tools: ['whoami'] }, frontendDefaults);
}

/**
 * Picks the spaces a setup names that the reader actually has: a workspace
 * preset names its creator's spaces, and a deleted space must not linger. An
 * unknown main space falls back to the default one ('').
 */
export function ownedDeveloperSpaces(setup: Pick<WorkbenchSetup, 'developer_space' | 'developer_spaces'>, spaces: readonly { id: string; is_default: boolean }[]): { space: string; extra: string[] } {
  if (!spaces.length) return { space: setup.developer_space, extra: [...setup.developer_spaces] };
  const known = new Set(spaces.map(s => s.id));
  const defaultId = spaces.find(s => s.is_default)?.id ?? '';
  const space = known.has(setup.developer_space) && setup.developer_space !== defaultId ? setup.developer_space : '';
  const primary = space || defaultId;
  const extra = setup.developer_spaces.filter((id, i, all) => known.has(id) && id !== primary && all.indexOf(id) === i);
  return { space, extra };
}

/**
 * New chats take the whole saved setup, never a mix with the previous chat.
 * They always start asking before shell commands: a looser mode is chosen per
 * chat or by applying a preset, never inherited silently.
 */
export function newWorkbenchSetup(defaults: WorkbenchSetup, models: string[]): WorkbenchSetup {
  return normalizeWorkbenchSetup({
    ...defaults,
    model: models.includes(defaults.model) ? defaults.model : (models[0] ?? ''),
    developer_mode: 'ask',
  });
}

export function workbenchSetupsEqual(left: WorkbenchSetup, right: WorkbenchSetup): boolean {
  const sameSelection = (a: string[], b: string[]) => {
    const sorted = [...b].sort();
    return a.length === b.length && [...a].sort().every((name, index) => name === sorted[index]);
  };
  return left.model === right.model
    && left.reasoning_effort === right.reasoning_effort
    && left.system_prompt === right.system_prompt
    && sameSelection(left.mcp_sets, right.mcp_sets)
    && sameSelection(left.skills, right.skills)
    && sameSelection(left.builtin_tools, right.builtin_tools)
    && sameSelection(left.frontend_tools, right.frontend_tools)
    && left.mcp_code_mode === right.mcp_code_mode
    && left.developer_tools === right.developer_tools
    && (left.developer_mcp === right.developer_mcp || !!left.developer_mcp && !!right.developer_mcp && sameSelection(left.developer_mcp, right.developer_mcp))
    && (left.local_mcp === right.local_mcp || !!left.local_mcp && !!right.local_mcp && sameSelection(left.local_mcp, right.local_mcp))
    && left.developer_mode === right.developer_mode
    && left.developer_space === right.developer_space
    && sameSelection(left.developer_spaces, right.developer_spaces)
    && left.background === right.background
    && left.max_iterations === right.max_iterations;
}
