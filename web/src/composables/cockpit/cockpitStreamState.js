import { ref, shallowRef } from "vue";
import { isApprovalStreamSignal } from "../useApprovalRealtimeSync.js";

import {
  aggregateThroughputBuckets,
  classifyEventForThroughput,
  isEventCountedInThroughput,
  normalizeCockpitStreamEvent,
  normalizeCockpitThroughput,
  parseMinuteLabelToEpochMinute,
  parseServerTimestampMs,
  rebuildThroughputWindow,
  summarizeThroughput,
} from "../../api/admin/events.js";

const MAX_LOCAL_HISTORY = 512;

export function toNonNegInt(v, fb = 0) {
  const n = Number(v);
  return Number.isFinite(n) && n >= 0 ? Math.trunc(n) : fb;
}

export function mergeDedupEvents(incoming = [], existing = [], limit = 36) {
  const seen = new Set();
  const combined = [];
  for (const item of [...incoming, ...existing]) {
    if (item?.uid && !seen.has(item.uid)) {
      seen.add(item.uid);
      combined.push(item);
    }
  }
  combined.sort((a, b) =>
    (a.seq || 0) > 0 && (b.seq || 0) > 0 && b.seq !== a.seq
      ? b.seq - a.seq
      : (b.sortTime || 0) - (a.sortTime || 0),
  );
  return combined.slice(0, Math.max(1, toNonNegInt(limit, 36)));
}

export function createCockpitThroughputTracker({ windowMinutes = 15, nowFn = () => Date.now() } = {}) {
  const serverThroughput = shallowRef(null);
  const localHistory = shallowRef([]);
  const legacyLogMode = ref(false);
  const clockNow = ref(nowFn());
  const countedServerUids = new Set();
  let clockOffsetMs = 0;
  let lastWindowMinute = -1;
  let snapshotWatermarkSeq = 0;
  let latestEventSeq = 0;

  function rememberUid(uid) {
    if (!uid) return;
    countedServerUids.add(uid);
    if (countedServerUids.size > MAX_LOCAL_HISTORY * 2) {
      countedServerUids.delete(countedServerUids.values().next().value);
    }
  }

  function syncClock({ exactServerMs = 0, minServerMs = 0 } = {}) {
    const localNow = nowFn();
    if (exactServerMs > 0) {
      clockOffsetMs = exactServerMs - localNow;
    } else if (minServerMs > localNow + clockOffsetMs) {
      clockOffsetMs = minServerMs - localNow;
    }
    const nextNow = localNow + clockOffsetMs;
    const nextMin = Math.floor(nextNow / 60_000);
    if (!serverThroughput.value) {
      if (Math.floor(clockNow.value / 60_000) !== nextMin) {
        clockNow.value = nextNow;
      }
      return nextNow;
    }
    if (nextMin !== lastWindowMinute) {
      clockNow.value = nextNow;
      lastWindowMinute = nextMin;
      serverThroughput.value = rebuildThroughputWindow(serverThroughput.value, {
        windowMinutes,
        nowMs: nextNow,
      });
    }
    return nextNow;
  }

  function resetEpoch() {
    clockOffsetMs = 0;
    clearServerThroughput();
    localHistory.value = [];
  }

  function clearServerThroughput() {
    lastWindowMinute = -1;
    snapshotWatermarkSeq = latestEventSeq = 0;
    countedServerUids.clear();
    serverThroughput.value = null;
  }

  function publishServerWindow(throughput, nowMs) {
    lastWindowMinute = Math.floor(nowMs / 60_000);
    clockNow.value = nowMs;
    const next = rebuildThroughputWindow({ ...throughput, source: "server" }, { windowMinutes, nowMs });
    const previous = serverThroughput.value?.buckets;
    if (previous?.length === next.buckets.length && next.buckets.every((bucket, i) => {
      const old = previous[i];
      return old.epochMinute === bucket.epochMinute && old.events === bucket.events &&
        old.sync_ok === bucket.sync_ok && old.alias_created === bucket.alias_created && old.errors === bucket.errors;
    })) return;
    serverThroughput.value = next;
    if (localHistory.value.length) localHistory.value = [];
  }

  function applySnapshot(recent, nextItems = [], replay = []) {
    const seq = nextItems.reduce((max, ev) => Math.max(max, toNonNegInt(ev?.seq)),
      toNonNegInt(recent?.latest_seq ?? recent?.latestSeq));
    // A repair may trail live events only when the caller can replay the gap.
    if (seq < snapshotWatermarkSeq || (seq < latestEventSeq && !replay.some((ev) => ev.seq >= latestEventSeq))) {
      return { nowMs: clockNow.value, hasServerTp: Boolean(serverThroughput.value), stale: true };
    }
    const nextTp = normalizeCockpitThroughput(recent?.throughput, recent?.buckets_15m);
    const exactServerMs = parseServerTimestampMs(
      recent?.server_time ?? recent?.time ?? recent?.timestamp,
    );
    const maxItemMs = nextItems.reduce((m, e) => Math.max(m, e?.sortTime || 0), 0);
    let nowMs = syncClock({ exactServerMs, minServerMs: maxItemMs });
    if (!nextTp) return { nowMs, hasServerTp: false };

    if (exactServerMs === 0 && nextTp.buckets.length > 0) {
      const lastLabel = nextTp.buckets[nextTp.buckets.length - 1]?.minute;
      const lastEpochMin = parseMinuteLabelToEpochMinute(lastLabel, Math.floor(nowMs / 60_000));
      if (lastEpochMin !== null) {
        if (nextTp.buckets.length === windowMinutes && lastEpochMin !== Math.floor(nowMs / 60_000)) {
          nowMs = syncClock({ exactServerMs: lastEpochMin * 60_000 + (nowFn() % 60_000) });
        } else if (nextTp.buckets.length < windowMinutes && lastEpochMin > Math.floor(nowMs / 60_000)) {
          nowMs = syncClock({ minServerMs: lastEpochMin * 60_000 });
        }
      }
    }
    countedServerUids.clear();
    for (const ev of nextItems) rememberUid(ev?.uid);
    snapshotWatermarkSeq = seq;
    publishServerWindow(nextTp, nowMs);
    return { nowMs, hasServerTp: true, snapshotWatermarkSeq };
  }

  function applyHeartbeat(hbTimeMs = 0, hbTp = null, hbSeq = 0) {
    const seq = toNonNegInt(hbSeq);
    if ((hbTp || seq) && seq < Math.max(snapshotWatermarkSeq, latestEventSeq)) return clockNow.value;
    const nowMs = syncClock({ exactServerMs: hbTimeMs });
    if (hbTp) {
      snapshotWatermarkSeq = seq;
      publishServerWindow(hbTp, nowMs);
    }
    return nowMs;
  }

  function recordLocalHistory(events, legacyLogs, nowMs) {
    if (legacyLogMode.value !== legacyLogs) {
      legacyLogMode.value = legacyLogs;
      localHistory.value = [];
    }
    const cutoff = nowMs - (windowMinutes + 5) * 60_000;
    const seen = new Set();
    const merged = [];
    for (const ev of [...events, ...localHistory.value]) {
      if (!ev?.uid || seen.has(ev.uid) || (ev.sortTime > 0 && ev.sortTime < cutoff)) continue;
      seen.add(ev.uid);
      merged.push(ev);
      if (merged.length >= MAX_LOCAL_HISTORY) break;
    }
    localHistory.value = merged;
  }

  function recordEvents(events = [], { incrementServerBucket = false, legacyLogs = false } = {}) {
    if (incrementServerBucket && !legacyLogs) {
      for (const ev of events) latestEventSeq = Math.max(latestEventSeq, toNonNegInt(ev?.seq));
    }
    const maxEvMs = legacyLogs ? 0 : events.reduce((m, e) => Math.max(m, e?.sortTime || 0), 0);
    const nowMs = syncClock({ minServerMs: maxEvMs });
    // Legacy polling starts with its own log feed after clearing the server window.
    if (!serverThroughput.value) {
      recordLocalHistory(events, legacyLogs, nowMs);
      return;
    }
    if (incrementServerBucket) {
      const currentMin = Math.floor(nowMs / 60_000);
      // syncClock already advanced the window, whose length comes from the server.
      const base = serverThroughput.value;
      const startMin = currentMin - (base.buckets.length - 1);
      let buckets = null;
      for (const ev of events) {
        if (!ev || (ev.uid && countedServerUids.has(ev.uid))) continue;
        const evSeq = toNonNegInt(ev.seq, 0);
        if (evSeq > 0 && evSeq <= snapshotWatermarkSeq) continue;
        rememberUid(ev.uid);
        if (!isEventCountedInThroughput(ev, { legacyLogs })) continue;
        const key = classifyEventForThroughput(ev);
        const evMin = Math.floor((ev.sortTime > 0 ? ev.sortTime : nowMs) / 60_000);
        if (evMin >= startMin && evMin <= currentMin) {
          if (!buckets) buckets = base.buckets.slice();
          const idx = evMin - startMin;
          const prev = buckets[idx];
          const target = { ...prev };
          const prevFloor =
            toNonNegInt(target.sync_ok) +
            toNonNegInt(target.alias_created) +
            toNonNegInt(target.errors);
          target.events = Math.max(toNonNegInt(target.events), prevFloor) + 1;
          if (key) target[key] = toNonNegInt(target[key]) + 1;
          buckets[idx] = target;
        }
      }
      if (buckets) {
        serverThroughput.value = { ...base, buckets, buckets_15m: buckets };
      }
    }
  }

  function computeSummary() {
    if (serverThroughput.value) return summarizeThroughput(serverThroughput.value);
    const nowMs = clockNow.value;
    const raw = aggregateThroughputBuckets(localHistory.value, {
      windowMinutes,
      nowMs,
      legacyLogs: legacyLogMode.value,
    });
    return summarizeThroughput(raw, { windowMinutes, nowMs });
  }

  return {
    syncClock,
    resetEpoch,
    clearServerThroughput,
    applySnapshot,
    applyHeartbeat,
    recordEvents,
    computeSummary,
  };
}

export function resolveResyncMerge({
  recent,
  flightEvents = [],
  evictedEvents = [],
  baseCursor = 0,
  currentCursor = 0,
  forceRestart = false,
} = {}) {
  const snapshotItems = (recent?.items || []).map(normalizeCockpitStreamEvent).filter(Boolean);
  const rawLatest = toNonNegInt(recent?.latest_seq ?? recent?.latestSeq, 0);
  const maxSnapItemSeq = snapshotItems.reduce((m, e) => Math.max(m, e.seq || 0), 0);
  const snapshotCursor = Math.max(rawLatest, maxSnapItemSeq);
  const allSeenFlight = [...evictedEvents, ...flightEvents].filter((e) => Boolean(e) && (e.seq || 0) > 0);
  const sawResetSeqInFlight =
    baseCursor > 0 && allSeenFlight.some((e) => e.seq <= baseCursor);
  const isProcessRestart =
    Boolean(forceRestart) || sawResetSeqInFlight || (baseCursor > 0 && snapshotCursor < baseCursor);

  const flightAfterSnap = flightEvents.filter((e) => Boolean(e) && (e.seq || 0) > snapshotCursor);
  const statsAfterSnap = allSeenFlight.filter((e) => e.seq > snapshotCursor);
  const maxFlightSeq = allSeenFlight.reduce((m, e) => Math.max(m, e.seq || 0), 0);

  if (isProcessRestart) {
    const nextCursor = Math.max(snapshotCursor, maxFlightSeq);
    return { isProcessRestart: true, snapshotCursor, snapshotItems, flightAfterSnap, statsAfterSnap, nextCursor };
  }

  const nextCursor = Math.max(toNonNegInt(currentCursor, 0), snapshotCursor, maxFlightSeq);
  return { isProcessRestart: false, snapshotCursor, snapshotItems, flightAfterSnap, statsAfterSnap, nextCursor };
}

export function createResyncCoordinator({ maxFlightItems = 512, maxEvictedStats = 4096 } = {}) {
  let generation = 0;
  let epoch = 0;
  let inFlight = false;
  let baseCursor = 0;
  let sawRestart = false;
  let liveResetApplied = false;
  let overflowed = false;
  let statsOverflowed = false;
  let maxDroppedStatsSeq = 0;
  let failures = 0;
  let flightBuffer = [];
  let evictedBuffer = [];

  function reset() {
    generation += 1;
    inFlight = false;
    baseCursor = 0;
    sawRestart = false;
    liveResetApplied = false;
    overflowed = false;
    statsOverflowed = false;
    maxDroppedStatsSeq = 0;
    failures = 0;
    flightBuffer = [];
    evictedBuffer = [];
  }

  function begin(currentCursor = 0) {
    if (!inFlight) {
      epoch += 1;
      baseCursor = toNonNegInt(currentCursor, 0);
      sawRestart = false;
      liveResetApplied = false;
      overflowed = false;
      statsOverflowed = false;
      maxDroppedStatsSeq = 0;
      failures = 0;
      flightBuffer = [];
      evictedBuffer = [];
    }
    inFlight = true;
    generation += 1;
    return generation;
  }

  function recordFlight(ev) {
    if (!inFlight || !ev) return { detectedFirstRestart: false, epoch };
    let detectedFirstRestart = false;
    if (baseCursor > 0 && (ev.seq || 0) > 0 && ev.seq <= baseCursor) {
      sawRestart = true;
      if (!liveResetApplied) {
        liveResetApplied = true;
        detectedFirstRestart = true;
      }
    }
    if (flightBuffer.length >= maxFlightItems) {
      const oldest = flightBuffer.shift();
      overflowed = true;
      if (oldest) {
        if (evictedBuffer.length >= maxEvictedStats) {
          const dropped = evictedBuffer.shift();
          statsOverflowed = true;
          if ((dropped?.seq || 0) > maxDroppedStatsSeq) maxDroppedStatsSeq = dropped.seq;
        }
        evictedBuffer.push(oldest);
      }
    }
    flightBuffer.push(ev);
    return { detectedFirstRestart, epoch };
  }

  function complete(gen) {
    if (gen !== generation) return null;
    const state = {
      epoch,
      flightEvents: flightBuffer.slice(),
      evictedEvents: evictedBuffer.slice(),
      baseCursor,
      forceRestart: sawRestart,
      liveResetApplied,
      overflowed,
      statsOverflowed,
      maxDroppedStatsSeq,
    };
    inFlight = false;
    sawRestart = false;
    liveResetApplied = false;
    overflowed = false;
    statsOverflowed = false;
    maxDroppedStatsSeq = 0;
    failures = 0;
    flightBuffer = [];
    evictedBuffer = [];
    return state;
  }

  function markFailure(gen) {
    if (gen !== generation) return 0;
    failures += 1;
    return failures;
  }

  return {
    get inFlight() { return inFlight; },
    get generation() { return generation; },
    get sawRestart() { return sawRestart; },
    get liveResetApplied() { return liveResetApplied; },
    reset,
    begin,
    recordFlight,
    complete,
    markFailure,
  };
}

export function createThroughputRepairCoordinator({ maxRepairBuffer = 4608 } = {}) {
  let generation = 0;
  let inFlight = false;
  let minEpochSeq = 0;
  let targetSeq = 0;
  let maxDroppedSeq = 0;
  let failures = 0;
  let events = [];

  function reset() {
    generation += 1;
    inFlight = false;
    minEpochSeq = 0;
    targetSeq = 0;
    maxDroppedSeq = 0;
    failures = 0;
    events = [];
  }

  function begin({ minSeq = 0, requiredSeq = 0, seedEvents = [] } = {}) {
    if (!inFlight) {
      minEpochSeq = toNonNegInt(minSeq, 0);
      targetSeq = toNonNegInt(requiredSeq, 0);
      maxDroppedSeq = 0;
      failures = 0;
      events = [];
      for (const ev of seedEvents) {
        if (ev && (ev.seq || 0) > 0) events.push(ev);
      }
      if (events.length > maxRepairBuffer) {
        events = events.slice(events.length - maxRepairBuffer);
      }
    } else {
      targetSeq = Math.max(targetSeq, toNonNegInt(requiredSeq, 0));
    }
    inFlight = true;
    generation += 1;
    return generation;
  }

  function record(ev) {
    if (!inFlight || !ev || (ev.seq || 0) <= 0) return;
    if (events.length >= maxRepairBuffer) {
      const dropped = events.shift();
      if ((dropped?.seq || 0) > maxDroppedSeq) maxDroppedSeq = dropped.seq;
    }
    events.push(ev);
  }

  function resolve(gen, recent) {
    if (gen !== generation) return { status: "stale" };
    const snapItems = (recent?.items || []).map(normalizeCockpitStreamEvent).filter(Boolean);
    const maxItemSeq = snapItems.reduce((m, e) => Math.max(m, e.seq || 0), 0);
    const snapSeq = Math.max(toNonNegInt(recent?.latest_seq ?? recent?.latestSeq, 0), maxItemSeq);
    if (minEpochSeq > 0 && snapSeq < minEpochSeq) {
      reset();
      return { status: "epoch_reset", snapSeq };
    }
    if (snapSeq < targetSeq || !(recent?.throughput || recent?.buckets_15m)) {
      failures += 1;
      return { status: "retry", failures };
    }
    const postEvents = events.filter((e) => (e?.seq || 0) > snapSeq);
    const needFollowup = maxDroppedSeq > snapSeq;
    const nextRequiredSeq = maxDroppedSeq;
    inFlight = false;
    minEpochSeq = 0;
    targetSeq = 0;
    maxDroppedSeq = 0;
    failures = 0;
    events = [];
    return { status: "applied", snapSeq, postEvents, needFollowup, nextRequiredSeq };
  }

  function markFailure(gen) {
    if (gen !== generation) return 0;
    failures += 1;
    return failures;
  }

  return {
    get inFlight() { return inFlight; },
    get generation() { return generation; },
    reset,
    begin,
    record,
    resolve,
    markFailure,
  };
}

export function createStreamSignals() {
  const listeners = new Set();
  function onStreamSignal(fn) {
    if (typeof fn !== "function") return () => {};
    listeners.add(fn);
    return () => listeners.delete(fn);
  }
  function emitStreamSignal(signal) {
    for (const fn of listeners) {
      try { fn(signal); } catch { /* isolate subscribers */ }
    }
  }
  function notifyBatch(events) {
    if (!listeners.size || !events.length) return;
    const event = events.find((event) => isApprovalStreamSignal({ event })) || events[0];
    emitStreamSignal({ type: "event", event, events });
  }
  return { onStreamSignal, emitStreamSignal, notifyBatch };
}

export function createFrameEventBatcher({ onFlush, onDrain, requestAnimationFrameImpl, cancelAnimationFrameImpl, enabled = true, batchMs = 0, timers = globalThis } = {}) {
  const schedule = !enabled ? null : batchMs > 0 ? (fn) => timers.setTimeout(fn, batchMs) : typeof requestAnimationFrameImpl === "function"
    ? requestAnimationFrameImpl
    : (enabled && typeof globalThis.requestAnimationFrame === "function" ? globalThis.requestAnimationFrame.bind(globalThis) : null);
  const cancel = batchMs > 0 ? (id) => timers.clearTimeout(id) : typeof cancelAnimationFrameImpl === "function"
    ? cancelAnimationFrameImpl
    : (typeof globalThis.cancelAnimationFrame === "function" ? globalThis.cancelAnimationFrame.bind(globalThis) : null);
  let queue = [];
  let frameId = null;

  function drain() {
    if (frameId !== null && cancel) cancel(frameId);
    frameId = null;
    if (!queue.length) return [];
    const batch = queue;
    queue = [];
    onDrain?.(batch);
    return batch;
  }
  function flush() {
    const batch = drain();
    if (!batch.length) return;
    onFlush?.(batch);
  }
  function push(item) {
    if (!schedule) {
      onDrain?.([item]);
      onFlush?.([item]);
      return;
    }
    queue.push(item);
    if (frameId === null) {
      frameId = schedule(() => {
        frameId = null;
        flush();
      });
    }
  }
  function clear() {
    if (frameId !== null && cancel) cancel(frameId);
    frameId = null;
    queue = [];
  }
  return { push, flush, drain, clear };
}

export function parseHeartbeatPayload(rawData) {
  let hbTimeMs = 0, hbTp = null, hbSeq = 0;
  if (typeof rawData === "string" && rawData.startsWith("{")) {
    try {
      const hb = JSON.parse(rawData);
      hbSeq = toNonNegInt(hb?.latest_seq ?? hb?.seq, 0);
      hbTimeMs = parseServerTimestampMs(hb?.time ?? hb?.server_time ?? hb?.timestamp ?? hb?.occurred_at);
      hbTp = normalizeCockpitThroughput(hb?.throughput, hb?.buckets_15m);
    } catch { /* noop */ }
  }
  return { hbTimeMs, hbTp, hbSeq };
}

export function dedupEventsByUid(...lists) {
  const seen = new Set();
  const merged = [];
  for (const list of lists) {
    if (!Array.isArray(list)) continue;
    for (const ev of list) {
      if (!ev) continue;
      if (ev.uid) {
        if (seen.has(ev.uid)) continue;
        seen.add(ev.uid);
      }
      merged.push(ev);
    }
  }
  return merged;
}
