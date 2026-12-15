/**
 * Personal providers that run inside a Developer Space: AT sends their
 * requests into the space, so the base URL is the model server's address on
 * the space's own loopback. The server applies the same rules
 * (internal/server/developer-provider.go); these only explain them early.
 */

export interface DeveloperProviderContext {
  type: string;
  /** OAuth-style auth types (copilot, chatgpt) never run in a space. */
  authType: string;
  /** Workspace and shared providers cannot run in a space. */
  personal: boolean;
  featureOn: boolean;
}

export function developerProviderAvailable(c: DeveloperProviderContext): boolean {
  return c.featureOn && c.personal && c.type === 'openai' && !c.authType;
}

/** Why a base URL cannot be reached inside the space, or '' when it can. */
export function developerProviderURLProblem(raw: string): string {
  const value = raw.trim();
  if (!value) return 'Set Base URL to the model server inside the space, e.g. http://127.0.0.1:11434/v1/chat/completions.';
  let url: URL;
  try { url = new URL(value); } catch { return 'Base URL is not a valid URL.'; }
  if (url.protocol !== 'http:') return 'Use http:// — the request never leaves the space, so there is no TLS.';
  if (url.username || url.password) return 'Base URL must not carry credentials; use the API key field.';
  const host = url.hostname.replace(/^\[|\]$/g, '').toLowerCase();
  if (!['127.0.0.1', 'localhost', '::1'].includes(host)) return 'Base URL must point at 127.0.0.1 or localhost inside the space.';
  if (!url.port) return 'Base URL must name the port the model server listens on.';
  return '';
}
