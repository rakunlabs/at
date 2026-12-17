import { push } from 'svelte-spa-router';
import { workspaceTransport, switchWorkspace } from '../api/transport';
import { isNotificationRoute, notificationRoute } from './channel-push';

/** Opening a notification while AT is open: the worker posts the route.
 * A notification of another workspace switches to it first. */
export function listenForNotificationClicks() {
  if (!('serviceWorker' in navigator)) return;
  navigator.serviceWorker.addEventListener('message', event => {
    if (event.data?.type !== 'at-open-route') return;
    const { route, workspace } = notificationRoute(event.data.route, event.data.workspace_id);
    if (workspace && workspace !== workspaceTransport.selected) {
      window.location.hash = route;
      void switchWorkspace(workspace);
      return;
    }
    push(route);
  });
}

/** A notification (or a chat link opened in a new tab) carries `ws=` in the
 * hash, because a new tab does not share the opener's workspace selection. */
export function takeNotificationWorkspace(): string {
  const hash = window.location.hash;
  const q = hash.indexOf('?');
  // Only notification and chat routes may choose the workspace.
  const route = hash.slice(1, q < 0 ? undefined : q);
  if (q < 0 || !(isNotificationRoute(route) || route === '/chats')) return '';
  const params = new URLSearchParams(hash.slice(q + 1));
  const ws = params.get('ws') || '';
  if (!ws) return '';
  params.delete('ws');
  const rest = params.toString();
  window.history.replaceState(null, '', hash.slice(0, q) + (rest ? '?' + rest : ''));
  return ws;
}
