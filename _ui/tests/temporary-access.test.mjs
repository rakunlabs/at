import assert from 'node:assert/strict';
import { test } from 'node:test';
import { moduleURL } from './typescript-module.mjs';

const load = async path => import(await moduleURL(new URL(path, import.meta.url)));
const { remaining, customDurationSeconds, temporaryDurations, TEMPORARY_MIN_SECONDS, TEMPORARY_MAX_SECONDS } = await load('../src/lib/helper/temporary-access.ts');

test('remaining time is coarse and never negative', () => {
  const now = Date.parse('2026-12-09T12:00:00Z');
  assert.equal(remaining('2026-12-09T11:59:00Z', now), 'expired');
  assert.equal(remaining('2026-12-09T12:00:20Z', now), '1 min left');
  assert.equal(remaining('2026-12-09T12:30:00Z', now), '30 min left');
  assert.equal(remaining('2026-12-09T13:00:00Z', now), '1 hour left');
  assert.equal(remaining('2026-12-10T12:00:00Z', now), '24 hours left');
  assert.equal(remaining('2026-12-16T12:00:00Z', now), '7 days left');
  assert.equal(remaining('not a date', now), 'expired');
});

test('custom durations stay inside the server window', () => {
  assert.equal(customDurationSeconds(7, 'days'), 7 * 86400);
  assert.equal(customDurationSeconds(2, 'hours'), 7200);
  assert.equal(customDurationSeconds(0.01, 'hours'), 0);
  assert.equal(customDurationSeconds(91, 'days'), 0);
  assert.equal(customDurationSeconds(-1, 'days'), 0);
  for (const d of temporaryDurations) assert.ok(d.seconds >= TEMPORARY_MIN_SECONDS && d.seconds <= TEMPORARY_MAX_SECONDS, d.label);
});
