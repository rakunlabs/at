import { Marked } from 'marked';

// Memory notes are written by agents (and so, indirectly, by anything an agent
// read), so they render like safe-markdown.ts: raw HTML escaped, no images,
// only http(s) links. On top of that [[wikilinks]] become in-page links and
// #tags become tag filters, as in Obsidian.

const escape = (value: string) => value.replace(/&/g, '&amp;').replace(/</g, '&lt;').replace(/>/g, '&gt;').replace(/"/g, '&quot;').replace(/'/g, '&#39;');

/** Splits a [[target#heading|label]] link body into its parts. */
export function parseWikilink(inner: string): { target: string; label: string } {
  const bar = inner.indexOf('|');
  const ref = (bar >= 0 ? inner.slice(0, bar) : inner).trim();
  const label = bar >= 0 ? inner.slice(bar + 1).trim() : '';
  const cut = ref.search(/[#^]/);
  const target = (cut >= 0 ? ref.slice(0, cut) : ref).trim();
  return { target, label: label || ref.replace(/[#^]/, ' › ') };
}

const wikilink = {
  name: 'wikilink',
  level: 'inline' as const,
  start: (src: string) => src.indexOf('[['),
  tokenizer(src: string) {
    const m = /^!?\[\[([^\[\]\n]+)\]\]/.exec(src);
    if (!m) return undefined;
    return { type: 'wikilink', raw: m[0], ...parseWikilink(m[1]) };
  },
  renderer(token: any) {
    if (!token.target) return escape(token.label);
    return `<a href="#" class="memory-wikilink" data-memory-link="${escape(token.target)}">${escape(token.label)}</a>`;
  },
};

const tag = {
  name: 'memorytag',
  level: 'inline' as const,
  start(src: string) {
    const m = /(^|[\s(,])#[\p{L}_]/u.exec(src);
    return m ? m.index + m[1].length : undefined;
  },
  tokenizer(src: string) {
    const m = /^#([\p{L}_][\p{L}\p{N}_/-]*)/u.exec(src);
    if (!m) return undefined;
    return { type: 'memorytag', raw: m[0], tag: m[1].replace(/[/-]+$/, '') };
  },
  renderer(token: any) {
    return `<a href="#" class="memory-tag" data-memory-tag="${escape(token.tag)}">#${escape(token.tag)}</a>`;
  },
};

const renderer = new Marked({
  gfm: true,
  extensions: [wikilink, tag],
  renderer: {
    html: ({ text }) => escape(text),
    image: ({ text }) => escape(text),
    link({ href, tokens }) {
      const label = this.parser.parseInline(tokens);
      if (!/^https?:\/\//i.test(href) || /[\u0000-\u0020\u007f]/.test(href)) return label;
      return `<a href="${escape(href)}" target="_blank" rel="noopener noreferrer" referrerpolicy="no-referrer">${label}</a>`;
    },
  },
});

export function renderMemoryMarkdown(source: string): string {
  return renderer.parse(source, { async: false }) as string;
}

/** A folder tree from note names ("a/b/c"). */
export interface MemoryTreeNode {
  name: string;
  path: string;
  note?: string;
  children: MemoryTreeNode[];
}

export function memoryTree(names: string[]): MemoryTreeNode[] {
  const root: MemoryTreeNode = { name: '', path: '', children: [] };
  for (const name of names) {
    const parts = name.split('/');
    let node = root;
    parts.forEach((part, i) => {
      const leaf = i === parts.length - 1;
      const path = parts.slice(0, i + 1).join('/');
      let child = node.children.find(c => c.name === part && !!c.note === leaf);
      if (!child) {
        child = { name: part, path, children: [], ...(leaf ? { note: name } : {}) };
        node.children.push(child);
      }
      node = child;
    });
  }
  const sort = (nodes: MemoryTreeNode[]) => {
    nodes.sort((a, b) => (a.note ? 1 : 0) - (b.note ? 1 : 0) || a.name.localeCompare(b.name));
    nodes.forEach(n => sort(n.children));
  };
  sort(root.children);
  return root.children;
}
