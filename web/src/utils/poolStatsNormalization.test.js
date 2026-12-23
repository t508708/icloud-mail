import test from "node:test";
import assert from "node:assert/strict";
import {
  buildIntentServiceScoreboard,
  normalizePoolIntentStats,
} from "../api/admin/poolIntents.js";
import { normalizePoolCommercialReport } from "../api/admin/commercialReport.js";
import { buildPoolLeasesPath } from "../api/pool.js";
import { resolvePoolMembersScopeBreakdown } from "./poolProjectOverview.js";

test("normalizePoolIntentStats parses summary, observed_services, and items cleanly", () => {
  const stats = normalizePoolIntentStats({
    data: {
      window: "all_time",
      updated_at: "2026-12-22T12:00:00Z",
      summary: {
        window: "all_time",
        updated_at: "2026-12-22T12:00:00Z",
        intent_total: 0,
        intent_fulfilled: 0,
        intent_waiting: 0,
        intent_expired: 0,
        intent_cancelled: 0,
        intent_hit_rate: 0,
        intent_avg_fulfill_ms: 0,
        pool_available: 6955,
        pool_enrolled: 9748,
        claims_24h: 14,
        claims_7d: 14,
        claims_30d: 44,
        claims_all_time: 10052,
        messages_24h: 41,
        messages_7d: 120,
        messages_all_time: 3200,
        otp_24h: 21,
        otp_7d: 60,
        otp_all_time: 1850,
        standard_projects_enabled: 2,
      },
      items: [],
      observed_services: [
        {
          service: "chatgpt",
          source: "standard_pool",
          requests: 0,
          fulfilled: 0,
          waiting: 0,
          expired: 0,
          cancelled: 0,
          hit_rate: 0,
          avg_fulfill_ms: 0,
          standard_claims: 2793,
          standard_claims_30d: 44,
          messages_24h: 41,
          otp_24h: 21,
          otp_all_time: 1850,
        },
      ],
    },
  });

  assert.equal(stats.window, "all_time");
  assert.equal(stats.totalRequests, 0);
  assert.equal(stats.summary.hasSummary, true);
  assert.equal(stats.summary.poolAvailable, 6955);
  assert.equal(stats.summary.poolEnrolled, 9748);
  assert.equal(stats.summary.claims24h, 14);
  assert.equal(stats.summary.claims30d, 44);
  assert.equal(stats.summary.claimsAllTime, 10052);
  assert.equal(stats.summary.messages24h, 41);
  assert.equal(stats.summary.otp24h, 21);
  assert.equal(stats.summary.otpAllTime, 1850);
  assert.equal(stats.summary.standardProjectsEnabled, 2);
  assert.equal(stats.observedServices.length, 1);
  assert.equal(stats.observedServices[0].source, "standard_pool");
  assert.equal(stats.observedServices[0].standardClaims, 2793);
  assert.equal(stats.observedServices[0].standardClaims30d, 44);
  assert.equal(stats.observedServices[0].otp24h, 21);
});

test("normalizePoolIntentStats degrades safely on empty or unready payloads", () => {
  const empty = normalizePoolIntentStats(null);
  assert.equal(empty.available, true);
  assert.equal(empty.unready, false);
  assert.equal(empty.window, "all_time");
  assert.equal(empty.totalRequests, 0);
  assert.equal(empty.summary.hasSummary, false);
  assert.deepEqual(empty.observedServices, []);

  const unready = normalizePoolIntentStats({ available: false, unready: true });
  assert.equal(unready.available, false);
  assert.equal(unready.unready, true);
  assert.equal(unready.summary.hasSummary, false);
});

test("buildIntentServiceScoreboard merges standard_pool observed_services without altering totalRequests", () => {
  const stats = normalizePoolIntentStats({
    items: [
      { service: "claude", source: "intent", requests: 10, fulfilled: 8, avg_fulfill_ms: 2400 },
    ],
    observed_services: [
      {
        service: "chatgpt",
        source: "standard_pool",
        requests: 0,
        standard_claims: 2793,
        standard_claims_30d: 44,
        messages_24h: 41,
        otp_24h: 21,
        otp_all_time: 1850,
      },
      {
        service: "deepseek",
        source: "standard_pool",
        requests: 0,
        standard_claims: 12,
        otp_24h: 3,
      },
    ],
  });

  const board = buildIntentServiceScoreboard(stats);
  const chatgpt = board.find((s) => s.service === "chatgpt");
  const claude = board.find((s) => s.service === "claude");
  const deepseek = board.find((s) => s.service === "deepseek");

  assert.ok(chatgpt);
  assert.equal(chatgpt.source, "standard_pool");
  assert.equal(chatgpt.totalRequests, 0);
  assert.equal(chatgpt.standardClaims, 2793);
  assert.equal(chatgpt.otp24h, 21);

  assert.ok(claude);
  assert.equal(claude.source, "intent");
  assert.equal(claude.totalRequests, 10);
  assert.equal(claude.hitRate, 80);

  assert.ok(deepseek);
  assert.equal(deepseek.totalRequests, 0);
  assert.equal(deepseek.standardClaims, 12);
});

test("normalizePoolCommercialReport parses window_start, window_end, and current_occupied_aliases", () => {
  const report = normalizePoolCommercialReport({
    period: "month",
    window_start: "2026-12-01T00:00:00Z",
    window_end: "2026-12-22T12:00:00Z",
    totals: {
      client_count: 2,
      active_clients: 2,
      claim_requests_in_window: 44,
      claims_in_window: 44,
      commits_in_window: 40,
      peak_alias_occupancy: 12,
      current_occupied_aliases: 2793,
      webhook_deliveries: 0,
      webhook_failed: 0,
    },
    clients: [
      {
        client_id: "cli_1",
        project: "chatgpt",
        enabled: true,
        claim_requests_in_window: 44,
        claims_in_window: 44,
        commits_in_window: 40,
        active_leases: 0,
        peak_alias_occupancy: 12,
        current_occupied_aliases: 2793,
        webhook_deliveries: 0,
      },
      {
        client_id: "cli_2",
        project: "apple",
        enabled: true,
        claims_in_window: 0,
        commits_in_window: 0,
        peak_alias_occupancy: 0,
        current_occupied_aliases: 0,
        webhook_deliveries: 0,
      },
    ],
  });

  assert.equal(report.period, "month");
  assert.equal(report.windowStart, "2026-12-01T00:00:00Z");
  assert.equal(report.windowEnd, "2026-12-22T12:00:00Z");
  assert.equal(report.summary.peakActiveLeases, 12);
  assert.equal(report.summary.totalCurrentOccupiedAliases, 2793);
  assert.equal(report.items[0].currentOccupiedAliases, 2793);
  assert.equal(report.items[1].currentOccupiedAliases, 0);
});

test("buildPoolLeasesPath passes include_released=false and include_released=true accurately", () => {
  const activeOnly = buildPoolLeasesPath({ include_released: false, limit: 20, offset: 0 });
  assert.match(activeOnly, /(?:^|[?&])include_released=false(?:&|$)/);

  const withReleased = buildPoolLeasesPath({ includeReleased: true, limit: 50, offset: 50 });
  assert.match(withReleased, /(?:^|[?&])include_released=true(?:&|$)/);

  const stringFalse = buildPoolLeasesPath({ include_released: "false" });
  assert.match(stringFalse, /(?:^|[?&])include_released=false(?:&|$)/);

  const omitted = buildPoolLeasesPath({ limit: 50, offset: 0 });
  assert.doesNotMatch(omitted, /include_released=/);
});

test("resolvePoolMembersScopeBreakdown splits suspended, disabled aliases, and eligible unpooled counts", () => {
  const split = resolvePoolMembersScopeBreakdown({
    total: 9748,
    suspended_count: 466,
    disabled_alias_count: 1,
    unpooled_eligible_count: 0,
    excluded_inactive_count: 467,
  });
  assert.equal(split.hasSplitFields, true);
  assert.equal(split.suspendedCount, 466);
  assert.equal(split.disabledAliasCount, 1);
  assert.equal(split.unpooledEligibleCount, 0);

  const legacy = resolvePoolMembersScopeBreakdown({
    total: 9748,
    excluded_inactive_count: 467,
  });
  assert.equal(legacy.hasSplitFields, false);
  assert.equal(legacy.excludedInactiveCount, 467);
});
