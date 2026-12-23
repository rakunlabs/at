type Guard = () => string | false;

declare global {
  interface Window { atLeaveGuard?: Guard | null }
}

/** Asks before leaving the page while `guard` returns a question. Returns the
 * function that removes it. The listeners live in public/leave-guard.js. */
export function guardLeaving(guard: Guard): () => void {
  window.atLeaveGuard = guard;
  return () => { if (window.atLeaveGuard === guard) window.atLeaveGuard = null; };
}
