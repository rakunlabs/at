<script lang="ts">
  import { onDestroy, tick } from 'svelte';
  import { Loader2, Square, Trash2, Pencil, MessageSquareReply, Check, X, AlertTriangle, Activity, Bot, ShieldQuestion, FileText, Download, SmilePlus, Pin, Paperclip, Link, Copy, MailOpen, RotateCcw, Zap, ClipboardList } from 'lucide-svelte';
  import TaskWorkCard from '@/lib/components/tasks/TaskWorkCard.svelte';
  import Markdown from '@/lib/components/Markdown.svelte';
  import { agentAvatar } from '@/lib/helper/avatar';
  import { formatMessageTime } from '@/lib/helper/format';
  import { continuesGroup, startsNewDay, routingNote, routingTitle as routingTitleOf, formatFileSize, isPreviewableImage, admitChannelFiles, channelErrorMessage, type StreamedText } from '@/lib/helper/channels';
  import { attachableFile } from '@/lib/helper/image-resize';
  import { addToast } from '@/lib/store/toast.svelte';
  import { channelFileURL, uploadChannelFile, deletePendingChannelFile, type ChannelAttachment, type ChannelMessage, type ChannelRunStep } from '@/lib/api/channels';
  import { workspaceTransport } from '@/lib/api/transport';

  import { copyText } from '@/lib/helper/clipboard';
  import EmojiPicker from './EmojiPicker.svelte';
  import ChannelSteps from './ChannelSteps.svelte';

  interface Props {
    messages: ChannelMessage[];
    selfId: string;
    nameOf: (kind: string, id: string) => string;
    avatarSeedOf?: (id: string) => string | undefined;
    progress: Record<string, string>;
    /** Text of running answers as it is written. */
    streamed?: Record<string, StreamedText>;
    /** Tools of running answers as they are used. */
    liveSteps?: Record<string, ChannelRunStep[]>;
    oncopylink?: (msg: ChannelMessage) => void;
    onunread?: (msg: ChannelMessage) => void;
    /** Makes a task of the message. */
    ontask?: (msg: ChannelMessage) => void;
    /** Has the agent answer again; offered on the last answer when it failed. */
    onretry?: (msg: ChannelMessage) => void;
    /** Root messages show reply counts and a reply button; threads do not. */
    thread?: boolean;
    canManage?: boolean;
    onreply?: (msg: ChannelMessage) => void;
    /** fileIds is set when the files changed: the full new list. */
    onedit?: (msg: ChannelMessage, content: string, fileIds?: string[]) => Promise<void>;
    ondelete?: (msg: ChannelMessage) => void;
    onstop?: (msg: ChannelMessage) => void;
    ondecide?: (msg: ChannelMessage, approve: boolean, remember?: boolean) => Promise<void>;
    onreact?: (msg: ChannelMessage, emoji: string, on: boolean) => void;
    /** Pins or unpins a timeline message (members only). */
    onpin?: (msg: ChannelMessage, on: boolean) => void;
    /** Message to mark (opened from search). */
    highlightId?: string;
    /** First unread message; a "New" divider goes above it. */
    newFromId?: string;
    /** Messages whose answerers are still being decided. */
    routingPending?: ReadonlySet<string>;
  }

  let { messages, selfId, nameOf, avatarSeedOf, progress, streamed = {}, thread = false, canManage = false, onreply, onedit, ondelete, onstop, ondecide, onreact, onpin, highlightId = '', newFromId = '', routingPending, liveSteps = {}, oncopylink, onunread, onretry, ontask }: Props = $props();

  const quickReactions = ['👍', '❤️', '😂', '🎉', '👀', '✅', '🙏', '🚀'];
  let pickerFor = $state('');
  let allEmoji = $state(false);
  function pick(msg: ChannelMessage, emoji: string) {
    const has = msg.reactions?.find(r => r.emoji === emoji)?.users.includes(selfId);
    onreact?.(msg, emoji, !has);
    pickerFor = '';
  }
  async function copyMessage(msg: ChannelMessage) {
    addToast(await copyText(msg.content) ? 'Text copied.' : 'Could not copy the text.', 'info');
  }
  // /retry answers again with the agent's latest answer, so only that one
  // offers it, and only to people who may set it aside.
  function canRetry(msg: ChannelMessage) {
    if (!onretry || msg.author_kind !== 'agent' || (msg.run_by_user_id !== selfId && !canManage)) return false;
    return messages.findLast(m => m.author_kind === 'agent' && m.author_id === msg.author_id && !m.deleted_at)?.id === msg.id;
  }
  // The newest report of a task carries its live card; older ones are text.
  function isLatestTaskReport(msg: ChannelMessage) {
    return !!msg.via?.id && messages.findLast(m => m.via?.id === msg.via?.id && !m.deleted_at)?.id === msg.id;
  }
  function reactionTitle(users: string[]) {
    const names = users.slice(0, 6).map(id => (id === selfId ? 'You' : nameOf('user', id)));
    return names.join(', ') + (users.length > 6 ? ` and ${users.length - 6} more` : '');
  }

  let deciding = $state('');
  async function decide(msg: ChannelMessage, approve: boolean, remember = false) {
    if (!ondecide || deciding) return;
    deciding = msg.id;
    try {
      await ondecide(msg, approve, remember);
    } finally {
      deciding = '';
    }
  }
  const approvalLabel: Record<string, string> = { approved: 'Approved', denied: 'Declined', expired: 'Expired — nobody answered', cancelled: 'Cancelled' };

  let editingId = $state('');
  let editDraft = $state('');
  let savingEdit = $state(false);
  let editInput = $state<HTMLTextAreaElement | null>(null);
  // Files while editing: the message's own (kept until removed) and new
  // uploads; the message's file list is replaced on save.
  interface EditFile { key: string; file?: ChannelAttachment; name: string; size: number; progress: number; error?: string; fresh: boolean; abort?: AbortController }
  let editFiles = $state<EditFile[]>([]);
  let editFileInput = $state<HTMLInputElement | null>(null);
  const editUploading = $derived(editFiles.some(f => !f.file && !f.error));
  const editFileIds = $derived(editFiles.filter(f => f.file).map(f => f.file!.id));
  const editFilesChanged = $derived.by(() => {
    const msg = messages.find(m => m.id === editingId);
    const before = (msg?.attachments || []).map(a => a.id);
    return before.length !== editFileIds.length || before.some((id, i) => id !== editFileIds[i]);
  });

  async function startEdit(msg: ChannelMessage) {
    cancelEdit();
    editingId = msg.id;
    editDraft = msg.content;
    editFiles = (msg.attachments || []).map(a => ({ key: a.id, file: a, name: a.name, size: a.size_bytes, progress: 1, fresh: false }));
    await tick();
    editInput?.focus();
  }

  // Leaving the editor releases uploads that were never saved.
  function cancelEdit() {
    const msg = messages.find(m => m.id === editingId);
    for (const f of editFiles) discardEditFile(f, msg?.channel_id);
    editFiles = [];
    editingId = '';
  }

  function discardEditFile(f: EditFile, channelId?: string) {
    f.abort?.abort();
    if (f.fresh && f.file && channelId) void deletePendingChannelFile(channelId, f.file.id).catch(() => {});
  }

  function removeEditFile(f: EditFile, msg: ChannelMessage) {
    discardEditFile(f, msg.channel_id);
    editFiles = editFiles.filter(x => x.key !== f.key);
  }

  function addEditFiles(msg: ChannelMessage, list: FileList | null) {
    if (!list) return;
    const files = Array.from(list);
    const { accepted, refused } = admitChannelFiles(editFiles.length, files);
    for (const r of refused) addToast(r, 'alert');
    for (const i of accepted) {
      const original = files[i];
      const entry: EditFile = { key: crypto.randomUUID(), name: original.name, size: original.size, progress: 0, fresh: true, abort: new AbortController() };
      editFiles = [...editFiles, entry];
      const patch = (p: Partial<EditFile>) => { editFiles = editFiles.map(f => (f.key === entry.key ? { ...f, ...p } : f)); };
      void (async () => {
        try {
          const file = await attachableFile(original);
          const uploaded = await uploadChannelFile(msg.channel_id, file, p => patch({ progress: p }), entry.abort!.signal);
          if (entry.abort!.signal.aborted || !editFiles.some(f => f.key === entry.key)) {
            void deletePendingChannelFile(msg.channel_id, uploaded.id).catch(() => {});
            return;
          }
          patch({ file: uploaded, progress: 1, size: uploaded.size_bytes });
        } catch (e: any) {
          if (!entry.abort!.signal.aborted) patch({ error: channelErrorMessage(e, 'Upload failed') });
        }
      })();
    }
  }

  onDestroy(() => cancelEdit());

  async function saveEdit(msg: ChannelMessage) {
    if (!onedit || savingEdit || editUploading) return;
    if (!editDraft.trim() && !editFileIds.length) return;
    savingEdit = true;
    try {
      await onedit(msg, editDraft, editFilesChanged ? editFileIds : undefined);
      // Saved uploads now belong to the message: nothing to release.
      editFiles = [];
      editingId = '';
    } catch {
      // The page has already said why; the editor stays open to retry.
    } finally {
      savingEdit = false;
    }
  }

  function dayLabel(iso: string) {
    const d = new Date(iso);
    const today = new Date();
    const yesterday = new Date(Date.now() - 86400000);
    if (d.toDateString() === today.toDateString()) return 'Today';
    if (d.toDateString() === yesterday.toDateString()) return 'Yesterday';
    return d.toLocaleDateString(undefined, { weekday: 'long', month: 'long', day: 'numeric', year: d.getFullYear() === today.getFullYear() ? undefined : 'numeric' });
  }

  function routingTitle(msg: ChannelMessage) {
    return routingTitleOf(msg, nameOf);
  }

  // Highlight @handles that the message actually resolved as mentions.
  function highlight(msg: ChannelMessage): string {
    if (!msg.mentions?.length) return msg.content;
    let text = msg.content;
    for (const m of msg.mentions) {
      const handle = nameOf(m.kind, m.id).trim().replace(/\s+/g, '-');
      if (!handle) continue;
      const escaped = handle.replace(/[.*+?^${}()|[\]\\/]/g, '\\$&');
      text = text.replace(new RegExp(`(^|[^\\p{L}\\p{M}\\p{N}_@\`])@${escaped}(?![\\p{L}\\p{M}\\p{N}_-])`, 'giu'), (_all, pre) => `${pre}**@${handle.replace(/[\\`*_{}[\]()#+!|<>~]/g, '\\$&')}**`);
    }
    return text;
  }
</script>

{#each messages as msg, i (msg.id)}
  {@const prev = messages[i - 1]}
  {@const isNewStart = !!newFromId && msg.id === newFromId}
  {@const grouped = continuesGroup(prev, msg) && !msg.deleted_at && !prev?.deleted_at && !isNewStart}
  {@const isAgent = msg.author_kind === 'agent'}
  {@const own = msg.author_kind === 'user' && msg.author_id === selfId}
  {@const startedByMe = isAgent && msg.run_by_user_id === selfId}
  {#if startsNewDay(prev, msg)}
    <div class="relative my-3 flex items-center px-4" role="separator">
      <div class="h-px flex-1 bg-dark-border-subtle"></div>
      <span class="px-3 text-[11px] text-dark-text-muted">{dayLabel(msg.created_at)}</span>
      <div class="h-px flex-1 bg-dark-border-subtle"></div>
    </div>
  {/if}
  {#if isNewStart}
    <div class="my-2 flex items-center px-4" role="separator" aria-label="New messages">
      <div class="h-px flex-1 bg-oc-red/60"></div>
      <span class="px-2 text-[11px] text-oc-red">New</span>
    </div>
  {/if}
  <article
    id={`channel-msg-${msg.id}`}
    class={['group relative flex gap-3 px-4 hover:bg-dark-surface', grouped ? 'py-0.5' : 'pt-2 pb-0.5', highlightId === msg.id ? 'bg-oc-peach/10' : '', msg.local ? 'opacity-60' : '']}
    aria-label={`${nameOf(msg.author_kind, msg.author_id)} at ${formatMessageTime(msg.created_at)}`}
  >
    <div class="w-8 shrink-0">
      {#if !grouped}
        {#if isAgent}
          <img src={agentAvatar(avatarSeedOf?.(msg.author_id), nameOf('agent', msg.author_id), 32)} alt="" class="size-8 bg-dark-elevated" />
        {:else}
          <div class="flex size-8 items-center justify-center bg-dark-elevated text-xs font-semibold uppercase text-dark-text-secondary" aria-hidden="true">{nameOf(msg.author_kind, msg.author_id).slice(0, 2)}</div>
        {/if}
      {:else}
        <span class="invisible block pt-1 text-right text-[10px] text-dark-text-faint group-hover:visible">{new Date(msg.created_at).toLocaleTimeString(undefined, { hour: '2-digit', minute: '2-digit' })}</span>
      {/if}
    </div>
    <div class="min-w-0 flex-1">
      {#if !grouped}
        <div class="flex items-baseline gap-2">
          <span class="truncate text-sm font-semibold text-dark-text">{nameOf(msg.author_kind, msg.author_id)}</span>
          {#if isAgent}<span class="inline-flex items-center gap-1 border border-dark-border px-1 text-[10px] text-oc-violet"><Bot size={10} />agent</span>{/if}
          {#if msg.via}<span class="inline-flex min-w-0 items-center gap-1 border border-dark-border px-1 text-[10px] text-oc-peach" title={`Posted automatically by the ${msg.via.kind} “${msg.via.name}”`}><Zap size={10} class="shrink-0" /><span class="truncate">{msg.via.name}</span></span>{/if}
          <time class="text-[11px] text-dark-text-muted" datetime={msg.created_at}>{formatMessageTime(msg.created_at)}</time>
          {#if msg.pinned_at && !msg.deleted_at}<span class="inline-flex items-center gap-0.5 text-[10px] text-oc-peach" title={msg.pinned_by ? `Pinned by ${nameOf('user', msg.pinned_by)}` : 'Pinned'}><Pin size={10} />pinned</span>{/if}
        </div>
      {/if}

      {#if msg.deleted_at}
        <p class="text-sm italic text-dark-text-muted">This message was deleted.</p>
      {:else if editingId === msg.id}
        <form class="mt-1 space-y-1" onsubmit={(e) => { e.preventDefault(); void saveEdit(msg); }}>
          <textarea
            bind:this={editInput}
            bind:value={editDraft}
            rows={3}
            aria-label="Edit message"
            onkeydown={(e) => {
              if (e.key === 'Escape') { e.preventDefault(); cancelEdit(); }
              if (e.key === 'Enter' && !e.shiftKey && !e.isComposing) { e.preventDefault(); void saveEdit(msg); }
            }}
            onpaste={(e) => { const files = e.clipboardData?.files; if (files && files.length) { e.preventDefault(); addEditFiles(msg, files); } }}
            class="block w-full resize-y border border-dark-border bg-dark-base px-2 py-1 text-sm text-dark-text focus-visible:outline-2 focus-visible:outline-accent"
          ></textarea>
          {#if editFiles.length}
            <ul class="flex flex-wrap gap-1.5" aria-label="Files">
              {#each editFiles as f (f.key)}
                <li class={['flex max-w-64 items-center gap-1.5 border px-2 py-1 text-xs', f.error ? 'border-oc-red text-oc-red' : 'border-dark-border text-dark-text-secondary']}>
                  {#if !f.file && !f.error}<Loader2 size={12} class="shrink-0 animate-spin" />{:else}<FileText size={12} class="shrink-0" />{/if}
                  <span class="truncate" title={f.name}>{f.name}</span>
                  <span class="shrink-0 text-dark-text-muted">{f.error ? f.error : f.file ? formatFileSize(f.size) : `${Math.round(f.progress * 100)}%`}</span>
                  <button type="button" onclick={() => removeEditFile(f, msg)} aria-label={`Remove ${f.name}`} class="shrink-0 text-dark-text-muted hover:text-dark-text"><X size={12} /></button>
                </li>
              {/each}
            </ul>
          {/if}
          <div class="flex flex-wrap gap-2 text-xs">
            <button type="submit" disabled={savingEdit || editUploading || (!editDraft.trim() && !editFileIds.length)} class="inline-flex items-center gap-1 border border-accent bg-accent px-2 py-1 text-dark-base disabled:opacity-40"><Check size={12} /> Save</button>
            <button type="button" onclick={cancelEdit} class="inline-flex items-center gap-1 border border-dark-border px-2 py-1 text-dark-text"><X size={12} /> Cancel</button>
            <input bind:this={editFileInput} type="file" multiple class="hidden" onchange={(e) => { addEditFiles(msg, (e.currentTarget as HTMLInputElement).files); (e.currentTarget as HTMLInputElement).value = ''; }} />
            <button type="button" onclick={() => editFileInput?.click()} class="inline-flex items-center gap-1 border border-dark-border px-2 py-1 text-dark-text hover:bg-dark-elevated"><Paperclip size={12} /> Add files</button>
            <span class="self-center text-dark-text-muted">Enter to save · Esc to cancel</span>
          </div>
        </form>
      {:else}
        {#if msg.approval}
          {@const card = msg.approval}
          {@const mine = card.run_by_user_id === selfId}
          <div class={['my-1 max-w-2xl border', card.status === 'pending' ? 'border-oc-peach' : 'border-dark-border']} role={card.status === 'pending' ? 'alert' : undefined}>
            <div class="flex items-center gap-2 border-b border-dark-border px-3 py-1.5 text-xs">
              <ShieldQuestion size={13} class={card.status === 'pending' ? 'text-oc-peach' : 'text-dark-text-muted'} />
              <span class="text-dark-text">Wants to run <code class="text-oc-violet">{card.tool}</code></span>
              {#if card.status !== 'pending'}<span class="ml-auto text-dark-text-muted">{card.remember && card.allow_grant ? `Allowed ${card.allow_grant} in this thread` : (approvalLabel[card.status] || card.status)}</span>{/if}
            </div>
            {#if card.arguments && card.arguments !== '{}' && card.arguments !== 'null'}
              <pre class="max-h-48 overflow-auto whitespace-pre-wrap break-words px-3 py-2 text-[11px] text-dark-text-secondary">{card.arguments}</pre>
            {/if}
            {#if card.status === 'pending'}
              <div class="flex flex-wrap items-center gap-2 border-t border-dark-border px-3 py-2 text-xs">
                {#if mine}
                  <button onclick={() => decide(msg, true)} disabled={!!deciding} class="inline-flex items-center gap-1 border border-accent bg-accent px-2 py-1 text-dark-base disabled:opacity-40"><Check size={12} /> Approve</button>
                  {#if card.allow_grant}
                    <button onclick={() => decide(msg, true, true)} disabled={!!deciding} class="inline-flex items-center gap-1 border border-dark-border px-2 py-1 text-dark-text hover:bg-dark-elevated disabled:opacity-40" title="Approve, and run matching commands in this thread without asking">Allow <code class="text-oc-violet">{card.allow_grant}</code> in this thread</button>
                  {/if}
                  <button onclick={() => decide(msg, false)} disabled={!!deciding} class="inline-flex items-center gap-1 border border-dark-border px-2 py-1 text-dark-text hover:bg-dark-elevated disabled:opacity-40"><X size={12} /> Decline</button>
                  <span class="text-dark-text-muted">It runs with your access.</span>
                {:else}
                  <span class="text-dark-text-muted">Waiting for {nameOf('user', card.run_by_user_id)} to approve — it runs with their access.</span>
                {/if}
              </div>
            {/if}
          </div>
        {/if}
        {#if msg.status === 'running' && !(msg.approval?.status === 'pending')}
          {@const live = streamed[msg.id]?.text}
          {#if live && !progress[msg.id]}
            <Markdown source={live} safe class="text-sm leading-6 text-dark-text [overflow-wrap:anywhere]" />
            <span class="inline-block h-3.5 w-1.5 translate-y-0.5 bg-oc-peach" aria-hidden="true"></span>
          {:else}
            <p class="flex items-center gap-2 text-sm text-oc-peach" role="status">
              <Loader2 size={13} class="animate-spin motion-reduce:animate-none" />
              {progress[msg.id] ? `Using ${progress[msg.id]}…` : 'Thinking…'}
            </p>
          {/if}
        {/if}
        {#if msg.status === 'running' && liveSteps[msg.id]?.length}<ChannelSteps steps={liveSteps[msg.id]} />{/if}
        {#if msg.content}
          <Markdown source={highlight(msg)} safe class="text-sm leading-6 text-dark-text [overflow-wrap:anywhere]" />
        {/if}
        {#if isLatestTaskReport(msg)}<TaskWorkCard taskId={msg.via!.id!} title={msg.via!.name} />{/if}
        {#if msg.attachments?.length}
          {@const ws = workspaceTransport.selected}
          <div class="mt-1 flex flex-wrap gap-2">
            {#each msg.attachments as file (file.id)}
              {#if file.content_type.startsWith('audio/')}
                <figure class="border border-dark-border p-2 text-xs"><figcaption class="mb-1 max-w-xs truncate text-dark-text-secondary">{file.name}</figcaption><audio controls preload="none" src={channelFileURL(msg.channel_id, file.id, ws)} class="h-9 max-w-xs"></audio></figure>
              {:else if isPreviewableImage(file.content_type)}
                <a href={channelFileURL(msg.channel_id, file.id, ws)} target="_blank" rel="noopener noreferrer" class="block border border-dark-border hover:border-accent" title={`${file.name} · ${formatFileSize(file.size_bytes)}`}>
                  <img src={channelFileURL(msg.channel_id, file.id, ws)} alt={file.name} loading="lazy" class="block max-h-60 max-w-xs object-contain" />
                </a>
              {:else}
                <a href={channelFileURL(msg.channel_id, file.id, ws, true)} download={file.name} class="flex max-w-xs items-center gap-2 border border-dark-border px-3 py-2 text-xs hover:border-accent">
                  <FileText size={16} class="shrink-0 text-dark-text-muted" />
                  <span class="min-w-0 flex-1"><span class="block truncate text-dark-text">{file.name}</span><span class="text-dark-text-muted">{formatFileSize(file.size_bytes)}</span></span>
                  <Download size={13} class="shrink-0 text-dark-text-muted" />
                </a>
              {/if}
            {/each}
          </div>
        {/if}
        {#if msg.status === 'failed'}
          <p class="mt-1 flex items-start gap-1.5 text-xs text-oc-red" role="alert"><AlertTriangle size={13} class="mt-0.5 shrink-0" /><span class="min-w-0">{msg.error || 'The agent could not answer.'}</span>
            {#if canRetry(msg)}<button onclick={() => onretry?.(msg)} class="inline-flex shrink-0 items-center gap-1 border border-dark-border px-1.5 text-dark-text hover:bg-dark-elevated"><RotateCcw size={11} /> Retry</button>{/if}
          </p>
        {/if}
        {#if msg.status !== 'running' && msg.steps?.length}<ChannelSteps steps={msg.steps} />{/if}
        {#if msg.edited_at}<span class="text-[10px] text-dark-text-faint">(edited)</span>{/if}
        {#if msg.local === 'sending'}<span class="text-[10px] text-dark-text-faint" role="status">Sending…</span>{/if}
      {/if}

      {#if !msg.deleted_at && routingPending?.has(msg.id) && !msg.routing && !msg.reply_count}
        <p class="mt-0.5 flex items-center gap-1.5 text-[11px] text-dark-text-muted" role="status"><Loader2 size={10} class="animate-spin motion-reduce:animate-none" />Deciding who answers…</p>
      {:else if !msg.deleted_at && routingNote(msg, nameOf)}
        <p class="mt-0.5 text-[11px] text-dark-text-muted" title={routingTitle(msg)}>{routingNote(msg, nameOf)}</p>
      {/if}
      {#if isAgent && msg.hop > 1 && !msg.deleted_at}
        <p class="mt-0.5 text-[11px] text-dark-text-faint">Handed over by another agent</p>
      {/if}

      {#if !msg.deleted_at && (msg.reactions?.length || pickerFor === msg.id)}
        <div class="mt-1 flex flex-wrap items-center gap-1">
          {#each msg.reactions || [] as r (r.emoji)}
            {@const mine = r.users.includes(selfId)}
            <button
              onclick={() => onreact?.(msg, r.emoji, !mine)}
              title={reactionTitle(r.users)}
              aria-label={`${r.emoji} ${r.count}${mine ? ', you reacted' : ''}`}
              aria-pressed={mine}
              class={['inline-flex h-6 items-center gap-1 border px-1.5 text-xs', mine ? 'border-accent text-dark-text' : 'border-dark-border text-dark-text-secondary hover:border-dark-text-muted']}
            ><span>{r.emoji}</span><span>{r.count}</span></button>
          {/each}
          {#if pickerFor === msg.id}
            <div class="flex items-center border border-dark-border bg-dark-surface" role="group" aria-label="Add a reaction">
              {#each quickReactions as e (e)}
                <button onclick={() => pick(msg, e)} aria-label={`React ${e}`} class="flex size-6 items-center justify-center text-sm hover:bg-dark-elevated">{e}</button>
              {/each}
              <button onclick={() => { allEmoji = !allEmoji; }} aria-expanded={allEmoji} class="h-6 px-1.5 text-[11px] text-dark-text-secondary hover:bg-dark-elevated hover:text-dark-text">More</button>
              <button onclick={() => { pickerFor = ''; }} aria-label="Close" class="flex size-6 items-center justify-center text-dark-text-muted hover:text-dark-text"><X size={11} /></button>
            </div>
            {#if allEmoji}<div class="w-full"><EmojiPicker onpick={(e) => pick(msg, e)} onclose={() => { pickerFor = ''; }} /></div>{/if}
          {/if}
        </div>
      {/if}

      {#if !thread && msg.reply_count > 0 && !msg.thread_root_id}
        <button onclick={() => onreply?.(msg)} class="mt-1 inline-flex items-center gap-1.5 text-xs text-accent hover:underline focus-visible:outline-2 focus-visible:outline-accent">
          <MessageSquareReply size={12} /> {msg.reply_count} {msg.reply_count === 1 ? 'reply' : 'replies'}
          {#if msg.thread_unread}<span class="bg-accent px-1 text-[10px] font-semibold text-dark-base">{msg.thread_unread} new</span>{/if}
          {#if msg.last_reply_at}<span class="text-dark-text-muted">· {formatMessageTime(msg.last_reply_at)}</span>{/if}
        </button>
      {/if}
    </div>

    {#if !msg.deleted_at && !msg.local && editingId !== msg.id}
      <div class="absolute right-3 -top-3 flex items-center border border-dark-border bg-dark-surface opacity-0 group-hover:opacity-100 group-focus-within:opacity-100 pointer-coarse:opacity-100">
        {#if msg.status === 'running' && (startedByMe || canManage)}
          <button onclick={() => onstop?.(msg)} title="Stop this answer" aria-label="Stop this answer" class="flex size-7 items-center justify-center text-dark-text-secondary hover:bg-dark-elevated hover:text-oc-red"><Square size={12} /></button>
        {/if}
        {#if msg.trace_id && isAgent}
          <a href={`#/traces/${msg.trace_id}`} title="Open trace" aria-label="Open trace" class="flex size-7 items-center justify-center text-dark-text-secondary hover:bg-dark-elevated hover:text-dark-text"><Activity size={12} /></a>
        {/if}
        {#if onreact && msg.status === 'posted'}
          <button onclick={() => { allEmoji = false; pickerFor = pickerFor === msg.id ? '' : msg.id; }} title="Add reaction" aria-label="Add reaction" class="flex size-7 items-center justify-center text-dark-text-secondary hover:bg-dark-elevated hover:text-dark-text"><SmilePlus size={12} /></button>
        {/if}
        {#if !thread && !msg.thread_root_id && onpin && msg.status === 'posted'}
          <button onclick={() => onpin?.(msg, !msg.pinned_at)} title={msg.pinned_at ? 'Unpin' : 'Pin to channel'} aria-label={msg.pinned_at ? 'Unpin message' : 'Pin message'} aria-pressed={!!msg.pinned_at} class={['flex size-7 items-center justify-center hover:bg-dark-elevated', msg.pinned_at ? 'text-oc-peach' : 'text-dark-text-secondary hover:text-dark-text']}><Pin size={12} /></button>
        {/if}
        {#if !thread && !msg.thread_root_id && onreply}
          <button onclick={() => onreply?.(msg)} title="Reply in thread" aria-label="Reply in thread" class="flex size-7 items-center justify-center text-dark-text-secondary hover:bg-dark-elevated hover:text-dark-text"><MessageSquareReply size={12} /></button>
        {/if}
        {#if msg.content && msg.status !== 'running'}
          <button onclick={() => copyMessage(msg)} title="Copy text" aria-label="Copy text" class="flex size-7 items-center justify-center text-dark-text-secondary hover:bg-dark-elevated hover:text-dark-text"><Copy size={12} /></button>
        {/if}
        {#if oncopylink}
          <button onclick={() => oncopylink?.(msg)} title="Copy link" aria-label="Copy link" class="flex size-7 items-center justify-center text-dark-text-secondary hover:bg-dark-elevated hover:text-dark-text"><Link size={12} /></button>
        {/if}
        {#if ontask && msg.content && !msg.via && msg.status === 'posted'}
          <button onclick={() => ontask?.(msg)} title="Make a task of this" aria-label="Make a task of this" class="flex size-7 items-center justify-center text-dark-text-secondary hover:bg-dark-elevated hover:text-dark-text"><ClipboardList size={12} /></button>
        {/if}
        {#if onunread && (!own || msg.via) && msg.status !== 'running'}
          <button onclick={() => onunread?.(msg)} title="Mark unread from here" aria-label="Mark unread from here" class="flex size-7 items-center justify-center text-dark-text-secondary hover:bg-dark-elevated hover:text-dark-text"><MailOpen size={12} /></button>
        {/if}
        {#if own && onedit}
          <button onclick={() => startEdit(msg)} title="Edit" aria-label="Edit message" class="flex size-7 items-center justify-center text-dark-text-secondary hover:bg-dark-elevated hover:text-dark-text"><Pencil size={12} /></button>
        {/if}
        {#if (own || startedByMe || canManage) && ondelete}
          <button onclick={() => ondelete?.(msg)} title="Delete" aria-label="Delete message" class="flex size-7 items-center justify-center text-dark-text-secondary hover:bg-dark-elevated hover:text-oc-red"><Trash2 size={12} /></button>
        {/if}
      </div>
    {/if}
  </article>
{/each}
