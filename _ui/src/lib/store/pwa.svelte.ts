interface InstallPromptEvent extends Event {
  prompt(): Promise<void>;
  userChoice: Promise<{ outcome: 'accepted' | 'dismissed' }>;
}

export const pwa = $state({
  prompt: null as InstallPromptEvent | null,
  installed: false,
  offline: false,
});

export function initializePWA() {
  // The manifest asks for fullscreen; browsers without it fall back to standalone.
  const appModes = ['fullscreen', 'standalone'].map(mode => window.matchMedia(`(display-mode: ${mode})`));
  const syncDisplay = () => { pwa.installed = appModes.some(m => m.matches) || (navigator as Navigator & { standalone?: boolean }).standalone === true; };
  syncDisplay();
  for (const m of appModes) m.addEventListener('change', syncDisplay);
  pwa.offline = !navigator.onLine;
  window.addEventListener('offline', () => { pwa.offline = true; });
  window.addEventListener('online', () => { pwa.offline = false; });
  window.addEventListener('beforeinstallprompt', event => {
    event.preventDefault();
    pwa.prompt = event as InstallPromptEvent;
  });
  window.addEventListener('appinstalled', () => { pwa.installed = true; pwa.prompt = null; });
}
