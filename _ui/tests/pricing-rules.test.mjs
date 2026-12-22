import assert from 'node:assert/strict';
import { readFile } from 'node:fs/promises';
import { test } from 'node:test';
import ts from 'typescript';

const source = await readFile(new URL('../src/lib/helper/pricing-rules.ts', import.meta.url), 'utf8');
const code = ts.transpileModule(source, { compilerOptions: { target: ts.ScriptTarget.ES2022, module: ts.ModuleKind.ES2022 } }).outputText;
const { emptyRuleForm, ruleFormsFromRules, rulesFromForms, ruleCondition, sameRules } = await import(`data:text/javascript;base64,${Buffer.from(code).toString('base64')}`);

const long = { input_tokens_over: 272000, input: 4, output: 15, cache_read: 0.2, cache_write: 5 };
const peak = { days: ['mon', 'tue', 'wed', 'thu', 'fri'], utc: ['01:00-04:00', '06:00-10:00'], except_dates: ['2027-01-01'], input: 0.3, output: 1.2, cache_read: 0.006, cache_write: 0 };

test('rules survive the edit form unchanged', () => {
  assert.deepEqual(rulesFromForms(ruleFormsFromRules([long, peak])), { rules: [long, peak], error: '' });
  assert.deepEqual(rulesFromForms(ruleFormsFromRules(undefined)), { rules: [], error: '' });
});

test('number inputs may hand back numbers or null', () => {
  const form = { ...emptyRuleForm(), input_tokens_over: 1000, input: 1, output: 2, cache_read: 0, cache_write: 0 };
  assert.equal(rulesFromForms([form]).rules[0].input_tokens_over, 1000);
  assert.match(rulesFromForms([{ ...form, input: null }]).error, /all four prices/);
});

test('invalid rules are explained', () => {
  const base = ruleFormsFromRules([long])[0];
  for (const [change, want] of [
    [{ input_tokens_over: '' }, /threshold, days or UTC/],
    [{ input_tokens_over: '1.5' }, /whole number/],
    [{ utc: '4:00-6:00' }, /not a UTC window/],
    [{ utc: '22:00-02:00' }, /not a UTC window/],
    [{ utc: '01:00-02:00', except_dates: '1 Jan' }, /not a date/],
    [{ except_dates: '2027-01-01' }, /need days or UTC/],
    [{ output: '-1' }, /non-negative/],
  ]) assert.match(rulesFromForms([{ ...base, ...change }]).error, want);
});

test('labels and comparison', () => {
  assert.equal(ruleCondition(long), '> 272,000 input tokens');
  assert.equal(ruleCondition(peak), 'mon–fri 01:00-04:00, 06:00-10:00 UTC · except 1 dates');
  assert.ok(sameRules(undefined, []));
  assert.ok(sameRules([long], [{ ...long }]));
  assert.ok(!sameRules([long], [{ ...long, input: 5 }]));
});
