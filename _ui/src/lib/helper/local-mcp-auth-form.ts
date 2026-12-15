import type { LocalMCPAuthConfig } from './local-mcp-oauth';

/** The editor's sign-in fields, as typed. */
export interface LocalMCPAuthForm {
  useOAuth: boolean;
  scopes: string;
  clientID: string;
  issuer: string;
}

/** Turns the editor fields into the stored auth block (undefined for headers). */
export function localMCPAuthFromForm(form: LocalMCPAuthForm): LocalMCPAuthConfig | undefined {
  if (!form.useOAuth) return undefined;
  const auth: LocalMCPAuthConfig = { type: 'oauth2' };
  const scopes = [...new Set(form.scopes.split(/[\s,]+/).filter(Boolean))];
  if (scopes.length) auth.scopes = scopes;
  if (form.clientID.trim()) auth.client_id = form.clientID.trim();
  if (form.issuer.trim()) auth.authorization_server = form.issuer.trim();
  return auth;
}

/** Mirrors service.normalizeLocalMCPAuth so the form explains before saving. */
export function localMCPAuthProblem(auth: LocalMCPAuthConfig | undefined, headers: Record<string, string>): string {
  if (!auth) return '';
  if (Object.keys(headers).some(k => k.trim().toLowerCase() === 'authorization')) {
    return 'Remove the Authorization header to sign in with OAuth.';
  }
  if (auth.authorization_server) {
    try {
      const u = new URL(auth.authorization_server);
      if (u.protocol !== 'https:' && u.protocol !== 'http:') return 'The issuer must be an http(s) URL.';
      if (u.username || u.password) return 'The issuer must not contain credentials.';
    } catch {
      return 'The issuer is not a valid URL.';
    }
  }
  return '';
}
