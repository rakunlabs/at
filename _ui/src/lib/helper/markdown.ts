import { Marked } from 'marked';
import hljs from 'highlight.js/lib/core';
import katex from 'katex';
import mermaid from 'mermaid';

// ─── Register highlight.js languages ───

import bash from 'highlight.js/lib/languages/bash';
import css from 'highlight.js/lib/languages/css';
import diff from 'highlight.js/lib/languages/diff';
import dockerfile from 'highlight.js/lib/languages/dockerfile';
import go from 'highlight.js/lib/languages/go';
import graphql from 'highlight.js/lib/languages/graphql';
import ini from 'highlight.js/lib/languages/ini';
import java from 'highlight.js/lib/languages/java';
import javascript from 'highlight.js/lib/languages/javascript';
import json from 'highlight.js/lib/languages/json';
import kotlin from 'highlight.js/lib/languages/kotlin';
import makefile from 'highlight.js/lib/languages/makefile';
import markdown from 'highlight.js/lib/languages/markdown';
import nginx from 'highlight.js/lib/languages/nginx';
import php from 'highlight.js/lib/languages/php';
import plaintext from 'highlight.js/lib/languages/plaintext';
import python from 'highlight.js/lib/languages/python';
import ruby from 'highlight.js/lib/languages/ruby';
import rust from 'highlight.js/lib/languages/rust';
import scss from 'highlight.js/lib/languages/scss';
import shell from 'highlight.js/lib/languages/shell';
import sql from 'highlight.js/lib/languages/sql';
import swift from 'highlight.js/lib/languages/swift';
import typescript from 'highlight.js/lib/languages/typescript';
import xml from 'highlight.js/lib/languages/xml';
import yaml from 'highlight.js/lib/languages/yaml';

hljs.registerLanguage('bash', bash);
hljs.registerLanguage('css', css);
hljs.registerLanguage('diff', diff);
hljs.registerLanguage('dockerfile', dockerfile);
hljs.registerLanguage('go', go);
hljs.registerLanguage('graphql', graphql);
hljs.registerLanguage('ini', ini);
hljs.registerLanguage('java', java);
hljs.registerLanguage('javascript', javascript);
hljs.registerLanguage('json', json);
hljs.registerLanguage('kotlin', kotlin);
hljs.registerLanguage('makefile', makefile);
hljs.registerLanguage('markdown', markdown);
hljs.registerLanguage('nginx', nginx);
hljs.registerLanguage('php', php);
hljs.registerLanguage('plaintext', plaintext);
hljs.registerLanguage('python', python);
hljs.registerLanguage('ruby', ruby);
hljs.registerLanguage('rust', rust);
hljs.registerLanguage('scss', scss);
hljs.registerLanguage('shell', shell);
hljs.registerLanguage('sql', sql);
hljs.registerLanguage('swift', swift);
hljs.registerLanguage('typescript', typescript);
hljs.registerLanguage('xml', xml);
hljs.registerLanguage('yaml', yaml);

// Common aliases
hljs.registerAliases(['sh', 'zsh'], { languageName: 'bash' });
hljs.registerAliases(['js', 'jsx'], { languageName: 'javascript' });
hljs.registerAliases(['ts', 'tsx'], { languageName: 'typescript' });
hljs.registerAliases(['py'], { languageName: 'python' });
hljs.registerAliases(['rb'], { languageName: 'ruby' });
hljs.registerAliases(['rs'], { languageName: 'rust' });
hljs.registerAliases(['html', 'svelte', 'vue'], { languageName: 'xml' });
hljs.registerAliases(['yml'], { languageName: 'yaml' });
hljs.registerAliases(['toml', 'env', 'properties', 'cfg'], { languageName: 'ini' });
hljs.registerAliases(['text', 'txt'], { languageName: 'plaintext' });
hljs.registerAliases(['jsonc', 'json5'], { languageName: 'json' });
hljs.registerAliases(['golang'], { languageName: 'go' });

// ─── Mermaid Init ───

let mermaidInitialized = false;

function ensureMermaidInit() {
  if (mermaidInitialized) return;
  mermaidInitialized = true;
  mermaid.initialize({
    startOnLoad: false,
    theme: 'dark',
    // Diagrams come from model output: no scripts, click handlers or raw HTML labels.
    securityLevel: 'strict',
    fontFamily: 'inherit',
  });
}

// ─── KaTeX Helpers ───

/**
 * Render a LaTeX string to HTML via KaTeX.
 * Returns the original string wrapped in a <code> on failure.
 */
function renderKatex(tex: string, displayMode: boolean): string {
  try {
    return katex.renderToString(tex, {
      displayMode,
      throwOnError: false,
      output: 'html',
    });
  } catch {
    const escaped = tex.replace(/</g, '&lt;').replace(/>/g, '&gt;');
    return displayMode
      ? `<pre><code>${escaped}</code></pre>`
      : `<code>${escaped}</code>`;
  }
}

// ─── Marked Extensions ───

/**
 * Extension: block-level math ($$...$$).
 * Must be registered before inline math so $$ is consumed first.
 */
const blockMathExtension = {
  name: 'blockMath',
  level: 'block' as const,
  start(src: string) {
    return src.indexOf('$$');
  },
  tokenizer(src: string) {
    const match = src.match(/^\$\$([\s\S]+?)\$\$/);
    if (match) {
      return {
        type: 'blockMath',
        raw: match[0],
        text: match[1].trim(),
      };
    }
  },
  renderer(token: { text: string }) {
    return `<div class="katex-display">${renderKatex(token.text, true)}</div>\n`;
  },
};

/**
 * Extension: inline math ($...$).
 * Avoids matching $$ (handled by block math) and currency like $10.
 */
const inlineMathExtension = {
  name: 'inlineMath',
  level: 'inline' as const,
  start(src: string) {
    const idx = src.indexOf('$');
    // Skip if it's $$ (block math) or followed by a digit (currency)
    if (idx >= 0 && src[idx + 1] !== '$' && !/\d/.test(src[idx + 1] || '')) {
      return idx;
    }
    return -1;
  },
  tokenizer(src: string) {
    // Match $...$ but not $$, and not $ followed by space or digit at start
    const match = src.match(/^\$([^\s$](?:[^$]*?[^\s$])?)\$/);
    if (match) {
      return {
        type: 'inlineMath',
        raw: match[0],
        text: match[1],
      };
    }
  },
  renderer(token: { text: string }) {
    return renderKatex(token.text, false);
  },
};

// ─── Marked Instance ───

const marked = new Marked();

marked.use({
  extensions: [blockMathExtension, inlineMathExtension],
  renderer: {
    code({ text, lang }) {
      // Mermaid blocks: wrap in a special container for post-processing
      if (lang === 'mermaid') {
        const escaped = text.replace(/</g, '&lt;').replace(/>/g, '&gt;');
        return `<pre class="mermaid-pending" data-mermaid-source="${encodeURIComponent(text)}"><code class="language-mermaid">${escaped}</code></pre>\n`;
      }

      // Syntax highlighting via highlight.js
      if (lang && hljs.getLanguage(lang)) {
        const highlighted = hljs.highlight(text, { language: lang, ignoreIllegals: true }).value;
        return `<pre><code class="hljs language-${lang}">${highlighted}</code></pre>\n`;
      }

      // Auto-detect fallback
      const escaped = text.replace(/</g, '&lt;').replace(/>/g, '&gt;');
      return `<pre><code>${escaped}</code></pre>\n`;
    },
    // Wrap every GFM table in a horizontally-scrollable container so wide
    // columns don't blow out the chat bubble width, and emit proper
    // <thead>/<tbody> for styling.
    table(token: { header: any[]; rows: any[][] }) {
      // `this` is the Renderer instance (bound by marked). `this.parser`
      // gives access to parseInline for cell content.
      // eslint-disable-next-line @typescript-eslint/no-this-alias
      const self: any = this;
      let thead = '<thead><tr>';
      for (const cell of token.header) {
        const align = cell.align ? ` style="text-align:${cell.align}"` : '';
        thead += `<th${align}>${self.parser.parseInline(cell.tokens)}</th>`;
      }
      thead += '</tr></thead>';

      let tbody = '<tbody>';
      for (const row of token.rows) {
        tbody += '<tr>';
        for (const cell of row) {
          const align = cell.align ? ` style="text-align:${cell.align}"` : '';
          tbody += `<td${align}>${self.parser.parseInline(cell.tokens)}</td>`;
        }
        tbody += '</tr>';
      }
      tbody += '</tbody>';

      return `<div class="table-wrapper"><table>${thead}${tbody}</table></div>\n`;
    },
  },
  gfm: true,
  breaks: false,
});

// ─── Public API ───

/**
 * Render markdown string to HTML.
 * Synchronous — mermaid diagrams are left as placeholders
 * and rendered in the DOM by the `renderMarkdown` Svelte action.
 */
export function md(source: string): string {
  if (!source) return '';
  return marked.parse(source, { async: false }) as string;
}

/**
 * Highlight an arbitrary code string as HTML using highlight.js.
 * Use `@html` to inject the result inside `<code class="hljs language-xxx">`.
 * Falls back to HTML-escaped plain text if the language is unknown.
 */
export function highlightCode(source: string, lang: string): string {
  if (lang && hljs.getLanguage(lang)) {
    try {
      return hljs.highlight(source, { language: lang, ignoreIllegals: true }).value;
    } catch {
      // fall through to escaped plain text
    }
  }
  return source.replace(/&/g, '&amp;').replace(/</g, '&lt;').replace(/>/g, '&gt;');
}

// ─── Mermaid Post-Processing (Svelte Action) ───

let renderCounter = 0;

/** Process all pending mermaid blocks inside a container element. */
async function processMermaidBlocks(node: HTMLElement) {
  ensureMermaidInit();

  const blocks = node.querySelectorAll<HTMLPreElement>('pre.mermaid-pending');

  for (const pre of blocks) {
    // Skip already-rendered blocks
    if (pre.dataset.mermaidRendered === 'true') continue;

    const source = decodeURIComponent(pre.dataset.mermaidSource || '').trim();
    if (!source) continue;

    // Validate before rendering — skip incomplete diagrams (still streaming)
    try {
      await mermaid.parse(source);
    } catch {
      continue;
    }

    try {
      const id = `mermaid-${++renderCounter}`;
      const { svg } = await mermaid.render(id, source);

      const wrapper = document.createElement('div');
      wrapper.className = 'mermaid-diagram my-2 overflow-x-auto';
      wrapper.innerHTML = svg;
      wrapper.dataset.mermaidRendered = 'true';
      wrapper.dataset.mermaidSource = source;

      pre.replaceWith(wrapper);
    } catch {
      pre.dataset.mermaidRendered = 'error';
    }
  }
}

/**
 * Svelte action that post-processes rendered markdown HTML:
 * - Renders mermaid diagram placeholders into SVGs
 * - Watches for DOM mutations (streaming content) and re-processes
 *
 * Usage:
 *   <div class="markdown-body" use:renderMarkdown>{@html md(text)}</div>
 */
export function renderMarkdown(node: HTMLElement) {
  let timer: ReturnType<typeof setTimeout> | null = null;

  function scheduleProcess() {
    if (timer) clearTimeout(timer);
    timer = setTimeout(() => {
      timer = null;
      processMermaidBlocks(node);
    }, 300);
  }

  // Initial render
  scheduleProcess();

  // Watch for content changes (streaming appends text incrementally)
  const observer = new MutationObserver(() => {
    scheduleProcess();
  });

  observer.observe(node, {
    childList: true,
    subtree: true,
    characterData: true,
  });

  return {
    destroy() {
      observer.disconnect();
      if (timer) clearTimeout(timer);
    },
  };
}

// ─── Code block copy buttons ───

/** Copies text, falling back to execCommand where the Clipboard API is
 * missing (AT reached over plain HTTP on a LAN is not a secure context). */
export async function copyText(text: string): Promise<boolean> {
  try {
    if (navigator.clipboard?.writeText) {
      await navigator.clipboard.writeText(text);
      return true;
    }
  } catch { /* fall through to the legacy path */ }
  const area = document.createElement('textarea');
  area.value = text;
  area.setAttribute('readonly', '');
  area.style.position = 'fixed';
  area.style.opacity = '0';
  document.body.appendChild(area);
  area.select();
  try { return document.execCommand('copy'); } catch { return false; } finally { area.remove(); }
}

const svgAttrs = 'xmlns="http://www.w3.org/2000/svg" width="14" height="14" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="2" stroke-linecap="round" stroke-linejoin="round" aria-hidden="true"';
const COPY_ICON = `<svg ${svgAttrs}><rect x="9" y="9" width="13" height="13" rx="2"/><path d="M5 15H4a2 2 0 0 1-2-2V4a2 2 0 0 1 2-2h9a2 2 0 0 1 2 2v1"/></svg>`;
const CHECK_ICON = `<svg ${svgAttrs}><path d="M20 6 9 17l-5-5"/></svg>`;
const FAIL_ICON = `<svg ${svgAttrs}><path d="M18 6 6 18M6 6l12 12"/></svg>`;

/** Keeps the absolutely positioned overlays (copy button, language label)
 * pinned to the visible corner while the <pre> scrolls: absolute children
 * of a scroll container otherwise move with its content. */
function pinOverlays(pre: HTMLElement) {
  if (pre.dataset.overlayPinned === 'true') return;
  pre.dataset.overlayPinned = 'true';
  pre.addEventListener('scroll', () => {
    const t = `translate(${pre.scrollLeft}px, ${pre.scrollTop}px)`;
    for (const el of pre.querySelectorAll<HTMLElement>(':scope > .md-pre-copy, :scope > .md-pre-lang')) {
      el.style.transform = t;
    }
  }, { passive: true });
}

function codeCopyButton(pre: HTMLElement, code: HTMLElement): HTMLButtonElement {
  const btn = document.createElement('button');
  btn.type = 'button';
  btn.className = 'md-pre-copy';
  btn.innerHTML = COPY_ICON;
  btn.title = 'Copy';
  btn.setAttribute('aria-label', 'Copy code');
  let reset: ReturnType<typeof setTimeout> | null = null;
  btn.addEventListener('click', async (e) => {
    e.preventDefault();
    e.stopPropagation();
    const ok = await copyText(code.textContent ?? '');
    btn.innerHTML = ok ? CHECK_ICON : FAIL_ICON;
    btn.setAttribute('aria-label', ok ? 'Copied' : 'Copy failed');
    btn.classList.toggle('copied', ok);
    btn.classList.toggle('failed', !ok);
    if (reset) clearTimeout(reset);
    reset = setTimeout(() => {
      reset = null;
      btn.innerHTML = COPY_ICON;
      btn.setAttribute('aria-label', 'Copy code');
      btn.classList.remove('copied', 'failed');
    }, 1500);
  });
  pinOverlays(pre);
  return btn;
}

/**
 * Adds a Copy button to every code block (<pre><code>) under node, for
 * surfaces that render Markdown without the full enhanceMarkdown treatment
 * (chat transcripts). Idempotent; follows streamed content.
 */
export function codeCopyButtons(node: HTMLElement) {
  let timer: ReturnType<typeof setTimeout> | null = null;
  function run() {
    for (const pre of node.querySelectorAll<HTMLPreElement>('pre')) {
      if (pre.dataset.enhanced === 'true' || pre.querySelector(':scope > .md-pre-copy')) continue;
      if (pre.classList.contains('mermaid-pending')) continue;
      const code = pre.querySelector('code');
      if (!code) continue;
      pre.classList.add('md-pre-copyable');
      pre.appendChild(codeCopyButton(pre, code));
    }
  }
  run();
  const observer = new MutationObserver(() => {
    if (timer) clearTimeout(timer);
    timer = setTimeout(() => { timer = null; run(); }, 50);
  });
  observer.observe(node, { childList: true, subtree: true });
  return {
    destroy() {
      observer.disconnect();
      if (timer) clearTimeout(timer);
    },
  };
}

// ─── Enhance Action: copy buttons + table wrappers ───

/**
 * Post-processes rendered markdown HTML to decorate code blocks and tables:
 *   1. Adds a "Copy" button + language label to every <pre> code block.
 *   2. Ensures every <table> is wrapped in a horizontally-scrollable div,
 *      reusing the `.table-wrapper` emitted by the renderer when present.
 * Idempotent (safe to re-run on live-typing preview or streaming content).
 *
 * Usage:
 *   <div class="markdown-body" use:renderMarkdown use:enhanceMarkdown>...
 */
export function enhanceMarkdown(node: HTMLElement) {
  let timer: ReturnType<typeof setTimeout> | null = null;

  function enhanceCodeBlocks() {
    const pres = node.querySelectorAll<HTMLPreElement>('pre');
    for (const pre of pres) {
      if (pre.dataset.enhanced === 'true') continue;
      if (pre.classList.contains('mermaid-pending')) continue;
      pre.dataset.enhanced = 'true';

      const code = pre.querySelector('code');
      if (!code) continue;

      // Extract language from "language-xxx" class
      const langMatch = code.className.match(/language-([\w-]+)/);
      const lang = langMatch ? langMatch[1] : '';

      pre.classList.add('md-pre');

      // Language label (top-left)
      if (lang && lang !== 'plaintext' && lang !== 'text') {
        const label = document.createElement('span');
        label.className = 'md-pre-lang';
        label.textContent = lang;
        pre.appendChild(label);
      }

      // Copy button (top-right)
      pre.appendChild(codeCopyButton(pre, code));
    }
  }

  function enhanceTables() {
    const tables = node.querySelectorAll<HTMLTableElement>('table');
    for (const table of tables) {
      const parent = table.parentElement;
      if (!parent) continue;
      if (parent.classList.contains('table-wrapper')) continue;
      const wrapper = document.createElement('div');
      wrapper.className = 'table-wrapper';
      parent.insertBefore(wrapper, table);
      wrapper.appendChild(table);
    }
  }

  function run() {
    enhanceCodeBlocks();
    enhanceTables();
  }

  function schedule() {
    if (timer) clearTimeout(timer);
    timer = setTimeout(() => {
      timer = null;
      run();
    }, 50);
  }

  run();

  const observer = new MutationObserver(schedule);
  observer.observe(node, {
    childList: true,
    subtree: true,
    characterData: true,
  });

  return {
    destroy() {
      observer.disconnect();
      if (timer) clearTimeout(timer);
    },
  };
}
