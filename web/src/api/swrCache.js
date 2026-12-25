export const SWR_FRESH_TTL_MS = 8_000;
export const SWR_STALE_TTL_MS = 90_000;

const MUTATION_METHODS = new Set(["POST", "PUT", "PATCH", "DELETE"]);
const EXCLUDED_PATTERNS = [
  /\/events(?:\/|$|\?)/i, /\/local-code(?:\/|$|\?)/i, /\/reveal(?:\/|$|\?)/i,
  /\.csv(?:$|\?)/i, /\/raw(?:\/|$|\?)/i, /\/stream(?:\/|$|\?)/i,
  /\/auth\//i, /\/apple-account-auth(?:\/|$|\?)/i, /\/apple-aps(?:\/|$|\?)/i, /\/device\//i,
  /\/messages(?:\/|$|\?)/i, /\/jobs(?:\/|$|\?)/i, /-jobs?(?:\/|$|\?)/i,
  /\/aliases\/[^/?]+(?:$|\?)/i, /\/aliases\?(?!.*(?:^|&)view=summary(?:&|$))/i,
  /\/inbox\/unattributed(?:\/|$|\?)/i,
  /\/pool\/webhooks\/deliveries(?:\/|$|\?)/i,
  /\/accounts\/[^/?]+(?:$|\?)/i,
  /\/icloud-plus(?:\/|$|\?)/i,
  /\/pool\/commercial-report(?:\/|$|\?)/i,
  /\/pool\/intents\/stats(?:\/|$|\?)/i,
];
const AGGREGATE_GROUPS = ["dashboard", "cockpit", "system", "challenges", "observability"];
const RELATED_GROUPS = {
  accounts: ["aliases", "family", "pool", "receivers", "inbox", "system", "challenges", "observability"],
  aliases: ["accounts", "pool", "groups", "inbox", "observability"],
  archive: ["accounts", "system", "observability"],
  family: ["accounts", "system", "observability"],
  inbox: ["accounts", "aliases", "system", "observability"],
  pool: ["accounts", "aliases", "system", "observability"],
  groups: ["aliases", "accounts", "pool", "inbox"],
  receivers: ["accounts", "observability"],
  challenges: ["accounts", "system", "observability"],
  system: ["accounts", "challenges", "observability"],
  observability: ["accounts", "system", "challenges"],
  "icloud-plus": ["accounts", "system", "observability"],
  aps: ["accounts", "system", "observability"],
  admin: ["accounts", "challenges", "system", "observability"],
  "batch-jobs": ["accounts", "aliases", "pool", "groups", "inbox", "system", "observability"],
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

function clonePayload(value) {
  if (value === null || value === undefined || typeof value !== "object") return value;
  if (typeof structuredClone === "function") {
    try { return structuredClone(value); } catch { /* fall through */ }
  }
  return JSON.parse(JSON.stringify(value));
}

function syncTransportIdentity(currentFetch) {
  const ref = currentFetch ?? (typeof globalThis.fetch === "function" ? globalThis.fetch : null);
  if (ref && lastTransportRef && ref !== lastTransportRef) {
    cacheStore.clear();
    inflightStore.clear();
    revalidatingStore.clear();
  }
  lastTransportRef = ref;
}

export function setApiCachePrincipal(principal = "") {
  const next = String(principal || "").trim();
  if (next === cachePrincipal) return;
  cachePrincipal = next;
  cacheEpoch += 1;
  cacheStore.clear();
  inflightStore.clear();
  revalidatingStore.clear();
}

export function getApiCachePrincipal() {
  return cachePrincipal;
}

function buildScopedCacheKey(rawKey, principalOverride) {
  const scope = String(principalOverride ?? cachePrincipal ?? "").trim() || "anon";
  return `${scope}::${rawKey}`;
}

export function isSwrMutationMethod(method = "GET") {
  return MUTATION_METHODS.has(String(method || "GET").toUpperCase());
}

export function isSwrCacheableRequest(path, options = {}) {
  if (String(options.method || "GET").toUpperCase() !== "GET") return false;
  if (options.bypassCache || options.cache === "no-store") return false;
  const target = String(path || "");
  return Boolean(target) && !EXCLUDED_PATTERNS.some((re) => re.test(target));
}

function extractResourceGroup(path) {
  return String(path).split(/[?#]/, 1)[0].replace(/^https?:\/\/[^/]+/i, "")
    .replace(/^(?:.*\/)?api\/v\d+\//i, "").split("/").find(Boolean) || "root";
}

function saveEntry(key, data, group) {
  const updatedAt = Date.now();
  cacheStore.delete(key);
  cacheStore.set(key, { data, updatedAt, group });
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
  const group = detail.path && extractResourceGroup(detail.path);
  const groups = new Set(AGGREGATE_GROUPS);
  if (group) groups.add(group);
  if (Object.hasOwn(RELATED_GROUPS, group)) RELATED_GROUPS[group].forEach((related) => groups.add(related));
  const before = cacheStore.size;
  cacheEpoch += 1;
  for (const store of [cacheStore, inflightStore, revalidatingStore]) {
    if (!group) store.clear();
    else {
      for (const [key, entry] of store) {
        if (groups.has(entry.group)) store.delete(key);
      }
    }
  }
  const clearedEntries = before - cacheStore.size;
  stats.invalidations += 1;
  pushInvalidationLog({
    reason: detail.reason || "mutation",
    method: detail.method ? String(detail.method).toUpperCase() : "",
    path: String(detail.path || "*"),
    groups: [...groups],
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
    size: cacheStore.size, inflightCount: inflightStore.size, revalidatingCount: revalidatingStore.size,
    keys: Array.from(cacheStore.keys()), ...stats,
    lastInvalidation: stats.invalidationLog[stats.invalidationLog.length - 1] || null,
    invalidationLog: [...stats.invalidationLog],
  };
}

function waitWithOptionalSignal(promise, signal) {
  if (!signal) return promise;
  if (signal.aborted) return Promise.reject(new DOMException("Request aborted", "AbortError"));
  return new Promise((resolve, reject) => {
    const onAbort = () => reject(new DOMException("Request aborted", "AbortError"));
    signal.addEventListener("abort", onAbort, { once: true });
    promise.then(
      (val) => { signal.removeEventListener("abort", onAbort); resolve(val); },
      (err) => { signal.removeEventListener("abort", onAbort); reject(err); },
    );
  });
}

function triggerBackgroundRevalidate(key, fetcher, path, group) {
  if (revalidatingStore.has(key) || inflightStore.has(key)) return;
  const job = { group };
  revalidatingStore.set(key, job);
  Promise.resolve().then(() => {
    if (revalidatingStore.get(key) === job) return fetcher(undefined);
  }).then((data) => {
    if (revalidatingStore.get(key) !== job) return;
    const updatedAt = saveEntry(key, data, group);
    stats.revalidations += 1;
    if (revalidateListeners.size) emitSwrRevalidate({ key, path, data: clonePayload(data), updatedAt });
  }).catch(() => { stats.revalidationErrors += 1; }).finally(() => {
    if (revalidatingStore.get(key) === job) revalidatingStore.delete(key);
  });
}

export async function executeWithSwr(cacheKey, fetcher, options = {}) {
  const path = options.path || cacheKey;
  syncTransportIdentity(options.transportRef);
  const { signal, bypassCache } = options;
  if (!isSwrCacheableRequest(path, bypassCache ? { ...options, bypassCache: false } : options)) return fetcher(signal);
  if (signal?.aborted) throw new DOMException("Request aborted", "AbortError");

  const scopedKey = buildScopedCacheKey(cacheKey, options.principal);
  const group = extractResourceGroup(path);
  const freshTtlMs = options.freshTtlMs ?? SWR_FRESH_TTL_MS;
  const staleTtlMs = options.staleTtlMs ?? SWR_STALE_TTL_MS;
  const cached = !bypassCache && cacheStore.get(scopedKey);
  if (cached) {
    const age = Date.now() - cached.updatedAt;
    cacheStore.delete(scopedKey);
    if (age >= 0 && (age < freshTtlMs || age < staleTtlMs)) {
      cacheStore.set(scopedKey, cached);
      stats.hits += 1;
      if (age < freshTtlMs) stats.freshHits += 1;
      else {
        stats.staleHits += 1;
        triggerBackgroundRevalidate(scopedKey, options.revalidateFetcher || fetcher, path, group);
      }
      return clonePayload(cached.data);
    }
  }

  const existing = !bypassCache && inflightStore.get(scopedKey);
  if (existing) {
    stats.deduped += 1;
    try {
      return clonePayload(await waitWithOptionalSignal(existing.promise, signal));
    } catch (err) {
      if (err?.name === "AbortError" && !signal?.aborted && existing.ownerSignal?.aborted) {
        return executeWithSwr(cacheKey, fetcher, options);
      }
      throw err;
    }
  }

  stats.misses += 1;
  revalidatingStore.delete(scopedKey);
  const requestEpoch = cacheEpoch;
  const job = { group, ownerSignal: signal, epoch: requestEpoch };
  inflightStore.set(scopedKey, job);
  try {
    job.promise = Promise.resolve(fetcher(signal));
    const data = await job.promise;
    // Keep the transport payload private. Each caller receives one independent copy.
    if (inflightStore.get(scopedKey) === job && cacheEpoch === requestEpoch) {
      saveEntry(scopedKey, data, group);
    }
    return clonePayload(data);
  } finally {
    if (inflightStore.get(scopedKey) === job) inflightStore.delete(scopedKey);
  }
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
