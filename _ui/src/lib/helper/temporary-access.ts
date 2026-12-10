// Presets offered when granting or extending temporary access. The server
// enforces 5 minutes to 90 days; these stay inside it.
export const temporaryDurations = [
  { label: '1 hour', seconds: 3600 },
  { label: '1 day', seconds: 86400 },
  { label: '1 week', seconds: 7 * 86400 },
  { label: '2 weeks', seconds: 14 * 86400 },
  { label: '30 days', seconds: 30 * 86400 },
  { label: '90 days', seconds: 90 * 86400 },
];

export const TEMPORARY_MIN_SECONDS = 5 * 60;
export const TEMPORARY_MAX_SECONDS = 90 * 86400;

// customDurationSeconds turns a number of days/hours into seconds, or 0 when
// the value is unusable or outside the allowed window.
export function customDurationSeconds(amount: number, unit: 'hours' | 'days'): number {
  if (!Number.isFinite(amount) || amount <= 0) return 0;
  const seconds = Math.round(amount * (unit === 'days' ? 86400 : 3600));
  return seconds >= TEMPORARY_MIN_SECONDS && seconds <= TEMPORARY_MAX_SECONDS ? seconds : 0;
}

// remaining describes how long until expiresAt, coarsely: "6 days left".
export function remaining(expiresAt: string, now = Date.now()): string {
  const ms = Date.parse(expiresAt) - now;
  if (!Number.isFinite(ms) || ms <= 0) return 'expired';
  const minutes = Math.floor(ms / 60000);
  if (minutes < 60) return `${Math.max(minutes, 1)} min left`;
  const hours = Math.floor(minutes / 60);
  if (hours < 48) return `${hours} hour${hours === 1 ? '' : 's'} left`;
  const days = Math.floor(hours / 24);
  return `${days} days left`;
}
