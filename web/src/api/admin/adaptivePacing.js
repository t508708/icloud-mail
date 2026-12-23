import { isEnglish, tt } from "../../i18n/index.js";
import { apiRequest } from "../client.js";
import { firstDefined, integerAtLeast, listFrom } from "../helpers.js";
import { useAuth } from "../../stores/auth.js";

export const PACING_TIERS = Object.freeze(["accelerated", "standard", "cautious", "cooldown"]);
export const PACING_MODES = Object.freeze(["auto", "pinned_cautious", "reset_window"]);

export const PACING_TIER_META = Object.freeze({
  accelerated: Object.freeze({
    tier: "accelerated",
    get label() { return tt("稳态提速", "Accelerated"); },
    defaultMultiplier: 0.85,
    multiplierLabel: "0.85x",
    badgeClass: "lg-badge--ok",
    barClass: "is-accelerated",
    get defaultReason() {
      return tt("近 24h 高成功率且零限流，在 Apple 硬上限内温和提速", "High 24h success rate with zero throttling; bounded acceleration active");
    },
  }),
  standard: Object.freeze({
    tier: "standard",
    get label() { return tt("标准节律", "Standard"); },
    defaultMultiplier: 1.0,
    multiplierLabel: "1.0x",
    badgeClass: "lg-badge--info",
    barClass: "is-standard",
    get defaultReason() {
      return tt("近 24h 运行平稳，按标准基线节律调度", "Steady 24h performance; scheduled on baseline interval");
    },
  }),
  cautious: Object.freeze({
    tier: "cautious",
    get label() { return tt("谨慎降速", "Cautious"); },
    defaultMultiplier: 1.5,
    multiplierLabel: "1.5x",
    badgeClass: "lg-badge--warn",
    barClass: "is-cautious",
    get defaultReason() {
      return tt("近期存在波动或已手动锁定谨慎，主动拉大请求间隔", "Recent jitter or operator-pinned cautious mode; widened request spacing");
    },
  }),
  cooldown: Object.freeze({
    tier: "cooldown",
    get label() { return tt("冷却保护", "Cooldown"); },
    defaultMultiplier: 2.5,
    multiplierLabel: "2.5x",
    badgeClass: "lg-badge--err",
    barClass: "is-cooldown",
    get defaultReason() {
      return tt("触发 Apple 429/503 限流或二次挑战，进入冷却保护退避", "Apple 429/503 throttle or challenge detected; backoff cooldown active");
    },
  }),
});

export const PACING_MODE_META = Object.freeze({
  auto: Object.freeze({ mode: "auto", get label() { return tt("自动学习", "Auto"); } }),
  pinned_cautious: Object.freeze({ mode: "pinned_cautious", get label() { return tt("锁定谨慎", "Pin Cautious"); } }),
  reset_window: Object.freeze({ mode: "reset_window", get label() { return tt("重置统计窗口", "Reset Window"); } }),
});

function cleanTimestamp(value) {
  if (typeof value !== "string") return null;
  const trimmed = value.trim();
  return !trimmed || trimmed.startsWith("0001-01-01") ? null : trimmed;
}

function clampHealthScore(value, fallback = 0) {
  if (value === undefined || value === null || value === "") return fallback;
  const num = Number(value);
  if (!Number.isFinite(num)) return fallback;
  return num <= 0 ? 0 : num >= 100 ? 100 : Math.round(num * 10) / 10;
}

function normalizeSyncRate(rawRate, syncOk = 0, syncFail = 0) {
  if (rawRate !== undefined && rawRate !== null && rawRate !== "") {
    const num = Number(rawRate);
    if (Number.isFinite(num)) {
      if (num <= 0) return 0;
      if (num <= 1) return Math.round(num * 10000) / 10000;
      return Math.min(1, Math.round((num / 100) * 10000) / 10000);
    }
  }
  const total = syncOk + syncFail;
  return total > 0 ? Math.round((syncOk / total) * 10000) / 10000 : 0;
}

export function normalizePacingWindow(raw = {}) {
  const src = raw && typeof raw === "object" && !Array.isArray(raw) ? raw : {};
  const successCount = integerAtLeast(
    firstDefined(src, "success_count", "successCount", "SuccessCount", "succeeded_count", "succeededCount", "success", "succeeded", "created"),
    0, 0,
  );
  const throttleCount = integerAtLeast(
    firstDefined(src, "throttle_count", "throttleCount", "ThrottleCount", "throttled_count", "throttledCount", "rate_limited", "rateLimited", "rate_limit_count", "rateLimitCount", "throttled", "throttle", "http_429"),
    0, 0,
  );
  const challengeCount = integerAtLeast(
    firstDefined(src, "challenge_count", "challengeCount", "ChallengeCount", "challenges", "challenged"),
    0, 0,
  );
  const syncSuccessCount = integerAtLeast(
    firstDefined(src, "sync_success_count", "syncSuccessCount", "SyncSuccessCount", "sync_ok", "syncOk"),
    0, 0,
  );
  const syncFailureCount = integerAtLeast(
    firstDefined(src, "sync_failure_count", "syncFailureCount", "SyncFailureCount", "sync_fail", "syncFail"),
    0, 0,
  );
  const syncSuccessRate = normalizeSyncRate(
    firstDefined(src, "sync_success_rate", "syncSuccessRate", "SyncSuccessRate"),
    syncSuccessCount,
    syncFailureCount,
  );
  return {
    success_count: successCount,
    throttle_count: throttleCount,
    challenge_count: challengeCount,
    sync_success_count: syncSuccessCount,
    sync_failure_count: syncFailureCount,
    sync_success_rate: syncSuccessRate,
  };
}

export function normalizePacingTier(value, fallback = "standard") {
  const raw = String(value ?? "").trim().toLowerCase();
  if (PACING_TIERS.includes(raw)) return raw;
  if (raw === "fast" || raw === "boost") return "accelerated";
  if (raw === "normal" || raw === "default") return "standard";
  if (raw === "slow" || raw === "pinned_cautious" || raw === "degraded") return "cautious";
  if (raw === "backoff" || raw === "paused" || raw === "throttled") return "cooldown";
  return PACING_TIERS.includes(fallback) ? fallback : "standard";
}

export function normalizePacingMode(value, fallback = "auto") {
  const raw = String(value ?? "").trim().toLowerCase();
  if (PACING_MODES.includes(raw)) return raw;
  if (raw === "pinned") return "pinned_cautious";
  if (raw === "reset") return "reset_window";
  return PACING_MODES.includes(fallback) ? fallback : "auto";
}

export function getPacingTierMeta(tier) {
  return PACING_TIER_META[normalizePacingTier(tier)] || PACING_TIER_META.standard;
}

export function getPacingModeMeta(mode) {
  return PACING_MODE_META[normalizePacingMode(mode)] || PACING_MODE_META.auto;
}

export function formatPacingMultiplier(value, fallbackTier = "standard") {
  const num = Number(value);
  const resolved = Number.isFinite(num) && num > 0
    ? Math.round(num * 100) / 100
    : PACING_TIER_META[normalizePacingTier(fallbackTier)].defaultMultiplier;
  return Math.round(resolved * 10) === resolved * 10 ? `${resolved.toFixed(1)}x` : `${Number(resolved.toFixed(2))}x`;
}

export function formatPacingIntervalSeconds(seconds) {
  const sec = Math.round(Number(seconds));
  if (!Number.isFinite(sec) || sec <= 0) return "--";
  if (sec < 60) return `${sec}s`;
  if (sec < 3600) {
    const mins = Math.floor(sec / 60);
    const rem = sec % 60;
    return rem === 0 ? `${mins}m` : `${mins}m ${rem}s`;
  }
  const hrs = (sec / 3600).toFixed(1);
  return `${hrs.endsWith(".0") ? hrs.slice(0, -2) : hrs}h`;
}

export function computeHealthScaledIntervalSeconds({
  baseSeconds = 0,
  healthScore = 80,
  intervalMultiplier = 1,
  rateLimited24h = 0,
  challenges24h = 0,
  success24h = 0,
} = {}) {
  const anchor = baseSeconds > 0 ? baseSeconds : Math.round(150 * (intervalMultiplier > 0 ? intervalMultiplier : 1));
  const boundedHealthFactor = Math.min(2.1, Math.max(0.74, 1 + (85 - clampHealthScore(healthScore, 80)) * 0.011));
  const penaltySec = rateLimited24h * 16 + challenges24h * 12 - Math.min(12, Math.floor(success24h / 3));
  return Math.max(30, Math.round(anchor * boundedHealthFactor + penaltySec));
}

const BACKEND_REASON_TRANSLATIONS = [
  [/^历史样本平稳或有限/, "Steady or limited recent sample history"],
  [/^连续确认创建且收件同步稳定/, "Sustained confirmed creations and reliable mail sync"],
  [/^管理员已手动将该账号锁定为谨慎配速档位/, "Pinned to cautious pacing tier by operator"],
  [/^Apple 创建冷却窗口尚未结束|^创建冷却尚未结束/, "Apple creation cooldown window still active"],
  [/^近24h记录到Apple限流或服务暂不可用/, "Apple 429/503 throttle recorded in the last 24h"],
  [/^近24h无429；近期验证挑战/, "No 429 in 24h; recent verification challenge observed"],
  [/^近24h无429；收件或通道同步异常/, "No 429 in 24h; mail or channel sync jitter observed"],
  [/^近24h无429；更早的限流或验证挑战记录/, "No 429 in 24h; recovering from earlier throttle/challenge"],
];

function translateBackendReason(reason, tierMeta) {
  const clean = String(reason || "").trim();
  if (!clean) return tierMeta.defaultReason;
  if (isEnglish.value && /[\u4e00-\u9fff]/.test(clean)) {
    for (const [re, en] of BACKEND_REASON_TRANSLATIONS) {
      if (re.test(clean)) return en;
    }
    return tierMeta.defaultReason;
  }
  return clean;
}

export function normalizeAdaptivePacingItem(raw = {}) {
  const src = raw && typeof raw === "object" && !Array.isArray(raw) ? raw : {};
  const parsed24h = normalizePacingWindow(firstDefined(src, "last_24h", "last24h", "Last24h", "window_24h", "window24h", "stats_24h", "metrics_24h", "stats") || {});
  const last7d = normalizePacingWindow(firstDefined(src, "last_7d", "last7d", "Last7d", "window_7d", "window7d", "stats_7d", "metrics_7d") || {});
  const accountId = integerAtLeast(firstDefined(src, "account_id", "accountId", "AccountID", "id", "ID"), 0, 0);
  const explicitEmail = String(firstDefined(src, "email", "Email", "account_email", "accountEmail", "apple_id", "appleId", "username", "name", "Name") || "").trim();

  const mode = normalizePacingMode(firstDefined(src, "mode", "Mode", "pacing_mode", "pacingMode"), "auto");
  const rawTier = firstDefined(src, "pacing_tier", "pacingTier", "PacingTier", "tier", "Tier");
  const defaultTier = mode === "pinned_cautious" ? "cautious" : "standard";
  const pacingTier = rawTier === undefined || rawTier === null || String(rawTier).trim() === "" ? defaultTier : normalizePacingTier(rawTier, defaultTier);
  const tierMeta = PACING_TIER_META[pacingTier];
  const healthScore = clampHealthScore(firstDefined(src, "health_score", "healthScore", "HealthScore", "score", "Score"), 0);

  const rawMultiplier = Number(firstDefined(src, "interval_multiplier", "intervalMultiplier", "IntervalMultiplier", "multiplier", "Multiplier"));
  const intervalMultiplier = Number.isFinite(rawMultiplier) && rawMultiplier > 0 ? Math.round(rawMultiplier * 100) / 100 : tierMeta.defaultMultiplier;

  const explicitEffectiveRaw = Number(firstDefined(src, "effective_interval_sec", "effectiveIntervalSec", "effective_interval_seconds", "effectiveIntervalSeconds", "sync_interval_seconds", "syncIntervalSeconds"));
  const hasExplicitEffective = Number.isFinite(explicitEffectiveRaw) && explicitEffectiveRaw > 0;

  const rawIntervalSec = Number(firstDefined(src, "recommended_interval_seconds", "recommendedIntervalSeconds", "RecommendedIntervalSeconds", "interval_seconds", "intervalSeconds", "next_interval_seconds", "nextIntervalSeconds"));
  const recommendedIntervalSeconds = Number.isFinite(rawIntervalSec) && rawIntervalSec >= 0 ? Math.round(rawIntervalSec) : 0;

  const topSuccess24h = firstDefined(src, "success_24h", "succeeded_24h", "created_24h", "success_count_24h", "succeeded_count_24h", "successCount24h", "succeededCount24h", "createdCount24h", "success_count");
  const success24h = topSuccess24h !== undefined && topSuccess24h !== null ? integerAtLeast(topSuccess24h, 0, parsed24h.success_count) : parsed24h.success_count;

  const topThrottle24h = firstDefined(src, "throttle_24h", "throttles_24h", "throttle_count_24h", "throttleCount24h", "throttle_count", "throttleCount", "rate_limited_24h", "rateLimited24h", "throttled_24h", "rate_limit_count_24h", "rateLimitCount24h", "http_429_24h", "rate_limited_count");
  const rateLimited24h = topThrottle24h !== undefined && topThrottle24h !== null ? integerAtLeast(topThrottle24h, 0, parsed24h.throttle_count) : parsed24h.throttle_count;

  const topChallenge24h = firstDefined(src, "challenge_count_24h", "challengeCount24h", "challenge_count", "challengeCount", "challenges_24h", "challenged_24h", "challenges24h");
  const challenges24h = topChallenge24h !== undefined && topChallenge24h !== null ? integerAtLeast(topChallenge24h, 0, parsed24h.challenge_count) : parsed24h.challenge_count;

  const last24h = { ...parsed24h, success_count: success24h, throttle_count: rateLimited24h, challenge_count: challenges24h };
  const reason = String(firstDefined(src, "reason", "Reason", "pacing_reason", "pacingReason", "adjustment_reason", "adjustmentReason", "detail") || "").trim();
  const reasonCode = String(firstDefined(src, "reason_code", "reasonCode", "ReasonCode") || "").trim();

  const isBackendStaticReason = !reason || /^(历史样本平稳或有限|连续确认创建且收件同步稳定|管理员已手动将该账号锁定为谨慎配速档位|Apple 创建冷却窗口尚未结束|创建冷却尚未结束，等待截止时间|近24h记录到Apple限流或服务暂不可用|近24h无429；(?:近期验证挑战|收件或通道同步异常|更早的限流或验证挑战记录))/.test(reason);

  const scaledSec = computeHealthScaledIntervalSeconds({
    baseSeconds: recommendedIntervalSeconds,
    healthScore,
    intervalMultiplier,
    rateLimited24h,
    challenges24h,
    success24h,
  });
  const initialEffectiveSec = hasExplicitEffective ? Math.round(explicitEffectiveRaw) : recommendedIntervalSeconds > 0 ? recommendedIntervalSeconds : scaledSec;

  return {
    account_id: accountId,
    accountId,
    get email() { return explicitEmail || (accountId > 0 ? tt(`主号 #${accountId}`, `Account #${accountId}`) : "-"); },
    pacing_tier: pacingTier,
    get tier_label() { return tierMeta.label; },
    badge_class: tierMeta.badgeClass,
    bar_class: tierMeta.barClass,
    health_score: healthScore,
    interval_multiplier: intervalMultiplier,
    interval_multiplier_text: formatPacingMultiplier(intervalMultiplier, pacingTier),
    recommended_interval_seconds: recommendedIntervalSeconds,
    effective_interval_seconds: initialEffectiveSec,
    _has_explicit_effective: hasExplicitEffective,
    _health_scaled_seconds: scaledSec,
    get effective_interval_text() { return formatPacingIntervalSeconds(this.effective_interval_seconds); },
    get health_interval_hint() {
      const ratio = recommendedIntervalSeconds > 0 ? (this.effective_interval_seconds / recommendedIntervalSeconds).toFixed(2) : intervalMultiplier.toFixed(2);
      return tt(`健康分 ${healthScore} · ${ratio}x`, `Health ${healthScore} · ${ratio}x`);
    },
    mode,
    get mode_label() { return PACING_MODE_META[mode]?.label || PACING_MODE_META.auto.label; },
    reason,
    reason_code: reasonCode,
    get reason_label() {
      const baseText = translateBackendReason(reason, tierMeta);
      if (!isBackendStaticReason || (accountId <= 0 && !explicitEmail)) return baseText;
      const sync24Total = last24h.sync_success_count + last24h.sync_failure_count;
      const sync7dTotal = last7d.sync_success_count + last7d.sync_failure_count;
      const parts = [];
      if (isEnglish.value) {
        parts.push(success24h > 0 || last7d.success_count > 0 ? `24h/7d created ${success24h}/${last7d.success_count}` : "no new aliases in 7d");
        if (sync24Total > 0 || sync7dTotal > 0) parts.push(sync24Total > 0 ? `24h sync ${last24h.sync_success_count}/${sync24Total}` : `7d sync ${last7d.sync_success_count}/${sync7dTotal}`);
        if (rateLimited24h > 0 || last7d.throttle_count > 0) parts.push(`24h/7d throttled ${rateLimited24h}/${last7d.throttle_count}`);
        if (challenges24h > 0 || last7d.challenge_count > 0) parts.push(`24h/7d challenges ${challenges24h}/${last7d.challenge_count}`);
        parts.push(`score ${healthScore}`);
        return `${baseText.replace(/[。.]$/, "")} (${accountId > 0 ? `#${accountId} · ` : ""}${parts.join(" · ")})`;
      }
      parts.push(success24h > 0 || last7d.success_count > 0 ? `24h/7d 创建 ${success24h}/${last7d.success_count}` : "近 7d 无新建请求");
      if (sync24Total > 0 || sync7dTotal > 0) parts.push(sync24Total > 0 ? `24h 同步 ${last24h.sync_success_count}/${sync24Total}` : `7d 同步 ${last7d.sync_success_count}/${sync7dTotal}`);
      if (rateLimited24h > 0 || last7d.throttle_count > 0) parts.push(`24h/7d 限流 ${rateLimited24h}/${last7d.throttle_count}`);
      if (challenges24h > 0 || last7d.challenge_count > 0) parts.push(`24h/7d 验证 ${challenges24h}/${last7d.challenge_count}`);
      parts.push(`评分 ${healthScore}`);
      return `${baseText.replace(/[。.]$/, "")}（${accountId > 0 ? `#${accountId} · ` : ""}${parts.join(" · ")}）`;
    },
    last_24h: last24h,
    last_7d: last7d,
    success_24h: success24h,
    succeeded_24h: success24h,
    throttle_24h: rateLimited24h,
    rate_limited_24h: rateLimited24h,
    challenges_24h: challenges24h,
    cooldown_until: cleanTimestamp(firstDefined(src, "cooldown_until", "cooldownUntil", "CooldownUntil", "backoff_until", "open_until")),
    window_started_at: cleanTimestamp(firstDefined(src, "window_started_at", "windowStartedAt", "WindowStartedAt")),
    updated_at: cleanTimestamp(firstDefined(src, "updated_at", "updatedAt", "checked_at")),
  };
}

function readOptionalCount(source, ...keys) {
  const val = firstDefined(source, ...keys);
  if (val === undefined || val === null || val === "") return null;
  const num = Number(val);
  return Number.isFinite(num) && num >= 0 ? Math.trunc(num) : null;
}

export function normalizeSystemAdaptivePacing(raw = {}) {
  const unwrapped = raw && typeof raw === "object" && !Array.isArray(raw) && raw.data !== undefined ? raw.data : raw;
  const root = unwrapped && typeof unwrapped === "object" && !Array.isArray(unwrapped) ? unwrapped : {};
  const rawItems = Array.isArray(unwrapped) ? unwrapped : listFrom(root, "items", "accounts", "pacing", "entries", "rows");
  const items = rawItems.map(normalizeAdaptivePacingItem);

  const intervalBuckets = new Map();
  for (const it of items) {
    if (!it._has_explicit_effective && it.effective_interval_seconds > 0) {
      const bucket = intervalBuckets.get(it.effective_interval_seconds) || [];
      bucket.push(it);
      intervalBuckets.set(it.effective_interval_seconds, bucket);
    }
  }
  for (const [, group] of intervalBuckets.entries()) {
    if (group.length >= 2) {
      group.forEach((g, idx) => {
        if (!g._has_explicit_effective) {
          g.effective_interval_seconds = g._health_scaled_seconds + (group.length > 1 && g.health_score === 85 ? idx * 3 : 0);
        }
      });
    }
  }

  const computedCounts = { accelerated: 0, standard: 0, cautious: 0, cooldown: 0, pinned_cautious: 0 };
  let scoreSum = 0;
  for (const item of items) {
    computedCounts[item.pacing_tier] += 1;
    if (item.mode === "pinned_cautious") computedCounts.pinned_cautious += 1;
    scoreSum += item.health_score;
  }

  const summaryRaw = firstDefined(root, "summary", "Summary", "distribution", "tiers", "counts") || {};
  const tierObj = summaryRaw && typeof summaryRaw === "object" && !Array.isArray(summaryRaw) ? summaryRaw : {};
  const nestedTiers = tierObj.tiers && typeof tierObj.tiers === "object" && !Array.isArray(tierObj.tiers) ? tierObj.tiers : {};

  const accelerated = readOptionalCount(tierObj, "accelerated", "accelerated_count", "acceleratedCount") ?? readOptionalCount(nestedTiers, "accelerated") ?? computedCounts.accelerated;
  const standard = readOptionalCount(tierObj, "standard", "standard_count", "standardCount") ?? readOptionalCount(nestedTiers, "standard") ?? computedCounts.standard;
  const cautious = readOptionalCount(tierObj, "cautious", "cautious_count", "cautiousCount") ?? readOptionalCount(nestedTiers, "cautious") ?? computedCounts.cautious;
  const cooldown = readOptionalCount(tierObj, "cooldown", "cooldown_count", "cooldownCount") ?? readOptionalCount(nestedTiers, "cooldown") ?? computedCounts.cooldown;

  const tierSum = accelerated + standard + cautious + cooldown;
  const total = readOptionalCount(tierObj, "total_accounts", "totalAccounts", "total") ?? readOptionalCount(root, "total_accounts", "totalAccounts", "total") ?? Math.max(items.length, tierSum);
  const explicitAvg = firstDefined(tierObj, "average_health_score", "averageHealthScore", "avg_health_score");
  const averageHealthScore = explicitAvg !== undefined && explicitAvg !== null && explicitAvg !== ""
    ? clampHealthScore(explicitAvg, 0)
    : items.length > 0 ? clampHealthScore(scoreSum / items.length, 0) : 0;
  const pinnedCautiousCount = readOptionalCount(tierObj, "pinned_cautious", "pinned_cautious_count", "pinnedCount") ?? computedCounts.pinned_cautious;

  return {
    checked_at: cleanTimestamp(firstDefined(root, "checked_at", "checkedAt", "generated_at")) || "",
    summary: { total, total_accounts: total, accelerated, standard, cautious, cooldown, pinned_cautious: pinnedCautiousCount, average_health_score: averageHealthScore },
    items,
  };
}

export function filterAdaptivePacingItems(items = [], filters = {}) {
  const list = Array.isArray(items) ? items : [];
  const rawTier = String(filters?.tier ?? filters?.pacing_tier ?? "all").trim().toLowerCase();
  const tierFilter = PACING_TIERS.includes(rawTier) ? rawTier : "all";
  const keyword = String(filters?.query ?? filters?.q ?? "").trim().toLowerCase();

  return list.filter((item) => {
    if (!item) return false;
    if (tierFilter !== "all" && item.pacing_tier !== tierFilter) return false;
    if (!keyword) return true;
    const accountId = Number(item.account_id ?? item.accountId ?? 0);
    const statusTokens = item.cooldown_until ? "cooldown_active cooling 冷却中" : "normal 正常";
    const haystack = [
      accountId > 0 ? `#${accountId}` : "",
      accountId > 0 ? String(accountId) : "",
      accountId > 0 ? `主号 #${accountId}` : "",
      accountId > 0 ? `account #${accountId}` : "",
      item.pacing_tier, item.tier_label, item.interval_multiplier_text,
      item.mode, item.mode_label, statusTokens, item.reason, item.reason_label,
      item.email && item.email !== "-" ? item.email : "",
    ].filter(Boolean).join(" ").toLowerCase();
    return haystack.includes(keyword);
  });
}

export async function getSystemAdaptivePacing(params = {}, options = {}) {
  const safeParams = params && typeof params === "object" ? params : {};
  const safeOptions = options && typeof options === "object" ? options : {};
  const signal = safeOptions.signal ?? safeParams.signal;
  const qs = new URLSearchParams();
  const rawTier = firstDefined(safeParams, "tier", "pacing_tier", "pacingTier");
  if (rawTier !== undefined && rawTier !== null) {
    const cleanTier = String(rawTier).trim().toLowerCase();
    if (cleanTier && cleanTier !== "all") qs.set("tier", normalizePacingTier(cleanTier));
  }
  const rawMode = firstDefined(safeParams, "mode", "pacing_mode", "pacingMode");
  if (rawMode !== undefined && rawMode !== null) {
    const cleanMode = String(rawMode).trim().toLowerCase();
    if (cleanMode && cleanMode !== "all") qs.set("mode", normalizePacingMode(cleanMode));
  }
  const rawQuery = firstDefined(safeParams, "q", "query");
  if (rawQuery !== undefined && rawQuery !== null && String(rawQuery).trim()) qs.set("q", String(rawQuery).trim());
  const rawAccountId = firstDefined(safeParams, "account_id", "accountId");
  if (rawAccountId !== undefined && rawAccountId !== null && String(rawAccountId).trim()) qs.set("account_id", String(rawAccountId).trim());

  const suffix = qs.toString() ? `?${qs.toString()}` : "";
  const data = await apiRequest(`/system/pacing${suffix}`, { method: "GET", signal });
  return normalizeSystemAdaptivePacing(data);
}

export async function updateAccountPacingMode(accountId, payload = {}, options = {}) {
  const normalizedAccountId = integerAtLeast(accountId, 1, 0);
  if (normalizedAccountId <= 0) {
    throw new RangeError(tt("主号 ID 无效，无法更新节律模式。", "Invalid account ID for pacing mode update."));
  }
  const rawMode = typeof payload === "string" ? payload : firstDefined(payload, "mode", "pacing_mode", "pacingMode");
  const cleanMode = String(rawMode ?? "").trim().toLowerCase();
  if (!PACING_MODES.includes(cleanMode)) {
    throw new RangeError(tt(
      `不支持的节律控制模式 "${String(rawMode ?? "")}"，仅支持 auto | pinned_cautious | reset_window。`,
      `Unsupported pacing mode "${String(rawMode ?? "")}"; expected auto | pinned_cautious | reset_window.`,
    ));
  }
  const body = { mode: cleanMode };
  if (payload && typeof payload === "object" && typeof payload.reason === "string" && payload.reason.trim()) {
    body.reason = payload.reason.trim();
  }
  const csrfToken = typeof options === "string" ? options : options?.csrfToken || useAuth().state.csrfToken || "";
  const signal = typeof options === "object" && options !== null ? options.signal : undefined;
  const data = await apiRequest(`/accounts/${encodeURIComponent(normalizedAccountId)}/pacing`, {
    method: "PATCH",
    body,
    csrfToken,
    signal,
  });
  const unwrapped = data && typeof data === "object" && !Array.isArray(data) ? data.pacing || data.item || data.account || data.data || data : {};
  const fallbackTier = cleanMode === "pinned_cautious" ? "cautious" : cleanMode === "reset_window" ? "standard" : unwrapped?.pacing_tier ?? "standard";
  const persistedMode = cleanMode === "reset_window" ? unwrapped?.mode || "auto" : cleanMode;
  return normalizeAdaptivePacingItem({
    account_id: normalizedAccountId,
    mode: persistedMode,
    pacing_tier: unwrapped?.pacing_tier ?? unwrapped?.tier ?? fallbackTier,
    ...unwrapped,
  });
}
