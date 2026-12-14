import axios from 'axios';

// Which tab answers a foreground Chats turn. The answering tab holds a short
// lease on the server and renews it with its live draft; another device that
// opens the conversation watches that draft, cannot write, and may take the
// turn over. A taken-over tab is fenced: the server refuses its writes.
//
// This module is exercised by `tests/chat-presence.test.mjs`, whose harness
// compiles one `.ts` file; keep it free of relative imports.

const api = axios.create({ baseURL: 'api/v1' });

/** Header naming this tab on transcript writes. */
export const CHAT_CLIENT_HEADER = 'X-AT-Chat-Client';
/** How often the holder renews (and republishes its draft); the server forgets a lease after 75 s. */
export const PRESENCE_RENEW_MS = 2000;
/** How often a watcher polls the holder's draft. */
export const PRESENCE_WATCH_MS = 1500;
/** How often an idle page checks whether another device started a turn. */
export const PRESENCE_IDLE_MS = 5000;
/** The published draft is the answer's tail; the server keeps at most 32 KiB. */
export const PRESENCE_DRAFT_MAX = 16000;

export interface PresenceHolder {
  client_id: string;
  device: string;
  since: string;
  heartbeat_at: string;
  draft: string;
  status: string;
}

export interface PresenceState {
  holder: PresenceHolder | null;
  /** This tab holds the lease. */
  you: boolean;
  /** Set on a refused claim: this tab lost the lease it held. */
  revoked?: boolean;
  message?: string;
}

/** A claim or renewal another tab refused. */
export class PresenceConflict extends Error {
  constructor(public state: PresenceState) {
    super(state.message || 'Another device is answering this conversation.');
    this.name = 'PresenceConflict';
  }
}

let tabId = '';

/**
 * One ID per page load. It is not kept in sessionStorage: "duplicate tab"
 * copies that storage, and two tabs sharing an ID would both count as the
 * writer. A reloaded tab is a new writer; it released its old lease on unload.
 */
export function chatTabId(): string {
  return (tabId ||= crypto.randomUUID());
}

/** A short, human label for this device, e.g. "Android · Chrome". */
export function deviceLabel(userAgent: string = typeof navigator === 'undefined' ? '' : navigator.userAgent): string {
  const os = /Android/i.test(userAgent) ? 'Android'
    : /iPhone|iPad|iPod/i.test(userAgent) ? 'iOS'
    : /Windows/i.test(userAgent) ? 'Windows'
    : /Mac OS X|Macintosh/i.test(userAgent) ? 'macOS'
    : /CrOS/i.test(userAgent) ? 'ChromeOS'
    : /Linux/i.test(userAgent) ? 'Linux'
    : '';
  const browser = /Edg\//.test(userAgent) ? 'Edge'
    : /OPR\/|Opera/.test(userAgent) ? 'Opera'
    : /Firefox\//.test(userAgent) ? 'Firefox'
    : /Chrome\//.test(userAgent) ? 'Chrome'
    : /Safari\//.test(userAgent) ? 'Safari'
    : '';
  return [os, browser].filter(Boolean).join(' · ') || 'another device';
}

/** The tail of the live answer that is published to watchers. */
export function presenceDraft(text: string, max = PRESENCE_DRAFT_MAX): string {
  if (text.length <= max) return text;
  return '…' + text.slice(text.length - max + 1);
}

/**
 * What a watcher should do with a presence reading: watch the holder, stop
 * watching (the turn ended: reload saved history), or nothing.
 */
export function watchTransition(previous: PresenceHolder | null, state: PresenceState): { watch: PresenceHolder | null; reload: boolean } {
  const holder = state.holder && !state.you ? state.holder : null;
  if (!holder) return { watch: null, reload: !!previous };
  // A new step started (the draft restarted) or the activity changed: saved
  // rows may have moved on.
  const stepChanged = !previous || previous.client_id !== holder.client_id || holder.status !== previous.status || holder.draft.length < previous.draft.length;
  return { watch: holder, reload: stepChanged };
}

const path = (id: string) => `/chats/conversations/${encodeURIComponent(id)}/presence`;

function conflictState(error: unknown): PresenceState | null {
  const res = (error as { response?: { status?: number; data?: unknown } })?.response;
  if (res?.status !== 409 || !res.data || typeof res.data !== 'object') return null;
  return res.data as PresenceState;
}

export async function getChatPresence(conversationId: string, clientId = chatTabId()): Promise<PresenceState> {
  const res = await api.get<PresenceState>(path(conversationId), { params: { client_id: clientId } });
  return res.data;
}

/**
 * Take (renew false) or renew (renew true) the lease. With force the lease is
 * taken from another tab, which is then fenced. Rejects with PresenceConflict
 * when another tab holds it or this tab lost it.
 */
export async function claimChatPresence(
  conversationId: string,
  options: { renew?: boolean; force?: boolean; draft?: string; status?: string; device?: string; clientId?: string } = {},
): Promise<PresenceState> {
  try {
    const res = await api.put<PresenceState>(path(conversationId), {
      client_id: options.clientId ?? chatTabId(),
      device: options.device ?? deviceLabel(),
      draft: options.draft ?? '',
      status: options.status ?? '',
      renew: !!options.renew,
      force: !!options.force,
    });
    return res.data;
  } catch (e) {
    const state = conflictState(e);
    if (state) throw new PresenceConflict(state);
    throw e;
  }
}

export async function releaseChatPresence(conversationId: string, clientId = chatTabId()): Promise<void> {
  await api.delete(path(conversationId), { params: { client_id: clientId } });
}

/** Release while the page unloads: axios requests do not survive it, keepalive fetches do. */
export function releaseChatPresenceOnUnload(conversationId: string, clientId = chatTabId()): void {
  if (typeof fetch === 'undefined') return;
  void fetch(`api/v1${path(conversationId)}?client_id=${encodeURIComponent(clientId)}`, { method: 'DELETE', keepalive: true }).catch(() => {});
}
