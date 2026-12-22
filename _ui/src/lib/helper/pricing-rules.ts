// Conditional model rates: form state, validation and labels for the Pricing
// page. A rule replaces all four base prices for a whole request; the first
// matching rule wins (server: pricing/rules.go).

export interface PricingRule {
  input_tokens_over?: number;
  days?: string[];
  utc?: string[];
  except_dates?: string[];
  input: number;
  output: number;
  cache_read: number;
  cache_write: number;
}

export interface PricingRuleForm {
  input_tokens_over: string;
  days: string[];
  utc: string;
  except_dates: string;
  input: string;
  output: string;
  cache_read: string;
  cache_write: string;
}

export const ruleDays = ['mon', 'tue', 'wed', 'thu', 'fri', 'sat', 'sun'] as const;
export const rulePriceFields = ['input', 'output', 'cache_read', 'cache_write'] as const;

export function emptyRuleForm(): PricingRuleForm {
  return { input_tokens_over: '', days: [], utc: '', except_dates: '', input: '', output: '', cache_read: '0', cache_write: '0' };
}

export function ruleFormsFromRules(rules: PricingRule[] | undefined): PricingRuleForm[] {
  return (rules || []).map((rule) => ({
    input_tokens_over: rule.input_tokens_over ? String(rule.input_tokens_over) : '',
    days: [...(rule.days || [])],
    utc: (rule.utc || []).join(', '),
    except_dates: (rule.except_dates || []).join(', '),
    input: String(rule.input),
    output: String(rule.output),
    cache_read: String(rule.cache_read),
    cache_write: String(rule.cache_write),
  }));
}

// Number inputs hand back numbers (or null) through bind:value.
const text = (value: unknown): string => String(value ?? '').trim();
const list = (value: string): string[] => value.split(/[\s,]+/).filter(Boolean);

/** Rules for the API, or the first problem found in the form. */
export function rulesFromForms(forms: PricingRuleForm[]): { rules: PricingRule[]; error: string } {
  const rules: PricingRule[] = [];
  for (const [index, form] of forms.entries()) {
    const fail = (message: string) => ({ rules: [], error: `Rule ${index + 1}: ${message}` });
    const over = text(form.input_tokens_over);
    const utc = list(form.utc);
    const except = list(form.except_dates);
    if (over !== '' && (!Number.isInteger(Number(over)) || Number(over) < 1)) return fail('the token threshold must be a positive whole number');
    if (over === '' && form.days.length === 0 && utc.length === 0) return fail('set a token threshold, days or UTC hours');
    const badWindow = utc.find((window) => {
      const m = /^([01]\d|2[0-3]):[0-5]\d-(([01]\d|2[0-3]):[0-5]\d|24:00)$/.test(window);
      return !m || window.slice(0, 5) >= window.slice(6);
    });
    if (badWindow) return fail(`"${badWindow}" is not a UTC window like 01:00-04:00`);
    const badDate = except.find((date) => !/^\d{4}-\d{2}-\d{2}$/.test(date));
    if (badDate) return fail(`"${badDate}" is not a date like 2027-01-01`);
    if (except.length > 0 && form.days.length === 0 && utc.length === 0) return fail('excluded dates need days or UTC hours');
    const prices = { input: 0, output: 0, cache_read: 0, cache_write: 0 };
    for (const field of rulePriceFields) {
      const raw = text(form[field]);
      const value = Number(raw);
      if (raw === '' || !Number.isFinite(value) || value < 0) return fail('fill all four prices with non-negative numbers');
      prices[field] = value;
    }
    rules.push({
      ...(over !== '' ? { input_tokens_over: Number(over) } : {}),
      ...(form.days.length > 0 ? { days: ruleDays.filter((day) => form.days.includes(day)) } : {}),
      ...(utc.length > 0 ? { utc } : {}),
      ...(except.length > 0 ? { except_dates: except } : {}),
      ...prices,
    });
  }
  return { rules, error: '' };
}

/** Short condition text, e.g. "> 272,000 input tokens" or "mon–fri 01:00-04:00 UTC". */
export function ruleCondition(rule: PricingRule): string {
  const parts: string[] = [];
  if (rule.input_tokens_over) parts.push(`> ${rule.input_tokens_over.toLocaleString('en-US')} input tokens`);
  if (rule.days?.length || rule.utc?.length) {
    const days = rule.days || [];
    const first = ruleDays.indexOf(days[0] as (typeof ruleDays)[number]);
    const consecutive = days.length > 2 && days.every((day, i) => ruleDays[first + i] === day);
    const dayText = consecutive ? `${days[0]}–${days[days.length - 1]}` : days.join(', ');
    parts.push([dayText, (rule.utc || []).join(', '), 'UTC'].filter(Boolean).join(' '));
  }
  if (rule.except_dates?.length) parts.push(`except ${rule.except_dates.length} dates`);
  return parts.join(' · ');
}

export function sameRules(a: PricingRule[] | undefined, b: PricingRule[] | undefined): boolean {
  const key = (rules: PricingRule[] | undefined) => JSON.stringify((rules || []).map((rule) => [
    rule.input_tokens_over || 0, rule.days || [], rule.utc || [], rule.except_dates || [], rule.input, rule.output, rule.cache_read, rule.cache_write,
  ]));
  return key(a) === key(b);
}
