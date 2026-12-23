<script lang="ts">
  let { data = $bindable(), providers = [], workflow }: { data: Record<string, any>; providers?: any[]; workflow?: any } = $props();
</script>

<div>
  <label class="block">
    <span class="text-[11px] font-medium text-dark-text-muted">Provider</span>
  <select
    bind:value={data.provider}
    class="mt-0.5 w-full px-2 py-1 text-xs border border-dark-border-subtle focus:outline-none focus:ring-1 focus:ring-dark-border-subtle"
  >
    <option value="">Select provider</option>
    {#each providers as p}
      <option value={p.key}>{p.key}</option>
    {/each}
  </select></label>
</div>
<div>
  <label class="block">
    <span class="text-[11px] font-medium text-dark-text-muted">Model</span>
  <input
    type="text"
    list="audio-generate-models"
    bind:value={data.model}
    class="mt-0.5 w-full px-2 py-1 text-xs border border-dark-border-subtle focus:outline-none focus:ring-1 focus:ring-dark-border-subtle"
    placeholder="gpt-realtime-2.1-mini"
  /></label>
  {#if ['tts-1', 'tts-1-hd', 'gpt-4o-mini-tts'].includes(data.model)}
    <p class="mt-1 text-[11px] leading-relaxed text-amber-400">OpenAI stops serving {data.model} on 2027-01-06. From then on AT uses gpt-realtime-2.1-mini for OpenAI providers, so the voice will sound different. Switch now to hear it first.
      <button type="button" class="underline" onclick={() => { data.model = 'gpt-realtime-2.1-mini'; if (['fable', 'nova', 'onyx'].includes(data.voice)) data.voice = 'marin'; if (data.speed > 1.5) data.speed = 1.5; }}>Switch</button></p>
  {/if}
  <datalist id="audio-generate-models">
    <option value="gpt-realtime-2.1-mini"></option>
    <option value="gpt-realtime-2.1"></option>
    <option value="gpt-4o-mini-tts"></option>
    <option value="tts-1"></option>
    <option value="tts-1-hd"></option>
  </datalist>
</div>
<div>
  <label class="block">
    <span class="text-[11px] font-medium text-dark-text-muted">Voice</span>
  <input
    type="text"
    list="audio-generate-voices"
    bind:value={data.voice}
    class="mt-0.5 w-full px-2 py-1 text-xs border border-dark-border-subtle focus:outline-none focus:ring-1 focus:ring-dark-border-subtle"
    placeholder="marin"
  /></label>
  <datalist id="audio-generate-voices">
    {#each ['marin', 'cedar', 'alloy', 'ash', 'ballad', 'coral', 'echo', 'sage', 'shimmer', 'verse'] as voice}
      <option value={voice}></option>
    {/each}
  </datalist>
  <div class="mt-0.5 text-[10px] text-dark-text-muted">A built-in voice name or a custom voice ID (voice_…). fable, nova and onyx exist only on the Speech API models, which OpenAI shuts down on 2027-01-06.</div>
</div>
<div>
  <label class="block">
    <span class="text-[11px] font-medium text-dark-text-muted">Response Format</span>
  <select
    bind:value={data.response_format}
    class="mt-0.5 w-full px-2 py-1 text-xs border border-dark-border-subtle focus:outline-none focus:ring-1 focus:ring-dark-border-subtle"
  >
    <option value="mp3">mp3</option>
    <option value="opus">opus</option>
    <option value="aac">aac</option>
    <option value="flac">flac</option>
    <option value="wav">wav</option>
    <option value="pcm">pcm</option>
  </select></label>
</div>
<div>
  <label class="block">
    <span class="text-[11px] font-medium text-dark-text-muted">Speed</span>
  <input
    type="number"
    bind:value={data.speed}
    class="mt-0.5 w-full px-2 py-1 text-xs border border-dark-border-subtle focus:outline-none focus:ring-1 focus:ring-dark-border-subtle"
    min="0.25"
    max="4.0"
    step="0.25"
    placeholder="1.0"
  /></label>
</div>
<div>
  <label class="block">
    <span class="text-[11px] font-medium text-dark-text-muted">Instructions</span>
  <textarea
    bind:value={data.instructions}
    rows="2"
    class="mt-0.5 w-full px-2 py-1 text-xs border border-dark-border-subtle focus:outline-none focus:ring-1 focus:ring-dark-border-subtle"
    placeholder="Speak calmly, like a narrator"
  ></textarea></label>
  <div class="mt-0.5 text-[10px] text-dark-text-muted">Tone and delivery. Not supported by tts-1 and tts-1-hd.</div>
</div>
<!-- Port descriptions -->
<div class="border-t border-dark-border pt-2 mt-2 space-y-2">
  <div>
    <span class="text-[11px] font-medium text-dark-text-muted">Input Ports</span>
    <div class="mt-1 space-y-1">
      <div title="Text content to convert to speech.">
        <span class="text-[11px] font-mono font-medium text-dark-text-secondary">text</span>
        <span class="text-[10px] text-dark-text-muted ml-1">— Text to synthesize (required)</span>
        <div class="text-[10px] font-mono text-dark-text-muted ml-2 mt-0.5">string</div>
      </div>
    </div>
  </div>
  <div>
    <span class="text-[11px] font-medium text-dark-text-muted">Output Ports</span>
    <div class="mt-1 space-y-1">
      <div title="Generated audio data.">
        <span class="text-[11px] font-mono font-medium text-dark-text-secondary">output</span>
        <span class="text-[10px] text-dark-text-muted ml-1">— Audio data (base64 or binary)</span>
        <div class="text-[10px] font-mono text-dark-text-muted ml-2 mt-0.5">{"{ audio: string, format: string }"}</div>
      </div>
    </div>
  </div>
</div>
