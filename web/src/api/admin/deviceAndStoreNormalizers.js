import {
  firstDefined,
  integerAtLeast,
  listFrom,
} from "../helpers.js";
import { normalizeUnifiedVerificationMeta } from "./shared.js";
import { normalizeFamilySnapshot } from "./nativeFamilyNormalizers.js";
import { normalizeFamilyCapabilities } from "../../components/family/familyCapabilities.js";

export function normalizeStoreSession(raw = {}) {
  const source = raw && typeof raw === "object" && !Array.isArray(raw) ? raw : {};
  return {
    status: String(firstDefined(source, "status", "Status") || "not_configured"),
    storeFront: String(
      firstDefined(source, "store_front", "storeFront", "StoreFront") || "",
    ),
    currency: String(firstDefined(source, "currency", "Currency") || ""),
    pod: String(firstDefined(source, "pod", "Pod") || ""),
    guidMasked: String(
      firstDefined(source, "guid_masked", "guidMasked", "GUIDMasked") || "",
    ),
    updatedAt: firstDefined(source, "updated_at", "updatedAt", "UpdatedAt") || null,
    lastErrorCode: String(
      firstDefined(source, "last_error_code", "lastErrorCode", "LastErrorCode") || "",
    ),
    lastErrorMessage: String(
      firstDefined(source, "last_error_message", "lastErrorMessage", "LastErrorMessage") || "",
    ),
  };
}

export function normalizeICloudPlusPlan(raw = {}) {
  const source = raw && typeof raw === "object" && !Array.isArray(raw) ? raw : {};
  return {
    id: String(firstDefined(source, "id", "ID", "offer_name", "offerName") || ""),
    bytes: integerAtLeast(firstDefined(source, "bytes", "Bytes"), 0, 0),
    priceMinor: integerAtLeast(
      firstDefined(source, "price_minor", "priceMinor", "PriceMinor", "price", "Price"),
      0,
      0,
    ),
    priceDisplay: String(
      firstDefined(source, "price_display", "priceDisplay", "PriceDisplay") || "",
    ),
    currency: String(firstDefined(source, "currency", "Currency") || ""),
    period: String(firstDefined(source, "period", "Period") || "month"),
    available: Boolean(firstDefined(source, "available", "Available")),
    supportedForPurchase: Boolean(
      firstDefined(
        source,
        "supported_for_purchase",
        "supportedForPurchase",
        "SupportedForPurchase",
      ),
    ),
  };
}

export function normalizePurchaseAttempt(raw = {}) {
  const source = raw && typeof raw === "object" && !Array.isArray(raw) ? raw : {};
  return {
    idempotencyKey: String(
      firstDefined(source, "idempotency_key", "idempotencyKey", "IdempotencyKey") || "",
    ),
    action: String(firstDefined(source, "action", "Action") || ""),
    offerName: String(firstDefined(source, "offer_name", "offerName", "OfferName") || ""),
    currency: String(firstDefined(source, "currency", "Currency") || ""),
    priceMinor: integerAtLeast(
      firstDefined(source, "price_minor", "priceMinor", "PriceMinor"),
      0,
      0,
    ),
    state: String(firstDefined(source, "state", "State") || ""),
    subscriptionId: String(
      firstDefined(source, "subscription_id", "subscriptionId", "SubscriptionID") || "",
    ),
    quotaVerified: Boolean(
      firstDefined(source, "quota_verified", "quotaVerified", "QuotaVerified"),
    ),
    errorCode: String(firstDefined(source, "error_code", "errorCode", "ErrorCode") || ""),
    errorMessage: String(
      firstDefined(source, "error_message", "errorMessage", "ErrorMessage") || "",
    ),
    createdAt: firstDefined(source, "created_at", "createdAt", "CreatedAt") || null,
    updatedAt: firstDefined(source, "updated_at", "updatedAt", "UpdatedAt") || null,
  };
}

export function normalizeICloudPlusOverview(raw = {}) {
  const source = raw && typeof raw === "object" && !Array.isArray(raw) ? raw : {};
  const storageRaw = firstDefined(source, "storage", "Storage") || {};
  const plansRaw = firstDefined(source, "plans", "Plans") || {};
  const planItems = Array.isArray(firstDefined(plansRaw, "items", "Items"))
    ? firstDefined(plansRaw, "items", "Items")
    : [];
  const subRaw = firstDefined(source, "subscription", "Subscription") || {};
  const attemptsRaw = firstDefined(source, "recent_attempts", "recentAttempts", "RecentAttempts");
  const billingStatus = String(
    firstDefined(
      subRaw,
      "billing_status",
      "billingStatus",
      "BillingStatus",
      "subscription_status",
      "subscriptionStatus",
      "SubscriptionStatus",
      "status",
      "Status",
    ) ??
      firstDefined(
        source,
        "billing_status",
        "billingStatus",
        "subscription_status",
        "subscriptionStatus",
      ) ??
      "",
  ).trim();
  const nextBillingAt = String(
    firstDefined(
      subRaw,
      "next_billing_at",
      "nextBillingAt",
      "NextBillingAt",
      "renews_at",
      "renewsAt",
      "RenewsAt",
      "expires_at",
      "expiresAt",
      "ExpiresAt",
      "expiration_date",
      "expirationDate",
      "ExpirationDate",
    ) ??
      firstDefined(
        source,
        "next_billing_at",
        "nextBillingAt",
        "renews_at",
        "renewsAt",
        "expires_at",
        "expiresAt",
      ) ??
      "",
  ).trim();
  return {
    nativeAuthenticated: Boolean(
      firstDefined(source, "native_authenticated", "nativeAuthenticated", "NativeAuthenticated") ??
        false,
    ),
    storage: {
      available: Boolean(firstDefined(storageRaw, "available", "Available")),
      totalBytes: integerAtLeast(
        firstDefined(storageRaw, "total_bytes", "totalBytes", "TotalBytes"),
        0,
        0,
      ),
      usedBytes: integerAtLeast(
        firstDefined(storageRaw, "used_bytes", "usedBytes", "UsedBytes"),
        0,
        0,
      ),
      availableBytes: integerAtLeast(
        firstDefined(storageRaw, "available_bytes", "availableBytes", "AvailableBytes"),
        0,
        0,
      ),
      paidBytes: integerAtLeast(
        firstDefined(storageRaw, "paid_bytes", "paidBytes", "PaidBytes"),
        0,
        0,
      ),
      planEndpointAvailable: Boolean(
        firstDefined(
          storageRaw,
          "plan_endpoint_available",
          "planEndpointAvailable",
          "PlanEndpointAvailable",
        ),
      ),
      error: String(firstDefined(storageRaw, "error", "Error") || ""),
    },
    plans: {
      currentBytes: integerAtLeast(
        firstDefined(plansRaw, "current_bytes", "currentBytes", "CurrentBytes"),
        0,
        0,
      ),
      currency: String(firstDefined(plansRaw, "currency", "Currency") || ""),
      items: planItems.map(normalizeICloudPlusPlan),
      error: String(firstDefined(plansRaw, "error", "Error") || ""),
    },
    storeSession: normalizeStoreSession(
      firstDefined(source, "store_session", "storeSession", "StoreSession") || {},
    ),
    subscription: {
      checked: Boolean(firstDefined(subRaw, "checked", "Checked")),
      present: Boolean(firstDefined(subRaw, "present", "Present")),
      isBundle: Boolean(firstDefined(subRaw, "is_bundle", "isBundle", "IsBundle")),
      cancellable: Boolean(
        firstDefined(subRaw, "cancellable", "Cancellable") ??
          (Boolean(firstDefined(subRaw, "present", "Present")) &&
            !Boolean(firstDefined(subRaw, "is_bundle", "isBundle", "IsBundle")) &&
            Boolean(firstDefined(subRaw, "auto_renew_enabled", "autoRenewEnabled", "AutoRenewEnabled"))),
      ),
      subscriptionId: String(
        firstDefined(subRaw, "subscription_id", "subscriptionId", "SubscriptionID") || "",
      ),
      storageAmount: String(
        firstDefined(subRaw, "storage_amount", "storageAmount", "StorageAmount") || "",
      ),
      storageUsage: String(
        firstDefined(subRaw, "storage_usage", "storageUsage", "StorageUsage") || "",
      ),
      displayName: String(
        firstDefined(subRaw, "display_name", "displayName", "DisplayName") || "",
      ),
      paidPrice: String(firstDefined(subRaw, "paid_price", "paidPrice", "PaidPrice") || ""),
      expirationDate: String(
        firstDefined(subRaw, "expiration_date", "expirationDate", "ExpirationDate") || "",
      ),
      billingStatus,
      billing_status: billingStatus,
      nextBillingAt,
      next_billing_at: nextBillingAt,
      autoRenewKnown: firstDefined(subRaw, "auto_renew_known", "autoRenewKnown") === true,
      autoRenewEnabled: Boolean(
        firstDefined(subRaw, "auto_renew_enabled", "autoRenewEnabled", "AutoRenewEnabled"),
      ),
      protocol: String(firstDefined(subRaw, "protocol", "Protocol") || ""),
      nextRenewalTier: String(
        firstDefined(subRaw, "next_renewal_tier", "nextRenewalTier", "NextRenewalTier") || "",
      ),
      resumable50gb: Boolean(
        firstDefined(subRaw, "resumable_50gb", "resumable50gb", "Resumable50GB"),
      ),
      downgradeBlockedReason: String(
        firstDefined(
          subRaw,
          "downgrade_blocked_reason",
          "downgradeBlockedReason",
          "DowngradeBlockedReason",
        ) || "",
      ),
      error: String(firstDefined(subRaw, "error", "Error") || ""),
    },
    hasServerAvailableActions: Array.isArray(
      firstDefined(source, "available_actions", "availableActions", "AvailableActions"),
    ),
    availableActions: Array.isArray(
      firstDefined(source, "available_actions", "availableActions", "AvailableActions"),
    )
      ? firstDefined(source, "available_actions", "availableActions", "AvailableActions").map(
          String,
        )
      : [],
    storefrontRegion: String(
      firstDefined(source, "storefront_region", "storefrontRegion", "StorefrontRegion") || "",
    ),
    storefrontCurrency: String(
      firstDefined(
        source,
        "storefront_currency",
        "storefrontCurrency",
        "StorefrontCurrency",
      ) || "",
    ),
    cached: Boolean(firstDefined(source, "cached", "Cached")),
    observedAt: firstDefined(source, "observed_at", "observedAt", "ObservedAt") || null,
    effectiveTier: String(
      firstDefined(source, "effective_tier", "effectiveTier", "EffectiveTier") || "",
    ),
    effectiveSource: String(
      firstDefined(source, "effective_source", "effectiveSource", "EffectiveSource") || "",
    ),
    billingStatus,
    billingStatusEn: String(
      firstDefined(source, "billing_status_en", "billingStatusEn", "BillingStatusEN") || "",
    ).trim(),
    nextBillingAt,
    billingDayLabel: String(
      firstDefined(source, "billing_day_label", "billingDayLabel", "BillingDayLabel") || "",
    ).trim(),
    billingDayLabelEn: String(
      firstDefined(source, "billing_day_label_en", "billingDayLabelEn", "BillingDayLabelEN") || "",
    ).trim(),
    poolQuotaRelation: String(
      firstDefined(source, "pool_quota_relation", "poolQuotaRelation", "PoolQuotaRelation") || "",
    ).trim(),
    poolQuotaRelationEn: String(
      firstDefined(source, "pool_quota_relation_en", "poolQuotaRelationEn", "PoolQuotaRelationEN") || "",
    ).trim(),
    familySnapshot: firstDefined(source, "family_snapshot", "familySnapshot", "FamilySnapshot")
      ? normalizeFamilySnapshot(
          firstDefined(source, "family_snapshot", "familySnapshot", "FamilySnapshot"),
        )
      : null,
    accountRole: String(firstDefined(source, "account_role", "accountRole", "AccountRole") || "").trim().toLowerCase(),
    capabilities: normalizeFamilyCapabilities(firstDefined(source, "capabilities", "Capabilities")),
    giftCardHistory: (Array.isArray(source.gift_card_history) ? source.gift_card_history : [])
      .filter(row => typeof row?.code_hint === "string" && /^\*{4}[A-Z0-9]{4}$/i.test(row.code_hint))
      .slice(0, 5).map(row => ({
        hint: row.code_hint,
        state: ["pending", "completed", "failed", "rejected", "confirmation_required"].includes(row.state) ? row.state : "unknown",
        updatedAt: typeof row.updated_at === "string" && Number.isFinite(Date.parse(row.updated_at)) ? new Date(row.updated_at).toISOString() : "",
      })),
    recentAttempts: Array.isArray(attemptsRaw)
      ? attemptsRaw.map(normalizePurchaseAttempt)
      : [],
  };
}

export function normalizeGiftCardPrepare(raw = {}) {
  const source = raw && typeof raw === "object" && !Array.isArray(raw) ? raw : {};
  return {
    idempotencyKey: String(firstDefined(source, "idempotency_key", "idempotencyKey") || ""),
    codeHint: String(firstDefined(source, "code_hint", "codeHint") || ""),
    state: String(firstDefined(source, "state", "State") || ""),
    submitUrl: String(firstDefined(source, "submit_url", "submitUrl") || ""),
    accountEmail: String(firstDefined(source, "account_email", "accountEmail") || ""),
    balanceDisplay: String(firstDefined(source, "balance_display", "balanceDisplay") || ""),
    currency: String(firstDefined(source, "currency", "Currency") || ""),
    expiresAt: firstDefined(source, "expires_at", "expiresAt") || "",
  };
}

export function normalizeGiftCardRedeem(raw = {}) {
  const source = raw && typeof raw === "object" && !Array.isArray(raw) ? raw : {};
  return {
    idempotencyKey: String(firstDefined(source, "idempotency_key", "idempotencyKey") || ""),
    codeHint: String(firstDefined(source, "code_hint", "codeHint") || ""),
    state: String(firstDefined(source, "state", "State") || ""),
    errorCode: String(firstDefined(source, "error_code", "errorCode") || ""),
    creditDisplay: String(firstDefined(source, "credit_display", "creditDisplay") || ""),
    balanceDisplay: String(firstDefined(source, "balance_display", "balanceDisplay") || ""),
    currency: String(firstDefined(source, "currency", "Currency") || ""),
    consumedAt: firstDefined(source, "consumed_at", "consumedAt") || null,
    updatedAt: firstDefined(source, "updated_at", "updatedAt") || "",
  };
}

export function normalizeAPSEvent(raw = {}) {
  const source = raw && typeof raw === "object" && !Array.isArray(raw) ? raw : {};
  return {
    txnid: String(firstDefined(source, "txnid", "txn_id", "TxnID") || ""),
    command: integerAtLeast(firstDefined(source, "command", "Command"), 0, 0),
    circleStep: integerAtLeast(
      firstDefined(source, "circle_step", "circleStep", "CircleStep"),
      0,
      0,
    ),
    accountIdMasked: String(
      firstDefined(source, "account_id_masked", "accountIdMasked", "AccountIDMasked") || "",
    ),
    title: String(firstDefined(source, "title", "Title") || ""),
    body: String(firstDefined(source, "body", "Body") || ""),
    receivedAt: firstDefined(source, "received_at", "receivedAt", "ReceivedAt") || null,
    respondedAction: String(
      firstDefined(source, "responded_action", "respondedAction", "RespondedAction") || "",
    ),
    selfInitiated: Boolean(
      firstDefined(source, "self_initiated", "selfInitiated", "SelfInitiated"),
    ),
  };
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

export function normalizeTrustedDeviceItem(raw = {}) {
  const source = raw && typeof raw === "object" && !Array.isArray(raw) ? raw : {};
  const id = String(firstDefined(source, "id", "ID") || "").trim();
  const explicitFingerprint = String(
    firstDefined(source, "device_fingerprint", "deviceFingerprint", "DeviceFingerprint") || "",
  )
    .trim()
    .toUpperCase();
  return {
    id,
    name: String(firstDefined(source, "name", "Name") || ""),
    modelName: String(firstDefined(source, "model_name", "modelName", "ModelName") || ""),
    osVersion: String(firstDefined(source, "os_version", "osVersion", "OSVersion") || "").trim(),
    osDisplay: String(firstDefined(source, "os_display", "osDisplay", "OSDisplay") || "").trim(),
    os_display: String(firstDefined(source, "os_display", "osDisplay", "OSDisplay") || "").trim(),
    lastUpdated: String(
      firstDefined(source, "last_updated", "lastUpdated", "LastUpdated") || "",
    ).trim(),
    deviceFingerprint: explicitFingerprint || fallbackDeviceFingerprint(id),
    currentDevice: Boolean(
      firstDefined(source, "current_device", "currentDevice", "CurrentDevice"),
    ),
    serialSuffix: String(
      firstDefined(source, "serial_suffix", "serialSuffix", "SerialSuffix") || "",
    ),
    isTrustedDevice: Boolean(
      firstDefined(source, "is_trusted_device", "isTrustedDevice", "IsTrustedDevice"),
    ),
    supportsVerificationCodes: Boolean(
      firstDefined(
        source,
        "supports_verification_codes",
        "supportsVerificationCodes",
        "SupportsVerificationCodes",
      ),
    ),
  };
}

export function normalizeAPSStatus(raw = {}) {
  const source = raw && typeof raw === "object" && !Array.isArray(raw) ? raw : {};
  const eventsRaw = firstDefined(source, "pending_events", "pendingEvents", "PendingEvents");
  return {
    configured: Boolean(firstDefined(source, "configured", "Configured")),
    sidecarConfigured: Boolean(
      firstDefined(source, "sidecar_configured", "sidecarConfigured", "SidecarConfigured"),
    ),
    enabled: Boolean(firstDefined(source, "enabled", "Enabled")),
    connectionState: String(
      firstDefined(source, "connection_state", "connectionState", "ConnectionState") ||
        "disconnected",
    ),
    certSubject: String(
      firstDefined(source, "cert_subject", "certSubject", "CertSubject") || "",
    ),
    certNotAfter:
      firstDefined(source, "cert_not_after", "certNotAfter", "CertNotAfter") || null,
    pushTokenFingerprint: String(
      firstDefined(
        source,
        "push_token_fingerprint",
        "pushTokenFingerprint",
        "PushTokenFingerprint",
      ) || "",
    ),
    deviceRegistered: Boolean(
      firstDefined(source, "device_registered", "deviceRegistered", "DeviceRegistered"),
    ),
    deviceName: String(
      firstDefined(source, "device_name", "deviceName", "DeviceName") || "",
    ),
    devicePresetId: String(
      firstDefined(source, "device_preset_id", "devicePresetId", "DevicePresetID") || "",
    ),
    deviceDisplayName: String(
      firstDefined(source, "device_display_name", "deviceDisplayName", "DeviceDisplayName") || "",
    ),
    deviceModel: String(
      firstDefined(source, "device_model", "deviceModel", "model_identifier", "ModelIdentifier") || "",
    ),
    deviceOsVersion: String(
      firstDefined(source, "device_os_version", "deviceOsVersion", "os_version", "OSVersion") || "",
    ),
    deviceOsDisplay: String(
      firstDefined(
        source,
        "device_os_display",
        "deviceOsDisplay",
        "os_display",
        "osDisplay",
        "OSDisplay",
      ) || "",
    ).trim(),
    deviceOsBuild: String(
      firstDefined(source, "device_os_build", "deviceOsBuild", "os_build", "OSBuild") || "",
    ),
    hasNativeDevice: Boolean(
      firstDefined(source, "has_native_device", "hasNativeDevice", "HasNativeDevice") ??
        Boolean(
          firstDefined(source, "configured", "Configured") ||
            firstDefined(source, "device_preset_id", "devicePresetId", "DevicePresetID") ||
            firstDefined(source, "device_id_hash", "deviceIdHash", "DeviceIDHash"),
        ),
    ),
    deviceSerialSuffix: String(
      firstDefined(
        source,
        "device_serial_suffix",
        "deviceSerialSuffix",
        "DeviceSerialSuffix",
        "serial_suffix",
        "serialSuffix",
      ) || "",
    ),
    deviceIdHash: String(
      firstDefined(source, "device_id_hash", "deviceIdHash", "DeviceIDHash") || "",
    ),
    apsVerified: Boolean(
      firstDefined(source, "aps_verified", "apsVerified", "APSVerified") ?? false,
    ),
    gsaInitVerified: Boolean(
      firstDefined(source, "gsa_init_verified", "gsaInitVerified", "GSAInitVerified") ?? false,
    ),
    replaceRequiresConfirm: Boolean(
      firstDefined(
        source,
        "replace_requires_confirm",
        "replaceRequiresConfirm",
        "ReplaceRequiresConfirm",
      ) ??
        Boolean(
          firstDefined(source, "configured", "Configured") ||
            firstDefined(source, "device_registered", "deviceRegistered", "DeviceRegistered"),
        ),
    ),
    lastRegisteredAt:
      firstDefined(source, "last_registered_at", "lastRegisteredAt", "LastRegisteredAt") ||
      null,
    lastConnectedAt:
      firstDefined(source, "last_connected_at", "lastConnectedAt", "LastConnectedAt") ||
      null,
    lastErrorMessage: String(
      firstDefined(source, "last_error_message", "lastErrorMessage", "LastErrorMessage") ||
        "",
    ),
    pendingEvents: Array.isArray(eventsRaw) ? eventsRaw.map(normalizeAPSEvent) : [],
    devices: Array.isArray(firstDefined(source, "devices", "Devices", "cached_devices"))
      ? firstDefined(source, "devices", "Devices", "cached_devices").map(normalizeTrustedDeviceItem)
      : [],
    currentDeviceVisible: Boolean(
      firstDefined(
        source,
        "current_device_visible",
        "currentDeviceVisible",
        "CurrentDeviceVisible",
      ),
    ),
    devicesSyncedAt:
      firstDefined(source, "devices_synced_at", "devicesSyncedAt", "DevicesSyncedAt") || null,
  };
}

export function normalizeWebKeepaliveMeta(raw = {}) {
  const src = raw && typeof raw === "object" && !Array.isArray(raw) ? raw : {};
  const nested =
    firstDefined(
      src,
      "web_session_keepalive",
      "webSessionKeepalive",
      "web_keepalive",
      "webKeepalive",
    ) || {};
  const sub = nested && typeof nested === "object" && !Array.isArray(nested) ? nested : {};
  const ch = firstDefined(src, "channels", "Channels") || {};
  const accCh = firstDefined(ch, "apple_account", "appleAccount") || {};
  const webCh = firstDefined(ch, "icloud_web", "icloudWeb") || {};

  const rawEnabled = firstDefined(
    src,
    "web_keepalive_enabled",
    "webKeepaliveEnabled",
    "WebKeepaliveEnabled",
    "enabled",
    "Enabled",
  ) ??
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
    firstDefined(
      src,
      "last_web_keepalive_at",
      "lastWebKeepaliveAt",
      "LastWebKeepaliveAt",
      "last_keepalive_at",
      "lastKeepaliveAt",
    ) ??
    firstDefined(
      sub,
      "last_web_keepalive_at",
      "lastWebKeepaliveAt",
      "last_keepalive_at",
      "lastKeepaliveAt",
      "last_renewed_at",
      "lastRenewedAt",
      "last_at",
      "lastAt",
    ) ??
    firstDefined(accCh, "last_web_keepalive_at", "lastWebKeepaliveAt") ??
    firstDefined(webCh, "last_web_keepalive_at", "lastWebKeepaliveAt") ??
    null;

  const rawViaDevice =
    firstDefined(
      src,
      "web_keepalive_via_device",
      "webKeepaliveViaDevice",
      "WebKeepaliveViaDevice",
      "via_device",
      "viaDevice",
    ) ??
    firstDefined(
      sub,
      "via_device",
      "viaDevice",
      "web_keepalive_via_device",
      "webKeepaliveViaDevice",
    );

  const nextAt =
    firstDefined(
      src,
      "next_web_keepalive_at",
      "nextWebKeepaliveAt",
      "NextWebKeepaliveAt",
      "next_keepalive_at",
      "nextKeepaliveAt",
    ) ??
    firstDefined(
      sub,
      "next_web_keepalive_at",
      "nextWebKeepaliveAt",
      "next_keepalive_at",
      "nextKeepaliveAt",
      "next_refresh_at",
      "nextRefreshAt",
      "next_at",
      "nextAt",
    ) ??
    firstDefined(accCh, "next_refresh_at", "nextRefreshAt", "next_keepalive_at", "nextKeepaliveAt") ??
    firstDefined(webCh, "next_refresh_at", "nextRefreshAt", "next_keepalive_at", "nextKeepaliveAt") ??
    null;

  const normStatus = status.toLowerCase();
  const statusIndicatesActive = [
    "active",
    "enabled",
    "healthy",
    "ok",
    "running",
    "ready",
    "renewed",
    "succeeded",
  ].includes(normStatus);
  const statusIndicatesDisabled = ["disabled", "off", "none", "not_configured"].includes(normStatus);
  const statusIndicatesInactive = [
    "failed",
    "error",
    "stopped",
    "expired",
    "revoked",
    "backoff",
    "retry_backoff",
    "retry_wait",
    "degraded",
    "unauthenticated",
    "not_authenticated",
    "action_required",
    "login_required",
    "unknown",
  ].includes(normStatus);
  const enabled =
    rawEnabled !== undefined && rawEnabled !== null
      ? Boolean(rawEnabled)
      : statusIndicatesActive || (Boolean(lastAt) && !statusIndicatesDisabled && !statusIndicatesInactive);
  const active = Boolean(
    !statusIndicatesDisabled &&
      !statusIndicatesInactive &&
      (statusIndicatesActive || (enabled && (!normStatus || Boolean(lastAt)))),
  );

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
  const src = raw && typeof raw === "object" && !Array.isArray(raw) ? raw : {};
  const ops = firstDefined(src, "operations", "Operations") || {};
  const ch = firstDefined(src, "channels", "Channels") || {};
  const nativeCh = firstDefined(ch, "apple_native", "appleNative") || {};
  const accCh = firstDefined(ch, "apple_account", "appleAccount") || {};
  const webCh = firstDefined(ch, "icloud_web", "icloudWeb") || {};
  const reqAct = firstDefined(src, "required_action", "requiredAction");
  const webKeepalive = normalizeWebKeepaliveMeta(src);
  return {
    accountId: firstDefined(src, "account_id", "accountId", "AccountID") ?? null,
    state: String(firstDefined(src, "state", "State") || "not_configured"),
    resolvedRegion: String(firstDefined(src, "resolved_region", "resolvedRegion") || ""),
    localDeviceReady: Boolean(firstDefined(src, "local_device_ready", "localDeviceReady")),
    autoConnectCapable: Boolean(firstDefined(src, "auto_connect_capable", "autoConnectCapable")),
    nextRetryAt: firstDefined(src, "next_retry_at", "nextRetryAt") || null,
    webKeepalive,
    webKeepaliveEnabled: webKeepalive.enabled,
    webKeepaliveStatus: webKeepalive.status,
    webKeepaliveViaDevice: webKeepalive.viaDevice,
    lastWebKeepaliveAt: webKeepalive.lastAt,
    nextWebKeepaliveAt: webKeepalive.nextAt,
    operations: {
      sync: Boolean(firstDefined(ops, "sync", "Sync")),
      create: Boolean(firstDefined(ops, "create", "Create")),
      manage: Boolean(firstDefined(ops, "manage", "Manage")),
      webmail: Boolean(firstDefined(ops, "webmail", "Webmail")),
    },
    channels: {
      appleNative: { status: String(firstDefined(nativeCh, "status", "Status") || "not_configured") },
      appleAccount: {
        status: String(firstDefined(accCh, "status", "Status") || "login_required"),
        statusExplicit: Boolean(firstDefined(accCh, "status", "Status")),
        region: String(firstDefined(accCh, "region", "Region") || ""),
        health: String(firstDefined(accCh, "health", "Health") || ""),
        lastRefreshedAt: firstDefined(accCh, "last_refreshed_at", "lastRefreshedAt") || null,
        nextRefreshAt: firstDefined(accCh, "next_refresh_at", "nextRefreshAt") || null,
      },
      icloudWeb: {
        status: String(firstDefined(webCh, "status", "Status") || "login_required"),
        statusExplicit: Boolean(firstDefined(webCh, "status", "Status")),
        region: String(firstDefined(webCh, "region", "Region") || ""),
        authenticatedAt: firstDefined(webCh, "authenticated_at", "authenticatedAt") || null,
      },
    },
    requiredAction:
      reqAct && typeof reqAct === "object"
        ? {
            code: String(firstDefined(reqAct, "code", "Code") || ""),
            message: String(firstDefined(reqAct, "message", "Message") || ""),
          }
        : null,
  };
}

export function normalizeAccountReadiness(raw = {}) {
  const src = raw && typeof raw === "object" && !Array.isArray(raw) ? raw : {};
  const rawCaps = firstDefined(src, "capabilities", "Capabilities") || {};
  const capabilities = {};
  if (rawCaps && typeof rawCaps === "object" && !Array.isArray(rawCaps)) {
    for (const [k, v] of Object.entries(rawCaps)) {
      const item = v && typeof v === "object" ? v : {};
      capabilities[k] = {
        status: String(firstDefined(item, "status", "Status") || "not_configured"),
        lastSuccessAt: firstDefined(item, "last_success_at", "lastSuccessAt", "LastSuccessAt") || null,
        lastErrorCode: String(firstDefined(item, "last_error_code", "lastErrorCode", "LastErrorCode") || ""),
        lastErrorMessage: String(firstDefined(item, "last_error_message", "lastErrorMessage", "LastErrorMessage") || ""),
        nextRetryAt: firstDefined(item, "next_retry_at", "nextRetryAt", "NextRetryAt", "next_attempt_at", "nextAttemptAt", "backoff_until", "backoffUntil") || null,
        retryAfterSeconds: integerAtLeast(firstDefined(item, "retry_after_seconds", "retryAfterSeconds"), 0, 0),
      };
    }
  }
  const repairRaw = listFrom(src, "repair_plan", "repairPlan", "RepairPlan");
  const rawHME = firstDefined(src, "hme_connection", "hmeConnection");
  return {
    accountId: firstDefined(src, "account_id", "accountId", "AccountID") ?? null,
    appleLoginId: String(firstDefined(src, "apple_login_id", "appleLoginId", "AppleLoginID") || ""),
    receiveMode: String(firstDefined(src, "receive_mode", "receiveMode", "ReceiveMode") || "imap"),
    lifecycleState: String(firstDefined(src, "lifecycle_state", "lifecycleState", "LifecycleState") || "draft"),
    deviceGeneration: integerAtLeast(firstDefined(src, "device_generation", "deviceGeneration", "DeviceGeneration"), 0, 0),
    profileRevision: integerAtLeast(firstDefined(src, "profile_revision", "profileRevision", "ProfileRevision"), 0, 0),
    capabilities,
    hmeConnection: rawHME && typeof rawHME === "object" ? normalizeHMEConnection(rawHME) : null,
    repairPlan: repairRaw.map((step) => ({
      id: String(firstDefined(step, "id", "ID") || ""),
      capability: String(firstDefined(step, "capability", "Capability") || ""),
      severity: String(firstDefined(step, "severity", "Severity") || "info"),
      title: String(firstDefined(step, "title", "Title") || ""),
      description: String(firstDefined(step, "description", "Description") || ""),
      actionKey: String(firstDefined(step, "action_key", "actionKey", "ActionKey") || ""),
      restores: Array.isArray(step?.restores) ? step.restores.map(String) : [],
    })),
  };
}

export function normalizeAuthChallenge(raw = {}) {
  const src = raw && typeof raw === "object" && !Array.isArray(raw) ? raw : {};
  const summary = firstDefined(src, "summary", "Summary") || {};
  return {
    challengeId: String(firstDefined(src, "challenge_id", "challengeId", "ChallengeID") || ""),
    accountId: firstDefined(src, "account_id", "accountId", "AccountID") ?? null,
    accountName: String(firstDefined(src, "account_name", "accountName", "AccountName") || ""),
    appleLoginId: String(firstDefined(src, "apple_login_id", "appleLoginId", "AppleLoginID") || ""),
    purpose: String(firstDefined(src, "purpose", "Purpose") || ""),
    channel: String(firstDefined(src, "channel", "Channel") || ""),
    status: String(firstDefined(src, "status", "Status") || "pending"),
    canUseLocalCode: Boolean(firstDefined(src, "can_use_local_code", "canUseLocalCode", "CanUseLocalCode")),
    summary,
    verification: normalizeUnifiedVerificationMeta(summary),
    expiresAt: firstDefined(src, "expires_at", "expiresAt", "ExpiresAt") || null,
    createdAt: firstDefined(src, "created_at", "createdAt", "CreatedAt") || null,
    resolvedAt: firstDefined(src, "resolved_at", "resolvedAt", "ResolvedAt") || null,
  };
}

export function normalizeAppleDevicePreset(raw) {
  const src = raw && typeof raw === "object" ? raw : {};
  const profile = src.hardware_profile && typeof src.hardware_profile === "object"
    ? src.hardware_profile
    : (src.hardwareProfile && typeof src.hardwareProfile === "object" ? src.hardwareProfile : {});
  const suggested = firstDefined(src, "suggested_names", "suggestedNames");
  const apsVerified = Boolean(firstDefined(src, "aps_verified", "apsVerified"));
  const gsaInitVerified = Boolean(firstDefined(src, "gsa_init_verified", "gsaInitVerified"));
  return {
    presetId: String(firstDefined(src, "preset_id", "presetId", "id") || ""),
    presetRevision: Number(firstDefined(src, "preset_revision", "presetRevision") || 1),
    platform: String(firstDefined(src, "platform", "Platform") || "macos").toLowerCase(),
    releaseYear: Number(firstDefined(src, "release_year", "releaseYear") || 2024),
    displayLabel: String(firstDefined(src, "display_name", "displayName", "display_label", "displayLabel", "label") || ""),
    modelIdentifier: String(firstDefined(src, "model_identifier", "modelIdentifier") || firstDefined(profile, "model_identifier", "modelIdentifier") || ""),
    osVersion: String(firstDefined(src, "os_version", "osVersion") || firstDefined(profile, "os_version", "osVersion") || ""),
    osBuild: String(firstDefined(src, "os_build", "osBuild") || firstDefined(profile, "os_build", "osBuild") || ""),
    suggestedNames: Array.isArray(suggested) ? suggested.map((item) => String(item || "").trim()).filter(Boolean) : [],
    apsVerified,
    gsaInitVerified,
    verified: Boolean(apsVerified && gsaInitVerified),
    verificationNote: String(firstDefined(src, "verification_note", "verificationNote", "VerificationNote") || ""),
  };
}

export function normalizeAPSDevicePreview(raw = {}) {
  const src = raw && typeof raw === "object" && !Array.isArray(raw) ? raw : {};
  const apsVerified = Boolean(firstDefined(src, "aps_verified", "apsVerified") ?? true);
  const gsaInitVerified = Boolean(firstDefined(src, "gsa_init_verified", "gsaInitVerified") ?? true);
  const serialNumber = String(firstDefined(src, "serial_number", "serialNumber", "SerialNumber") || "");
  const serialSuffix = String(
    firstDefined(src, "serial_suffix", "serialSuffix", "SerialSuffix") ||
      (serialNumber.length >= 4 ? serialNumber.slice(-4) : serialNumber),
  );
  return {
    presetId: String(firstDefined(src, "preset_id", "presetId", "PresetID") || ""),
    presetRevision: Number(firstDefined(src, "preset_revision", "presetRevision", "PresetRevision") || 1),
    platform: String(firstDefined(src, "platform", "Platform") || "macos").toLowerCase(),
    displayName: String(firstDefined(src, "display_name", "displayName", "DisplayName") || ""),
    modelIdentifier: String(firstDefined(src, "model_identifier", "modelIdentifier", "ModelIdentifier") || ""),
    osVersion: String(firstDefined(src, "os_version", "osVersion", "OSVersion") || ""),
    osBuild: String(firstDefined(src, "os_build", "osBuild", "OSBuild") || ""),
    deviceName: String(firstDefined(src, "device_name", "deviceName", "DeviceName") || ""),
    serialNumber,
    serialSuffix,
    identifierB64: String(firstDefined(src, "identifier_b64", "identifierB64", "IdentifierB64") || ""),
    deviceIdHash: String(firstDefined(src, "device_id_hash", "deviceIdHash", "DeviceIDHash") || ""),
    apsVerified,
    gsaInitVerified,
    verified: Boolean(apsVerified && gsaInitVerified),
  };
}
