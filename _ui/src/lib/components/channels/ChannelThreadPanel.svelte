<script lang="ts">
  import { Bell, BellOff, Loader2, X } from 'lucide-svelte';
  import type { ChannelMessage, ChannelRef, ChannelRunStep } from '@/lib/api/channels';
  import { clampThreadWidth, draftKey, readThreadWidth, THREAD_WIDTH_DEFAULT, THREAD_WIDTH_KEY, THREAD_WIDTH_MIN, type MentionCandidate, type StreamedText, type ParsedChannelCommand } from '@/lib/helper/channels';
  import ChannelMessageList from './ChannelMessageList.svelte';
  import ChannelComposer from './ChannelComposer.svelte';

  // The thread beside a channel timeline: its root, the replies and a reply
  // composer. Loading and live updates stay with the page, which owns the
  // channel's messages; this panel only shows them and reports actions.
  interface Props {
    root: ChannelMessage;
    replies: ChannelMessage[];
    loading: boolean;
    channelId: string;
    /** Archived channels and deleted roots take no replies. */
    canReply: boolean;
    members: MentionCandidate[];
    selfId: string;
    nameOf: (kind: string, id: string) => string;
    avatarSeedOf: (id: string) => string | undefined;
    progress: Record<string, string>;
    streamed?: Record<string, StreamedText>;
    liveSteps?: Record<string, ChannelRunStep[]>;
    /** First unread reply when the thread was opened. */
    newFromId?: string;
    following: boolean;
    /** Follow or unfollow (members only). */
    onfollow?: (on: boolean) => void;
    /** The person scrolled: what is in view may now be read. */
    onscrolled?: () => void;
    oncopylink?: (msg: ChannelMessage) => void;
    onunread?: (msg: ChannelMessage) => void;
    onretry?: (msg: ChannelMessage) => void;
    ontask?: (msg: ChannelMessage) => void;
    canManage: boolean;
    highlightId: string;
    /** The scrolling list, so the page can keep it at the newest reply. */
    scroller?: HTMLDivElement | null;
    onclose: () => void;
    onsend: (content: string, mentions: ChannelRef[], fileIds: string[]) => Promise<boolean>;
    ontyping?: () => void;
    oncommand?: (cmd: ParsedChannelCommand) => Promise<boolean>;
    typing?: string;
    onedit: (msg: ChannelMessage, content: string, fileIds?: string[]) => Promise<void>;
    ondelete: (msg: ChannelMessage) => void;
    onstop: (msg: ChannelMessage) => void;
    ondecide: (msg: ChannelMessage, approve: boolean, remember?: boolean) => Promise<void>;
    onreact: (msg: ChannelMessage, emoji: string, on: boolean) => void;
  }

  let {
    root, replies, loading, channelId, canReply, members, selfId, nameOf, avatarSeedOf, progress, streamed = {}, canManage, highlightId,
    scroller = $bindable(null), onclose, onsend, onedit, ondelete, onstop, ondecide, onreact, ontyping, typing = '', oncommand,
    liveSteps = {}, newFromId = '', following, onfollow, onscrolled, oncopylink, onunread, onretry, ontask,
  }: Props = $props();

  // Panel width (desktop only), resizable from its left edge.
  let panel = $state<HTMLElement | null>(null);
  let width = $state(readThreadWidth());
  let resizing = $state(false);

  function setWidth(w: number) {
    width = clampThreadWidth(w, panel?.parentElement?.clientWidth ?? window.innerWidth);
    localStorage.setItem(THREAD_WIDTH_KEY, String(width));
  }

  function startResize(e: PointerEvent) {
    if (e.button !== 0 || !panel) return;
    e.preventDefault();
    const handle = e.currentTarget as HTMLElement;
    handle.setPointerCapture(e.pointerId);
    const right = panel.getBoundingClientRect().right;
    resizing = true;
    const move = (ev: PointerEvent) => setWidth(right - ev.clientX);
    const end = () => {
      resizing = false;
      handle.removeEventListener('pointermove', move);
      handle.removeEventListener('pointerup', end);
      handle.removeEventListener('pointercancel', end);
    };
    handle.addEventListener('pointermove', move);
    handle.addEventListener('pointerup', end);
    handle.addEventListener('pointercancel', end);
  }

  function resizeKey(e: KeyboardEvent) {
    const step = e.shiftKey ? 64 : 16;
    if (e.key === 'ArrowLeft') setWidth(width + step);
    else if (e.key === 'ArrowRight') setWidth(width - step);
    else if (e.key === 'Home') setWidth(THREAD_WIDTH_DEFAULT);
    else return;
    e.preventDefault();
  }
</script>

<aside bind:this={panel} style:--thread-w={`${width}px`} class="flex w-full min-w-0 shrink-0 flex-col border-l border-dark-border md:relative md:w-(--thread-w) max-md:absolute max-md:inset-0 max-md:z-20 max-md:bg-dark-base" aria-label="Thread">
  <!-- svelte-ignore a11y_no_noninteractive_tabindex, a11y_no_noninteractive_element_interactions -->
  <div
    role="separator"
    aria-orientation="vertical"
    aria-label="Resize thread"
    aria-valuenow={width}
    aria-valuemin={THREAD_WIDTH_MIN}
    tabindex="0"
    title="Drag to resize · double-click to reset"
    onpointerdown={startResize}
    ondblclick={() => setWidth(THREAD_WIDTH_DEFAULT)}
    onkeydown={resizeKey}
    class={['absolute inset-y-0 -left-1 z-10 hidden w-2 cursor-col-resize touch-none select-none md:block hover:bg-accent/40 focus-visible:bg-accent/40 focus-visible:outline-none', resizing ? 'bg-accent/60' : '']}
  ></div>
  <header class="flex h-11 shrink-0 items-center justify-between border-b border-dark-border px-3">
    <h2 class="flex-1 text-sm font-medium text-dark-text">Thread</h2>
    {#if onfollow && root.created_at}
      <button onclick={() => onfollow(!following)} aria-pressed={following} title={following ? 'You see new replies as unread. Click to stop following.' : 'Follow to see new replies as unread'} class="inline-flex h-8 items-center gap-1.5 px-2 text-xs text-dark-text-secondary hover:bg-dark-elevated hover:text-dark-text">{#if following}<Bell size={13} /> Following{:else}<BellOff size={13} /> Follow{/if}</button>
    {/if}
    <button onclick={onclose} aria-label="Close thread" class="flex size-8 items-center justify-center text-dark-text-secondary hover:bg-dark-elevated"><X size={15} /></button>
  </header>
  <div bind:this={scroller} onscroll={() => onscrolled?.()} class="min-h-0 flex-1 overflow-y-auto py-2">
    {#if root.created_at}
      <ChannelMessageList messages={[root]} {selfId} {nameOf} {avatarSeedOf} {progress} {streamed} {canManage} thread {onedit} {ondelete} {onstop} {ondecide} {onreact} {oncopylink} {ontask} {highlightId} />
    {/if}
    <div class="my-2 flex items-center px-4"><span class="text-[11px] text-dark-text-muted">{replies.length} {replies.length === 1 ? 'reply' : 'replies'}</span><div class="ml-3 h-px flex-1 bg-dark-border-subtle"></div></div>
    {#if loading}
      <div class="flex justify-center py-4"><Loader2 size={14} class="animate-spin text-dark-text-muted" /></div>
    {:else}
      <ChannelMessageList messages={replies} {liveSteps} {newFromId} {oncopylink} {onunread} {onretry} {ontask} {selfId} {nameOf} {avatarSeedOf} {progress} {streamed} {canManage} thread {onedit} {ondelete} {onstop} {ondecide} {onreact} {highlightId} />
    {/if}
  </div>
  {#if canReply}
    {#key root.id}<ChannelComposer {members} placeholder="Reply…" label="Reply in thread" {channelId} {onsend} {ontyping} {typing} {oncommand} draft={selfId ? draftKey(selfId, channelId, root.id) : ''} />{/key}
  {/if}
</aside>
