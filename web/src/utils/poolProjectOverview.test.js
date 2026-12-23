import test from "node:test";
import assert from "node:assert/strict";
import {
  indexProjectOverviews,
  resolveClaimableTone,
  resolveClientOverview,
  summarizePoolAccountAutoEnroll,
  summarizePoolProjects,
} from "./poolProjectOverview.js";

test("indexProjectOverviews indexes backend projects and preserves pool availability", () => {
  const indexed = indexProjectOverviews({
    days: 30,
    pool_available: 6955,
    projects: [
      {
        client_id: "cli_chatgpt",
        project: "chatgpt",
        enabled: true,
        expired: false,
        webhook_enabled: false,
        pool_available: 6955,
        claimable_now: 6955,
        claimable_limit_reason: "",
        used_active: 2793,
        used_suspended: 463,
        leasing_now: 0,
        shared_aliases: 0,
        total_used_all_time: 10052,
        claims_today: 0,
        claims_24h: 14,
        claims_in_window: 14,
        last_claim_at: "2026-12-21T21:38:00Z",
      },
    ],
  });

  assert.equal(indexed.days, 30);
  assert.equal(indexed.poolAvailable, 6955);
  assert.equal(indexed.byClientId.size, 1);
  const chat = indexed.byClientId.get("cli_chatgpt");
  assert.equal(chat.usedActive, 2793);
  assert.equal(chat.usedSuspended, 463);
  assert.equal(chat.claimsInWindow, 14);
  assert.equal(chat.totalUsedAllTime, 10052);
});

test("summarizePoolProjects filters out zero-noise projects from highlight pills", () => {
  const clients = [
    { id: "c_default", project: "default", enabled: true },
    { id: "c_chat", project: "chatgpt", enabled: true },
    { id: "c_apple", project: "apple", enabled: true },
    { id: "c_ds", project: "DeepSeek", enabled: false },
  ];
  const indexed = indexProjectOverviews({
    days: 7,
    pool_available: 6955,
    projects: [
      { client_id: "c_default", project: "default", enabled: true, claimable_now: 6955, used_active: 0, claims_in_window: 0 },
      { client_id: "c_chat", project: "chatgpt", enabled: true, claimable_now: 6955, used_active: 2793, used_suspended: 463, claims_in_window: 14, total_used_all_time: 10052 },
      { client_id: "c_apple", project: "apple", enabled: true, claimable_now: 6955, shared_aliases: 12, used_active: 0, claims_in_window: 0 },
      { client_id: "c_ds", project: "DeepSeek", enabled: false, claimable_now: 0, claimable_limit_reason: "disabled" },
    ],
  });

  const summary = summarizePoolProjects(clients, indexed.byClientId, indexed.poolAvailable);
  assert.equal(summary.sharedPoolAvailable, 6955);
  assert.equal(summary.totalProjects, 4);
  assert.equal(summary.enabledProjects, 3);
  assert.equal(summary.activeProjects, 2);
  assert.equal(summary.totalUsedActive, 2793);
  assert.equal(summary.totalUsedSuspended, 463);
  assert.equal(summary.totalSharedAliases, 12);
  assert.equal(summary.totalClaimsInWindow, 14);
  assert.equal(summary.totalUsedAllTime, 10052);
  assert.deepEqual(
    summary.highlightedProjects.map((p) => p.project),
    ["chatgpt", "apple"],
  );
});

test("resolveClaimableTone and fallback overview handle limits and disabled/expired states", () => {
  assert.equal(resolveClaimableTone({ claimableNow: 100, claimableLimitReason: "" }), "success");
  assert.equal(resolveClaimableTone({ claimableNow: 5, claimableLimitReason: "daily_limit" }), "warning");
  assert.equal(resolveClaimableTone({ claimableNow: 0, claimableLimitReason: "daily_limit" }), "danger");
  assert.equal(resolveClaimableTone({ claimableNow: 0, claimableLimitReason: "pool_empty" }), "danger");
  assert.equal(resolveClaimableTone({ claimableNow: 0, claimableLimitReason: "disabled" }), "muted");
  assert.equal(resolveClaimableTone({ claimableNow: 0, claimableLimitReason: "expired" }), "muted");

  const fallback = resolveClientOverview({ id: "x", project: "demo", enabled: false }, new Map(), 500);
  assert.equal(fallback.claimableNow, 0);
  assert.equal(fallback.claimableLimitReason, "disabled");
});

test("summarizePoolAccountAutoEnroll counts only enabled accounts needing auto-enroll or missing aliases", () => {
  const res = summarizePoolAccountAutoEnroll([
    { account_id: 1, enabled: false, auto_enroll: false, unenrolled_eligible: 20 },
    { account_id: 3, enabled: true, auto_enroll: true, unenrolled_eligible: 0 },
    { account_id: 24, enabled: true, auto_enroll: false, unenrolled_eligible: 0 },
    { account_id: 37, enabled: true, auto_enroll: false, unenrolled_eligible: 45 },
    { account_id: 39, enabled: true, auto_enroll: true, unenrolled_eligible: 12 },
  ]);

  assert.equal(res.enabledTotal, 4);
  assert.equal(res.disabledAutoEnrollCount, 2);
  assert.equal(res.unenrolledAliasesTotal, 57);
  assert.equal(res.accountsWithUnenrolled, 2);
  assert.equal(res.needsAttention, true);
});
