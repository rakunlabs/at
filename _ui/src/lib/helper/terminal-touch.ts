import type { Terminal } from '@xterm/xterm';

/** Where a scroll step goes: AT's scrollback, a mouse-aware program, or the arrow keys. */
export type TouchScrollTarget = 'scrollback' | 'mouse' | 'arrows';

// Finger travel before a touch counts as a scroll, so taps stay taps.
const SLOP = 8;
// Programs usually move about three lines per wheel notch, so one notch per
// line of finger travel would run away from the finger.
const LINES_PER_NOTCH = 2;
const MAX_VELOCITY = 3; // px per ms
const MIN_VELOCITY = 0.03;
const GLIDE = 325; // ms time constant of the slowdown after a flick

export function touchScrollTarget(mouseTracking: string, buffer: string): TouchScrollTarget {
  // X10 tracking reports button presses only, never the wheel.
  if (mouseTracking !== 'none' && mouseTracking !== 'x10') return 'mouse';
  return buffer === 'alternate' ? 'arrows' : 'scrollback';
}

/** Whole steps covered by the travelled pixels, and the pixels left for the next move. */
export function takeSteps(pixels: number, stepSize: number): { steps: number; rest: number } {
  if (!(stepSize > 0)) return { steps: 0, rest: 0 };
  const steps = Math.trunc(pixels / stepSize);
  return { steps, rest: pixels - steps * stepSize };
}

/**
 * Keys AT binds in a host terminal's tmux (tmuxScrollArgs in
 * internal/service/terminal/attach_linux.go): one line up or down. tmux knows
 * whether that means its history or a full-screen program; the browser cannot.
 */
export const TMUX_SCROLL_UP = '\x1b[57500~';
export const TMUX_SCROLL_DOWN = '\x1b[57501~';

/**
 * Sends the wheel, and with it touch scrolling, to tmux. A tmux client always
 * uses the alternate screen, where xterm turns the wheel into arrow keys, which
 * at a shell prompt walk the command history instead of scrolling.
 */
export function attachTmuxScroll(terminal: Terminal, container: HTMLElement, send: (data: string) => void): void {
  let rest = 0;
  terminal.attachCustomWheelEventHandler(event => {
    if (event.shiftKey || touchScrollTarget(terminal.modes.mouseTrackingMode, terminal.buffer.active.type) !== 'arrows') return true;
    event.preventDefault();
    const line = (container.querySelector('.xterm-screen')?.clientHeight ?? 0) / terminal.rows;
    const size = event.deltaMode === WheelEvent.DOM_DELTA_PIXEL ? line : event.deltaMode === WheelEvent.DOM_DELTA_PAGE ? 1 / terminal.rows : 1;
    const taken = takeSteps(rest + event.deltaY, size);
    rest = taken.rest;
    const count = Math.min(Math.abs(taken.steps), terminal.rows);
    if (count) send((taken.steps < 0 ? TMUX_SCROLL_UP : TMUX_SCROLL_DOWN).repeat(count));
    return false;
  });
}

/**
 * Keeps an element's content above the soft keyboard. iOS lays the keyboard over
 * the page without resizing it, which would hide the prompt and the key row.
 */
export function attachKeyboardInset(element: HTMLElement): () => void {
  const viewport = window.visualViewport;
  if (!viewport) return () => {};
  const update = () => {
    const box = element.getBoundingClientRect();
    const covered = Math.round(box.bottom - viewport.offsetTop - viewport.height);
    // Zooming shrinks the visual viewport too, and a panel that is mostly
    // covered is scrolled into view by the browser instead.
    const inset = viewport.scale > 1.01 || covered < 1 || box.height - covered < 100 ? 0 : covered;
    element.style.paddingBottom = inset ? `${inset}px` : '';
  };
  viewport.addEventListener('resize', update);
  viewport.addEventListener('scroll', update);
  return () => {
    viewport.removeEventListener('resize', update);
    viewport.removeEventListener('scroll', update);
  };
}

/**
 * Scrolls a terminal with one finger. xterm.js handles the mouse wheel but has
 * no touch support, so a swipe reached neither the scrollback nor a full-screen
 * program. Steps for programs are replayed as wheel events, which keeps xterm
 * in charge of the mouse protocol and the cursor key mode.
 */
export function attachTouchScroll(terminal: Terminal, container: HTMLElement): () => void {
  let source: EventTarget | null = null;
  let touchID = 0;
  let startY = 0;
  let lastX = 0;
  let lastY = 0;
  let lastTime = 0;
  let velocity = 0;
  let rest = 0;
  let scrolling = false;
  let glide = 0;

  const target = () => touchScrollTarget(terminal.modes.mouseTrackingMode, terminal.buffer.active.type);

  // Positive pixels move towards newer output, like a wheel's deltaY.
  function scrollBy(pixels: number) {
    const to = target();
    const screen = container.querySelector('.xterm-screen');
    const line = (screen?.clientHeight ?? 0) / terminal.rows;
    const taken = takeSteps(rest + pixels, to === 'mouse' ? line * LINES_PER_NOTCH : line);
    rest = taken.rest;
    if (!taken.steps) return;
    if (to === 'scrollback') {
      terminal.scrollLines(taken.steps);
      return;
    }
    for (let i = 0; i < Math.abs(taken.steps); i++) {
      terminal.element?.dispatchEvent(new WheelEvent('wheel', {
        deltaY: Math.sign(taken.steps), deltaMode: WheelEvent.DOM_DELTA_LINE,
        clientX: lastX, clientY: lastY, bubbles: true, cancelable: true,
      }));
    }
  }

  function stopGlide() {
    cancelAnimationFrame(glide);
    glide = 0;
  }

  function startGlide() {
    let previous = performance.now();
    const step = (now: number) => {
      const elapsed = Math.max(0, now - previous);
      previous = now;
      velocity *= Math.exp(-elapsed / GLIDE);
      // Arrow keys are real input: never keep sending them after the finger left.
      if (Math.abs(velocity) < MIN_VELOCITY || target() === 'arrows') { glide = 0; return; }
      scrollBy(velocity * elapsed);
      glide = requestAnimationFrame(step);
    };
    glide = requestAnimationFrame(step);
  }

  function release() {
    source?.removeEventListener('touchmove', move as EventListener);
    source?.removeEventListener('touchend', end as EventListener);
    source?.removeEventListener('touchcancel', release);
    source = null;
    scrolling = false;
  }

  function start(event: TouchEvent) {
    const gliding = glide !== 0;
    stopGlide();
    release();
    // Two fingers zoom the page, and the scrollbar has its own drag.
    if (event.touches.length !== 1 || (event.target as Element).closest?.('.scrollbar')) return;
    // Touching a gliding terminal stops it; that touch is not a click.
    if (gliding && event.cancelable) event.preventDefault();
    const touch = event.touches[0];
    touchID = touch.identifier;
    startY = lastY = touch.clientY;
    lastX = touch.clientX;
    lastTime = event.timeStamp;
    velocity = 0;
    rest = 0;
    // The renderer replaces rows while scrolling. Touch events keep going to
    // the element first touched even when it left the page, where they no
    // longer bubble to the container, so listen on that element itself.
    source = event.target;
    source?.addEventListener('touchmove', move as EventListener, { passive: false });
    source?.addEventListener('touchend', end as EventListener, { passive: false });
    source?.addEventListener('touchcancel', release);
  }

  function move(event: TouchEvent) {
    const touch = Array.from(event.touches).find(item => item.identifier === touchID);
    if (!touch || event.touches.length !== 1) { release(); return; }
    if (!scrolling) {
      if (Math.abs(touch.clientY - startY) < SLOP) return;
      scrolling = true;
    }
    if (event.cancelable) event.preventDefault();
    const pixels = lastY - touch.clientY;
    const elapsed = Math.max(1, event.timeStamp - lastTime);
    velocity = Math.max(-MAX_VELOCITY, Math.min(MAX_VELOCITY, 0.7 * (pixels / elapsed) + 0.3 * velocity));
    lastX = touch.clientX;
    lastY = touch.clientY;
    lastTime = event.timeStamp;
    scrollBy(pixels);
  }

  function end(event: TouchEvent) {
    const flicked = scrolling && event.timeStamp - lastTime < 60;
    // A scroll must not also click in the program or open the keyboard.
    if (scrolling && event.cancelable) event.preventDefault();
    release();
    if (flicked) startGlide();
  }

  container.addEventListener('touchstart', start, { passive: false });
  return () => {
    stopGlide();
    release();
    container.removeEventListener('touchstart', start);
  };
}
