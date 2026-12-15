import type { DeveloperMachinePairing, DeveloperSpace } from '../api/developer-spaces';

/**
 * Ready-to-paste commands for a pairing: the agent is the `at` binary itself.
 * The first run downloads it from the GitHub release when it is missing.
 */
export function machineConnectCommands(p: Pick<DeveloperMachinePairing, 'server' | 'token'>): { label: string; command: string }[] {
  const args = `machine connect --server ${p.server} --token ${p.token}`;
  return [
    { label: 'Linux / macOS (at already installed)', command: `at ${args}` },
    {
      label: 'Linux / macOS (download at first)',
      command: 'os=$(uname -s); arch=$(uname -m); [ "$arch" = aarch64 ] && arch=arm64; ' +
        'curl -fsSL "https://github.com/rakunlabs/at/releases/latest/download/at_${os}_${arch}.tar.gz" | tar -xz at && ' +
        `./at ${args}`,
    },
    { label: 'Windows (PowerShell, at.exe from the release zip)', command: `.\\at.exe ${args}` },
  ];
}

/** "seen 5m ago" for a computer's last connection. */
export function machineLastSeen(iso: string | undefined, now = Date.now()): string {
  if (!iso) return 'never connected';
  const at = Date.parse(iso);
  if (!Number.isFinite(at)) return 'never connected';
  const seconds = Math.max(0, Math.round((now - at) / 1000));
  if (seconds < 60) return 'seen just now';
  if (seconds < 3600) return `seen ${Math.floor(seconds / 60)}m ago`;
  if (seconds < 86400) return `seen ${Math.floor(seconds / 3600)}h ago`;
  return `seen ${Math.floor(seconds / 86400)}d ago`;
}

/** The label a space gets in pickers: its name, and the computer for machine spaces. */
export function developerSpaceLabel(space: Pick<DeveloperSpace, 'name' | 'kind' | 'root_path' | 'is_default'>, machineName = ''): string {
  let label = space.name || 'Workspace';
  if (space.kind === 'machine') label += ` · ${machineName || 'computer'}${space.root_path ? `/${space.root_path}` : ''}`;
  return label;
}
