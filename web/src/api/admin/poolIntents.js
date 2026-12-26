import { apiRequest } from "../client.js";
import { firstDefined, integerAtLeast } from "../helpers.js";
import { isPlainObject, unwrapApiData } from "../../utils/coerce.js";
import { F, normalizeRecord } from "./schema.js";
import {
  BUILTIN_INTENT_SERVICES,
  CORE_INTENT_SERVICE_KEYS,
  INTENT_SERVICE_ALIASES,
  INTENT_SERVICE_PRESETS,
  INTENT_SNIPPET_LANGUAGES,
  buildIntentApiSnippet,
  resolveIntentServiceLabel,
  resolveIntentServiceTarget,
  shellSingleQuote,
} from "../../utils/poolIntentSnippets.js";

export {
  BUILTIN_INTENT_SERVICES,
  CORE_INTENT_SERVICE_KEYS,
  INTENT_SERVICE_PRESETS,
  INTENT_SNIPPET_LANGUAGES,
  buildIntentApiSnippet,
  resolveIntentServiceLabel,
  resolveIntentServiceTarget,
  shellSingleQuote,
};

function nonNegativeMs(value) {
  const num = Number(value);
  return Number.isFinite(num) && num > 0 ? Math.round(num) : 0;
}

export function formatIntentFulfillMs(ms, fulfilledCount = 1) {
  const safeMs = nonNegativeMs(ms);
  if (safeMs <= 0 && Number(fulfilledCount) <= 0) return "—";
  if (safeMs <= 0) return "0 ms";
  return safeMs < 1000 ? `${safeMs} ms` : `${(safeMs / 1000).toFixed(1)} s`;
}

export function normalizeIntentHitRate(rawRate, fulfilledCount, totalRequests, explicitPct) {
  const safeTotal = integerAtLeast(totalRequests, 0, 0);
  const safeFulfilled = integerAtLeast(fulfilledCount, 0, 0);
  const computedPct =
    totalRequests !== undefined && totalRequests !== null && fulfilledCount !== undefined && fulfilledCount !== null && safeTotal > 0
      ? Math.min(100, Math.max(0, (safeFulfilled / safeTotal) * 100))
      : null;

  if (explicitPct !== undefined && explicitPct !== null && explicitPct !== "") {
    const pctNum = Number(explicitPct);
    if (Number.isFinite(pctNum)) return Math.round(Math.min(100, Math.max(0, pctNum)) * 10) / 10;
  }
  if (rawRate !== undefined && rawRate !== null && rawRate !== "") {
    const num = Number(rawRate);
    if (Number.isFinite(num)) {
      if (num <= 0) return 0;
      let pct;
      if (num > 1) pct = Math.min(100, num);
      else if (computedPct !== null) pct = Math.abs(num * 100 - computedPct) <= Math.abs(num - computedPct) ? num * 100 : num;
      else pct = num * 100;
      return Math.round(Math.min(100, Math.max(0, pct)) * 10) / 10;
    }
  }
  return computedPct !== null ? Math.round(computedPct * 10) / 10 : 0;
}

function normalizeIntentServiceSource(raw) {
  const val = String(raw ?? "").trim().toLowerCase();
  return val === "intent" || val === "standard_pool" || val === "hybrid" ? val : "";
}

function withDualIntentCounters(base) {
  return {
    ...base,
    total_requests: base.totalRequests,
    fulfilled_count: base.fulfilledCount,
    waiting_count: base.waitingCount,
    expired_count: base.expiredCount,
    cancelled_count: base.cancelledCount,
    hit_rate: base.hitRate,
    hitRateText: `${base.hitRate.toFixed(1)}%`,
    avg_fulfill_ms: base.avgFulfillMs,
    avgFulfillText: formatIntentFulfillMs(base.avgFulfillMs, base.fulfilledCount),
  };
}

export function normalizePoolIntentServiceStat(raw = {}, fallbackService = "") {
  const src = isPlainObject(raw) ? raw : {};
  const rawService = firstDefined(src, "service", "Service", "name", "key") ?? fallbackService;
  const lowered = String(rawService || "custom").trim().toLowerCase() || "custom";
  const service = INTENT_SERVICE_ALIASES[lowered] || lowered;
  const fulfilledRaw = firstDefined(src, "fulfilled_count", "fulfilledCount", "fulfilled", "hit_count", "hitCount", "hits", "succeeded");

  const rec = normalizeRecord(src, {
    service: () => service,
    label: F.fn((v) => String(v || "").trim() || resolveIntentServiceLabel(service)),
    source: F.fn(normalizeIntentServiceSource),
    fulfilledCount: F.fn(() => integerAtLeast(fulfilledRaw, 0, 0)).dual(),
    waitingCount: F.int(0, "waiting_count", "waiting").dual(),
    expiredCount: F.int(0, "expired_count", "expired").dual(),
    cancelledCount: F.int(0, "cancelled_count", "cancelled", "canceled_count").dual(),
    totalRequests: F.fn((v, _s, out) => {
      const summed = out.fulfilledCount + out.waitingCount + out.expiredCount + out.cancelledCount;
      return v !== undefined && v !== null ? integerAtLeast(v, 0, summed) : summed;
    }, "total_requests", "total_intents", "requests", "count", "total").dual(),
    hitRate: F.fn((_v, s, out) => {
      const explicitPct = firstDefined(s, "hit_rate_pct", "hitRatePct", "fulfill_rate_pct", "fulfillRatePct");
      const rawRate = firstDefined(s, "hit_rate", "hitRate", "fulfill_rate", "fulfillRate", "fulfilled_rate");
      return normalizeIntentHitRate(rawRate, fulfilledRaw !== undefined ? out.fulfilledCount : undefined, out.totalRequests, explicitPct);
    }).dual(),
    hitRateText: (_s, out) => `${out.hitRate.toFixed(1)}%`,
    avgFulfillMs: F.fn(nonNegativeMs, "avg_fulfill_ms", "average_fulfill_ms", "avg_latency_ms", "mean_fulfill_ms").dual(),
    avgFulfillText: (_s, out) => formatIntentFulfillMs(out.avgFulfillMs, out.fulfilledCount),
    standardClaims: F.int(0).dual(),
    standardClaims30d: F.int(0, "standard_claims_30d", "standardClaims30d").dual("standard_claims_30d"),
    messages24h: F.int(0, "messages_24h", "messages24h").dual("messages_24h"),
    otp24h: F.int(0, "otp_24h", "otp24h").dual("otp_24h"),
    otpAllTime: F.int(0).dual(),
  });
  return rec;
}

function extractRawServiceEntries(root) {
  const listCandidate = firstDefined(root, "services", "by_service", "byService", "items", "breakdown");
  if (Array.isArray(listCandidate)) return listCandidate.map((entry) => normalizePoolIntentServiceStat(entry));
  if (isPlainObject(listCandidate)) {
    return Object.entries(listCandidate).map(([key, val]) =>
      normalizePoolIntentServiceStat(typeof val === "number" ? { service: key, total_requests: val } : val, key),
    );
  }
  return [];
}

function mergeDuplicateServices(entries) {
  const byKey = new Map();
  for (const item of entries) {
    const existing = byKey.get(item.service);
    if (!existing) {
      byKey.set(item.service, { ...item });
      continue;
    }
    const prevW = existing.fulfilledCount || existing.totalRequests;
    const nextW = item.fulfilledCount || item.totalRequests;
    const totalRequests = existing.totalRequests + item.totalRequests;
    const fulfilledCount = existing.fulfilledCount + item.fulfilledCount;
    const combinedW = prevW + nextW;
    const avgFulfillMs = combinedW > 0
      ? Math.round((existing.avgFulfillMs * prevW + item.avgFulfillMs * nextW) / combinedW)
      : Math.max(existing.avgFulfillMs, item.avgFulfillMs);
    const standardClaims = existing.standardClaims + item.standardClaims;
    const standardClaims30d = existing.standardClaims30d + item.standardClaims30d;
    const messages24h = existing.messages24h + item.messages24h;
    const otp24h = existing.otp24h + item.otp24h;
    const otpAllTime = existing.otpAllTime + item.otpAllTime;

    byKey.set(
      item.service,
      withDualIntentCounters({
        ...existing,
        source: !existing.source ? (item.source || "") : !item.source || existing.source === item.source ? existing.source : "hybrid",
        totalRequests,
        fulfilledCount,
        waitingCount: existing.waitingCount + item.waitingCount,
        expiredCount: existing.expiredCount + item.expiredCount,
        cancelledCount: existing.cancelledCount + item.cancelledCount,
        hitRate: normalizeIntentHitRate(undefined, fulfilledCount, totalRequests, undefined),
        avgFulfillMs,
        standardClaims, standard_claims: standardClaims,
        standardClaims30d, standard_claims_30d: standardClaims30d,
        messages24h, messages_24h: messages24h,
        otp24h, otp_24h: otp24h,
        otpAllTime, otp_all_time: otpAllTime,
      }),
    );
  }
  return [...byKey.values()];
}

const INTENT_SUMMARY_SCHEMA = {
  hasSummary: () => true,
  window: F.trim("", "window", "period"),
  updatedAt: F.isoDate(null),
  intentTotal: F.int(0),
  intentFulfilled: F.int(0),
  intentWaiting: F.int(0),
  intentExpired: F.int(0),
  intentCancelled: F.int(0),
  intentHitRate: F.fn((v, _s, out) => normalizeIntentHitRate(v, out.intentFulfilled, out.intentTotal, undefined)),
  intentAvgFulfillMs: F.fn(nonNegativeMs),
  poolAvailable: F.int(0),
  poolEnrolled: F.int(0),
  claims24h: F.int(0, "claims_24h", "claims24h"),
  claims7d: F.int(0, "claims_7d", "claims7d"),
  claims30d: F.int(0, "claims_30d", "claims30d"),
  claimsAllTime: F.int(0),
  messages24h: F.int(0, "messages_24h", "messages24h"),
  messages7d: F.int(0, "messages_7d", "messages7d"),
  messagesAllTime: F.int(0),
  otp24h: F.int(0, "otp_24h", "otp24h"),
  otp7d: F.int(0, "otp_7d", "otp7d"),
  otpAllTime: F.int(0),
  standardProjectsEnabled: F.int(0),
};

const EMPTY_INTENT_SUMMARY = Object.freeze({
  ...normalizeRecord({}, INTENT_SUMMARY_SCHEMA),
  hasSummary: false,
});

function normalizeIntentSummary(rawSummary) {
  return isPlainObject(rawSummary) ? normalizeRecord(rawSummary, INTENT_SUMMARY_SCHEMA) : { ...EMPTY_INTENT_SUMMARY };
}

export function normalizePoolIntentStats(raw) {
  const unwrapped = unwrapApiData(raw);
  const services = mergeDuplicateServices(extractRawServiceEntries(unwrapped));
  const rawObs = firstDefined(unwrapped, "observed_services", "observedServices");
  const observedServices = mergeDuplicateServices(Array.isArray(rawObs) ? rawObs.map((e) => normalizePoolIntentServiceStat(e)) : []);
  const summary = normalizeIntentSummary(firstDefined(unwrapped, "summary", "Summary"));

  const sumOf = (k) => services.reduce((acc, s) => acc + s[k], 0);
  const sumRequests = sumOf("totalRequests");
  const sumFulfilled = sumOf("fulfilledCount");
  const explicitTotalRaw = firstDefined(unwrapped, "total_requests", "totalRequests", "total_intents", "totalIntents", "requests", "total");
  const explicitFulfilledRaw = firstDefined(unwrapped, "fulfilled_count", "fulfilledCount", "fulfilled", "hit_count", "hitCount", "hits");

  const fulfilledCount = explicitFulfilledRaw !== undefined && explicitFulfilledRaw !== null
    ? integerAtLeast(explicitFulfilledRaw, 0, sumFulfilled)
    : summary.hasSummary ? Math.max(sumFulfilled, summary.intentFulfilled) : sumFulfilled;
  const waitingCount = integerAtLeast(firstDefined(unwrapped, "waiting_count", "waitingCount", "waiting"), 0, summary.hasSummary ? Math.max(sumOf("waitingCount"), summary.intentWaiting) : sumOf("waitingCount"));
  const expiredCount = integerAtLeast(firstDefined(unwrapped, "expired_count", "expiredCount", "expired"), 0, summary.hasSummary ? Math.max(sumOf("expiredCount"), summary.intentExpired) : sumOf("expiredCount"));
  const cancelledCount = integerAtLeast(firstDefined(unwrapped, "cancelled_count", "cancelledCount", "cancelled"), 0, summary.hasSummary ? Math.max(sumOf("cancelledCount"), summary.intentCancelled) : sumOf("cancelledCount"));

  const fallbackTotal = Math.max(sumRequests, fulfilledCount + waitingCount + expiredCount + cancelledCount, summary.hasSummary ? summary.intentTotal : 0);
  const totalRequests = explicitTotalRaw !== undefined && explicitTotalRaw !== null ? integerAtLeast(explicitTotalRaw, 0, fallbackTotal) : fallbackTotal;

  const explicitPct = firstDefined(unwrapped, "hit_rate_pct", "hitRatePct", "fulfill_rate_pct", "fulfillRatePct");
  const rawRate = firstDefined(unwrapped, "hit_rate", "hitRate", "fulfill_rate", "fulfillRate", "fulfilled_rate");
  const hasFulfilledSource = explicitFulfilledRaw !== undefined || services.length > 0 || summary.hasSummary;
  const hitRate = normalizeIntentHitRate(rawRate ?? (summary.hasSummary ? summary.intentHitRate : undefined), hasFulfilledSource ? fulfilledCount : undefined, totalRequests, explicitPct);

  const explicitAvgMs = firstDefined(unwrapped, "avg_fulfill_ms", "avgFulfillMs", "average_fulfill_ms", "avg_latency_ms", "avgLatencyMs", "mean_fulfill_ms");
  let avgFulfillMs = 0;
  if (explicitAvgMs !== undefined && explicitAvgMs !== null && explicitAvgMs !== "") {
    avgFulfillMs = nonNegativeMs(explicitAvgMs);
  } else if (summary.hasSummary && summary.intentAvgFulfillMs > 0) {
    avgFulfillMs = summary.intentAvgFulfillMs;
  } else if (services.length > 0) {
    const denom = services.reduce((acc, s) => acc + (s.avgFulfillMs > 0 ? s.fulfilledCount || s.totalRequests : 0), 0);
    if (denom > 0) {
      avgFulfillMs = Math.round(services.reduce((acc, s) => acc + s.avgFulfillMs * (s.avgFulfillMs > 0 ? s.fulfilledCount || s.totalRequests : 0), 0) / denom);
    }
  }

  return withDualIntentCounters({
    available: unwrapped.available !== false,
    unready: Boolean(unwrapped.unready),
    window: String(firstDefined(unwrapped, "window", "period") || summary.window || "").trim() || "all_time",
    updatedAt: firstDefined(unwrapped, "updated_at", "updatedAt", "checked_at", "checkedAt") || summary.updatedAt || null,
    totalRequests,
    fulfilledCount,
    waitingCount,
    expiredCount,
    cancelledCount,
    hitRate,
    avgFulfillMs,
    summary,
    services,
    observed_services: observedServices,
    observedServices,
  });
}

export function buildIntentServiceScoreboard(statsOrServices, coreKeys = CORE_INTENT_SERVICE_KEYS) {
  const mapByService = new Map();
  const baseList = Array.isArray(statsOrServices) ? statsOrServices : Array.isArray(statsOrServices?.services) ? statsOrServices.services : [];
  for (const entry of baseList) {
    const item = normalizePoolIntentServiceStat(entry);
    mapByService.set(item.service, item);
  }

  if (!Array.isArray(statsOrServices)) {
    const observed = Array.isArray(statsOrServices?.observedServices)
      ? statsOrServices.observedServices
      : Array.isArray(statsOrServices?.observed_services)
        ? statsOrServices.observed_services
        : [];
    for (const entry of observed) {
      const obs = normalizePoolIntentServiceStat(entry);
      const prev = mapByService.get(obs.service);
      if (!prev) {
        mapByService.set(obs.service, obs);
      } else {
        const useObs = obs.totalRequests > 0 || prev.totalRequests === 0;
        const pick = useObs ? obs : prev;
        mapByService.set(
          obs.service,
          withDualIntentCounters({
            ...prev,
            ...obs,
            source: obs.source || prev.source,
            totalRequests: pick.totalRequests,
            fulfilledCount: pick.fulfilledCount,
            waitingCount: pick.waitingCount,
            expiredCount: pick.expiredCount,
            cancelledCount: pick.cancelledCount,
            hitRate: pick.hitRate,
            avgFulfillMs: pick.avgFulfillMs,
          }),
        );
      }
    }
  }

  const result = [];
  const seen = new Set();
  for (const key of coreKeys) {
    const k = String(key || "").trim().toLowerCase();
    if (!k || seen.has(k)) continue;
    seen.add(k);
    result.push(mapByService.get(k) || normalizePoolIntentServiceStat({ service: k }));
  }

  const extras = [...mapByService.values()]
    .filter((item) => !seen.has(item.service))
    .sort((a, b) => b.totalRequests - a.totalRequests || b.standardClaims - a.standardClaims || b.otpAllTime - a.otpAllTime || b.messages24h - a.messages24h || a.service.localeCompare(b.service));
  for (const extra of extras) {
    seen.add(extra.service);
    result.push(extra);
  }
  return result;
}

export async function getPoolIntentStats(params = {}, options = {}) {
  if (options?.signal?.aborted) throw new DOMException("Request aborted", "AbortError");
  const qs = new URLSearchParams();
  if (params?.days != null && params.days !== "") qs.set("days", String(params.days));
  if (params?.window) qs.set("window", String(params.window).trim());
  const clientId = params?.client_id ?? params?.clientId;
  if (clientId != null && String(clientId).trim() !== "") qs.set("client_id", String(clientId).trim());
  if (params?.service) qs.set("service", String(params.service).trim().toLowerCase());
  const suffix = qs.toString() ? `?${qs.toString()}` : "";

  try {
    const data = await apiRequest(`/pool/intents/stats${suffix}`, { method: "GET", signal: options.signal });
    if (options?.signal?.aborted) throw new DOMException("Request aborted", "AbortError");
    return normalizePoolIntentStats(data);
  } catch (error) {
    if (options.signal?.aborted || error?.name === "AbortError") throw error;
    if (error?.status === 404 || error?.status === 501 || error?.code === "NOT_FOUND" || error?.code === "NOT_IMPLEMENTED") {
      return normalizePoolIntentStats({ available: false, unready: true });
    }
    throw error;
  }
}
