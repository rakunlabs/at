<script lang="ts">
  import { onDestroy, tick } from 'svelte';
  import { Send, Loader2, Bot, Paperclip, X, FileText } from 'lucide-svelte';
  import { uploadChannelFile, deletePendingChannelFile, type ChannelAttachment } from '@/lib/api/channels';
  import { attachableFile } from '@/lib/helper/image-resize';
  import { addToast } from '@/lib/store/toast.svelte';
  import { PastedText } from '@/lib/helper/paste-collapse';
  import { admitChannelFiles, filterMentionCandidates, formatFileSize, mentionHandle, mentionQueryAt, parseMentions, type MentionCandidate } from '@/lib/helper/channels';

  interface Props {
    members: MentionCandidate[];
    placeholder: string;
    disabled?: boolean;
    label?: string;
    /** Channel files are uploaded to; without it the composer offers none. */
    channelId?: string;
    onsend: (content: string, mentions: { kind: 'user' | 'agent'; id: string }[], fileIds: string[]) => Promise<boolean>;
  }

  let { members, placeholder, disabled = false, label = 'Message', channelId = '', onsend }: Props = $props();

  // channel is where the file was uploaded, so cleanup targets the right
  // channel after a switch.
  interface Pending { key: string; channel: string; name: string; size: number; progress: number; file?: ChannelAttachment; error?: string; abort: AbortController }
  let pending = $state<Pending[]>([]);
  let fileInput = $state<HTMLInputElement | null>(null);
  let dragging = $state(false);
  const uploading = $derived(pending.some(p => !p.file && !p.error));
  const ready = $derived(pending.filter(p => p.file).map(p => p.file!.id));

  async function addFiles(list: FileList | File[] | null) {
    if (!list || !channelId) return;
    const files = Array.from(list);
    const { accepted, refused } = admitChannelFiles(pending.length, files);
    for (const r of refused) addToast(r, 'alert');
    for (const i of accepted) {
      const original = files[i];
      const entry: Pending = { key: crypto.randomUUID(), channel: channelId, name: original.name, size: original.size, progress: 0, abort: new AbortController() };
      pending = [...pending, entry];
      void (async () => {
        try {
          const file = await attachableFile(original);
          const uploaded = await uploadChannelFile(entry.channel, file, f => update(entry.key, { progress: f }), entry.abort.signal);
          // Removed (or the composer closed) while uploading: drop it again.
          if (entry.abort.signal.aborted || !pending.some(p => p.key === entry.key)) {
            void deletePendingChannelFile(entry.channel, uploaded.id).catch(() => {});
            return;
          }
          update(entry.key, { file: uploaded, progress: 1, size: uploaded.size_bytes });
        } catch (e: any) {
          if (entry.abort.signal.aborted) return;
          update(entry.key, { error: e?.response?.data?.message || 'Upload failed' });
        }
      })();
    }
  }

  function update(key: string, patch: Partial<Pending>) {
    pending = pending.map(p => (p.key === key ? { ...p, ...patch } : p));
  }

  function removePending(p: Pending) {
    p.abort.abort();
    pending = pending.filter(x => x.key !== p.key);
    if (p.file) void deletePendingChannelFile(p.channel, p.file.id).catch(() => {});
  }

  // A closed thread or a page left with unsent uploads releases them.
  onDestroy(() => {
    for (const p of pending) removePending(p);
  });

  let text = $state('');
  let sending = $state(false);
  let input = $state<HTMLTextAreaElement | null>(null);
  let menu = $state<{ start: number; query: string } | null>(null);
  let menuIndex = $state(0);
  const pasted = new PastedText();

  const candidates = $derived(menu ? filterMentionCandidates(members, menu.query) : []);
  const agentMentions = $derived(parseMentions(pasted.expand(text), members).filter(m => m.kind === 'agent'));

  export function focus() {
    input?.focus();
  }

  function resize() {
    if (!input) return;
    input.style.height = 'auto';
    input.style.height = `${Math.min(input.scrollHeight, 288)}px`;
  }

  function updateMenu() {
    if (!input) return;
    const next = mentionQueryAt(text, input.selectionStart ?? text.length);
    if (!next) { menu = null; return; }
    if (!menu || menu.start !== next.start) menuIndex = 0;
    menu = next;
  }

  async function choose(c: MentionCandidate) {
    if (!menu || !input) return;
    const handle = '@' + mentionHandle(c.name) + ' ';
    const caret = input.selectionStart ?? text.length;
    text = text.slice(0, menu.start) + handle + text.slice(caret);
    const pos = menu.start + handle.length;
    menu = null;
    await tick();
    input.setSelectionRange(pos, pos);
    input.focus();
    resize();
  }

  async function submit() {
    const content = pasted.expand(text).trim();
    if ((!content && !ready.length) || sending || disabled || uploading) return;
    sending = true;
    try {
      const ok = await onsend(content, parseMentions(content, members), ready);
      if (ok) {
        text = '';
        pending = pending.filter(p => !p.file);
        pasted.clear();
        await tick();
        resize();
      }
    } finally {
      sending = false;
      await tick();
      input?.focus();
    }
  }

  function keydown(e: KeyboardEvent) {
    if (menu && candidates.length) {
      if (e.key === 'ArrowDown') { e.preventDefault(); menuIndex = (menuIndex + 1) % candidates.length; return; }
      if (e.key === 'ArrowUp') { e.preventDefault(); menuIndex = (menuIndex - 1 + candidates.length) % candidates.length; return; }
      if ((e.key === 'Enter' || e.key === 'Tab') && !e.isComposing) { e.preventDefault(); void choose(candidates[menuIndex]); return; }
      if (e.key === 'Escape') { e.preventDefault(); menu = null; return; }
    }
    if (input) {
      const edited = pasted.keydown(e, input);
      if (edited !== null) { text = edited; return; }
    }
    if (e.key === 'Enter' && !e.shiftKey && !e.isComposing) {
      e.preventDefault();
      void submit();
    }
  }
</script>

<div class="relative border-t border-dark-border bg-dark-base px-4 py-2">
  {#if menu && candidates.length}
    <ul role="listbox" aria-label="Mention a member" class="absolute bottom-full left-4 z-20 mb-1 max-h-64 w-72 overflow-y-auto border border-dark-border bg-dark-surface py-1 text-sm">
      {#each candidates as c, i (c.kind + c.id)}
        <li role="option" aria-selected={i === menuIndex}>
          <button
            type="button"
            onmousedown={(e) => { e.preventDefault(); void choose(c); }}
            onmouseenter={() => { menuIndex = i; }}
            class={['flex w-full items-center gap-2 px-3 py-1.5 text-left', i === menuIndex ? 'bg-dark-elevated text-dark-text' : 'text-dark-text-secondary']}
          >
            {#if c.kind === 'agent'}<Bot size={13} class="shrink-0 text-oc-violet" />{:else}<span class="inline-block size-[13px] shrink-0"></span>{/if}
            <span class="min-w-0 flex-1 truncate">{c.name}</span>
            <span class="max-w-[45%] shrink-0 truncate text-[11px] text-dark-text-muted">@{mentionHandle(c.name)}</span>
          </button>
        </li>
      {/each}
    </ul>
  {/if}
  {#if pending.length}
    <ul class="mb-1.5 flex flex-wrap gap-1.5" aria-label="Files to send">
      {#each pending as p (p.key)}
        <li class={['flex max-w-64 items-center gap-1.5 border px-2 py-1 text-xs', p.error ? 'border-oc-red text-oc-red' : 'border-dark-border text-dark-text-secondary']}>
          {#if !p.file && !p.error}<Loader2 size={12} class="shrink-0 animate-spin" />{:else}<FileText size={12} class="shrink-0" />{/if}
          <span class="truncate" title={p.name}>{p.name}</span>
          <span class="shrink-0 text-dark-text-muted">{p.error ? p.error : p.file ? formatFileSize(p.size) : `${Math.round(p.progress * 100)}%`}</span>
          <button type="button" onclick={() => removePending(p)} aria-label={`Remove ${p.name}`} class="shrink-0 text-dark-text-muted hover:text-dark-text"><X size={12} /></button>
        </li>
      {/each}
    </ul>
  {/if}
  <!-- svelte-ignore a11y_no_static_element_interactions -->
  <div
    class={['flex items-end gap-2 border bg-dark-surface px-3 py-2 focus-within:border-accent', dragging ? 'border-accent' : 'border-dark-border']}
    ondragover={(e) => { if (channelId && e.dataTransfer?.types.includes('Files')) { e.preventDefault(); dragging = true; } }}
    ondragleave={() => { dragging = false; }}
    ondrop={(e) => { if (channelId && e.dataTransfer?.files.length) { e.preventDefault(); dragging = false; void addFiles(e.dataTransfer.files); } }}
  >
    {#if channelId}
      <input bind:this={fileInput} type="file" multiple class="hidden" onchange={(e) => { void addFiles((e.currentTarget as HTMLInputElement).files); (e.currentTarget as HTMLInputElement).value = ''; }} />
      <button type="button" onclick={() => fileInput?.click()} disabled={disabled} aria-label="Attach files" title="Attach files" class="flex size-8 shrink-0 items-center justify-center text-dark-text-muted hover:text-dark-text disabled:opacity-30"><Paperclip size={15} /></button>
    {/if}
    <textarea
      bind:this={input}
      bind:value={text}
      rows={1}
      aria-label={label}
      {placeholder}
      disabled={disabled}
      oninput={() => { resize(); updateMenu(); }}
      onclick={updateMenu}
      onkeyup={(e) => { if (e.key === 'ArrowLeft' || e.key === 'ArrowRight' || e.key === 'Home' || e.key === 'End') updateMenu(); }}
      onkeydown={keydown}
      onpaste={(e) => {
        const files = e.clipboardData?.files;
        if (channelId && files && files.length) { e.preventDefault(); void addFiles(files); return; }
        if (input) { const v = pasted.paste(e, input); if (v !== null) { text = v; resize(); } }
      }}
      onblur={() => { setTimeout(() => { menu = null; }, 100); }}
      class="block max-h-72 min-h-[1.5em] w-full resize-none bg-transparent text-base leading-relaxed text-dark-text placeholder:text-dark-text-muted caret-accent focus:outline-none disabled:opacity-50 sm:text-sm"
    ></textarea>
    <button
      type="button"
      onclick={submit}
      disabled={sending || disabled || uploading || (!text.trim() && !ready.length)}
      aria-label="Send message"
      title="Send (Enter)"
      class="flex size-8 shrink-0 items-center justify-center bg-accent text-dark-base disabled:opacity-30"
    >
      {#if sending}<Loader2 size={14} class="animate-spin" />{:else}<Send size={14} />{/if}
    </button>
  </div>
  <p class="mt-1 min-h-4 text-[11px] text-dark-text-muted">
    {#if agentMentions.length}
      {agentMentions.length === 1 ? 'The mentioned agent answers' : 'The mentioned agents answer'} as you, with your access and budget.
    {:else}
      Type @ to mention someone. Enter sends, Shift+Enter adds a line.
    {/if}
  </p>
</div>
