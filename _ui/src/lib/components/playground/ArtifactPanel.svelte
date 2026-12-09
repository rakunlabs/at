<script lang="ts">
  // Side panel for one artifact: preview, source, edit, copy and download.
  // Previews run in sandboxed iframes without allow-same-origin, so an HTML
  // artifact runs its own scripts but cannot read this application's cookies,
  // storage or DOM. SVG gets an empty sandbox (no scripts at all).
  import { ChevronLeft, ChevronRight, Copy, Download, Pencil, X } from 'lucide-svelte';
  import Markdown from '@/lib/components/Markdown.svelte';
  import { highlightCode } from '@/lib/helper/markdown';
  import {
    artifactFileName,
    artifactMimeType,
    svgPreviewDocument,
    type Artifact,
  } from '@/lib/helper/chat-artifacts';
  import { addToast } from '@/lib/store/toast.svelte';

  interface Props {
    artifact: Artifact;
    /** 1-based version shown. */
    version: number;
    /** Versions after this index are unsent canvas edits. */
    sentVersions: number;
    /** A turn is running: editing now would race the model's own changes. */
    readonly?: boolean;
    /** Why editing is off, shown on the edit button. */
    readonlyReason?: string;
    onversion: (version: number) => void;
    onclose: () => void;
    /** Save a canvas edit; it is sent with the next message. */
    onedit: (content: string) => void;
  }

  let { artifact, version, sentVersions, readonly = false, readonlyReason = 'Wait for the answer to finish', onversion, onclose, onedit }: Props = $props();

  const current = $derived(artifact.versions[Math.min(Math.max(version, 1), artifact.versions.length) - 1]);
  const total = $derived(artifact.versions.length);
  const previewable = $derived(current.type !== 'code');
  let view = $state<'preview' | 'source'>('preview');
  let editing = $state(false);
  let draft = $state('');

  $effect(() => {
    // A different artifact starts on its preview, outside edit mode.
    void artifact.id;
    view = 'preview';
    editing = false;
  });

  function startEdit() {
    draft = current.content;
    editing = true;
  }

  function saveEdit() {
    if (draft !== current.content && draft.trim()) onedit(draft);
    editing = false;
  }

  async function copy() {
    try {
      await navigator.clipboard.writeText(current.content);
      addToast('Copied');
    } catch {
      addToast('Copy failed', 'alert');
    }
  }

  function download() {
    const url = URL.createObjectURL(new Blob([current.content], { type: `${artifactMimeType(current.type)};charset=utf-8` }));
    const a = document.createElement('a');
    a.href = url;
    a.download = artifactFileName(artifact.id, current);
    a.click();
    setTimeout(() => URL.revokeObjectURL(url), 1000);
  }

  function onKeydown(e: KeyboardEvent) {
    if (editing && (e.ctrlKey || e.metaKey) && e.key === 's') {
      e.preventDefault();
      saveEdit();
    } else if (editing && e.key === 'Escape') {
      e.stopPropagation();
      editing = false;
    }
  }
</script>

<!-- svelte-ignore a11y_no_noninteractive_element_interactions -->
<section aria-label={`Artifact: ${current.title}`} class="flex h-full min-h-0 flex-col bg-dark-base" onkeydown={onKeydown}>
  <header class="flex shrink-0 items-center gap-[1ch] border-b border-dark-border px-4 py-2.5">
    <div class="min-w-0 flex-1">
      <p class="truncate font-bold text-dark-text" title={current.title}>{current.title}</p>
      <p class="truncate text-dark-text-faint">
        {current.type}{current.language ? ` · ${current.language}` : ''}
        {#if current.source === 'user'} · <span class="text-[var(--oc-peach)]">your edit{version > sentVersions ? ' · sent with your next message' : ''}</span>{/if}
      </p>
    </div>
    {#if total > 1}
      <div class="flex shrink-0 items-center text-dark-text-muted">
        <button onclick={() => onversion(version - 1)} disabled={version <= 1 || editing} aria-label="Previous version" class="p-1 hover:text-dark-text disabled:opacity-30 focus-visible:outline-1 focus-visible:outline-accent"><ChevronLeft size={14} /></button>
        <span class="tabular-nums">v{version}/{total}</span>
        <button onclick={() => onversion(version + 1)} disabled={version >= total || editing} aria-label="Next version" class="p-1 hover:text-dark-text disabled:opacity-30 focus-visible:outline-1 focus-visible:outline-accent"><ChevronRight size={14} /></button>
      </div>
    {/if}
    <button onclick={onclose} aria-label="Close artifact" class="shrink-0 p-1 text-dark-text-muted hover:text-dark-text focus-visible:outline-1 focus-visible:outline-accent"><X size={14} /></button>
  </header>

  <div class="flex shrink-0 items-center gap-[2ch] border-b border-dark-border px-4 py-1.5 text-dark-text-muted">
    {#if editing}
      <span class="text-[var(--oc-peach)]">editing</span>
      <span class="flex-1"></span>
      <button onclick={() => (editing = false)} class="oc-link focus-visible:outline-1 focus-visible:outline-accent">cancel</button>
      <button onclick={saveEdit} title="Save (ctrl+s)" class="text-accent hover:underline underline-offset-4 focus-visible:outline-1 focus-visible:outline-accent">save</button>
    {:else}
      {#if previewable}
        <button onclick={() => (view = 'preview')} class={[view === 'preview' ? 'text-dark-text' : 'oc-link', 'focus-visible:outline-1 focus-visible:outline-accent']}>preview</button>
        <button onclick={() => (view = 'source')} class={[view === 'source' ? 'text-dark-text' : 'oc-link', 'focus-visible:outline-1 focus-visible:outline-accent']}>source</button>
      {/if}
      <span class="flex-1"></span>
      <button onclick={startEdit} disabled={version !== total || readonly} title={readonly ? readonlyReason : version !== total ? 'Only the latest version can be edited' : 'Edit; the change is sent with your next message'} class="oc-link inline-flex items-center gap-1 disabled:opacity-30 focus-visible:outline-1 focus-visible:outline-accent"><Pencil size={12} />edit</button>
      <button onclick={copy} class="oc-link inline-flex items-center gap-1 focus-visible:outline-1 focus-visible:outline-accent"><Copy size={12} />copy</button>
      <button onclick={download} class="oc-link inline-flex items-center gap-1 focus-visible:outline-1 focus-visible:outline-accent"><Download size={12} />download</button>
    {/if}
  </div>

  <div class="min-h-0 flex-1 overflow-auto">
    {#if editing}
      <!-- svelte-ignore a11y_autofocus -->
      <textarea
        bind:value={draft}
        autofocus
        spellcheck="false"
        aria-label="Artifact content"
        class="h-full w-full resize-none bg-dark-base p-4 font-mono text-xs leading-relaxed text-dark-text outline-none"
      ></textarea>
    {:else if view === 'source' || !previewable}
      <pre class="m-0 min-h-full p-4 text-xs leading-relaxed"><code class="hljs">{@html highlightCode(current.content, current.type === 'code' ? current.language : current.type === 'svg' ? 'xml' : current.type === 'html' ? 'xml' : current.type === 'markdown' ? 'markdown' : 'plaintext')}</code></pre>
    {:else if current.type === 'html'}
      {#key current.content}
        <iframe
          title={current.title}
          srcdoc={current.content}
          sandbox="allow-scripts allow-forms allow-modals allow-popups allow-downloads"
          referrerpolicy="no-referrer"
          class="block h-full w-full border-0 bg-white"
        ></iframe>
      {/key}
    {:else if current.type === 'svg'}
      <iframe title={current.title} srcdoc={svgPreviewDocument(current.content)} sandbox="" referrerpolicy="no-referrer" class="block h-full w-full border-0 bg-white"></iframe>
    {:else if current.type === 'mermaid'}
      {#key current.content}
        <div class="p-4"><Markdown source={'```mermaid\n' + current.content + '\n```'} /></div>
      {/key}
    {:else}
      <div class="mx-auto max-w-[90ch] p-4 text-dark-text"><Markdown source={current.content} enhance /></div>
    {/if}
  </div>
</section>
