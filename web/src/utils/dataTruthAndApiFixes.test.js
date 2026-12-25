import test from "node:test";
import assert from "node:assert/strict";

import {
  setApiCachePrincipal,
  isSwrCacheableRequest,
  executeWithSwr,
  clearApiCache,
} from "../api/swrCache.js";
import { apiRequest } from "../api/client.js";
import { integerAtLeast, normalizeListPage } from "../api/helpers.js";
import { collectOffsetPages } from "../api/admin/shared.js";
import {
  normalizeICloudPlusOverview,
  normalizeAPSStatus,
  normalizeWebKeepaliveMeta,
} from "../api/admin/deviceAndStoreNormalizers.js";
import {
  normalizeDeviceAppPasswordItem,
  normalizeIdentityCheckItem,
} from "../api/admin/deviceCapabilities.js";
import { normalizeAlias } from "../api/admin/normalizers.js";
import { revealAliasCredentials } from "../api/admin/aliases.js";
import {
  buildAliasesCsvText,
  buildAliasesJsonText,
  resolveAliasStatusText,
} from "../composables/aliases/aliasPredicates.js";
import { formatAuditResultDisplay, isRoutineAuditEntry } from "./audit.js";
import { normalizeAccountRoiItem } from "./accountRoi.js";
import { extractFirstHeaderRecipient } from "./inboxRecipientHeaders.js";
import { resolveSlaWindowDisplay } from "./slaSelfHealModel.js";
import {
  buildApsTelemetryDrilldown,
  buildNodesTelemetryDrilldown,
  summarizeAccountLiveReadiness,
} from "./serviceDrilldownTelemetry.js";
import {
  classifyCapabilityAccountIssue,
  formatElapsedDuration,
} from "./serviceDrilldown.js";
import {
  extractPendingKeepaliveAccounts,
  buildWebKeepaliveDrilldown,
} from "./serviceDrilldownKeepalive.js";
import { locale, setLocale } from "../i18n/index.js";

test("#58 P20-01 & #38 P20-02 SWR excludes sensitive endpoints, isolates principals, and invalidates on failed mutation", async () => {
  clearApiCache("test");
  setApiCachePrincipal("");

  assert.equal(isSwrCacheableRequest("/inbox/unattributed?limit=20"), false);
  assert.equal(isSwrCacheableRequest("/pool/webhooks/deliveries"), false);
  assert.equal(isSwrCacheableRequest("/accounts/12"), false);
  assert.equal(isSwrCacheableRequest("/accounts/12/icloud-plus/overview"), false);
  assert.equal(isSwrCacheableRequest("/pool/commercial-report"), false);
  assert.equal(isSwrCacheableRequest("/accounts?limit=20"), true);

  // Principal isolation
  setApiCachePrincipal("alice");
  const r1 = await executeWithSwr("/accounts?limit=5", async () => ({ who: "alice" }));
  assert.equal(r1.who, "alice");
  setApiCachePrincipal("bob");
  let bobFetched = 0;
  const r2 = await executeWithSwr("/accounts?limit=5", async () => {
    bobFetched += 1;
    return { who: "bob" };
  });
  assert.equal(bobFetched, 1);
  assert.equal(r2.who, "bob");

  // Failed mutation (500) must still invalidate related cache group
  const prevFetch = globalThis.fetch;
  let listFetchCount = 0;
  try {
    clearApiCache("test");
    setApiCachePrincipal("alice");
    globalThis.fetch = async (url, init = {}) => {
      const method = (init.method || "GET").toUpperCase();
      if (method === "GET") {
        listFetchCount += 1;
        return new Response(JSON.stringify({ ok: true, data: { items: [{ id: listFetchCount }] } }), {
          status: 200,
          headers: { "content-type": "application/json" },
        });
      }
      return new Response(
        JSON.stringify({ error: { code: "internal_error", message: "partial failure" } }),
        { status: 500, headers: { "content-type": "application/json" } },
      );
    };

    const first = await apiRequest("/accounts?limit=10");
    assert.equal(first.items[0].id, 1);
    const cached = await apiRequest("/accounts?limit=10");
    assert.equal(cached.items[0].id, 1);
    assert.equal(listFetchCount, 1);

    await assert.rejects(() =>
      apiRequest("/accounts/1", { method: "PATCH", body: { name: "X" }, csrfToken: "c" }),
    );

    const afterFailedMutation = await apiRequest("/accounts?limit=10");
    assert.equal(listFetchCount, 2);
    assert.equal(afterFailedMutation.items[0].id, 2);
  } finally {
    globalThis.fetch = prevFetch;
    clearApiCache("test");
    setApiCachePrincipal("");
  }
});

test("#58 P20-04 & #38 P20-05 integerAtLeast rejects null/bool/empty and collectOffsetPages dedupes and marks truncation", async () => {
  assert.equal(integerAtLeast(null, 0, 99), 99);
  assert.equal(integerAtLeast(undefined, 0, 99), 99);
  assert.equal(integerAtLeast(false, 0, 99), 99);
  assert.equal(integerAtLeast(true, 0, 99), 99);
  assert.equal(integerAtLeast("", 0, 99), 99);
  assert.equal(integerAtLeast("   ", 0, 99), 99);
  assert.equal(integerAtLeast("0", 0, 99), 0);
  assert.equal(integerAtLeast(5, 0, 99), 5);

  const pageNoTotal = normalizeListPage({ items: [{ id: 1 }] }, (x) => x, ["items"]);
  assert.equal(pageNoTotal.totalKnown, false);
  const pageWithTotal = normalizeListPage({ items: [{ id: 1 }], total: 10 }, (x) => x, ["items"]);
  assert.equal(pageWithTotal.totalKnown, true);

  let call = 0;
  const rows = await collectOffsetPages(
    async ({ offset }) => {
      call += 1;
      if (offset === 0) {
        return {
          items: [
            { id: 1, name: "a" },
            { id: 2, name: "b" },
          ],
          offset: 0,
          total: 5,
          totalKnown: true,
          hasMore: true,
        };
      }
      return {
        items: [
          { id: 2, name: "b-dup" },
          { id: 3, name: "c" },
        ],
        offset: 2,
        total: 5,
        totalKnown: true,
        hasMore: true,
      };
    },
    { maxPages: 2 },
  );
  assert.equal(call, 2);
  assert.deepEqual(
    rows.map((r) => r.id),
    [1, 2, 3],
  );
  assert.equal(rows.truncated, true);
  assert.equal(rows.completeness.truncated, true);

  await assert.rejects(
    () =>
      collectOffsetPages(
        async () => ({ items: [{ id: 1 }, { id: 2 }], offset: 0, total: 10, totalKnown: true, hasMore: true }),
        { maxPages: 1, throwOnTruncated: true },
      ),
    (err) => err?.code === "PAGINATION_TRUNCATED",
  );
});

test("#38 P20-06 normalizers do not default unknown/missing states to healthy/active/authenticated", () => {
  const icp = normalizeICloudPlusOverview({});
  assert.equal(icp.nativeAuthenticated, false);

  const aps = normalizeAPSStatus({});
  assert.equal(aps.apsVerified, false);
  assert.equal(aps.gsaInitVerified, false);

  const keepaliveErr = normalizeWebKeepaliveMeta({
    status: "expired",
    web_keepalive_active: true,
  });
  assert.equal(keepaliveErr.active, false);

  const appPwd = normalizeDeviceAppPasswordItem({ id: "1", status: "" });
  assert.equal(appPwd.status, "unknown");
  const appPwdWeird = normalizeDeviceAppPasswordItem({ id: "2", status: "mystery_state" });
  assert.equal(appPwdWeird.status, "unknown");

  const unknownCheckStr = normalizeIdentityCheckItem("unrecognized_warning_code", 0);
  assert.equal(unknownCheckStr.status, "unknown");
  assert.equal(unknownCheckStr.passed, false);

  const missingCheckObj = normalizeIdentityCheckItem({ code: "some_check" }, 1);
  assert.equal(missingCheckObj.status, "unknown");
  assert.equal(missingCheckObj.passed, false);

  const aliasMissing = normalizeAlias({ id: 10, address: "a@icloud.com" });
  assert.equal(aliasMissing.accountEnabled, null);
  assert.equal(aliasMissing.canRevealCredentials, null);

  const aliasStringFalse = normalizeAlias({
    id: 11,
    address: "b@icloud.com",
    account_enabled: "false",
    can_reveal_credentials: "false",
  });
  assert.equal(aliasStringFalse.accountEnabled, false);
  assert.equal(aliasStringFalse.canRevealCredentials, false);
});

test("#58 P20-08 & P20-09 revealAliasCredentials requires POST /reveal by default and exports include api_key", async () => {
  const prevFetch = globalThis.fetch;
  const methods = [];
  try {
    globalThis.fetch = async (url, init = {}) => {
      methods.push(`${init.method || "GET"} ${url}`);
      return new Response(
        JSON.stringify({ error: { code: "not_found", message: "not found" } }),
        { status: 404, headers: { "content-type": "application/json" } },
      );
    };

    await assert.rejects(() => revealAliasCredentials(55, "csrf-1"));
    assert.equal(methods.length, 1);
    assert.match(methods[0], /^POST \/.*\/aliases\/55\/reveal/);
  } finally {
    globalThis.fetch = prevFetch;
  }

  const sampleAlias = {
    id: 55,
    address: "h@icloud.com",
    label: "Shop",
    active: true,
    accountEnabled: null,
    accountId: 1,
    apiKey: "ak_test_secret_123",
    hasApiKey: true,
  };
  assert.notEqual(resolveAliasStatusText(sampleAlias), "账号已暂停");
  assert.notEqual(resolveAliasStatusText(sampleAlias), "Account Paused");

  const csv = buildAliasesCsvText([sampleAlias], {
    includeCredentials: true,
  });
  assert.match(csv, /api_key/);
  assert.match(csv, /ak_test_secret_123/);

  const json = JSON.parse(
    buildAliasesJsonText([sampleAlias], {
      includeCredentials: true,
    }),
  );
  assert.equal(json.items[0].apiKey, "ak_test_secret_123");
});

test("#36 P18-08 audit.js treats blank result as unknown and never classifies sensitive actions as routine", () => {
  const prevLocale = locale.value;
  try {
    setLocale("en");
    const blankRes = formatAuditResultDisplay("", { action: "account_update" });
    assert.doesNotMatch(blankRes, /success/i);
    assert.match(blankRes, /unknown|recorded/i);

    assert.equal(isRoutineAuditEntry({ action: "session_revoke", result: "ok" }), false);
    assert.equal(isRoutineAuditEntry({ action: "apple_native_login", result: "ok" }), false);
    assert.equal(isRoutineAuditEntry({ action: "admin_login", result: "ok" }), true);
  } finally {
    setLocale(prevLocale);
  }
});

test("#36 P18-10 accountRoi maps unknown disposition to unknown and parses booleans strictly", () => {
  const item = normalizeAccountRoiItem({
    account_id: 1,
    disposition: "weird_future_state",
    enabled: "false",
    apple_web_connected: "false",
  });
  assert.equal(item.disposition, "unknown");
  assert.equal(item.enabled, false);
});

test("#36 P18-13 inboxRecipientHeaders prefers envelope/HME headers and skips malformed segments", () => {
  const fromEnvelope = extractFirstHeaderRecipient([
    { name: "To", value: "display@example.com" },
    { name: "X-Original-To", value: "bad-segment-without-at, real-envelope@icloud.com" },
  ]);
  assert.equal(fromEnvelope, "real-envelope@icloud.com");

  const fromHme = extractFirstHeaderRecipient([
    { name: "To", value: "display@example.com" },
    { name: "X-iCloud-HME", value: "p=hidden-hme@icloud.com; f=real-owner@icloud.com; r=to" },
  ]);
  assert.equal(fromHme, "hidden-hme@icloud.com");
});

test("#36 P18-14 slaSelfHealModel enforces zero-sample unknown state and window isolation", () => {
  const zeroSample = resolveSlaWindowDisplay(
    {
      windows: {
        "24h": {
          availability_pct: 100,
          delivery_samples: 0,
          active_accounts: 0,
          probe_samples: 0,
          heartbeat_samples: 0,
        },
      },
      availability_pct: 99.9,
      delivery_samples: 500,
      total_accounts: 10,
    },
    "24h",
  );
  assert.equal(zeroSample.hasAvailability, false);
  assert.equal(zeroSample.availabilityPct, null);
});

test("#36 P18-15 serviceDrilldownTelemetry & serviceDrilldown degrade offline APS, 0 nodes, unknown egress, repair conflict, required standby, and clock skew", () => {
  const apsModel = buildApsTelemetryDrilldown({
    metrics: { aps_connected: 2, aps_disconnected: 1, aps_total: 3 },
  });
  assert.notEqual(apsModel.tone, "ok");

  const nodesZero = buildNodesTelemetryDrilldown({
    metrics: { egress_total: 0, egress_healthy: 0 },
    egressItems: [],
  });
  assert.notEqual(nodesZero.tone, "ok");

  const nodesUnknown = buildNodesTelemetryDrilldown({
    metrics: { egress_total: 1, egress_healthy: 0 },
    egressItems: [{ id: "node-1", healthy: "false", circuit_state: "" }],
  });
  assert.notEqual(nodesUnknown.tone, "ok");
  assert.notEqual(nodesUnknown.rows?.[0]?.circuitState, "closed");

  const readiness = summarizeAccountLiveReadiness({
    capabilities: {
      hme: { state: "ready", available: true },
    },
    repairs: [{ capability: "hme", action: "relogin", severity: "error", message: "Needs login" }],
  });
  assert.notEqual(readiness.state, "ready");

  const standbyRequired = classifyCapabilityAccountIssue(
    "native_auth",
    {
      id: 1,
      enabled: true,
      native_auth_required: true,
      native_auth_state: "standby",
      native_auth_status: "standby",
    },
    Date.now(),
  );
  assert.ok(standbyRequired);
  assert.notEqual(standbyRequired.tone, "ok");

  const futureTs = new Date(Date.now() + 60_000).toISOString();
  const elapsed = formatElapsedDuration(futureTs, Date.now());
  assert.match(elapsed, /时钟偏差|clock skew|超前/i);
});

test("#36 P18-16 serviceDrilldownKeepalive dedupes authoritative pending list, samples missing list, and flags active > total", () => {
  const deduped = extractPendingKeepaliveAccounts({
    selfCheck: {
      web_keepalive_pending_accounts: [
        { account_id: 1, email: "a@icloud.com", reason: "expired" },
        { account_id: 1, email: "a@icloud.com", reason: "expired" },
      ],
    },
    accounts: [{ id: 1, email: "a@icloud.com", enabled: true }],
  });
  assert.equal(deduped.length, 1);

  const sampled = extractPendingKeepaliveAccounts({
    selfCheck: { web_keepalive_total_count: 3, web_keepalive_active_count: 2 },
    accounts: [
      { id: 1, email: "a@icloud.com", enabled: true },
      { id: 2, email: "b@icloud.com", enabled: true },
      { id: 3, email: "c@icloud.com", enabled: true },
    ],
  });
  assert.equal(sampled.length, 1);
  assert.equal(sampled[0].sampled, true);

  const mismatch = buildWebKeepaliveDrilldown({
    selfCheck: { web_keepalive_total_count: 2, web_keepalive_active_count: 5 },
    accounts: [
      { id: 1, email: "a@icloud.com", enabled: true },
      { id: 2, email: "b@icloud.com", enabled: true },
    ],
  });
  assert.equal(mismatch.countMismatch, true);
  assert.notEqual(mismatch.tone, "ok");
});
