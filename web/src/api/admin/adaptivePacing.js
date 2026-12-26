import { isEnglish, tt } from "../../i18n/index.js";
import { apiRequest } from "../client.js";
import { firstDefined, integerAtLeast, listFrom } from "../helpers.js";
import { cleanTimestamp, isPlainObject, toNonNegIntOrNull } from "../../utils/coerce.js";
import { useAuth } from "../../stores/auth.js";
import { F, normalizeRecord } from "./schema.js";

export const PACING_TIERS = Object.freeze(["accelerated", "standard", "cautious", "cooldown"]);
export const PACING_MODES = Object.freeze(["auto", "pinned_cautious", "reset_window"]);

const TIER_DEFS = {
  accelerated: ["稳态提速", "Accelerated", 0.85, "0.85x", "lg-badge--ok", "is-accelerated", "近 24h 高成功率且零限流，在 Apple 硬上限内温和提速", "High 24h success rate with zero throttling; bounded acceleration active"],
  standard: ["标准节律", "Standard", 1.0, "1.0x", "lg-badge--info", "is-standard", "近 24h 运行平稳，按标准基线节律调度", "Steady 24h performance; scheduled on baseline interval"],
  cautious: ["谨慎降速", "Cautious", 1.5, "1.5x", "lg-badge--warn", "is-cautious", "近期存在波动或已手动锁定谨慎，主动拉大请求间隔", "Recent jitter or operator-pinned cautious mode; widened request spacing"],
  cooldown: ["冷却保护", "Cooldown", 2.5, "2.5x", "lg-badge--err", "is-cooldown", "触发 Apple 429/503 限流或二次挑战，进入冷却保护退避", "Apple 429/503 throttle or challenge detected; backoff cooldown active"],
};

export const PACING_TIER_META = Object.freeze(
  Object.fromEntries(
    Object.entries(TIER_DEFS).map(([tier, [zh, en, mult, multLabel, badgeClass, barClass, rZh, rEn]]) => [
      tier,
      Object.freeze({
        tier,
        get label() { return tt(zh, en); },
        defaultMultiplier: mult,
        multiplierLabel: multLabel,
        badgeClass,
        barClass,
        get defaultReason() { return tt(rZh, rEn); },
      }),
    ]),
  ),
);

const MODE_DEFS = {
  auto: ["自动学习", "Auto"],
  pinned_cautious: ["锁定谨慎", "Pin Cautious"],
  reset_window: ["重置统计窗口", "Reset Window"],
};

export const PACING_MODE_META = Object.freeze(
  Object.fromEntries(
    Object.entries(MODE_DEFS).map(([mode, [zh, en]]) => [
      mode,
      Object.freeze({ mode, get label() { return tt(zh, en); } }),
    ]),
  ),
);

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
      return num <= 1 ? Math.round(num * 10000) / 10000 : Math.min(1, Math.round((num / 100) * 10000) / 10000);
    }
  }
  const total = syncOk + syncFail;
  return total > 0 ? Math.round((syncOk / total) * 10000) / 10000 : 0;
}

const PACING_WINDOW_SCHEMA = {
  success_count: F.int(0, "success_count", "succeeded_count", "success", "succeeded", "created"),
  throttle_count: F.int(0, "throttle_count", "throttled_count", "rate_limited", "rate_limit_count", "throttled", "throttle", "http_429"),
  challenge_count: F.int(0, "challenge_count", "challenges", "challenged"),
  sync_success_count: F.int(0, "sync_success_count", "sync_ok"),
  sync_failure_count: F.int(0, "sync_failure_count", "sync_fail"),
  sync_success_rate: F.fn((v, _s, out) => normalizeSyncRate(v, out.sync_success_count, out.sync_failure_count)),
};

export function normalizePacingWindow(raw = {}) {
  return normalizeRecord(raw, PACING_WINDOW_SCHEMA);
}

const TIER_ALIASES = Object.freeze({
  fast: "accelerated", boost: "accelerated", normal: "standard", default: "standard",
  slow: "cautious", pinned_cautious: "cautious", degraded: "cautious",
  backoff: "cooldown", paused: "cooldown", throttled: "cooldown",
});

export function normalizePacingTier(value, fallback = "standard") {
  const raw = String(value ?? "").trim().toLowerCase();
  if (PACING_TIERS.includes(raw)) return raw;
  return TIER_ALIASES[raw] || (PACING_TIERS.includes(fallback) ? fallback : "standard");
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
  baseSeconds = 0, healthScore = 80, intervalMultiplier = 1, rateLimited24h = 0, challenges24h = 0, success24h = 0,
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

const STATIC_BACKEND_REASON_RE = /^(历史样本平稳或有限|连续确认创建且收件同步稳定|管理员已手动将该账号锁定为谨慎配速档位|Apple 创建冷却窗口尚未结束|创建冷却尚未结束，等待截止时间|近24h记录到Apple限流或服务暂不可用|近24h无429；(?:近期验证挑战|收件或通道同步异常|更早的限流或验证挑战记录))/;

function translateBackendReason(reason, tierMeta) {
  const clean = String(reason || "").trim();
  if (!clean) return tierMeta.defaultReason;
  if (isEnglish.value && /[\u4e00-\u9fff]/.test(clean)) {
    for (const [re, en] of BACKEND_REASON_TRANSLATIONS) if (re.test(clean)) return en;
    return tierMeta.defaultReason;
  }
  return clean;
}

export function normalizeAdaptivePacingItem(raw = {}) {
  const src = isPlainObject(raw) ? raw : {};
  const parsed24h = normalizePacingWindow(firstDefined(src, "last_24h", "last24h", "Last24h", "window_24h", "window24h", "stats_24h", "metrics_24h", "stats") || {});
  const last7d = normalizePacingWindow(firstDefined(src, "last_7d", "last7d", "Last7d", "window_7d", "window7d", "stats_7d", "metrics_7d") || {});
  const rec = normalizeRecord(src, {
    account_id: F.int(0, "account_id", "id"),
    explicitEmail: F.trim("", "email", "account_email", "apple_id", "username", "name"),
    mode: F.fn((v) => normalizePacingMode(v, "auto"), "mode", "pacing_mode"),
    rawTier: F.raw(undefined, "pacing_tier", "tier"),
    health_score: F.fn((v) => clampHealthScore(v, 0), "health_score", "score"),
    rawMultiplier: F.fn((v) => Number(v), "interval_multiplier", "multiplier"),
    explicitEffectiveRaw: F.fn((v) => Number(v), "effective_interval_sec", "effective_interval_seconds", "sync_interval_seconds"),
    rawIntervalSec: F.fn((v) => Number(v), "recommended_interval_seconds", "interval_seconds", "next_interval_seconds"),
    success_24h: F.int(parsed24h.success_count, "success_24h", "succeeded_24h", "created_24h", "success_count_24h", "succeeded_count_24h", "createdCount24h", "success_count"),
    rate_limited_24h: F.int(parsed24h.throttle_count, "throttle_24h", "throttles_24h", "throttle_count_24h", "throttle_count", "rate_limited_24h", "throttled_24h", "rate_limit_count_24h", "http_429_24h", "rate_limited_count"),
    challenges_24h: F.int(parsed24h.challenge_count, "challenge_count_24h", "challenge_count", "challenges_24h", "challenged_24h"),
    reason: F.trim("", "reason", "pacing_reason", "adjustment_reason", "detail"),
    reason_code: F.trim(""),
    cooldown_until: F.ts("cooldown_until", "backoff_until", "open_until"),
    window_started_at: F.ts(),
    updated_at: F.ts("updated_at", "checked_at"),
  });

  const defaultTier = rec.mode === "pinned_cautious" ? "cautious" : "standard";
  const pacingTier = rec.rawTier === undefined || rec.rawTier === null || String(rec.rawTier).trim() === ""
    ? defaultTier
    : normalizePacingTier(rec.rawTier, defaultTier);
  const tierMeta = PACING_TIER_META[pacingTier];
  const intervalMultiplier = Number.isFinite(rec.rawMultiplier) && rec.rawMultiplier > 0 ? Math.round(rec.rawMultiplier * 100) / 100 : tierMeta.defaultMultiplier;
  const hasExplicitEffective = Number.isFinite(rec.explicitEffectiveRaw) && rec.explicitEffectiveRaw > 0;
  const recommendedIntervalSeconds = Number.isFinite(rec.rawIntervalSec) && rec.rawIntervalSec >= 0 ? Math.round(rec.rawIntervalSec) : 0;
  const last24h = { ...parsed24h, success_count: rec.success_24h, throttle_count: rec.rate_limited_24h, challenge_count: rec.challenges_24h };
  const isBackendStaticReason = !rec.reason || STATIC_BACKEND_REASON_RE.test(rec.reason);
  const scaledSec = computeHealthScaledIntervalSeconds({
    baseSeconds: recommendedIntervalSeconds,
    healthScore: rec.health_score,
    intervalMultiplier,
    rateLimited24h: rec.rate_limited_24h,
    challenges24h: rec.challenges_24h,
    success24h: rec.success_24h,
  });

  return {
    account_id: rec.account_id,
    accountId: rec.account_id,
    get email() { return rec.explicitEmail || (rec.account_id > 0 ? tt(`主号 #${rec.account_id}`, `Account #${rec.account_id}`) : "-"); },
    pacing_tier: pacingTier,
    get tier_label() { return tierMeta.label; },
    badge_class: tierMeta.badgeClass,
    bar_class: tierMeta.barClass,
    health_score: rec.health_score,
    interval_multiplier: intervalMultiplier,
    interval_multiplier_text: formatPacingMultiplier(intervalMultiplier, pacingTier),
    recommended_interval_seconds: recommendedIntervalSeconds,
    effective_interval_seconds: hasExplicitEffective ? Math.round(rec.explicitEffectiveRaw) : recommendedIntervalSeconds > 0 ? recommendedIntervalSeconds : scaledSec,
    _has_explicit_effective: hasExplicitEffective,
    _health_scaled_seconds: scaledSec,
    get effective_interval_text() { return formatPacingIntervalSeconds(this.effective_interval_seconds); },
    get health_interval_hint() {
      const ratio = recommendedIntervalSeconds > 0 ? (this.effective_interval_seconds / recommendedIntervalSeconds).toFixed(2) : intervalMultiplier.toFixed(2);
      return tt(`健康分 ${rec.health_score} · ${ratio}x`, `Health ${rec.health_score} · ${ratio}x`);
    },
    mode: rec.mode,
    get mode_label() { return PACING_MODE_META[rec.mode]?.label || PACING_MODE_META.auto.label; },
    reason: rec.reason,
    reason_code: rec.reason_code,
    get reason_label() {
      const baseText = translateBackendReason(rec.reason, tierMeta);
      if (!isBackendStaticReason || (rec.account_id <= 0 && !rec.explicitEmail)) return baseText;
      const sync24Total = last24h.sync_success_count + last24h.sync_failure_count;
      const sync7dTotal = last7d.sync_success_count + last7d.sync_failure_count;
      const parts = [];
      if (isEnglish.value) {
        parts.push(rec.success_24h > 0 || last7d.success_count > 0 ? `24h/7d created ${rec.success_24h}/${last7d.success_count}` : "no new aliases in 7d");
        if (sync24Total > 0 || sync7dTotal > 0) parts.push(sync24Total > 0 ? `24h sync ${last24h.sync_success_count}/${sync24Total}` : `7d sync ${last7d.sync_success_count}/${sync7dTotal}`);
        if (rec.rate_limited_24h > 0 || last7d.throttle_count > 0) parts.push(`24h/7d throttled ${rec.rate_limited_24h}/${last7d.throttle_count}`);
        if (rec.challenges_24h > 0 || last7d.challenge_count > 0) parts.push(`24h/7d challenges ${rec.challenges_24h}/${last7d.challenge_count}`);
        parts.push(`score ${rec.health_score}`);
        return `${baseText.replace(/[。.]$/, "")} (${rec.account_id > 0 ? `#${rec.account_id} · ` : ""}${parts.join(" · ")})`;
      }
      parts.push(rec.success_24h > 0 || last7d.success_count > 0 ? `24h/7d 创建 ${rec.success_24h}/${last7d.success_count}` : "近 7d 无新建请求");
      if (sync24Total > 0 || sync7dTotal > 0) parts.push(sync24Total > 0 ? `24h 同步 ${last24h.sync_success_count}/${sync24Total}` : `7d 同步 ${last7d.sync_success_count}/${sync7dTotal}`);
      if (rec.rate_limited_24h > 0 || last7d.throttle_count > 0) parts.push(`24h/7d 限流 ${rec.rate_limited_24h}/${last7d.throttle_count}`);
      if (rec.challenges_24h > 0 || last7d.challenge_count > 0) parts.push(`24h/7d 验证 ${rec.challenges_24h}/${last7d.challenge_count}`);
      parts.push(`评分 ${rec.health_score}`);
      return `${baseText.replace(/[。.]$/, "")}（${rec.account_id > 0 ? `#${rec.account_id} · ` : ""}${parts.join(" · ")}）`;
    },
    last_24h: last24h,
    last_7d: last7d,
    success_24h: rec.success_24h,
    succeeded_24h: rec.success_24h,
    throttle_24h: rec.rate_limited_24h,
    rate_limited_24h: rec.rate_limited_24h,
    challenges_24h: rec.challenges_24h,
    cooldown_until: rec.cooldown_until,
    window_started_at: rec.window_started_at,
    updated_at: rec.updated_at,
  };
}

const readOptionalCount = (source, ...keys) => toNonNegIntOrNull(firstDefined(source, ...keys));

export function normalizeSystemAdaptivePacing(raw = {}) {
  const unwrapped = isPlainObject(raw) && raw.data !== undefined ? raw.data : raw;
  const root = isPlainObject(unwrapped) ? unwrapped : {};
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
  for (const group of intervalBuckets.values()) {
    if (group.length >= 2) {
      group.forEach((g, idx) => {
        if (!g._has_explicit_effective) {
          g.effective_interval_seconds = g._health_scaled_seconds + (g.health_score === 85 ? idx * 3 : 0);
        }
      });
    }
  }

  const computed = { accelerated: 0, standard: 0, cautious: 0, cooldown: 0, pinned_cautious: 0 };
  let scoreSum = 0;
  for (const item of items) {
    computed[item.pacing_tier] += 1;
    if (item.mode === "pinned_cautious") computed.pinned_cautious += 1;
    scoreSum += item.health_score;
  }

  const summaryRaw = firstDefined(root, "summary", "Summary", "distribution", "tiers", "counts") || {};
  const tierObj = isPlainObject(summaryRaw) ? summaryRaw : {};
  const nestedTiers = isPlainObject(tierObj.tiers) ? tierObj.tiers : {};
  const pickTierCount = (k) =>
    readOptionalCount(tierObj, k, `${k}_count`, `${k}Count`) ?? readOptionalCount(nestedTiers, k) ?? computed[k];

  const accelerated = pickTierCount("accelerated");
  const standard = pickTierCount("standard");
  const cautious = pickTierCount("cautious");
  const cooldown = pickTierCount("cooldown");
  const total =
    readOptionalCount(tierObj, "total_accounts", "totalAccounts", "total") ??
    readOptionalCount(root, "total_accounts", "totalAccounts", "total") ??
    Math.max(items.length, accelerated + standard + cautious + cooldown);
  const explicitAvg = firstDefined(tierObj, "average_health_score", "averageHealthScore", "avg_health_score");
  const averageHealthScore = explicitAvg !== undefined && explicitAvg !== null && explicitAvg !== ""
    ? clampHealthScore(explicitAvg, 0)
    : items.length > 0 ? clampHealthScore(scoreSum / items.length, 0) : 0;

  return {
    checked_at: cleanTimestamp(firstDefined(root, "checked_at", "checkedAt", "generated_at")) || "",
    summary: {
      total, total_accounts: total, accelerated, standard, cautious, cooldown,
      pinned_cautious: readOptionalCount(tierObj, "pinned_cautious", "pinned_cautious_count", "pinnedCount") ?? computed.pinned_cautious,
      average_health_score: averageHealthScore,
    },
    items,
  };
}

export function filterAdaptivePacingItems(items = [], filters = {}) {
  const list = Array.isArray(items) ? items : [];
  const rawTier = String(filters?.tier ?? filters?.pacing_tier ?? "all").trim().toLowerCase();
  const tierFilter = PACING_TIERS.includes(rawTier) ? rawTier : "all";
  const keyword = String(filters?.query ?? filters?.q ?? "").trim().toLowerCase();

  return list.filter((item) => {
    if (!item || (tierFilter !== "all" && item.pacing_tier !== tierFilter)) return false;
    if (!keyword) return true;
    const accountId = Number(item.account_id ?? item.accountId ?? 0);
    const haystack = [
      accountId > 0 ? `#${accountId} ${accountId} 主号 #${accountId} account #${accountId}` : "",
      item.pacing_tier, item.tier_label, item.interval_multiplier_text, item.mode, item.mode_label,
      item.cooldown_until ? "cooldown_active cooling 冷却中" : "normal 正常",
      item.reason, item.reason_label, item.email && item.email !== "-" ? item.email : "",
    ].filter(Boolean).join(" ").toLowerCase();
    return haystack.includes(keyword);
  });
}

export async function getSystemAdaptivePacing(params = {}, options = {}) {
  const safeParams = params && typeof params === "object" ? params : {};
  const safeOptions = options && typeof options === "object" ? options : {};
  const qs = new URLSearchParams();
  const rawTier = firstDefined(safeParams, "tier", "pacing_tier", "pacingTier");
  if (rawTier != null) {
    const clean = String(rawTier).trim().toLowerCase();
    if (clean && clean !== "all") qs.set("tier", normalizePacingTier(clean));
  }
  const rawMode = firstDefined(safeParams, "mode", "pacing_mode", "pacingMode");
  if (rawMode != null) {
    const clean = String(rawMode).trim().toLowerCase();
    if (clean && clean !== "all") qs.set("mode", normalizePacingMode(clean));
  }
  const rawQuery = firstDefined(safeParams, "q", "query");
  if (rawQuery != null && String(rawQuery).trim()) qs.set("q", String(rawQuery).trim());
  const rawAccountId = firstDefined(safeParams, "account_id", "accountId");
  if (rawAccountId != null && String(rawAccountId).trim()) qs.set("account_id", String(rawAccountId).trim());

  const suffix = qs.toString() ? `?${qs.toString()}` : "";
  return normalizeSystemAdaptivePacing(await apiRequest(`/system/pacing${suffix}`, { method: "GET", signal: safeOptions.signal ?? safeParams.signal }));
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
  const data = await apiRequest(`/accounts/${encodeURIComponent(normalizedAccountId)}/pacing`, { method: "PATCH", body, csrfToken, signal });
  const unwrapped = isPlainObject(data) ? data.pacing || data.item || data.account || data.data || data : {};
  const fallbackTier = cleanMode === "pinned_cautious" ? "cautious" : cleanMode === "reset_window" ? "standard" : unwrapped?.pacing_tier ?? "standard";
  return normalizeAdaptivePacingItem({
    account_id: normalizedAccountId,
    mode: cleanMode === "reset_window" ? unwrapped?.mode || "auto" : cleanMode,
    pacing_tier: unwrapped?.pacing_tier ?? unwrapped?.tier ?? fallbackTier,
    ...unwrapped,
  });
}
