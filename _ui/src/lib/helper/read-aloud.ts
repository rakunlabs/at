// Read aloud for Chats: turns an answer's Markdown into speakable text and
// plays it with the browser's own speech synthesis or a server speech model
// (POST api/v1/chats/speech). Pure helpers are exported for tests; the
// player owns one playback at a time.

export const READ_ALOUD_MAX_CHARS = 20000;
const PREFERENCE_KEY = 'at.read-aloud';

export const REALTIME_VOICES = ['marin', 'cedar', 'alloy', 'ash', 'ballad', 'coral', 'echo', 'sage', 'shimmer', 'verse'];

export interface ReadAloudPreference {
  /** 'browser' or a server speech model as provider/model. */
  source: string;
  voice: string;
}

export interface SpeechProviderInfo {
  key: string;
  reference?: string;
  type: string;
  auth_type?: string;
}

export interface SpeechSourceOption {
  value: string;
  label: string;
  hint: string;
}

/**
 * Server speech models the account can use. Subscription sign-ins
 * (ChatGPT, Copilot, Claude) carry no speech API, so they are left out.
 */
export function speechSourceOptions(providers: SpeechProviderInfo[], browserAvailable: boolean): SpeechSourceOption[] {
  const options: SpeechSourceOption[] = [];
  if (browserAvailable) options.push({ value: 'browser', label: 'Browser voice', hint: 'free, runs on this device' });
  for (const p of providers) {
    if (p.auth_type) continue;
    const ref = p.reference || p.key;
    if (p.type === 'openai') {
      options.push({ value: `${ref}/gpt-realtime-2.1-mini`, label: `${p.key} · gpt-realtime-2.1-mini`, hint: 'OpenAI Realtime voice' });
      options.push({ value: `${ref}/gpt-realtime-2.1`, label: `${p.key} · gpt-realtime-2.1`, hint: 'higher quality, costs more' });
    } else if (p.type === 'minimax') {
      options.push({ value: `${ref}/speech-2.8-hd`, label: `${p.key} · speech-2.8-hd`, hint: 'MiniMax voice' });
    }
  }
  return options;
}

export function loadReadAloudPreference(): ReadAloudPreference {
  try {
    const parsed = JSON.parse(localStorage.getItem(PREFERENCE_KEY) || '{}');
    return {
      source: typeof parsed.source === 'string' ? parsed.source : '',
      voice: typeof parsed.voice === 'string' ? parsed.voice : '',
    };
  } catch {
    return { source: '', voice: '' };
  }
}

export function saveReadAloudPreference(pref: ReadAloudPreference) {
  try { localStorage.setItem(PREFERENCE_KEY, JSON.stringify(pref)); } catch { /* usable without persistence */ }
}

/** The stored source when still offered, else the first option. */
export function effectiveSource(pref: ReadAloudPreference, options: SpeechSourceOption[]): string {
  if (pref.source && options.some(o => o.value === pref.source)) return pref.source;
  return options[0]?.value ?? '';
}

/**
 * Plain text to read: code blocks, images, tables and media references are
 * dropped or reduced to their words, Markdown punctuation is removed.
 */
export function speakableText(markdown: string): string {
  let text = markdown || '';
  text = text.replace(/```[\s\S]*?(```|$)/g, '\n');
  text = text.replace(/<[^>\n]+>/g, ' ');
  text = text.replace(/!\[[^\]\n]*\]\([^)\n]*\)/g, ' ');
  text = text.replace(/\[([^\]\n]*)\]\([^)\n]*\)/g, '$1');
  text = text.replace(/`([^`\n]*)`/g, '$1');
  text = text.replace(/^\s*\|?\s*:?-{2,}.*$/gm, '');
  text = text.replace(/\|/g, ', ');
  text = text.replace(/^\s{0,3}#{1,6}\s+/gm, '');
  text = text.replace(/^\s{0,3}>\s?/gm, '');
  text = text.replace(/^\s*(?:[-*+]|\d+[.)])\s+/gm, '');
  text = text.replace(/^\s*(?:-{3,}|\*{3,}|_{3,})\s*$/gm, '');
  text = text.replace(/(\*\*|__|~~)(.+?)\1/g, '$2');
  text = text.replace(/(^|[\s(])[*_]([^*_\n]+)[*_](?=[\s).,!?:;]|$)/g, '$1$2');
  text = text.replace(/https?:\/\/\S+/g, 'link');
  text = text.replace(/[ \t]+/g, ' ');
  text = text.replace(/\s*\n\s*\n\s*/g, '\n\n').replace(/[ \t]*\n[ \t]*/g, '\n');
  return text.trim();
}

/**
 * Splits text for the browser's speech synthesis, which stops long
 * utterances in some browsers: at sentence ends, else spaces.
 */
export function utteranceChunks(text: string, limit = 220): string[] {
  const chunks: string[] = [];
  for (const paragraph of text.split(/\n+/)) {
    let rest = paragraph.trim();
    while (rest.length > limit) {
      let cut = -1;
      const sentence = /[.!?…。](\s|$)/g;
      for (let m = sentence.exec(rest); m && m.index < limit; m = sentence.exec(rest)) cut = m.index + 1;
      if (cut <= 0) cut = rest.lastIndexOf(' ', limit);
      if (cut <= 0) cut = limit;
      chunks.push(rest.slice(0, cut).trim());
      rest = rest.slice(cut).trim();
    }
    if (rest) chunks.push(rest);
  }
  return chunks.filter(Boolean);
}

export function browserSpeechSynthesisAvailable(): boolean {
  return typeof window !== 'undefined' && 'speechSynthesis' in window && typeof SpeechSynthesisUtterance !== 'undefined';
}

export type ReadAloudState = 'idle' | 'loading' | 'playing';

interface PlayOptions {
  source: string;
  voice: string;
  /** Sends the server request; returns the audio. */
  fetchAudio(body: { model: string; input: string; voice: string }, signal: AbortSignal): Promise<Blob>;
  onState(state: ReadAloudState): void;
  onError(message: string): void;
}

/** One playback at a time; starting another stops the current one. */
export class ReadAloudPlayer {
  private generation = 0;
  private audio: HTMLAudioElement | null = null;
  private url = '';
  private controller: AbortController | null = null;

  stop() {
    this.generation++;
    this.controller?.abort();
    this.controller = null;
    if (this.audio) {
      this.audio.onended = this.audio.onerror = null;
      this.audio.pause();
      this.audio = null;
    }
    if (this.url) { URL.revokeObjectURL(this.url); this.url = ''; }
    if (browserSpeechSynthesisAvailable()) window.speechSynthesis.cancel();
  }

  async play(text: string, options: PlayOptions) {
    this.stop();
    const run = this.generation;
    const current = () => run === this.generation;
    const input = text.length > READ_ALOUD_MAX_CHARS ? text.slice(0, READ_ALOUD_MAX_CHARS) : text;
    if (!input.trim()) { options.onError('There is no text to read.'); options.onState('idle'); return; }

    if (options.source === 'browser') {
      if (!browserSpeechSynthesisAvailable()) { options.onError('This browser has no speech synthesis.'); options.onState('idle'); return; }
      const chunks = utteranceChunks(input);
      const voices = window.speechSynthesis.getVoices();
      const voice = voices.find(v => v.name === options.voice);
      options.onState('playing');
      chunks.forEach((chunk, i) => {
        const utterance = new SpeechSynthesisUtterance(chunk);
        if (voice) { utterance.voice = voice; utterance.lang = voice.lang; }
        if (i === chunks.length - 1) utterance.onend = () => { if (current()) options.onState('idle'); };
        utterance.onerror = event => {
          if (!current() || event.error === 'canceled' || event.error === 'interrupted') return;
          this.stop();
          options.onError(`Browser speech failed (${event.error}).`);
          options.onState('idle');
        };
        window.speechSynthesis.speak(utterance);
      });
      return;
    }

    const controller = new AbortController();
    this.controller = controller;
    options.onState('loading');
    try {
      const blob = await options.fetchAudio({ model: options.source, input, voice: options.voice }, controller.signal);
      if (!current()) return;
      this.url = URL.createObjectURL(blob);
      const audio = new Audio(this.url);
      this.audio = audio;
      audio.onended = () => { if (current()) { this.stop(); options.onState('idle'); } };
      audio.onerror = () => { if (current()) { this.stop(); options.onError('The audio could not be played.'); options.onState('idle'); } };
      await audio.play();
      if (current()) options.onState('playing');
    } catch (e: any) {
      if (!current() || controller.signal.aborted) return;
      this.stop();
      options.onError(e?.message || 'Reading aloud failed.');
      options.onState('idle');
    }
  }
}
