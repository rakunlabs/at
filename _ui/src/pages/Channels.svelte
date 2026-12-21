<script lang="ts">
  import { onDestroy, onMount, tick, untrack } from 'svelte';
  import { SvelteSet } from 'svelte/reactivity';
  import { push, router } from 'svelte-spa-router';
  import { Hash, Lock, Plus, Search, X, Loader2, Users, Archive, ArchiveRestore, LogOut, Bot, UserPlus, MessageSquare, PanelLeft, ArrowLeft, ArrowDown, Pencil, Settings2, Inbox, Bell, NotebookPen, Pin, TerminalSquare } from 'lucide-svelte';
  import { storeNavbar } from '@/lib/store/store.svelte';
  import { storeAuth } from '@/lib/store/auth.svelte';
  import { addToast } from '@/lib/store/toast.svelte';
  import {
    listChannels, getChannel, createChannel, openDirectMessage, updateChannel, joinChannel,
    addChannelMembers, removeChannelMember, markChannelRead, listChannelMessages, getChannelMessage,
    postChannelMessage, editChannelMessage, deleteChannelMessage, stopChannelRun, channelSocketURL,
    setChannelAgentAutoReply, getChannelSettings, saveChannelSettings, decideChannelApproval, getChannelInbox, setChannelReaction, setChannelPin, listChannelPins, runChannelCommand, searchChannelMessages, getChannelDirectory,
    type ChannelDirectoryEntry,
    type ChannelInboxItem, type ChannelSearchHit,
    type Channel, type ChannelMessage, type ChannelRef, type ChannelSettings,
  } from '@/lib/api/channels';
  import { can } from '@/lib/store/workspace.svelte';
  import { setChannelInboxAttention } from '@/lib/store/channel-inbox.svelte';
  import { getInfo } from '@/lib/api/gateway';
  import { isNativeAdmin } from '@/lib/store/auth.svelte';
  import { judgeChoices, channelErrorMessage, channelReadTarget, draftKey, noteTyping, clearTyping, pruneTyping, typingPlace, typingLabel, type TypingState, readThreadWidth, type JudgeChoice, ChannelSocket, channelTitle, mergeMessages, toggleReaction, channelRoute, applyStreamedText, type StreamedText, type ParsedChannelCommand, type MentionCandidate, type SocketEvent } from '@/lib/helper/channels';
  import ChannelMessageList from '@/lib/components/channels/ChannelMessageList.svelte';
  import ChannelComposer from '@/lib/components/channels/ChannelComposer.svelte';
  import ChannelNotifications from '@/lib/components/channels/ChannelNotifications.svelte';
  import ChannelNotesPanel from '@/lib/components/channels/ChannelNotesPanel.svelte';
  import ChannelPinsPanel from '@/lib/components/channels/ChannelPinsPanel.svelte';
  import ChannelDeveloperSpacesPanel from '@/lib/components/channels/ChannelDeveloperSpacesPanel.svelte';
  import { isFeatureEnabled } from '@/lib/store/features.svelte';
  import { FEATURE_DEVELOPER_SPACES } from '@/lib/api/features';
  import ChannelThreadPanel from '@/lib/components/channels/ChannelThreadPanel.svelte';
  import ChannelInbox from '@/lib/components/channels/ChannelInbox.svelte';
  import ChannelSearchResults from '@/lib/components/channels/ChannelSearchResults.svelte';

  interface Props { params?: { id?: string } }
  let { params = {} }: Props = $props();

  storeNavbar.title = 'Channels';

  type DirectoryEntry = ChannelDirectoryEntry;


  let selfId = $state('');
  let channels = $state<Channel[]>([]);
  let browsable = $state<Channel[]>([]);
  let directory = $state<DirectoryEntry[]>([]);
  let loading = $state(true);
  let loadError = $state('');
  let connected = $state(false);
  let search = $state('');
  let showListMobile = $state(true);
  let showList = $state(true);

  let current = $state<Channel | null>(null);
  let messages = $state<ChannelMessage[]>([]);
  let loadingMessages = $state(false);
  let hasOlder = $state(false);
  let loadingOlder = $state(false);
  let messagesEl = $state<HTMLDivElement | null>(null);
  let stickToBottom = true;
  // Reactive copy of stickToBottom for the jump-to-latest button, and the
  // number of messages that arrived below while scrolled up.
  let atBottom = $state(true);
  let newBelow = $state(0);
  // Where the "New" divider sits: the first unread message on opening.
  let newFromId = $state('');

  let threadRoot = $state<ChannelMessage | null>(null);
  let threadMessages = $state<ChannelMessage[]>([]);
  let loadingThread = $state(false);
  let threadEl = $state<HTMLDivElement | null>(null);

  let progress = $state<Record<string, string>>({});
  // Text of running answers as the model writes it (run.text).
  let streamed = $state<Record<string, StreamedText>>({});
  let showMembers = $state(false);
  let showNotes = $state(false);
  let showSpaces = $state(false);
  let notesRefresh = $state(0);
  let dialog = $state<'' | 'create' | 'dm' | 'browse' | 'add' | 'settings' | 'notifications'>('');
  let showInbox = $state(false);
  // Message search results (null: not searching).
  let searchHits = $state<ChannelSearchHit[] | null>(null);
  let searching = $state(false);
  let searchHere = $state(false);
  let searchedFor = $state('');
  let inbox = $state<ChannelInboxItem[]>([]);
  let inboxAttention = $state(0);
  let inboxLoading = $state(false);
  let settings = $state<ChannelSettings | null>(null);
  let judgeDraft = $state('');
  let routerDraft = $state(true);
  let judgeOptions = $state<JudgeChoice[]>([]);
  const selectedJudge = $derived(judgeOptions.find(o => o.value === judgeDraft));
  let savingSettings = $state(false);
  const canConfigure = $derived(isNativeAdmin() || can('workspace.write'));
  let editingTopic = $state(false);
  let topicDraft = $state('');

  // Create-channel form
  let newKind = $state<'public' | 'private'>('public');
  let newName = $state('');
  let newTopic = $state('');
  let newMembers = $state<ChannelRef[]>([]);
  let creating = $state(false);
  let pickerSearch = $state('');

  const nameIndex = $derived.by(() => {
    const map = new Map<string, string>();
    for (const e of directory) map.set(e.kind + ':' + e.id, e.name);
    for (const ch of channels) for (const m of ch.members || []) if (m.name) map.set(m.kind + ':' + m.id, m.name);
    for (const m of current?.members || []) if (m.name) map.set(m.kind + ':' + m.id, m.name);
    return map;
  });
  const seedIndex = $derived(new Map(directory.filter(e => e.kind === 'agent').map(e => [e.id, e.avatar_seed])));
  function nameOf(kind: string, id: string) {
    if (kind === 'system') return 'System';
    return nameIndex.get(kind + ':' + id) || (kind === 'agent' ? 'Agent' : 'Someone');
  }
  const avatarSeedOf = (id: string) => seedIndex.get(id) || undefined;

  const descriptionIndex = $derived(new Map(directory.filter(e => e.kind === 'agent' && e.description).map(e => [e.id, e.description!])));
  const mentionMembers = $derived<MentionCandidate[]>((current?.members || [])
    .filter(m => !(m.kind === 'user' && m.id === selfId))
    .map(m => ({ kind: m.kind, id: m.id, name: m.name || nameOf(m.kind, m.id), description: m.kind === 'agent' ? descriptionIndex.get(m.id) : undefined })));

  const filtered = $derived(channels.filter(ch => !search.trim() || channelTitle(ch, selfId).toLowerCase().includes(search.trim().toLowerCase())));
  const rooms = $derived(filtered.filter(ch => ch.kind !== 'dm' && !ch.archived_at));
  const directs = $derived(filtered.filter(ch => ch.kind === 'dm' && !ch.archived_at));
  const archived = $derived(filtered.filter(ch => ch.archived_at));
  const canManage = $derived(!!current && (current.role === 'owner'));

  const socket = new ChannelSocket({
    url: channelSocketURL,
    onEvent: handleEvent,
    onResync: () => { void resync(); },
    onStatus: (ok) => { connected = ok; },
  });

  // ─── Loading ───

  async function loadDirectory() {
    try {
      const res = await getChannelDirectory();
      selfId = res.self;
      directory = res.entries;
    } catch {
      selfId = storeAuth.identity?.subject || '';
    }
  }

  async function loadChannels() {
    try {
      channels = await listChannels();
      loadError = '';
      socket.subscribe(channels.map(c => c.id));
    } catch (e: any) {
      loadError = channelErrorMessage(e, 'Could not load channels.');
    }
  }

  // Async work captures the channel it started in and drops its result when
  // the person has moved on meanwhile.
  const stillOn = (id: string) => current?.id === id;
  // Takes a fresh copy of a channel only if it is still the open one; an
  // answer for a channel the person has left must not switch back to it.
  function adoptChannel(ch: Channel | null | undefined) {
    if (ch && stillOn(ch.id)) current = ch;
  }

  async function openChannel(id: string) {
    if (!id) { current = null; messages = []; return; }
    threadRoot = null;
    showMembers = false;
    showNotes = false;
    showPins = false;
    showSpaces = false;
    pins = [];
    streamed = {};
    editingTopic = false;
    loadingMessages = true;
    stickToBottom = true;
    newFromId = '';
    newBelow = 0;
    hasOlder = false;
    loadingPins = false;
    // The previous channel must not take input while this one loads.
    const previous = current?.id;
    try {
      const [ch, page] = await Promise.all([getChannel(id), listChannelMessages(id, { limit: 50 })]);
      if (params.id !== id) return;
      current = ch;
      messages = page;
      // Messages posted while the page loaded arrived as events for a
      // channel that was not open yet; fetch them now.
      if (previous !== id && page.length) {
        const missed = await listChannelMessages(id, { after: page[page.length - 1].id, limit: 100 }).catch(() => []);
        if (stillOn(id) && missed.length) messages = mergeMessages(messages, missed);
        if (!stillOn(id)) return;
      }
      hasOlder = page.length >= 50;
      socket.subscribe([id]);
      showListMobile = false;
      // The first message I have not read, by someone else.
      const read = ch.last_read_message_id || '';
      newFromId = read ? page.find(m => m.id > read && !(m.author_kind === 'user' && m.author_id === selfId))?.id || '' : '';
      await tick();
      const first = newFromId ? document.getElementById(`channel-msg-${newFromId}`) : null;
      if (first && messagesEl && first.offsetTop > messagesEl.clientHeight / 2) {
        first.scrollIntoView({ block: 'start' });
        messagesEl.scrollTop -= 32;
        stickToBottom = isNearBottom(messagesEl);
        atBottom = stickToBottom;
      } else {
        scrollToBottom(messagesEl);
      }
      void markRead();
    } catch (e: any) {
      if (params.id !== id) return;
      current = null;
      messages = [];
      addToast(e?.response?.status === 404 ? 'That channel is not available.' : (channelErrorMessage(e, 'Could not open the channel.')), 'alert');
      push('/channels');
    } finally {
      if (params.id === id) loadingMessages = false;
    }
  }

  // Callers share the page in flight, so a reveal waiting for older pages
  // does not give up while a scroll-triggered load is running.
  let olderLoad: Promise<void> | null = null;
  function loadOlder(): Promise<void> {
    if (olderLoad) return olderLoad;
    if (!current || !messages.length) return Promise.resolve();
    const id = current.id;
    loadingOlder = true;
    olderLoad = (async () => {
      const el = messagesEl;
      const before = el ? el.scrollHeight - el.scrollTop : 0;
      try {
        const page = await listChannelMessages(id, { before: messages[0].id, limit: 50 });
        if (!stillOn(id)) return;
        hasOlder = page.length >= 50;
        messages = mergeMessages(messages, page);
        await tick();
        if (el) el.scrollTop = el.scrollHeight - before;
      } catch (e: any) {
        if (stillOn(id)) {
          // Stop retrying on every scroll; reopening the channel tries again.
          hasOlder = false;
          addToast(channelErrorMessage(e, 'Could not load older messages.'), 'alert');
        }
      } finally {
        loadingOlder = false;
        olderLoad = null;
      }
    })();
    return olderLoad;
  }

  async function openThread(root: ChannelMessage) {
    if (threadRoot?.id !== root.id) threadMessages = [];
    threadRoot = root;
    showMembers = false;
    showNotes = false;
    showPins = false;
    showSpaces = false;
    loadingThread = true;
    try {
      const list = await listChannelMessages(root.channel_id, { thread: root.id, limit: 100 });
      if (threadRoot?.id !== root.id) return;
      const loaded = list.find(m => m.id === root.id) || (root.created_at ? root : null);
      if (!loaded) {
        // A link to a thread that no longer exists (or a reply, not a root).
        threadRoot = null;
        addToast('That thread is not available.', 'alert');
        return;
      }
      threadRoot = loaded;
      threadMessages = list.filter(m => m.id !== root.id);
      await tick();
      scrollToBottom(threadEl);
      void markRead();
    } catch {
      if (threadRoot?.id !== root.id) return;
      threadRoot = null;
      addToast('Could not load the thread.', 'alert');
    } finally {
      if (threadRoot?.id === root.id || !threadRoot) loadingThread = false;
    }
  }

  // Refetch everything that may have changed while events were not arriving.
  async function resync() {
    void loadInbox();
    await loadChannels();
    if (current) {
      const id = current.id;
      const last = messages.findLast(m => !m.local)?.id;
      const fresh = last ? await listChannelMessages(id, { after: last, limit: 100 }).catch(() => []) : [];
      // Running answers may have finished meanwhile.
      const running = messages.filter(m => m.status === 'running');
      const updated = await Promise.all(running.map(m => getChannelMessage(m.channel_id, m.id).catch(() => null)));
      if (!stillOn(id)) return;
      messages = mergeMessages(messages, [...fresh, ...updated.filter(Boolean) as ChannelMessage[]]);
      if (threadRoot) void openThread(threadRoot);
    }
  }

  // ─── Live events ───

  let refreshTimer: ReturnType<typeof setTimeout> | null = null;
  let typingState = $state<TypingState>({});
  let typingTimer: ReturnType<typeof setTimeout> | null = null;
  // Re-evaluate labels when the next notice expires.
  function scheduleTypingPrune() {
    if (typingTimer) clearTimeout(typingTimer);
    const next = Math.min(...Object.values(typingState).flatMap(u => Object.values(u)));
    if (!Number.isFinite(next)) return;
    typingTimer = setTimeout(() => { typingState = pruneTyping(typingState); scheduleTypingPrune(); }, Math.max(100, next - Date.now() + 50));
  }
  const typingName = (id: string) => nameOf('user', id);
  // Last "online" notice per person; repeated every 25s while connected.
  let presence = $state<Record<string, number>>({});
  let presenceNow = $state(Date.now());
  const presenceTick = setInterval(() => { presenceNow = Date.now(); }, 15000);
  const isOnline = (id: string) => id === selfId || (presence[id] ?? 0) > presenceNow - 60000;
  // My messages whose answerers are still being decided, shown as "deciding";
  // openOnAnswer opens the thread once an agent starts answering one.
  const awaitingAnswer = new SvelteSet<string>();
  const openOnAnswer = new Set<string>();
  const awaitTimers = new Set<ReturnType<typeof setTimeout>>();
  function awaitAnswer(id: string) {
    awaitingAnswer.add(id);
    openOnAnswer.add(id);
    // The decision normally lands within seconds; never wait forever.
    const t = setTimeout(() => { awaitTimers.delete(t); awaitingAnswer.delete(id); openOnAnswer.delete(id); }, 60000);
    awaitTimers.add(t);
  }
  function scheduleChannelRefresh() {
    if (refreshTimer) return;
    refreshTimer = setTimeout(() => { refreshTimer = null; void loadChannels(); }, 400);
  }

  async function handleEvent(ev: SocketEvent) {
    const chID = ev.channel || '';
    if (ev.type.startsWith('message.') || ev.type === 'read') scheduleInbox();
    switch (ev.type) {
      case 'message.created':
      case 'message.updated':
      case 'message.deleted': {
        if (ev.message && ev.type !== 'message.created') delete progress[ev.message];
        if (current && chID === current.id && ev.message) {
          const msg = await getChannelMessage(chID, ev.message).catch(() => null);
          if (!msg || !stillOn(chID)) return;
          // The stored answer replaces the streamed text once the run is done.
          if (msg.status !== 'running' && streamed[msg.id]) delete streamed[msg.id];
          // A posted message ends its author's typing notice.
          if (ev.type === 'message.created' && msg.author_kind === 'user') typingState = clearTyping(typingState, typingPlace(chID, msg.thread_root_id || ''), msg.author_id);
          if (ev.type === 'message.created' && msg.author_kind === 'user' && msg.author_id === selfId) {
            // The echo replaces one placeholder: the oldest with that text.
            const isEcho = (m: ChannelMessage) => !!m.local && m.content === msg.content && (m.thread_root_id || '') === (msg.thread_root_id || '');
            const echoed = [...messages, ...threadMessages].filter(isEcho).sort((a, b) => (a.id < b.id ? -1 : 1))[0];
            if (echoed) {
              messages = messages.filter(m => m.id !== echoed.id);
              threadMessages = threadMessages.filter(m => m.id !== echoed.id);
            }
          }
          if (msg.status === 'passed') {
            messages = messages.filter(m => m.id !== msg.id);
            threadMessages = threadMessages.filter(m => m.id !== msg.id);
            return;
          }
          if (!msg.thread_root_id) {
            // The decision landed: whoever answers shows up on their own.
            if (msg.routing || msg.reply_count > 0) awaitingAnswer.delete(msg.id);
            const nearBottom = isNearBottom(messagesEl);
            const isNew = ev.type === 'message.created' && !messages.some(m => m.id === msg.id);
            messages = mergeMessages(messages, [msg]);
            if (nearBottom) { await tick(); scrollToBottom(messagesEl); }
            else if (isNew) newBelow++;
            if (document.visibilityState === 'visible') void markRead();
          } else {
            // Reply counters live on the root; refresh it in place.
            const rootIdx = messages.findIndex(m => m.id === msg.thread_root_id);
            if (rootIdx >= 0 && ev.type === 'message.created') {
              const root = await getChannelMessage(chID, msg.thread_root_id).catch(() => null);
              if (root && stillOn(chID)) messages = mergeMessages(messages, [root]);
              if (root && stillOn(chID) && msg.author_kind === 'agent' && openOnAnswer.delete(root.id) && !threadRoot) void openThread(root);
            }
            if (threadRoot && msg.thread_root_id === threadRoot.id) {
              const nearBottom = isNearBottom(threadEl);
              threadMessages = mergeMessages(threadMessages, [msg]);
              if (nearBottom) { await tick(); scrollToBottom(threadEl); }
              if (document.visibilityState === 'visible') void markRead();
            }
          }
          if (threadRoot && msg.id === threadRoot.id) threadRoot = msg;
          if (showPins && (ev.detail === 'pin' || pins.some(p => p.id === msg.id))) void loadPins();
        }
        if (ev.type === 'message.created' && (!current || chID !== current.id)) scheduleChannelRefresh();
        break;
      }
      case 'run.progress':
        if (ev.message && ev.detail) progress[ev.message] = ev.detail;
        break;
      case 'run.text':
        if (ev.message) {
          const next = applyStreamedText(streamed[ev.message], ev);
          if (next && next !== streamed[ev.message]) {
            streamed[ev.message] = next;
            // A model call that writes text is not using a tool any more.
            delete progress[ev.message];
            const el = threadRoot && ev.thread === threadRoot.id ? threadEl : !ev.thread ? messagesEl : null;
            if (el && isNearBottom(el)) { await tick(); scrollToBottom(el); }
          }
        }
        break;
      case 'presence':
        if (ev.member_id) {
          const next = { ...presence };
          if (ev.detail === 'offline') delete next[ev.member_id];
          else next[ev.member_id] = Date.now();
          presence = next;
        }
        break;
      case 'typing':
        if (chID && ev.member_id && ev.member_id !== selfId) {
          typingState = noteTyping(typingState, typingPlace(chID, ev.thread || ''), ev.member_id);
          scheduleTypingPrune();
        }
        break;
      case 'member.changed':
      case 'channel.updated':
        scheduleChannelRefresh();
        if (current && chID === current.id) notesRefresh++;
        if (current && chID === current.id) {
          const ch = await getChannel(chID).catch(() => null);
          adoptChannel(ch);
        }
        break;
      case 'channel.removed':
        channels = channels.filter(c => c.id !== chID);
        if (current?.id === chID) {
          addToast('You no longer have access to that channel.', 'warn');
          push('/channels');
        }
        break;
    }
  }

  // ─── Actions ───

  // '~' sorts after every ULID, so a message being sent stays last.
  let localSeq = 0;
  function sendingPlaceholder(channelId: string, content: string, mentions: ChannelRef[], thread?: string): ChannelMessage {
    return {
      id: `~sending-${String(++localSeq).padStart(8, '0')}`, channel_id: channelId, thread_root_id: thread, author_kind: 'user', author_id: selfId,
      content, mentions, referenced: [], hop: 0, status: 'posted', reply_count: 0, created_at: new Date().toISOString(), local: 'sending',
    };
  }

  async function send(content: string, mentions: ChannelRef[], fileIds: string[], thread?: string): Promise<boolean> {
    if (!current) return false;
    const id = current.id;
    // Show the message at once; the server's copy replaces it.
    const local = content ? sendingPlaceholder(id, content, mentions, thread) : null;
    const dropLocal = () => {
      if (!local) return;
      messages = messages.filter(m => m.id !== local.id);
      threadMessages = threadMessages.filter(m => m.id !== local.id);
    };
    if (local) {
      if (thread) {
        threadMessages = mergeMessages(threadMessages, [local]);
        void tick().then(() => scrollToBottom(threadEl));
      } else {
        messages = mergeMessages(messages, [local]);
        stickToBottom = true;
        void tick().then(() => scrollToBottom(messagesEl));
      }
    }
    try {
      const res = await postChannelMessage(id, { content, mentions, thread_root_id: thread, file_ids: fileIds });
      dropLocal();
      if (!stillOn(id)) return true;
      if (thread) {
        // Only into the thread it was sent to; another may be open by now.
        if (threadRoot?.id === thread) {
          threadMessages = mergeMessages(threadMessages, [res.message, ...res.runs]);
          await tick();
          scrollToBottom(threadEl);
        }
      } else {
        messages = mergeMessages(messages, [res.message, ...res.runs.filter(r => !r.thread_root_id)]);
        // The decision of who answers lands a moment later; show it when it does.
        stickToBottom = true;
        await tick();
        scrollToBottom(messagesEl);
      }
      if (!stillOn(id)) return true;
      if (current && !current.is_member) current = { ...current, is_member: true };
      // A mention in the timeline is answered in a thread under it: open it
      // so the person sees the agent working.
      if (!thread && res.runs.some(r => r.thread_root_id === res.message.id)) void openThread(res.message);
      // Still deciding who answers: open the thread when an answer starts.
      else if (!thread && res.deciding) awaitAnswer(res.message.id);
      return true;
    } catch (e: any) {
      dropLocal();
      addToast(channelErrorMessage(e, 'Message not sent.'), 'alert');
      return false;
    }
  }

  // Runs /summarize or /retry typed in a composer; thread is the open thread.
  async function command(cmd: ParsedChannelCommand, thread?: string): Promise<boolean> {
    if (!current) return false;
    const id = current.id;
    try {
      const res = await runChannelCommand(id, { command: cmd.name, thread_root_id: thread, agent_id: cmd.agentId || undefined, focus: cmd.focus || undefined });
      if (!stillOn(id)) return true;
      const shown = cmd.name === 'retry' ? [res.run] : [res.message, res.run];
      if (thread) {
        if (threadRoot?.id === thread) {
          threadMessages = mergeMessages(threadMessages, shown);
          await tick();
          scrollToBottom(threadEl);
        }
      } else {
        messages = mergeMessages(messages, shown.filter(m => !m.thread_root_id));
        stickToBottom = true;
        await tick();
        scrollToBottom(messagesEl);
        // In a channel the answer goes to a thread under the message.
        const root = res.run.thread_root_id ? messages.find(m => m.id === res.run.thread_root_id) || res.message : null;
        if (root && !threadRoot) void openThread(root);
      }
      return true;
    } catch (e: any) {
      addToast(channelErrorMessage(e, cmd.name === 'retry' ? 'Could not retry the answer.' : 'Could not start the summary.'), 'alert');
      return false;
    }
  }

  async function edit(msg: ChannelMessage, content: string, fileIds?: string[]) {
    try {
      const updated = await editChannelMessage(msg.channel_id, msg.id, content, fileIds);
      if (!stillOn(msg.channel_id)) return;
      if (updated.thread_root_id) { if (threadRoot?.id === updated.thread_root_id) threadMessages = mergeMessages(threadMessages, [updated]); }
      else messages = mergeMessages(messages, [updated]);
      if (threadRoot?.id === updated.id) threadRoot = updated;
    } catch (e: any) {
      addToast(channelErrorMessage(e, 'Could not edit the message.'), 'alert');
      throw e;
    }
  }

  async function remove(msg: ChannelMessage) {
    if (!confirm('Delete this message? Replies in its thread stay.')) return;
    try {
      await deleteChannelMessage(msg.channel_id, msg.id);
    } catch (e: any) {
      addToast(channelErrorMessage(e, 'Could not delete the message.'), 'alert');
    }
  }

  // Reactions apply at once and settle with the server's answer.
  async function react(msg: ChannelMessage, emoji: string, on: boolean) {
    const apply = (reactions: ChannelMessage['reactions']) => {
      const patch = (list: ChannelMessage[]) => list.map(m => (m.id === msg.id ? { ...m, reactions } : m));
      messages = patch(messages);
      threadMessages = patch(threadMessages);
      if (threadRoot?.id === msg.id) threadRoot = { ...threadRoot, reactions };
    };
    apply(toggleReaction(msg.reactions || [], emoji, selfId, on));
    try {
      apply(await setChannelReaction(msg.channel_id, msg.id, emoji, on));
    } catch (e: any) {
      // Restore from the server rather than a snapshot, which may predate
      // other people's reactions that arrived meanwhile.
      const fresh = await getChannelMessage(msg.channel_id, msg.id).catch(() => null);
      apply(fresh?.reactions ?? msg.reactions ?? []);
      addToast(channelErrorMessage(e, 'Could not react.'), 'alert');
    }
  }

  // ─── Pins ───

  let showPins = $state(false);
  let pins = $state<ChannelMessage[]>([]);
  let loadingPins = $state(false);

  async function loadPins() {
    if (!current) return;
    const id = current.id;
    loadingPins = true;
    try {
      const list = await listChannelPins(id);
      if (stillOn(id)) pins = list;
    } catch (e: any) {
      if (stillOn(id)) addToast(channelErrorMessage(e, 'Could not load pinned messages.'), 'alert');
    } finally {
      if (stillOn(id)) loadingPins = false;
    }
  }

  async function pin(msg: ChannelMessage, on: boolean) {
    try {
      const updated = await setChannelPin(msg.channel_id, msg.id, on);
      if (!stillOn(msg.channel_id)) return;
      messages = mergeMessages(messages, [updated]);
      if (threadRoot?.id === updated.id) threadRoot = updated;
      if (showPins) void loadPins();
      if (on) addToast('Pinned to the channel.', 'info');
    } catch (e: any) {
      addToast(channelErrorMessage(e, on ? 'Could not pin the message.' : 'Could not unpin the message.'), 'alert');
    }
  }

  async function decide(msg: ChannelMessage, approve: boolean, remember = false) {
    if (!msg.approval) return;
    try {
      await decideChannelApproval(msg.approval.id, approve, remember);
      scheduleInbox();
    } catch (e: any) {
      addToast(channelErrorMessage(e, 'Could not record the decision.'), 'alert');
    }
  }

  async function stop(msg: ChannelMessage) {
    try {
      await stopChannelRun(msg.channel_id, msg.id);
    } catch (e: any) {
      addToast(channelErrorMessage(e, 'Could not stop the answer.'), 'alert');
    }
  }

  let readTimer: ReturnType<typeof setTimeout> | null = null;
  async function markRead() {
    if (!current?.is_member) return;
    const target = channelReadTarget(messages.filter(m => !m.local), threadRoot?.channel_id === current.id ? threadMessages.filter(m => !m.local) : [], current.last_read_message_id, stickToBottom);
    if (!target) return;
    const last = { id: target };
    if (readTimer) clearTimeout(readTimer);
    const id = current.id;
    readTimer = setTimeout(async () => {
      if (!stillOn(id)) return;
      try {
        await markChannelRead(id, last.id);
        if (stillOn(id) && current) current.last_read_message_id = last.id;
        scheduleInbox();
        channels = channels.map(c => c.id === id ? { ...c, unread: 0, last_read_message_id: last.id } : c);
      } catch { /* best effort */ }
    }, 300);
  }

  async function submitCreate() {
    if (creating) return;
    creating = true;
    try {
      const ch = await createChannel({ kind: newKind, name: newName, topic: newTopic, members: newMembers });
      dialog = '';
      newName = ''; newTopic = ''; newMembers = [];
      await loadChannels();
      push(`/channels/${ch.id}`);
    } catch (e: any) {
      addToast(channelErrorMessage(e, 'Could not create the channel.'), 'alert');
    } finally {
      creating = false;
    }
  }

  async function startDM(entry: DirectoryEntry) {
    try {
      const ch = await openDirectMessage([{ kind: entry.kind, id: entry.id }]);
      dialog = '';
      await loadChannels();
      push(`/channels/${ch.id}`);
    } catch (e: any) {
      addToast(channelErrorMessage(e, 'Could not open the conversation.'), 'alert');
    }
  }

  async function openBrowse() {
    dialog = 'browse';
    try {
      browsable = (await listChannels(true)).filter(c => c.kind === 'public');
    } catch (e) {
      // An empty list would read as "no public channels".
      browsable = [];
      dialog = '';
      addToast(channelErrorMessage(e, 'Could not list the channels.'), 'alert');
    }
  }

  async function join(ch: Channel) {
    try {
      await joinChannel(ch.id);
      dialog = '';
      await loadChannels();
      push(`/channels/${ch.id}`);
    } catch (e: any) {
      addToast(channelErrorMessage(e, 'Could not join the channel.'), 'alert');
    }
  }

  async function addMember(entry: DirectoryEntry) {
    if (!current) return;
    try {
      const id = current.id;
      await addChannelMembers(id, [{ kind: entry.kind, id: entry.id }]);
      adoptChannel(await getChannel(id));
    } catch (e: any) {
      addToast(channelErrorMessage(e, 'Could not add the member.'), 'alert');
    }
  }

  async function removeMember(ref: ChannelRef) {
    if (!current) return;
    const self = ref.kind === 'user' && ref.id === selfId;
    if (!confirm(self ? 'Leave this channel?' : `Remove ${nameOf(ref.kind, ref.id)} from this channel?`)) return;
    try {
      const id = current.id;
      await removeChannelMember(id, ref);
      if (self) {
        await loadChannels();
        if (stillOn(id)) push('/channels');
      } else {
        adoptChannel(await getChannel(id));
      }
    } catch (e: any) {
      addToast(channelErrorMessage(e, 'Could not update membership.'), 'alert');
    }
  }

  async function setArchived(archivedValue: boolean) {
    if (!current) return;
    try {
      adoptChannel(await updateChannel(current.id, { archived: archivedValue }));
      await loadChannels();
    } catch (e: any) {
      addToast(channelErrorMessage(e, 'Could not update the channel.'), 'alert');
    }
  }

  async function saveTopic() {
    if (!current) return;
    try {
      const id = current.id;
      adoptChannel(await updateChannel(id, { topic: topicDraft }));
      if (stillOn(id)) editingTopic = false;
    } catch (e: any) {
      addToast(channelErrorMessage(e, 'Could not save the topic.'), 'alert');
    }
  }

  async function toggleAutoReply(agentId: string, on: boolean) {
    if (!current) return;
    try {
      const id = current.id;
      await setChannelAgentAutoReply(id, agentId, on);
      adoptChannel(await getChannel(id));
    } catch (e: any) {
      addToast(channelErrorMessage(e, 'Could not change the setting.'), 'alert');
    }
  }

  async function openSettings() {
    dialog = 'settings';
    try {
      settings = await getChannelSettings();
      judgeDraft = settings.judge_provider;
      routerDraft = settings.router_enabled;
    } catch (e) {
      settings = null;
      dialog = '';
      addToast(channelErrorMessage(e, 'Could not load the answer settings.'), 'alert');
      return;
    }
    try {
      // Decision providers first: they answer in one fast call; any other
      // provider answers through its chat model.
      const providers = (await getInfo()).providers || [];
      judgeOptions = judgeChoices(providers);
    } catch (e) {
      // Without the list the form would claim no provider is configured.
      judgeOptions = [];
      addToast(channelErrorMessage(e, 'Could not list the providers; the judge list is incomplete.'), 'alert');
    }
  }

  async function submitSettings() {
    savingSettings = true;
    try {
      settings = await saveChannelSettings({ judge_provider: judgeDraft, router_enabled: routerDraft });
      dialog = '';
      addToast('Channel settings saved.', 'info');
    } catch (e: any) {
      addToast(channelErrorMessage(e, 'Could not save the settings.'), 'alert');
    } finally {
      savingSettings = false;
    }
  }

  let inboxTimer: ReturnType<typeof setTimeout> | null = null;
  async function loadInbox() {
    inboxLoading = inbox.length === 0;
    try {
      const res = await getChannelInbox();
      inbox = res.items;
      inboxAttention = res.attention;
      setChannelInboxAttention(res.attention);
    } catch {
      /* the inbox is a convenience; channels keep working without it, and
         it is polled, so a toast here would repeat every minute */
    } finally {
      inboxLoading = false;
    }
  }
  function scheduleInbox() {
    if (inboxTimer) return;
    inboxTimer = setTimeout(() => { inboxTimer = null; void loadInbox(); }, 600);
  }
  function openInboxItem(it: ChannelInboxItem) {
    showInbox = false;
    const root = it.message.thread_root_id;
    push(channelRoute(it.channel.id, { thread: root }));
  }
  async function runSearch() {
    const q = search.trim();
    if (!q) { searchHits = null; return; }
    searching = true;
    showInbox = false;
    searchedFor = q;
    try {
      searchHits = await searchChannelMessages({ q, channel: searchHere && current ? current.id : undefined, limit: 50 });
    } catch (e: any) {
      addToast(channelErrorMessage(e, 'Search failed.'), 'alert');
    } finally {
      searching = false;
    }
  }
  function openSearchHit(hit: ChannelSearchHit) {
    const root = hit.message.thread_root_id;
    push(channelRoute(hit.channel.id, { thread: root, message: hit.message.id }));
    showListMobile = false;
  }

  let highlightId = $state('');
  // Brings a message into view, loading older pages when it is not loaded
  // yet (bounded, so a deleted message cannot page through everything).
  let highlightTimer: ReturnType<typeof setTimeout> | null = null;
  async function revealMessage(id: string, inThread: boolean) {
    const channel = current?.id || '';
    highlightId = id;
    if (!inThread) {
      for (let i = 0; i < 20 && stillOn(channel) && !messages.some(m => m.id === id) && hasOlder; i++) await loadOlder();
    }
    if (!stillOn(channel)) return;
    await tick();
    document.getElementById(`channel-msg-${id}`)?.scrollIntoView({ block: 'center' });
    if (!inThread) { stickToBottom = false; atBottom = isNearBottom(messagesEl); }
    if (highlightTimer) clearTimeout(highlightTimer);
    highlightTimer = setTimeout(() => { if (highlightId === id) highlightId = ''; }, 4000);
  }

  // ─── Scrolling ───

  function isNearBottom(el: HTMLElement | null) {
    if (!el) return true;
    return el.scrollHeight - el.scrollTop - el.clientHeight < 120;
  }
  function scrollToBottom(el: HTMLElement | null) {
    if (el) el.scrollTop = el.scrollHeight;
    if (el && el === messagesEl) { atBottom = true; newBelow = 0; }
  }
  function onScroll() {
    stickToBottom = isNearBottom(messagesEl);
    atBottom = stickToBottom;
    if (atBottom) newBelow = 0;
    if (messagesEl && messagesEl.scrollTop < 80 && hasOlder) void loadOlder();
    if (stickToBottom) void markRead();
  }

  // ─── Lifecycle ───

  // Opening a channel waits for the directory, which says who "self" is:
  // drafts, the unread divider and own-message checks all depend on it.
  let resolveDirectory: () => void = () => {};
  const directoryReady = new Promise<void>(resolve => { resolveDirectory = resolve; });

  onMount(async () => {
    socket.start();
    await loadDirectory().finally(resolveDirectory);
    await loadChannels();
    loading = false;
    void loadInbox();
  });

  onDestroy(() => {
    socket.stop();
    clearInterval(presenceTick);
    if (typingTimer) clearTimeout(typingTimer);
    if (refreshTimer) clearTimeout(refreshTimer);
    if (inboxTimer) clearTimeout(inboxTimer);
    if (readTimer) clearTimeout(readTimer);
    if (highlightTimer) clearTimeout(highlightTimer);
    for (const t of awaitTimers) clearTimeout(t);
  });

  // `?thread=` (from the inbox or a notification) opens that thread once
  // the channel has loaded.
  const routeQuery = $derived(new URLSearchParams(router.querystring || ''));
  const routeThread = $derived(routeQuery.get('thread') || '');
  const routeMessage = $derived(routeQuery.get('message') || '');
  $effect(() => {
    const id = params.id || '';
    const thread = routeThread;
    const message = routeMessage;
    untrack(() => {
      void (async () => {
        await directoryReady;
        if ((params.id || '') !== id) return;
        if (current?.id !== id) await openChannel(id);
        if (thread && current?.id === id && threadRoot?.id !== thread) {
          await openThread(messages.find(m => m.id === thread) || ({ id: thread, channel_id: id } as ChannelMessage));
        }
        if (message && current?.id === id) await revealMessage(message, !!thread && message !== thread);
      })();
    });
  });

  function visibilityChange() {
    if (document.visibilityState === 'visible' && stickToBottom) void markRead();
  }

  // Personal agents may only join the owner's DMs, so they are offered only there.
  const pickerEntries = $derived.by(() => {
    const q = pickerSearch.trim().toLowerCase();
    const existing = new Set((current?.members || []).map(m => m.kind + ':' + m.id));
    return directory
      .filter(e => !(e.kind === 'user' && e.id === selfId))
      .filter(e => dialog !== 'add' || !existing.has(e.kind + ':' + e.id))
      .filter(e => dialog === 'dm' || !(e.kind === 'agent' && e.personal))
      .filter(e => !q || e.name.toLowerCase().includes(q));
  });
</script>

<svelte:document onvisibilitychange={visibilityChange} />

{#snippet channelRow(ch: Channel)}
  {@const active = current?.id === ch.id}
  <a
    href={`#/channels/${ch.id}`}
    aria-current={active ? 'page' : undefined}
    class={['flex min-h-8 items-center gap-2 px-3 py-1 text-sm focus-visible:outline-2 focus-visible:outline-accent',
      active ? 'bg-dark-elevated text-dark-text' : ch.unread ? 'font-semibold text-dark-text hover:bg-dark-surface' : 'text-dark-text-secondary hover:bg-dark-surface hover:text-dark-text']}
  >
    {#if ch.kind === 'dm'}
      {@const others = (ch.members || []).filter(m => !(m.kind === 'user' && m.id === selfId))}
      {#if others.length === 1 && others[0].kind === 'agent'}<Bot size={14} class={active ? 'text-oc-peach' : 'text-oc-violet'} />{:else}<MessageSquare size={14} class={active ? 'text-oc-peach' : ''} />{/if}
    {:else if ch.kind === 'private'}<Lock size={14} class={active ? 'text-oc-peach' : ''} />{:else}<Hash size={14} class={active ? 'text-oc-peach' : ''} />{/if}
    <span class="min-w-0 flex-1 truncate">{channelTitle(ch, selfId)}</span>
    {#if ch.unread > 0 && !active}<span class="min-w-5 bg-accent px-1 text-center text-[10px] font-semibold text-dark-base" aria-label={`${ch.unread} unread`}>{ch.unread > 99 ? '99+' : ch.unread}</span>{/if}
  </a>
{/snippet}

{#snippet pickerList(onpick: (e: DirectoryEntry) => void, selected?: ChannelRef[])}
  <label class="mb-2 flex h-8 items-center gap-2 border border-dark-border px-2 text-dark-text-secondary focus-within:border-accent">
    <Search size={13} /><input bind:value={pickerSearch} placeholder="Find people and agents…" aria-label="Find people and agents" class="w-full bg-transparent text-sm text-dark-text outline-none" />
  </label>
  <ul class="max-h-72 overflow-y-auto border border-dark-border">
    {#each pickerEntries as e (e.kind + e.id)}
      {@const isSelected = selected?.some(s => s.kind === e.kind && s.id === e.id)}
      <li>
        <button type="button" onclick={() => onpick(e)} class={['flex w-full items-center gap-2 px-3 py-2 text-left text-sm hover:bg-dark-surface', isSelected ? 'bg-dark-elevated' : '']}>
          {#if e.kind === 'agent'}<Bot size={14} class="shrink-0 text-oc-violet" />{:else}<Users size={14} class="shrink-0 text-dark-text-muted" />{/if}
          <span class="min-w-0 flex-1">
            <span class="block truncate text-dark-text">{e.name}{e.personal ? ' (personal)' : ''}</span>
            {#if e.description}<span class="block truncate text-xs text-dark-text-muted">{e.description}</span>{/if}
          </span>
          {#if isSelected}<span class="text-xs text-oc-green">Added</span>{/if}
        </button>
      </li>
    {:else}
      <li class="px-3 py-4 text-center text-xs text-dark-text-muted">Nobody to add.</li>
    {/each}
  </ul>
{/snippet}

<div class="flex h-full min-h-0 bg-dark-base">
  <!-- Channel list -->
  <aside
    id="channels-sidebar"
    class={[showListMobile ? 'flex' : 'hidden', showList ? 'sm:flex' : 'sm:hidden', 'w-full shrink-0 flex-col border-r border-dark-border sm:w-64 lg:w-72']}
    aria-label="Channels"
  >
    <div class="flex h-11 shrink-0 items-center justify-between border-b border-dark-border px-3">
      <h2 class="flex items-center gap-2 text-sm font-medium text-dark-text">
        Channels
        <span class={['size-1.5', connected ? 'bg-oc-green' : 'bg-dark-text-faint']} title={connected ? 'Live' : 'Reconnecting…'} aria-label={connected ? 'Live updates connected' : 'Live updates reconnecting'}></span>
      </h2>
      <div class="flex items-center">
        <button onclick={() => { showInbox = !showInbox; if (showInbox) void loadInbox(); }} aria-pressed={showInbox} title="Inbox" aria-label={inboxAttention ? `Inbox, ${inboxAttention} need attention` : 'Inbox'} class="relative flex size-8 items-center justify-center text-dark-text-secondary hover:bg-dark-elevated hover:text-dark-text">
          <Inbox size={15} />
          {#if inboxAttention > 0}<span class="absolute right-0.5 top-0.5 min-w-3.5 bg-oc-peach px-0.5 text-center text-[9px] font-semibold leading-3.5 text-dark-base">{inboxAttention > 9 ? '9+' : inboxAttention}</span>{/if}
        </button>
        <button onclick={() => { dialog = 'notifications'; }} title="Notifications" aria-label="Notifications" class="flex size-8 items-center justify-center text-dark-text-secondary hover:bg-dark-elevated hover:text-dark-text"><Bell size={15} /></button>
        <button onclick={openSettings} title="How agents answer" aria-label="Channel settings" class="flex size-8 items-center justify-center text-dark-text-secondary hover:bg-dark-elevated hover:text-dark-text"><Settings2 size={15} /></button>
        <button onclick={() => { dialog = 'create'; pickerSearch = ''; }} title="New channel" aria-label="New channel" class="flex size-8 items-center justify-center text-dark-text-secondary hover:bg-dark-elevated hover:text-dark-text"><Plus size={15} /></button>
      </div>
    </div>
    <label class="m-2 flex h-8 shrink-0 items-center gap-2 border border-dark-border px-2 text-dark-text-secondary focus-within:border-accent">
      <Search size={13} />
      <input bind:value={search} placeholder="Find a conversation or search…" aria-label="Find a conversation; Enter searches messages" onkeydown={(e) => { if (e.key === 'Enter') { e.preventDefault(); void runSearch(); } if (e.key === 'Escape') { search = ''; searchHits = null; } }} oninput={() => { if (!search.trim()) searchHits = null; }} class="w-full min-w-0 bg-transparent text-base text-dark-text outline-none sm:text-xs" />
      {#if searching}<Loader2 size={12} class="shrink-0 animate-spin" />{/if}
    </label>
    {#if search.trim() && searchHits === null}
      <button onclick={runSearch} class="mx-2 -mt-1 mb-1 flex items-center gap-2 px-1 py-1 text-left text-xs text-dark-text-muted hover:text-dark-text"><Search size={12} /> Search messages for “{search.trim()}” <span class="ml-auto text-[10px]">Enter</span></button>
    {/if}
    {#if searchHits !== null}
      <ChannelSearchResults
        hits={searchHits}
        query={searchedFor}
        scopeLabel={current ? (current.kind === 'dm' ? 'this conversation' : '#' + current.name) : ''}
        onlyHere={searchHere}
        {nameOf}
        onopen={openSearchHit}
        onclear={() => { searchHits = null; search = ''; }}
        onscope={(on) => { searchHere = on; void runSearch(); }}
      />
    {:else if showInbox}
      <ChannelInbox items={inbox} loading={inboxLoading} {nameOf} onopen={openInboxItem} onclose={() => { showInbox = false; }} />
    {:else}
    <nav class="flex-1 overflow-y-auto pb-3">
      {#if loading}
        <div class="flex justify-center py-6"><Loader2 size={14} class="animate-spin text-dark-text-muted" /></div>
      {:else if loadError}
        <div class="px-3 py-4 text-xs text-oc-red" role="alert">{loadError} <button class="underline" onclick={loadChannels}>Retry</button></div>
      {:else}
        <div class="mt-1 flex items-center justify-between px-3 py-1 text-[11px] text-dark-text-muted">
          <span>Channels</span>
          <button onclick={openBrowse} class="hover:text-dark-text">Browse</button>
        </div>
        {#each rooms as ch (ch.id)}{@render channelRow(ch)}{/each}
        {#if !rooms.length}<p class="px-3 py-1 text-xs text-dark-text-muted">{search ? 'No match.' : 'No channels yet.'}</p>{/if}

        <div class="mt-3 flex items-center justify-between px-3 py-1 text-[11px] text-dark-text-muted">
          <span>Direct messages</span>
          <button onclick={() => { dialog = 'dm'; pickerSearch = ''; }} class="hover:text-dark-text" aria-label="New direct message" title="New direct message"><Plus size={12} /></button>
        </div>
        {#each directs as ch (ch.id)}{@render channelRow(ch)}{/each}
        {#if !directs.length}<p class="px-3 py-1 text-xs text-dark-text-muted">{search ? 'No match.' : 'Message a teammate or an agent.'}</p>{/if}

        {#if archived.length}
          <div class="mt-3 px-3 py-1 text-[11px] text-dark-text-muted">Archived</div>
          {#each archived as ch (ch.id)}{@render channelRow(ch)}{/each}
        {/if}
      {/if}
    </nav>
    {/if}
  </aside>

  <!-- Conversation -->
  <section class={[showListMobile ? 'hidden' : 'flex', 'min-w-0 flex-1 flex-col sm:flex']} aria-label="Conversation">
    {#if !current}
      <div class="flex flex-1 items-center justify-center p-6">
        <div class="max-w-md text-sm">
          <h2 class="text-lg font-semibold text-dark-text">Talk with your team and agents</h2>
          <p class="mt-2 text-dark-text-secondary">Channels are shared conversations. Add agents as members and mention them with <code>@name</code>: the agent answers in the thread, with the access and budget of whoever asked.</p>
          <div class="mt-4 flex flex-wrap gap-2">
            <button onclick={() => { dialog = 'create'; pickerSearch = ''; }} class="inline-flex items-center gap-1.5 border border-accent bg-accent px-3 py-1.5 text-dark-base"><Plus size={14} /> New channel</button>
            <button onclick={() => { dialog = 'dm'; pickerSearch = ''; }} class="inline-flex items-center gap-1.5 border border-dark-border px-3 py-1.5 text-dark-text hover:bg-dark-elevated"><MessageSquare size={14} /> Direct message</button>
            <button onclick={openBrowse} class="inline-flex items-center gap-1.5 border border-dark-border px-3 py-1.5 text-dark-text hover:bg-dark-elevated"><Hash size={14} /> Browse channels</button>
          </div>
        </div>
      </div>
    {:else}
      <header class="flex h-11 shrink-0 items-center gap-2 border-b border-dark-border px-2">
        <button onclick={() => { showListMobile = true; }} class="flex size-9 items-center justify-center text-dark-text-secondary hover:bg-dark-elevated sm:hidden" aria-label="All conversations"><ArrowLeft size={16} /></button>
        <button onclick={() => { showList = !showList; }} class="hidden size-9 items-center justify-center text-dark-text-secondary hover:bg-dark-elevated sm:flex" aria-label={showList ? 'Hide channel list' : 'Show channel list'} aria-controls="channels-sidebar" aria-expanded={showList}><PanelLeft size={16} /></button>
        <h1 class="flex min-w-0 items-center gap-1.5 text-sm font-medium text-dark-text">
          {#if current.kind === 'private'}<Lock size={14} />{:else if current.kind === 'public'}<Hash size={14} />{/if}
          <span class="truncate">{channelTitle(current, selfId)}</span>
          {#if current.archived_at}<span class="border border-dark-border px-1 text-[10px] text-dark-text-muted">archived</span>{/if}
        </h1>
        {#if current.kind !== 'dm'}
          {#if editingTopic}
            <form class="flex min-w-0 flex-1 items-center gap-1" onsubmit={(e) => { e.preventDefault(); void saveTopic(); }}>
              <input bind:value={topicDraft} maxlength="1024" aria-label="Channel topic" placeholder="What is this channel about?" class="h-8 min-w-0 flex-1 border border-dark-border bg-dark-surface px-2 text-xs text-dark-text" onkeydown={(e) => { if (e.key === 'Escape') editingTopic = false; }} />
              <button type="submit" class="h-8 border border-accent bg-accent px-2 text-xs text-dark-base">Save</button>
            </form>
          {:else}
            <button onclick={() => { topicDraft = current?.topic || ''; editingTopic = true; }} disabled={!current.is_member || !!current.archived_at} class="hidden min-w-0 flex-1 items-center gap-1 truncate text-left text-xs text-dark-text-muted hover:text-dark-text disabled:hover:text-dark-text-muted md:flex" title="Edit topic">
              <span class="truncate">{current.topic || (current.is_member ? 'Add a topic' : '')}</span>{#if current.is_member && !current.archived_at}<Pencil size={11} class="shrink-0 opacity-60" />{/if}
            </button>
          {/if}
        {:else}<div class="flex-1"></div>{/if}
        <button onclick={() => { showNotes = !showNotes; showMembers = false; showPins = false; showSpaces = false; threadRoot = null; }} aria-pressed={showNotes} class={['ml-auto inline-flex h-9 items-center gap-1.5 px-2 text-xs hover:bg-dark-elevated hover:text-dark-text', showNotes ? 'text-dark-text' : 'text-dark-text-secondary']} title="Channel notes: standing context every agent here reads">
          <NotebookPen size={14} /><span class="hidden lg:inline">Notes</span>
        </button>
        <button onclick={() => { showPins = !showPins; showNotes = false; showMembers = false; showSpaces = false; threadRoot = null; if (showPins) void loadPins(); }} aria-pressed={showPins} class={['inline-flex h-9 items-center gap-1.5 px-2 text-xs hover:bg-dark-elevated hover:text-dark-text', showPins ? 'text-dark-text' : 'text-dark-text-secondary']} title="Pinned messages">
          <Pin size={14} /><span class="hidden lg:inline">Pinned</span>
        </button>
        {#if current.is_member && isFeatureEnabled(FEATURE_DEVELOPER_SPACES)}
          <button onclick={() => { showSpaces = !showSpaces; showNotes = false; showPins = false; showMembers = false; threadRoot = null; }} aria-pressed={showSpaces} class={['inline-flex h-9 items-center gap-1.5 px-2 text-xs hover:bg-dark-elevated hover:text-dark-text', showSpaces ? 'text-dark-text' : 'text-dark-text-secondary']} title="My Developer Spaces for agents in this channel">
            <TerminalSquare size={14} /><span class="hidden lg:inline">Spaces & MCP</span>
          </button>
        {/if}
        <button onclick={() => { showMembers = !showMembers; showNotes = false; showPins = false; showSpaces = false; threadRoot = null; }} aria-pressed={showMembers} class="inline-flex h-9 items-center gap-1.5 px-2 text-xs text-dark-text-secondary hover:bg-dark-elevated hover:text-dark-text" title="Members">
          <Users size={14} /> {current.members?.length ?? current.member_count}
        </button>
      </header>

      <div class="flex min-h-0 flex-1">
        <div class="flex min-w-0 flex-1 flex-col">
          <div bind:this={messagesEl} onscroll={onScroll} class="min-h-0 flex-1 overflow-y-auto overscroll-contain py-2">
            {#if loadingMessages}
              <div class="flex justify-center py-8"><Loader2 size={16} class="animate-spin text-dark-text-muted" /></div>
            {:else}
              {#if loadingOlder}<div class="flex justify-center py-2"><Loader2 size={12} class="animate-spin text-dark-text-muted" /></div>{/if}
              {#if !hasOlder}
                <div class="px-4 pb-4 pt-6">
                  <h2 class="text-base font-semibold text-dark-text">{current.kind === 'dm' ? channelTitle(current, selfId) : '#' + current.name}</h2>
                  <p class="text-xs text-dark-text-secondary">
                    {#if current.kind === 'dm'}This is the start of your conversation.{:else}This is the start of the channel.{current.topic ? ' ' + current.topic : ''}{/if}
                  </p>
                </div>
              {/if}
              <ChannelMessageList
                {messages} {selfId} {nameOf} {avatarSeedOf} {progress} {streamed} {canManage} {newFromId}
                onreply={openThread} onedit={edit} ondelete={remove} onstop={stop} ondecide={decide} onreact={react} onpin={current.is_member && !current.archived_at ? pin : undefined} routingPending={awaitingAnswer} {highlightId}
              />
            {/if}
          </div>
          {#if !atBottom && !loadingMessages}
            <div class="relative">
              <button
                onclick={() => { scrollToBottom(messagesEl); stickToBottom = true; void markRead(); }}
                class="absolute bottom-2 left-1/2 z-10 inline-flex -translate-x-1/2 items-center gap-1.5 border border-dark-border bg-dark-surface px-3 py-1 text-xs text-dark-text hover:bg-dark-elevated"
              >
                <ArrowDown size={12} />{newBelow ? `${newBelow} new ${newBelow === 1 ? 'message' : 'messages'}` : 'Jump to latest'}
              </button>
            </div>
          {/if}
          {#if current.archived_at}
            <div class="border-t border-dark-border px-4 py-3 text-xs text-dark-text-muted">This channel is archived and read-only.
              {#if canManage}<button class="ml-2 underline" onclick={() => setArchived(false)}>Unarchive</button>{/if}
            </div>
          {:else}
            <!-- One composer per channel: a draft and its uploads never follow you elsewhere. -->
            {#key current.id}
              <ChannelComposer
                members={mentionMembers}
                placeholder={current.kind === 'dm' ? `Message ${channelTitle(current, selfId)}` : `Message #${current.name}`}
                label={`Message ${channelTitle(current, selfId)}`}
                channelId={current.id}
                disabled={loadingMessages}
                draft={selfId ? draftKey(selfId, current.id) : ''}
                ontyping={() => socket.typing(current!.id)}
                typing={typingLabel(typingState, typingPlace(current.id), selfId, typingName)}
                onsend={(content, mentions, files) => send(content, mentions, files)}
                oncommand={(cmd) => command(cmd)}
              />
            {/key}
          {/if}
        </div>

        {#if threadRoot}
          <ChannelThreadPanel
            root={threadRoot}
            replies={threadMessages}
            loading={loadingThread}
            channelId={current.id}
            canReply={!current.archived_at && !threadRoot.deleted_at && !!threadRoot.created_at}
            members={mentionMembers}
            {selfId} {nameOf} {avatarSeedOf} {progress} {streamed} {canManage} {highlightId}
            bind:scroller={threadEl}
            onclose={() => { threadRoot = null; }}
            onsend={(content, mentions, files) => send(content, mentions, files, threadRoot?.id)}
            oncommand={(cmd) => command(cmd, threadRoot?.id)}
            ontyping={() => { if (current && threadRoot) socket.typing(current.id, threadRoot.id); }}
            typing={typingLabel(typingState, typingPlace(current.id, threadRoot.id), selfId, typingName)}
            onedit={edit} ondelete={remove} onstop={stop} ondecide={decide} onreact={react}
          />
        {:else if showPins}
          <aside class="flex w-full min-w-0 flex-col border-l border-dark-border md:w-80 max-md:absolute max-md:inset-0 max-md:z-20 max-md:bg-dark-base" aria-label="Pinned messages">
            <ChannelPinsPanel
              {pins} loading={loadingPins} {nameOf} canUnpin={!!current.is_member && !current.archived_at}
              onopen={(m) => { if (current) void revealMessage(m.id, false); }}
              onunpin={(m) => pin(m, false)}
              onclose={() => { showPins = false; }}
            />
          </aside>
        {:else if showSpaces}
          <aside class="flex w-full min-w-0 flex-col border-l border-dark-border md:w-80 max-md:absolute max-md:inset-0 max-md:z-20 max-md:bg-dark-base" aria-label="My Developer Spaces">
            {#key current.id}<ChannelDeveloperSpacesPanel channel={current} onclose={() => { showSpaces = false; }} />{/key}
          </aside>
        {:else if showNotes}
          <aside style:--thread-w={`${readThreadWidth()}px`} class="flex w-full min-w-0 shrink-0 flex-col border-l border-dark-border md:w-(--thread-w) max-md:absolute max-md:inset-0 max-md:z-20 max-md:bg-dark-base" aria-label="Channel notes">
            {#key current.id}<ChannelNotesPanel channel={current} refresh={notesRefresh} onclose={() => { showNotes = false; }} />{/key}
          </aside>
        {:else if showMembers}
          <aside class="flex w-full min-w-0 flex-col border-l border-dark-border md:w-72 max-md:absolute max-md:inset-0 max-md:z-20 max-md:bg-dark-base" aria-label="Members">
            <header class="flex h-11 shrink-0 items-center justify-between border-b border-dark-border px-3">
              <h2 class="text-sm font-medium text-dark-text">Members</h2>
              <button onclick={() => { showMembers = false; }} aria-label="Close members" class="flex size-8 items-center justify-center text-dark-text-secondary hover:bg-dark-elevated"><X size={15} /></button>
            </header>
            <div class="min-h-0 flex-1 overflow-y-auto p-2">
              {#if current.kind !== 'dm' && current.is_member && !current.archived_at}
                <button onclick={() => { dialog = 'add'; pickerSearch = ''; }} class="mb-2 flex w-full items-center gap-2 px-2 py-1.5 text-sm text-accent hover:bg-dark-surface"><UserPlus size={14} /> Add people or agents</button>
              {/if}
              <ul>
                {#each current.members || [] as m (m.kind + m.id)}
                  <li class="group flex items-center gap-2 px-2 py-1.5 text-sm hover:bg-dark-surface">
                    {#if m.kind === 'agent'}<Bot size={14} class="text-oc-violet" />{:else}
                      {@const on = isOnline(m.id)}
                      <span class="relative inline-flex"><Users size={14} class="text-dark-text-muted" /><span class={['absolute -bottom-0.5 -right-0.5 size-1.5 border border-dark-base', on ? 'bg-oc-green' : 'bg-dark-text-faint']} title={on ? 'Online' : 'Away'}></span></span>
                      <span class="sr-only">{on ? 'online' : 'away'}</span>
                    {/if}
                    <span class="min-w-0 flex-1 truncate text-dark-text">{m.name || nameOf(m.kind, m.id)}{m.kind === 'user' && m.id === selfId ? ' (you)' : ''}</span>
                    {#if m.role === 'owner'}<span class="text-[10px] text-dark-text-muted">owner</span>{/if}
                    {#if m.kind === 'agent' && current.kind !== 'dm'}
                      <label class="flex items-center gap-1 text-[10px] text-dark-text-muted" title="Answer messages that mention nobody when the router picks it">
                        <input type="checkbox" checked={m.auto_reply} disabled={!canManage || !!current.archived_at} onchange={(e) => toggleAutoReply(m.id, e.currentTarget.checked)} class="size-3" />
                        auto
                      </label>
                    {/if}
                    {#if current.kind !== 'dm' && canManage && !(m.kind === 'user' && m.id === selfId)}
                      <button onclick={() => removeMember({ kind: m.kind, id: m.id })} aria-label={`Remove ${m.name}`} class="flex size-6 items-center justify-center text-dark-text-muted opacity-0 hover:text-oc-red group-hover:opacity-100 focus-visible:opacity-100 pointer-coarse:opacity-100"><X size={12} /></button>
                    {/if}
                  </li>
                {/each}
              </ul>
              {#if current.is_member}
                <div class="mt-4 space-y-1 border-t border-dark-border pt-3 text-xs">
                  {#if current.kind !== 'dm' && canManage}
                    <button onclick={() => setArchived(!current?.archived_at)} class="flex w-full items-center gap-2 px-2 py-1.5 text-dark-text-secondary hover:bg-dark-surface hover:text-dark-text">
                      {#if current.archived_at}<ArchiveRestore size={13} /> Unarchive channel{:else}<Archive size={13} /> Archive channel{/if}
                    </button>
                  {/if}
                  <button onclick={() => removeMember({ kind: 'user', id: selfId })} class="flex w-full items-center gap-2 px-2 py-1.5 text-dark-text-secondary hover:bg-dark-surface hover:text-oc-red"><LogOut size={13} /> Leave {current.kind === 'dm' ? 'conversation' : 'channel'}</button>
                </div>
              {/if}
            </div>
          </aside>
        {/if}
      </div>
    {/if}
  </section>
</div>

{#if dialog}
  <div class="fixed inset-0 z-50 flex items-start justify-center bg-black/60 p-4 pt-[10vh]" role="presentation" onclick={(e) => { if (e.target === e.currentTarget) dialog = ''; }} onkeydown={(e) => { if (e.key === 'Escape') dialog = ''; }}>
    <div role="dialog" aria-modal="true" aria-labelledby="channel-dialog-title" tabindex="-1" class="w-full max-w-lg border border-dark-border bg-dark-surface">
      <header class="flex items-center justify-between border-b border-dark-border px-4 py-3">
        <h2 id="channel-dialog-title" class="text-sm font-medium text-dark-text">
          {dialog === 'create' ? 'New channel' : dialog === 'dm' ? 'New direct message' : dialog === 'browse' ? 'Browse channels' : dialog === 'settings' ? 'How agents answer' : dialog === 'notifications' ? 'Notifications' : 'Add members'}
        </h2>
        <button onclick={() => { dialog = ''; }} aria-label="Close" class="flex size-7 items-center justify-center text-dark-text-secondary hover:bg-dark-elevated"><X size={14} /></button>
      </header>
      <div class="p-4 text-sm">
        {#if dialog === 'create'}
          <form class="space-y-3" onsubmit={(e) => { e.preventDefault(); void submitCreate(); }}>
            <label class="block space-y-1"><span class="text-xs text-dark-text-secondary">Name</span>
              <div class="flex h-9 items-center gap-1 border border-dark-border bg-dark-base px-2 focus-within:border-accent">
                {#if newKind === 'private'}<Lock size={13} class="text-dark-text-muted" />{:else}<Hash size={13} class="text-dark-text-muted" />{/if}
                <!-- svelte-ignore a11y_autofocus -->
                <input bind:value={newName} required autofocus maxlength="80" placeholder="release-planning" class="w-full bg-transparent text-sm text-dark-text outline-none" />
              </div>
              <span class="text-[11px] text-dark-text-muted">Lowercase letters, digits, '.', '_' and '-'. Spaces become dashes.</span>
            </label>
            <label class="block space-y-1"><span class="text-xs text-dark-text-secondary">Topic (optional)</span>
              <input bind:value={newTopic} maxlength="1024" class="h-9 w-full border border-dark-border bg-dark-base px-2 text-sm text-dark-text focus-visible:outline-2 focus-visible:outline-accent" />
            </label>
            <fieldset class="space-y-1">
              <legend class="text-xs text-dark-text-secondary">Visibility</legend>
              <label class="flex items-start gap-2"><input type="radio" bind:group={newKind} value="public" class="mt-1" /><span><span class="text-dark-text">Public</span><span class="block text-xs text-dark-text-muted">Anyone in the workspace can find and join it.</span></span></label>
              <label class="flex items-start gap-2"><input type="radio" bind:group={newKind} value="private" class="mt-1" /><span><span class="text-dark-text">Private</span><span class="block text-xs text-dark-text-muted">Only members can see it, including its messages.</span></span></label>
            </fieldset>
            <div class="space-y-1">
              <span class="text-xs text-dark-text-secondary">Members (optional)</span>
              {@render pickerList((e) => {
                const i = newMembers.findIndex(m => m.kind === e.kind && m.id === e.id);
                newMembers = i >= 0 ? newMembers.filter((_, j) => j !== i) : [...newMembers, { kind: e.kind, id: e.id }];
              }, newMembers)}
              <span class="text-[11px] text-dark-text-muted">Personal agents can only join your direct messages.</span>
            </div>
            <div class="flex justify-end gap-2 pt-1">
              <button type="button" onclick={() => { dialog = ''; }} class="border border-dark-border px-3 py-1.5 text-dark-text">Cancel</button>
              <button type="submit" disabled={creating || !newName.trim()} class="border border-accent bg-accent px-3 py-1.5 text-dark-base disabled:opacity-40">{creating ? 'Creating…' : 'Create channel'}</button>
            </div>
          </form>
        {:else if dialog === 'dm'}
          <p class="mb-3 text-xs text-dark-text-secondary">Start a conversation with a teammate or an agent. In a direct message with an agent, the agent answers every message.</p>
          {@render pickerList(startDM)}
        {:else if dialog === 'add'}
          {@render pickerList(addMember)}
        {:else if dialog === 'notifications'}
          <ChannelNotifications onclose={() => { dialog = ''; }} />
        {:else if dialog === 'settings'}
          <form class="space-y-4" onsubmit={(e) => { e.preventDefault(); void submitSettings(); }}>
            <div class="space-y-1 text-xs text-dark-text-secondary">
              <p><span class="text-dark-text">Mentioned agents</span> always answer. When a message mentions several, the judge decides which are asked to act and which are only named.</p>
              <p><span class="text-dark-text">Agents</span> may hand work to each other by mentioning one; after 4 hand-offs without a person, mentions stop waking agents.</p>
              <p><span class="text-dark-text">Messages that mention nobody</span> go to agent members marked <em>auto</em> in the member list, if the judge reads the message as theirs. Without a judge, only a reply in a thread an agent answered, or a person alone with one auto agent, gets an answer. Agents picked this way may stay silent.</p>
            </div>
            <label class="block space-y-1"><span class="text-xs text-dark-text-secondary">Judge</span>
              <select bind:value={judgeDraft} disabled={!canConfigure} class="h-9 w-full border border-dark-border bg-dark-base px-2 text-sm text-dark-text">
                <option value="">None — rules only</option>
                {#each judgeOptions as o (o.value)}<option value={o.value}>{o.value} — {o.label}</option>{/each}
                {#if judgeDraft && !judgeOptions.some(o => o.value === judgeDraft)}<option value={judgeDraft}>{judgeDraft}</option>{/if}
              </select>
              <span class="text-[11px] text-dark-text-muted">Fastest with a decision provider: type <code>systemone</code> (Laya or TypeSafe Jev), or an OpenAI provider with an API key (gpt-6-luna). Any other provider or model works too: it answers through a short chat call, so pick a small, fast model. Each judgement is billed like any other call.{judgeOptions.length ? '' : ' No provider is configured yet; add one under Model Providers.'}{#if selectedJudge} <span class="block mt-1 text-dark-text-secondary">{selectedJudge.label}: {selectedJudge.hint}</span>{/if}</span>
            </label>
            <label class="flex items-start gap-2 text-sm">
              <input type="checkbox" bind:checked={routerDraft} disabled={!canConfigure} class="mt-1" />
              <span><span class="text-dark-text">Answer messages that mention nobody</span><span class="block text-xs text-dark-text-muted">Off: agents answer only when mentioned.</span></span>
            </label>
            {#if !canConfigure}<p class="text-xs text-dark-text-muted">Only workspace administrators can change these settings.</p>{/if}
            <div class="flex justify-end gap-2">
              <button type="button" onclick={() => { dialog = ''; }} class="border border-dark-border px-3 py-1.5 text-dark-text">Close</button>
              {#if canConfigure}<button type="submit" disabled={savingSettings} class="border border-accent bg-accent px-3 py-1.5 text-dark-base disabled:opacity-40">{savingSettings ? 'Saving…' : 'Save'}</button>{/if}
            </div>
          </form>
        {:else if dialog === 'browse'}
          <ul class="max-h-96 overflow-y-auto border border-dark-border">
            {#each browsable as ch (ch.id)}
              <li class="flex items-center gap-2 border-b border-dark-border-subtle px-3 py-2 last:border-b-0">
                <Hash size={14} class="shrink-0 text-dark-text-muted" />
                <div class="min-w-0 flex-1">
                  <p class="truncate text-dark-text">{ch.name}</p>
                  <p class="truncate text-xs text-dark-text-muted">{ch.member_count} {ch.member_count === 1 ? 'member' : 'members'}{ch.topic ? ' · ' + ch.topic : ''}</p>
                </div>
                {#if ch.is_member}
                  <a href={`#/channels/${ch.id}`} onclick={() => { dialog = ''; }} class="text-xs text-accent hover:underline">Open</a>
                {:else}
                  <button onclick={() => join(ch)} class="border border-dark-border px-2 py-1 text-xs text-dark-text hover:bg-dark-elevated">Join</button>
                {/if}
              </li>
            {:else}
              <li class="px-3 py-6 text-center text-xs text-dark-text-muted">No public channels yet.</li>
            {/each}
          </ul>
        {/if}
      </div>
    </div>
  </div>
{/if}
