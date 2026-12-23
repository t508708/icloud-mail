import { tt } from "../i18n/index.js";
import { normalizeCapabilityKey } from "./capabilityNavigation.js";

export function parseTimestampMs(raw) {
  if (!raw) return NaN;
  if (typeof raw === "number") {
    return raw > 1e12 ? raw : raw > 1e9 ? raw * 1000 : NaN;
  }
  const str = String(raw).trim();
  if (!str) return NaN;
  const ms = Date.parse(str);
  return Number.isFinite(ms) ? ms : NaN;
}

function firstBoolean(...values) {
  for (const val of values) {
    if (typeof val === "boolean") return val;
  }
  return null;
}

function parsePositiveSeconds(raw) {
  const num = Number(raw);
  return Number.isFinite(num) && num > 0 ? Math.trunc(num) : 0;
}

function pickRetryFromObject(src, nowMs) {
  if (!src || typeof src !== "object") return null;
  const rawAt =
    src.nextRetryAt ||
    src.next_retry_at ||
    src.nextAttemptAt ||
    src.next_attempt_at ||
    src.backoffUntil ||
    src.backoff_until ||
    null;
  const atMs = parseTimestampMs(rawAt);
  if (Number.isFinite(atMs) && atMs > nowMs) {
    return { nextRetryAt: typeof rawAt === "string" ? rawAt.trim() : new Date(atMs).toISOString(), retryAfterSeconds: 0 };
  }
  const sec = parsePositiveSeconds(src.retryAfterSeconds ?? src.retry_after_seconds);
  if (sec > 0) {
    return { nextRetryAt: null, retryAfterSeconds: sec };
  }
  return null;
}

const WEB_CHANNEL_TARGETS = Object.freeze({
  account_web: ["new", "apple_account"],
  icloud_web: ["legacy", "icloud_web"],
  icloud_plus: ["legacy", "icloud_web"],
});

function resolveAutoLoginChannelRetry(autoLogin, capKey, nowMs) {
  const targetNames = WEB_CHANNEL_TARGETS[capKey];
  if (!targetNames || targetNames.length === 0) return null;
  const channels = Array.isArray(autoLogin?.channels) ? autoLogin.channels : [];
  if (channels.length === 0) return null;
  const matched = channels
    .map((ch) => {
      const rawAt = ch?.nextAttemptAt || ch?.next_attempt_at || ch?.nextRetryAt || ch?.next_retry_at || null;
      const ms = parseTimestampMs(rawAt);
      const name = String(ch?.channel || "").trim().toLowerCase();
      return { rawAt, ms, name };
    })
    .filter((item) => Number.isFinite(item.ms) && item.ms > nowMs && targetNames.includes(item.name));
  if (matched.length === 0) return null;
  matched.sort((a, b) => a.ms - b.ms);
  const chosen = matched[0];
  return {
    nextRetryAt: typeof chosen.rawAt === "string" ? chosen.rawAt.trim() : new Date(chosen.ms).toISOString(),
    retryAfterSeconds: 0,
  };
}

const HME_WEB_CAPABILITIES = new Set(["account_web", "icloud_web"]);
const HME_OTHER_DISALLOWED_STATUSES = new Set([
  "retry_wait",
  "backoff",
  "sign_in_restricted",
  "restricted",
  "failed",
  "error",
  "unknown",
]);

function pickWebHmeRetry(hmeConn, readinessCaps, capKey, autoLogin, nowMs) {
  if (!HME_WEB_CAPABILITIES.has(capKey)) return null;
  if (Array.isArray(autoLogin?.channels) && autoLogin.channels.length > 0) return null;
  if (!hmeConn || typeof hmeConn !== "object") return null;
  const channels = hmeConn.channels;
  if (!channels || typeof channels !== "object") return null;

  const isAccountWeb = capKey === "account_web";
  const selfCh = isAccountWeb
    ? channels.appleAccount || channels.apple_account
    : channels.icloudWeb || channels.icloud_web;
  const otherCh = isAccountWeb
    ? channels.icloudWeb || channels.icloud_web
    : channels.appleAccount || channels.apple_account;

  if (!selfCh || typeof selfCh !== "object" || selfCh.statusExplicit === false) return null;
  if (!otherCh || typeof otherCh !== "object" || otherCh.statusExplicit === false) return null;

  const selfStatus = String(selfCh.status || "").trim().toLowerCase();
  const otherStatus = String(otherCh.status || "").trim().toLowerCase();
  if (selfStatus !== "retry_wait" || !otherStatus || HME_OTHER_DISALLOWED_STATUSES.has(otherStatus)) {
    return null;
  }

  const otherCap = readinessCaps ? readinessCaps[isAccountWeb ? "icloud_web" : "account_web"] : null;
  if (otherCap && typeof otherCap === "object") {
    const otherCapStatus = String(otherCap.status || "").trim().toLowerCase();
    if (HME_OTHER_DISALLOWED_STATUSES.has(otherCapStatus) || pickRetryFromObject(otherCap, nowMs)) {
      return null;
    }
  }

  return pickRetryFromObject(hmeConn, nowMs);
}

export function resolveRestrictedRetryContext({
  focus = null,
  account = null,
  readiness = null,
  capabilityKey = "",
  autoLogin = null,
  extra = null,
  nowMs = Date.now(),
} = {}) {
  const capKey = normalizeCapabilityKey(capabilityKey || focus?.capability);
  const focusCap = normalizeCapabilityKey(focus?.capability);
  const matchingFocus = !focusCap || !capKey || focusCap === capKey ? focus : null;
  const readinessCaps = readiness?.capabilities && typeof readiness.capabilities === "object" ? readiness.capabilities : null;
  const readinessCap = capKey && readinessCaps ? readinessCaps[capKey] || null : null;
  const hmeConn = readiness?.hmeConnection || readiness?.hme_connection || account?.hmeConnection || account?.hme_connection || null;

  const retry =
    pickRetryFromObject(extra, nowMs) ||
    pickRetryFromObject(readinessCap, nowMs) ||
    resolveAutoLoginChannelRetry(autoLogin, capKey, nowMs) ||
    pickRetryFromObject(matchingFocus, nowMs) ||
    pickWebHmeRetry(hmeConn, readinessCaps, capKey, autoLogin, nowMs) ||
    pickRetryFromObject(account, nowMs) ||
    { nextRetryAt: null, retryAfterSeconds: 0 };

  let autoLoginEnabled = firstBoolean(
    extra?.autoLoginEnabled,
    extra?.auto_login_enabled,
    autoLogin?.enabled,
    account?.autoLoginEnabled,
    account?.auto_login_enabled,
    account?.automaticLoginEnabled,
    account?.automatic_login_enabled,
    account?.autoLogin?.enabled,
    account?.auto_login?.enabled,
    focus?.autoLoginEnabled,
    focus?.auto_login_enabled,
  );

  if (autoLoginEnabled === null && hmeConn && typeof hmeConn === "object") {
    const enabled = account ? account.enabled !== false && account.enabled !== 0 : true;
    const mailboxType = String(account?.mailboxType || account?.mailbox_type || "icloud").trim().toLowerCase();
    if (enabled && mailboxType !== "custom") {
      autoLoginEnabled = firstBoolean(hmeConn.autoConnectCapable, hmeConn.auto_connect_capable);
    }
  }

  return {
    nextRetryAt: retry.nextRetryAt,
    retryAfterSeconds: retry.retryAfterSeconds,
    autoLoginEnabled,
  };
}

export function formatRestrictedRetrySummary(baseSummary, source = null, nowMs = Date.now()) {
  let out = String(baseSummary || "").trim();
  if (!source || typeof source !== "object") return out;
  const rawRetryAt =
    source.nextRetryAt ||
    source.next_retry_at ||
    source.nextAttemptAt ||
    source.next_attempt_at ||
    source.backoffUntil ||
    source.backoff_until;
  const retryAtMs = parseTimestampMs(rawRetryAt);
  const retrySec = Number(source.retryAfterSeconds ?? source.retry_after_seconds ?? 0);
  const remMs = Number.isFinite(retryAtMs) && retryAtMs > nowMs ? retryAtMs - nowMs : retrySec > 0 ? retrySec * 1000 : 0;
  if (remMs > 0) {
    const remHours = Math.ceil(remMs / 3_600_000);
    out += tt(` 当前预计等待约 ${remHours} 小时后重试。`, ` Estimated retry wait: ~${remHours}h.`);
  }
  if (source.autoLoginEnabled === false || source.auto_login_enabled === false) {
    out += tt(" 当前未启用自动登录，冷却结束后需手动重试。", " Auto-login is disabled; retry manually after cooldown.");
  }
  return out;
}

export async function fetchRestrictedRetryDetails({
  accountId,
  capabilityKey = "",
  account = null,
  getReadiness = null,
  getAutoLogin = null,
  signal,
  bypassCache = true,
  nowMs = Date.now(),
} = {}) {
  const opts = signal ? { signal, bypassCache: Boolean(bypassCache) } : { bypassCache: Boolean(bypassCache) };
  const [readiness, autoLogin] = await Promise.all([
    typeof getReadiness === "function" ? getReadiness(accountId, opts).catch(() => null) : Promise.resolve(null),
    typeof getAutoLogin === "function" ? getAutoLogin(accountId, opts).catch(() => null) : Promise.resolve(null),
  ]);
  const context = resolveRestrictedRetryContext({
    focus: account?.capabilityFocus,
    account,
    readiness,
    capabilityKey,
    autoLogin,
    nowMs,
  });
  return { readiness, autoLogin, context };
}
