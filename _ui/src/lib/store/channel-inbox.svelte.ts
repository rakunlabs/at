import { getChannelInbox } from '@/lib/api/channels';
import { isFeatureEnabled } from '@/lib/store/features.svelte';
import { FEATURE_CHANNELS } from '@/lib/api/features';

/** Items waiting for the signed-in person in Channels (approvals, unread
 * mentions and direct messages), for the sidebar badge. */
export const channelInbox = $state({ attention: 0 });

let timer: ReturnType<typeof setInterval> | null = null;
let users = 0;

async function refresh() {
  if (!isFeatureEnabled(FEATURE_CHANNELS) || document.visibilityState !== 'visible') return;
  try {
    channelInbox.attention = (await getChannelInbox()).attention;
  } catch {
    /* a failed poll keeps the last count */
  }
}

/** Starts polling while at least one caller holds it; returns the release. */
export function watchChannelInbox(intervalMs = 60000): () => void {
  users++;
  if (!timer) {
    void refresh();
    timer = setInterval(refresh, intervalMs);
  }
  return () => {
    users--;
    if (users <= 0 && timer) {
      clearInterval(timer);
      timer = null;
      users = 0;
    }
  };
}

export function setChannelInboxAttention(n: number) {
  channelInbox.attention = n;
}
