import { clipForCompaction } from './chat-commands';
import { createSerialQueue } from './serial-queue';

/**
 * Bytes one append request carries. Below the 1 MB default body limit of
 * common reverse proxies, and well below the server's own limits.
 */
export const TRANSCRIPT_BATCH_BYTES = 900_000;
/** A saved message is clipped to this size; the server refuses 1 MiB. */
export const TRANSCRIPT_MESSAGE_BYTES = 800_000;

export function jsonBytes(value: unknown): number {
  return new TextEncoder().encode(JSON.stringify(value) ?? '').length;
}

/**
 * Shortens an oversized message (usually a huge tool result) so it can be
 * saved. Refusing it would also hold back every message after it.
 */
export function fitTranscriptData(data: Record<string, any>, max = TRANSCRIPT_MESSAGE_BYTES): Record<string, any> {
  if (jsonBytes(data) <= max) return data;
  let out = data;
  for (let limit = max / 2; limit >= 500; limit /= 2) {
    const clip = (text: string) => clipForCompaction(text, Math.floor(limit));
    out = {
      ...data,
      content: typeof data.content === 'string' ? clip(data.content)
        : Array.isArray(data.content) ? data.content.map((p: any) => (typeof p?.text === 'string' ? { ...p, text: clip(p.text) } : p)) : data.content,
      ...(Array.isArray(data.tool_calls) ? {
        // Arguments must stay valid JSON, so they are replaced, not cut.
        tool_calls: data.tool_calls.map((c: any) => ((c?.function?.arguments?.length ?? 0) > limit
          ? { ...c, function: { ...c.function, arguments: JSON.stringify({ omitted: `${c.function.arguments.length} characters of arguments were too large to save` }) } } : c)),
      } : {}),
    };
    if (jsonBytes(out) <= max) break;
  }
  return out;
}

interface TranscriptWriter<Scope, Entry, Input, Stored> {
  current(scope: Scope): boolean;
  snapshot(scope: Scope): Entry[];
  prepare(entry: Entry): Promise<Input>;
  append(scope: Scope, inputs: Input[]): Promise<Stored[]>;
  adopt(entry: Entry, stored: Stored): void;
  busy(value: boolean): void;
  batchSize: number;
  /** Upper bound of one append's payload; a larger single entry goes alone. */
  batchBytes?: number;
}

/** Snapshot before uploads; serialize appends so queued retries cannot duplicate rows. */
export function createTranscriptWriter<Scope, Entry, Input, Stored>(options: TranscriptWriter<Scope, Entry, Input, Stored>) {
  const queue = createSerialQueue();
  return {
    write(scope: Scope) {
      return queue.run(async () => {
        if (!options.current(scope)) return;
        const entries = options.snapshot(scope);
        if (!entries.length) return;
        options.busy(true);
        try {
          const inputs: Input[] = [];
          for (const entry of entries) {
            if (!options.current(scope)) return;
            inputs.push(await options.prepare(entry));
          }
          const sizes = options.batchBytes ? inputs.map(jsonBytes) : [];
          for (let offset = 0; offset < inputs.length;) {
            if (!options.current(scope)) return;
            let end = offset + 1;
            let bytes = sizes[offset] ?? 0;
            while (end < inputs.length && end - offset < options.batchSize && bytes + (sizes[end] ?? 0) <= (options.batchBytes ?? Infinity)) bytes += sizes[end++] ?? 0;
            const start = offset;
            const stored = await options.append(scope, inputs.slice(start, end));
            if (!options.current(scope)) return;
            stored.forEach((row, index) => options.adopt(entries[start + index], row));
            offset = end;
          }
        } finally { options.busy(false); }
      });
    },
  };
}
