import { computed, getCurrentInstance, onBeforeUnmount, ref, shallowRef } from "vue";
import {
  aggregateThroughputBuckets, buildCockpitEventStreamUrl, classifyEventForThroughput, classifyLegacyLogForThroughput,
  formatBucketMinuteLocal, formatMinuteBucketLabel, getRecentCockpitEvents, normalizeCockpitStreamEvent,
  rebuildThroughputWindow, resolveIncrementalCursor, summarizeThroughput,
} from "../../api/admin/events.js";
import { getAuditLogs, getRuntimeLogs } from "../../api/admin/ops.js";
import { tt } from "../../i18n/index.js";
import { useAuth } from "../../stores/auth.js";
import { buildCockpitEventFeed, resolveRiverSync } from "../useLiquidMotion.js";
import {
  createCockpitThroughputTracker, createFrameEventBatcher, createResyncCoordinator, createStreamSignals, createThroughputRepairCoordinator, dedupEventsByUid, mergeDedupEvents, parseHeartbeatPayload, resolveResyncMerge, toNonNegInt,
} from "./cockpitStreamState.js";
export {
  aggregateThroughputBuckets, classifyEventForThroughput, classifyLegacyLogForThroughput,
  formatBucketMinuteLocal, formatMinuteBucketLabel, rebuildThroughputWindow, resolveIncrementalCursor, summarizeThroughput,
};

export const COCKPIT_STREAM_STATES = Object.freeze({
  LIVE_SSE: "live_sse", RECONNECTING: "reconnecting", POLLING_FALLBACK: "polling_fallback", PAUSED: "paused",
});
const MAX_BUFFER_ITEMS = 128, MAX_FLIGHT_ITEMS = 512, MAX_DRAIN_PAGES = 16;

export function resolveStreamBadge({ connectionState = COCKPIT_STREAM_STATES.LIVE_SSE, paused = false, degradedNotice = "" } = {}) {
  if (paused || connectionState === COCKPIT_STREAM_STATES.PAUSED) return { state: COCKPIT_STREAM_STATES.PAUSED, tone: "lg-badge--warn", label: tt("已暂停", "Paused"), pulsing: false };
  if (connectionState === COCKPIT_STREAM_STATES.POLLING_FALLBACK) return { state: COCKPIT_STREAM_STATES.POLLING_FALLBACK, tone: "lg-badge--warn", label: tt("轮询降级", "Polling"), pulsing: false };
  if (connectionState === COCKPIT_STREAM_STATES.RECONNECTING) return { state: COCKPIT_STREAM_STATES.RECONNECTING, tone: "lg-badge--info", label: tt("SSE 重连中", "Reconnecting"), pulsing: true };
  if (degradedNotice) return { state: COCKPIT_STREAM_STATES.LIVE_SSE, tone: "lg-badge--warn", label: tt("流状态受限", "Limited"), pulsing: false };
  return { state: COCKPIT_STREAM_STATES.LIVE_SSE, tone: "lg-badge--ok", label: tt("SSE 实时流在线", "Live SSE"), pulsing: false };
}

export function useRealtimeCockpitStream(options = {}) {
  const maxItems = Math.max(1, toNonNegInt(options.maxItems, 36)), windowMinutes = Math.max(1, toNonNegInt(options.windowMinutes, 15));
  const pollIntervalMs = Math.max(100, toNonNegInt(options.pollIntervalMs, 30_000)), baseBackoffMs = Math.max(20, toNonNegInt(options.baseBackoffMs, 1_000));
  const maxBackoffMs = Math.max(baseBackoffMs, toNonNegInt(options.maxBackoffMs, 15_000)), maxSseFailures = Math.max(1, toNonNegInt(options.maxSseFailures, 3));
  const stableConnectionMs = Math.max(1, toNonNegInt(options.stableConnectionMs, 5_000));
  const freshHighlightMs = Math.max(60, toNonNegInt(options.freshHighlightMs, 1_400));

  const auth = options.auth || useAuth();
  const hasAuthContext = () => Boolean(options.auth || auth?.state?.sessionChecked || auth?.state?.username || auth?.state?.permissions !== null || auth?.state?.accountPermissions !== null);
  const canViewCockpit = () => !hasAuthContext() || Boolean(auth.canAnyAccount("view") || auth.canAccount(0, "view"));
  const canViewGlobal = () => !hasAuthContext() || Boolean(auth.canAccount(0, "view"));

  const nowFn = typeof options.nowFn === "function" ? options.nowFn : () => Date.now();
  const scheduleTimer = typeof options.timers?.setTimeout === "function" ? (...a) => options.timers.setTimeout(...a) : (...a) => globalThis.setTimeout(...a);
  const cancelTimer = typeof options.timers?.clearTimeout === "function" ? (...a) => options.timers.clearTimeout(...a) : (...a) => globalThis.clearTimeout(...a);
  const recentRequest = options.fetchRecentFn === undefined ? getRecentCockpitEvents : options.fetchRecentFn;
  async function fetchRecentFn(params) {
    try { return await recentRequest(params); }
    catch (err) {
      if (!params.signal.aborted && Number(err?.status ?? err?.statusCode) === 401) stop();
      throw err;
    }
  }
  const fetchRuntimeLogsFn = options.fetchRuntimeLogsFn === undefined ? getRuntimeLogs : options.fetchRuntimeLogsFn;
  const fetchAuditLogsFn = options.fetchAuditLogsFn === undefined ? getAuditLogs : options.fetchAuditLogsFn;
  const resolveEventSource = () => (options.EventSourceImpl !== undefined ? options.EventSourceImpl : globalThis.EventSource);

  const initialCursor = toNonNegInt(options.initialSeq, 0);
  const transportState = ref(COCKPIT_STREAM_STATES.RECONNECTING);
  const paused = ref(false), lastSeq = ref(initialCursor), serverLatestSeq = ref(initialCursor), lastHeartbeatAt = ref(0);
  const items = shallowRef([]), bufferedItems = shallowRef([]), freshUids = shallowRef(new Set()), degradedNotice = ref("");
  const tpTracker = createCockpitThroughputTracker({ windowMinutes, nowFn });

  let active = false, initialized = false, sseFailures = 0, recentUnsupported = false;
  let currentSource = null, reconnectTimer = null, pollTimer = null, resyncRetryTimer = null, tpRepairTimer = null, freshTimer = null;
  let lastRuntimeItems = [], lastAuditItems = [];
  const commitLiveBatch = (batch) => { if (!batch?.length) return; tpTracker.recordEvents(batch, { incrementServerBucket: true }); applyIncomingEvents(batch, { isLiveSingle: batch.length === 1, advanceCursor: true }); };
  const { onStreamSignal, emitStreamSignal, notifyBatch } = createStreamSignals();
  const liveBatcher = createFrameEventBatcher({ enabled: options.batchFrames !== false, batchMs: 200, timers: { setTimeout: scheduleTimer, clearTimeout: cancelTimer }, onFlush: commitLiveBatch, onDrain: notifyBatch });
  const resyncCoord = createResyncCoordinator({ maxFlightItems: MAX_FLIGHT_ITEMS });
  const tpRepairCoord = createThroughputRepairCoordinator();
  const abortControllers = new Map();
  const beginAbortable = (key) => { abortControllers.get(key)?.abort(); const c = new AbortController(); abortControllers.set(key, c); return c; };
  const finishAbortable = (key, c) => { if (abortControllers.get(key) === c) abortControllers.delete(key); };
  const abortAllRequests = () => { for (const c of abortControllers.values()) c.abort(); abortControllers.clear(); };
  const connectionState = computed(() => (paused.value ? COCKPIT_STREAM_STATES.PAUSED : transportState.value));
  const bufferedCount = computed(() => bufferedItems.value.length);
  const badge = computed(() => resolveStreamBadge({ connectionState: connectionState.value, paused: paused.value, degradedNotice: degradedNotice.value }));
  const throughput = computed(() => tpTracker.computeSummary());

  const cancelTpRepair = () => { if (tpRepairTimer) { cancelTimer(tpRepairTimer); tpRepairTimer = null; } abortControllers.get("tp-sync")?.abort(); abortControllers.delete("tp-sync"); tpRepairCoord.reset(); };
  const clearTimers = () => { liveBatcher.clear(); for (const t of [reconnectTimer, pollTimer, resyncRetryTimer, tpRepairTimer]) { if (t) cancelTimer(t); } reconnectTimer = pollTimer = resyncRetryTimer = tpRepairTimer = null; };
  const resetResyncState = () => { if (resyncRetryTimer) { cancelTimer(resyncRetryTimer); resyncRetryTimer = null; } resyncCoord.reset(); cancelTpRepair(); };
  const closeEventSource = () => { resetResyncState(); abortControllers.get("resync")?.abort(); if (currentSource) { try { currentSource.close(); } catch { /* noop */ } currentSource = null; } };
  const markFresh = (uids) => { if (!uids?.length) return; freshUids.value = new Set(uids); if (freshTimer) cancelTimer(freshTimer); freshTimer = scheduleTimer(() => { freshUids.value = new Set(); }, freshHighlightMs); };

  function applyIncomingEvents(incoming = [], { isLiveSingle = false, advanceCursor = false } = {}) {
    const normalized = incoming.filter(Boolean);
    if (!normalized.length && initialized) return;
    if (advanceCursor) {
      for (const ev of normalized) {
        if (ev.seq > lastSeq.value) lastSeq.value = ev.seq;
        if (ev.seq > serverLatestSeq.value) serverLatestSeq.value = ev.seq;
      }
    }
    if (!initialized && !paused.value) {
      initialized = true; items.value = mergeDedupEvents(normalized, [], maxItems);
      if (isLiveSingle && items.value.length > 0) markFresh(items.value.map((e) => e.uid));
      return;
    }
    initialized = true;
    const visibleSet = new Set(items.value.map((e) => e.uid)), unseen = normalized.filter((e) => !visibleSet.has(e.uid));
    if (!unseen.length) return;
    if (paused.value) { bufferedItems.value = mergeDedupEvents(unseen, bufferedItems.value, MAX_BUFFER_ITEMS); return; }
    items.value = mergeDedupEvents(unseen, items.value, maxItems);
    markFresh(unseen.map((e) => e.uid));
  }

  function applyIncrementalRecent(recent, { requestSinceSeq, requestLimit, previousLatest }) {
    const pendingLive = liveBatcher.drain();
    const nextItems = (recent?.items || []).map(normalizeCockpitStreamEvent).filter(Boolean);
    const rawLatest = toNonNegInt(recent?.latest_seq ?? recent?.latestSeq, 0);
    const step = resolveIncrementalCursor({ cursorSeq: lastSeq.value, requestSinceSeq, requestLimit, serverLatestSeq: rawLatest, items: nextItems });
    if (step.serverReset && (lastSeq.value > requestSinceSeq || serverLatestSeq.value > previousLatest || pendingLive.length)) {
      commitLiveBatch(pendingLive);
      return { hasMoreBacklog: false };
    }
    if (step.serverReset) {
      tpTracker.resetEpoch();
      lastSeq.value = step.nextCursorSeq; serverLatestSeq.value = step.serverLatestSeq;
      const { hasServerTp } = tpTracker.applySnapshot(recent, nextItems);
      tpTracker.recordEvents(nextItems, { incrementServerBucket: !hasServerTp });
      initialized = true;
      if (paused.value) { items.value = []; bufferedItems.value = mergeDedupEvents(nextItems, [], MAX_BUFFER_ITEMS); }
      else { bufferedItems.value = []; items.value = mergeDedupEvents(nextItems, [], maxItems); }
      return step;
    }
    lastSeq.value = step.nextCursorSeq;
    serverLatestSeq.value = Math.max(serverLatestSeq.value, step.serverLatestSeq);
    const { hasServerTp } = tpTracker.applySnapshot(recent, nextItems);
    tpTracker.recordEvents(nextItems, { incrementServerBucket: !hasServerTp });
    applyIncomingEvents(nextItems);
    commitLiveBatch(pendingLive);
    return step;
  }

  function applyResyncSnapshot(recent, snapCtx) {
    liveBatcher.drain();
    const merged = resolveResyncMerge({
      recent, flightEvents: snapCtx.flightEvents, evictedEvents: snapCtx.evictedEvents,
      baseCursor: snapCtx.baseCursor, currentCursor: lastSeq.value, forceRestart: snapCtx.forceRestart,
    });
    if (merged.isProcessRestart) { if (!snapCtx.liveResetApplied) tpTracker.resetEpoch(); lastSeq.value = merged.nextCursor; serverLatestSeq.value = merged.nextCursor; }
    else { lastSeq.value = merged.nextCursor; serverLatestSeq.value = Math.max(serverLatestSeq.value, merged.nextCursor); }
    const { hasServerTp } = tpTracker.applySnapshot(recent, merged.snapshotItems, merged.statsAfterSnap);
    tpTracker.recordEvents(merged.snapshotItems, { incrementServerBucket: !hasServerTp });
    if (merged.statsAfterSnap.length > 0) tpTracker.recordEvents(merged.statsAfterSnap, { incrementServerBucket: true });
    initialized = true;
    const poolSource = paused.value ? bufferedItems.value : items.value;
    const retainedLive = poolSource.filter((e) => e?._resyncEpoch === snapCtx.epoch && (e?.seq || 0) > merged.snapshotCursor);
    const allItems = [...merged.flightAfterSnap, ...retainedLive, ...merged.snapshotItems];
    if (merged.isProcessRestart && !snapCtx.liveResetApplied) {
      if (paused.value) { items.value = []; bufferedItems.value = mergeDedupEvents(allItems, [], MAX_BUFFER_ITEMS); }
      else { bufferedItems.value = []; items.value = mergeDedupEvents(allItems, [], maxItems); }
    } else if (paused.value) {
      const visibleSet = new Set(items.value.map((e) => e.uid));
      bufferedItems.value = mergeDedupEvents(allItems.filter((e) => !visibleSet.has(e.uid)), bufferedItems.value, MAX_BUFFER_ITEMS);
    } else { items.value = mergeDedupEvents(allItems, [], maxItems); }
    return merged;
  }

  async function drainRecentPages({ signal } = {}) {
    for (let page = 0; page < MAX_DRAIN_PAGES; page += 1) {
      const reqSince = lastSeq.value, previousLatest = serverLatestSeq.value;
      const recent = await fetchRecentFn({ limit: maxItems, sinceSeq: reqSince, signal });
      if (!active || signal?.aborted) return false;
      const { hasMoreBacklog } = applyIncrementalRecent(recent, { requestSinceSeq: reqSince, requestLimit: maxItems, previousLatest });
      if (!hasMoreBacklog) break;
    }
    return true;
  }

  async function pollLegacy({ signal } = {}) {
    if (!canViewGlobal()) return false;
    if (typeof fetchRuntimeLogsFn !== "function" && typeof fetchAuditLogsFn !== "function") return false;
    const [logsRes, auditRes] = await Promise.allSettled([
      typeof fetchRuntimeLogsFn === "function" ? fetchRuntimeLogsFn({ limit: 32, signal }) : Promise.resolve({ items: [] }),
      typeof fetchAuditLogsFn === "function" ? fetchAuditLogsFn({ limit: 16, signal }) : Promise.resolve({ items: [] }),
    ]);
    if (!active || signal?.aborted) return false;
    const riverSync = resolveRiverSync({ logsSettled: logsRes, auditSettled: auditRes, prevRuntimeItems: lastRuntimeItems, prevAuditItems: lastAuditItems });
    lastRuntimeItems = riverSync.runtimeItems; lastAuditItems = riverSync.auditItems; degradedNotice.value = riverSync.notice;
    const fullFeed = buildCockpitEventFeed({ runtimeLogs: riverSync.runtimeItems, auditLogs: riverSync.auditItems, limit: Math.max(maxItems, 48) });
    tpTracker.clearServerThroughput();
    tpTracker.recordEvents(fullFeed, { legacyLogs: true });
    applyIncomingEvents(fullFeed.slice(0, maxItems));
    return !riverSync.degraded;
  }

  async function fetchFallbackSnapshot() {
    if (!active || !canViewCockpit()) return false;
    const controller = beginAbortable("poll"), { signal } = controller;
    try {
      if (!recentUnsupported && typeof recentRequest === "function") {
        try {
          if (!(await drainRecentPages({ signal }))) return false;
          degradedNotice.value = ""; emitStreamSignal({ type: "resync" }); return true;
        } catch (err) {
          if (!active || err?.name === "AbortError" || signal.aborted) return false;
          if (canViewGlobal() && [404, 405, 501].includes(Number(err?.status || err?.statusCode || 0))) recentUnsupported = true;
        }
      }
      const legacyOk = canViewGlobal() ? await pollLegacy({ signal }) : false;
      if (legacyOk) emitStreamSignal({ type: "resync" });
      return legacyOk;
    } finally { finishAbortable("poll", controller); }
  }

  function scheduleNextPoll() {
    if (!active || transportState.value !== COCKPIT_STREAM_STATES.POLLING_FALLBACK) return;
    if (pollTimer) cancelTimer(pollTimer);
    pollTimer = scheduleTimer(async () => {
      if (!active || transportState.value !== COCKPIT_STREAM_STATES.POLLING_FALLBACK) return;
      await fetchFallbackSnapshot(); if (active) scheduleNextPoll();
    }, pollIntervalMs);
  }

  async function enterPollingFallback({ immediate = true } = {}) {
    if (!active) return;
    closeEventSource();
    if (reconnectTimer) { cancelTimer(reconnectTimer); reconnectTimer = null; }
    transportState.value = COCKPIT_STREAM_STATES.POLLING_FALLBACK;
    if (immediate) await fetchFallbackSnapshot();
    if (active) scheduleNextPoll();
  }

  function openEventSource() {
    if (!active || !canViewCockpit()) return;
    const EventSourceCtor = resolveEventSource();
    if (typeof EventSourceCtor !== "function" || recentUnsupported) { void enterPollingFallback({ immediate: true }); return; }
    closeEventSource();
    const streamUrl = buildCockpitEventStreamUrl({ sinceSeq: lastSeq.value, apiPrefix: options.apiPrefix, adminPath: options.adminPath });
    let es;
    try { es = new EventSourceCtor(streamUrl, { withCredentials: true }); } catch { void enterPollingFallback({ immediate: true }); return; }
    currentSource = es;
    let openedAt = null;
    es.addEventListener("open", () => { if (active && currentSource === es) { openedAt = nowFn(); transportState.value = COCKPIT_STREAM_STATES.LIVE_SSE; degradedNotice.value = ""; } });

    function runTpRepair(esRef, opts) {
      if (!active || currentSource !== esRef || typeof recentRequest !== "function" || recentUnsupported || resyncCoord.inFlight) return;
      if (tpRepairTimer) { cancelTimer(tpRepairTimer); tpRepairTimer = null; }
      const gen = tpRepairCoord.begin(opts), ctrl = beginAbortable("tp-sync"), { signal } = ctrl;
      const scheduleRetry = (fails) => {
        if (!fails) return;
        if (fails >= maxSseFailures) { void enterPollingFallback({ immediate: true }); return; }
        tpRepairTimer = scheduleTimer(() => { tpRepairTimer = null; runTpRepair(esRef); }, Math.min(maxBackoffMs, baseBackoffMs * 2 ** (fails - 1)));
      };
      void (async () => {
        try {
          const r = await fetchRecentFn({ limit: 1, sinceSeq: 0, signal });
          if (!active || signal.aborted || currentSource !== esRef || resyncCoord.inFlight) return;
          const out = tpRepairCoord.resolve(gen, r);
          if (out.status === "epoch_reset") { runResyncFetch(esRef); return; }
          if (out.status === "retry") { scheduleRetry(out.failures); return; }
          if (out.status === "applied") {
            const pendingLive = liveBatcher.drain();
            const { hasServerTp } = tpTracker.applySnapshot(r, [], out.postEvents);
            const combinedForTp = hasServerTp ? dedupEventsByUid(out.postEvents, pendingLive) : pendingLive;
            if (combinedForTp.length > 0) tpTracker.recordEvents(combinedForTp, { incrementServerBucket: hasServerTp });
            if (pendingLive.length > 0) applyIncomingEvents(pendingLive, { isLiveSingle: pendingLive.length === 1, advanceCursor: true });
            if (out.needFollowup) runTpRepair(esRef, { minSeq: out.snapSeq, requiredSeq: out.nextRequiredSeq });
          }
        } catch (err) {
          if (!active || err?.name === "AbortError" || signal.aborted || currentSource !== esRef || resyncCoord.inFlight) return;
          scheduleRetry(tpRepairCoord.markFailure(gen));
        } finally { finishAbortable("tp-sync", ctrl); }
      })();
    }

    function runResyncFetch(esRef) {
      if (!active || currentSource !== esRef || typeof recentRequest !== "function" || recentUnsupported) return;
      liveBatcher.flush(); cancelTpRepair();
      if (resyncRetryTimer) { cancelTimer(resyncRetryTimer); resyncRetryTimer = null; }
      const gen = resyncCoord.begin(lastSeq.value), controller = beginAbortable("resync"), { signal } = controller;
      void (async () => {
        try {
          const recent = await fetchRecentFn({ limit: Math.max(maxItems, 40), sinceSeq: 0, signal });
          if (!active || signal.aborted || currentSource !== esRef || gen !== resyncCoord.generation) return;
          const snapCtx = resyncCoord.complete(gen);
          if (!snapCtx) return;
          const merged = applyResyncSnapshot(recent, snapCtx);
          degradedNotice.value = "";
          if (snapCtx.statsOverflowed && snapCtx.maxDroppedStatsSeq > merged.snapshotCursor) {
            runTpRepair(esRef, { minSeq: merged.snapshotCursor, requiredSeq: snapCtx.maxDroppedStatsSeq, seedEvents: merged.statsAfterSnap });
          }
        } catch (err) {
          if (!active || err?.name === "AbortError" || signal.aborted || currentSource !== esRef) return;
          const failCount = resyncCoord.markFailure(gen);
          if (!failCount) return;
          if (failCount >= maxSseFailures) { void enterPollingFallback({ immediate: true }); return; }
          resyncRetryTimer = scheduleTimer(() => { resyncRetryTimer = null; runResyncFetch(esRef); }, Math.min(maxBackoffMs, baseBackoffMs * 2 ** (failCount - 1)));
        } finally { finishAbortable("resync", controller); }
      })();
    }

    es.addEventListener("cockpit_event", (evt) => {
      if (!active || currentSource !== es) return;
      try {
        const normalized = normalizeCockpitStreamEvent(typeof evt?.data === "string" ? JSON.parse(evt.data) : evt?.data);
        if (!normalized) return;
        const lastIdSeq = toNonNegInt(evt?.lastEventId, 0);
        if (lastIdSeq > normalized.seq) normalized.seq = lastIdSeq;
        if (normalized.seq > 0 && openedAt !== null && nowFn() - openedAt >= stableConnectionMs) sseFailures = 0;
        transportState.value = COCKPIT_STREAM_STATES.LIVE_SSE; degradedNotice.value = "";
        if (resyncCoord.inFlight) {
          const { detectedFirstRestart, epoch } = resyncCoord.recordFlight(normalized);
          normalized._resyncEpoch = epoch;
          if (detectedFirstRestart) {
            liveBatcher.clear();
            tpTracker.resetEpoch(); items.value = []; bufferedItems.value = []; lastSeq.value = 0; serverLatestSeq.value = 0;
          }
        } else if (tpRepairCoord.inFlight) {
          tpRepairCoord.record(normalized);
        }
        liveBatcher.push(normalized);
      } catch { /* ignore malformed frame */ }
    });
    es.addEventListener("resync", () => { if (!active || currentSource !== es) return; emitStreamSignal({ type: "resync" }); runResyncFetch(es); });
    es.addEventListener("heartbeat", (evt) => {
      if (!active || currentSource !== es) return;
      lastHeartbeatAt.value = nowFn();
      if (transportState.value !== COCKPIT_STREAM_STATES.LIVE_SSE) transportState.value = COCKPIT_STREAM_STATES.LIVE_SSE;
      const { hbTimeMs, hbTp, hbSeq } = parseHeartbeatPayload(evt?.data);
      if (hbSeq > serverLatestSeq.value) serverLatestSeq.value = hbSeq;
      if (hbTp && hbSeq > 0) { const pendingLive = liveBatcher.drain(); tpTracker.applyHeartbeat(hbTimeMs, hbTp, hbSeq); commitLiveBatch(pendingLive); }
      else { if (hbTp) liveBatcher.flush(); tpTracker.applyHeartbeat(hbTimeMs, hbTp, hbSeq); }
    });
    es.addEventListener("error", () => {
      if (!active || currentSource !== es) return;
      closeEventSource(); sseFailures += 1;
      if (sseFailures >= maxSseFailures) { void enterPollingFallback({ immediate: true }); return; }
      transportState.value = COCKPIT_STREAM_STATES.RECONNECTING;
      const delay = Math.min(maxBackoffMs, baseBackoffMs * 2 ** (sseFailures - 1));
      reconnectTimer = scheduleTimer(() => { reconnectTimer = null; if (active) openEventSource(); }, delay);
    });
  }

  async function start() {
    if (active || !canViewCockpit()) return;
    active = true; sseFailures = 0; clearTimers();
    if (typeof resolveEventSource() !== "function") { await enterPollingFallback({ immediate: true }); return; }
    transportState.value = COCKPIT_STREAM_STATES.RECONNECTING;
    if (typeof recentRequest === "function" && !recentUnsupported) {
      const controller = beginAbortable("start"), { signal } = controller;
      try {
        if (!(await drainRecentPages({ signal }))) return;
        degradedNotice.value = "";
      } catch (err) {
        if (!active || err?.name === "AbortError" || signal.aborted) return;
        const status = Number(err?.status || err?.statusCode || 0);
        if ([403, 404, 405, 501].includes(status)) {
          if (canViewGlobal() && [404, 405, 501].includes(status)) recentUnsupported = true;
          await enterPollingFallback({ immediate: true }); return;
        }
      } finally { finishAbortable("start", controller); }
    }
    if (active) openEventSource();
  }

  function stop() {
    active = false; clearTimers();
    if (freshTimer) { cancelTimer(freshTimer); freshTimer = null; }
    abortAllRequests(); closeEventSource();
  }

  async function refresh() {
    if (!active || !canViewCockpit()) return;
    tpTracker.syncClock();
    if (transportState.value === COCKPIT_STREAM_STATES.POLLING_FALLBACK) {
      await fetchFallbackSnapshot(); if (active) scheduleNextPoll(); return;
    }
    if (typeof recentRequest === "function" && !recentUnsupported) {
      const controller = beginAbortable("refresh"), { signal } = controller;
      try { await drainRecentPages({ signal }); } catch { /* keep live SSE active */ } finally { finishAbortable("refresh", controller); }
    }
  }

  function togglePause() {
    paused.value = !paused.value;
    if (!paused.value && bufferedItems.value.length > 0) {
      const prevSet = new Set(items.value.map((e) => e.uid)), released = bufferedItems.value;
      bufferedItems.value = []; items.value = mergeDedupEvents(released, items.value, maxItems);
      markFresh(items.value.filter((e) => !prevSet.has(e.uid)).map((e) => e.uid));
    }
  }

  if (getCurrentInstance()) onBeforeUnmount(stop);
  if (options.autoStart) void start();
  return {
    connectionState, transportState, paused, lastSeq, cursorSeq: lastSeq, serverLatestSeq,
    lastHeartbeatAt, items, bufferedCount, freshUids, degradedNotice, badge, throughput,
    start, stop, refresh, togglePause, onStreamSignal,
  };
}
