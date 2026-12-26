export const SWR_FRESH_TTL_MS = 8_000;
export const SWR_STALE_TTL_MS = 90_000;

export const DEFAULT_GET_TIMEOUT_MS = 15_000;
export const MEDIUM_SLOW_GET_TIMEOUT_MS = 45_000;
export const DIAGNOSTIC_SLOW_GET_TIMEOUT_MS = 60_000;
export const DEFAULT_MUTATION_TIMEOUT_MS = 120_000;

const DIAGNOSTIC_SLOW_GET_PATTERNS = [
  /\/(?:self-check|doctor|refresh|probe)(?:\/|$|\?)/i,
  /[?&](?:refresh|force_refresh|live)=(?:1|true)(?:&|$)/i,
];

const MEDIUM_SLOW_GET_PATTERNS = [
  /\/(?:hme-connection|hme-forwarding|forwarding|icloud-plus|readiness|icloud-mail\/setup)(?:\/|$|\?)/i,
];

export function resolveRequestTimeoutMs(path, options = {}) {
  const explicit = Number(options?.timeoutMs);
  if (Number.isFinite(explicit) && explicit > 0) {
    return Math.floor(explicit);
  }
  const method = String(options?.method || "GET").toUpperCase();
  if (method !== "GET") {
    return DEFAULT_MUTATION_TIMEOUT_MS;
  }
  const target = String(path || "");
  if (DIAGNOSTIC_SLOW_GET_PATTERNS.some((re) => re.test(target))) {
    return DIAGNOSTIC_SLOW_GET_TIMEOUT_MS;
  }
  if (MEDIUM_SLOW_GET_PATTERNS.some((re) => re.test(target))) {
    return MEDIUM_SLOW_GET_TIMEOUT_MS;
  }
  return DEFAULT_GET_TIMEOUT_MS;
}

const MUTATION_METHODS = new Set(["POST", "PUT", "PATCH", "DELETE"]);

// Streaming, one-shot sensitive, or state-triggering endpoints: never cache and never dedupe.
export const NEVER_DEDUPE_PATTERNS = [
  /\/events(?:\/|$|\?)/i,
  /\/stream(?:\/|$|\?)/i,
  /\/raw(?:\/|$|\?)/i,
  /\/reveal(?:\/|$|\?)/i,
  /\/local-code(?:\/|$|\?)/i,
  /\/auth\//i,
  /\/apple-account-auth(?:\/|$|\?)/i,
  /\/apple-aps(?:\/|$|\?)/i,
  /\/device\//i,
  /\.csv(?:$|\?)/i,
  /\/preview-random(?:\/|$|\?)/i,
];

// Idempotent status/detail reads: skip SWR data cache, but reuse inflightStore concurrent dedupe.
export const NO_CACHE_DEDUPE_ONLY_PATTERNS = [
  /\/accounts\/(?!health-summary(?:$|\?)|roi(?:$|\?))[^/?]+(?:\/|$|\?)/i,
  /\/hme-connection(?:\/|$|\?)/i,
  /\/hme-forwarding(?:\/|$|\?)/i,
  /\/icloud-plus(?:\/|$|\?)/i,
  /\/readiness(?:\/|$|\?)/i,
  /\/icloud-mail\/setup(?:\/|$|\?)/i,
  /\/apple-native-auth(?:\/|$|\?)/i,
  /\/aliases\/[^/?]+(?:\/|$|\?)/i,
  /\/aliases\?(?!.*(?:^|&)view=summary(?:&|$))/i,
  /\/messages(?:\/|$|\?)/i,
  /\/jobs(?:\/|$|\?)/i,
  /-jobs?(?:\/|$|\?)/i,
  /\/inbox\/unattributed(?:\/|$|\?)/i,
  /\/pool\/webhooks\/deliveries(?:\/|$|\?)/i,
  /\/pool\/commercial-report(?:\/|$|\?)/i,
  /\/pool\/intents\/stats(?:\/|$|\?)/i,
];

const CORE_AGGREGATE_GROUPS = ["dashboard", "cockpit"];
const ACCOUNT_COLLECTION_SEGMENTS = new Set(["health-summary", "roi", "batch", "batch-delete", "import"]);

const ACCOUNT_SUBRESOURCE_RELATED_GROUPS = {
  "hme-connection": ["dashboard", "cockpit", "challenges"],
  "hme-forwarding": ["receivers", "inbox", "dashboard", "cockpit"],
  forwarding: ["receivers", "inbox", "dashboard", "cockpit"],
  "forward-routes": ["receivers", "inbox", "dashboard", "cockpit"],
  "icloud-mail": ["receivers", "inbox", "dashboard", "cockpit"],
  family: ["family", "dashboard", "cockpit"],
  "icloud-plus": ["icloud-plus", "family", "dashboard", "cockpit"],
  aliases: ["aliases", "groups", "pool", "dashboard", "cockpit"],
  "apple-aps": ["aps", "challenges", "dashboard", "cockpit"],
  "apple-native-auth": ["aps", "challenges", "dashboard", "cockpit"],
  "apple-auth": ["aps", "challenges", "dashboard", "cockpit"],
  "apple-account-auth": ["aps", "challenges", "dashboard", "cockpit"],
  "web-session": ["challenges", "dashboard", "cockpit"],
  "auto-login": ["challenges", "dashboard", "cockpit"],
  device: ["aps", "challenges", "dashboard", "cockpit"],
  devices: ["aps", "challenges", "dashboard", "cockpit"],
  "trusted-devices": ["aps", "challenges", "dashboard", "cockpit"],
  circle: ["aps", "challenges", "dashboard", "cockpit"],
  sync: ["inbox", "receivers", "dashboard", "cockpit"],
  "mail-transport": ["inbox", "receivers", "dashboard", "cockpit"],
  mail: ["inbox", "receivers", "dashboard", "cockpit"],
  messages: ["inbox", "dashboard", "cockpit"],
  readiness: ["dashboard", "cockpit", "challenges"],
  warmup: ["dashboard", "cockpit"],
  proxy: ["dashboard", "cockpit"],
};

const RELATED_GROUPS = {
  accounts: ["aliases", "family", "pool", "receivers", "inbox", "challenges"],
  aliases: ["accounts", "pool", "groups", "inbox"],
  archive: ["accounts", "system"],
  family: ["accounts", "icloud-plus"],
  inbox: ["accounts", "aliases"],
  pool: ["accounts", "aliases"],
  groups: ["aliases", "accounts", "pool", "inbox"],
  receivers: ["accounts"],
  challenges: ["accounts", "system"],
  system: ["accounts", "challenges", "observability"],
  observability: ["system", "challenges"],
  "icloud-plus": ["accounts", "family"],
  aps: ["accounts", "challenges"],
  admin: ["accounts", "challenges", "system", "observability"],
  "batch-jobs": ["accounts", "aliases", "pool", "groups", "inbox", "family", "challenges"],
};
const MAX_CACHE_ENTRIES = 256;

const cacheStore = new Map();
const inflightStore = new Map();
const revalidatingStore = new Map();
const revalidateListeners = new Set();
let cachePrincipal = "";
let cacheEpoch = 0;

let lastTransportRef = typeof globalThis.fetch === "function" ? globalThis.fetch : null;

const stats = {
  hits: 0, freshHits: 0, staleHits: 0, misses: 0, deduped: 0,
  revalidations: 0, revalidationErrors: 0, invalidations: 0, clears: 0,
  invalidationLog: [],
};

function createAbortError(reason) {
  if (reason && typeof reason === "object" && reason.name === "AbortError") return reason;
  return new DOMException("Request aborted", "AbortError");
}

function clonePayload(value) {
  if (value === null || value === undefined || typeof value !== "object") return value;
  if (typeof structuredClone === "function") {
    try { return structuredClone(value); } catch { /* fall through */ }
  }
  return JSON.parse(JSON.stringify(value));
}

function invalidateAllInflightEntries() {
  for (const job of inflightStore.values()) {
    job.invalidated = true;
  }
  inflightStore.clear();
  revalidatingStore.clear();
}

function syncTransportIdentity(currentFetch) {
  const ref = currentFetch ?? (typeof globalThis.fetch === "function" ? globalThis.fetch : null);
  if (ref && lastTransportRef && ref !== lastTransportRef) {
    cacheEpoch += 1;
    cacheStore.clear();
    invalidateAllInflightEntries();
  }
  lastTransportRef = ref;
}

export function setApiCachePrincipal(principal = "") {
  const next = String(principal || "").trim();
  if (next === cachePrincipal) return;
  cachePrincipal = next;
  cacheEpoch += 1;
  cacheStore.clear();
  invalidateAllInflightEntries();
}

export function getApiCachePrincipal() {
  return cachePrincipal;
}

function resolveScopePrincipal(principalOverride) {
  return String(principalOverride ?? cachePrincipal ?? "").trim() || "anon";
}

function buildScopedCacheKey(rawKey, principalOverride) {
  return `${resolveScopePrincipal(principalOverride)}::${rawKey}`;
}

function buildInflightKey(rawKey, principalOverride, epoch = cacheEpoch) {
  return `${resolveScopePrincipal(principalOverride)}::e${epoch}::${rawKey}`;
}

export function isSwrMutationMethod(method = "GET") {
  return MUTATION_METHODS.has(String(method || "GET").toUpperCase());
}

export function isSwrNeverDedupeRequest(path, options = {}) {
  if (String(options.method || "GET").toUpperCase() !== "GET") return true;
  if (options.bypassDedupe || options.cache === "no-store") return true;
  const target = String(path || "");
  if (!target) return true;
  return NEVER_DEDUPE_PATTERNS.some((re) => re.test(target));
}

export function isSwrDedupeableRequest(path, options = {}) {
  return !isSwrNeverDedupeRequest(path, options);
}

export function isSwrCacheableRequest(path, options = {}) {
  if (String(options.method || "GET").toUpperCase() !== "GET") return false;
  if (options.bypassCache || options.cache === "no-store") return false;
  const target = String(path || "");
  if (!target) return false;
  if (NEVER_DEDUPE_PATTERNS.some((re) => re.test(target))) return false;
  if (NO_CACHE_DEDUPE_ONLY_PATTERNS.some((re) => re.test(target))) return false;
  return true;
}

function normalizeCachePath(path) {
  return String(path || "")
    .split(/[?#]/, 1)[0]
    .replace(/^https?:\/\/[^/]+/i, "")
    .replace(/^(?:.*\/)?api\/v\d+\//i, "")
    .replace(/^\/+/, "")
    .replace(/\/+$/, "");
}

function parseCacheTarget(path) {
  const clean = normalizeCachePath(path);
  const segments = clean ? clean.split("/").filter(Boolean) : [];
  const group = segments[0] || "root";
  let entityPrefix = "";
  let subResource = "";
  if (group === "accounts" && segments.length >= 2 && !ACCOUNT_COLLECTION_SEGMENTS.has(segments[1].toLowerCase())) {
    entityPrefix = `accounts/${segments[1]}`;
    subResource = segments[2] ? segments[2].toLowerCase() : "";
  } else if (group === "aliases" && segments.length >= 2 && segments[1].toLowerCase() !== "summary") {
    entityPrefix = `aliases/${segments[1]}`;
    subResource = segments[2] ? segments[2].toLowerCase() : "";
  }
  return { group, entityPrefix, subResource, clean };
}

function resolveInvalidationSpec(detail) {
  const rawPath = detail.path ? String(detail.path) : "";
  if (!rawPath || rawPath === "*") {
    return { fullClear: true, group: "", entityPrefix: "", relatedGroups: new Set() };
  }
  const target = parseCacheTarget(rawPath);
  const method = String(detail.method || "").toUpperCase();
  const relatedGroups = new Set(CORE_AGGREGATE_GROUPS);

  if (target.group === "accounts" && target.entityPrefix) {
    if (target.subResource && Object.hasOwn(ACCOUNT_SUBRESOURCE_RELATED_GROUPS, target.subResource)) {
      for (const rel of ACCOUNT_SUBRESOURCE_RELATED_GROUPS[target.subResource]) relatedGroups.add(rel);
    } else if (!target.subResource || method === "DELETE") {
      for (const rel of ["aliases", "family", "pool", "receivers", "inbox", "challenges"]) relatedGroups.add(rel);
    } else {
      relatedGroups.add("family");
    }
    return {
      fullClear: false,
      group: target.group,
      entityPrefix: target.entityPrefix,
      relatedGroups,
    };
  }

  if (target.group === "aliases" && target.entityPrefix) {
    for (const rel of ["pool", "groups", "inbox"]) relatedGroups.add(rel);
    return {
      fullClear: false,
      group: target.group,
      entityPrefix: target.entityPrefix,
      relatedGroups,
    };
  }

  relatedGroups.add(target.group);
  if (Object.hasOwn(RELATED_GROUPS, target.group)) {
    for (const rel of RELATED_GROUPS[target.group]) relatedGroups.add(rel);
  }
  return {
    fullClear: false,
    group: target.group,
    entityPrefix: "",
    relatedGroups,
  };
}

function entryMatchesInvalidation(entry, spec) {
  if (spec.fullClear) return true;
  if (spec.entityPrefix) {
    if (entry.entityPrefix && entry.entityPrefix === spec.entityPrefix) return true;
    // Invalidate collection/summary entries of the same group (e.g. /accounts?limit=20, /accounts/health-summary),
    // while keeping unrelated sibling accounts (e.g. /accounts/99/...) intact.
    if (entry.group === spec.group && !entry.entityPrefix) return true;
    return spec.relatedGroups.has(entry.group);
  }
  return spec.relatedGroups.has(entry.group);
}

function saveEntry(key, data, targetMeta) {
  const updatedAt = Date.now();
  cacheStore.delete(key);
  cacheStore.set(key, {
    data,
    updatedAt,
    group: targetMeta.group,
    entityPrefix: targetMeta.entityPrefix || "",
  });
  if (cacheStore.size > MAX_CACHE_ENTRIES) cacheStore.delete(cacheStore.keys().next().value);
  return updatedAt;
}

function pushInvalidationLog(entry) {
  stats.invalidationLog.push(entry);
  if (stats.invalidationLog.length > 50) stats.invalidationLog.shift();
}

export function onSwrRevalidate(listener) {
  if (typeof listener !== "function") return () => {};
  revalidateListeners.add(listener);
  return () => { revalidateListeners.delete(listener); };
}

function emitSwrRevalidate(payload) {
  for (const listener of revalidateListeners) {
    try { listener(payload); } catch { /* isolate subscriber errors */ }
  }
}

export function invalidateApiCache(meta = {}) {
  const detail = typeof meta === "string" ? { reason: meta } : (meta || {});
  const spec = resolveInvalidationSpec(detail);
  const before = cacheStore.size;
  if (spec.fullClear) {
    cacheEpoch += 1;
    cacheStore.clear();
    invalidateAllInflightEntries();
  } else {
    for (const [key, entry] of cacheStore) {
      if (entryMatchesInvalidation(entry, spec)) cacheStore.delete(key);
    }
    for (const [key, job] of inflightStore) {
      if (entryMatchesInvalidation(job, spec)) {
        job.invalidated = true;
        inflightStore.delete(key);
      }
    }
    for (const [key, job] of revalidatingStore) {
      if (entryMatchesInvalidation(job, spec)) {
        job.invalidated = true;
        revalidatingStore.delete(key);
      }
    }
  }
  const clearedEntries = before - cacheStore.size;
  stats.invalidations += 1;
  const loggedGroups = spec.fullClear
    ? ["*"]
    : [...new Set([spec.group, ...spec.relatedGroups].filter(Boolean))];
  pushInvalidationLog({
    reason: detail.reason || "mutation",
    method: detail.method ? String(detail.method).toUpperCase() : "",
    path: String(detail.path || "*"),
    entityPrefix: spec.entityPrefix || "",
    groups: loggedGroups,
    clearedEntries,
    at: Date.now(),
  });
  return clearedEntries;
}

export function invalidateMutation(method, path) {
  if (/\/(?:auth|admin\/(?:operators|grants))(?:\/|\?|$)/.test(path)) return clearApiCache("auth-change");
  return invalidateApiCache({ method, path, reason: "mutation" });
}

export function clearApiCache(reason = "manual") {
  stats.clears += 1;
  return invalidateApiCache({ reason, method: "CLEAR" });
}

export function getApiCacheStats() {
  return {
    size: cacheStore.size,
    inflightCount: inflightStore.size,
    revalidatingCount: revalidatingStore.size,
    principal: cachePrincipal,
    epoch: cacheEpoch,
    keys: Array.from(cacheStore.keys()),
    inflightKeys: Array.from(inflightStore.keys()),
    ...stats,
    lastInvalidation: stats.invalidationLog[stats.invalidationLog.length - 1] || null,
    invalidationLog: [...stats.invalidationLog],
  };
}

function subscribeToInflightJob(job, inflightKey, signal) {
  if (signal?.aborted) {
    return Promise.reject(createAbortError(signal.reason));
  }
  job.subscribers += 1;
  let released = false;
  const release = (wasAborted) => {
    if (released) return;
    released = true;
    job.subscribers = Math.max(0, job.subscribers - 1);
    if (wasAborted && !job.settled && job.subscribers === 0) {
      if (inflightStore.get(inflightKey) === job) {
        inflightStore.delete(inflightKey);
      }
      if (!job.controller.signal.aborted) {
        job.controller.abort(signal?.reason);
      }
    }
  };

  return new Promise((resolve, reject) => {
    const onAbort = () => {
      release(true);
      reject(createAbortError(signal?.reason));
    };
    if (signal) {
      signal.addEventListener("abort", onAbort, { once: true });
    }
    job.promise.then(
      (val) => {
        if (signal) signal.removeEventListener("abort", onAbort);
        if (!released) {
          release(false);
          resolve(clonePayload(val));
        }
      },
      (err) => {
        if (signal) signal.removeEventListener("abort", onAbort);
        if (!released) {
          release(false);
          reject(err);
        }
      },
    );
  });
}

function triggerBackgroundRevalidate(scopedKey, inflightKey, fetcher, path, targetMeta, requestEpoch, principal) {
  if (revalidatingStore.has(scopedKey) || inflightStore.has(inflightKey)) return;
  const job = {
    group: targetMeta.group,
    entityPrefix: targetMeta.entityPrefix,
    epoch: requestEpoch,
    principal,
    invalidated: false,
  };
  revalidatingStore.set(scopedKey, job);
  Promise.resolve().then(() => {
    if (revalidatingStore.get(scopedKey) === job && !job.invalidated && cacheEpoch === requestEpoch) {
      return fetcher(undefined);
    }
    return undefined;
  }).then((data) => {
    if (
      revalidatingStore.get(scopedKey) !== job ||
      job.invalidated ||
      cacheEpoch !== requestEpoch ||
      resolveScopePrincipal() !== principal
    ) {
      return;
    }
    const updatedAt = saveEntry(scopedKey, data, targetMeta);
    stats.revalidations += 1;
    if (revalidateListeners.size) emitSwrRevalidate({ key: scopedKey, path, data: clonePayload(data), updatedAt });
  }).catch(() => { stats.revalidationErrors += 1; }).finally(() => {
    if (revalidatingStore.get(scopedKey) === job) revalidatingStore.delete(scopedKey);
  });
}

export async function executeWithSwr(cacheKey, fetcher, options = {}) {
  const path = options.path || cacheKey;
  syncTransportIdentity(options.transportRef);
  const { signal, bypassCache } = options;

  if (isSwrNeverDedupeRequest(path, options)) {
    return fetcher(signal);
  }
  if (signal?.aborted) {
    throw createAbortError(signal.reason);
  }

  const cacheable = isSwrCacheableRequest(path, bypassCache ? { ...options, bypassCache: false } : options);
  const principal = resolveScopePrincipal(options.principal);
  const requestEpoch = cacheEpoch;
  const scopedKey = buildScopedCacheKey(cacheKey, principal);
  const inflightKey = buildInflightKey(cacheKey, principal, requestEpoch);
  const targetMeta = parseCacheTarget(path);
  const freshTtlMs = options.freshTtlMs ?? SWR_FRESH_TTL_MS;
  const staleTtlMs = options.staleTtlMs ?? SWR_STALE_TTL_MS;

  if (cacheable && !bypassCache) {
    const cached = cacheStore.get(scopedKey);
    if (cached) {
      const age = Date.now() - cached.updatedAt;
      cacheStore.delete(scopedKey);
      if (age >= 0 && (age < freshTtlMs || age < staleTtlMs)) {
        cacheStore.set(scopedKey, cached);
        stats.hits += 1;
        if (age < freshTtlMs) stats.freshHits += 1;
        else {
          stats.staleHits += 1;
          triggerBackgroundRevalidate(
            scopedKey,
            inflightKey,
            options.revalidateFetcher || fetcher,
            path,
            targetMeta,
            requestEpoch,
            principal,
          );
        }
        return clonePayload(cached.data);
      }
    }
  }

  // Reuse inflight request within the same principal + epoch unless bypassCache demands a fresh read.
  const existing = inflightStore.get(inflightKey);
  if (bypassCache) {
    if (existing) {
      // Detach any older inflight job so a late-settling stale response cannot overwrite fresh cache.
      existing.invalidated = true;
      inflightStore.delete(inflightKey);
    }
  } else if (existing && !existing.invalidated && !existing.controller.signal.aborted) {
    stats.deduped += 1;
    return subscribeToInflightJob(existing, inflightKey, signal);
  }

  stats.misses += 1;
  if (cacheable) {
    revalidatingStore.delete(scopedKey);
  }
  const sharedController = new AbortController();
  const job = {
    group: targetMeta.group,
    entityPrefix: targetMeta.entityPrefix,
    path,
    principal,
    epoch: requestEpoch,
    controller: sharedController,
    subscribers: 0,
    settled: false,
    invalidated: false,
    promise: null,
  };
  inflightStore.set(inflightKey, job);

  let rawPromise;
  try {
    rawPromise = Promise.resolve(fetcher(sharedController.signal));
  } catch (syncError) {
    rawPromise = Promise.reject(syncError);
  }

  job.promise = rawPromise
    .then((data) => {
      job.settled = true;
      if (
        cacheable &&
        !job.invalidated &&
        !sharedController.signal.aborted &&
        inflightStore.get(inflightKey) === job &&
        cacheEpoch === requestEpoch &&
        resolveScopePrincipal(options.principal) === principal
      ) {
        saveEntry(scopedKey, data, targetMeta);
      }
      return data;
    })
    .catch((err) => {
      job.settled = true;
      throw err;
    })
    .finally(() => {
      if (inflightStore.get(inflightKey) === job) {
        inflightStore.delete(inflightKey);
      }
    });
  // Guard against UnhandledPromiseRejection if all subscribers abort before the underlying promise rejects.
  job.promise.catch(() => {});

  return subscribeToInflightJob(job, inflightKey, signal);
}

export async function cachedJsonFetch(url, options = {}) {
  const method = String(options.method || "GET").toUpperCase();
  const fetchFn = options.fetchImpl || globalThis.fetch;
  const rawHeaders = new Headers(options.headers || {});
  const hasExplicitAuthHeader =
    rawHeaders.has("Authorization") ||
    rawHeaders.has("X-API-Key") ||
    rawHeaders.has("X-CSRF-Token");
  const runFetch = async (signal) => {
    const headers = new Headers(options.headers || {});
    if (!headers.has("Accept")) headers.set("Accept", "application/json");
    const isJsonBody = options.body !== undefined && typeof options.body === "object" && !(options.body instanceof FormData);
    if (isJsonBody && !headers.has("Content-Type")) headers.set("Content-Type", "application/json");
    const res = await fetchFn(url, {
      method, headers,
      body: isJsonBody ? JSON.stringify(options.body) : options.body,
      credentials: options.credentials || "same-origin", signal,
    });
    if (res.status === 401) clearApiCache("unauthorized");
    if (!res.ok) {
      const err = new Error(`HTTP ${res.status}`);
      err.status = res.status;
      throw err;
    }
    return res.status === 204 ? null : res.json();
  };

  if (isSwrMutationMethod(method)) {
    try {
      const out = await runFetch(options.signal);
      invalidateMutation(method, url);
      if (typeof window !== "undefined") {
        window.dispatchEvent(new CustomEvent("icloud:api-mutation", { detail: { method, path: url } }));
      }
      return out;
    } catch (err) {
      if (err?.status !== 401) {
        invalidateApiCache({ method, path: url, reason: "mutation-failed" });
      }
      throw err;
    }
  }
  if (hasExplicitAuthHeader || (options.credentials && options.credentials !== "same-origin")) {
    return runFetch(options.signal);
  }
  return executeWithSwr(`json:${url}`, runFetch, { ...options, method, path: url, transportRef: fetchFn });
}
