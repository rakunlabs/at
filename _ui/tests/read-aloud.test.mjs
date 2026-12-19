import assert from 'node:assert/strict';
import { readFile } from 'node:fs/promises';
import { test } from 'node:test';
import ts from 'typescript';

const source = await readFile(new URL('../src/lib/helper/read-aloud.ts', import.meta.url), 'utf8');
const code = ts.transpileModule(source, { compilerOptions: { target: ts.ScriptTarget.ES2022, module: ts.ModuleKind.ES2022 } }).outputText;
const { speakableText, utteranceChunks, speechSourceOptions, effectiveSource, ReadAloudPlayer } = await import(`data:text/javascript;base64,${Buffer.from(code).toString('base64')}`);

test('reads words, not Markdown', () => {
  const text = speakableText([
    '## Sonuç',
    '',
    'Bu **önemli** bir `değer` ve [belge](https://x.y/z).',
    '',
    '```go',
    'fmt.Println("kod okunmaz")',
    '```',
    '',
    '- birinci',
    '1. ikinci',
    '![grafik](media:01ABC)',
    '> alıntı',
    'Kaynak: https://example.com/a',
  ].join('\n'));
  assert.equal(text, 'Sonuç\n\nBu önemli bir değer ve belge.\nbirinci\nikinci\nalıntı\nKaynak: link');
  assert.ok(!text.includes('Println'));
});

test('splits long text at sentence ends for browser speech', () => {
  const sentence = 'Bu bir cümledir. ';
  const chunks = utteranceChunks(sentence.repeat(40).trim(), 100);
  assert.ok(chunks.length > 1);
  for (const c of chunks) assert.ok(c.length <= 100, c);
  assert.ok(chunks.every(c => c.endsWith('.')));
  assert.equal(chunks.join(' '), sentence.repeat(40).trim());
  assert.deepEqual(utteranceChunks('a\n\nb'), ['a', 'b']);
});

test('offers server voices only for API-key providers', () => {
  const options = speechSourceOptions([
    { key: 'openai', type: 'openai' },
    { key: 'codex', type: 'openai', auth_type: 'chatgpt' },
    { key: 'claude', type: 'anthropic' },
    { key: 'mm', reference: 'provider:01X', type: 'minimax' },
  ], true);
  assert.deepEqual(options.map(o => o.value), ['browser', 'openai/gpt-realtime-2.1-mini', 'openai/gpt-realtime-2.1', 'provider:01X/speech-2.8-hd']);
  assert.equal(effectiveSource({ source: 'openai/gpt-realtime-2.1', voice: '' }, options), 'openai/gpt-realtime-2.1');
  assert.equal(effectiveSource({ source: 'gone/model', voice: '' }, options), 'browser');
  assert.equal(effectiveSource({ source: '', voice: '' }, []), '');
});

test('server playback sends the text and reports errors', async () => {
  const states = [];
  const errors = [];
  let sent;
  const player = new ReadAloudPlayer();
  await player.play('hello', {
    source: 'openai/gpt-realtime-2.1-mini', voice: 'cedar',
    fetchAudio: async (body) => { sent = body; throw new Error('speech failed: quota'); },
    onState: s => states.push(s), onError: m => errors.push(m),
  });
  assert.deepEqual(sent, { model: 'openai/gpt-realtime-2.1-mini', input: 'hello', voice: 'cedar' });
  assert.deepEqual(states, ['loading', 'idle']);
  assert.deepEqual(errors, ['speech failed: quota']);

  // Stopping while loading drops the late result silently.
  const late = [];
  let release;
  const pending = player.play('again', {
    source: 'openai/x', voice: '',
    fetchAudio: () => new Promise((_, reject) => { release = reject; }),
    onState: s => late.push(s), onError: m => late.push(`error:${m}`),
  });
  player.stop();
  release(new Error('aborted'));
  await pending;
  assert.deepEqual(late, ['loading']);
});
