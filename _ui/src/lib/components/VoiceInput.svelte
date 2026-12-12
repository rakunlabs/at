<script lang="ts">
  import { onDestroy, untrack } from 'svelte';
  import axios from 'axios';
  import { Mic, MicOff, Loader2, ChevronUp, X } from 'lucide-svelte';
  import { addToast } from '@/lib/store/toast.svelte';
  import { browserSpeechSupported, startBrowserSpeech, type BrowserSpeechSession } from '@/lib/helper/browser-speech';
  import { isFeatureEnabled } from '@/lib/store/features.svelte';
  import { FEATURE_AUDIO_TRANSCRIPTION } from '@/lib/api/features';

  interface Props {
    disabled?: boolean;
    contextKey: number;
    recording?: boolean;
    transcribing?: boolean;
    /** Borderless 28px controls for composers that frame their own toolbar. */
    compact?: boolean;
    ontext: (text: string) => void;
  }
  let { disabled = false, contextKey, recording = $bindable(false), transcribing = $bindable(false), compact = false, ontext }: Props = $props();
  function preference(key: string, fallback: string, values: string[]) {
    try { const value = localStorage.getItem(key) || ''; return values.includes(value) ? value : fallback; }
    catch { return fallback; }
  }
  function save(key: string, value: string) { try { localStorage.setItem(key, value); } catch { /* usable without persistence */ } }
  const methods = [
    { value: 'openai', label: 'OpenAI API', hint: 'Cloud transcription through the configured provider' },
    { value: 'browser', label: 'Browser dictation', hint: 'Live text from your browser’s speech service' },
    { value: 'local', label: 'Local Whisper', hint: 'Whisper running on the AT server' },
    { value: 'faster-whisper', label: 'Faster-Whisper', hint: 'Faster Whisper build on the AT server' },
  ];
  const languages = [
    { value: 'auto', label: 'Browser language' }, { value: 'tr-TR', label: 'Türkçe' },
    { value: 'en-US', label: 'English (US)' }, { value: 'en-GB', label: 'English (UK)' },
    { value: 'de-DE', label: 'Deutsch' }, { value: 'fr-FR', label: 'Français' },
    { value: 'es-ES', label: 'Español' }, { value: 'pt-BR', label: 'Português' },
    { value: 'ar-SA', label: 'العربية' }, { value: 'ja-JP', label: '日本語' },
  ];
  let method = $state(preference('at-voice-method', 'openai', methods.map(m => m.value)));
  let model = $state(preference('at-voice-model', 'tiny', ['tiny', 'base', 'small', 'medium']));
  let language = $state(preference('at-voice-language', 'auto', languages.map(l => l.value)));
  const browserSupported = browserSpeechSupported();
  let starting = $state(false);
  let duration = $state(0);
  let timer: ReturnType<typeof setInterval> | undefined;
  let recorder: MediaRecorder | null = null;
  let speech: BrowserSpeechSession | null = null;
  let request: AbortController | null = null;
  let version = 0;
  let settings = $state<HTMLDivElement>();
  let settingsButton = $state<HTMLButtonElement>();
  let settingsOpen = $state(false);
  let settingsLeft = $state(12);
  let settingsBottom = $state(64);
  const settingsId = $props.id();
  const control = $derived(compact
    ? 'inline-flex h-9 min-w-9 sm:h-7 sm:min-w-7 shrink-0 items-center justify-center gap-1 text-dark-text-muted hover:bg-dark-elevated hover:text-dark-text focus-visible:outline-2 focus-visible:outline-offset-2 focus-visible:outline-accent disabled:opacity-40 disabled:cursor-not-allowed'
    : 'inline-flex h-11 min-w-11 sm:h-10 sm:min-w-10 shrink-0 items-center justify-center gap-1 border border-dark-border text-dark-text-secondary hover:bg-dark-elevated focus-visible:outline-2 focus-visible:outline-offset-2 focus-visible:outline-accent disabled:opacity-40 disabled:cursor-not-allowed');
  const iconSize = $derived(compact ? 15 : 18);
  // The Audio Transcription feature switch turns voice input off entirely, browser dictation included.
  const enabled = $derived(isFeatureEnabled(FEATURE_AUDIO_TRANSCRIPTION));
  $effect(() => { if (!enabled) untrack(cancel); });
  const label = $derived(method === 'browser' ? 'Browser' : method === 'openai' ? 'API' : model);

  function clearTimer() { clearInterval(timer); timer = undefined; duration = 0; }
  function cancel() {
    ++version;
    speech?.cancel(); speech = null;
    request?.abort(); request = null;
    if (recorder) {
      recorder.onstop = recorder.ondataavailable = recorder.onerror = null;
      if (recorder.state !== 'inactive') recorder.stop();
      recorder.stream.getTracks().forEach(track => track.stop());
      recorder = null;
    }
    starting = recording = transcribing = false;
    clearTimer();
    settings?.hidePopover();
  }
  $effect(() => { void contextKey; untrack(cancel); });
  onDestroy(cancel);

  function startTimer() { duration = 0; timer = setInterval(() => { duration++; }, 1000); }
  async function start() {
    if (disabled || recording || transcribing || starting) return;
    const run = ++version;
    const key = contextKey;
    const current = () => run === version && key === contextKey;
    const selectedMethod = method;
    const selectedModel = model;
    settings?.hidePopover();
    recording = true;
    if (selectedMethod === 'browser') {
      try {
        startTimer();
        speech = startBrowserSpeech({
          language: language === 'auto' ? navigator.language || 'en-US' : language,
          onText: text => { if (current()) ontext(text); },
          onError: message => { if (current()) addToast(message, 'alert'); },
          onEnd: () => { if (current()) { recording = transcribing = false; speech = null; clearTimer(); } },
        });
      } catch (e) { if (current()) { cancel(); addToast(e instanceof Error ? e.message : 'Could not start browser dictation.', 'alert'); } }
      return;
    }
    starting = true;
    let stream: MediaStream | null = null;
    try {
      stream = await navigator.mediaDevices.getUserMedia({ audio: true });
      if (!current()) { stream.getTracks().forEach(track => track.stop()); return; }
      const mimeType = ['audio/webm', 'audio/mp4'].find(type => MediaRecorder.isTypeSupported(type));
      const activeRecorder = mimeType ? new MediaRecorder(stream, { mimeType }) : new MediaRecorder(stream);
      recorder = activeRecorder;
      const chunks: BlobPart[] = [];
      activeRecorder.ondataavailable = event => { if (event.data.size > 0) chunks.push(event.data); };
      activeRecorder.onerror = () => { if (current()) { cancel(); addToast('Voice recording failed. Check the microphone and try again.', 'alert'); } };
      activeRecorder.onstop = async () => {
        activeRecorder.stream.getTracks().forEach(track => track.stop());
        if (!current()) return;
        recorder = null;
        recording = false;
        clearTimer();
        transcribing = true;
        const controller = new AbortController();
        request = controller;
        try {
          const type = activeRecorder.mimeType || 'audio/webm';
          const form = new FormData();
          form.append('file', new Blob(chunks, { type }), type.includes('mp4') ? 'voice.m4a' : 'voice.webm');
          const params = selectedMethod === 'openai' ? '' : `?${new URLSearchParams({ method: selectedMethod, model: selectedModel })}`;
          const response = await axios.post(`api/v1/audio/transcribe${params}`, form, { signal: controller.signal });
          if (!current()) return;
          if (response.data?.text?.trim()) ontext(response.data.text.trim());
          else addToast('No speech was recognized. Try recording again.', 'warn');
        } catch (e: any) {
          if (current() && !controller.signal.aborted) addToast(e?.response?.data?.message || 'Transcription failed. Check the configured speech provider and try again.', 'alert');
        } finally { if (current()) { transcribing = false; request = null; } }
      };
      activeRecorder.start(1000);
      starting = false;
      startTimer();
    } catch {
      stream?.getTracks().forEach(track => track.stop());
      if (current()) { cancel(); addToast('Could not access the microphone. Check browser permissions and use HTTPS.', 'alert'); }
    }
  }
  function stop() {
    if (starting) { cancel(); return; }
    if (speech) { recording = false; transcribing = true; clearTimer(); speech.stop(); }
    else if (recorder?.state === 'recording') { recording = false; transcribing = true; recorder.stop(); clearTimer(); }
  }
  // The chevron is the popover's declared invoker (popovertarget), so the browser
  // does not treat a click on it as a light dismiss: a second click closes the panel
  // instead of dismissing it on pointerdown and reopening it on click.
  function placeSettings(event: ToggleEvent) {
    if (event.newState !== 'open' || !settingsButton) return;
    const rect = settingsButton.getBoundingClientRect();
    const width = Math.min(304, window.innerWidth - 24);
    settingsLeft = Math.max(12, Math.min(rect.right - width, window.innerWidth - width - 12));
    settingsBottom = Math.max(12, window.innerHeight - rect.top + 8);
  }
  function chooseMethod(value: string) {
    if (value === 'browser' && !browserSupported) return;
    method = value;
    save('at-voice-method', value);
  }
</script>

{#if enabled}
<div class={compact ? 'flex shrink-0 items-center' : 'flex shrink-0 items-stretch border border-dark-border [&>button]:border-0'}>
  {#if recording}
    <button onclick={stop} class={`${control} px-2 !text-red-300`} aria-label={starting ? 'Cancel microphone request' : 'Stop voice input'} title="Stop voice input">
      <MicOff size={iconSize} /><span class="text-xs tabular-nums">{starting ? '…' : `${Math.floor(duration / 60)}:${String(duration % 60).padStart(2, '0')}`}</span>
    </button>
    <span role="status" class="sr-only">{starting ? 'Waiting for microphone permission' : method === 'browser' ? 'Listening with browser dictation' : 'Recording voice'}</span>
  {:else if transcribing}
    <button onclick={cancel} class={control} aria-label="Cancel transcription" title="Cancel transcription"><Loader2 size={iconSize} class="animate-spin motion-reduce:animate-none" /></button>
    <span role="status" class="sr-only">Transcribing voice</span>
  {:else}
    <button onclick={start} disabled={disabled || (method === 'browser' && !browserSupported)} class={control} aria-label={`Start voice input (${label})`} title={method === 'browser' && !browserSupported ? 'Browser dictation unavailable — choose another voice method' : `Voice input (${label})`}><Mic size={iconSize} /></button>
  {/if}
  <button bind:this={settingsButton} popovertarget={settingsId} class={`${control} !min-w-0 w-7 sm:w-5 border-l! border-dark-border/60 ${settingsOpen ? 'bg-dark-elevated text-dark-text' : ''}`} disabled={recording || transcribing || disabled} aria-label="Voice settings" aria-haspopup="dialog" aria-expanded={settingsOpen} title={`Voice settings (${label})`}><ChevronUp size={compact ? 12 : 14} class={settingsOpen ? 'rotate-180' : ''} /></button>
</div>

<div bind:this={settings} id={settingsId} popover="auto" role="dialog" aria-label="Voice input settings" onbeforetoggle={placeSettings} ontoggle={event => { settingsOpen = event.newState === 'open'; }}
  style:left={`${settingsLeft}px`} style:bottom={`${settingsBottom}px`} style:max-height={`calc(100dvh - ${settingsBottom + 12}px)`}
  class="fixed top-auto right-auto m-0 w-76 max-w-[calc(100vw-1.5rem)] overflow-y-auto border border-dark-border bg-dark-surface p-0 text-dark-text shadow-lg">
  <div class="flex items-center justify-between gap-2 border-b border-dark-border px-3 py-2">
    <div class="flex min-w-0 items-center gap-2"><Mic size={14} class="shrink-0 text-accent" /><h2 class="text-sm font-semibold">Voice input</h2><span class="truncate text-xs text-dark-text-muted">{label}</span></div>
    <button onclick={() => settings?.hidePopover()} class="inline-flex size-11 sm:size-7 items-center justify-center text-dark-text-muted hover:bg-dark-elevated hover:text-dark-text focus-visible:outline-2 focus-visible:outline-accent" aria-label="Close voice settings"><X size={14} /></button>
  </div>

  <fieldset class="px-3 pt-3">
    <legend class="mb-1.5 text-xs text-dark-text-muted">Transcription method</legend>
    <div class="flex flex-col border border-dark-border" role="radiogroup" aria-label="Transcription method">
      {#each methods as option, i}
        {@const unavailable = option.value === 'browser' && !browserSupported}
        {@const active = method === option.value}
        <button type="button" role="radio" aria-checked={active} disabled={unavailable} onclick={() => chooseMethod(option.value)}
          class={['flex min-h-11 sm:min-h-0 items-start gap-2 px-2.5 py-2 text-left focus-visible:outline-2 focus-visible:-outline-offset-2 focus-visible:outline-accent disabled:cursor-not-allowed disabled:opacity-40',
            i > 0 ? 'border-t border-dark-border' : '', active ? 'bg-dark-elevated' : 'hover:bg-dark-elevated/60']}>
          <span class={['mt-0.5 inline-flex size-3.5 shrink-0 items-center justify-center border', active ? 'border-accent' : 'border-dark-text-faint']}>
            {#if active}<span class="size-1.5 bg-accent"></span>{/if}
          </span>
          <span class="min-w-0">
            <span class={['block text-sm', active ? 'text-dark-text' : 'text-dark-text-secondary']}>{option.label}{unavailable ? ' — unavailable' : ''}</span>
            <span class="block text-xs leading-4 text-dark-text-muted">{option.hint}</span>
          </span>
        </button>
      {/each}
    </div>
  </fieldset>

  {#if method === 'browser'}
    <label class="block px-3 pt-3 text-xs text-dark-text-muted">Dictation language
      <select value={language} onchange={event => { language = event.currentTarget.value; save('at-voice-language', language); }} class="mt-1.5 h-11 sm:h-8 w-full border border-dark-border bg-dark-elevated px-2 text-base sm:text-sm text-dark-text">{#each languages as option}<option value={option.value}>{option.label}</option>{/each}</select>
    </label>
    <p class="px-3 pt-2 text-xs leading-5 text-dark-text-muted">Uses your browser’s speech service, not AT’s transcription API. It may send audio to an online service.</p>
  {:else if method !== 'openai'}
    <div class="px-3 pt-3">
      <div class="mb-1.5 text-xs text-dark-text-muted" id={`${settingsId}-model`}>Whisper model</div>
      <div class="grid grid-cols-4 border border-dark-border" role="radiogroup" aria-labelledby={`${settingsId}-model`}>
        {#each ['tiny', 'base', 'small', 'medium'] as value, i}
          <button type="button" role="radio" aria-checked={model === value} onclick={() => { model = value; save('at-voice-model', value); }}
            class={['h-11 sm:h-8 text-xs focus-visible:outline-2 focus-visible:-outline-offset-2 focus-visible:outline-accent', i > 0 ? 'border-l border-dark-border' : '',
              model === value ? 'bg-accent text-dark-base' : 'text-dark-text-secondary hover:bg-dark-elevated']}>{value}</button>
        {/each}
      </div>
      <p class="pt-2 text-xs leading-5 text-dark-text-muted">Larger models are more accurate and slower.</p>
    </div>
  {/if}

  <p class="mt-3 border-t border-dark-border px-3 py-2 text-xs leading-5 text-dark-text-muted">
    {#if !browserSupported}Browser dictation is unavailable here. {/if}Tip: your phone keyboard’s microphone or your system’s dictation shortcut also works in the message field.
  </p>
</div>
{/if}
