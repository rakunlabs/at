/**
 * Tool names shared by several MCP sources, named exactly like the server
 * (internal/service/mcp-tool-names.go, PlanMCPToolNames). A name more than
 * one source serves is exposed as `<prefix>__<tool>` for every copy, each
 * routed to its own source; other names stay plain.
 *
 * The Chats page lists MCP-set tools here while a code_execute script reaches
 * the same sets on the server, so both sides must produce the same names:
 * internal/service/testdata/mcp-tool-names.json holds the vectors the Go and
 * the TS tests share.
 */

const TOOL_NAME_MAX = 64;

export interface MCPNameGroup {
  key: string;
  label: string;
  /** Tools the configuration defines itself; they keep plain names. */
  local?: boolean;
  tools: string[];
}

export interface MCPNamePlan {
  /** group key → remote tool name → exposed name */
  names: Record<string, Record<string, string>>;
  prefixes: Record<string, string>;
  /** plain name several sources serve → the qualified names to call instead */
  shared: Record<string, string[]>;
}

function isNameChar(c: string, upper: boolean): boolean {
  return (c >= 'a' && c <= 'z') || (upper && c >= 'A' && c <= 'Z') || (c >= '0' && c <= '9') || c === '_' || c === '-';
}

/** A source label as a tool-name prefix: lower-case [a-z0-9_-], ≤32 chars. */
export function mcpToolPrefix(label: string): string {
  let out = '';
  for (let c of label.trim()) {
    if (c >= 'A' && c <= 'Z') c = c.toLowerCase();
    out += isNameChar(c, false) ? c : '_';
  }
  let prefix = out.replace(/^_+|_+$/g, '');
  while (prefix.includes('__')) prefix = prefix.replaceAll('__', '_');
  if (prefix.length > 32) prefix = prefix.slice(0, 32).replace(/_+$/, '');

  return prefix || 'mcp';
}

/** prefix__tool, or a truncated form with a hash suffix past 64 characters or for a tool name that needs cleaning. */
export function mcpQualifiedToolName(prefix: string, tool: string): string {
  let clean = '';
  for (const c of tool) clean += isNameChar(c, true) ? c : '_';
  let name = `${prefix}__${clean}`;
  if (name.length <= TOOL_NAME_MAX && clean === tool) return name;
  const suffix = '_' + sha256Hex(`${prefix}\u0000${tool}`).slice(0, 8);
  if (name.length + suffix.length > TOOL_NAME_MAX) name = name.slice(0, TOOL_NAME_MAX - suffix.length);

  return name + suffix;
}

/**
 * Names every tool of groups, given in a fixed order, so the result does not
 * depend on which source answered first.
 */
export function planMCPToolNames(groups: MCPNameGroup[]): MCPNamePlan {
  const owners = new Map<string, Set<string>>();
  const local = new Set<string>();
  for (const g of groups) {
    for (const tool of g.tools) {
      if (g.local) local.add(tool);
      if (!owners.has(tool)) owners.set(tool, new Set());
      owners.get(tool)!.add(g.key);
    }
  }
  const collides = (tool: string) => (owners.get(tool)?.size ?? 0) > 1;

  const plan: MCPNamePlan = { names: {}, prefixes: {}, shared: {} };
  const plain = new Set<string>();
  for (const g of groups) {
    for (const tool of g.tools) {
      if (g.local || !collides(tool)) plain.add(tool);
    }
  }
  const usedPrefix = new Set<string>();
  const usedQualified = new Set<string>();
  for (const g of groups) {
    if (g.local || plan.prefixes[g.key]) continue;
    const base = mcpToolPrefix(g.label);
    let prefix = base;
    for (let n = 2; ; n++) {
      let free = !usedPrefix.has(prefix);
      for (const tool of g.tools) {
        if (!free) break;
        if (collides(tool)) {
          const q = mcpQualifiedToolName(prefix, tool);
          free = !plain.has(q) && !usedQualified.has(q);
        }
      }
      if (free) break;
      prefix = `${base}${n}`;
    }
    usedPrefix.add(prefix);
    plan.prefixes[g.key] = prefix;
    for (const tool of g.tools) {
      if (collides(tool)) usedQualified.add(mcpQualifiedToolName(prefix, tool));
    }
  }
  for (const g of groups) {
    const names = (plan.names[g.key] ??= {});
    for (const tool of g.tools) {
      if (g.local || !collides(tool)) {
        names[tool] = tool;
        continue;
      }
      const q = mcpQualifiedToolName(plan.prefixes[g.key], tool);
      names[tool] = q;
      if (!local.has(tool)) (plan.shared[tool] ??= []).push(q);
    }
  }

  return plan;
}

// SHA-256 (FIPS 180-4). crypto.subtle is async and absent on plain-HTTP
// pages; tool discovery needs the same digest everywhere, synchronously.
const K = new Uint32Array([
  0x428a2f98, 0x71374491, 0xb5c0fbcf, 0xe9b5dba5, 0x3956c25b, 0x59f111f1, 0x923f82a4, 0xab1c5ed5,
  0xd807aa98, 0x12835b01, 0x243185be, 0x550c7dc3, 0x72be5d74, 0x80deb1fe, 0x9bdc06a7, 0xc19bf174,
  0xe49b69c1, 0xefbe4786, 0x0fc19dc6, 0x240ca1cc, 0x2de92c6f, 0x4a7484aa, 0x5cb0a9dc, 0x76f988da,
  0x983e5152, 0xa831c66d, 0xb00327c8, 0xbf597fc7, 0xc6e00bf3, 0xd5a79147, 0x06ca6351, 0x14292967,
  0x27b70a85, 0x2e1b2138, 0x4d2c6dfc, 0x53380d13, 0x650a7354, 0x766a0abb, 0x81c2c92e, 0x92722c85,
  0xa2bfe8a1, 0xa81a664b, 0xc24b8b70, 0xc76c51a3, 0xd192e819, 0xd6990624, 0xf40e3585, 0x106aa070,
  0x19a4c116, 0x1e376c08, 0x2748774c, 0x34b0bcb5, 0x391c0cb3, 0x4ed8aa4a, 0x5b9cca4f, 0x682e6ff3,
  0x748f82ee, 0x78a5636f, 0x84c87814, 0x8cc70208, 0x90befffa, 0xa4506ceb, 0xbef9a3f7, 0xc67178f2,
]);

export function sha256Hex(text: string): string {
  const data = new TextEncoder().encode(text);
  const bitLength = data.length * 8;
  const padded = new Uint8Array(Math.ceil((data.length + 9) / 64) * 64);
  padded.set(data);
  padded[data.length] = 0x80;
  const view = new DataView(padded.buffer);
  view.setUint32(padded.length - 8, Math.floor(bitLength / 2 ** 32));
  view.setUint32(padded.length - 4, bitLength >>> 0);

  const h = new Uint32Array([0x6a09e667, 0xbb67ae85, 0x3c6ef372, 0xa54ff53a, 0x510e527f, 0x9b05688c, 0x1f83d9ab, 0x5be0cd19]);
  const w = new Uint32Array(64);
  const rotr = (x: number, n: number) => (x >>> n) | (x << (32 - n));
  for (let off = 0; off < padded.length; off += 64) {
    for (let i = 0; i < 16; i++) w[i] = view.getUint32(off + i * 4);
    for (let i = 16; i < 64; i++) {
      const s0 = rotr(w[i - 15], 7) ^ rotr(w[i - 15], 18) ^ (w[i - 15] >>> 3);
      const s1 = rotr(w[i - 2], 17) ^ rotr(w[i - 2], 19) ^ (w[i - 2] >>> 10);
      w[i] = (w[i - 16] + s0 + w[i - 7] + s1) >>> 0;
    }
    let [a, b, c, d, e, f, g, hh] = h;
    for (let i = 0; i < 64; i++) {
      const t1 = (hh + (rotr(e, 6) ^ rotr(e, 11) ^ rotr(e, 25)) + ((e & f) ^ (~e & g)) + K[i] + w[i]) >>> 0;
      const t2 = ((rotr(a, 2) ^ rotr(a, 13) ^ rotr(a, 22)) + ((a & b) ^ (a & c) ^ (b & c))) >>> 0;
      hh = g; g = f; f = e; e = (d + t1) >>> 0; d = c; c = b; b = a; a = (t1 + t2) >>> 0;
    }
    h[0] += a; h[1] += b; h[2] += c; h[3] += d; h[4] += e; h[5] += f; h[6] += g; h[7] += hh;
  }

  return Array.from(h, x => x.toString(16).padStart(8, '0')).join('');
}
