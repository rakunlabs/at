import assert from 'node:assert/strict';
import { test } from 'node:test';
import { moduleURL } from './typescript-module.mjs';

const upload = await import(await moduleURL(new URL('../src/lib/helper/home-upload.ts', import.meta.url)));

const PRIVATE = '-----BEGIN OPENSSH PRIVATE KEY-----\nb3BlbnNzaC1rZXktdjEAAAAA\n-----END OPENSSH PRIVATE KEY-----\n';

test('a private key goes to .ssh/ with mode 600 and without an added .txt', () => {
  const plan = upload.planHomeUpload('id_ed25519.txt', PRIVATE);
  assert.equal(plan.kind, 'ssh-private');
  assert.equal(plan.path, '.ssh/id_ed25519');
  assert.equal(plan.mode, '600');
  assert.match(plan.note, /\.txt/);
  assert.equal(upload.planHomeUpload('C:\\keys\\work.pem', '-----BEGIN RSA PRIVATE KEY-----\n').path, '.ssh/work');
  assert.equal(upload.planHomeUpload('id_rsa', PRIVATE.replace(/\n/g, '\r\n')).normalizeNewlines, true);
});

test('public keys, ssh files and gitconfig go where their tools read them', () => {
  assert.deepEqual(
    [upload.planHomeUpload('id_ed25519.pub.txt', 'ssh-ed25519 AAAAC3Nz me@x').path, upload.planHomeUpload('id_ed25519.pub.txt', 'ssh-ed25519 AAAAC3Nz me@x').mode],
    ['.ssh/id_ed25519.pub', '644'],
  );
  assert.equal(upload.planHomeUpload('mykey', 'ssh-rsa AAAAB3Nz me').path, '.ssh/mykey.pub');
  assert.equal(upload.planHomeUpload('known_hosts.txt', 'github.com ssh-ed25519 AAAA').path, '.ssh/known_hosts');
  assert.equal(upload.planHomeUpload('config', 'Host github.com\n').path, '.ssh/config');
  assert.equal(upload.planHomeUpload('gitconfig.txt', '[user]\n').path, '.gitconfig');
});

test('other files keep their own name, as before', () => {
  const plan = upload.planHomeUpload('notes.txt', 'hello');
  assert.deepEqual([plan.kind, plan.path, plan.note], ['file', 'notes.txt', '']);
});
