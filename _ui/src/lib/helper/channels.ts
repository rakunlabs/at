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
  const re = /(^|[^\w@])@([\w.-]+)/g;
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
  const match = /(^|[^\w@])@([\w.-]*)$/.exec(before);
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
}

/**
 * Whether a message continues the previous one's author block: same author,
 * within five minutes, same day.
 */
export function continuesGroup(prev: GroupableMessage | undefined, cur: GroupableMessage): boolean {
  if (!prev) return false;
  if (prev.author_kind !== cur.author_kind || prev.author_id !== cur.author_id) return false;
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
export function channelRoute(id: string, opts: { thread?: string; message?: string } = {}): string {
  const q = new URLSearchParams();
  if (opts.thread) q.set('thread', opts.thread);
  if (opts.message) q.set('message', opts.message);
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
