import { onActivated, onBeforeUnmount, onDeactivated, onMounted } from "vue";
import { setPendingApprovalNotificationCount } from "../stores/notifications.js";

const APPROVAL_ACTION_RE =
  /challenge|approval|aps_approval|2fa|auth_challenge|trusted_device/i;
const SYNC_ACTION_RE = /sync|keepalive|self_heal|heal|account|device|store|icloud|family|readiness/i;
const approvalListeners = new Set();

if (typeof window !== "undefined") {
  window.addEventListener("icloud:api-mutation", (event) => {
    emitApprovalChanged({ ...(event?.detail || {}), source: "api-mutation" });
  });
}

function signalMatches(signal, pattern) {
  if (!signal || typeof signal !== "object") return false;
  const matches = [
    signal.type,
    signal.kind,
    signal.topic,
    signal.action,
    signal.event?.action,
    signal.event?.category,
    signal.event?.kind,
    signal.event?.type,
  ].some((val) => pattern.test(String(val || "")));
  return matches || (Array.isArray(signal.events) && signal.events.some((event) => signalMatches({ event }, pattern)));
}

export function isApprovalStreamSignal(signal) {
  return signalMatches(signal, APPROVAL_ACTION_RE);
}

export function isResyncStreamSignal(signal) {
  return signal?.type === "resync";
}

export function isViewSyncStreamSignal(signal) {
  return isResyncStreamSignal(signal) || isApprovalStreamSignal(signal) || signalMatches(signal, SYNC_ACTION_RE);
}

export function emitApprovalChanged(payload = {}) {
  for (const listener of approvalListeners) {
    try {
      listener(payload);
    } catch {
      // Isolate listener errors so one view never blocks global sync
    }
  }
}

export function onApprovalChanged(listener) {
  if (typeof listener !== "function") return () => {};
  approvalListeners.add(listener);
  return () => {
    approvalListeners.delete(listener);
  };
}

export function createDebouncedApprovalScheduler(task, { delayMs = 120, timers } = {}) {
  const waitMs = Math.max(0, Number(delayMs) || 0);
  const setTimer = typeof timers?.setTimeout === "function" ? (...a) => timers.setTimeout(...a) : (...a) => globalThis.setTimeout(...a);
  const clearTimer = typeof timers?.clearTimeout === "function" ? (...a) => timers.clearTimeout(...a) : (...a) => globalThis.clearTimeout(...a);
  let timer = null;
  let lastMeta = undefined;

  function cancel() {
    if (timer !== null) {
      clearTimer(timer);
      timer = null;
    }
  }

  function flush(meta) {
    cancel();
    const arg = meta !== undefined ? meta : lastMeta;
    lastMeta = undefined;
    return task(arg);
  }

  function schedule(meta) {
    lastMeta = meta;
    cancel();
    timer = setTimer(() => {
      timer = null;
      const arg = lastMeta;
      lastMeta = undefined;
      void task(arg);
    }, waitMs);
  }

  return { schedule, flush, cancel };
}

export function syncApprovalBadgeFromList(res, { accountId = "", purpose = "", status = "pending", formatHeadline } = {}) {
  const hasNarrowFilter = Boolean(String(accountId || "").trim() || String(purpose || "").trim() || status !== "pending");
  if (!hasNarrowFilter && res && res.pendingCount != null && Number.isFinite(Number(res.pendingCount))) {
    const count = Math.max(0, Number(res.pendingCount) || 0);
    const headline = typeof formatHeadline === "function" ? formatHeadline(count) : "";
    setPendingApprovalNotificationCount(count, headline);
    return true;
  }
  emitApprovalChanged({ source: "inbox-load" });
  return false;
}

export function createApprovalRefreshScheduler(task, { delayMs = 120, sseIntervalMs = 2500, timers = globalThis, now = Date.now } = {}) {
  let timer = null, pending = null, running = null, runningBackground = false, activeToken = 0, lastStarted = null;
  let dueAt = 0;
  const isBackground = (meta) => meta?.source === "sse" && !isApprovalStreamSignal(meta.signal) && !isResyncStreamSignal(meta.signal);
  const clear = () => { if (timer !== null) timers.clearTimeout(timer); timer = null; };
  function canStartNow(meta) {
    if (!meta) return false;
    if (!running) return true;
    // High-priority user/approval/resync refreshes preempt slow background SSE refreshes
    // instead of stalling behind up to 15s background GETs; views guard freshness via requestSeq.
    return runningBackground && !isBackground(meta);
  }
  function arm() {
    clear();
    if (!pending || !canStartNow(pending)) return;
    timer = timers.setTimeout(() => { timer = null; void run().catch(() => {}); }, Math.max(0, dueAt - now()));
  }
  function run() {
    clear();
    if (!pending || !canStartNow(pending)) return running;
    const meta = pending;
    const background = isBackground(meta);
    pending = null;
    lastStarted = now();
    const token = ++activeToken;
    runningBackground = background;
    const promise = Promise.resolve().then(() => task(meta)).finally(() => {
      if (token !== activeToken) return;
      running = null;
      runningBackground = false;
      if (pending && isBackground(pending)) dueAt = Math.max(dueAt, lastStarted + sseIntervalMs);
      arm();
    });
    running = promise;
    return promise;
  }
  function schedule(meta = {}) {
    const background = isBackground(meta);
    if (background && pending && !isBackground(pending)) return;
    const wasPending = Boolean(pending);
    pending = meta;
    if (!background) dueAt = now() + delayMs;
    else if (!wasPending) dueAt = Math.max(now(), (lastStarted ?? now()) + sseIntervalMs);
    arm();
  }
  function cancel() { clear(); pending = null; activeToken += 1; running = null; runningBackground = false; }
  return { schedule, cancel };
}

export function useApprovalViewAutoRefresh(refreshFn, { delayMs = 120, sseIntervalMs = 2500, ignoreSources = [], approvalOnly = false } = {}) {
  const ignored = new Set(ignoreSources);
  const scheduler = createApprovalRefreshScheduler(refreshFn, { delayMs, sseIntervalMs });
  let unsubscribe = null;

  const bind = () => {
    if (unsubscribe) return;
    unsubscribe = onApprovalChanged((payload) => {
      if (payload?.source && ignored.has(payload.source)) return;
      if (approvalOnly && payload?.source === "sse" && !isApprovalStreamSignal(payload.signal) && !isResyncStreamSignal(payload.signal)) return;
      scheduler.schedule(payload);
    });
  };

  const unbind = () => {
    scheduler.cancel();
    if (unsubscribe) {
      unsubscribe();
      unsubscribe = null;
    }
  };

  onMounted(bind);
  onActivated(bind);
  if (typeof onDeactivated === "function") onDeactivated(unbind);
  onBeforeUnmount(unbind);
  return { bind, unbind, cancel: scheduler.cancel };
}
