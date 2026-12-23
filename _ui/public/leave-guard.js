// Asks before leaving a page with unsaved work. Loaded as a classic script so
// it registers before the application modules: the router reacts to hashchange
// from the moment it loads, and window listeners run in registration order.
// Pages use src/lib/helper/leave-guard.ts.
(() => {
  let restoring = false;
  const route = hash => hash.split('?')[0];
  window.addEventListener('hashchange', event => {
    if (restoring) { restoring = false; event.stopImmediatePropagation(); return; }
    // Some pages announce query changes with a plain event without URLs.
    if (!window.atLeaveGuard || !event.oldURL) return;
    const previous = new URL(event.oldURL).hash;
    if (route(previous) === route(location.hash)) return;
    const question = window.atLeaveGuard();
    if (!question || confirm(question)) return;
    event.stopImmediatePropagation();
    restoring = true;
    location.hash = previous;
  });
  window.addEventListener('beforeunload', event => {
    if (window.atLeaveGuard?.()) event.preventDefault();
  });
})();
