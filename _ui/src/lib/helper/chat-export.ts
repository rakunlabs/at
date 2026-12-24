import type { ChatMessage, ContentPart } from './chat';

export interface ExportEntry {
  message: ChatMessage;
  created_at?: string;
  model?: string;
  compaction?: boolean;
}

export interface ExportedChat { title: string; system_prompt?: string; entries: ExportEntry[] }

/** A code fence longer than any run of backticks in the text. */
function fenced(value: string, language = ''): string {
  const longest = Math.max(0, ...[...value.matchAll(/`+/g)].map(m => m[0].length));
  const fence = '`'.repeat(Math.max(3, longest + 1));
  return `${fence}${language}\n${value}\n${fence}`;
}

function partText(part: ContentPart): string {
  if (part.type === 'text') return part.text ?? '';
  return `[${part.type === 'image' || part.type === 'image_url' ? 'image' : 'file'}: ${part.name || part.file?.filename || 'attachment'}]`;
}

function contentText(content: ChatMessage['content']): string {
  return typeof content === 'string' ? content : (content ?? []).map(partText).filter(Boolean).join('\n\n');
}

function details(summary: string, body: string): string {
  const safe = summary.replace(/&/g, '&amp;').replace(/</g, '&lt;').replace(/>/g, '&gt;');
  return `<details>\n<summary>${safe}</summary>\n\n${body}\n\n</details>`;
}

/** The whole transcript as Markdown; tool calls are folded with their results. */
export function chatMarkdown(chat: ExportedChat): string {
  const out = [`# ${chat.title.replace(/\s+/g, ' ').trim() || 'Chat'}`];
  if (chat.system_prompt?.trim()) out.push(details('System prompt', fenced(chat.system_prompt.trim())));
  for (const { message, created_at, model, compaction } of chat.entries) {
    const body = contentText(message.content).trim();
    if (message.role === 'tool') {
      out.push(details('Tool result', fenced(body)));
      continue;
    }
    const info = [message.role === 'assistant' ? model : '', created_at].filter(Boolean).join(' · ');
    const role = compaction ? 'Summary' : message.role === 'user' ? 'User' : message.role === 'system' ? 'System' : 'Assistant';
    out.push(`## ${role}${info ? `\n\n_${info}_` : ''}`);
    if (body) out.push(body);
    for (const call of message.tool_calls ?? []) {
      let args = call.function.arguments || '{}';
      try { args = JSON.stringify(JSON.parse(args), null, 2); } catch { /* exported as written */ }
      out.push(details(`Tool: ${call.function.name}`, fenced(args, 'json')));
    }
  }
  return `${out.join('\n\n')}\n`;
}

export function chatJSON(chat: ExportedChat): string {
  return `${JSON.stringify({
    title: chat.title,
    ...(chat.system_prompt ? { system_prompt: chat.system_prompt } : {}),
    messages: chat.entries.map(({ message, created_at, model }) => ({
      ...message,
      ...(created_at ? { created_at } : {}),
      ...(message.role === 'assistant' && model ? { model } : {}),
    })),
  }, null, 2)}\n`;
}

export function chatExportName(title: string, extension: 'md' | 'json'): string {
  const base = title.normalize('NFC').replace(/[^\p{L}\p{N}]+/gu, '-').replace(/^-+|-+$/g, '').slice(0, 80);
  return `${base || 'chat'}.${extension}`;
}

export function downloadText(name: string, content: string): void {
  const url = URL.createObjectURL(new Blob([content], { type: 'text/plain;charset=utf-8' }));
  const anchor = document.createElement('a');
  anchor.href = url;
  anchor.download = name;
  anchor.click();
  setTimeout(() => URL.revokeObjectURL(url), 1000);
}
