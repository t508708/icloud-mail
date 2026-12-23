import { apiRequest } from "../client.js";
import { firstDefined, integerAtLeast } from "../helpers.js";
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
  if (!Number.isFinite(num) || num <= 0) {
    return 0;
  }
  return Math.round(num);
}

export function formatIntentFulfillMs(ms, fulfilledCount = 1) {
  const safeMs = nonNegativeMs(ms);
  if (safeMs <= 0 && Number(fulfilledCount) <= 0) {
    return "—";
  }
  if (safeMs <= 0) {
    return "0 ms";
  }
  if (safeMs < 1000) {
    return `${safeMs} ms`;
  }
  return `${(safeMs / 1000).toFixed(1)} s`;
}

export function normalizeIntentHitRate(rawRate, fulfilledCount, totalRequests, explicitPct) {
  const safeTotal = integerAtLeast(totalRequests, 0, 0);
  const safeFulfilled = integerAtLeast(fulfilledCount, 0, 0);
  const hasCounts =
    totalRequests !== undefined &&
    totalRequests !== null &&
    fulfilledCount !== undefined &&
    fulfilledCount !== null &&
    safeTotal > 0;
  const computedPct = hasCounts ? Math.min(100, Math.max(0, (safeFulfilled / safeTotal) * 100)) : null;

  if (explicitPct !== undefined && explicitPct !== null && explicitPct !== "") {
    const pctNum = Number(explicitPct);
    if (Number.isFinite(pctNum)) {
      const clamped = Math.min(100, Math.max(0, pctNum));
      return Math.round(clamped * 10) / 10;
    }
  }

  if (rawRate !== undefined && rawRate !== null && rawRate !== "") {
    const num = Number(rawRate);
    if (Number.isFinite(num)) {
      if (num <= 0) return 0;
      let pct;
      if (num > 1) {
        pct = Math.min(100, num);
      } else if (computedPct !== null) {
        const asFractionDiff = Math.abs(num * 100 - computedPct);
        const asPercentDiff = Math.abs(num - computedPct);
        pct = asFractionDiff <= asPercentDiff ? num * 100 : num;
      } else {
        pct = num * 100;
      }
      return Math.round(Math.min(100, Math.max(0, pct)) * 10) / 10;
    }
  }

  if (computedPct !== null) {
    return Math.round(computedPct * 10) / 10;
  }
  return 0;
}

function normalizeIntentServiceSource(raw) {
  const val = String(raw ?? "").trim().toLowerCase();
  if (val === "intent" || val === "standard_pool" || val === "hybrid") return val;
  return "";
}

function mergeIntentServiceSource(a, b) {
  if (!a) return b || "";
  if (!b || a === b) return a;
  if (a === "hybrid" || b === "hybrid") return "hybrid";
  return "hybrid";
}

function nonNegativeInt(raw) {
  return integerAtLeast(raw, 0, 0);
}

export function normalizePoolIntentServiceStat(raw = {}, fallbackService = "") {
  const src = raw && typeof raw === "object" && !Array.isArray(raw) ? raw : {};
  const rawService = firstDefined(src, "service", "Service", "name", "key") ?? fallbackService;
  const lowered = String(rawService || "custom").trim().toLowerCase() || "custom";
  const service = INTENT_SERVICE_ALIASES[lowered] || lowered;

  const fulfilledRaw = firstDefined(src, "fulfilled_count", "fulfilledCount", "fulfilled", "hit_count", "hitCount", "hits", "succeeded");
  const waitingCount = integerAtLeast(firstDefined(src, "waiting_count", "waitingCount", "waiting"), 0, 0);
  const expiredCount = integerAtLeast(firstDefined(src, "expired_count", "expiredCount", "expired"), 0, 0);
  const cancelledCount = integerAtLeast(firstDefined(src, "cancelled_count", "cancelledCount", "cancelled", "canceled_count"), 0, 0);
  const fulfilledCount = integerAtLeast(fulfilledRaw, 0, 0);

  const explicitTotalRaw = firstDefined(src, "total_requests", "totalRequests", "total_intents", "totalIntents", "requests", "count", "total");
  const summedTotal = fulfilledCount + waitingCount + expiredCount + cancelledCount;
  const totalRequests =
    explicitTotalRaw !== undefined && explicitTotalRaw !== null
      ? integerAtLeast(explicitTotalRaw, 0, summedTotal)
      : summedTotal;

  const explicitPct = firstDefined(src, "hit_rate_pct", "hitRatePct", "fulfill_rate_pct", "fulfillRatePct");
  const rawRate = firstDefined(src, "hit_rate", "hitRate", "fulfill_rate", "fulfillRate", "fulfilled_rate");
  const hitRate = normalizeIntentHitRate(rawRate, fulfilledRaw !== undefined ? fulfilledCount : undefined, totalRequests, explicitPct);
  const avgFulfillMs = nonNegativeMs(
    firstDefined(src, "avg_fulfill_ms", "avgFulfillMs", "average_fulfill_ms", "avg_latency_ms", "avgLatencyMs", "mean_fulfill_ms"),
  );
  const source = normalizeIntentServiceSource(firstDefined(src, "source", "Source"));
  const standardClaims = nonNegativeInt(firstDefined(src, "standard_claims", "standardClaims"));
  const standardClaims30d = nonNegativeInt(firstDefined(src, "standard_claims_30d", "standardClaims30d"));
  const messages24h = nonNegativeInt(firstDefined(src, "messages_24h", "messages24h"));
  const otp24h = nonNegativeInt(firstDefined(src, "otp_24h", "otp24h"));
  const otpAllTime = nonNegativeInt(firstDefined(src, "otp_all_time", "otpAllTime"));

  return {
    service,
    label: String(firstDefined(src, "label", "Label") || "").trim() || resolveIntentServiceLabel(service),
    source,
    total_requests: totalRequests,
    totalRequests,
    fulfilled_count: fulfilledCount,
    fulfilledCount,
    waiting_count: waitingCount,
    waitingCount,
    expired_count: expiredCount,
    expiredCount,
    cancelled_count: cancelledCount,
    cancelledCount,
    hit_rate: hitRate,
    hitRate,
    hitRateText: `${hitRate.toFixed(1)}%`,
    avg_fulfill_ms: avgFulfillMs,
    avgFulfillMs,
    avgFulfillText: formatIntentFulfillMs(avgFulfillMs, fulfilledCount),
    standard_claims: standardClaims,
    standardClaims,
    standard_claims_30d: standardClaims30d,
    standardClaims30d,
    messages_24h: messages24h,
    messages24h,
    otp_24h: otp24h,
    otp24h,
    otp_all_time: otpAllTime,
    otpAllTime,
  };
}

function extractRawServiceEntries(root) {
  const listCandidate = firstDefined(root, "services", "by_service", "byService", "items", "breakdown");
  if (Array.isArray(listCandidate)) {
    return listCandidate.map((entry) => normalizePoolIntentServiceStat(entry));
  }
  if (listCandidate && typeof listCandidate === "object") {
    return Object.entries(listCandidate).map(([serviceKey, value]) => {
      if (typeof value === "number") {
        return normalizePoolIntentServiceStat({ service: serviceKey, total_requests: value }, serviceKey);
      }
      return normalizePoolIntentServiceStat(value, serviceKey);
    });
  }
  return [];
}

function extractObservedServiceEntries(root) {
  const listCandidate = firstDefined(root, "observed_services", "observedServices");
  if (!Array.isArray(listCandidate)) return [];
  return listCandidate.map((entry) => normalizePoolIntentServiceStat(entry));
}

function mergeDuplicateServices(entries) {
  const byKey = new Map();
  for (const item of entries) {
    const existing = byKey.get(item.service);
    if (!existing) {
      byKey.set(item.service, { ...item });
      continue;
    }
    const prevWeight = existing.fulfilledCount || existing.totalRequests;
    const nextWeight = item.fulfilledCount || item.totalRequests;
    const totalRequests = existing.totalRequests + item.totalRequests;
    const fulfilledCount = existing.fulfilledCount + item.fulfilledCount;
    const waitingCount = existing.waitingCount + item.waitingCount;
    const expiredCount = existing.expiredCount + item.expiredCount;
    const cancelledCount = existing.cancelledCount + item.cancelledCount;
    const combinedWeight = prevWeight + nextWeight;
    const avgFulfillMs =
      combinedWeight > 0
        ? Math.round((existing.avgFulfillMs * prevWeight + item.avgFulfillMs * nextWeight) / combinedWeight)
        : Math.max(existing.avgFulfillMs, item.avgFulfillMs);
    const hitRate = normalizeIntentHitRate(undefined, fulfilledCount, totalRequests, undefined);
    const standardClaims = existing.standardClaims + item.standardClaims;
    const standardClaims30d = existing.standardClaims30d + item.standardClaims30d;
    const messages24h = existing.messages24h + item.messages24h;
    const otp24h = existing.otp24h + item.otp24h;
    const otpAllTime = existing.otpAllTime + item.otpAllTime;
    byKey.set(item.service, {
      ...existing,
      source: mergeIntentServiceSource(existing.source, item.source),
      total_requests: totalRequests,
      totalRequests,
      fulfilled_count: fulfilledCount,
      fulfilledCount,
      waiting_count: waitingCount,
      waitingCount,
      expired_count: expiredCount,
      expiredCount,
      cancelled_count: cancelledCount,
      cancelledCount,
      hit_rate: hitRate,
      hitRate,
      hitRateText: `${hitRate.toFixed(1)}%`,
      avg_fulfill_ms: avgFulfillMs,
      avgFulfillMs,
      avgFulfillText: formatIntentFulfillMs(avgFulfillMs, fulfilledCount),
      standard_claims: standardClaims,
      standardClaims,
      standard_claims_30d: standardClaims30d,
      standardClaims30d,
      messages_24h: messages24h,
      messages24h,
      otp_24h: otp24h,
      otp24h,
      otp_all_time: otpAllTime,
      otpAllTime,
    });
  }
  return [...byKey.values()];
}

function normalizeIntentSummary(rawSummary) {
  const src = rawSummary && typeof rawSummary === "object" && !Array.isArray(rawSummary) ? rawSummary : null;
  if (!src) {
    return {
      hasSummary: false,
      window: "",
      updatedAt: null,
      intentTotal: 0,
      intentFulfilled: 0,
      intentWaiting: 0,
      intentExpired: 0,
      intentCancelled: 0,
      intentHitRate: 0,
      intentAvgFulfillMs: 0,
      poolAvailable: 0,
      poolEnrolled: 0,
      claims24h: 0,
      claims7d: 0,
      claims30d: 0,
      claimsAllTime: 0,
      messages24h: 0,
      messages7d: 0,
      messagesAllTime: 0,
      otp24h: 0,
      otp7d: 0,
      otpAllTime: 0,
      standardProjectsEnabled: 0,
    };
  }
  const intentTotal = nonNegativeInt(firstDefined(src, "intent_total", "intentTotal"));
  const intentFulfilled = nonNegativeInt(firstDefined(src, "intent_fulfilled", "intentFulfilled"));
  const intentWaiting = nonNegativeInt(firstDefined(src, "intent_waiting", "intentWaiting"));
  const intentExpired = nonNegativeInt(firstDefined(src, "intent_expired", "intentExpired"));
  const intentCancelled = nonNegativeInt(firstDefined(src, "intent_cancelled", "intentCancelled"));
  const intentHitRate = normalizeIntentHitRate(
    firstDefined(src, "intent_hit_rate", "intentHitRate"),
    intentFulfilled,
    intentTotal,
    undefined,
  );
  return {
    hasSummary: true,
    window: String(firstDefined(src, "window", "period") || "").trim(),
    updatedAt: firstDefined(src, "updated_at", "updatedAt") || null,
    intentTotal,
    intentFulfilled,
    intentWaiting,
    intentExpired,
    intentCancelled,
    intentHitRate,
    intentAvgFulfillMs: nonNegativeMs(firstDefined(src, "intent_avg_fulfill_ms", "intentAvgFulfillMs")),
    poolAvailable: nonNegativeInt(firstDefined(src, "pool_available", "poolAvailable")),
    poolEnrolled: nonNegativeInt(firstDefined(src, "pool_enrolled", "poolEnrolled")),
    claims24h: nonNegativeInt(firstDefined(src, "claims_24h", "claims24h")),
    claims7d: nonNegativeInt(firstDefined(src, "claims_7d", "claims7d")),
    claims30d: nonNegativeInt(firstDefined(src, "claims_30d", "claims30d")),
    claimsAllTime: nonNegativeInt(firstDefined(src, "claims_all_time", "claimsAllTime")),
    messages24h: nonNegativeInt(firstDefined(src, "messages_24h", "messages24h")),
    messages7d: nonNegativeInt(firstDefined(src, "messages_7d", "messages7d")),
    messagesAllTime: nonNegativeInt(firstDefined(src, "messages_all_time", "messagesAllTime")),
    otp24h: nonNegativeInt(firstDefined(src, "otp_24h", "otp24h")),
    otp7d: nonNegativeInt(firstDefined(src, "otp_7d", "otp7d")),
    otpAllTime: nonNegativeInt(firstDefined(src, "otp_all_time", "otpAllTime")),
    standardProjectsEnabled: nonNegativeInt(
      firstDefined(src, "standard_projects_enabled", "standardProjectsEnabled"),
    ),
  };
}

export function normalizePoolIntentStats(raw) {
  const unwrapped =
    raw && typeof raw === "object" && !Array.isArray(raw)
      ? raw.data && typeof raw.data === "object" && !Array.isArray(raw.data)
        ? raw.data
        : raw
      : {};

  const services = mergeDuplicateServices(extractRawServiceEntries(unwrapped));
  const observedServices = mergeDuplicateServices(extractObservedServiceEntries(unwrapped));
  const summary = normalizeIntentSummary(firstDefined(unwrapped, "summary", "Summary"));

  const sumRequests = services.reduce((acc, s) => acc + s.totalRequests, 0);
  const sumFulfilled = services.reduce((acc, s) => acc + s.fulfilledCount, 0);
  const sumWaiting = services.reduce((acc, s) => acc + s.waitingCount, 0);
  const sumExpired = services.reduce((acc, s) => acc + s.expiredCount, 0);
  const sumCancelled = services.reduce((acc, s) => acc + s.cancelledCount, 0);

  const explicitTotalRaw = firstDefined(
    unwrapped,
    "total_requests",
    "totalRequests",
    "total_intents",
    "totalIntents",
    "requests",
    "total",
  );
  const explicitFulfilledRaw = firstDefined(
    unwrapped,
    "fulfilled_count",
    "fulfilledCount",
    "fulfilled",
    "hit_count",
    "hitCount",
    "hits",
  );

  const fulfilledCount =
    explicitFulfilledRaw !== undefined && explicitFulfilledRaw !== null
      ? integerAtLeast(explicitFulfilledRaw, 0, sumFulfilled)
      : summary.hasSummary
        ? Math.max(sumFulfilled, summary.intentFulfilled)
        : sumFulfilled;
  const waitingCount = integerAtLeast(
    firstDefined(unwrapped, "waiting_count", "waitingCount", "waiting"),
    0,
    summary.hasSummary ? Math.max(sumWaiting, summary.intentWaiting) : sumWaiting,
  );
  const expiredCount = integerAtLeast(
    firstDefined(unwrapped, "expired_count", "expiredCount", "expired"),
    0,
    summary.hasSummary ? Math.max(sumExpired, summary.intentExpired) : sumExpired,
  );
  const cancelledCount = integerAtLeast(
    firstDefined(unwrapped, "cancelled_count", "cancelledCount", "cancelled"),
    0,
    summary.hasSummary ? Math.max(sumCancelled, summary.intentCancelled) : sumCancelled,
  );
  const statusSum = fulfilledCount + waitingCount + expiredCount + cancelledCount;
  const fallbackTotal = Math.max(sumRequests, statusSum, summary.hasSummary ? summary.intentTotal : 0);
  const totalRequests =
    explicitTotalRaw !== undefined && explicitTotalRaw !== null
      ? integerAtLeast(explicitTotalRaw, 0, fallbackTotal)
      : fallbackTotal;

  const explicitPct = firstDefined(
    unwrapped,
    "hit_rate_pct",
    "hitRatePct",
    "fulfill_rate_pct",
    "fulfillRatePct",
  );
  const rawRate = firstDefined(
    unwrapped,
    "hit_rate",
    "hitRate",
    "fulfill_rate",
    "fulfillRate",
    "fulfilled_rate",
  );
  const hasFulfilledSource =
    explicitFulfilledRaw !== undefined || services.length > 0 || summary.hasSummary;
  const hitRate = normalizeIntentHitRate(
    rawRate ?? (summary.hasSummary ? summary.intentHitRate : undefined),
    hasFulfilledSource ? fulfilledCount : undefined,
    totalRequests,
    explicitPct,
  );

  const explicitAvgMs = firstDefined(
    unwrapped,
    "avg_fulfill_ms",
    "avgFulfillMs",
    "average_fulfill_ms",
    "avg_latency_ms",
    "avgLatencyMs",
    "mean_fulfill_ms",
  );
  let avgFulfillMs = 0;
  if (explicitAvgMs !== undefined && explicitAvgMs !== null && explicitAvgMs !== "") {
    avgFulfillMs = nonNegativeMs(explicitAvgMs);
  } else if (summary.hasSummary && summary.intentAvgFulfillMs > 0) {
    avgFulfillMs = summary.intentAvgFulfillMs;
  } else if (services.length > 0) {
    const weightedDenominator = services.reduce(
      (acc, s) => acc + (s.avgFulfillMs > 0 ? s.fulfilledCount || s.totalRequests : 0),
      0,
    );
    if (weightedDenominator > 0) {
      const weightedSum = services.reduce(
        (acc, s) => acc + s.avgFulfillMs * (s.avgFulfillMs > 0 ? s.fulfilledCount || s.totalRequests : 0),
        0,
      );
      avgFulfillMs = Math.round(weightedSum / weightedDenominator);
    }
  }

  return {
    available: unwrapped.available !== false,
    unready: Boolean(unwrapped.unready),
    window: String(firstDefined(unwrapped, "window", "period") || summary.window || "").trim() || "all_time",
    updatedAt: firstDefined(unwrapped, "updated_at", "updatedAt", "checked_at", "checkedAt") || summary.updatedAt || null,
    total_requests: totalRequests,
    totalRequests,
    fulfilled_count: fulfilledCount,
    fulfilledCount,
    waiting_count: waitingCount,
    waitingCount,
    expired_count: expiredCount,
    expiredCount,
    cancelled_count: cancelledCount,
    cancelledCount,
    hit_rate: hitRate,
    hitRate,
    hitRateText: `${hitRate.toFixed(1)}%`,
    avg_fulfill_ms: avgFulfillMs,
    avgFulfillMs,
    avgFulfillText: formatIntentFulfillMs(avgFulfillMs, fulfilledCount),
    summary,
    services,
    observed_services: observedServices,
    observedServices,
  };
}

export function buildIntentServiceScoreboard(statsOrServices, coreKeys = CORE_INTENT_SERVICE_KEYS) {
  const mapByService = new Map();

  if (Array.isArray(statsOrServices)) {
    for (const entry of statsOrServices) {
      const item = normalizePoolIntentServiceStat(entry);
      mapByService.set(item.service, item);
    }
  } else {
    const baseServices = Array.isArray(statsOrServices?.services)
      ? statsOrServices.services
      : [];
    for (const entry of baseServices) {
      const item = normalizePoolIntentServiceStat(entry);
      mapByService.set(item.service, item);
    }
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
        const useObsRequests = obs.totalRequests > 0 || prev.totalRequests === 0;
        const totalRequests = useObsRequests ? obs.totalRequests : prev.totalRequests;
        const fulfilledCount = useObsRequests ? obs.fulfilledCount : prev.fulfilledCount;
        const waitingCount = useObsRequests ? obs.waitingCount : prev.waitingCount;
        const expiredCount = useObsRequests ? obs.expiredCount : prev.expiredCount;
        const cancelledCount = useObsRequests ? obs.cancelledCount : prev.cancelledCount;
        const hitRate = useObsRequests ? obs.hitRate : prev.hitRate;
        const avgFulfillMs = useObsRequests ? obs.avgFulfillMs : prev.avgFulfillMs;
        mapByService.set(obs.service, {
          ...prev,
          ...obs,
          source: obs.source || prev.source,
          total_requests: totalRequests,
          totalRequests,
          fulfilled_count: fulfilledCount,
          fulfilledCount,
          waiting_count: waitingCount,
          waitingCount,
          expired_count: expiredCount,
          expiredCount,
          cancelled_count: cancelledCount,
          cancelledCount,
          hit_rate: hitRate,
          hitRate,
          hitRateText: `${hitRate.toFixed(1)}%`,
          avg_fulfill_ms: avgFulfillMs,
          avgFulfillMs,
          avgFulfillText: formatIntentFulfillMs(avgFulfillMs, fulfilledCount),
        });
      }
    }
  }

  const result = [];
  const seen = new Set();

  for (const key of coreKeys) {
    const normalizedKey = String(key || "").trim().toLowerCase();
    if (!normalizedKey || seen.has(normalizedKey)) continue;
    seen.add(normalizedKey);
    result.push(mapByService.get(normalizedKey) || normalizePoolIntentServiceStat({ service: normalizedKey }));
  }

  const extras = [...mapByService.values()]
    .filter((item) => !seen.has(item.service))
    .sort(
      (a, b) =>
        b.totalRequests - a.totalRequests ||
        b.standardClaims - a.standardClaims ||
        b.otpAllTime - a.otpAllTime ||
        b.messages24h - a.messages24h ||
        a.service.localeCompare(b.service),
    );
  for (const extra of extras) {
    seen.add(extra.service);
    result.push(extra);
  }

  return result;
}

export async function getPoolIntentStats(params = {}, options = {}) {
  if (options?.signal?.aborted) {
    throw new DOMException("Request aborted", "AbortError");
  }
  const qs = new URLSearchParams();
  if (params?.days != null && params.days !== "") qs.set("days", String(params.days));
  if (params?.window) qs.set("window", String(params.window).trim());
  const clientId = params?.client_id ?? params?.clientId;
  if (clientId != null && String(clientId).trim() !== "") {
    qs.set("client_id", String(clientId).trim());
  }
  if (params?.service) qs.set("service", String(params.service).trim().toLowerCase());
  const suffix = qs.toString() ? `?${qs.toString()}` : "";

  try {
    const data = await apiRequest(`/pool/intents/stats${suffix}`, {
      method: "GET",
      signal: options.signal,
    });
    if (options?.signal?.aborted) {
      throw new DOMException("Request aborted", "AbortError");
    }
    return normalizePoolIntentStats(data);
  } catch (error) {
    if (options.signal?.aborted || error?.name === "AbortError") {
      throw error;
    }
    if (
      error?.status === 404 ||
      error?.status === 501 ||
      error?.code === "NOT_FOUND" ||
      error?.code === "NOT_IMPLEMENTED"
    ) {
      return normalizePoolIntentStats({ available: false, unready: true });
    }
    throw error;
  }
}
