/** Browser side of channel push notifications. Pure helpers are exported
 * for tests; the rest touches the service worker. */

export const PUSH_KIND_LABELS: Record<string, string> = {
  approval: 'Approvals waiting for you',
  mention: 'Mentions of you',
  dm: 'Direct messages',
  answer: 'Agent answers to your messages',
  message: 'Every message, in channels you set to all messages',
  chat_waiting: 'Chats: a question or approval waits for you',
  chat_answer: 'Chats: a background run finished',
};

/** The kinds a Channels device setting shows, and the Chats ones. */
export const CHANNEL_PUSH_KINDS = ['approval', 'mention', 'dm', 'answer', 'message'] as const;
export const CHAT_PUSH_KINDS = ['chat_waiting', 'chat_answer'] as const;

/** VAPID keys are base64url; PushManager wants the raw bytes. */
export function urlBase64ToBytes(value: string): Uint8Array<ArrayBuffer> {
  const padded = value.replace(/-/g, '+').replace(/_/g, '/') + '='.repeat((4 - (value.length % 4)) % 4);
  const raw = atob(padded);
  const out = new Uint8Array(new ArrayBuffer(raw.length));
  for (let i = 0; i < raw.length; i++) out[i] = raw.charCodeAt(i);
  return out;
}

export function bytesEqual(a: ArrayBuffer | null | undefined, b: Uint8Array): boolean {
  if (!a) return false;
  const x = new Uint8Array(a);
  return x.length === b.length && x.every((v, i) => v === b[i]);
}

/** A short device name from the user agent, editable by nobody but useful
 * to tell devices apart in the list. */
export function deviceLabel(ua: string): string {
  const browser = /Edg\//.test(ua) ? 'Edge' : /Firefox\//.test(ua) ? 'Firefox' : /Chrome\//.test(ua) ? 'Chrome' : /Safari\//.test(ua) ? 'Safari' : 'Browser';
  const os = /iPhone|iPad/.test(ua) ? 'iOS' : /Android/.test(ua) ? 'Android' : /Mac OS X/.test(ua) ? 'macOS' : /Windows/.test(ua) ? 'Windows' : /Linux/.test(ua) ? 'Linux' : '';
  return os ? `${browser} on ${os}` : browser;
}

/** Splits a route from a notification click into the hash route and the
 * workspace it belongs to. Only /channels and /chats/<id> routes are accepted. */
export function notificationRoute(route: string, workspaceID: string): { route: string; workspace: string } {
  const safe = isNotificationRoute(route) ? route : '/channels';
  return { route: safe, workspace: typeof workspaceID === 'string' ? workspaceID : '' };
}

export function isNotificationRoute(route: unknown): route is string {
  return typeof route === 'string' && (route.startsWith('/channels') || route.startsWith('/chats/'));
}

export type PushSupport = 'supported' | 'insecure' | 'unsupported' | 'install';

export function pushSupport(): PushSupport {
  if (typeof window === 'undefined') return 'unsupported';
  if (!window.isSecureContext) return 'insecure';
  if (!('serviceWorker' in navigator) || !('Notification' in window)) return 'unsupported';
  if (!('PushManager' in window)) {
    // iOS exposes Web Push only to apps added to the home screen.
    return /iPhone|iPad/.test(navigator.userAgent) ? 'install' : 'unsupported';
  }
  return 'supported';
}

async function registration(): Promise<ServiceWorkerRegistration> {
  return navigator.serviceWorker.ready;
}

export async function currentPushSubscription(): Promise<PushSubscription | null> {
  if (pushSupport() !== 'supported') return null;
  return (await registration()).pushManager.getSubscription();
}

/** Subscribes this browser with the installation's key, replacing a
 * subscription made with another key. Asks for permission first. */
export async function subscribePush(publicKey: string): Promise<PushSubscription> {
  const permission = await Notification.requestPermission();
  if (permission !== 'granted') throw new Error(permission === 'denied' ? 'Notifications are blocked for this site. Allow them in the browser settings.' : 'Notifications were not allowed.');
  const reg = await registration();
  const key = urlBase64ToBytes(publicKey);
  const existing = await reg.pushManager.getSubscription();
  if (existing && bytesEqual(existing.options.applicationServerKey, key)) return existing;
  if (existing) await existing.unsubscribe();
  return reg.pushManager.subscribe({ userVisibleOnly: true, applicationServerKey: key });
}

/** Hex SHA-256 of an endpoint, matching the server's endpoint_hash. */
export async function endpointHash(endpoint: string): Promise<string> {
  const digest = await crypto.subtle.digest('SHA-256', new TextEncoder().encode(endpoint));
  return Array.from(new Uint8Array(digest), b => b.toString(16).padStart(2, '0')).join('');
}
