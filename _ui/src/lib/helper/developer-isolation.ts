// The Isolation choice of a Developer Space: which runtimes the server offers,
// what each choice means, and whether Docker can run inside. Kept out of the
// page so the rules can be tested without a browser.

import type { DeveloperRuntime } from '../api/developer-spaces';

export type DeveloperIsolation = '' | 'microvm' | 'sysbox';

export interface IsolationOption {
  id: DeveloperIsolation;
  label: string;
  /** Whether the server can start a space this way right now. */
  available: boolean;
  /** Why it is not available; empty when it is. */
  notice: string;
}

export function isolationOptions(runtime: DeveloperRuntime | undefined): IsolationOption[] {
  return [
    { id: '', label: 'Container', available: true, notice: '' },
    { id: 'sysbox', label: 'Sysbox', available: !!runtime?.sysbox_runtime, notice: runtime?.sysbox_notice || 'Sysbox is not available on this server.' },
    { id: 'microvm', label: 'microVM (own kernel)', available: !!runtime?.microvm_runtime, notice: runtime?.microvm_notice || 'microVM isolation is not available on this server.' },
  ];
}

/** Docker inside needs a runtime that confines root: Sysbox or a microVM. */
export function dockerInsideAllowed(isolation: DeveloperIsolation): boolean {
  return isolation !== '';
}

/** One sentence describing the selected isolation. */
export function isolationDescription(isolation: DeveloperIsolation): string {
  switch (isolation) {
    case 'sysbox':
      return 'Sysbox runs the space in its own user namespace: root inside is an unprivileged user on the host, and /proc and /sys are virtualised. It still shares the host kernel, so a kernel bug can cross it; it needs no hardware virtualization.';
    case 'microvm':
      return 'The space runs in its own lightweight VM with its own Linux kernel, so a command that escapes the container still does not reach the host. Starting takes a second or two longer and each space uses about 150 MiB more memory.';
    default:
      return 'Containers share the host kernel with all capabilities dropped. Choose Sysbox or microVM to run Docker inside the space.';
  }
}
