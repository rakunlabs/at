// Branch navigation for Chats. Retry and edit archive the transcript tail on
// the server instead of deleting it; the message at a branch point then shows
// `‹ 2/3 ›` over the active tail and the archived ones that started there.

export interface BranchLike {
  id: string;
  from_sequence: number;
  started_at: string;
}

export interface BranchPosition {
  /** Branch ids in display order; '' is the active tail. */
  order: string[];
  /** Position of the active tail in `order`. */
  index: number;
}

// Saved messages carry second-precision times, so branches are compared at
// that precision too; ties then keep archived ones first (written earlier).
function time(value: string): number {
  const t = Date.parse(value);
  return Number.isFinite(t) ? Math.floor(t / 1000) : 0;
}

/**
 * Where the active message at `sequence` sits among its alternatives, ordered
 * by when each was first written. Null when there are no alternatives.
 */
export function branchPosition(branches: BranchLike[], sequence: number | null | undefined, activeStartedAt: string): BranchPosition | null {
  if (!sequence) return null;
  const siblings = branches.filter(b => b.from_sequence === sequence);
  if (siblings.length === 0) return null;
  const entries = [...siblings.map(b => ({ id: b.id, at: time(b.started_at) })), { id: '', at: time(activeStartedAt) }];
  // Stable: equal times keep archived ones first, since they were written earlier.
  entries.sort((a, b) => a.at - b.at);
  const order = entries.map(e => e.id);
  return { order, index: order.indexOf('') };
}

/** The archived branch to activate when moving `step` from the active tail. */
export function branchTarget(position: BranchPosition, step: number): string {
  const target = position.order[position.index + step];
  return target ?? '';
}
