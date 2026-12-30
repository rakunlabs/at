<script lang="ts">
  import { onDestroy, type Snippet } from 'svelte';

  /** Fills its positioned parent and scrolls without a native scrollbar: a thin
   * thumb is drawn over the content, only while it scrolls. */
  interface Props {
    class?: string;
    children: Snippet;
  }

  let { class: className = '', children }: Props = $props();

  let visible = $state(false);
  let height = $state(0);
  let top = $state(0);
  let hideTimer: ReturnType<typeof setTimeout> | undefined;

  function handleScroll(e: Event) {
    const { clientHeight, scrollHeight, scrollTop } = e.currentTarget as HTMLElement;
    const range = scrollHeight - clientHeight;
    clearTimeout(hideTimer);
    visible = range > 1;
    if (!visible) return;
    height = Math.max(24, (clientHeight / scrollHeight) * clientHeight);
    top = Math.max(0, Math.min(1, scrollTop / range)) * (clientHeight - height);
    hideTimer = setTimeout(() => (visible = false), 700);
  }

  onDestroy(() => clearTimeout(hideTimer));
</script>

<div onscroll={handleScroll} class={['sidebar-scroller absolute inset-0 overflow-y-auto overscroll-contain', className]}>
  {@render children()}
</div>
{#if visible}
  <div
    aria-hidden="true"
    class="pointer-events-none absolute top-0 right-0 z-10 w-1 bg-dark-text-muted/70"
    style:height={`${height}px`}
    style:transform={`translateY(${top}px)`}
  ></div>
{/if}
