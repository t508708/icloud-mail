import test from "node:test";
import assert from "node:assert/strict";

import {
  DEFAULT_RESOURCE_GOVERNANCE_POLICY,
  GOVERNANCE_DISK_LIMIT_MAX_BYTES,
  GOVERNANCE_DISK_LIMIT_MIN_BYTES,
  GOVERNANCE_GIB,
  buildResourceGovernancePolicyPayload,
  bytesToGovernanceGB,
  governanceGBToBytes,
  normalizeArchiveGovernance,
  normalizeResourceGovernance,
  normalizeResourceGovernancePolicy,
  updateResourceGovernancePolicy,
  validateResourceGovernancePolicy,
} from "../api/ops.js";

test("normalizeResourceGovernance parses locked policy contract and unlimited archive mode", () => {
  const normalized = normalizeResourceGovernance({
    data: {
      checked_at: "2026-12-23T01:00:00Z",
      policy: {
        auto_cleanup_enabled: true,
        disk_limit_bytes: 0,
        disk_retention_days: 14,
        metadata_retention_days: 0,
        keep_latest_per_alias: 10,
        clear_evicted_search_body: false,
        batch_job_retention_days: 45,
        unattributed_retention_days: 60,
        orphan_file_gc_enabled: true,
        updated_at: "2026-12-23T00:30:00Z",
      },
      archive: {
        configured: true,
        max_bytes: 0,
        used_bytes: 512 * 1024 * 1024,
        retention_days: 14,
        available_messages: 42,
        evicted_messages: 3,
      },
      clients: [],
    },
  });

  assert.equal(normalized.policy.auto_cleanup_enabled, true);
  assert.equal(normalized.policy.disk_limit_bytes, 0);
  assert.equal(normalized.policy.disk_retention_days, 14);
  assert.equal(normalized.policy.metadata_retention_days, 0);
  assert.equal(normalized.policy.keep_latest_per_alias, 10);
  assert.equal(normalized.policy.clear_evicted_search_body, false);
  assert.equal(normalized.policy.batch_job_retention_days, 45);
  assert.equal(normalized.policy.unattributed_retention_days, 60);
  assert.equal(normalized.policy.orphan_file_gc_enabled, true);
  assert.equal(normalized.policy.updated_at, "2026-12-23T00:30:00Z");

  // Unlimited disk cap (disk_limit_bytes === 0 => archive.configured === true when archive dir set, max_bytes === 0)
  assert.equal(normalized.archive.configured, true);
  assert.equal(normalized.archive.unlimited, true);
  assert.equal(normalized.archive.max_bytes, 0);
  assert.equal(normalized.archive.usage_pct, 0);
  assert.match(normalized.archive.max_bytes_text, /不限|Unlimited/);

  const zeroRetentionUnlimited = normalizeArchiveGovernance({ configured: true, max_bytes: 0, retention_days: 0 });
  assert.match(zeroRetentionUnlimited.retention_label, /不限|Unlimited/);
});

test("validateResourceGovernancePolicy enforces locked field bounds", () => {
  assert.equal(validateResourceGovernancePolicy(DEFAULT_RESOURCE_GOVERNANCE_POLICY), "");
  assert.equal(validateResourceGovernancePolicy({ ...DEFAULT_RESOURCE_GOVERNANCE_POLICY, disk_limit_bytes: 0 }), "");
  assert.equal(validateResourceGovernancePolicy({ ...DEFAULT_RESOURCE_GOVERNANCE_POLICY, disk_limit_bytes: GOVERNANCE_DISK_LIMIT_MIN_BYTES }), "");
  assert.equal(validateResourceGovernancePolicy({ ...DEFAULT_RESOURCE_GOVERNANCE_POLICY, disk_limit_bytes: GOVERNANCE_DISK_LIMIT_MAX_BYTES }), "");

  // Invalid disk limit (non-zero below 64 MiB or above 1 TiB)
  assert.notEqual(validateResourceGovernancePolicy({ ...DEFAULT_RESOURCE_GOVERNANCE_POLICY, disk_limit_bytes: GOVERNANCE_DISK_LIMIT_MIN_BYTES - 1 }), "");
  assert.notEqual(validateResourceGovernancePolicy({ ...DEFAULT_RESOURCE_GOVERNANCE_POLICY, disk_limit_bytes: GOVERNANCE_DISK_LIMIT_MAX_BYTES + 1 }), "");

  // metadata_retention_days: 0 || 7..3650
  assert.equal(validateResourceGovernancePolicy({ ...DEFAULT_RESOURCE_GOVERNANCE_POLICY, metadata_retention_days: 0 }), "");
  assert.equal(validateResourceGovernancePolicy({ ...DEFAULT_RESOURCE_GOVERNANCE_POLICY, metadata_retention_days: 7 }), "");
  assert.notEqual(validateResourceGovernancePolicy({ ...DEFAULT_RESOURCE_GOVERNANCE_POLICY, metadata_retention_days: 3 }), "");
  assert.notEqual(validateResourceGovernancePolicy({ ...DEFAULT_RESOURCE_GOVERNANCE_POLICY, metadata_retention_days: 3651 }), "");

  // keep_latest_per_alias: 1..100
  assert.notEqual(validateResourceGovernancePolicy({ ...DEFAULT_RESOURCE_GOVERNANCE_POLICY, keep_latest_per_alias: 0 }), "");
  assert.notEqual(validateResourceGovernancePolicy({ ...DEFAULT_RESOURCE_GOVERNANCE_POLICY, keep_latest_per_alias: 101 }), "");

  // batch_job_retention_days & unattributed_retention_days: 7..3650
  assert.notEqual(validateResourceGovernancePolicy({ ...DEFAULT_RESOURCE_GOVERNANCE_POLICY, batch_job_retention_days: 6 }), "");
  assert.notEqual(validateResourceGovernancePolicy({ ...DEFAULT_RESOURCE_GOVERNANCE_POLICY, unattributed_retention_days: 6 }), "");

  // GB <-> bytes roundtrip preserves 64 MiB boundary (0.0625 GB) and 0 = unlimited
  assert.equal(bytesToGovernanceGB(0), 0);
  assert.equal(governanceGBToBytes(0), 0);
  assert.equal(bytesToGovernanceGB(GOVERNANCE_DISK_LIMIT_MIN_BYTES), 0.0625);
  assert.equal(governanceGBToBytes(0.0625), GOVERNANCE_DISK_LIMIT_MIN_BYTES);
  assert.equal(governanceGBToBytes(10), 10 * GOVERNANCE_GIB);
});

test("updateResourceGovernancePolicy sends PUT /system/resource-governance/policy with 9 writable fields", async () => {
  const originalFetch = globalThis.fetch;
  let capturedUrl = "";
  let capturedInit = null;
  globalThis.fetch = async (url, init) => {
    capturedUrl = String(url);
    capturedInit = init;
    return new Response(
      JSON.stringify({
        data: {
          policy: {
            auto_cleanup_enabled: false,
            disk_limit_bytes: 0,
            disk_retention_days: 30,
            metadata_retention_days: 90,
            keep_latest_per_alias: 8,
            clear_evicted_search_body: true,
            batch_job_retention_days: 14,
            unattributed_retention_days: 21,
            orphan_file_gc_enabled: false,
            updated_at: "2026-12-23T02:00:00Z",
          },
          archive: {
            configured: true,
            max_bytes: 0,
            used_bytes: 1024,
            retention_days: 30,
          },
        },
      }),
      { status: 200, headers: { "content-type": "application/json" } },
    );
  };
  try {
    const res = await updateResourceGovernancePolicy(
      {
        auto_cleanup_enabled: false,
        disk_limit_bytes: 0,
        disk_retention_days: 30,
        metadata_retention_days: 90,
        keep_latest_per_alias: 8,
        clear_evicted_search_body: true,
        batch_job_retention_days: 14,
        unattributed_retention_days: 21,
        orphan_file_gc_enabled: false,
        updated_at: "should-be-stripped",
      },
      { csrfToken: "test-csrf-token" },
    );
    assert.ok(capturedUrl.endsWith("/system/resource-governance/policy"), `unexpected url: ${capturedUrl}`);
    assert.equal(capturedInit.method, "PUT");
    const sentBody = JSON.parse(capturedInit.body);
    assert.deepEqual(Object.keys(sentBody).sort(), Object.keys(buildResourceGovernancePolicyPayload({})).sort());
    assert.equal("updated_at" in sentBody, false);
    assert.equal(sentBody.disk_limit_bytes, 0);
    assert.equal(sentBody.metadata_retention_days, 90);
    assert.equal(res.policy.updated_at, "2026-12-23T02:00:00Z");
    assert.equal(res.archive.configured, true);
    assert.equal(res.archive.unlimited, true);
    assert.equal(res.archive_refresh_error, false);
    assert.equal(normalizeResourceGovernancePolicy(res.policy).keep_latest_per_alias, 8);
  } finally {
    globalThis.fetch = originalFetch;
  }
});

test("updateResourceGovernancePolicy returns archive=null and archive_refresh_error=true when stats refresh fails", async () => {
  const originalFetch = globalThis.fetch;
  globalThis.fetch = async () =>
    new Response(
      JSON.stringify({
        data: {
          policy: {
            auto_cleanup_enabled: true,
            disk_limit_bytes: 0,
            disk_retention_days: 21,
            metadata_retention_days: 0,
            keep_latest_per_alias: 5,
            clear_evicted_search_body: true,
            batch_job_retention_days: 90,
            unattributed_retention_days: 30,
            orphan_file_gc_enabled: true,
            updated_at: "2026-12-23T03:00:00Z",
          },
          archive_refresh_error: true,
        },
      }),
      { status: 200, headers: { "content-type": "application/json" } },
    );
  try {
    const res = await updateResourceGovernancePolicy(
      { ...DEFAULT_RESOURCE_GOVERNANCE_POLICY, disk_limit_bytes: 0, disk_retention_days: 21 },
      { csrfToken: "test-csrf-token" },
    );
    assert.equal(res.policy.disk_retention_days, 21);
    assert.equal(res.policy.updated_at, "2026-12-23T03:00:00Z");
    assert.equal(res.archive, null);
    assert.equal(res.archive_refresh_error, true);
  } finally {
    globalThis.fetch = originalFetch;
  }
});
