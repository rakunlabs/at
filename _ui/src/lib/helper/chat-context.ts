// When a conversation is compacted by itself: by how full the model's context
// window is, never by how many messages it has. Mirrors
// internal/server/chat-context.go (background runs).

import { compactionCeiling } from './chat-compaction';

/** Below this share the messages are not what fills the window. */
const COMPACT_MIN_HISTORY = 0.2;
const CHARS_PER_TOKEN = 4;

export interface ContextEntry {
  /** Length of the text and tool arguments. */
  chars: number;
  usage?: { prompt: number; completion: number };
  compaction?: boolean;
}

/**
 * Tokens the next request is expected to carry: what the provider reported
 * for the last call plus an estimate of what was added since. Entries start
 * at the latest summary; its own usage is that of writing it, so it is skipped.
 */
export function contextEstimate(entries: readonly ContextEntry[]): { tokens: number; history: number } {
  let tokens = 0;
  let history = 0;
  for (const e of entries) {
    const own = Math.ceil(e.chars / CHARS_PER_TOKEN);
    history += own;
    tokens = e.usage && !e.compaction ? e.usage.prompt + e.usage.completion : tokens + own;
  }
  return { tokens, history };
}

/** `window` 0 means unknown: then only the provider's refusal tells. */
export function shouldCompact(estimate: { tokens: number; history: number }, window: number, unloaded = false): boolean {
  return window > 0 && estimate.tokens >= compactionCeiling(window) && (unloaded || estimate.history >= window * COMPACT_MIN_HISTORY);
}

const CONTINUE_PREFIX = 'Continue from the summary above.';

/** The user message after an automatic summary; keeps the pending request word for word. */
export function continueAfterCompaction(latestRequest: string): string {
  const text = latestRequest.trim();
  if (text.startsWith(CONTINUE_PREFIX)) return text;
  if (!text) return `${CONTINUE_PREFIX} My latest request is still pending; finish it.`;
  const clipped = text.length > 8000 ? `${text.slice(0, 8000)}…` : text;
  return `${CONTINUE_PREFIX} My latest request, unless the summary says it is done:\n\n${clipped}`;
}
