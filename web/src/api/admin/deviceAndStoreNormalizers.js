import { firstDefined, listFrom } from "../helpers.js";
import { isPlainObject } from "../../utils/coerce.js";
import { F, normalizeRecord } from "./schema.js";
import { normalizeUnifiedVerificationMeta } from "./shared.js";
import { normalizeFamilySnapshot } from "./nativeFamilyNormalizers.js";
import { normalizeFamilyCapabilities } from "../../components/family/familyCapabilities.js";

const STORE_BALANCE_SCHEMA = {
  balanceDisplay: F.str(""),
  balanceKnown: F.bool(false),
  balanceObservedAt: F.isoDate(null),
};

const STORE_SESSION_SCHEMA = {
  status: F.nonEmpty("not_configured"),
  ...STORE_BALANCE_SCHEMA,
  storeFront: F.str(""),
  currency: F.str(""),
  pod: F.str(""),
  guidMasked: F.str(""),
  updatedAt: F.isoDate(null),
  lastErrorCode: F.str(""),
  lastErrorMessage: F.str(""),
};

export function normalizeStoreSession(raw = {}) {
  return normalizeRecord(raw, STORE_SESSION_SCHEMA);
}

const ICLOUD_PLUS_PLAN_SCHEMA = {
  id: F.str("", "id", "offer_name"),
  bytes: F.int(0),
  priceMinor: F.int(0, "price_minor", "price"),
  priceDisplay: F.str(""),
  currency: F.str(""),
  period: F.nonEmpty("month"),
  available: F.bool(false),
  supportedForPurchase: F.bool(false),
};

export function normalizeICloudPlusPlan(raw = {}) {
  return normalizeRecord(raw, ICLOUD_PLUS_PLAN_SCHEMA);
}

const PURCHASE_ATTEMPT_SCHEMA = {
  idempotencyKey: F.str(""),
  action: F.str(""),
  offerName: F.str(""),
  currency: F.str(""),
  priceMinor: F.int(0),
  state: F.str(""),
  subscriptionId: F.str(""),
  quotaVerified: F.bool(false),
  errorCode: F.str(""),
  errorMessage: F.str(""),
  createdAt: F.isoDate(null),
  updatedAt: F.isoDate(null),
};

export function normalizePurchaseAttempt(raw = {}) {
  return normalizeRecord(raw, PURCHASE_ATTEMPT_SCHEMA);
}

const STORAGE_SCHEMA = {
  available: F.bool(false),
  totalBytes: F.int(0),
  usedBytes: F.int(0),
  availableBytes: F.int(0),
  paidBytes: F.int(0),
  overQuota: F.bool(false),
  planEndpointAvailable: F.bool(false),
  error: F.str(""),
};

const GIFT_CARD_HINT_RE = /^\*{4}[A-Z0-9]{4}$/i;
const GIFT_CARD_STATES = new Set(["pending", "completed", "failed", "rejected", "confirmation_required"]);

export function normalizeICloudPlusOverview(raw = {}) {
  const source = isPlainObject(raw) ? raw : {};
  const storageRaw = firstDefined(source, "storage", "Storage") || {};
  const plansRaw = firstDefined(source, "plans", "Plans") || {};
  const subRaw = firstDefined(source, "subscription", "Subscription") || {};
  const billingStatus = String(
    firstDefined(subRaw, "billing_status", "billingStatus", "BillingStatus", "subscription_status", "subscriptionStatus", "SubscriptionStatus", "status", "Status") ??
      firstDefined(source, "billing_status", "billingStatus", "subscription_status", "subscriptionStatus") ??
      "",
  ).trim();
  const nextBillingAt = String(
    firstDefined(subRaw, "next_billing_at", "nextBillingAt", "NextBillingAt", "renews_at", "renewsAt", "RenewsAt", "expires_at", "expiresAt", "ExpiresAt", "expiration_date", "expirationDate", "ExpirationDate") ??
      firstDefined(source, "next_billing_at", "nextBillingAt", "renews_at", "renewsAt", "expires_at", "expiresAt") ??
      "",
  ).trim();
  const rawActions = firstDefined(source, "available_actions", "availableActions", "AvailableActions");
  const storeSession = normalizeStoreSession(firstDefined(source, "store_session", "storeSession", "StoreSession"));
  const connected = storeSession.status === "authenticated";
  const balance = connected
    ? normalizeRecord(source, STORE_BALANCE_SCHEMA, { fallback: storeSession })
    : normalizeRecord({}, STORE_BALANCE_SCHEMA);

  const subscription = normalizeRecord(subRaw, {
    checked: F.bool(false),
    present: F.bool(false),
    isBundle: F.bool(false),
    autoRenewEnabled: F.bool(false),
    cancellable: F.fn((v, _s, out) => Boolean(v ?? (out.present && !out.isBundle && out.autoRenewEnabled))),
    subscriptionId: F.str(""),
    storageAmount: F.str(""),
    storageUsage: F.str(""),
    displayName: F.str(""),
    paidPrice: F.str(""),
    expirationDate: F.str(""),
    billingStatus: () => billingStatus,
    billing_status: () => billingStatus,
    nextBillingAt: () => nextBillingAt,
    next_billing_at: () => nextBillingAt,
    autoRenewKnown: F.exactTrue(),
    protocol: F.str(""),
    nextRenewalTier: F.str(""),
    resumable50gb: F.bool(false, "resumable_50gb", "resumable50gb", "Resumable50GB"),
    downgradeBlockedReason: F.str(""),
    error: F.str(""),
  });

  return normalizeRecord(source, {
    nativeAuthenticated: F.bool(false),
    storage: () => normalizeRecord(storageRaw, STORAGE_SCHEMA),
    plans: () =>
      normalizeRecord(plansRaw, {
        currentBytes: F.int(0),
        currency: F.str(""),
        items: F.arr(normalizeICloudPlusPlan),
        error: F.str(""),
      }),
    storeSession: () => (connected ? storeSession : { ...storeSession, ...balance }),
    balanceDisplay: () => balance.balanceDisplay,
    balanceKnown: () => balance.balanceKnown,
    balanceObservedAt: () => balance.balanceObservedAt,
    subscription: () => subscription,
    hasServerAvailableActions: () => Array.isArray(rawActions),
    availableActions: () => (Array.isArray(rawActions) ? rawActions.map(String) : []),
    storefrontRegion: F.str(""),
    storefrontCurrency: F.str(""),
    cached: F.bool(false),
    observedAt: F.isoDate(null),
    effectiveTier: F.str(""),
    effectiveSource: F.str(""),
    billingStatus: () => billingStatus,
    billingStatusEn: F.trim(""),
    nextBillingAt: () => nextBillingAt,
    billingDayLabel: F.trim(""),
    billingDayLabelEn: F.trim(""),
    poolQuotaRelation: F.trim(""),
    poolQuotaRelationEn: F.trim(""),
    familySnapshot: F.fn((v) => (v ? normalizeFamilySnapshot(v) : null)),
    accountRole: F.lower(""),
    capabilities: F.fn((v) => normalizeFamilyCapabilities(v)),
    giftCardHistory: () =>
      (Array.isArray(source.gift_card_history) ? source.gift_card_history : [])
        .filter((row) => typeof row?.code_hint === "string" && GIFT_CARD_HINT_RE.test(row.code_hint))
        .slice(0, 5)
        .map((row) => ({
          hint: row.code_hint,
          state: GIFT_CARD_STATES.has(row.state) ? row.state : "unknown",
          updatedAt:
            typeof row.updated_at === "string" && Number.isFinite(Date.parse(row.updated_at))
              ? new Date(row.updated_at).toISOString()
              : "",
        })),
    recentAttempts: F.arr(normalizePurchaseAttempt),
  });
}

const GIFT_CARD_PREPARE_SCHEMA = {
  idempotencyKey: F.str(""),
  codeHint: F.str(""),
  state: F.str(""),
  submitUrl: F.str(""),
  accountEmail: F.str(""),
  balanceDisplay: F.str(""),
  currency: F.str(""),
  expiresAt: F.str(""),
};

export function normalizeGiftCardPrepare(raw = {}) {
  return normalizeRecord(raw, GIFT_CARD_PREPARE_SCHEMA);
}

const GIFT_CARD_REDEEM_SCHEMA = {
  idempotencyKey: F.str(""),
  codeHint: F.str(""),
  state: F.str(""),
  errorCode: F.str(""),
  creditDisplay: F.str(""),
  balanceDisplay: F.str(""),
  currency: F.str(""),
  consumedAt: F.isoDate(null),
  updatedAt: F.str(""),
};

export function normalizeGiftCardRedeem(raw = {}) {
  return normalizeRecord(raw, GIFT_CARD_REDEEM_SCHEMA);
}

const APS_EVENT_SCHEMA = {
  txnid: F.str("", "txnid", "txn_id"),
  command: F.int(0),
  circleStep: F.int(0),
  accountIdMasked: F.str(""),
  title: F.str(""),
  body: F.str(""),
  receivedAt: F.isoDate(null),
  respondedAction: F.str(""),
  selfInitiated: F.bool(false),
};

export function normalizeAPSEvent(raw = {}) {
  return normalizeRecord(raw, APS_EVENT_SCHEMA);
}

function fallbackDeviceFingerprint(id) {
  const clean = String(id || "").trim();
  if (!clean || clean === "local-virtual-mac") return "";
  let hash = 0x811c9dc5;
  for (let i = 0; i < clean.length; i += 1) {
    hash ^= clean.charCodeAt(i);
    hash = Math.imul(hash, 0x01000193) >>> 0;
  }
  return (hash & 0xffffff).toString(16).toUpperCase().padStart(6, "0");
}

const TRUSTED_DEVICE_SCHEMA = {
  id: F.trim(""),
  name: F.str(""),
  modelName: F.str(""),
  deviceClass: F.trim(""),
  iconUrl: F.trim(""),
  osVersion: F.trim(""),
  osDisplay: F.trim("").dual(),
  lastUpdated: F.trim(""),
  deviceFingerprint: F.fn((v, _src, out) => String(v || "").trim().toUpperCase() || fallbackDeviceFingerprint(out.id)),
  currentDevice: F.bool(false),
  serialSuffix: F.str(""),
  isTrustedDevice: F.bool(false),
  supportsVerificationCodes: F.bool(false),
};

export function normalizeTrustedDeviceItem(raw = {}) {
  return normalizeRecord(raw, TRUSTED_DEVICE_SCHEMA);
}

const APS_STATUS_SCHEMA = {
  configured: F.bool(false),
  sidecarConfigured: F.bool(false),
  enabled: F.bool(false),
  connectionState: F.nonEmpty("disconnected"),
  certSubject: F.str(""),
  certNotAfter: F.isoDate(null),
  pushTokenFingerprint: F.str(""),
  deviceRegistered: F.bool(false),
  deviceName: F.str(""),
  devicePresetId: F.str(""),
  deviceDisplayName: F.str(""),
  deviceModel: F.str("", "device_model", "model_identifier"),
  deviceOsVersion: F.str("", "device_os_version", "os_version"),
  deviceOsDisplay: F.trim("", "device_os_display", "os_display"),
  deviceOsBuild: F.str("", "device_os_build", "os_build"),
  deviceSerialSuffix: F.str("", "device_serial_suffix", "serial_suffix"),
  deviceIdHash: F.str(""),
  hasNativeDevice: F.fn((v, _src, out) => Boolean(v ?? Boolean(out.configured || out.devicePresetId || out.deviceIdHash))),
  apsVerified: F.bool(false),
  gsaInitVerified: F.bool(false),
  replaceRequiresConfirm: F.fn((v, _src, out) => Boolean(v ?? Boolean(out.configured || out.deviceRegistered))),
  lastRegisteredAt: F.isoDate(null),
  lastConnectedAt: F.isoDate(null),
  lastErrorMessage: F.str(""),
  pendingEvents: F.arr(normalizeAPSEvent),
  devices: F.arr(normalizeTrustedDeviceItem, "devices", "cached_devices"),
  currentDeviceVisible: F.bool(false),
  devicesSyncedAt: F.isoDate(null),
};

export function normalizeAPSStatus(raw = {}) {
  return normalizeRecord(raw, APS_STATUS_SCHEMA);
}

const KEEPALIVE_ACTIVE_STATUSES = new Set(["active", "enabled", "healthy", "ok", "running", "ready", "renewed", "succeeded"]);
const KEEPALIVE_DISABLED_STATUSES = new Set(["disabled", "off", "none", "not_configured"]);
const KEEPALIVE_INACTIVE_STATUSES = new Set([
  "failed", "error", "stopped", "expired", "revoked", "backoff", "retry_backoff", "retry_wait",
  "degraded", "unauthenticated", "not_authenticated", "action_required", "login_required", "unknown",
]);

export function normalizeWebKeepaliveMeta(raw = {}) {
  const src = isPlainObject(raw) ? raw : {};
  const nested = firstDefined(src, "web_session_keepalive", "webSessionKeepalive", "web_keepalive", "webKeepalive") || {};
  const sub = isPlainObject(nested) ? nested : {};
  const ch = firstDefined(src, "channels", "Channels") || {};
  const accCh = firstDefined(ch, "apple_account", "appleAccount") || {};
  const webCh = firstDefined(ch, "icloud_web", "icloudWeb") || {};

  const rawEnabled =
    firstDefined(src, "web_keepalive_enabled", "webKeepaliveEnabled", "WebKeepaliveEnabled", "enabled", "Enabled") ??
    firstDefined(sub, "enabled", "Enabled", "web_keepalive_enabled", "webKeepaliveEnabled") ??
    firstDefined(accCh, "web_keepalive_enabled", "webKeepaliveEnabled", "keepalive_enabled") ??
    firstDefined(webCh, "web_keepalive_enabled", "webKeepaliveEnabled", "keepalive_enabled");

  const status = String(
    firstDefined(src, "web_keepalive_status", "webKeepaliveStatus", "WebKeepaliveStatus") ??
      firstDefined(sub, "status", "Status", "web_keepalive_status", "webKeepaliveStatus") ??
      firstDefined(accCh, "web_keepalive_status", "webKeepaliveStatus") ??
      firstDefined(webCh, "web_keepalive_status", "webKeepaliveStatus") ??
      (typeof nested === "string" ? nested : "") ??
      "",
  ).trim();

  const lastAt =
    firstDefined(src, "last_web_keepalive_at", "lastWebKeepaliveAt", "LastWebKeepaliveAt", "last_keepalive_at", "lastKeepaliveAt") ??
    firstDefined(sub, "last_web_keepalive_at", "lastWebKeepaliveAt", "last_keepalive_at", "lastKeepaliveAt", "last_renewed_at", "lastRenewedAt", "last_at", "lastAt") ??
    firstDefined(accCh, "last_web_keepalive_at", "lastWebKeepaliveAt") ??
    firstDefined(webCh, "last_web_keepalive_at", "lastWebKeepaliveAt") ??
    null;

  const rawViaDevice =
    firstDefined(src, "web_keepalive_via_device", "webKeepaliveViaDevice", "WebKeepaliveViaDevice", "via_device", "viaDevice") ??
    firstDefined(sub, "via_device", "viaDevice", "web_keepalive_via_device", "webKeepaliveViaDevice");

  const nextAt =
    firstDefined(src, "next_web_keepalive_at", "nextWebKeepaliveAt", "NextWebKeepaliveAt", "next_keepalive_at", "nextKeepaliveAt") ??
    firstDefined(sub, "next_web_keepalive_at", "nextWebKeepaliveAt", "next_keepalive_at", "nextKeepaliveAt", "next_refresh_at", "nextRefreshAt", "next_at", "nextAt") ??
    firstDefined(accCh, "next_refresh_at", "nextRefreshAt", "next_keepalive_at", "nextKeepaliveAt") ??
    firstDefined(webCh, "next_refresh_at", "nextRefreshAt", "next_keepalive_at", "nextKeepaliveAt") ??
    null;

  const normStatus = status.toLowerCase();
  const statusActive = KEEPALIVE_ACTIVE_STATUSES.has(normStatus);
  const statusDisabled = KEEPALIVE_DISABLED_STATUSES.has(normStatus);
  const statusInactive = KEEPALIVE_INACTIVE_STATUSES.has(normStatus);
  const enabled =
    rawEnabled !== undefined && rawEnabled !== null
      ? Boolean(rawEnabled)
      : statusActive || (Boolean(lastAt) && !statusDisabled && !statusInactive);
  const active = Boolean(!statusDisabled && !statusInactive && (statusActive || (enabled && (!normStatus || Boolean(lastAt)))));

  return {
    enabled,
    status,
    viaDevice: rawViaDevice !== undefined && rawViaDevice !== null ? Boolean(rawViaDevice) : undefined,
    lastAt: lastAt ? String(lastAt) : null,
    nextAt: nextAt ? String(nextAt) : null,
    active,
  };
}

export function normalizeHMEConnection(raw = {}) {
  const src = isPlainObject(raw) ? raw : {};
  const ops = firstDefined(src, "operations", "Operations") || {};
  const ch = firstDefined(src, "channels", "Channels") || {};
  const nativeCh = firstDefined(ch, "apple_native", "appleNative") || {};
  const accCh = firstDefined(ch, "apple_account", "appleAccount") || {};
  const webCh = firstDefined(ch, "icloud_web", "icloudWeb") || {};
  const webKeepalive = normalizeWebKeepaliveMeta(src);

  return normalizeRecord(src, {
    accountId: F.raw(null),
    state: F.nonEmpty("not_configured"),
    resolvedRegion: F.str(""),
    localDeviceReady: F.bool(false),
    autoConnectCapable: F.bool(false),
    nextRetryAt: F.isoDate(null),
    webKeepalive: () => webKeepalive,
    webKeepaliveEnabled: () => webKeepalive.enabled,
    webKeepaliveStatus: () => webKeepalive.status,
    webKeepaliveViaDevice: () => webKeepalive.viaDevice,
    lastWebKeepaliveAt: () => webKeepalive.lastAt,
    nextWebKeepaliveAt: () => webKeepalive.nextAt,
    operations: () =>
      normalizeRecord(ops, { sync: F.bool(false), create: F.bool(false), manage: F.bool(false), webmail: F.bool(false) }),
    channels: () => ({
      appleNative: { status: String(firstDefined(nativeCh, "status", "Status") || "not_configured") },
      appleAccount: normalizeRecord(accCh, {
        status: F.nonEmpty("login_required"),
        statusExplicit: (s) => Boolean(firstDefined(s, "status", "Status")),
        region: F.str(""),
        health: F.str(""),
        lastRefreshedAt: F.isoDate(null),
        nextRefreshAt: F.isoDate(null),
      }),
      icloudWeb: normalizeRecord(webCh, {
        status: F.nonEmpty("login_required"),
        statusExplicit: (s) => Boolean(firstDefined(s, "status", "Status")),
        region: F.str(""),
        authenticatedAt: F.isoDate(null),
      }),
    }),
    requiredAction: F.objOrNull((reqAct) => normalizeRecord(reqAct, { code: F.str(""), message: F.str("") })),
  });
}

const CAPABILITY_ITEM_SCHEMA = {
  status: F.nonEmpty("not_configured"),
  lastSuccessAt: F.isoDate(null),
  lastErrorCode: F.str(""),
  lastErrorMessage: F.str(""),
  nextRetryAt: F.isoDate(null, "next_retry_at", "next_attempt_at", "backoff_until"),
  retryAfterSeconds: F.int(0),
};

const REPAIR_STEP_SCHEMA = {
  id: F.str(""),
  capability: F.str(""),
  severity: F.nonEmpty("info"),
  title: F.str(""),
  description: F.str(""),
  actionKey: F.str(""),
  restores: F.fn((v) => (Array.isArray(v) ? v.map(String) : [])),
};

export function normalizeAccountReadiness(raw = {}) {
  const src = isPlainObject(raw) ? raw : {};
  const rawCaps = firstDefined(src, "capabilities", "Capabilities");
  const capabilities = {};
  if (isPlainObject(rawCaps)) {
    for (const [k, v] of Object.entries(rawCaps)) {
      capabilities[k] = normalizeRecord(v, CAPABILITY_ITEM_SCHEMA);
    }
  }
  const repairRaw = listFrom(src, "repair_plan", "repairPlan", "RepairPlan");
  return normalizeRecord(src, {
    accountId: F.raw(null),
    appleLoginId: F.str(""),
    receiveMode: F.nonEmpty("imap"),
    lifecycleState: F.nonEmpty("draft"),
    riskState: F.lower("", "risk_state", "riskState"),
    riskReasonCode: F.trim("", "risk_reason_code", "riskReasonCode"),
    riskReasonDetail: F.trim("", "risk_reason_detail", "riskReasonDetail"),
    accountLocked: (rawSrc, out) => {
      const explicit = firstDefined(rawSrc, "account_locked", "accountLocked", "AccountLocked");
      if (typeof explicit === "boolean") return explicit;
      return String(out.lifecycleState || "").trim().toLowerCase() === "locked" || out.riskState === "frozen_locked";
    },
    deviceGeneration: F.int(0),
    profileRevision: F.int(0),
    capabilities: () => capabilities,
    hmeConnection: F.objOrNull(normalizeHMEConnection),
    repairPlan: () => repairRaw.map((step) => normalizeRecord(step, REPAIR_STEP_SCHEMA)),
  });
}

const AUTH_CHALLENGE_SCHEMA = {
  challengeId: F.str(""),
  accountId: F.raw(null),
  accountName: F.str(""),
  appleLoginId: F.str(""),
  purpose: F.str(""),
  channel: F.str(""),
  status: F.nonEmpty("pending"),
  canUseLocalCode: F.bool(false),
  summary: F.obj(),
  verification: (_src, out) => normalizeUnifiedVerificationMeta(out.summary),
  expiresAt: F.isoDate(null),
  createdAt: F.isoDate(null),
  resolvedAt: F.isoDate(null),
};

export function normalizeAuthChallenge(raw = {}) {
  return normalizeRecord(raw, AUTH_CHALLENGE_SCHEMA);
}

export function normalizeAppleDevicePreset(raw) {
  const src = isPlainObject(raw) ? raw : {};
  const profile = isPlainObject(src.hardware_profile)
    ? src.hardware_profile
    : isPlainObject(src.hardwareProfile)
      ? src.hardwareProfile
      : {};
  return normalizeRecord(
    src,
    {
      presetId: F.str("", "preset_id", "id"),
      presetRevision: F.fn((v) => Number(v || 1)),
      platform: F.lower("macos"),
      releaseYear: F.fn((v) => Number(v || 2024)),
      displayLabel: F.str("", "display_name", "display_label", "label"),
      modelIdentifier: F.str(""),
      osVersion: F.str(""),
      osBuild: F.str(""),
      suggestedNames: F.strArr(),
      apsVerified: F.bool(false),
      gsaInitVerified: F.bool(false),
      verified: (_s, out) => Boolean(out.apsVerified && out.gsaInitVerified),
      verificationNote: F.str(""),
    },
    { fallback: profile },
  );
}

const APS_DEVICE_PREVIEW_SCHEMA = {
  presetId: F.str(""),
  presetRevision: F.fn((v) => Number(v || 1)),
  platform: F.lower("macos"),
  displayName: F.str(""),
  modelIdentifier: F.str(""),
  osVersion: F.str(""),
  osBuild: F.str(""),
  deviceName: F.str(""),
  serialNumber: F.str(""),
  serialSuffix: F.fn((v, _s, out) =>
    String(v || (out.serialNumber.length >= 4 ? out.serialNumber.slice(-4) : out.serialNumber)),
  ),
  identifierB64: F.str(""),
  deviceIdHash: F.str(""),
  apsVerified: F.bool(true),
  gsaInitVerified: F.bool(true),
  verified: (_s, out) => Boolean(out.apsVerified && out.gsaInitVerified),
};

export function normalizeAPSDevicePreview(raw = {}) {
  return normalizeRecord(raw, APS_DEVICE_PREVIEW_SCHEMA);
}
