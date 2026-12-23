const preloaded = new WeakSet();

// Fetch only the destination view chunk, never mailbox data or credentials.
export function preloadRoute(route) {
  if (globalThis.navigator?.connection?.saveData) return;
  for (const record of route?.matched || []) {
    const component = record?.components?.default;
    if (typeof component !== "function" || preloaded.has(component)) continue;
    preloaded.add(component);
    void Promise.resolve().then(component).catch(() => preloaded.delete(component));
  }
}

export function preloadRoutePath(router, path) {
  if (!router || !path || typeof router.resolve !== "function") return;
  if (globalThis.navigator?.connection?.saveData) return;
  try {
    const resolved = router.resolve(path);
    if (resolved) preloadRoute(resolved);
  } catch {
    // Ignore unresolvable route targets during speculative preload
  }
}

export function createHoverRoutePreloader({ delayMs = 140, win = globalThis } = {}) {
  const timers = typeof win?.setTimeout === "function" ? win : globalThis;
  const waitMs = Math.max(0, Number(delayMs) || 0);
  let pending = null;

  function cancel(path) {
    if (!pending || (path !== undefined && pending.path !== path)) return;
    const job = pending;
    pending = null;
    if (job.timer !== null) timers.clearTimeout?.(job.timer);
    if (job.idle !== null) win?.cancelIdleCallback?.(job.idle);
  }

  function schedule(router, path) {
    if (pending && pending.router === router && pending.path === path) return;
    cancel();
    if (!router || !path || win?.navigator?.connection?.saveData) return;
    const job = { router, path, timer: null, idle: null };
    pending = job;
    function run() {
      // Some WebViews expose requestIdleCallback without its cancellation API.
      if (pending !== job) return;
      pending = null;
      if (!win?.navigator?.connection?.saveData) preloadRoutePath(router, path);
    }
    job.timer = timers.setTimeout(() => {
      if (pending !== job) return;
      job.timer = null;
      if (typeof win?.requestIdleCallback === "function") {
        job.idle = win.requestIdleCallback(run, { timeout: 300 });
      } else {
        run();
      }
    }, waitMs);
  }

  return { schedule, cancel };
}
