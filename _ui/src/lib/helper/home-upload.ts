// Where an upload into the Developer Space home should go. The file picker
// hands over whatever name the file had on the reader's computer — often with
// an extension the OS or a download added (id_ed25519.txt) — and an empty
// destination used to mean "that name, in the home root", which put SSH keys
// where ssh never looks. The destination is now proposed from the content and
// shown before anything is written.

export type HomeUploadKind = 'ssh-private' | 'ssh-public' | 'ssh-file' | 'gitconfig' | 'file';

export interface HomeUploadPlan {
  kind: HomeUploadKind;
  /** Proposed path relative to the home. */
  path: string;
  /** Proposed octal mode. */
  mode: string;
  /** Convert CRLF to LF before uploading (ssh rejects some keys saved on Windows). */
  normalizeNewlines: boolean;
  /** One sentence explaining the proposal; empty for ordinary files. */
  note: string;
}

const PRIVATE_KEY = /-----BEGIN (?:OPENSSH|RSA|EC|DSA|ENCRYPTED)? ?PRIVATE KEY-----/;
const PUBLIC_KEY = /^\s*(?:ssh-(?:ed25519|rsa|dss)|ecdsa-sha2-\S+|sk-(?:ssh-ed25519|ecdsa-sha2-\S+)@openssh\.com)\s+AAAA/;
const SSH_FILES: Record<string, string> = { known_hosts: '644', authorized_keys: '644', config: '600' };

/** Drops extensions an OS, browser or mail client tacks onto a text file. */
function stripAddedExtension(name: string): { name: string; stripped: string } {
  const match = /^(.+?)(\.(?:txt|text|key|pem|download))$/i.exec(name);
  return match ? { name: match[1], stripped: match[2] } : { name, stripped: '' };
}

function baseName(name: string): string {
  return name.replace(/\\/g, '/').split('/').pop()?.trim() ?? '';
}

/**
 * Proposes a destination for `fileName` from the first few KiB of its
 * content. Only recognises what ssh and git read from fixed places; anything
 * else keeps its own name in the home root, as before.
 */
export function planHomeUpload(fileName: string, head: string): HomeUploadPlan {
  const original = baseName(fileName) || 'upload';
  const crlf = head.includes('\r\n');

  if (PRIVATE_KEY.test(head)) {
    const { name, stripped } = stripAddedExtension(original);
    const target = name.replace(/\.pub$/i, '') || 'id_ed25519';
    return {
      kind: 'ssh-private', path: `.ssh/${target}`, mode: '600', normalizeNewlines: crlf,
      note: `This is an SSH private key, so it goes to .ssh/ with mode 600${stripped ? ` and without the ${stripped} extension` : ''}${crlf ? '; Windows line endings are converted' : ''}.`,
    };
  }
  if (PUBLIC_KEY.test(head)) {
    let { name, stripped } = stripAddedExtension(original);
    if (!name.toLowerCase().endsWith('.pub')) name = `${name}.pub`;
    return {
      kind: 'ssh-public', path: `.ssh/${name}`, mode: '644', normalizeNewlines: crlf,
      note: `This is an SSH public key, so it goes to .ssh/ as ${name}${stripped ? ` (without ${stripped})` : ''}.`,
    };
  }
  const { name: plain, stripped } = stripAddedExtension(original);
  const sshName = plain.replace(/^\./, '');
  if (SSH_FILES[sshName] && !original.startsWith('.ssh')) {
    return {
      kind: 'ssh-file', path: `.ssh/${sshName}`, mode: SSH_FILES[sshName], normalizeNewlines: crlf,
      note: `ssh reads ${sshName} from .ssh/, so it goes there${stripped ? ` without ${stripped}` : ''}.`,
    };
  }
  if (/^\.?gitconfig$/i.test(plain)) {
    return {
      kind: 'gitconfig', path: '.gitconfig', mode: '644', normalizeNewlines: false,
      note: `Git reads ~/.gitconfig, so it is saved under that name${stripped ? ` without ${stripped}` : ''}.`,
    };
  }
  return { kind: 'file', path: original, mode: '600', normalizeNewlines: false, note: '' };
}
