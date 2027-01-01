// Pure logic for the Channels page: the live socket client, mention parsing
// and message grouping. Kept free of Svelte so node tests can import it.

export interface SocketEvent {
  type: string;
  channel?: string;
  message?: string;
  thread?: string;
  member_kind?: string;
  member_id?: string;
  detail?: string;
  channels?: string[];
  /** run.text: part of a running answer (see the server's ChannelEvent). */
  text?: string;
  offset?: number;
  call?: number;
  /** run.progress: a tool call that started or ended. */
  step?: { tool: string; status: 'running' | 'ok' | 'error'; ms: number };
  step_index?: number;
}

/** A running answer's text as streamed so far. */
export interface StreamedText {
  call: number;
  text: string;
}

/**
 * Applies a run.text event. A higher call starts over; a gap (a missed
 * event) leaves the text as is, so the page waits for the stored answer.
 */
export function applyStreamedText(current: StreamedText | undefined, ev: { text?: string; offset?: number; call?: number }): StreamedText | undefined {
  const call = ev.call ?? 0, offset = ev.offset ?? 0, text = ev.text ?? '';
  if (!current || call > current.call) return offset === 0 ? { call, text } : current;
  if (call < current.call) return current;
  if (offset === current.text.length) return { call, text: current.text + text };
  if (offset + text.length <= current.text.length) return current; // already have it
  return current;
}

interface SocketLike {
  readyState: number;
  send(data: string): void;
  close(): void;
  onopen: ((ev: any) => void) | null;
  onmessage: ((ev: { data: any }) => void) | null;
  onclose: ((ev: any) => void) | null;
  onerror: ((ev: any) => void) | null;
}

export interface ChannelSocketOptions {
  url: () => string;
  onEvent: (ev: SocketEvent) => void;
  /** Called after every (re)connect and on `resync`: refetch after cursors. */
  onResync: () => void;
  onStatus?: (connected: boolean) => void;
  create?: (url: string) => SocketLike;
  setTimer?: (fn: () => void, ms: number) => unknown;
  clearTimer?: (handle: unknown) => void;
}

/**
 * One socket per tab. It only says that something changed; the page reads
 * content through REST. Subscriptions are re-sent after every reconnect, and
 * every reconnect also triggers a resync, because events sent while the
 * socket was down are not replayed.
 */
export class ChannelSocket {
  private ws: SocketLike | null = null;
  private subscribed = new Set<string>();
  private attempts = 0;
  private timer: unknown = null;
  private closed = false;
  private hadConnection = false;

  constructor(private opts: ChannelSocketOptions) {}

  start() {
    this.closed = false;
    this.connect();
  }

  stop() {
    this.closed = true;
    if (this.timer !== null) (this.opts.clearTimer ?? clearTimeout)(this.timer as any);
    this.timer = null;
    this.ws?.close();
    this.ws = null;
  }

  subscribe(ids: string[]) {
    const fresh = ids.filter(id => id && !this.subscribed.has(id));
    for (const id of fresh) this.subscribed.add(id);
    if (fresh.length) this.send({ type: 'subscribe', channels: fresh });
  }

  unsubscribe(ids: string[]) {
    const gone = ids.filter(id => this.subscribed.delete(id));
    if (gone.length) this.send({ type: 'unsubscribe', channels: gone });
  }

  /** Says this person is writing, at most once per 2.5s per place. */
  typing(channel: string, thread = '', now = Date.now()) {
    if (!channel || !this.subscribed.has(channel)) return;
    const key = `${channel}/${thread}`;
    const last = this.typingSent.get(key);
    if (last !== undefined && now - last < 2500) return;
    this.typingSent.set(key, now);
    this.send({ type: 'typing', channel, thread });
  }
  private typingSent = new Map<string, number>();

  private send(cmd: object) {
    if (this.ws && this.ws.readyState === 1) this.ws.send(JSON.stringify(cmd));
  }

  private connect() {
    if (this.closed) return;
    const create = this.opts.create ?? ((url: string) => new WebSocket(url) as unknown as SocketLike);
    let ws: SocketLike;
    try {
      ws = create(this.opts.url());
    } catch {
      this.schedule();
      return;
    }
    this.ws = ws;
    ws.onmessage = (msg) => {
      let ev: SocketEvent;
      try {
        ev = JSON.parse(typeof msg.data === 'string' ? msg.data : '');
      } catch {
        return;
      }
      if (ev.type === 'ready') {
        this.attempts = 0;
        this.opts.onStatus?.(true);
        if (this.subscribed.size) this.send({ type: 'subscribe', channels: [...this.subscribed] });
        if (this.hadConnection) this.opts.onResync();
        this.hadConnection = true;
        return;
      }
      if (ev.type === 'resync') {
        this.opts.onResync();
        return;
      }
      if (ev.type === 'subscribed' || ev.type === 'pong') return;
      this.opts.onEvent(ev);
    };
    ws.onclose = () => {
      if (this.ws === ws) this.ws = null;
      this.opts.onStatus?.(false);
      this.schedule();
    };
    ws.onerror = () => {
      try { ws.close(); } catch { /* already closing */ }
    };
  }

  private schedule() {
    if (this.closed || this.timer !== null) return;
    const delay = reconnectDelay(this.attempts++);
    this.timer = (this.opts.setTimer ?? setTimeout)(() => {
      this.timer = null;
      this.connect();
    }, delay);
  }
}

/** Exponential backoff with a ceiling: 0.5s, 1s, 2s … 15s. */
export function reconnectDelay(attempt: number): number {
  return Math.min(15000, 500 * 2 ** Math.max(0, attempt));
}

export interface MentionCandidate {
  kind: 'user' | 'agent';
  id: string;
  name: string;
  /** What an agent does, shown in the mention menu. */
  description?: string;
}

/** Mention handles are names with whitespace collapsed to `-`. */
export function mentionHandle(name: string): string {
  return name.trim().replace(/\s+/g, '-');
}

/**
 * Resolves `@handle` tokens in text against channel members. Matching is
 * case-insensitive and whole-word; unknown handles are left as text.
 */
export function parseMentions(text: string, members: MentionCandidate[]): { kind: 'user' | 'agent'; id: string }[] {
  const byHandle = new Map<string, MentionCandidate>();
  for (const m of members) byHandle.set(mentionHandle(m.name).toLowerCase(), m);
  const out: { kind: 'user' | 'agent'; id: string }[] = [];
  const seen = new Set<string>();
  const re = /(^|[^\p{L}\p{M}\p{N}_@])@([\p{L}\p{M}\p{N}_.-]+)/gu;
  let match: RegExpExecArray | null;
  while ((match = re.exec(text))) {
    const handle = match[2].replace(/[.-]+$/, '').toLowerCase();
    const m = byHandle.get(handle);
    if (!m) continue;
    const key = m.kind + ':' + m.id;
    if (seen.has(key)) continue;
    seen.add(key);
    out.push({ kind: m.kind, id: m.id });
  }
  return out;
}

/**
 * The `@word` being typed at the caret, or null. Used for autocomplete.
 */
export function mentionQueryAt(text: string, caret: number): { start: number; query: string } | null {
  const before = text.slice(0, caret);
  const match = /(^|[^\p{L}\p{M}\p{N}_@])@([\p{L}\p{M}\p{N}_.-]*)$/u.exec(before);
  if (!match) return null;
  return { start: caret - match[2].length - 1, query: match[2] };
}

export function filterMentionCandidates(members: MentionCandidate[], query: string, limit = 8): MentionCandidate[] {
  const q = query.toLowerCase();
  const scored = members
    .map(m => ({ m, h: mentionHandle(m.name).toLowerCase() }))
    .filter(({ h }) => !q || h.includes(q))
    .sort((a, b) => Number(!a.h.startsWith(q)) - Number(!b.h.startsWith(q)) || Number(a.m.kind !== 'agent') - Number(b.m.kind !== 'agent') || a.h.localeCompare(b.h));
  return scored.slice(0, limit).map(({ m }) => m);
}

export interface GroupableMessage {
  id: string;
  author_kind: string;
  author_id: string;
  created_at: string;
  via?: { kind: string; name: string };
}

/**
 * Whether a message continues the previous one's author block: same author,
 * within five minutes, same day.
 */
export function continuesGroup(prev: GroupableMessage | undefined, cur: GroupableMessage): boolean {
  if (!prev) return false;
  if (prev.author_kind !== cur.author_kind || prev.author_id !== cur.author_id || prev.via?.name !== cur.via?.name) return false;
  const a = Date.parse(prev.created_at), b = Date.parse(cur.created_at);
  if (!Number.isFinite(a) || !Number.isFinite(b)) return false;
  if (new Date(a).toDateString() !== new Date(b).toDateString()) return false;
  return b - a < 5 * 60 * 1000;
}

/** Whether a day separator belongs before cur. */
export function startsNewDay(prev: GroupableMessage | undefined, cur: GroupableMessage): boolean {
  if (!prev) return true;
  return new Date(prev.created_at).toDateString() !== new Date(cur.created_at).toDateString();
}

/**
 * Merges fetched messages into a sorted list by ID (ULIDs sort by time),
 * replacing existing entries so edits and finished runs update in place.
 */
export function mergeMessages<T extends { id: string }>(current: T[], incoming: T[]): T[] {
  if (!incoming.length) return current;
  const map = new Map(current.map(m => [m.id, m]));
  for (const m of incoming) map.set(m.id, m);
  return [...map.values()].sort((a, b) => (a.id < b.id ? -1 : a.id > b.id ? 1 : 0));
}

/** Display title for a channel: `#name`, or the other members of a DM. */
export function channelTitle(ch: { kind: string; name: string; members?: { kind: string; id: string; name?: string }[] }, selfId: string): string {
  if (ch.kind !== 'dm') return ch.name;
  const others = (ch.members || []).filter(m => !(m.kind === 'user' && m.id === selfId));
  if (!others.length) return 'Just you';
  return others.map(m => m.name || m.id).join(', ');
}

/**
 * One line explaining who answers a message, or '' when there is nothing
 * worth saying (a single mention, or a plain conversation).
 */
export function routingNote(
  msg: { author_kind: string; mentions: { kind: string; id: string }[]; referenced?: { kind: string; id: string }[]; routing?: { by: string; picked: { kind: string; id: string }[]; reason?: string } },
  nameOf: (kind: string, id: string) => string,
): string {
  const names = (refs: { kind: string; id: string }[]) => refs.map(r => '@' + nameOf(r.kind, r.id)).join(', ');
  // On an agent's answer, referenced lists agents it consulted privately.
  if (msg.author_kind === 'agent') return msg.referenced?.length ? `Asked ${names(msg.referenced)} privately` : '';
  if (msg.author_kind !== 'user') return '';
  const referenced = msg.referenced || [];
  const r = msg.routing;
  if (referenced.length) return `Only mentioned: ${names(referenced)}`;
  if (!r) return '';
  if (r.by === 'fallback' && msg.mentions.length > 1) return '';
  if (msg.mentions.length) return '';
  if (!r.picked.length) return r.by === 'none' && r.reason?.startsWith('no agent here') ? '' : `No agent will answer${r.reason ? ' — ' + r.reason : ''}`;
  const via = r.by === 'judge' ? 'picked by the judge' : r.by === 'rule:reply' ? 'continuing the thread' : r.by === 'rule:alone' ? 'you are alone with it' : r.by;
  return `Answering: ${names(r.picked)} (${via})`;
}

/** Tooltip for the routing note: the reason and each agent's score. */
export function routingTitle(
  msg: { routing?: { reason?: string; scores?: Record<string, number> } },
  nameOf: (kind: string, id: string) => string,
): string {
  const r = msg.routing;
  if (!r) return '';
  const lines: string[] = [];
  if (r.reason) lines.push(r.reason);
  const scores = Object.entries(r.scores || {}).sort((a, b) => b[1] - a[1]);
  for (const [id, p] of scores) {
    const label = id === '_needs_agent' ? 'Needs an agent' : '@' + nameOf('agent', id);
    lines.push(`${label}: ${Math.round(p * 100)}%`);
  }
  return lines.join('\n');
}

/** Limits mirrored from the server (service.ChannelFileMaxBytes, …). */
export const CHANNEL_FILE_MAX_BYTES = 25 << 20;
export const CHANNEL_FILES_PER_MESSAGE = 10;

export function formatFileSize(n: number): string {
  if (n >= 1 << 20) return `${(n / (1 << 20)).toFixed(1)} MB`;
  if (n >= 1 << 10) return `${Math.round(n / (1 << 10))} KB`;
  return `${n} B`;
}

/** Image types the browser shows inline (others are offered as downloads). */
export function isPreviewableImage(contentType: string): boolean {
  return ['image/png', 'image/jpeg', 'image/gif', 'image/webp'].includes(contentType);
}

/** Checks a selection against the limits; returns the accepted files and
 * a reason for each refused one. */
export function admitChannelFiles(existing: number, files: { name: string; size: number }[]): { accepted: number[]; refused: string[] } {
  const accepted: number[] = [];
  const refused: string[] = [];
  files.forEach((f, i) => {
    if (f.size === 0) refused.push(`${f.name} is empty.`);
    else if (f.size > CHANNEL_FILE_MAX_BYTES) refused.push(`${f.name} is larger than ${CHANNEL_FILE_MAX_BYTES >> 20} MB.`);
    else if (existing + accepted.length >= CHANNEL_FILES_PER_MESSAGE) refused.push(`${f.name}: at most ${CHANNEL_FILES_PER_MESSAGE} files per message.`);
    else accepted.push(i);
  });
  return { accepted, refused };
}

/** Optimistic reaction update, in the server's order (most used first). */
export function toggleReaction<R extends { emoji: string; count: number; users: string[] }>(list: R[], emoji: string, self: string, on: boolean): R[] {
  const out = list.map(r => ({ ...r, users: [...r.users] }));
  const hit = out.find(r => r.emoji === emoji);
  if (on) {
    if (hit) { if (!hit.users.includes(self)) { hit.users.push(self); hit.count = hit.users.length; } }
    else out.push({ emoji, count: 1, users: [self] } as R);
  } else if (hit) {
    hit.users = hit.users.filter(u => u !== self);
    hit.count = hit.users.length;
  }
  return out.filter(r => r.count > 0);
}

/** Splits a search snippet (matches between « and ») into parts for safe
 * rendering without HTML. */
export function snippetParts(snippet: string): { text: string; hit: boolean }[] {
  const out: { text: string; hit: boolean }[] = [];
  const re = /«([^»]*)»/g;
  let last = 0;
  for (const m of snippet.matchAll(re)) {
    if (m.index! > last) out.push({ text: snippet.slice(last, m.index), hit: false });
    out.push({ text: m[1], hit: true });
    last = m.index! + m[0].length;
  }
  if (last < snippet.length) out.push({ text: snippet.slice(last), hit: false });
  return out;
}

/** Hash route of a channel, optionally opening a thread and marking a
 * message (the server builds the same form for notifications). */
export function channelRoute(id: string, opts: { thread?: string; message?: string; ws?: string } = {}): string {
  const q = new URLSearchParams();
  if (opts.thread) q.set('thread', opts.thread);
  if (opts.message) q.set('message', opts.message);
  if (opts.ws) q.set('ws', opts.ws);
  const qs = q.toString();
  return `/channels/${encodeURIComponent(id)}${qs ? '?' + qs : ''}`;
}

/** Short place name: "#name", or "Direct message". */
export function channelPlace(ch: { kind: string; name: string }): string {
  return ch.kind === 'dm' ? 'Direct message' : '#' + ch.name;
}

/** A judge picker entry: how the provider will answer, so the choice is informed. */
export interface JudgeChoice {
  value: string;
  label: string;
  hint: string;
  rank: number;
}

interface JudgeProviderLike {
  key: string;
  reference?: string;
  type: string;
  auth_type?: string;
  models?: string[];
}

/**
 * Judge options in the order they should be preferred: System 1 services,
 * then OpenAI with an API key (Decisions API), then everything else, which
 * answers through its chat model. A subscription sign-in (ChatGPT/Codex,
 * Copilot, Claude Code) reaches no decisions endpoint, so it is labelled as
 * chat and costs subscription usage.
 */
export function judgeChoices(providers: JudgeProviderLike[]): JudgeChoice[] {
  const out: JudgeChoice[] = [];
  for (const p of providers) {
    const key = p.reference || p.key;
    const subscription = !!p.auth_type;
    let label: string, hint: string, rank: number;
    if (p.type === 'systemone') {
      label = 'decision service'; rank = 0;
      hint = 'one System 1 call per message, typically well under a second.';
    } else if (p.type === 'openai' && !subscription) {
      label = 'OpenAI Decisions API'; rank = 1;
      hint = 'one gpt-6-luna decision call per message (API key, billed per token).';
    } else {
      label = subscription ? `chat model (${p.auth_type} sign-in)` : 'chat model'; rank = 2;
      hint = subscription
        ? 'no decisions endpoint for subscription sign-in, so each judgement is a short chat call counted against the subscription. Pick a small, fast model.'
        : 'each judgement is a short chat call to this model. Pick a small, fast one.';
    }
    if (rank === 2 && p.models?.length) {
      for (const m of p.models) out.push({ value: `${key}/${m}`, label, hint, rank });
    } else {
      out.push({ value: key, label, hint, rank });
    }
  }
  return out.sort((a, b) => a.rank - b.rank);
}

/**
 * The message to show for a failed channel request: the server's reason
 * when it sent one (400/403/409/503 carry a sentence meant for the person),
 * otherwise the caller's fallback, which is more specific than the generic
 * 500 text. Network failures say so, because "could
 * not save" reads like a refusal when the request never arrived.
 */
export function channelErrorMessage(e: unknown, fallback: string): string {
  const err = e as { response?: { status?: number; data?: { message?: unknown } }; code?: string } | null;
  const message = err?.response?.data?.message;
  if (typeof message === 'string' && message.trim() && err?.response?.status !== 500) return message;
  if (err && !err.response && (err.code === 'ERR_NETWORK' || err.code === 'ECONNABORTED')) {
    return `${fallback} The server could not be reached.`;
  }
  return fallback;
}

/**
 * The message to mark as read in a timeline or thread, or '' when there is
 * nothing new or its end is not in view (seen false).
 */
export function channelReadTarget(messages: { id: string; local?: unknown }[], lastRead: string | undefined, seen = true): string {
  const last = seen ? messages.findLast(m => !m.local)?.id || '' : '';
  return last > (lastRead || '') ? last : '';
}

/** First message after lastRead that is news to the person ('' for none). */
export function firstUnread(messages: { id: string; author_kind: string; author_id: string; via?: unknown }[], lastRead: string | undefined, selfId: string): string {
  if (!lastRead) return '';
  return messages.find(m => m.id > lastRead && (m.via || !(m.author_kind === 'user' && m.author_id === selfId)))?.id || '';
}

interface RunStep { tool: string; status: 'running' | 'ok' | 'error'; ms: number }

/** Applies a live tool step. A gap (missed event) leaves the list as it is. */
export function applyRunStep(steps: RunStep[] | undefined, index: number, step: RunStep): RunStep[] {
  const next = [...(steps || [])];
  if (index <= next.length) next[index] = step;
  return next;
}

/** "3 tools · 4.2s", with failures named. */
export function stepsSummary(steps: RunStep[]): string {
  const failed = steps.filter(s => s.status === 'error').length;
  const parts = [`${steps.length} ${steps.length === 1 ? 'tool call' : 'tool calls'}`, formatStepTime(steps.reduce((n, s) => n + s.ms, 0))];
  if (failed) parts.push(`${failed} failed`);
  return parts.join(' · ');
}

export function formatStepTime(ms: number): string {
  if (ms < 1000) return `${Math.max(0, Math.round(ms))}ms`;
  if (ms < 60000) return `${(ms / 1000).toFixed(1)}s`;
  return `${Math.floor(ms / 60000)}m ${Math.round((ms % 60000) / 1000)}s`;
}

export interface SwitcherEntry { key: string; label: string; unread: number }

/** Conversations for the quick switcher: names starting with the query come
 * first, then the ones with news, otherwise in the order given. */
export function filterSwitcher<T extends SwitcherEntry>(entries: T[], query: string, limit = 12): T[] {
  const q = query.trim().toLowerCase().replace(/^[#@]/, '');
  return entries
    .map((e, i) => ({ e, i, label: e.label.toLowerCase() }))
    .filter(x => !q || x.label.includes(q))
    .sort((a, b) => Number(!!q && !a.label.startsWith(q)) - Number(!!q && !b.label.startsWith(q)) || Number(!a.e.unread) - Number(!b.e.unread) || a.i - b.i)
    .slice(0, limit).map(x => x.e);
}

export const THREAD_WIDTH_KEY = 'at.channels.thread-width';
export const THREAD_WIDTH_DEFAULT = 448;
export const THREAD_WIDTH_MIN = 320;

/** Saved thread panel width, or the default when none (or a bad one) is saved. */
export function readThreadWidth(storage: Pick<Storage, 'getItem'> = localStorage): number {
  const n = Number(storage.getItem(THREAD_WIDTH_KEY));
  return Number.isFinite(n) && n >= THREAD_WIDTH_MIN ? n : THREAD_WIDTH_DEFAULT;
}

/** Clamps a thread width so the timeline beside it keeps at least 320px. */
export function clampThreadWidth(w: number, containerWidth: number): number {
  const room = containerWidth - 320;
  return Math.round(Math.max(THREAD_WIDTH_MIN, Math.min(w, Math.max(THREAD_WIDTH_MIN, room))));
}

/** How long a typing notice stays without a repeat (repeated every ~2.5s). */
export const TYPING_TTL_MS = 6000;

/** Who is typing where: `channel/thread` → user id → expiry (ms). */
export type TypingState = Record<string, Record<string, number>>;

export function typingPlace(channel: string, thread = ''): string {
  return `${channel}/${thread}`;
}

/** Records a typing notice, dropping expired entries. Returns a new object. */
export function noteTyping(state: TypingState, place: string, user: string, now = Date.now()): TypingState {
  const next = pruneTyping(state, now);
  next[place] = { ...(next[place] || {}), [user]: now + TYPING_TTL_MS };
  return next;
}

export function clearTyping(state: TypingState, place: string, user: string): TypingState {
  if (!state[place]?.[user]) return state;
  const next = { ...state, [place]: { ...state[place] } };
  delete next[place][user];
  return next;
}

export function pruneTyping(state: TypingState, now = Date.now()): TypingState {
  const next: TypingState = {};
  for (const [place, users] of Object.entries(state)) {
    const live = Object.fromEntries(Object.entries(users).filter(([, until]) => until > now));
    if (Object.keys(live).length) next[place] = live;
  }
  return next;
}

/** "Ada is typing…", "Ada and Bob are typing…", "Several people are typing…" */
export function typingLabel(state: TypingState, place: string, selfId: string, nameOf: (id: string) => string, now = Date.now()): string {
  const users = Object.entries(state[place] || {}).filter(([id, until]) => id !== selfId && until > now).map(([id]) => nameOf(id));
  if (!users.length) return '';
  if (users.length === 1) return `${users[0]} is typing…`;
  if (users.length === 2) return `${users[0]} and ${users[1]} are typing…`;
  return 'Several people are typing…';
}

// Unsent composer text, per account, channel and thread, kept in this
// browser only. Bounded so a forgotten draft cannot grow storage forever.
export const DRAFTS_KEY = 'at.channels.drafts';
export const DRAFTS_MAX = 50;
export const DRAFT_MAX_CHARS = 32 * 1024;
const DRAFT_TTL_MS = 30 * 24 * 3600 * 1000;

type DraftStore = Record<string, { text: string; at: number }>;
type DraftStorage = Pick<Storage, 'getItem' | 'setItem'>;

export function draftKey(user: string, channel: string, thread = ''): string {
  return `${user}:${channel}:${thread}`;
}

function readDrafts(storage: DraftStorage): DraftStore {
  try {
    const parsed = JSON.parse(storage.getItem(DRAFTS_KEY) || '{}');
    return parsed && typeof parsed === 'object' && !Array.isArray(parsed) ? parsed : {};
  } catch {
    return {};
  }
}

export function loadDraft(key: string, storage: DraftStorage = localStorage, now = Date.now()): string {
  const d = readDrafts(storage)[key];
  return d && typeof d.text === 'string' && now - d.at < DRAFT_TTL_MS ? d.text : '';
}

/** Saves text as the draft for key; empty text removes it. */
export function saveDraft(key: string, text: string, storage: DraftStorage = localStorage, now = Date.now()): void {
  const drafts = readDrafts(storage);
  if (text.trim()) drafts[key] = { text: text.slice(0, DRAFT_MAX_CHARS), at: now };
  else delete drafts[key];
  const kept = Object.entries(drafts)
    .filter(([, d]) => d && typeof d.text === 'string' && now - d.at < DRAFT_TTL_MS)
    .sort((a, b) => b[1].at - a[1].at)
    .slice(0, DRAFTS_MAX);
  try {
    storage.setItem(DRAFTS_KEY, JSON.stringify(Object.fromEntries(kept)));
  } catch {
    // Storage full or blocked: drafts are a convenience.
  }
}

// ─── Thread commands ───

export type ChannelCommandName = 'summarize' | 'retry' | 'reflect';

export interface ChannelCommandInfo {
  name: ChannelCommandName;
  usage: string;
  description: string;
}

export const CHANNEL_COMMANDS: ChannelCommandInfo[] = [
  { name: 'summarize', usage: '/summarize [focus] [@agent]', description: 'An agent summarizes this conversation: decisions, open questions, next steps.' },
  { name: 'retry', usage: '/retry [@agent]', description: "Set the agent's last answer aside and have it answer again." },
  { name: 'reflect', usage: '/reflect [@agent]', description: 'Propose memory notes from this conversation. Only you see them until you approve.' },
];

export interface ParsedChannelCommand {
  name: ChannelCommandName;
  /** The agent named with @handle, if any. */
  agentId: string;
  /** The remaining words (the focus of a summary). */
  focus: string;
}

/**
 * Reads a composer text as a thread command. Returns null for anything that
 * is not exactly a known command, so ordinary messages that start with a
 * slash are sent as they are.
 */
export function parseChannelCommand(text: string, members: MentionCandidate[]): ParsedChannelCommand | null {
  const m = /^\/(summarize|retry|reflect)(?:\s+([\s\S]*))?$/.exec(text.trim());
  if (!m) return null;
  const name = m[1] as ChannelCommandName;
  let rest = (m[2] || '').trim();
  let agentId = '';
  const agents = members.filter(c => c.kind === 'agent');
  // The first @handle naming an agent member picks the agent.
  const handles = [...rest.matchAll(/(^|\s)@([^\s@]+)/g)];
  for (const h of handles) {
    const want = h[2].replace(/[.,;:!?]+$/, '').toLowerCase();
    const found = agents.find(a => mentionHandle(a.name).toLowerCase() === want);
    if (found) {
      agentId = found.id;
      rest = (rest.slice(0, h.index) + rest.slice((h.index ?? 0) + h[0].length)).replace(/\s+/g, ' ').trim();
      break;
    }
  }
  if (name !== 'summarize' && rest) return null;
  return { name, agentId, focus: rest };
}

/** Commands matching what is typed after a leading slash, for the menu. */
export function channelCommandSuggestions(text: string): ChannelCommandInfo[] {
  const m = /^\/(\w*)$/.exec(text);
  if (!m) return [];
  return CHANNEL_COMMANDS.filter(c => c.name.startsWith(m[1].toLowerCase()));
}
