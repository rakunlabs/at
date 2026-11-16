<script lang="ts">
  import { tick } from 'svelte';
  import { Loader2, Square, Trash2, Pencil, MessageSquareReply, Check, X, AlertTriangle, Activity, Bot, ShieldQuestion, FileText, Download, SmilePlus } from 'lucide-svelte';
  import Markdown from '@/lib/components/Markdown.svelte';
  import { agentAvatar } from '@/lib/helper/avatar';
  import { formatMessageTime } from '@/lib/helper/format';
  import { continuesGroup, startsNewDay, routingNote, formatFileSize, isPreviewableImage } from '@/lib/helper/channels';
  import { channelFileURL, type ChannelMessage } from '@/lib/api/channels';
  import { workspaceTransport } from '@/lib/api/transport';

  interface Props {
    messages: ChannelMessage[];
    selfId: string;
    nameOf: (kind: string, id: string) => string;
    avatarSeedOf?: (id: string) => string | undefined;
    progress: Record<string, string>;
    /** Root messages show reply counts and a reply button; threads do not. */
    thread?: boolean;
    canManage?: boolean;
    onreply?: (msg: ChannelMessage) => void;
    onedit?: (msg: ChannelMessage, content: string) => Promise<void>;
    ondelete?: (msg: ChannelMessage) => void;
    onstop?: (msg: ChannelMessage) => void;
    ondecide?: (msg: ChannelMessage, approve: boolean, remember?: boolean) => Promise<void>;
    onreact?: (msg: ChannelMessage, emoji: string, on: boolean) => void;
    /** Message to mark (opened from search). */
    highlightId?: string;
  }

  let { messages, selfId, nameOf, avatarSeedOf, progress, thread = false, canManage = false, onreply, onedit, ondelete, onstop, ondecide, onreact, highlightId = '' }: Props = $props();

  const quickReactions = ['👍', '❤️', '😂', '🎉', '👀', '✅', '🙏', '🚀'];
  let pickerFor = $state('');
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

  async function startEdit(msg: ChannelMessage) {
    editingId = msg.id;
    editDraft = msg.content;
    await tick();
    editInput?.focus();
  }

  async function saveEdit(msg: ChannelMessage) {
    if (!onedit || !editDraft.trim() || savingEdit) return;
    savingEdit = true;
    try {
      await onedit(msg, editDraft);
      editingId = '';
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

  // Highlight @handles that the message actually resolved as mentions.
  function highlight(msg: ChannelMessage): string {
    if (!msg.mentions?.length) return msg.content;
    let text = msg.content;
    for (const m of msg.mentions) {
      const handle = nameOf(m.kind, m.id).trim().replace(/\s+/g, '-');
      if (!handle) continue;
      const escaped = handle.replace(/[.*+?^${}()|[\]\\]/g, '\\$&');
      text = text.replace(new RegExp(`(^|[^\\w@\`])@${escaped}(?![\\w-])`, 'gi'), (_all, pre) => `${pre}**@${handle.replace(/[\\`*_{}[\]()#+!|<>~]/g, '\\$&')}**`);
    }
    return text;
  }
</script>

{#each messages as msg, i (msg.id)}
  {@const prev = messages[i - 1]}
  {@const grouped = continuesGroup(prev, msg) && !msg.deleted_at && !prev?.deleted_at}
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
  <article
    id={`channel-msg-${msg.id}`}
    class={['group relative flex gap-3 px-4 hover:bg-dark-surface', grouped ? 'py-0.5' : 'pt-2 pb-0.5', highlightId === msg.id ? 'bg-oc-peach/10' : '']}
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
          <time class="text-[11px] text-dark-text-muted" datetime={msg.created_at}>{formatMessageTime(msg.created_at)}</time>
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
              if (e.key === 'Escape') { e.preventDefault(); editingId = ''; }
              if (e.key === 'Enter' && !e.shiftKey && !e.isComposing) { e.preventDefault(); void saveEdit(msg); }
            }}
            class="block w-full resize-y border border-dark-border bg-dark-base px-2 py-1 text-sm text-dark-text focus-visible:outline-2 focus-visible:outline-accent"
          ></textarea>
          <div class="flex gap-2 text-xs">
            <button type="submit" disabled={savingEdit || !editDraft.trim()} class="inline-flex items-center gap-1 border border-accent bg-accent px-2 py-1 text-dark-base disabled:opacity-40"><Check size={12} /> Save</button>
            <button type="button" onclick={() => { editingId = ''; }} class="inline-flex items-center gap-1 border border-dark-border px-2 py-1 text-dark-text"><X size={12} /> Cancel</button>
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
          <p class="flex items-center gap-2 text-sm text-oc-peach" role="status">
            <Loader2 size={13} class="animate-spin motion-reduce:animate-none" />
            {progress[msg.id] ? `Using ${progress[msg.id]}…` : 'Thinking…'}
          </p>
        {/if}
        {#if msg.content}
          <Markdown source={highlight(msg)} safe class="text-sm leading-6 text-dark-text [overflow-wrap:anywhere]" />
        {/if}
        {#if msg.attachments?.length}
          {@const ws = workspaceTransport.selected}
          <div class="mt-1 flex flex-wrap gap-2">
            {#each msg.attachments as file (file.id)}
              {#if isPreviewableImage(file.content_type)}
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
          <p class="mt-1 flex items-start gap-1.5 text-xs text-oc-red" role="alert"><AlertTriangle size={13} class="mt-0.5 shrink-0" />{msg.error || 'The agent could not answer.'}</p>
        {/if}
        {#if msg.edited_at}<span class="text-[10px] text-dark-text-faint">(edited)</span>{/if}
      {/if}

      {#if !msg.deleted_at && routingNote(msg, nameOf)}
        <p class="mt-0.5 text-[11px] text-dark-text-muted" title={msg.routing?.reason || ''}>{routingNote(msg, nameOf)}</p>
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
                <button onclick={() => { const has = msg.reactions?.find(r => r.emoji === e)?.users.includes(selfId); onreact?.(msg, e, !has); pickerFor = ''; }} aria-label={`React ${e}`} class="flex size-6 items-center justify-center text-sm hover:bg-dark-elevated">{e}</button>
              {/each}
              <button onclick={() => { pickerFor = ''; }} aria-label="Close" class="flex size-6 items-center justify-center text-dark-text-muted hover:text-dark-text"><X size={11} /></button>
            </div>
          {/if}
        </div>
      {/if}

      {#if !thread && msg.reply_count > 0 && !msg.thread_root_id}
        <button onclick={() => onreply?.(msg)} class="mt-1 inline-flex items-center gap-1.5 text-xs text-accent hover:underline focus-visible:outline-2 focus-visible:outline-accent">
          <MessageSquareReply size={12} /> {msg.reply_count} {msg.reply_count === 1 ? 'reply' : 'replies'}
          {#if msg.last_reply_at}<span class="text-dark-text-muted">· {formatMessageTime(msg.last_reply_at)}</span>{/if}
        </button>
      {/if}
    </div>

    {#if !msg.deleted_at && editingId !== msg.id}
      <div class="absolute right-3 -top-3 flex items-center border border-dark-border bg-dark-surface opacity-0 group-hover:opacity-100 group-focus-within:opacity-100 pointer-coarse:opacity-100">
        {#if msg.status === 'running' && (startedByMe || canManage)}
          <button onclick={() => onstop?.(msg)} title="Stop this answer" aria-label="Stop this answer" class="flex size-7 items-center justify-center text-dark-text-secondary hover:bg-dark-elevated hover:text-oc-red"><Square size={12} /></button>
        {/if}
        {#if msg.trace_id && isAgent}
          <a href={`#/traces/${msg.trace_id}`} title="Open trace" aria-label="Open trace" class="flex size-7 items-center justify-center text-dark-text-secondary hover:bg-dark-elevated hover:text-dark-text"><Activity size={12} /></a>
        {/if}
        {#if onreact && msg.status === 'posted'}
          <button onclick={() => { pickerFor = pickerFor === msg.id ? '' : msg.id; }} title="Add reaction" aria-label="Add reaction" class="flex size-7 items-center justify-center text-dark-text-secondary hover:bg-dark-elevated hover:text-dark-text"><SmilePlus size={12} /></button>
        {/if}
        {#if !thread && !msg.thread_root_id && onreply}
          <button onclick={() => onreply?.(msg)} title="Reply in thread" aria-label="Reply in thread" class="flex size-7 items-center justify-center text-dark-text-secondary hover:bg-dark-elevated hover:text-dark-text"><MessageSquareReply size={12} /></button>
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
