/**
 * Rough token cost of text sent to a model, at ~4 characters per token.
 * Providers tokenize differently; this is a guide for comparing tools, not a count.
 */
export function estimateTokens(text: string): number {
  return Math.ceil(text.length / 4);
}

/** Estimated tokens one tool definition adds to every model call. */
export function estimateToolTokens(tool: { name: string; description?: string; parameters?: unknown; input_schema?: unknown }): number {
  return estimateTokens(JSON.stringify({ name: tool.name, description: tool.description || '', parameters: tool.parameters ?? tool.input_schema ?? {} }));
}

export function formatTokens(n: number): string {
  return n >= 1000 ? `${(n / 1000).toFixed(n >= 10000 ? 0 : 1)}k` : String(n);
}
