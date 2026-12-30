import { tt } from "../../i18n/index.js";
import { firstDefined, integerAtLeast, listFrom } from "../helpers.js";
import { isPlainObject } from "../../utils/coerce.js";
import { normalizeIMAPEndpoint } from "../../utils/imap.js";
import { normalizeCapabilityFocus } from "../../utils/capabilityNavigation.js";
import { F, normalizeRecord } from "./schema.js";
import {
  normalizeAliasDeletionWait,
  normalizeMailTransportValue,
  normalizeSyncProgress,
} from "./shared.js";

const finiteOrNull = (v) => {
  if (v === undefined || v === null) return null;
  const n = Number(v);
  return Number.isFinite(n) ? n : null;
};

const safeNonNegIntOrNull = (v) => (Number.isSafeInteger(v) && v >= 0 ? v : null);

const parseNullableAliasBool = (v) =>
  v === undefined || v === null
    ? null
    : typeof v === "string"
      ? !["false", "0", "no", "off", ""].includes(v.trim().toLowerCase())
      : Boolean(v);

export function normalizeAccountWarmup(raw) {
  if (!isPlainObject(raw)) return null;
  const stageRaw = firstDefined(raw, "stage", "Stage");
  const stageLabel = String(firstDefined(raw, "stage_label", "stageLabel", "StageLabel") || "").trim().toLowerCase();
  const exempt = Boolean(firstDefined(raw, "exempt", "Exempt"));
  const hourlyRaw = firstDefined(raw, "hourly_limit", "hourlyLimit", "HourlyLimit");
  if (stageRaw === undefined && !stageLabel && !exempt && hourlyRaw === undefined) return null;
  const stageNum = Number(stageRaw);
  return normalizeRecord(raw, {
    accountId: F.fn((v) => Number(v) || 0),
    stage: F.fn(finiteOrNull),
    stageLabel: () => stageLabel || (exempt ? "exempt" : stageNum === 0 ? "cold_start" : stageNum === 1 ? "ramping" : "steady"),
    trustedSince: F.isoDate(null),
    ageHours: F.fn(finiteOrNull),
    hourlyLimit: F.fn(finiteOrNull),
    exempt: () => exempt,
    exemptReason: F.trim(""),
  });
}

export function normalizeFamilyRiskObservation(raw) {
  if (!isPlainObject(raw)) return null;
  const res = normalizeRecord(raw, {
    accountId: F.fn((v) => Number(v) || 0),
    observeUntil: F.isoDate(null),
    observeReason: F.trim("", "observe_reason", "reason"),
  });
  return !res.accountId && !res.observeUntil && !res.observeReason ? null : res;
}

const EGRESS_SCHEMA = {
  exitIp: F.trim(""),
  exitSubnet24: F.trim("", "exit_subnet24", "subnet24"),
  countryCode: F.upper(""),
  regionName: F.trim(""),
  city: F.trim(""),
  timezone: F.trim("", "timezone", "time_zone"),
  asn: F.trim(""),
  asOrg: F.trim(""),
  ipType: F.lower("unknown"),
  matchStatus: F.lower("unknown"),
  matchDetail: F.trim(""),
};

export function normalizeProxyEgressProfile(raw) {
  if (!isPlainObject(raw)) return null;
  const res = normalizeRecord(raw, EGRESS_SCHEMA);
  const meaningful = Boolean(
    res.exitIp || res.countryCode || res.regionName || res.city || res.timezone || res.asn || res.asOrg ||
      (res.ipType && res.ipType !== "unknown") || (res.matchStatus && res.matchStatus !== "unknown"),
  );
  return meaningful ? res : null;
}

export function normalizeAccountRole(value) {
  return String(value || "").trim().toLowerCase() === "member" ? "member" : "primary";
}

const ACCOUNT_SCHEMA = {
  id: F.raw(undefined),
  healthBucket: F.lower(""),
  riskState: F.lower("", "risk_state", "riskState"),
  riskReasonCode: F.trim("", "risk_reason_code", "riskReasonCode"),
  riskReasonDetail: F.trim("", "risk_reason_detail", "riskReasonDetail"),
  accountLocked: (src, out) => {
    const raw = firstDefined(src, "account_locked", "accountLocked", "AccountLocked");
    if (typeof raw === "boolean") return raw;
    return out.riskState === "frozen_locked" || out.healthBucket === "locked";
  },
  credentialExpiresAt: F.isoDate(null),
  autoLoginEnabled: (src) => {
    const top = firstDefined(src, "auto_login_enabled", "autoLoginEnabled", "AutoLoginEnabled", "automatic_login_enabled", "automaticLoginEnabled");
    if (typeof top === "boolean") return top;
    const nested = firstDefined(src, "auto_login", "autoLogin", "AutoLogin");
    const nestedVal = nested && typeof nested === "object" ? firstDefined(nested, "enabled", "Enabled") : undefined;
    if (typeof nestedVal === "boolean") return nestedVal;
    const hme = firstDefined(src, "hme_connection", "hmeConnection", "HMEConnection");
    const hmeVal = hme && typeof hme === "object" ? firstDefined(hme, "auto_connect_capable", "autoConnectCapable") : undefined;
    return typeof hmeVal === "boolean" ? hmeVal : null;
  },
  nextRetryAt: F.isoDate(null, "next_retry_at", "next_attempt_at", "backoff_until"),
  hmeNextRetryAt: (src) => {
    const hme = firstDefined(src, "hme_connection", "hmeConnection", "HMEConnection");
    return (hme && typeof hme === "object" ? firstDefined(hme, "next_retry_at", "nextRetryAt", "NextRetryAt") : null) || null;
  },
  retryAfterSeconds: F.int(0),
  capabilityFocus: F.fn((v) => normalizeCapabilityFocus(v)),
  name: F.str(""),
  email: F.str(""),
  appleLoginId: F.str(""),
  accountRole: F.fn(normalizeAccountRole),
  marketCode: F.upper(""),
  marketLabel: F.trim(""),
  region: F.lower(""),
  regionLabel: F.trim(""),
  familyMembershipStatus: F.lower(""),
  familyGroupKey: F.trim(""),
  familyOrganizerAccountId: F.fn((v) => Number(v) || 0),
  familyOrganizerEmail: F.trim(""),
  familyMembersCount: F.fn((v) => Number(v) || 0),
  nativeSessionStatus: F.lower(""),
  nativeAuthenticated: (src) => {
    const raw = firstDefined(src, "native_authenticated", "nativeAuthenticated");
    if (typeof raw === "boolean") return raw;
    const status = String(firstDefined(src, "native_session_status", "nativeSessionStatus") || "").trim().toLowerCase();
    return status ? status === "authenticated" : undefined;
  },
  hasSavedPassword: F.bool(false),
  mailboxType: F.nonEmpty("icloud", "mailbox_type", "account_type", "provider"),
  receiveMode: F.fn((v, _src, out) => v || (String(out.mailboxType).trim().toLowerCase() === "custom" ? "imap" : "apple_native")),
  receiverId: F.posIntOrNull(),
  provider: F.nonEmpty("icloud", "provider", "mailbox_type"),
  emailSuffix: F.str(""),
  imapHost: (src) => normalizeIMAPEndpoint(firstDefined(src, "imap_host", "imapHost", "IMAPHost"), firstDefined(src, "imap_port", "imapPort", "IMAPPort")).host,
  imapPort: (src) => normalizeIMAPEndpoint(firstDefined(src, "imap_host", "imapHost", "IMAPHost"), firstDefined(src, "imap_port", "imapPort", "IMAPPort")).port,
  imapUsername: F.str(""),
  proxy: (src) => {
    const p = firstDefined(src, "proxy", "Proxy") || {};
    return normalizeRecord(p, { enabled: F.bool(false), configured: F.bool(false), upstreamConfigured: F.bool(false) });
  },
  enabled: F.bool(false),
  mailTransport: F.fn(
    (v, _src, out) => normalizeMailTransportValue(v, String(out.mailboxType).trim().toLowerCase() === "custom" ? "imap" : "apple_native"),
    "mail_transport",
    "receive_mode",
  ),
  lastSyncStatus: F.nonEmpty("pending"),
  lastSyncError: F.str(""),
  lastSyncErrorLog: F.fn((v, _src, out) => (v === undefined ? out.lastSyncError : v || "")),
  lastSyncedAt: F.isoDate(null),
  hmeDirectorySynced: F.bool(false),
  hmeDirectorySyncedAt: F.isoDate(null),
  syncProgress: F.fn((v) => normalizeSyncProgress(v)),
  aliasCount: F.fn((v) => Number(v) || 0),
  disabledAliasCount: F.int(0),
  createdAt: F.isoDate(null),
  updatedAt: F.isoDate(null),
  warmup: F.fn((v) => normalizeAccountWarmup(v)),
  egressProfile: F.fn((v) => normalizeProxyEgressProfile(v)),
};

export function normalizeAccount(raw = {}) {
  return normalizeRecord(raw, ACCOUNT_SCHEMA);
}

export function normalizeAliasCountSummary(raw, fallbackTotal = null) {
  if (!isPlainObject(raw)) return null;
  const activeRaw = firstDefined(raw, "active_total", "activeTotal", "ActiveTotal");
  const disabledRaw = firstDefined(raw, "disabled_total", "disabledTotal", "DisabledTotal");
  const allRaw = firstDefined(raw, "all_total", "allTotal", "AllTotal");
  if (activeRaw === undefined && disabledRaw === undefined && allRaw === undefined) return null;
  const disabledTotal = integerAtLeast(disabledRaw, 0, 0);
  const allFallback = fallbackTotal !== null && fallbackTotal !== undefined ? integerAtLeast(fallbackTotal, 0, 0) : 0;
  const activeTotal =
    activeRaw !== undefined
      ? integerAtLeast(activeRaw, 0, 0)
      : Math.max(0, integerAtLeast(allRaw, 0, allFallback) - disabledTotal);
  const allTotal =
    allRaw !== undefined
      ? integerAtLeast(allRaw, 0, activeTotal + disabledTotal)
      : Math.max(activeTotal + disabledTotal, allFallback);
  return { activeTotal, disabledTotal, allTotal };
}

const ALIAS_SCHEMA = {
  id: F.raw(undefined),
  accountId: F.raw(undefined),
  accountEmail: F.str(""),
  accountReceiveMode: F.nonEmpty("imap"),
  accountReceiverId: F.posIntOrNull(),
  address: F.str(""),
  label: F.str(""),
  groupId: F.posIntOrNull(),
  groupName: F.str(""),
  apiKey: F.str(""),
  apiKeyPrefix: F.str(""),
  imapPassword: F.str(""),
  clientId: F.str(""),
  refreshToken: F.str(""),
  otpUrlPath: F.str(""),
  inboxSharePath: F.str(""),
  directLinkPath: F.str("", "direct_link_path", "legacy_direct_link_path", "LegacyDirectLink"),
  legacyDirectLinkPath: F.str("", "legacy_direct_link_path", "LegacyDirectLink", "direct_link_path"),
  credentialMode: F.str(""),
  credentialVersion: F.fn((v) => Number(v) || 0),
  summaryOnly: F.bool(false),
  hasApiKey: F.fn((v, _src, out) => Boolean(v ?? (out.apiKey || out.apiKeyPrefix))),
  hasImapPassword: F.fn((v, _src, out) => Boolean(v ?? (out.imapPassword || out.credentialMode === "v2"))),
  hasOauthCredentials: F.fn((v, _src, out) => Boolean(v ?? (out.clientId || out.credentialMode === "v2"))),
  hasOtpLink: F.fn((v, _src, out) => Boolean(v ?? (out.otpUrlPath || out.apiKeyPrefix))),
  hasInboxShareLink: F.fn((v, _src, out) => Boolean(v ?? (out.inboxSharePath || out.apiKeyPrefix))),
  hasLegacyDirectLink: F.fn((v, _src, out) => Boolean(v ?? (out.directLinkPath || out.legacyDirectLinkPath))),
  canRevealCredentials: F.fn(parseNullableAliasBool),
  enabled: F.bool(false),
  configuredEnabled: F.fn((v, _src, out) => Boolean(v ?? out.enabled)),
  accountEnabled: F.fn(parseNullableAliasBool),
  poolState: F.lower("", "pool_state", "pool_status"),
  poolStatusLabel: F.trim(""),
  poolStatusLabelEn: F.trim(""),
  inPool: F.fn((v, _src, out) =>
    v !== undefined && v !== null ? Boolean(v) : Boolean(out.poolState || out.poolStatusLabel || out.poolStatusLabelEn),
  ),
  poolAssignable: F.fn((v) => (v === undefined || v === null ? null : Boolean(v))),
  poolPaused: F.bool(false),
  lastSyncStatus: F.nonEmpty("pending"),
  lastSyncError: F.str(""),
  lastSyncErrorLog: F.fn((v, _src, out) => (v === undefined ? out.lastSyncError : v || "")),
  lastSyncedAt: F.isoDate(null),
  lastAccessedAt: F.isoDate(null),
  latestReceivedAt: F.isoDate(null),
};

export function normalizeAlias(raw = {}) {
  return normalizeRecord(raw, ALIAS_SCHEMA);
}

const APPLE_SESSION_SCHEMA = {
  status: F.fn(
    (v, src) => v || (firstDefined(src, "authenticated", "Authenticated") ? "authenticated" : ""),
    "status",
    "auth_state",
  ),
  appleId: F.str(""),
  region: F.nonEmpty("global"),
  authenticatedAt: F.isoDate(null),
  expiresAt: F.isoDate(null),
  health: F.str(""),
  lastRefreshedAt: F.isoDate(null),
  nextRefreshAt: F.isoDate(null),
  nextRetryAt: F.isoDate(null),
  refreshFailures: F.fn((v) => Number(v || 0)),
};

export function normalizeAppleSession(raw) {
  if (!raw || typeof raw !== "object") return null;
  return normalizeRecord(raw, APPLE_SESSION_SCHEMA);
}

const AUTO_CREATION_SCHEMA = {
  enabled: F.bool(false),
  status: F.str(""),
  nextRunAt: F.isoDate(null),
  plannedTimes: F.strArr(),
  plannedAt: F.fn((v, _src, out) => v || out.plannedTimes[0] || null),
  recentCreatedCount: F.fn(safeNonNegIntOrNull),
  todayCreatedCount: F.fn(safeNonNegIntOrNull),
  recentCreatedSince: F.isoDate(null),
  todayCreatedSince: F.isoDate(null),
  lastAttemptedAt: F.isoDate(null),
  lastCreatedAt: F.isoDate(null),
  lastAliasAddress: F.str(""),
  lastError: F.str(""),
  hourlyLimit: F.posIntOrNull("hourly_limit"),
  dailyLimit: F.posIntOrNull("daily_limit"),
  accountHourlyLimit: F.posIntOrNull("account_hourly_limit"),
  webHourlyLimit: F.posIntOrNull("web_hourly_limit"),
  minIntervalSeconds: F.posIntOrNull("min_interval_seconds"),
  policyTier: F.trim("", "policy_tier"),
  policyReason: F.trim("", "policy_reason"),
  policyRecoverAt: F.isoDate(null, "policy_recover_at"),
};

export function normalizeAutoCreation(raw = {}) {
  return normalizeRecord(raw, AUTO_CREATION_SCHEMA);
}

const AUDIT_LOG_SCHEMA = {
  id: F.raw(undefined),
  adminId: F.fn((v) => {
    const n = Number(v);
    return v !== null && v !== undefined && Number.isInteger(n) && n > 0 ? n : null;
  }),
  username: F.str(""),
  action: F.str(""),
  resourceType: F.str(""),
  resourceId: F.str(""),
  result: F.str(""),
  detail: F.str(""),
  reason: F.str(""),
  isProbe: F.bool(false),
  requestId: F.str(""),
  summary: F.trim(""),
  summary_en: F.trim("", "summary_en", "summaryEn", "SummaryEn"),
  actionLabel: F.trim(""),
  actionLabelEn: F.trim(""),
  createdAt: F.isoDate(null),
};

export function normalizeAuditLog(raw = {}) {
  return normalizeRecord(raw, AUDIT_LOG_SCHEMA);
}

const MAIL_GROUP_SCHEMA = {
  id: F.raw(undefined),
  name: F.str(""),
  aliasCount: F.fn((v) => Number(v) || 0),
  createdAt: F.isoDate(null),
  updatedAt: F.isoDate(null),
  warmup: F.fn((v) => normalizeAccountWarmup(v)),
  egressProfile: F.fn((v) => normalizeProxyEgressProfile(v)),
};

export function normalizeMailGroup(raw = {}) {
  return normalizeRecord(raw, MAIL_GROUP_SCHEMA);
}

const ALIAS_DELETION_RESULT_SCHEMA = {
  id: F.raw(undefined),
  address: F.str(""),
  deleted: F.exactTrue(),
  code: F.str(""),
  message: F.str(""),
  localRetained: F.exactTrue(),
};

export function normalizeAliasDeletionJob(raw) {
  if (raw === null) return null;
  if (!isPlainObject(raw)) {
    throw Object.assign(
      new Error(tt("任务查询响应异常，删除结果待确认。", "Unexpected job status response; deletion result needs confirmation.")),
      { code: "INVALID_RESPONSE" },
    );
  }
  const job = isPlainObject(raw.job) ? raw.job : raw;
  const rawResults = listFrom(job, "results", "items");
  const failed = safeNonNegIntOrNull(firstDefined(job, "failed", "Failed"));
  const rawDeferred = safeNonNegIntOrNull(firstDefined(job, "deferred", "Deferred"));
  return normalizeRecord(job, {
    jobId: F.str(""),
    status: F.str(""),
    requested: F.fn(safeNonNegIntOrNull),
    processed: F.fn(safeNonNegIntOrNull),
    deleted: F.fn(safeNonNegIntOrNull),
    failed: () => failed,
    deferred: () => (rawDeferred !== null && failed !== null && rawDeferred <= failed ? rawDeferred : 0),
    waits: F.fn((v) => (Array.isArray(v) ? v.map(normalizeAliasDeletionWait).filter(Boolean) : [])),
    results: () => rawResults.map((item) => normalizeRecord(item, ALIAS_DELETION_RESULT_SCHEMA)),
    requestId: F.str(""),
    createdAt: F.isoDate(null),
    updatedAt: F.isoDate(null),
  });
}

export * from "./nativeFamilyNormalizers.js";
export * from "./deviceAndStoreNormalizers.js";
