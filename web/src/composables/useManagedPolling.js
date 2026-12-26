import { getCurrentInstance, onActivated, onBeforeUnmount, onDeactivated } from "vue";

import { createLatestRequestGate } from "../utils/asyncState.js";
import { createLiveRefresh } from "../utils/liveRefresh.js";

/**
 * 托管轮询与请求生命周期的通用 Composable：
 * 统一接管 createLiveRefresh、keep-alive 暂停/恢复、LatestRequestGate 与 AbortController 销毁。
 */
export function useManagedPolling(refreshTask, options = {}) {
  const { keepAlive = true, onDeactivate = null, onActivate = null, onDispose = null, ...refreshOpts } = options;
  let alive = true;
  let suspended = false;
  let resumeOnActivate = false;
  const gates = new Set();
  const abortSlots = new Set();
  const cleanups = new Set();
  const liveRefresh = createLiveRefresh(refreshTask, refreshOpts);

  function createAbortSlot() {
    let controller = null;
    let externalCleanup = null;
    const clearExternal = () => { externalCleanup?.(); externalCleanup = null; };
    const abort = () => {
      clearExternal();
      if (!controller) return;
      const prev = controller;
      controller = null;
      prev.abort();
    };
    const next = (externalSignal) => {
      abort();
      const ctrl = new AbortController();
      controller = ctrl;
      if (externalSignal) {
        const forward = () => ctrl.abort();
        if (externalSignal.aborted) forward();
        else {
          externalSignal.addEventListener?.("abort", forward, { once: true });
          externalCleanup = () => externalSignal.removeEventListener?.("abort", forward);
        }
      }
      return ctrl;
    };
    const release = (ctrl) => { if (controller === ctrl) { clearExternal(); controller = null; } };
    const slot = { next, abort, release, isCurrent: (ctrl) => controller === ctrl, current: () => controller };
    abortSlots.add(slot);
    return slot;
  }

  function registerGate(gate) { if (gate) gates.add(gate); return gate; }
  function createGate() { return registerGate(createLatestRequestGate()); }
  function onCleanup(fn) { if (typeof fn === "function") cleanups.add(fn); return fn; }
  function start(startOptions) { return alive && !suspended ? liveRefresh.start(startOptions) : Promise.resolve(false); }
  function stop() { liveRefresh.stop(); }

  function pause() {
    resumeOnActivate = resumeOnActivate || liveRefresh.isRunning();
    suspended = true;
    liveRefresh.stop();
    onDeactivate?.();
  }

  function resume({ immediate = false } = {}) {
    if (!alive) return;
    suspended = false;
    onActivate?.();
    if (resumeOnActivate) {
      resumeOnActivate = false;
      void liveRefresh.start({ immediate });
    }
  }

  function dispose() {
    if (!alive) return;
    alive = false;
    suspended = true;
    resumeOnActivate = false;
    liveRefresh.stop();
    for (const gate of gates) gate.deactivate();
    gates.clear();
    for (const slot of abortSlots) slot.abort();
    abortSlots.clear();
    for (const fn of cleanups) {
      try { fn(); } catch { /* ignore cleanup error */ }
    }
    cleanups.clear();
    onDispose?.();
  }

  if (getCurrentInstance()) {
    if (keepAlive) {
      onDeactivated(pause);
      onActivated(() => resume({ immediate: false }));
    }
    onBeforeUnmount(dispose);
  }

  return {
    liveRefresh,
    isAlive: () => alive,
    isSuspended: () => suspended,
    setSuspended: (v) => { suspended = Boolean(v); },
    start,
    stop,
    refreshNow: () => liveRefresh.refreshNow(),
    isRunning: () => liveRefresh.isRunning(),
    pause,
    resume,
    registerGate,
    createGate,
    createAbortSlot,
    onCleanup,
    dispose,
  };
}
