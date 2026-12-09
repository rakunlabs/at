// Artifacts are documents a model writes next to the conversation (a page, an
// SVG, a diagram, a document, a code file) and the reader can preview, edit
// and download. They have no storage of their own: every version is either an
// `artifact_create` / `artifact_update` tool call or an edit marker in a user
// message, so the panel is rebuilt from the transcript and works unchanged
// after reloads, forks, shares and imports.
//
// The executor and the transcript rebuild share `applyArtifactCall`, so what
// the panel shows is exactly what the tool reported to the model.

export type ArtifactType = 'html' | 'svg' | 'mermaid' | 'markdown' | 'code';

export const ARTIFACT_TYPES: ArtifactType[] = ['html', 'svg', 'mermaid', 'markdown', 'code'];
export const ARTIFACT_TOOL_NAMES = ['artifact_create', 'artifact_update', 'artifact_read'];
export const ARTIFACT_MAX_BYTES = 512 * 1024;
const ID_PATTERN = /^[a-z0-9][a-z0-9-]{0,47}$/;

export interface ArtifactVersion {
  title: string;
  type: ArtifactType;
  language: string;
  content: string;
  source: 'model' | 'user';
}

export interface Artifact {
  id: string;
  versions: ArtifactVersion[];
}

export type ArtifactState = Map<string, Artifact>;

export function isArtifactTool(name: string): boolean {
  return ARTIFACT_TOOL_NAMES.includes(name);
}

export function latestVersion(artifact: Artifact): ArtifactVersion {
  return artifact.versions[artifact.versions.length - 1];
}

export function artifactSlug(title: string): string {
  const slug = title
    .normalize('NFKD')
    .replace(/[\u0300-\u036f]/g, '')
    .toLowerCase()
    .replace(/ı/g, 'i')
    .replace(/[^a-z0-9]+/g, '-')
    .replace(/^-+|-+$/g, '')
    .slice(0, 40)
    .replace(/-+$/g, '');
  return slug || 'artifact';
}

function uniqueId(state: ArtifactState, base: string): string {
  if (!state.has(base)) return base;
  for (let n = 2; ; n++) {
    const id = `${base.slice(0, 44)}-${n}`;
    if (!state.has(id)) return id;
  }
}

function byteLength(text: string): number {
  return new TextEncoder().encode(text).length;
}

function cloneState(state: ArtifactState): ArtifactState {
  const next: ArtifactState = new Map();
  for (const [id, a] of state) next.set(id, { id, versions: [...a.versions] });
  return next;
}

export interface ArtifactCallResult {
  /** The state after the call; unchanged on errors and reads. */
  state: ArtifactState;
  /** The tool result returned to the model. Errors start with "Error:". */
  result: string;
  /** The artifact the call created, changed or read. */
  id?: string;
}

function fail(state: ArtifactState, message: string): ArtifactCallResult {
  return { state, result: `Error: ${message}` };
}

/**
 * Apply one artifact tool call. Pure: the caller keeps the returned state.
 */
export function applyArtifactCall(state: ArtifactState, name: string, args: Record<string, any>): ArtifactCallResult {
  switch (name) {
    case 'artifact_create': {
      const title = typeof args.title === 'string' ? args.title.trim() : '';
      if (!title) return fail(state, 'title is required');
      const type = args.type as ArtifactType;
      if (!ARTIFACT_TYPES.includes(type)) return fail(state, `type must be one of ${ARTIFACT_TYPES.join(', ')}`);
      if (typeof args.content !== 'string' || !args.content) return fail(state, 'content is required');
      if (byteLength(args.content) > ARTIFACT_MAX_BYTES) return fail(state, `content is larger than ${ARTIFACT_MAX_BYTES / 1024} KiB`);
      let id: string;
      if (typeof args.id === 'string' && args.id) {
        if (!ID_PATTERN.test(args.id)) return fail(state, 'id must be lowercase letters, digits and dashes (max 48)');
        if (state.has(args.id)) return fail(state, `artifact "${args.id}" already exists; use artifact_update to change it`);
        id = args.id;
      } else {
        id = uniqueId(state, artifactSlug(title));
      }
      const next = cloneState(state);
      next.set(id, {
        id,
        versions: [{ title, type, language: type === 'code' && typeof args.language === 'string' ? args.language : '', content: args.content, source: 'model' }],
      });
      return { state: next, id, result: JSON.stringify({ id, version: 1, title }) };
    }
    case 'artifact_update': {
      const id = typeof args.id === 'string' ? args.id : '';
      const artifact = state.get(id);
      if (!artifact) return fail(state, `no artifact "${id}"${state.size ? `; existing: ${[...state.keys()].join(', ')}` : ''}`);
      const current = latestVersion(artifact);
      const hasContent = typeof args.content === 'string';
      const edits = Array.isArray(args.edits) ? args.edits : null;
      if (hasContent === !!edits) return fail(state, 'pass either content (full replacement) or edits, not both');
      let content = current.content;
      if (hasContent) {
        content = args.content;
      } else {
        if (edits!.length === 0) return fail(state, 'edits is empty');
        for (const [n, edit] of edits!.entries()) {
          const oldText = edit?.old_text;
          const newText = edit?.new_text;
          if (typeof oldText !== 'string' || !oldText || typeof newText !== 'string') return fail(state, `edit ${n + 1} needs old_text and new_text`);
          const at = content.indexOf(oldText);
          if (at < 0) return fail(state, `edit ${n + 1}: old_text was not found; read the artifact and copy the text exactly`);
          if (content.indexOf(oldText, at + 1) >= 0) return fail(state, `edit ${n + 1}: old_text occurs more than once; include more surrounding text`);
          content = content.slice(0, at) + newText + content.slice(at + oldText.length);
        }
      }
      if (!content) return fail(state, 'content would be empty');
      if (byteLength(content) > ARTIFACT_MAX_BYTES) return fail(state, `content is larger than ${ARTIFACT_MAX_BYTES / 1024} KiB`);
      const title = typeof args.title === 'string' && args.title.trim() ? args.title.trim() : current.title;
      const next = cloneState(state);
      next.get(id)!.versions.push({ ...current, title, content, source: 'model' });
      const version = next.get(id)!.versions.length;
      return { state: next, id, result: JSON.stringify({ id, version }) };
    }
    case 'artifact_read': {
      const id = typeof args.id === 'string' ? args.id : '';
      if (!id) {
        return {
          state,
          result: JSON.stringify({
            artifacts: [...state.values()].map(a => {
              const v = latestVersion(a);
              return { id: a.id, title: v.title, type: v.type, versions: a.versions.length };
            }),
          }),
        };
      }
      const artifact = state.get(id);
      if (!artifact) return fail(state, `no artifact "${id}"`);
      const index = typeof args.version === 'number' ? Math.floor(args.version) : artifact.versions.length;
      const v = artifact.versions[index - 1];
      if (!v) return fail(state, `artifact "${id}" has versions 1..${artifact.versions.length}`);
      return {
        state,
        id,
        result: JSON.stringify({ id, version: index, latest: artifact.versions.length, title: v.title, type: v.type, language: v.language || undefined, edited_by_user: v.source === 'user' || undefined, content: v.content }),
      };
    }
  }
  return fail(state, `unknown artifact tool "${name}"`);
}

// ─── User edits ───

const EDIT_OPEN = '<at-artifact-edit';
const EDIT_CLOSE = '</at-artifact-edit>';
const EDIT_PATTERN = /<at-artifact-edit id="([a-z0-9-]{1,48})">\n([\s\S]*?)\n<\/at-artifact-edit>\n?/g;

export interface ArtifactEdit {
  id: string;
  content: string;
}

/**
 * The text a reader's canvas edit is sent as. The model reads it as plain
 * text, so it learns about the change with the next message.
 */
export function encodeArtifactEdit(edit: ArtifactEdit): string {
  const body = edit.content.replaceAll(EDIT_CLOSE, '<\\/at-artifact-edit>');
  return `${EDIT_OPEN} id="${edit.id}">\n${body}\n${EDIT_CLOSE}\n`;
}

/** Split a user message into its visible text and the edits it carries. */
export function splitArtifactEdits(text: string): { text: string; edits: ArtifactEdit[] } {
  if (!text.includes(EDIT_OPEN)) return { text, edits: [] };
  const edits: ArtifactEdit[] = [];
  const rest = text.replace(EDIT_PATTERN, (_, id: string, body: string) => {
    edits.push({ id, content: body.replaceAll('<\\/at-artifact-edit>', EDIT_CLOSE) });
    return '';
  });
  return { text: rest.trim(), edits };
}

export function artifactEditPreamble(edits: ArtifactEdit[]): string {
  if (!edits.length) return '';
  const names = edits.map(e => `"${e.id}"`).join(', ');
  return `I edited artifact ${names} in the canvas. The block below is the new full content; build on it.\n${edits.map(encodeArtifactEdit).join('')}\n`;
}

/** A user message's text as shown to people: edit blocks and their preamble removed. */
export function visibleUserText(text: string): { text: string; edits: ArtifactEdit[] } {
  const split = splitArtifactEdits(text);
  if (!split.edits.length) return { text, edits: [] };
  return { text: split.text.replace(/^I edited artifact .*? in the canvas\..*(\n+|$)/, ''), edits: split.edits };
}

// ─── Transcript rebuild ───

interface TranscriptMessage {
  role: string;
  content?: unknown;
  tool_calls?: Array<{ id: string; function: { name: string; arguments: string } }>;
  tool_call_id?: string;
}

function messageText(content: unknown): string {
  if (typeof content === 'string') return content;
  if (Array.isArray(content)) return content.map((p: any) => (p?.type === 'text' && typeof p.text === 'string' ? p.text : '')).join('');
  return '';
}

function applyUserEdit(state: ArtifactState, edit: ArtifactEdit): ArtifactState {
  const artifact = state.get(edit.id);
  if (!artifact || !edit.content) return state;
  const next = cloneState(state);
  next.get(edit.id)!.versions.push({ ...latestVersion(artifact), content: edit.content, source: 'user' });
  return next;
}

/**
 * Every artifact in the loaded transcript, in creation order. Calls without
 * a result (interrupted, still running) and failed calls changed nothing.
 */
export function collectArtifacts(messages: TranscriptMessage[], pendingEdits: ArtifactEdit[] = []): ArtifactState {
  const results = new Map<string, string>();
  for (const m of messages) {
    if (m.role === 'tool' && m.tool_call_id) results.set(m.tool_call_id, messageText(m.content));
  }
  let state: ArtifactState = new Map();
  for (const m of messages) {
    if (m.role === 'user') {
      for (const edit of splitArtifactEdits(messageText(m.content)).edits) state = applyUserEdit(state, edit);
      continue;
    }
    if (m.role !== 'assistant' || !m.tool_calls?.length) continue;
    for (const call of m.tool_calls) {
      const name = call.function?.name;
      if (name !== 'artifact_create' && name !== 'artifact_update') continue;
      const result = results.get(call.id);
      if (result === undefined || result.startsWith('Error')) continue;
      let args: Record<string, any>;
      try {
        args = JSON.parse(call.function.arguments || '{}') ?? {};
      } catch {
        continue;
      }
      // The model may have named the artifact itself or received a generated
      // id; the result is authoritative for which one it was.
      if (name === 'artifact_create' && !args.id) {
        try {
          const id = JSON.parse(result)?.id;
          if (typeof id === 'string') args = { ...args, id };
        } catch { /* keep the generated id */ }
      }
      state = applyArtifactCall(state, name, args).state;
    }
  }
  for (const edit of pendingEdits) state = applyUserEdit(state, edit);
  return state;
}

/** The artifact a finished tool call refers to, for the inline card. */
export function artifactIdForCall(name: string, args: string, result: string | undefined): string {
  if (!isArtifactTool(name) || name === 'artifact_read' || !result || result.startsWith('Error')) return '';
  try {
    const id = JSON.parse(result)?.id;
    if (typeof id === 'string') return id;
  } catch { /* fall through */ }
  try {
    const id = JSON.parse(args || '{}')?.id;
    return typeof id === 'string' ? id : '';
  } catch {
    return '';
  }
}

// ─── Presentation ───

const EXTENSIONS: Record<string, string> = {
  javascript: 'js', typescript: 'ts', python: 'py', ruby: 'rb', rust: 'rs', golang: 'go', go: 'go',
  bash: 'sh', shell: 'sh', yaml: 'yaml', json: 'json', css: 'css', sql: 'sql', java: 'java', kotlin: 'kt',
  swift: 'swift', php: 'php', html: 'html', xml: 'xml', markdown: 'md', tsx: 'tsx', jsx: 'jsx',
};

export function artifactFileName(id: string, version: ArtifactVersion): string {
  switch (version.type) {
    case 'html': return `${id}.html`;
    case 'svg': return `${id}.svg`;
    case 'mermaid': return `${id}.mmd`;
    case 'markdown': return `${id}.md`;
    case 'code': return `${id}.${EXTENSIONS[version.language.toLowerCase()] ?? (/^[a-z0-9]{1,6}$/.test(version.language) ? version.language : 'txt')}`;
  }
}

export function artifactMimeType(type: ArtifactType): string {
  switch (type) {
    case 'html': return 'text/html';
    case 'svg': return 'image/svg+xml';
    case 'markdown': return 'text/markdown';
    default: return 'text/plain';
  }
}

/**
 * An SVG is shown in a document with scripts disabled (the iframe has an
 * empty sandbox), centred and scaled to the panel.
 */
export function svgPreviewDocument(svg: string): string {
  return `<!doctype html><html><head><meta charset="utf-8"><style>html,body{margin:0;height:100%;background:#fff}body{display:flex;align-items:center;justify-content:center}svg{max-width:100%;max-height:100%;height:auto}</style></head><body>${svg}</body></html>`;
}
