<script lang="ts">
  import { onDestroy, untrack } from 'svelte';
  import { EditorView, keymap, drawSelection, highlightActiveLine, placeholder as placeholderExt } from '@codemirror/view';
  import { EditorState } from '@codemirror/state';
  import { defaultKeymap, indentWithTab, history, historyKeymap } from '@codemirror/commands';
  import { syntaxHighlighting, defaultHighlightStyle } from '@codemirror/language';
  import { searchKeymap, highlightSelectionMatches } from '@codemirror/search';
  import { markdown, markdownLanguage } from '@codemirror/lang-markdown';
  import { oneDark } from '@codemirror/theme-one-dark';

  // A Markdown editor with an optional live preview. The preview is rendered
  // by the caller (render), so each surface keeps its own sanitising rules.

  interface Props {
    /** Initial document. Changing it from outside replaces the document. */
    value: string;
    onchange: (value: string) => void;
    onsave?: () => void;
    onclose?: () => void;
    render: (source: string) => string;
    /** Clicks inside the preview (links, tags). */
    onpreviewclick?: (event: MouseEvent) => void;
    placeholder?: string;
    label?: string;
  }
  let { value, onchange, onsave, onclose, render, onpreviewclick, placeholder = '', label = 'Markdown' }: Props = $props();

  type Mode = 'edit' | 'split' | 'preview';
  const MODE_KEY = 'at.markdown-editor.mode';
  let mode = $state<Mode>(readMode());
  let current = $state(untrack(() => value));
  let host = $state<HTMLDivElement | null>(null);
  let view: EditorView | null = null;
  let applied = '';
  const html = $derived(mode === 'edit' ? '' : render(current));

  function readMode(): Mode {
    const saved = typeof localStorage === 'undefined' ? null : localStorage.getItem(MODE_KEY);
    return saved === 'edit' || saved === 'preview' || saved === 'split' ? saved : 'split';
  }

  function setMode(next: Mode) {
    mode = next;
    localStorage.setItem(MODE_KEY, next);
  }

  // Wraps the selection (or the word at the cursor) in a marker.
  function wrap(before: string, after = before): boolean {
    if (!view) return false;
    const { from, to } = view.state.selection.main;
    const text = view.state.sliceDoc(from, to);
    view.dispatch({
      changes: { from, to, insert: before + text + after },
      selection: { anchor: from + before.length, head: from + before.length + text.length },
    });
    view.focus();
    return true;
  }

  function linePrefix(prefix: string): boolean {
    if (!view) return false;
    const line = view.state.doc.lineAt(view.state.selection.main.head);
    view.dispatch({ changes: { from: line.from, insert: prefix } });
    view.focus();
    return true;
  }

  $effect(() => {
    if (!host || view) return;
    applied = value;
    view = new EditorView({
      parent: host,
      doc: value,
      extensions: [
        drawSelection(),
        highlightActiveLine(),
        history(),
        highlightSelectionMatches(),
        markdown({ base: markdownLanguage }),
        syntaxHighlighting(defaultHighlightStyle, { fallback: true }),
        EditorView.lineWrapping,
        placeholderExt(placeholder),
        keymap.of([
          { key: 'Mod-s', preventDefault: true, run: () => { onsave?.(); return true; } },
          { key: 'Mod-b', run: () => wrap('**') },
          { key: 'Mod-i', run: () => wrap('*') },
          { key: 'Mod-k', run: () => wrap('[[', ']]') },
          { key: 'Escape', run: () => { if (!onclose) return false; onclose(); return true; } },
          ...defaultKeymap, ...historyKeymap, ...searchKeymap, indentWithTab,
        ]),
        EditorView.updateListener.of(update => {
          if (update.docChanged) {
            applied = update.state.doc.toString();
            current = applied;
            onchange(applied);
          }
        }),
        EditorView.contentAttributes.of({ 'aria-label': label }),
        EditorView.theme({
          '&': { height: '100%', backgroundColor: 'var(--color-dark-base, #0f0d0d)' },
          '.cm-scroller': { overflow: 'auto', fontFamily: 'inherit', fontSize: '13px', lineHeight: '1.6' },
          '.cm-content': { padding: '12px 4px' },
          '.cm-gutters': { display: 'none' },
        }, { dark: true }),
        oneDark,
      ],
    });
    view.focus();
  });

  $effect(() => {
    const next = value;
    if (!view || next === applied) return;
    applied = next;
    current = next;
    view.dispatch({ changes: { from: 0, to: view.state.doc.length, insert: next } });
  });

  onDestroy(() => { view?.destroy(); view = null; });

  const toolClass = 'inline-flex h-6 min-w-6 items-center justify-center px-1.5 text-[11px] text-dark-text-secondary hover:bg-dark-elevated hover:text-dark-text';
  const modeClass = (active: boolean) => ['inline-flex h-6 items-center px-2 text-[11px]', active ? 'bg-dark-elevated text-dark-text' : 'text-dark-text-secondary hover:text-dark-text'];
</script>

<div class="flex h-full min-h-0 flex-col">
  <div class="flex shrink-0 flex-wrap items-center gap-0.5 border-b border-dark-border px-2 py-1">
    {#if mode !== 'preview'}
      <button type="button" class={toolClass} title="Bold (Ctrl+B)" onclick={() => wrap('**')}><b>B</b></button>
      <button type="button" class={toolClass} title="Italic (Ctrl+I)" onclick={() => wrap('*')}><i>I</i></button>
      <button type="button" class={toolClass} title="Heading" onclick={() => linePrefix('## ')}>H</button>
      <button type="button" class={toolClass} title="List item" onclick={() => linePrefix('- ')}>•</button>
      <button type="button" class={toolClass} title="Task" onclick={() => linePrefix('- [ ] ')}>☐</button>
      <button type="button" class={toolClass} title="Code" onclick={() => wrap('`')}>{'</>'}</button>
      <button type="button" class={toolClass} title="Link to a note (Ctrl+K)" onclick={() => wrap('[[', ']]')}>[[ ]]</button>
    {/if}
    <div class="ml-auto flex border border-dark-border" role="group" aria-label="Editor view">
      <button type="button" class={modeClass(mode === 'edit')} aria-pressed={mode === 'edit'} onclick={() => setMode('edit')}>Edit</button>
      <button type="button" class={[...modeClass(mode === 'split'), 'hidden lg:inline-flex']} aria-pressed={mode === 'split'} onclick={() => setMode('split')}>Split</button>
      <button type="button" class={modeClass(mode === 'preview')} aria-pressed={mode === 'preview'} onclick={() => setMode('preview')}>Preview</button>
    </div>
  </div>
  <div class="flex min-h-0 flex-1">
    <!-- Split falls back to the editor alone on narrow screens. -->
    <div bind:this={host} class={['min-h-0 min-w-0 overflow-hidden', mode === 'preview' ? 'hidden' : mode === 'split' ? 'w-full lg:w-1/2 lg:border-r lg:border-dark-border' : 'w-full']}></div>
    {#if mode !== 'edit'}
      <!-- svelte-ignore a11y_click_events_have_key_events, a11y_no_static_element_interactions -->
      <div class={[mode === 'split' ? 'hidden lg:block lg:w-1/2' : 'w-full', 'min-h-0 min-w-0 overflow-y-auto px-4 py-3']} onclick={(e) => onpreviewclick?.(e)}>
        {#if html}
          <div class="markdown-body memory-note text-sm">{@html html}</div>
        {:else}
          <p class="text-xs text-dark-text-muted">Nothing to preview.</p>
        {/if}
      </div>
    {/if}
  </div>
</div>
