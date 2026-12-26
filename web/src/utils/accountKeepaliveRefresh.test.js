import test from "node:test";
import assert from "node:assert/strict";
import {
  KEEPALIVE_FAST_POLL_MS,
  KEEPALIVE_IDLE_POLL_MS,
  KEEPALIVE_STEADY_POLL_MS,
  KEEPALIVE_SYNC_ACTIVE_POLL_MS,
  createKeepaliveDueTracker,
} from "./accountKeepaliveRefresh.js";

test("accountKeepaliveRefresh uses conservative non-bursty polling intervals", () => {
  assert.equal(KEEPALIVE_FAST_POLL_MS, 10_000);
  assert.equal(KEEPALIVE_STEADY_POLL_MS, 60_000);
  assert.equal(KEEPALIVE_IDLE_POLL_MS, 120_000);
  assert.equal(KEEPALIVE_SYNC_ACTIVE_POLL_MS, 6_000);
});

test("createKeepaliveDueTracker switches between sync, due-window, steady, and idle cadences", () => {
  const tracker = createKeepaliveDueTracker();
  const baseNow = Date.parse("2026-12-27T03:00:00Z");

  assert.equal(tracker.computeIntervalMs([], baseNow), KEEPALIVE_IDLE_POLL_MS);

  const syncingRows = [{ id: 1, enabled: true, syncProgress: { active: true } }];
  assert.equal(tracker.computeIntervalMs(syncingRows, baseNow), KEEPALIVE_SYNC_ACTIVE_POLL_MS);

  const steadyRows = [
    {
      id: 2,
      enabled: true,
      meta: {
        enabled: true,
        isHealthyActive: true,
        lastAt: "2026-12-27T02:50:00Z",
        nextAt: "2026-12-27T03:10:00Z",
      },
    },
  ];
  tracker.syncRows(steadyRows, (row) => row.meta, baseNow);
  assert.equal(tracker.computeIntervalMs(steadyRows, baseNow), KEEPALIVE_STEADY_POLL_MS);

  const dueSoonNow = Date.parse("2026-12-27T03:09:59Z");
  assert.equal(tracker.computeIntervalMs(steadyRows, dueSoonNow), KEEPALIVE_FAST_POLL_MS);
});
