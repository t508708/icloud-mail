import * as i18nMod from "../i18n/index.js";
import { formatTime } from "./format.js";

const ACTIVE_RENEWING_STATUSES = new Set([
  "active",
  "healthy",
  "ok",
  "scheduled",
  "running",
  "renewed",
  "succeeded",
  "operational",
]);

const STANDBY_KEEPALIVE_STATUSES = new Set([
  "standby_ready",
  "standby",
  "ready",
  "enabled",
  "idle",
  "dormant",
  "cold_standby",
  "awaiting_native_device",
]);

const UNHEALTHY_KEEPALIVE_STATUSES = new Set([
  "degraded",
  "unhealthy",
  "disconnected",
  "stale",
  "disabled",
  "off",
  "none",
  "not_configured",
  "expired",
  "failed",
  "error",
  "revoked",
  "retry_wait",
  "action_required",
  "auth_invalid",
  "login_required",
  "verification_required",
  "paused",
  "stopped",
]);

const NEXT_FIELD_KEYS = [
  "next_keepalive_at",
  "nextKeepaliveAt",
  "nextAt",
  "next_at",
  "nextWebKeepaliveAt",
  "next_web_keepalive_at",
  "nextRefreshAt",
  "next_refresh_at",
  "nextScheduledAt",
  "next_scheduled_at",
];

function translateText(zh, en, params = {}) {
  if (typeof i18nMod !== "undefined" && typeof i18nMod.tt === "function") {
    return i18nMod.tt(zh, en, params);
  }
  return String(zh || "").replace(/\{(\w+)\}/g, (_, k) => params[k] ?? "");
}

function pickLatestValidTimestamp(candidates) {
  let bestRaw = "";
  let bestMs = -Infinity;
  for (const item of candidates) {
    const raw = String(item ?? "").trim();
    if (!raw) continue;
    const ms = Date.parse(raw);
    if (Number.isFinite(ms) && ms > 0) {
      if (ms > bestMs) {
        bestMs = ms;
        bestRaw = raw;
      }
    } else if (!bestRaw) {
      bestRaw = raw;
    }
  }
  return bestRaw;
}

function pickBestNextTimestamp(candidates, nowMs, lastMs) {
  let bestFutureRaw = "";
  let bestFutureMs = Infinity;
  let latestStaleRaw = "";
  let latestStaleMs = -Infinity;
  let invalidRaw = "";

  for (const item of candidates) {
    const raw = String(item ?? "").trim();
    if (!raw) continue;
    const ms = Date.parse(raw);
    if (!Number.isFinite(ms) || ms <= 0) {
      if (!invalidRaw) invalidRaw = raw;
      continue;
    }
    const afterNow = ms > nowMs;
    const afterLast = !Number.isFinite(lastMs) || lastMs <= 0 || ms > lastMs;
    if (afterNow && afterLast) {
      if (ms < bestFutureMs) {
        bestFutureMs = ms;
        bestFutureRaw = raw;
      }
    } else if (ms > latestStaleMs) {
      latestStaleMs = ms;
      latestStaleRaw = raw;
    }
  }

  return bestFutureRaw || latestStaleRaw || invalidRaw || "";
}

export function extractKeepaliveScheduleMeta(keepaliveOrSession, nowMs = Date.now()) {
  const refNowMs = Number.isFinite(Number(nowMs)) ? Number(nowMs) : Date.now();
  const list = Array.isArray(keepaliveOrSession)
    ? keepaliveOrSession.filter((item) => item && typeof item === "object" && !Array.isArray(item))
    : keepaliveOrSession && typeof keepaliveOrSession === "object" && !Array.isArray(keepaliveOrSession)
      ? [keepaliveOrSession]
      : [];

  if (list.length === 0 || (list.length === 1 && list[0].mailboxType === "custom")) {
    return {
      enabled: false,
      status: "",
      health: "",
      isHealthyActive: false,
      lastAt: "",
      nextAt: "",
    };
  }

  let hasExplicitTrue = false;
  let hasExplicitFalse = false;
  let hasViaDeviceTrue = false;
  let hasActiveRuntimeSession = false;
  let primaryStatus = "";
  let primaryHealth = "";
  let fallbackStatus = "";
  const primaryLast = [];
  const fallbackAuth = [];
  const nextList = [];

  for (const src of list) {
    if (src.mailboxType === "custom") continue;
    const rawSub =
      src.webKeepalive ??
      src.web_keepalive ??
      src.web_session_keepalive ??
      src.webSessionKeepalive ??
      null;
    const sub = rawSub && typeof rawSub === "object" && !Array.isArray(rawSub) ? rawSub : null;

    const rawViaDevice =
      sub?.via_device ??
      sub?.viaDevice ??
      sub?.web_keepalive_via_device ??
      sub?.webKeepaliveViaDevice ??
      src.web_keepalive_via_device ??
      src.webKeepaliveViaDevice ??
      src.via_device ??
      src.viaDevice;
    if (
      rawViaDevice === true ||
      String(src.channels?.appleNative?.status ?? src.channels?.apple_native?.status ?? "")
        .trim()
        .toLowerCase() === "authenticated"
    ) {
      hasViaDeviceTrue = true;
    }

    const srcHealth = String(sub?.health ?? src.health ?? "").trim().toLowerCase();
    const appleAccountCh = src.channels?.appleAccount ?? src.channels?.apple_account ?? null;
    const appleAccountStatus = String(appleAccountCh?.status ?? "").trim().toLowerCase();
    const appleAccountHealth = String(appleAccountCh?.health ?? "").trim().toLowerCase();
    if (
      !UNHEALTHY_KEEPALIVE_STATUSES.has(srcHealth) &&
      !UNHEALTHY_KEEPALIVE_STATUSES.has(appleAccountHealth) &&
      (appleAccountCh?.authenticated === true || appleAccountStatus === "authenticated")
    ) {
      hasActiveRuntimeSession = true;
    }

    const rawEnabled =
      sub?.enabled ??
      sub?.web_keepalive_enabled ??
      sub?.webKeepaliveEnabled ??
      src.webKeepaliveEnabled ??
      src.web_keepalive_enabled ??
      (src.isHealthyActive !== undefined ||
      src.lastAt !== undefined ||
      src.nextAt !== undefined ||
      src.next_keepalive_at !== undefined ||
      src.nextKeepaliveAt !== undefined ||
      src.last_keepalive_at !== undefined ||
      src.lastKeepaliveAt !== undefined
        ? src.enabled
        : undefined);

    if (rawEnabled === true) hasExplicitTrue = true;
    else if (rawEnabled === false) hasExplicitFalse = true;

    const kpStatus = String(
      sub?.status ??
        sub?.web_keepalive_status ??
        sub?.webKeepaliveStatus ??
        src.webKeepaliveStatus ??
        src.web_keepalive_status ??
        (typeof rawSub === "string" ? rawSub : "") ??
        "",
    )
      .trim()
      .toLowerCase();
    if (!primaryStatus && kpStatus) primaryStatus = kpStatus;

    const health = String(sub?.health ?? src.health ?? "").trim().toLowerCase();
    if (!primaryHealth && health) primaryHealth = health;

    const generic = String(src.status ?? src.state ?? "").trim().toLowerCase();
    if (!fallbackStatus && generic) fallbackStatus = generic;

    primaryLast.push(
      sub?.last_keepalive_at,
      sub?.lastKeepaliveAt,
      sub?.lastAt,
      sub?.last_at,
      sub?.last_renewed_at,
      sub?.lastRenewedAt,
      sub?.last_success_at,
      sub?.lastSuccessAt,
      sub?.last_web_keepalive_at,
      sub?.lastWebKeepaliveAt,
      src.lastWebKeepaliveAt,
      src.last_web_keepalive_at,
      src.last_keepalive_at,
      src.lastKeepaliveAt,
      src.lastAt,
      src.last_at,
      src.last_renewed_at,
      src.lastRenewedAt,
      src.last_success_at,
      src.lastSuccessAt,
      src.account_web_last_keepalive_at,
      src.lastRefreshedAt,
      src.last_refreshed_at,
      src.lastValidatedAt,
      src.last_validated_at,
      src.channels?.appleAccount?.lastRefreshedAt,
      src.channels?.appleAccount?.last_refreshed_at,
      src.channels?.appleAccount?.last_web_keepalive_at,
      src.channels?.appleAccount?.lastWebKeepaliveAt,
      src.channels?.icloudWeb?.lastValidatedAt,
      src.channels?.icloudWeb?.last_validated_at,
      src.channels?.icloudWeb?.last_web_keepalive_at,
      src.channels?.icloudWeb?.lastWebKeepaliveAt,
    );

    fallbackAuth.push(
      src.authenticatedAt,
      src.authenticated_at,
      src.channels?.icloudWeb?.authenticatedAt,
      src.channels?.appleAccount?.authenticatedAt,
    );

    nextList.push(
      sub?.next_keepalive_at,
      sub?.nextKeepaliveAt,
      sub?.nextAt,
      sub?.next_at,
      sub?.next_refresh_at,
      sub?.nextRefreshAt,
      src.nextWebKeepaliveAt,
      src.next_web_keepalive_at,
      src.next_keepalive_at,
      src.nextKeepaliveAt,
      src.nextAt,
      src.next_at,
      src.nextRefreshAt,
      src.next_refresh_at,
      src.nextScheduledAt,
      src.next_scheduled_at,
      src.channels?.appleAccount?.nextRefreshAt,
      src.channels?.appleAccount?.next_refresh_at,
      src.channels?.appleAccount?.nextKeepaliveAt,
      src.channels?.appleAccount?.next_keepalive_at,
      src.channels?.icloudWeb?.nextRefreshAt,
      src.channels?.icloudWeb?.next_refresh_at,
      src.channels?.icloudWeb?.nextKeepaliveAt,
      src.channels?.icloudWeb?.next_keepalive_at,
    );
  }

  const effectiveStatus = primaryStatus || fallbackStatus;
  const statusIsActiveRenewing = ACTIVE_RENEWING_STATUSES.has(effectiveStatus);
  const statusIsStandby = STANDBY_KEEPALIVE_STATUSES.has(effectiveStatus);
  const statusIsConfiguredOrActive =
    statusIsActiveRenewing || statusIsStandby || effectiveStatus === "authenticated";
  const statusIsUnhealthy =
    UNHEALTHY_KEEPALIVE_STATUSES.has(primaryStatus) ||
    UNHEALTHY_KEEPALIVE_STATUSES.has(primaryHealth) ||
    UNHEALTHY_KEEPALIVE_STATUSES.has(effectiveStatus);

  const directLast = pickLatestValidTimestamp(primaryLast);
  const explicitlyDisabled =
    hasExplicitFalse && !hasExplicitTrue && !ACTIVE_RENEWING_STATUSES.has(primaryStatus);
  const enabled =
    !explicitlyDisabled &&
    !UNHEALTHY_KEEPALIVE_STATUSES.has(primaryStatus) &&
    (hasExplicitTrue || statusIsConfiguredOrActive || Boolean(directLast));

  const lastAt = directLast || (enabled ? pickLatestValidTimestamp(fallbackAuth) : "");
  const lastMs = lastAt ? Date.parse(lastAt) : NaN;
  const nextAt = pickBestNextTimestamp(nextList, refNowMs, lastMs);
  const nextMs = nextAt ? Date.parse(nextAt) : NaN;
  const hasFuturePlan =
    Number.isFinite(nextMs) &&
    nextMs > refNowMs &&
    (!Number.isFinite(lastMs) || lastMs <= 0 || nextMs > lastMs);
  const hasRenewalBacking = hasViaDeviceTrue || hasActiveRuntimeSession;
  const isHealthyActive = Boolean(
    enabled &&
      !statusIsUnhealthy &&
      (statusIsActiveRenewing || hasRenewalBacking || hasFuturePlan),
  );
  const isStandby = Boolean(
    enabled &&
      !statusIsUnhealthy &&
      !isHealthyActive &&
      (statusIsStandby || effectiveStatus === "authenticated" || !effectiveStatus),
  );

  return {
    enabled,
    status: effectiveStatus,
    health: primaryHealth,
    hasRenewalBacking,
    isStandby,
    isHealthyActive,
    lastAt,
    nextAt,
  };
}

export function evaluateNextKeepaliveSchedule(keepaliveOrSession, nowMs = Date.now(), options = {}) {
  const refNowMs = Number.isFinite(Number(nowMs)) ? Number(nowMs) : Date.now();
  const meta =
    keepaliveOrSession &&
    typeof keepaliveOrSession === "object" &&
    !Array.isArray(keepaliveOrSession) &&
    typeof keepaliveOrSession.isHealthyActive === "boolean" &&
    "lastAt" in keepaliveOrSession &&
    "nextAt" in keepaliveOrSession
      ? keepaliveOrSession
      : extractKeepaliveScheduleMeta(keepaliveOrSession, refNowMs);

  const nextRaw = String(meta.nextAt ?? "").trim();
  const lastRaw = String(meta.lastAt ?? "").trim();
  const nextMs = nextRaw ? Date.parse(nextRaw) : NaN;
  const lastMs = lastRaw ? Date.parse(lastRaw) : NaN;

  let reason = "valid";
  if (!nextRaw) {
    reason = "missing";
  } else if (!Number.isFinite(nextMs) || nextMs <= 0) {
    reason = "invalid";
  } else if (Number.isFinite(lastMs) && lastMs > 0 && nextMs <= lastMs) {
    reason = "before_last";
  } else if (nextMs <= refNowMs) {
    reason = "expired";
  }

  if (reason === "valid") {
    const formattedTime = formatTime(nextRaw, { seconds: options.seconds !== false });
    if (formattedTime && formattedTime !== "-") {
      return {
        ...meta,
        isValidFuture: true,
        reason: "valid",
        formattedTime,
        displayText: formattedTime,
      };
    }
    reason = "invalid";
  }

  const fallbackText = meta.isHealthyActive
    ? translateText("即将按周期续期", "Due on next cycle")
    : options.inactiveFallback !== undefined
      ? options.inactiveFallback
      : meta.isStandby
        ? translateText("按需待命（暂无自动续期计划）", "Standby (no auto-renewal scheduled)")
        : translateText("待下次续期重算", "Pending recalculation");

  return {
    ...meta,
    isValidFuture: false,
    reason,
    formattedTime: "",
    displayText: fallbackText,
  };
}

export function resolveDisplayNextKeepalive(keepaliveOrSession, nowMs = Date.now(), options = {}) {
  return evaluateNextKeepaliveSchedule(keepaliveOrSession, nowMs, options).displayText;
}

export function sanitizeKeepaliveScheduleCarrier(carrier, nowMs = Date.now()) {
  if (!carrier || typeof carrier !== "object" || Array.isArray(carrier)) return carrier;
  const refNowMs = Number.isFinite(Number(nowMs)) ? Number(nowMs) : Date.now();
  const meta = extractKeepaliveScheduleMeta(carrier, refNowMs);
  const lastMs = meta.lastAt ? Date.parse(meta.lastAt) : NaN;

  const isStaleNext = (rawVal) => {
    const s = String(rawVal ?? "").trim();
    if (!s) return false;
    const ms = Date.parse(s);
    if (!Number.isFinite(ms) || ms <= 0) return true;
    if (ms <= refNowMs) return true;
    if (Number.isFinite(lastMs) && lastMs > 0 && ms <= lastMs) return true;
    return false;
  };

  let mutated = false;
  const clone = { ...carrier };
  for (const key of NEXT_FIELD_KEYS) {
    if (key in clone && isStaleNext(clone[key])) {
      clone[key] = "";
      mutated = true;
    }
  }
  for (const subKey of ["webKeepalive", "web_keepalive", "web_session_keepalive", "webSessionKeepalive"]) {
    const sub = clone[subKey];
    if (sub && typeof sub === "object" && !Array.isArray(sub)) {
      let subMutated = false;
      const subClone = { ...sub };
      for (const key of NEXT_FIELD_KEYS) {
        if (key in subClone && isStaleNext(subClone[key])) {
          subClone[key] = "";
          subMutated = true;
        }
      }
      if (subMutated) {
        clone[subKey] = subClone;
        mutated = true;
      }
    }
  }
  return mutated ? clone : carrier;
}
