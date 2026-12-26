// Adaptive polling & due-window tracker for AccountsView web-keepalive schedule freshness.
// Prevents list rows from lagging behind background native-assisted web session renewals
// without requiring manual reload or route navigation.

export const KEEPALIVE_FAST_POLL_MS = 10_000;
export const KEEPALIVE_STEADY_POLL_MS = 60_000;
export const KEEPALIVE_IDLE_POLL_MS = 120_000;
export const KEEPALIVE_SYNC_ACTIVE_POLL_MS = 6_000;
export const KEEPALIVE_INFLIGHT_WINDOW_AFTER_DUE_MS = 65_000;
export const KEEPALIVE_PRE_DUE_LEAD_MS = 2_000;

function parseEpochMs(value) {
  if (!value) return NaN;
  const ms = Date.parse(String(value));
  return Number.isFinite(ms) ? ms : NaN;
}

export function createKeepaliveDueTracker() {
  const entries = new Map();

  function syncRows(rows, extractMeta, nowMs = Date.now()) {
    if (!Array.isArray(rows) || typeof extractMeta !== "function") return;
    const seenKeys = new Set();

    for (const row of rows) {
      const rawKey = row?.id ?? row?.accountId ?? row?.email;
      if (!row || row.enabled === false || row.enabled === 0) {
        if (rawKey !== undefined && rawKey !== null && rawKey !== "") {
          entries.delete(String(rawKey));
        }
        continue;
      }
      if (rawKey === undefined || rawKey === null || rawKey === "") continue;
      const key = String(rawKey);
      seenKeys.add(key);

      const meta = extractMeta(row) || {};
      const enabled = Boolean(meta.enabled || meta.isHealthyActive || meta.lastAt || meta.nextAt);
      if (!enabled) {
        entries.delete(key);
        continue;
      }

      const lastMs = parseEpochMs(meta.lastAt);
      const nextMs = parseEpochMs(meta.nextAt);
      const prev = entries.get(key);

      // When a due renewal is currently in-flight on the backend, buildWebKeepaliveDTO may
      // temporarily return a synthetic +4m anchor while last_keepalive_at has NOT advanced yet.
      // Preserve the original dueMs throughout the renewal flight window so fast polling
      // keeps checking until last_keepalive_at actually advances in the database.
      const sameLastRenewal =
        Boolean(prev)
        && Number.isFinite(prev.dueMs)
        && ((Number.isFinite(lastMs) && Number.isFinite(prev.lastMs) && lastMs === prev.lastMs)
          || (!Number.isFinite(lastMs) && !Number.isFinite(prev.lastMs)));

      if (
        sameLastRenewal
        && Number.isFinite(nextMs)
        && nextMs > prev.dueMs
        && nowMs >= prev.dueMs - KEEPALIVE_PRE_DUE_LEAD_MS
        && nowMs <= prev.dueMs + KEEPALIVE_INFLIGHT_WINDOW_AFTER_DUE_MS
      ) {
        entries.set(key, {
          ...prev,
          enabled,
          isHealthyActive: Boolean(meta.isHealthyActive),
        });
        continue;
      }

      let effectiveDueMs = nextMs;
      if (
        !prev
        && Number.isFinite(lastMs)
        && Number.isFinite(nextMs)
        && nextMs - lastMs >= 450_000
      ) {
        const inferredDueMs = nextMs - 240_000;
        if (
          nowMs >= inferredDueMs - KEEPALIVE_PRE_DUE_LEAD_MS
          && nowMs <= inferredDueMs + KEEPALIVE_INFLIGHT_WINDOW_AFTER_DUE_MS
        ) {
          effectiveDueMs = inferredDueMs;
        }
      }

      entries.set(key, {
        lastMs,
        dueMs: effectiveDueMs,
        enabled,
        isHealthyActive: Boolean(meta.isHealthyActive),
      });
    }

    for (const key of entries.keys()) {
      if (!seenKeys.has(key)) entries.delete(key);
    }
  }

  function computeIntervalMs(rows = [], nowMs = Date.now()) {
    if (
      Array.isArray(rows) &&
      rows.some((row) => row && row.enabled !== false && row.enabled !== 0 && Boolean(row?.syncProgress?.active))
    ) {
      return KEEPALIVE_SYNC_ACTIVE_POLL_MS;
    }

    let hasActiveKeepalive = false;
    let nearestFutureDeltaMs = Infinity;

    for (const state of entries.values()) {
      if (!state.enabled && !state.isHealthyActive) continue;
      hasActiveKeepalive = true;

      if (!Number.isFinite(state.dueMs)) {
        if (state.isHealthyActive) {
          nearestFutureDeltaMs = Math.min(nearestFutureDeltaMs, KEEPALIVE_FAST_POLL_MS);
        }
        continue;
      }

      const deltaMs = state.dueMs - nowMs;
      // Inside [-65s, +2s] around due timestamp: background renewal is imminent or running.
      if (deltaMs <= KEEPALIVE_PRE_DUE_LEAD_MS && deltaMs >= -KEEPALIVE_INFLIGHT_WINDOW_AFTER_DUE_MS) {
        return KEEPALIVE_FAST_POLL_MS;
      }
      if (deltaMs > KEEPALIVE_PRE_DUE_LEAD_MS && deltaMs < nearestFutureDeltaMs) {
        nearestFutureDeltaMs = deltaMs;
      }
    }

    if (nearestFutureDeltaMs <= KEEPALIVE_STEADY_POLL_MS) {
      return Math.max(KEEPALIVE_FAST_POLL_MS, Math.min(KEEPALIVE_STEADY_POLL_MS, Math.ceil(nearestFutureDeltaMs + 800)));
    }
    return hasActiveKeepalive ? KEEPALIVE_STEADY_POLL_MS : KEEPALIVE_IDLE_POLL_MS;
  }

  return {
    syncRows,
    computeIntervalMs,
    getTrackedState: (id) => entries.get(String(id)) || null,
    clear: () => entries.clear(),
  };
}
