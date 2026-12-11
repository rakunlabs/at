<script lang="ts">
  import { onMount } from 'svelte';
  import { router } from 'svelte-spa-router';
  import { settingsLinkVisible, configurationLinks } from '../helper/navigation';

  // Like the app sidebar: the native scrollbar is hidden (so it never takes or
  // gives back width) and an overlay thumb shows only while scrolling.
  let scroller = $state<HTMLElement | null>(null);
  let scrollThumbVisible = $state(false);
  let scrollThumbHeight = $state(0);
  let scrollThumbTop = $state(0);
  let scrollHideTimer: ReturnType<typeof setTimeout> | null = null;

  function updateScrollThumb() {
    if (!scroller) return;
    const { clientHeight, scrollHeight, scrollTop } = scroller;
    if (scrollHeight <= clientHeight + 1) {
      scrollThumbHeight = 0;
      scrollThumbTop = 0;
      scrollThumbVisible = false;
      return;
    }

    scrollThumbHeight = Math.max(24, (clientHeight / scrollHeight) * clientHeight);
    const maxThumbTop = clientHeight - scrollThumbHeight;
    scrollThumbTop = (scrollTop / (scrollHeight - clientHeight)) * maxThumbTop;
  }

  function handleScroll() {
    updateScrollThumb();
    if (scrollThumbHeight === 0) return;
    scrollThumbVisible = true;
    if (scrollHideTimer) clearTimeout(scrollHideTimer);
    scrollHideTimer = setTimeout(() => {
      scrollThumbVisible = false;
      scrollHideTimer = null;
    }, 700);
  }

  onMount(() => {
    let frame = requestAnimationFrame(updateScrollThumb);
    const refresh = () => {
      cancelAnimationFrame(frame);
      frame = requestAnimationFrame(updateScrollThumb);
    };
    const observer = new ResizeObserver(refresh);
    if (scroller) observer.observe(scroller);
    // The link list changes once the feature catalog loads.
    const mutations = new MutationObserver(refresh);
    if (scroller) mutations.observe(scroller, { childList: true });
    return () => {
      mutations.disconnect();
      cancelAnimationFrame(frame);
      observer.disconnect();
      if (scrollHideTimer) clearTimeout(scrollHideTimer);
    };
  });
</script>
<aside class="grain-background flex flex-col min-h-0 min-w-0 overflow-hidden border-b sm:border-b-0 sm:border-r border-dark-border bg-dark-base p-3">
  <!-- No "Settings" heading: the navbar already titles the page and the shell's
       sidebar now marks Settings as the current section, which is also the way
       back to the settings index. -->
  <div class="relative flex flex-col min-h-0 min-w-0 sm:flex-1">
    <nav bind:this={scroller} onscroll={handleScroll} aria-label="Settings" class="sidebar-scroller flex sm:flex-col min-h-0 min-w-0 sm:flex-1 overflow-x-auto sm:overflow-x-hidden sm:overflow-y-auto overscroll-contain gap-1">
      {#each configurationLinks.filter(item => settingsLinkVisible(item.path)) as item}<a href={`#${item.path}`} aria-current={router.location === item.path ? 'page' : undefined} class={['shrink-0 px-2 py-2 text-xs focus-visible:outline-2 focus-visible:outline-accent', router.location === item.path ? 'bg-dark-elevated font-semibold text-dark-text' : 'text-dark-text-muted hover:bg-dark-surface hover:text-dark-text']}>{item.label}</a>{/each}
    </nav>
    {#if scrollThumbHeight > 0}
      <div
        aria-hidden="true"
        class={['pointer-events-none absolute top-0 -right-2 z-10 w-1 bg-dark-text-muted/70', scrollThumbVisible ? 'hidden sm:block' : 'hidden']}
        style={`height: ${scrollThumbHeight}px; transform: translateY(${scrollThumbTop}px);`}
      ></div>
    {/if}
  </div>
</aside>
