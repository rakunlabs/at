<script lang="ts">
  import { onDestroy, onMount, tick, untrack } from 'svelte';
  import { push, router } from 'svelte-spa-router';
  import { Hash, Lock, Plus, Search, X, Loader2, Users, Archive, ArchiveRestore, LogOut, Bot, UserPlus, MessageSquare, PanelLeft, ArrowLeft, Pencil, Settings2, Inbox, ShieldQuestion, AtSign, Bell, NotebookPen } from 'lucide-svelte';
  import { storeNavbar } from '@/lib/store/store.svelte';
  import { storeAuth } from '@/lib/store/auth.svelte';
  import { addToast } from '@/lib/store/toast.svelte';
  import {
    listChannels, getChannel, createChannel, openDirectMessage, updateChannel, joinChannel,
    addChannelMembers, removeChannelMember, markChannelRead, listChannelMessages, getChannelMessage,
    postChannelMessage, editChannelMessage, deleteChannelMessage, stopChannelRun, channelSocketURL,
    setChannelAgentAutoReply, getChannelSettings, saveChannelSettings, decideChannelApproval, getChannelInbox, setChannelReaction, searchChannelMessages, getChannelDirectory,
    type ChannelDirectoryEntry,
    type ChannelInboxItem, type ChannelSearchHit,
    type Channel, type ChannelMessage, type ChannelRef, type ChannelSettings,
  } from '@/lib/api/channels';
  import { can } from '@/lib/store/workspace.svelte';
  import { setChannelInboxAttention } from '@/lib/store/channel-inbox.svelte';
  import { formatMessageTime } from '@/lib/helper/format';
  import { getInfo } from '@/lib/api/gateway';
  import { isNativeAdmin } from '@/lib/store/auth.svelte';
  import { judgeChoices, type JudgeChoice, ChannelSocket, channelTitle, mergeMessages, toggleReaction, snippetParts, channelRoute, channelPlace, type MentionCandidate, type SocketEvent } from '@/lib/helper/channels';
  import ChannelMessageList from '@/lib/components/channels/ChannelMessageList.svelte';
  import ChannelComposer from '@/lib/components/channels/ChannelComposer.svelte';
  import ChannelNotifications from '@/lib/components/channels/ChannelNotifications.svelte';
  import ChannelNotesPanel from '@/lib/components/channels/ChannelNotesPanel.svelte';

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

  let threadRoot = $state<ChannelMessage | null>(null);
  let threadMessages = $state<ChannelMessage[]>([]);
  let loadingThread = $state(false);
  let threadEl = $state<HTMLDivElement | null>(null);

  // Thread panel width (desktop only), resizable from its left edge.
  const THREAD_WIDTH_KEY = 'at.channels.thread-width';
  const THREAD_WIDTH_DEFAULT = 448;
  const THREAD_WIDTH_MIN = 320;
  let threadPanel = $state<HTMLElement | null>(null);
  let threadWidth = $state(readThreadWidth());
  let resizingThread = $state(false);

  function readThreadWidth(): number {
    const n = Number(localStorage.getItem(THREAD_WIDTH_KEY));
    return Number.isFinite(n) && n >= THREAD_WIDTH_MIN ? n : THREAD_WIDTH_DEFAULT;
  }

  function clampThreadWidth(w: number): number {
    // Keep at least 320px for the channel timeline next to it.
    const room = (threadPanel?.parentElement?.clientWidth ?? window.innerWidth) - 320;
    return Math.round(Math.max(THREAD_WIDTH_MIN, Math.min(w, Math.max(THREAD_WIDTH_MIN, room))));
  }

  function setThreadWidth(w: number) {
    threadWidth = clampThreadWidth(w);
    localStorage.setItem(THREAD_WIDTH_KEY, String(threadWidth));
  }

  function startThreadResize(e: PointerEvent) {
    if (e.button !== 0 || !threadPanel) return;
    e.preventDefault();
    const handle = e.currentTarget as HTMLElement;
    handle.setPointerCapture(e.pointerId);
    const right = threadPanel.getBoundingClientRect().right;
    resizingThread = true;
    const move = (ev: PointerEvent) => setThreadWidth(right - ev.clientX);
    const end = () => {
      resizingThread = false;
      handle.removeEventListener('pointermove', move);
      handle.removeEventListener('pointerup', end);
      handle.removeEventListener('pointercancel', end);
    };
    handle.addEventListener('pointermove', move);
    handle.addEventListener('pointerup', end);
    handle.addEventListener('pointercancel', end);
  }

  function threadResizeKey(e: KeyboardEvent) {
    const step = e.shiftKey ? 64 : 16;
    if (e.key === 'ArrowLeft') setThreadWidth(threadWidth + step);
    else if (e.key === 'ArrowRight') setThreadWidth(threadWidth - step);
    else if (e.key === 'Home') setThreadWidth(THREAD_WIDTH_DEFAULT);
    else return;
    e.preventDefault();
  }

  let progress = $state<Record<string, string>>({});
  let showMembers = $state(false);
  let showNotes = $state(false);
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

  const mentionMembers = $derived<MentionCandidate[]>((current?.members || [])
    .filter(m => !(m.kind === 'user' && m.id === selfId))
    .map(m => ({ kind: m.kind, id: m.id, name: m.name || nameOf(m.kind, m.id) })));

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
      loadError = e?.response?.data?.message || 'Could not load channels.';
    }
  }

  // Async work captures the channel it started in and drops its result when
  // the person has moved on meanwhile.
  const stillOn = (id: string) => current?.id === id;

  async function openChannel(id: string) {
    if (!id) { current = null; messages = []; return; }
    threadRoot = null;
    showMembers = false;
    showNotes = false;
    editingTopic = false;
    loadingMessages = true;
    stickToBottom = true;
    try {
      const [ch, page] = await Promise.all([getChannel(id), listChannelMessages(id, { limit: 50 })]);
      if (params.id !== id) return;
      current = ch;
      messages = page;
      hasOlder = page.length >= 50;
      socket.subscribe([id]);
      showListMobile = false;
      await tick();
      scrollToBottom(messagesEl);
      void markRead();
    } catch (e: any) {
      if (params.id !== id) return;
      current = null;
      messages = [];
      addToast(e?.response?.status === 404 ? 'That channel is not available.' : (e?.response?.data?.message || 'Could not open the channel.'), 'alert');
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
      const last = messages.at(-1)?.id;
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
          if (msg.status === 'passed') {
            messages = messages.filter(m => m.id !== msg.id);
            threadMessages = threadMessages.filter(m => m.id !== msg.id);
            return;
          }
          if (!msg.thread_root_id) {
            const nearBottom = isNearBottom(messagesEl);
            messages = mergeMessages(messages, [msg]);
            if (nearBottom) { await tick(); scrollToBottom(messagesEl); }
            if (document.visibilityState === 'visible') void markRead();
          } else {
            // Reply counters live on the root; refresh it in place.
            const rootIdx = messages.findIndex(m => m.id === msg.thread_root_id);
            if (rootIdx >= 0 && ev.type === 'message.created') {
              const root = await getChannelMessage(chID, msg.thread_root_id).catch(() => null);
              if (root && stillOn(chID)) messages = mergeMessages(messages, [root]);
            }
            if (threadRoot && msg.thread_root_id === threadRoot.id) {
              const nearBottom = isNearBottom(threadEl);
              threadMessages = mergeMessages(threadMessages, [msg]);
              if (nearBottom) { await tick(); scrollToBottom(threadEl); }
            }
          }
          if (threadRoot && msg.id === threadRoot.id) threadRoot = msg;
        }
        if (ev.type === 'message.created' && (!current || chID !== current.id)) scheduleChannelRefresh();
        break;
      }
      case 'run.progress':
        if (ev.message && ev.detail) progress[ev.message] = ev.detail;
        break;
      case 'member.changed':
      case 'channel.updated':
        scheduleChannelRefresh();
        if (current && chID === current.id) notesRefresh++;
        if (current && chID === current.id) {
          const ch = await getChannel(chID).catch(() => null);
          if (ch) current = ch;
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

  async function send(content: string, mentions: ChannelRef[], fileIds: string[], thread?: string): Promise<boolean> {
    if (!current) return false;
    const id = current.id;
    try {
      const res = await postChannelMessage(id, { content, mentions, thread_root_id: thread, file_ids: fileIds });
      if (!stillOn(id)) return true;
      if (thread) {
        threadMessages = mergeMessages(threadMessages, [res.message, ...res.runs]);
        await tick();
        scrollToBottom(threadEl);
      } else {
        messages = mergeMessages(messages, [res.message, ...res.runs.filter(r => !r.thread_root_id)]);
        // The decision of who answers lands a moment later; show it when it does.
        stickToBottom = true;
        await tick();
        scrollToBottom(messagesEl);
      }
      if (!current.is_member) current = { ...current, is_member: true };
      // A mention in the timeline is answered in a thread under it: open it
      // so the person sees the agent working.
      if (!thread && res.runs.some(r => r.thread_root_id === res.message.id)) void openThread(res.message);
      return true;
    } catch (e: any) {
      addToast(e?.response?.data?.message || 'Message not sent.', 'alert');
      return false;
    }
  }

  async function edit(msg: ChannelMessage, content: string) {
    try {
      const updated = await editChannelMessage(msg.channel_id, msg.id, content);
      if (updated.thread_root_id) threadMessages = mergeMessages(threadMessages, [updated]);
      else messages = mergeMessages(messages, [updated]);
      if (threadRoot?.id === updated.id) threadRoot = updated;
    } catch (e: any) {
      addToast(e?.response?.data?.message || 'Could not edit the message.', 'alert');
      throw e;
    }
  }

  async function remove(msg: ChannelMessage) {
    if (!confirm('Delete this message? Replies in its thread stay.')) return;
    try {
      await deleteChannelMessage(msg.channel_id, msg.id);
    } catch (e: any) {
      addToast(e?.response?.data?.message || 'Could not delete the message.', 'alert');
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
      addToast(e?.response?.data?.message || 'Could not react.', 'alert');
    }
  }

  async function decide(msg: ChannelMessage, approve: boolean, remember = false) {
    if (!msg.approval) return;
    try {
      await decideChannelApproval(msg.approval.id, approve, remember);
      scheduleInbox();
    } catch (e: any) {
      addToast(e?.response?.data?.message || 'Could not record the decision.', 'alert');
    }
  }

  async function stop(msg: ChannelMessage) {
    try {
      await stopChannelRun(msg.channel_id, msg.id);
    } catch (e: any) {
      addToast(e?.response?.data?.message || 'Could not stop the answer.', 'alert');
    }
  }

  let readTimer: ReturnType<typeof setTimeout> | null = null;
  async function markRead() {
    if (!current?.is_member) return;
    const last = messages.at(-1);
    if (!last || (current.last_read_message_id && current.last_read_message_id >= last.id)) return;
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
      addToast(e?.response?.data?.message || 'Could not create the channel.', 'alert');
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
      addToast(e?.response?.data?.message || 'Could not open the conversation.', 'alert');
    }
  }

  async function openBrowse() {
    dialog = 'browse';
    try {
      browsable = (await listChannels(true)).filter(c => c.kind === 'public');
    } catch {
      browsable = [];
    }
  }

  async function join(ch: Channel) {
    try {
      await joinChannel(ch.id);
      dialog = '';
      await loadChannels();
      push(`/channels/${ch.id}`);
    } catch (e: any) {
      addToast(e?.response?.data?.message || 'Could not join the channel.', 'alert');
    }
  }

  async function addMember(entry: DirectoryEntry) {
    if (!current) return;
    try {
      await addChannelMembers(current.id, [{ kind: entry.kind, id: entry.id }]);
      current = await getChannel(current.id);
    } catch (e: any) {
      addToast(e?.response?.data?.message || 'Could not add the member.', 'alert');
    }
  }

  async function removeMember(ref: ChannelRef) {
    if (!current) return;
    const self = ref.kind === 'user' && ref.id === selfId;
    if (!confirm(self ? 'Leave this channel?' : `Remove ${nameOf(ref.kind, ref.id)} from this channel?`)) return;
    try {
      await removeChannelMember(current.id, ref);
      if (self) {
        await loadChannels();
        push('/channels');
      } else {
        current = await getChannel(current.id);
      }
    } catch (e: any) {
      addToast(e?.response?.data?.message || 'Could not update membership.', 'alert');
    }
  }

  async function setArchived(archivedValue: boolean) {
    if (!current) return;
    try {
      current = await updateChannel(current.id, { archived: archivedValue });
      await loadChannels();
    } catch (e: any) {
      addToast(e?.response?.data?.message || 'Could not update the channel.', 'alert');
    }
  }

  async function saveTopic() {
    if (!current) return;
    try {
      current = await updateChannel(current.id, { topic: topicDraft });
      editingTopic = false;
    } catch (e: any) {
      addToast(e?.response?.data?.message || 'Could not save the topic.', 'alert');
    }
  }

  async function toggleAutoReply(agentId: string, on: boolean) {
    if (!current) return;
    try {
      await setChannelAgentAutoReply(current.id, agentId, on);
      current = await getChannel(current.id);
    } catch (e: any) {
      addToast(e?.response?.data?.message || 'Could not change the setting.', 'alert');
    }
  }

  async function openSettings() {
    dialog = 'settings';
    try {
      settings = await getChannelSettings();
      judgeDraft = settings.judge_provider;
      routerDraft = settings.router_enabled;
    } catch {
      settings = null;
    }
    try {
      // Decision providers first: they answer in one fast call; any other
      // provider answers through its chat model.
      const providers = (await getInfo()).providers || [];
      judgeOptions = judgeChoices(providers);
    } catch {
      judgeOptions = [];
    }
  }

  async function submitSettings() {
    savingSettings = true;
    try {
      settings = await saveChannelSettings({ judge_provider: judgeDraft, router_enabled: routerDraft });
      dialog = '';
      addToast('Channel settings saved.', 'info');
    } catch (e: any) {
      addToast(e?.response?.data?.message || 'Could not save the settings.', 'alert');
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
      /* the inbox is a convenience; channels keep working without it */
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
      addToast(e?.response?.data?.message || 'Search failed.', 'alert');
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
    if (!inThread) stickToBottom = false;
    if (highlightTimer) clearTimeout(highlightTimer);
    highlightTimer = setTimeout(() => { if (highlightId === id) highlightId = ''; }, 4000);
  }

  const inboxPlace = (it: { channel: { kind: string; name: string } }) => channelPlace(it.channel);

  // ─── Scrolling ───

  function isNearBottom(el: HTMLElement | null) {
    if (!el) return true;
    return el.scrollHeight - el.scrollTop - el.clientHeight < 120;
  }
  function scrollToBottom(el: HTMLElement | null) {
    if (el) el.scrollTop = el.scrollHeight;
  }
  function onScroll() {
    stickToBottom = isNearBottom(messagesEl);
    if (messagesEl && messagesEl.scrollTop < 80 && hasOlder) void loadOlder();
    if (stickToBottom) void markRead();
  }

  // ─── Lifecycle ───

  onMount(async () => {
    socket.start();
    await loadDirectory();
    await loadChannels();
    loading = false;
    void loadInbox();
  });

  onDestroy(() => {
    socket.stop();
    if (refreshTimer) clearTimeout(refreshTimer);
    if (inboxTimer) clearTimeout(inboxTimer);
    if (readTimer) clearTimeout(readTimer);
    if (highlightTimer) clearTimeout(highlightTimer);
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
      <div class="flex-1 overflow-y-auto border-t border-dark-border" aria-label="Search results">
        <div class="flex items-center justify-between gap-2 px-3 py-2 text-[11px] text-dark-text-muted">
          <span class="truncate">{searchHits.length === 50 ? '50+' : searchHits.length} {searchHits.length === 1 ? 'result' : 'results'} for “{searchedFor}”</span>
          <button class="shrink-0 hover:text-dark-text" onclick={() => { searchHits = null; search = ''; }}>Clear</button>
        </div>
        {#if current}
          <label class="flex items-center gap-2 px-3 pb-2 text-[11px] text-dark-text-secondary"><input type="checkbox" bind:checked={searchHere} onchange={runSearch} /> Only in {current.kind === 'dm' ? 'this conversation' : '#' + current.name}</label>
        {/if}
        {#if !searchHits.length}
          <p class="px-3 py-6 text-center text-xs text-dark-text-muted">No messages match. Search looks for whole words and word beginnings.</p>
        {:else}
          <ul>
            {#each searchHits as hit (hit.message.id)}
              <li>
                <button onclick={() => openSearchHit(hit)} class="block w-full px-3 py-2 text-left hover:bg-dark-surface">
                  <span class="flex items-baseline gap-1 text-xs">
                    <span class="truncate font-medium text-dark-text">{nameOf(hit.message.author_kind, hit.message.author_id)}</span>
                    <span class="truncate text-dark-text-muted">· {inboxPlace(hit)}</span>
                    <span class="ml-auto shrink-0 text-[10px] text-dark-text-faint">{formatMessageTime(hit.message.created_at)}</span>
                  </span>
                  <span class="mt-0.5 line-clamp-3 block text-xs text-dark-text-secondary">{#each snippetParts(hit.snippet) as part, i (i)}{#if part.hit}<mark class="bg-oc-peach/25 text-dark-text">{part.text}</mark>{:else}{part.text}{/if}{/each}</span>
                </button>
              </li>
            {/each}
          </ul>
        {/if}
      </div>
    {:else if showInbox}
      <div class="flex-1 overflow-y-auto border-t border-dark-border" aria-label="Inbox">
        <div class="flex items-center justify-between px-3 py-2 text-[11px] text-dark-text-muted"><span>Inbox</span><button class="hover:text-dark-text" onclick={() => { showInbox = false; }}>Back to channels</button></div>
        {#if inboxLoading}
          <div class="flex justify-center py-6"><Loader2 size={14} class="animate-spin text-dark-text-muted" /></div>
        {:else if !inbox.length}
          <p class="px-3 py-6 text-center text-xs text-dark-text-muted">Nothing waiting for you.</p>
        {:else}
          <ul>
            {#each inbox as it (it.kind + it.message.id)}
              <li>
                <button onclick={() => openInboxItem(it)} class={['flex w-full gap-2 px-3 py-2 text-left hover:bg-dark-surface', it.unread || it.kind === 'approval' ? '' : 'opacity-70']}>
                  {#if it.kind === 'approval'}<ShieldQuestion size={14} class="mt-0.5 shrink-0 text-oc-peach" />{:else if it.kind === 'mention'}<AtSign size={14} class="mt-0.5 shrink-0 text-accent" />{:else}<MessageSquare size={14} class="mt-0.5 shrink-0 text-dark-text-muted" />{/if}
                  <span class="min-w-0 flex-1">
                    <span class="flex items-baseline gap-1 text-xs">
                      <span class="truncate font-medium text-dark-text">{nameOf(it.message.author_kind, it.message.author_id)}</span>
                      <span class="truncate text-dark-text-muted">· {inboxPlace(it)}</span>
                    </span>
                    <span class="block truncate text-xs text-dark-text-secondary">
                      {#if it.kind === 'approval'}Wants to run <code>{it.message.approval?.tool}</code> — needs your approval{:else}{it.message.content || (it.message.attachments?.length ? `Shared ${it.message.attachments.length === 1 ? 'a file' : it.message.attachments.length + ' files'}` : '')}{/if}
                    </span>
                  </span>
                  {#if it.unread && it.kind !== 'approval'}<span class="mt-1.5 size-1.5 shrink-0 bg-accent" aria-label="Unread"></span>{/if}
                </button>
              </li>
            {/each}
          </ul>
        {/if}
      </div>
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
        <button onclick={() => { showNotes = !showNotes; showMembers = false; threadRoot = null; }} aria-pressed={showNotes} class={['ml-auto inline-flex h-9 items-center gap-1.5 px-2 text-xs hover:bg-dark-elevated hover:text-dark-text', showNotes ? 'text-dark-text' : 'text-dark-text-secondary']} title="Channel notes: standing context every agent here reads">
          <NotebookPen size={14} /><span class="hidden lg:inline">Notes</span>
        </button>
        <button onclick={() => { showMembers = !showMembers; showNotes = false; threadRoot = null; }} aria-pressed={showMembers} class="inline-flex h-9 items-center gap-1.5 px-2 text-xs text-dark-text-secondary hover:bg-dark-elevated hover:text-dark-text" title="Members">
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
                {messages} {selfId} {nameOf} {avatarSeedOf} {progress} {canManage}
                onreply={openThread} onedit={edit} ondelete={remove} onstop={stop} ondecide={decide} onreact={react} {highlightId}
              />
            {/if}
          </div>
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
                onsend={(content, mentions, files) => send(content, mentions, files)}
              />
            {/key}
          {/if}
        </div>

        {#if threadRoot}
          <aside bind:this={threadPanel} style:--thread-w={`${threadWidth}px`} class="flex w-full min-w-0 shrink-0 flex-col border-l border-dark-border md:relative md:w-(--thread-w) max-md:absolute max-md:inset-0 max-md:z-20 max-md:bg-dark-base" aria-label="Thread">
            <!-- svelte-ignore a11y_no_noninteractive_tabindex, a11y_no_noninteractive_element_interactions -->
            <div
              role="separator"
              aria-orientation="vertical"
              aria-label="Resize thread"
              aria-valuenow={threadWidth}
              aria-valuemin={THREAD_WIDTH_MIN}
              tabindex="0"
              title="Drag to resize · double-click to reset"
              onpointerdown={startThreadResize}
              ondblclick={() => setThreadWidth(THREAD_WIDTH_DEFAULT)}
              onkeydown={threadResizeKey}
              class={['absolute inset-y-0 -left-1 z-10 hidden w-2 cursor-col-resize touch-none select-none md:block hover:bg-accent/40 focus-visible:bg-accent/40 focus-visible:outline-none', resizingThread ? 'bg-accent/60' : '']}
            ></div>
            <header class="flex h-11 shrink-0 items-center justify-between border-b border-dark-border px-3">
              <h2 class="text-sm font-medium text-dark-text">Thread</h2>
              <button onclick={() => { threadRoot = null; }} aria-label="Close thread" class="flex size-8 items-center justify-center text-dark-text-secondary hover:bg-dark-elevated"><X size={15} /></button>
            </header>
            <div bind:this={threadEl} class="min-h-0 flex-1 overflow-y-auto py-2">
              {#if threadRoot.created_at}
                <ChannelMessageList messages={[threadRoot]} {selfId} {nameOf} {avatarSeedOf} {progress} {canManage} thread onedit={edit} ondelete={remove} onstop={stop} ondecide={decide} onreact={react} {highlightId} />
              {/if}
              <div class="my-2 flex items-center px-4"><span class="text-[11px] text-dark-text-muted">{threadMessages.length} {threadMessages.length === 1 ? 'reply' : 'replies'}</span><div class="ml-3 h-px flex-1 bg-dark-border-subtle"></div></div>
              {#if loadingThread}
                <div class="flex justify-center py-4"><Loader2 size={14} class="animate-spin text-dark-text-muted" /></div>
              {:else}
                <ChannelMessageList messages={threadMessages} {selfId} {nameOf} {avatarSeedOf} {progress} {canManage} thread onedit={edit} ondelete={remove} onstop={stop} ondecide={decide} onreact={react} {highlightId} />
              {/if}
            </div>
            {#if !current.archived_at && !threadRoot.deleted_at && threadRoot.created_at}
              {#key threadRoot.id}<ChannelComposer members={mentionMembers} placeholder="Reply…" label="Reply in thread" channelId={current?.id} onsend={(content, mentions, files) => send(content, mentions, files, threadRoot?.id)} />{/key}
            {/if}
          </aside>
        {:else if showNotes}
          <aside style:--thread-w={`${threadWidth}px`} class="flex w-full min-w-0 shrink-0 flex-col border-l border-dark-border md:w-(--thread-w) max-md:absolute max-md:inset-0 max-md:z-20 max-md:bg-dark-base" aria-label="Channel notes">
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
                    {#if m.kind === 'agent'}<Bot size={14} class="text-oc-violet" />{:else}<Users size={14} class="text-dark-text-muted" />{/if}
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
