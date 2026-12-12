import assert from 'node:assert/strict';
import { test } from 'node:test';
import { moduleURL } from './typescript-module.mjs';

const isolation = await import(await moduleURL(new URL('../src/lib/helper/developer-isolation.ts', import.meta.url)));

test('only runtimes the server reports are offered', () => {
  const none = isolation.isolationOptions({ backend: 'docker', sysbox_notice: 'Sysbox is not installed', microvm_notice: 'no /dev/kvm' });
  assert.deepEqual(none.map(o => [o.id, o.available]), [['', true], ['sysbox', false], ['microvm', false]]);
  assert.equal(none[1].notice, 'Sysbox is not installed');

  const sysbox = isolation.isolationOptions({ backend: 'docker', sysbox_runtime: 'sysbox-runc' });
  assert.equal(sysbox.find(o => o.id === 'sysbox').available, true);
  assert.equal(sysbox.find(o => o.id === 'microvm').available, false);
  assert.match(sysbox.find(o => o.id === 'microvm').notice, /not available/);
});

test('docker inside needs sysbox or a microVM', () => {
  assert.equal(isolation.dockerInsideAllowed(''), false);
  assert.equal(isolation.dockerInsideAllowed('sysbox'), true);
  assert.equal(isolation.dockerInsideAllowed('microvm'), true);
  assert.match(isolation.isolationDescription('sysbox'), /shares the host kernel/);
  assert.match(isolation.isolationDescription('microvm'), /own Linux kernel/);
});
