import assert from "node:assert/strict";
import { readFileSync } from "node:fs";
import test from "node:test";

import {
  DEFAULT_GET_TIMEOUT_MS,
  DEFAULT_MUTATION_TIMEOUT_MS,
  DIAGNOSTIC_SLOW_GET_TIMEOUT_MS,
  MEDIUM_SLOW_GET_TIMEOUT_MS,
  clearApiCache,
  executeWithSwr,
  getApiCacheStats,
  invalidateApiCache,
  invalidateMutation,
  isSwrCacheableRequest,
  isSwrDedupeableRequest,
  resolveRequestTimeoutMs,
  setApiCachePrincipal,
} from "./swrCache.js";

function createDeferred() {
  let resolve;
  let reject;
  const promise = new Promise((res, rej) => {
    resolve = res;
    reject = rej;
  });
  return { promise, resolve, reject };
}

function resetCacheState(principal = "tester") {
  setApiCachePrincipal("");
  clearApiCache("test-reset");
  setApiCachePrincipal(principal);
}

test("NO_CACHE_DEDUPE_ONLY_PATTERNS: 18 concurrent GET /hme-connection dedupe to 1 request without storing SWR cache", async () => {
  resetCacheState("op-dedupe");
  const dedupeOnlyPaths = [
    "/accounts/12",
    "/accounts/12/hme-connection",
    "/accounts/12/icloud-plus/overview",
    "/accounts/12/readiness",
    "/aliases/99",
    "/pool/commercial-report",
    "/pool/intents/stats",
  ];
  for (const path of dedupeOnlyPaths) {
    assert.equal(isSwrCacheableRequest(path), false, `${path} should not store in SWR cache`);
    assert.equal(isSwrDedupeableRequest(path), true, `${path} should still dedupe concurrent reads`);
  }

  const gate = createDeferred();
  let fetchCalls = 0;
  const fetcher = () => {
    fetchCalls += 1;
    return gate.promise;
  };

  // 18 concurrent standard reads share 1 inflight fetch (mirroring AccountDetailView + ReadinessCard + Polling)
  const pending = Array.from({ length: 18 }, () =>
    executeWithSwr("/api/v1/accounts/12/hme-connection", fetcher, {
      path: "/accounts/12/hme-connection",
    }),
  );

  assert.equal(fetchCalls, 1, "all 18 concurrent GET /hme-connection requests must share 1 inflight fetch");
  const midStats = getApiCacheStats();
  assert.equal(midStats.inflightCount, 1);
  assert.match(midStats.inflightKeys[0], /^op-dedupe::e\d+::\/api\/v1\/accounts\/12\/hme-connection$/);

  gate.resolve({ state: "ready", count: 1 });
  const results = await Promise.all(pending);
  assert.equal(results.length, 18);
  assert.deepEqual(results[0], { state: "ready", count: 1 });
  // Ensure each caller receives an isolated clone.
  results[0].count = 999;
  assert.equal(results[1].count, 1);

  const afterStats = getApiCacheStats();
  assert.equal(afterStats.size, 0, "NO_CACHE_DEDUPE_ONLY_PATTERNS must not write into cacheStore");
  assert.equal(afterStats.inflightCount, 0);

  // Subsequent sequential read must re-fetch because it is not cached.
  const nextRes = await executeWithSwr(
    "/api/v1/accounts/12/hme-connection",
    async () => {
      fetchCalls += 1;
      return { state: "ready", count: 2 };
    },
    { path: "/accounts/12/hme-connection" },
  );
  assert.equal(fetchCalls, 2);
  assert.deepEqual(nextRes, { state: "ready", count: 2 });
});

test("NEVER_DEDUPE_PATTERNS: streaming, auth, reveal, device, and local-code paths never cache and never dedupe", async () => {
  resetCacheState("op-never");
  const neverPaths = [
    "/events/stream",
    "/messages/10/raw",
    "/accounts/12/reveal",
    "/accounts/12/local-code",
    "/auth/session",
    "/accounts/12/apple-account-auth",
    "/accounts/12/apple-aps/status",
    "/accounts/12/device/code",
    "/apple-device-presets/preview-random",
  ];
  for (const path of neverPaths) {
    assert.equal(isSwrCacheableRequest(path), false, `${path} must never cache`);
    assert.equal(isSwrDedupeableRequest(path), false, `${path} must never dedupe`);
  }

  for (const path of ["/events", "/accounts/12/local-code", "/accounts/12/apple-aps/status", "/auth/me"]) {
    const d1 = createDeferred();
    const d2 = createDeferred();
    let calls = 0;
    const fetcher = () => {
      calls += 1;
      return calls === 1 ? d1.promise : d2.promise;
    };
    const p1 = executeWithSwr(`/api/v1${path}`, fetcher, { path });
    const p2 = executeWithSwr(`/api/v1${path}`, fetcher, { path });
    assert.equal(calls, 2, `${path} concurrent calls must never dedupe`);
    d1.resolve({ seq: 1 });
    d2.resolve({ seq: 2 });
    const [r1, r2] = await Promise.all([p1, p2]);
    assert.deepEqual(r1, { seq: 1 });
    assert.deepEqual(r2, { seq: 2 });
  }
});

test("inflightStore isolates by cachePrincipal and cacheEpoch across user switch, logout, and clear", async () => {
  resetCacheState("alice");
  const aliceGate = createDeferred();
  const bobGate = createDeferred();
  let calls = 0;

  const pAlice = executeWithSwr(
    "/api/v1/accounts/12/hme-connection",
    () => {
      calls += 1;
      return aliceGate.promise;
    },
    { path: "/accounts/12/hme-connection" },
  );
  const aliceEpoch = getApiCacheStats().epoch;
  assert.equal(calls, 1);

  // Switch principal to bob while alice's request is still inflight
  setApiCachePrincipal("bob");
  const bobEpoch = getApiCacheStats().epoch;
  assert.ok(bobEpoch > aliceEpoch, "switching principal must bump cacheEpoch");

  const pBob = executeWithSwr(
    "/api/v1/accounts/12/hme-connection",
    () => {
      calls += 1;
      return bobGate.promise;
    },
    { path: "/accounts/12/hme-connection" },
  );
  assert.equal(calls, 2, "bob must never share alice's inflight request");

  // Also test cacheable list endpoint isolation across logout/clear while inflight
  const oldListGate = createDeferred();
  const newListGate = createDeferred();
  let listCalls = 0;
  const pOldList = executeWithSwr(
    "/api/v1/accounts?limit=20",
    () => {
      listCalls += 1;
      return oldListGate.promise;
    },
    { path: "/accounts?limit=20" },
  );
  clearApiCache("logout");
  const pNewList = executeWithSwr(
    "/api/v1/accounts?limit=20",
    () => {
      listCalls += 1;
      return newListGate.promise;
    },
    { path: "/accounts?limit=20" },
  );
  assert.equal(listCalls, 2, "clearApiCache must bump epoch and isolate inflight requests");

  aliceGate.resolve({ owner: "alice" });
  bobGate.resolve({ owner: "bob" });
  oldListGate.resolve({ items: ["stale-before-clear"] });
  newListGate.resolve({ items: ["fresh-after-clear"] });

  assert.deepEqual(await pAlice, { owner: "alice" });
  assert.deepEqual(await pBob, { owner: "bob" });
  assert.deepEqual(await pOldList, { items: ["stale-before-clear"] });
  assert.deepEqual(await pNewList, { items: ["fresh-after-clear"] });

  // Cached value must be the post-clear fresh response, never the pre-clear stale response
  const cachedList = await executeWithSwr(
    "/api/v1/accounts?limit=20",
    () => {
      listCalls += 1;
      return Promise.resolve({ items: ["should-not-refetch"] });
    },
    { path: "/accounts?limit=20" },
  );
  assert.equal(listCalls, 2);
  assert.deepEqual(cachedList, { items: ["fresh-after-clear"] });
});

test("shared inflight AbortSignal isolation: aborting caller A keeps caller B alive; aborting all callers aborts underlying fetch", async () => {
  resetCacheState("op-abort");

  // Case 1: Caller A aborts, caller B remains subscribed -> underlying signal stays alive and B resolves
  const gate1 = createDeferred();
  let sharedSignal1 = null;
  let calls1 = 0;
  const fetcher1 = (sig) => {
    calls1 += 1;
    sharedSignal1 = sig;
    return gate1.promise;
  };
  const ctrlA = new AbortController();
  const ctrlB = new AbortController();

  const pA = executeWithSwr("/api/v1/accounts/12/hme-connection", fetcher1, {
    path: "/accounts/12/hme-connection",
    signal: ctrlA.signal,
  });
  const pB = executeWithSwr("/api/v1/accounts/12/hme-connection", fetcher1, {
    path: "/accounts/12/hme-connection",
    signal: ctrlB.signal,
  });

  assert.equal(calls1, 1);
  assert.notEqual(sharedSignal1, ctrlA.signal, "shared fetch must not bind directly to caller A's signal");
  ctrlA.abort("page-a-unmounted");

  await assert.rejects(pA, (err) => err?.name === "AbortError");
  assert.equal(sharedSignal1.aborted, false, "underlying request must NOT abort while caller B is still waiting");

  gate1.resolve({ state: "ready", ok: true });
  assert.deepEqual(await pB, { state: "ready", ok: true });

  // Case 2: Both callers abort -> underlying shared signal aborts and inflight entry is removed
  let sharedSignal2 = null;
  let calls2 = 0;
  const fetcher2 = (sig) => {
    calls2 += 1;
    sharedSignal2 = sig;
    return new Promise((_resolve, reject) => {
      sig.addEventListener("abort", () => reject(new DOMException("Request aborted", "AbortError")), { once: true });
    });
  };
  const ctrlC = new AbortController();
  const ctrlD = new AbortController();

  const pC = executeWithSwr("/api/v1/accounts/12/readiness", fetcher2, {
    path: "/accounts/12/readiness",
    signal: ctrlC.signal,
  });
  const pD = executeWithSwr("/api/v1/accounts/12/readiness", fetcher2, {
    path: "/accounts/12/readiness",
    signal: ctrlD.signal,
  });
  assert.equal(calls2, 1);

  ctrlC.abort();
  await assert.rejects(pC, (err) => err?.name === "AbortError");
  assert.equal(sharedSignal2.aborted, false, "still 1 active subscriber");

  ctrlD.abort();
  await assert.rejects(pD, (err) => err?.name === "AbortError");
  assert.equal(sharedSignal2.aborted, true, "underlying fetch must abort once all subscribers have aborted");
  assert.equal(getApiCacheStats().inflightCount, 0);

  // Pre-aborted signal must reject immediately without invoking fetcher
  const preAborted = new AbortController();
  preAborted.abort();
  let neverCalled = 0;
  await assert.rejects(
    executeWithSwr("/api/v1/accounts/12/readiness", () => {
      neverCalled += 1;
      return Promise.resolve({});
    }, { path: "/accounts/12/readiness", signal: preAborted.signal }),
    (err) => err?.name === "AbortError",
  );
  assert.equal(neverCalled, 0);
});

test("single-account mutation invalidates target account & necessary list keys without wiping unrelated module caches", async () => {
  resetCacheState("op-granularity");

  // Seed caches across multiple modules
  const seed = async (path, data) =>
    executeWithSwr(`/api/v1${path}`, async () => data, { path });

  await seed("/accounts?limit=20", { items: ["acc-list"] });
  await seed("/accounts/health-summary", { healthy: 5 });
  await seed("/receivers?limit=20", { items: ["recv-1"] });
  await seed("/pool/summary", { total: 10 });
  await seed("/groups?limit=20", { items: ["grp-1"] });
  await seed("/family/overview?limit=20", { items: ["fam-1"] });
  await seed("/observability/metrics", { ok: true });

  // Single-account HME connection mutation should invalidate accounts list/summary,
  // but keep unrelated modules (receivers, pool, groups, family, observability) cached.
  invalidateMutation("POST", "/accounts/12/hme-connection");
  const keysAfterHme = getApiCacheStats().keys;
  assert.equal(keysAfterHme.some((k) => k.includes("/accounts?limit=20")), false);
  assert.equal(keysAfterHme.some((k) => k.includes("/accounts/health-summary")), false);
  assert.equal(keysAfterHme.some((k) => k.includes("/receivers?limit=20")), true);
  assert.equal(keysAfterHme.some((k) => k.includes("/pool/summary")), true);
  assert.equal(keysAfterHme.some((k) => k.includes("/groups?limit=20")), true);
  assert.equal(keysAfterHme.some((k) => k.includes("/family/overview?limit=20")), true);
  assert.equal(keysAfterHme.some((k) => k.includes("/observability/metrics")), true);

  // Single-account family refresh should invalidate family overview + accounts list, but keep receivers/pool/groups
  await seed("/accounts?limit=20", { items: ["acc-list-2"] });
  invalidateMutation("POST", "/accounts/12/family/refresh");
  const keysAfterFamily = getApiCacheStats().keys;
  assert.equal(keysAfterFamily.some((k) => k.includes("/accounts?limit=20")), false);
  assert.equal(keysAfterFamily.some((k) => k.includes("/family/overview?limit=20")), false);
  assert.equal(keysAfterFamily.some((k) => k.includes("/receivers?limit=20")), true);
  assert.equal(keysAfterFamily.some((k) => k.includes("/pool/summary")), true);
  assert.equal(keysAfterFamily.some((k) => k.includes("/groups?limit=20")), true);

  // Sibling account inflight isolation: invalidating account 12 must not disrupt inflight dedupe for account 99
  const gate12 = createDeferred();
  const gate99 = createDeferred();
  let calls12 = 0;
  let calls99 = 0;
  const p12Old = executeWithSwr("/api/v1/accounts/12/hme-connection", () => {
    calls12 += 1;
    return gate12.promise;
  }, { path: "/accounts/12/hme-connection" });
  const p99A = executeWithSwr("/api/v1/accounts/99/hme-connection", () => {
    calls99 += 1;
    return gate99.promise;
  }, { path: "/accounts/99/hme-connection" });

  invalidateApiCache({ method: "POST", path: "/accounts/12/hme-connection", reason: "mutation" });

  const p99B = executeWithSwr("/api/v1/accounts/99/hme-connection", () => {
    calls99 += 1;
    return Promise.resolve({ state: "unexpected" });
  }, { path: "/accounts/99/hme-connection" });
  assert.equal(calls99, 1, "account 99 inflight dedupe must survive account 12 invalidation");

  const gate12New = createDeferred();
  const p12New = executeWithSwr("/api/v1/accounts/12/hme-connection", () => {
    calls12 += 1;
    return gate12New.promise;
  }, { path: "/accounts/12/hme-connection" });
  assert.equal(calls12, 2, "account 12 must start a fresh fetch after its own invalidation");

  gate12.resolve({ rev: 1 });
  gate12New.resolve({ rev: 2 });
  gate99.resolve({ rev: 99 });
  assert.deepEqual(await p12Old, { rev: 1 });
  assert.deepEqual(await p12New, { rev: 2 });
  assert.deepEqual(await p99A, { rev: 99 });
  assert.deepEqual(await p99B, { rev: 99 });
});

test("client.js resolveRequestTimeoutMs applies tiered GET timeouts and honors explicit timeoutMs override", () => {
  assert.equal(DEFAULT_GET_TIMEOUT_MS, 15_000);
  assert.equal(MEDIUM_SLOW_GET_TIMEOUT_MS, 45_000);
  assert.equal(DIAGNOSTIC_SLOW_GET_TIMEOUT_MS, 60_000);
  assert.equal(DEFAULT_MUTATION_TIMEOUT_MS, 120_000);

  // Light list/status GET stays 15s
  assert.equal(resolveRequestTimeoutMs("/accounts?limit=20"), 15_000);
  assert.equal(resolveRequestTimeoutMs("/family/overview?limit=20"), 15_000);
  assert.equal(resolveRequestTimeoutMs("/aliases?limit=20&view=summary"), 15_000);

  // Remote channel / readiness / HME / iCloud+ / forwarding GET gets 45s
  assert.equal(resolveRequestTimeoutMs("/accounts/12/hme-connection"), 45_000);
  assert.equal(resolveRequestTimeoutMs("/accounts/12/hme-forwarding?refresh=false"), 45_000);
  assert.equal(resolveRequestTimeoutMs("/accounts/12/forwarding"), 45_000);
  assert.equal(resolveRequestTimeoutMs("/accounts/12/icloud-plus/overview"), 45_000);
  assert.equal(resolveRequestTimeoutMs("/accounts/12/readiness"), 45_000);

  // Diagnostic / probe / doctor / self-check / live refresh GET gets 60s
  assert.equal(resolveRequestTimeoutMs("/accounts/12/self-check"), 60_000);
  assert.equal(resolveRequestTimeoutMs("/accounts/12/doctor"), 60_000);
  assert.equal(resolveRequestTimeoutMs("/accounts/12/refresh"), 60_000);
  assert.equal(resolveRequestTimeoutMs("/accounts/12/probe"), 60_000);
  assert.equal(resolveRequestTimeoutMs("/accounts/12/hme-forwarding?refresh=true"), 60_000);

  // Explicit timeoutMs always overrides defaults
  assert.equal(resolveRequestTimeoutMs("/accounts?limit=20", { timeoutMs: 25_000 }), 25_000);
  assert.equal(resolveRequestTimeoutMs("/accounts/12/doctor", { timeoutMs: 90_000 }), 90_000);

  // Mutations default to 120s
  assert.equal(resolveRequestTimeoutMs("/accounts/12/hme-connection", { method: "POST" }), 120_000);

  // Verify client.js wires resolveRequestTimeoutMs and bypassDedupe cleanly
  const clientSrc = readFileSync(new URL("./client.js", import.meta.url), "utf8");
  assert.match(clientSrc, /resolveRequestTimeoutMs\(path,\s*options\)/);
  assert.match(clientSrc, /bypassDedupe:\s*options\.bypassDedupe/);
});

test("regression guards: AccountDetailView connect-all abort/family-skip/error-surfacing and list views SWR reuse", () => {
  const detailSrc = readFileSync(new URL("../views/AccountDetailView.vue", import.meta.url), "utf8");
  assert.match(detailSrc, /new AbortController\(\)/);
  assert.match(detailSrc, /onUnmounted\(/);
  assert.match(detailSrc, /abortConnectAll\(/);
  assert.match(detailSrc, /isAccountInFamilyGroup\(/);
  assert.match(detailSrc, /非家庭组已跳过/);
  assert.match(detailSrc, /watch\([\s\S]*?appleLocalCodeFilling\.value\s*=\s*false/);
  assert.doesNotMatch(detailSrc, /catch\s*\{\s*\/\/\s*On-demand store session/);
  assert.doesNotMatch(detailSrc, /getAccountNativeAuth\([^)]*\)\.catch\(\(\)\s*=>\s*null\)/);

  const accountsSrc = readFileSync(new URL("../views/AccountsView.vue", import.meta.url), "utf8");
  assert.match(accountsSrc, /async function loadAccounts\(\{\s*silent = false,\s*bypassCache = false,\s*refreshHealth = false\s*\} = \{\}\)/);
  assert.doesNotMatch(accountsSrc, /<FamilyTreeModeBar\s+v-model="viewMode"/);

  const familySrc = readFileSync(new URL("../views/FamilyOverviewView.vue", import.meta.url), "utf8");
  assert.doesNotMatch(familySrc, /<FamilyTreeModeBar\s+v-model="viewMode"/);
  assert.match(familySrc, /const fetchFullCollection = clientFiltered \|\| refreshPools/);
});

test("bypassCache starts a fresh fetch instead of joining older inflight and prevents stale cache overwrite", async () => {
  resetCacheState("op-bypass");
  const staleGate = createDeferred();
  const freshGate = createDeferred();
  let calls = 0;

  const pOld = executeWithSwr("/api/v1/accounts?limit=20", () => {
    calls += 1;
    return staleGate.promise;
  }, { path: "/accounts?limit=20" });

  // Forced refresh after a write / server event must NOT reuse pOld's inflight request
  const pFresh = executeWithSwr("/api/v1/accounts?limit=20", () => {
    calls += 1;
    return freshGate.promise;
  }, { path: "/accounts?limit=20", bypassCache: true });

  assert.equal(calls, 2, "bypassCache:true must start a fresh request instead of reusing older inflight");

  freshGate.resolve({ items: ["fresh-after-write"] });
  assert.deepEqual(await pFresh, { items: ["fresh-after-write"] });

  // Stale request settles later; must NOT overwrite fresh cache
  staleGate.resolve({ items: ["stale-before-write"] });
  assert.deepEqual(await pOld, { items: ["stale-before-write"] });

  const cached = await executeWithSwr("/api/v1/accounts?limit=20", () => {
    calls += 1;
    return Promise.resolve({ items: ["should-not-fetch"] });
  }, { path: "/accounts?limit=20" });
  assert.equal(calls, 2);
  assert.deepEqual(cached, { items: ["fresh-after-write"] });
});

test("PATCH/PUT /accounts/:id without subResource invalidates aliases, pool, receivers, inbox, challenges, and family", async () => {
  resetCacheState("op-account-edit");
  const seed = async (path, data) =>
    executeWithSwr(`/api/v1${path}`, async () => data, { path });

  await seed("/aliases?limit=20", { items: ["al-1"] });
  await seed("/pool/summary", { total: 10 });
  await seed("/receivers?limit=20", { items: ["recv-1"] });
  await seed("/inbox/messages?limit=20", { items: ["msg-1"] });
  await seed("/challenges?limit=20", { items: ["ch-1"] });
  await seed("/family/overview?limit=20", { items: ["fam-1"] });
  await seed("/observability/metrics", { ok: true });

  invalidateMutation("PATCH", "/accounts/12");
  const keys = getApiCacheStats().keys;
  for (const dropped of ["/aliases?limit=20", "/pool/summary", "/receivers?limit=20", "/inbox/messages?limit=20", "/challenges?limit=20", "/family/overview?limit=20"]) {
    assert.equal(keys.some((k) => k.includes(dropped)), false, `PATCH /accounts/12 must invalidate ${dropped}`);
  }
  assert.equal(keys.some((k) => k.includes("/observability/metrics")), true, "unrelated module cache stays intact");
});
