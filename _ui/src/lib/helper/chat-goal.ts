// A conversation's goal (/goal): the turn keeps going until the model marks
// it complete or blocked. Texts and limits mirror internal/server/chat-goal.go,
// which does the same in background runs.

export type GoalStatus = 'active' | 'paused' | 'complete' | 'blocked';
export interface ChatGoal { text: string; status: GoalStatus; note?: string }

export const GOAL_TOOL = 'goal_update';
export const GOAL_TEXT_MAX = 4000;
/** Steps a goal turn may take when the chat has no step budget of its own. */
export const GOAL_DEFAULT_STEPS = 500;
/** Reminders in a row without a tool call before the goal is paused. */
export const GOAL_IDLE_MAX = 3;

const REMINDER_OPEN = '<goal-reminder>';
export const GOAL_REMINDER = `${REMINDER_OPEN}\nThe goal is not marked complete yet. Continue with the next step now. When everything it asks for is done and checked, call ${GOAL_TOOL} with status "complete"; if you cannot go on without the user, call it with status "blocked".\n</goal-reminder>`;
export const GOAL_RESUME = 'Continue working toward the goal.';

export function isGoalReminder(text: string): boolean {
  return text.startsWith(REMINDER_OPEN);
}

export function parseGoal(value: unknown): ChatGoal | null {
  const g = value as Partial<ChatGoal> | null;
  if (!g || typeof g !== 'object' || typeof g.text !== 'string' || !g.text.trim()) return null;
  const status = (['active', 'paused', 'complete', 'blocked'] as const).find(s => s === g.status) ?? 'paused';
  return { text: g.text.slice(0, GOAL_TEXT_MAX), status, ...(typeof g.note === 'string' && g.note ? { note: g.note } : {}) };
}

export function goalSystemPrompt(goal: ChatGoal): string {
  return `## Goal\n\nThe user set a goal for this conversation. Keep working until it is reached; do not stop to report progress or ask whether to continue.\n\n<goal>\n${goal.text}\n</goal>\n\nBefore calling ${GOAL_TOOL} with status "complete", check the result (run the tests, read the output, look at the file) and name the evidence in the summary. Use status "blocked" only when you need something from the user that you cannot find out or decide yourself.`;
}

export const GOAL_TOOL_DEFINITION = {
  type: 'function' as const,
  function: {
    name: GOAL_TOOL,
    description: 'Report the state of the conversation\'s goal. complete: everything it asks for is done and checked. blocked: you cannot continue without the user. Do not call it for progress updates.',
    parameters: {
      type: 'object',
      properties: {
        status: { type: 'string', enum: ['complete', 'blocked'] },
        summary: { type: 'string', description: 'complete: what was done and how it was checked. blocked: what you need from the user.' },
      },
      required: ['status', 'summary'],
    },
  },
};

/** Applies a goal_update call; `goal` is unchanged when it is refused. */
export function applyGoalUpdate(goal: ChatGoal | null, args: Record<string, unknown>): { goal: ChatGoal | null; result: string } {
  if (!goal) return { goal, result: 'Error: the user removed the goal' };
  const summary = typeof args.summary === 'string' ? args.summary.trim() : '';
  if (args.status !== 'complete' && args.status !== 'blocked') return { goal, result: 'Error: status must be "complete" or "blocked"' };
  if (!summary) return { goal, result: 'Error: summary is required' };
  return {
    goal: { ...goal, status: args.status, note: summary.slice(0, GOAL_TEXT_MAX) },
    result: `Goal marked ${args.status}. Now give the user your final answer.`,
  };
}
