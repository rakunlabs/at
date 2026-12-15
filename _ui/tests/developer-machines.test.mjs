import assert from 'node:assert/strict';
import { test } from 'node:test';
import { moduleURL } from './typescript-module.mjs';

const machines = await import(await moduleURL(new URL('../src/lib/helper/developer-machines.ts', import.meta.url)));
const developer = await import(await moduleURL(new URL('../src/lib/helper/chat-developer.ts', import.meta.url)));

test('pairing commands carry the server and token for every platform', () => {
  const commands = machines.machineConnectCommands({ server: 'https://at.example.com', token: 'atpair_x' });
  assert.equal(commands.length, 3);
  for (const c of commands) assert.match(c.command, /machine connect --server https:\/\/at\.example\.com --token atpair_x/);
  assert.match(commands[1].command, /releases\/latest\/download\/at_\$\{os\}_\$\{arch\}\.tar\.gz/);
  assert.match(commands[2].command, /^\.\\at\.exe /);
});

test('last seen reads as a short relative time', () => {
  const now = Date.parse('2026-12-14T12:00:00Z');
  assert.equal(machines.machineLastSeen(undefined, now), 'never connected');
  assert.equal(machines.machineLastSeen('2026-12-14T11:59:30Z', now), 'seen just now');
  assert.equal(machines.machineLastSeen('2026-12-14T11:55:00Z', now), 'seen 5m ago');
  assert.equal(machines.machineLastSeen('2026-12-14T09:00:00Z', now), 'seen 3h ago');
  assert.equal(machines.machineLastSeen('2026-12-12T12:00:00Z', now), 'seen 2d ago');
});

test('space labels name the computer and folder of machine spaces', () => {
  assert.equal(machines.developerSpaceLabel({ name: 'Workspace', kind: 'container', is_default: true }), 'Workspace');
  assert.equal(machines.developerSpaceLabel({ name: 'Home', kind: 'machine', root_path: 'code', is_default: false }, 'PC'), 'Home · PC/code');
});

test('the system prompt describes a computer space when the server says so', () => {
  assert.match(developer.developerSystemPrompt('x'), /persistent Linux container/);
  const own = developer.developerSystemPrompt('x', "the user's own computer");
  assert.match(own, /work in the user's own computer, currently on the project "x"/);
  assert.doesNotMatch(own, /Linux container/);
});
