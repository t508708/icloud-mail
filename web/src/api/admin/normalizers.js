import { tt } from "../../i18n/index.js";
import {
  firstDefined,
  integerAtLeast,
  listFrom,
} from "../helpers.js";
import { normalizeIMAPEndpoint } from "../../utils/imap.js";
import { normalizeCapabilityFocus } from "../../utils/capabilityNavigation.js";
import {
  normalizeAliasDeletionWait,
  normalizeMailTransportValue,
  normalizeSyncProgress,
  normalizeUnifiedVerificationMeta,
} from "./shared.js";

export function normalizeAccountWarmup(raw) {
  if (!raw || typeof raw !== "object" || Array.isArray(raw)) return null;
  const stageRaw = firstDefined(raw, "stage", "Stage");
  const stageLabel = String(firstDefined(raw, "stage_label", "stageLabel", "StageLabel") || "")
    .trim()
    .toLowerCase();
  const exempt = Boolean(firstDefined(raw, "exempt", "Exempt"));
  const hourlyRaw = firstDefined(raw, "hourly_limit", "hourlyLimit", "HourlyLimit");
  const ageRaw = firstDefined(raw, "age_hours", "ageHours", "AgeHours");
  if (stageRaw === undefined && !stageLabel && !exempt && hourlyRaw === undefined) {
    return null;
  }
  const stageNum = Number(stageRaw);
  const ageNum = Number(ageRaw);
  const hourlyNum = Number(hourlyRaw);
  return {
    accountId: Number(firstDefined(raw, "account_id", "accountId", "AccountID")) || 0,
    stage: stageRaw !== undefined && stageRaw !== null && Number.isFinite(stageNum) ? stageNum : null,
    stageLabel: stageLabel || (exempt ? "exempt" : stageNum === 0 ? "cold_start" : stageNum === 1 ? "ramping" : "steady"),
    trustedSince: firstDefined(raw, "trusted_since", "trustedSince", "TrustedSince") || null,
    ageHours: ageRaw !== undefined && ageRaw !== null && Number.isFinite(ageNum) ? ageNum : null,
    hourlyLimit: hourlyRaw !== undefined && hourlyRaw !== null && Number.isFinite(hourlyNum) ? hourlyNum : null,
    exempt,
    exemptReason: String(firstDefined(raw, "exempt_reason", "exemptReason", "ExemptReason") || "").trim(),
  };
}

export function normalizeFamilyRiskObservation(raw) {
  if (!raw || typeof raw !== "object" || Array.isArray(raw)) return null;
  const accountId = Number(firstDefined(raw, "account_id", "accountId", "AccountID")) || 0;
  const observeUntil = firstDefined(raw, "observe_until", "observeUntil", "ObserveUntil") || null;
  const observeReason = String(
    firstDefined(raw, "observe_reason", "observeReason", "ObserveReason", "reason", "Reason") || "",
  ).trim();
  if (!accountId && !observeUntil && !observeReason) return null;
  return {
    accountId,
    observeUntil,
    observeReason,
  };
}

export function normalizeProxyEgressProfile(raw) {
  if (!raw || typeof raw !== "object" || Array.isArray(raw)) return null;
  const exitIp = String(firstDefined(raw, "exit_ip", "exitIp", "ExitIP") || "").trim();
  const exitSubnet24 = String(
    firstDefined(raw, "exit_subnet24", "exitSubnet24", "ExitSubnet24", "subnet24", "Subnet24") || "",
  ).trim();
  const countryCode = String(firstDefined(raw, "country_code", "countryCode", "CountryCode") || "")
    .trim()
    .toUpperCase();
  const regionName = String(firstDefined(raw, "region_name", "regionName", "RegionName") || "").trim();
  const city = String(firstDefined(raw, "city", "City") || "").trim();
  const timezone = String(firstDefined(raw, "timezone", "Timezone", "time_zone") || "").trim();
  const asnRaw = firstDefined(raw, "asn", "ASN");
  const asn = asnRaw !== undefined && asnRaw !== null ? String(asnRaw).trim() : "";
  const asOrg = String(firstDefined(raw, "as_org", "asOrg", "ASOrg") || "").trim();
  const ipType = String(firstDefined(raw, "ip_type", "ipType", "IPType") || "unknown")
    .trim()
    .toLowerCase() || "unknown";
  const matchStatus = String(firstDefined(raw, "match_status", "matchStatus", "MatchStatus") || "unknown")
    .trim()
    .toLowerCase() || "unknown";
  const matchDetail = String(firstDefined(raw, "match_detail", "matchDetail", "MatchDetail") || "").trim();
  const hasMeaningfulInfo = Boolean(
    exitIp ||
      countryCode ||
      regionName ||
      city ||
      timezone ||
      asn ||
      asOrg ||
      (ipType && ipType !== "unknown") ||
      (matchStatus && matchStatus !== "unknown"),
  );
  if (!hasMeaningfulInfo) return null;
  return {
    exitIp,
    exitSubnet24,
    countryCode,
    regionName,
    city,
    timezone,
    asn,
    asOrg,
    ipType,
    matchStatus,
    matchDetail,
  };
}

export function normalizeAccountRole(value) {
  return String(value || "").trim().toLowerCase() === "member" ? "member" : "primary";
}

export function normalizeAccount(raw = {}) {
  const lastSyncError =
    firstDefined(raw, "last_sync_error", "lastSyncError", "LastSyncError") ||
    "";
  const lastSyncErrorLog = firstDefined(
    raw,
    "last_sync_error_log",
    "lastSyncErrorLog",
    "LastSyncErrorLog",
  );

  const imapEndpoint = normalizeIMAPEndpoint(
    firstDefined(raw, "imap_host", "imapHost", "IMAPHost"),
    firstDefined(raw, "imap_port", "imapPort", "IMAPPort"),
  );
  const proxyRaw = firstDefined(raw, "proxy", "Proxy") || {};
  const receiverIDRaw = firstDefined(raw, "receiver_id", "receiverId", "ReceiverID");
  const receiverIDNumber = Number(receiverIDRaw);
  const receiverId =
    receiverIDRaw === null ||
    receiverIDRaw === undefined ||
    !Number.isFinite(receiverIDNumber) ||
    receiverIDNumber < 1
      ? null
      : Math.trunc(receiverIDNumber);
  const autoLoginRaw = firstDefined(raw, "auto_login", "autoLogin", "AutoLogin");
  const hmeConnRaw = firstDefined(raw, "hme_connection", "hmeConnection", "HMEConnection");
  const autoLoginEnabledRaw = firstDefined(
    raw,
    "auto_login_enabled",
    "autoLoginEnabled",
    "AutoLoginEnabled",
    "automatic_login_enabled",
    "automaticLoginEnabled",
  );
  const autoLoginNestedEnabled =
    autoLoginRaw && typeof autoLoginRaw === "object"
      ? firstDefined(autoLoginRaw, "enabled", "Enabled")
      : undefined;
  const hmeAutoConnect =
    hmeConnRaw && typeof hmeConnRaw === "object"
      ? firstDefined(hmeConnRaw, "auto_connect_capable", "autoConnectCapable")
      : undefined;
  const autoLoginEnabled =
    typeof autoLoginEnabledRaw === "boolean"
      ? autoLoginEnabledRaw
      : typeof autoLoginNestedEnabled === "boolean"
        ? autoLoginNestedEnabled
        : typeof hmeAutoConnect === "boolean"
          ? hmeAutoConnect
          : null;
  const nextRetryAt =
    firstDefined(
      raw,
      "next_retry_at",
      "nextRetryAt",
      "NextRetryAt",
      "next_attempt_at",
      "nextAttemptAt",
      "backoff_until",
      "backoffUntil",
    ) || null;
  const hmeNextRetryAt =
    (hmeConnRaw && typeof hmeConnRaw === "object"
      ? firstDefined(hmeConnRaw, "next_retry_at", "nextRetryAt", "NextRetryAt")
      : null) || null;
  const retryAfterSeconds = integerAtLeast(
    firstDefined(raw, "retry_after_seconds", "retryAfterSeconds"),
    0,
    0,
  );

  return {
    id: firstDefined(raw, "id", "ID"),
    healthBucket: firstDefined(raw, "health_bucket", "healthBucket") || null,
    credentialExpiresAt: firstDefined(raw, "credential_expires_at", "credentialExpiresAt") || null,
    autoLoginEnabled,
    nextRetryAt,
    hmeNextRetryAt,
    retryAfterSeconds,
    capabilityFocus: normalizeCapabilityFocus(firstDefined(raw, "capability_focus", "capabilityFocus")),
    name: firstDefined(raw, "name", "Name") || "",
    email: firstDefined(raw, "email", "Email") || "",
    appleLoginId:
      firstDefined(raw, "apple_login_id", "appleLoginId", "AppleLoginID") || "",
    accountRole: normalizeAccountRole(
      firstDefined(raw, "account_role", "accountRole", "AccountRole"),
    ),
    marketCode: String(
      firstDefined(raw, "market_code", "marketCode", "MarketCode") || "",
    )
      .trim()
      .toUpperCase(),
    marketLabel: String(
      firstDefined(raw, "market_label", "marketLabel", "MarketLabel") || "",
    ).trim(),
    region: String(firstDefined(raw, "region", "Region") || "")
      .trim()
      .toLowerCase(),
    regionLabel: String(
      firstDefined(raw, "region_label", "regionLabel", "RegionLabel") || "",
    ).trim(),
    familyMembershipStatus: String(
      firstDefined(
        raw,
        "family_membership_status",
        "familyMembershipStatus",
        "FamilyMembershipStatus",
      ) || "",
    )
      .trim()
      .toLowerCase(),
    familyGroupKey: String(
      firstDefined(raw, "family_group_key", "familyGroupKey", "FamilyGroupKey") ||
        "",
    ).trim(),
    familyOrganizerAccountId:
      Number(
        firstDefined(
          raw,
          "family_organizer_account_id",
          "familyOrganizerAccountId",
          "FamilyOrganizerAccountID",
        ),
      ) || 0,
    familyOrganizerEmail: String(
      firstDefined(
        raw,
        "family_organizer_email",
        "familyOrganizerEmail",
        "FamilyOrganizerEmail",
      ) || "",
    ).trim(),
    familyMembersCount:
      Number(
        firstDefined(
          raw,
          "family_members_count",
          "familyMembersCount",
          "FamilyMembersCount",
        ),
      ) || 0,
    receiveMode:
      firstDefined(raw, "receive_mode", "receiveMode", "ReceiveMode") || "imap",
    receiverId,
    mailboxType:
      firstDefined(
        raw,
        "mailbox_type",
        "mailboxType",
        "account_type",
        "accountType",
        "provider",
        "Provider",
        "MailboxType",
      ) || "icloud",
    provider:
      firstDefined(
        raw,
        "provider",
        "Provider",
        "mailbox_type",
        "mailboxType",
      ) || "icloud",
    emailSuffix:
      firstDefined(raw, "email_suffix", "emailSuffix", "EmailSuffix") || "",
    imapHost: imapEndpoint.host,
    imapPort: imapEndpoint.port,
    imapUsername:
      firstDefined(raw, "imap_username", "imapUsername", "IMAPUsername") ||
      "",
    proxy: {
      enabled: Boolean(firstDefined(proxyRaw, "enabled", "Enabled")),
      configured: Boolean(firstDefined(proxyRaw, "configured", "Configured")),
      upstreamConfigured: Boolean(firstDefined(proxyRaw, "upstream_configured", "upstreamConfigured", "UpstreamConfigured")),
    },
    enabled: Boolean(firstDefined(raw, "enabled", "Enabled")),
    mailTransport: normalizeMailTransportValue(
      firstDefined(raw, "mail_transport", "mailTransport", "receive_mode", "receiveMode"),
      "imap",
    ),
    lastSyncStatus:
      firstDefined(raw, "last_sync_status", "lastSyncStatus", "LastSyncStatus") ||
      "pending",
    lastSyncError,
    lastSyncErrorLog:
      lastSyncErrorLog === undefined ? lastSyncError : lastSyncErrorLog || "",
    lastSyncedAt:
      firstDefined(raw, "last_synced_at", "lastSyncedAt", "LastSyncedAt") ||
      null,
    hmeDirectorySynced: Boolean(
      firstDefined(
        raw,
        "hme_directory_synced",
        "hmeDirectorySynced",
        "HMEDirectorySynced",
      ),
    ),
    hmeDirectorySyncedAt:
      firstDefined(
        raw,
        "hme_directory_synced_at",
        "hmeDirectorySyncedAt",
        "HMEDirectorySyncedAt",
      ) || null,
    syncProgress: normalizeSyncProgress(
      firstDefined(raw, "sync_progress", "syncProgress", "SyncProgress"),
    ),
    aliasCount:
      Number(firstDefined(raw, "alias_count", "aliasCount", "AliasCount")) || 0,
    disabledAliasCount: integerAtLeast(
      firstDefined(
        raw,
        "disabled_alias_count",
        "disabledAliasCount",
        "DisabledAliasCount",
      ),
      0,
      0,
    ),
    createdAt:
      firstDefined(raw, "created_at", "createdAt", "CreatedAt") || null,
    updatedAt:
      firstDefined(raw, "updated_at", "updatedAt", "UpdatedAt") || null,
    warmup: normalizeAccountWarmup(firstDefined(raw, "warmup", "Warmup")),
    egressProfile: normalizeProxyEgressProfile(
      firstDefined(raw, "egress_profile", "egressProfile", "EgressProfile"),
    ),
  };
}

export function normalizeAliasCountSummary(raw, fallbackTotal = null) {
  if (!raw || typeof raw !== "object" || Array.isArray(raw)) {
    return null;
  }
  const activeRaw = firstDefined(raw, "active_total", "activeTotal", "ActiveTotal");
  const disabledRaw = firstDefined(raw, "disabled_total", "disabledTotal", "DisabledTotal");
  const allRaw = firstDefined(raw, "all_total", "allTotal", "AllTotal");
  if (activeRaw === undefined && disabledRaw === undefined && allRaw === undefined) {
    return null;
  }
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
  return {
    activeTotal,
    disabledTotal,
    allTotal,
  };
}

export function normalizeAlias(raw = {}) {
  const enabled = Boolean(firstDefined(raw, "enabled", "Enabled"));
  const configuredEnabled = Boolean(
    firstDefined(raw, "configured_enabled", "configuredEnabled", "ConfiguredEnabled") ?? enabled,
  );
  const rawAccountEnabled = firstDefined(raw, "account_enabled", "accountEnabled", "AccountEnabled");
  const accountEnabled =
    rawAccountEnabled === undefined || rawAccountEnabled === null
      ? null
      : typeof rawAccountEnabled === "string"
        ? !["false", "0", "no", "off", ""].includes(rawAccountEnabled.trim().toLowerCase())
        : Boolean(rawAccountEnabled);
  const lastSyncError =
    firstDefined(raw, "last_sync_error", "lastSyncError", "LastSyncError") ||
    "";
  const lastSyncErrorLog = firstDefined(
    raw,
    "last_sync_error_log",
    "lastSyncErrorLog",
    "LastSyncErrorLog",
  );
  const groupIDRaw = firstDefined(raw, "group_id", "groupId", "GroupID");
  const groupIDNumber = Number(groupIDRaw);
  const accountReceiverIDRaw = firstDefined(
    raw,
    "account_receiver_id",
    "accountReceiverId",
    "AccountReceiverID",
  );
  const accountReceiverIDNumber = Number(accountReceiverIDRaw);
  const accountReceiverId =
    accountReceiverIDRaw === null ||
    accountReceiverIDRaw === undefined ||
    !Number.isFinite(accountReceiverIDNumber) ||
    accountReceiverIDNumber < 1
      ? null
      : Math.trunc(accountReceiverIDNumber);

  const apiKey = firstDefined(raw, "api_key", "apiKey", "APIKey") || "";
  const apiKeyPrefix =
    firstDefined(raw, "api_key_prefix", "apiKeyPrefix", "APIKeyPrefix") || "";
  const imapPassword =
    firstDefined(raw, "imap_password", "imapPassword", "IMAPPassword") || "";
  const clientId = firstDefined(raw, "client_id", "clientId", "ClientID") || "";
  const refreshToken =
    firstDefined(raw, "refresh_token", "refreshToken", "RefreshToken") || "";
  const otpUrlPath =
    firstDefined(raw, "otp_url_path", "otpUrlPath", "OTPURLPath") || "";
  const inboxSharePath =
    firstDefined(raw, "inbox_share_path", "inboxSharePath", "InboxSharePath") ||
    "";
  const directLinkPath =
    firstDefined(
      raw,
      "direct_link_path",
      "directLinkPath",
      "DirectLinkPath",
      "legacy_direct_link_path",
      "legacyDirectLinkPath",
      "LegacyDirectLink",
    ) || "";
  const legacyDirectLinkPath =
    firstDefined(
      raw,
      "legacy_direct_link_path",
      "legacyDirectLinkPath",
      "LegacyDirectLink",
      "direct_link_path",
      "directLinkPath",
      "DirectLinkPath",
    ) || "";
  const credentialMode =
    firstDefined(raw, "credential_mode", "credentialMode", "CredentialMode") ||
    "";

  const summaryOnly = Boolean(raw?.summary_only ?? raw?.summaryOnly);
  const hasApiKey = Boolean(
    raw?.has_api_key ??
      raw?.hasApiKey ??
      (raw?.api_key || raw?.apiKey || raw?.api_key_prefix || raw?.apiKeyPrefix || apiKey || apiKeyPrefix),
  );
  const hasImapPassword = Boolean(
    raw?.has_imap_password ??
      raw?.hasImapPassword ??
      (raw?.imap_password ||
        raw?.imapPassword ||
        imapPassword ||
        raw?.credential_mode === "v2" ||
        raw?.credentialMode === "v2" ||
        credentialMode === "v2"),
  );
  const hasOauthCredentials = Boolean(
    raw?.has_oauth_credentials ??
      raw?.hasOauthCredentials ??
      (raw?.client_id ||
        raw?.clientId ||
        clientId ||
        raw?.credential_mode === "v2" ||
        raw?.credentialMode === "v2" ||
        credentialMode === "v2"),
  );
  const hasOtpLink = Boolean(
    raw?.has_otp_link ??
      raw?.hasOtpLink ??
      (raw?.otp_url_path ||
        raw?.otpUrlPath ||
        otpUrlPath ||
        raw?.api_key_prefix ||
        raw?.apiKeyPrefix ||
        apiKeyPrefix),
  );
  const hasInboxShareLink = Boolean(
    raw?.has_inbox_share_link ??
      raw?.hasInboxShareLink ??
      (raw?.inbox_share_path ||
        raw?.inboxSharePath ||
        inboxSharePath ||
        raw?.api_key_prefix ||
        raw?.apiKeyPrefix ||
        apiKeyPrefix),
  );
  const hasLegacyDirectLink = Boolean(
    raw?.has_legacy_direct_link ??
      raw?.hasLegacyDirectLink ??
      (raw?.direct_link_path ||
        raw?.directLinkPath ||
        raw?.legacy_direct_link_path ||
        raw?.legacyDirectLinkPath ||
        directLinkPath ||
        legacyDirectLinkPath),
  );
  const rawCanReveal = firstDefined(
    raw,
    "can_reveal_credentials",
    "canRevealCredentials",
  );
  const canRevealCredentials =
    rawCanReveal !== undefined && rawCanReveal !== null
      ? typeof rawCanReveal === "string"
        ? !["false", "0", "no", "off", ""].includes(rawCanReveal.trim().toLowerCase())
        : Boolean(rawCanReveal)
      : null;

  const rawPoolState = firstDefined(
    raw,
    "pool_state",
    "poolState",
    "PoolState",
    "pool_status",
    "poolStatus",
    "PoolStatus",
  );
  const poolState =
    rawPoolState === undefined || rawPoolState === null
      ? ""
      : String(rawPoolState).trim().toLowerCase();
  const poolStatusLabel = String(
    firstDefined(raw, "pool_status_label", "poolStatusLabel", "PoolStatusLabel") || "",
  ).trim();
  const poolStatusLabelEn = String(
    firstDefined(
      raw,
      "pool_status_label_en",
      "poolStatusLabelEn",
      "PoolStatusLabelEn",
    ) || "",
  ).trim();
  const rawInPool = firstDefined(raw, "in_pool", "inPool", "InPool");
  const inPool =
    rawInPool !== undefined && rawInPool !== null
      ? Boolean(rawInPool)
      : Boolean(poolState || poolStatusLabel || poolStatusLabelEn);
  const rawPoolAssignable = firstDefined(
    raw,
    "pool_assignable",
    "poolAssignable",
    "PoolAssignable",
  );
  const poolAssignable =
    rawPoolAssignable === undefined || rawPoolAssignable === null
      ? null
      : Boolean(rawPoolAssignable);
  const poolPaused = Boolean(
    firstDefined(raw, "pool_paused", "poolPaused", "PoolPaused") ?? false,
  );

  return {
    id: firstDefined(raw, "id", "ID"),
    accountId: firstDefined(raw, "account_id", "accountId", "AccountID"),
    accountEmail:
      firstDefined(raw, "account_email", "accountEmail", "AccountEmail") || "",
    accountReceiveMode:
      firstDefined(
        raw,
        "account_receive_mode",
        "accountReceiveMode",
        "AccountReceiveMode",
      ) || "imap",
    accountReceiverId,
    address: firstDefined(raw, "address", "Address") || "",
    label: firstDefined(raw, "label", "Label") || "",
    groupId:
      groupIDRaw === null || groupIDRaw === undefined || !Number.isFinite(groupIDNumber) || groupIDNumber < 1
        ? null
        : Math.trunc(groupIDNumber),
    groupName:
      firstDefined(raw, "group_name", "groupName", "GroupName") || "",
    apiKey,
    apiKeyPrefix,
    imapPassword,
    clientId,
    refreshToken,
    otpUrlPath,
    inboxSharePath,
    directLinkPath,
    legacyDirectLinkPath,
    credentialMode,
    credentialVersion:
      Number(
        firstDefined(
          raw,
          "credential_version",
          "credentialVersion",
          "CredentialVersion",
        ),
      ) || 0,
    summaryOnly,
    hasApiKey,
    hasImapPassword,
    hasOauthCredentials,
    hasOtpLink,
    hasInboxShareLink,
    hasLegacyDirectLink,
    canRevealCredentials,
    enabled,
    configuredEnabled,
    accountEnabled,
    inPool,
    poolState,
    poolAssignable,
    poolPaused,
    poolStatusLabel,
    poolStatusLabelEn,
    lastSyncStatus:
      firstDefined(raw, "last_sync_status", "lastSyncStatus", "LastSyncStatus") ||
      "pending",
    lastSyncError,
    lastSyncErrorLog:
      lastSyncErrorLog === undefined ? lastSyncError : lastSyncErrorLog || "",
    lastSyncedAt:
      firstDefined(raw, "last_synced_at", "lastSyncedAt", "LastSyncedAt") ||
      null,
    lastAccessedAt:
      firstDefined(raw, "last_accessed_at", "lastAccessedAt", "LastAccessedAt") ||
      null,
    latestReceivedAt:
      firstDefined(
        raw,
        "latest_received_at",
        "latestReceivedAt",
        "LatestReceivedAt",
      ) || null,
  };
}

export function normalizeAppleSession(raw) {
  if (!raw || typeof raw !== "object") {
    return null;
  }
  return {
    status:
      firstDefined(raw, "status", "Status", "auth_state", "authState", "AuthState") ||
      (firstDefined(raw, "authenticated", "Authenticated")
        ? "authenticated"
        : ""),
    appleId:
      firstDefined(raw, "apple_id", "appleId", "AppleID") || "",
    region: firstDefined(raw, "region", "Region") || "global",
    authenticatedAt:
      firstDefined(
        raw,
        "authenticated_at",
        "authenticatedAt",
        "AuthenticatedAt",
      ) || null,
    expiresAt:
      firstDefined(raw, "expires_at", "expiresAt", "ExpiresAt") || null,
    health: firstDefined(raw, "health", "Health") || "",
    lastRefreshedAt: firstDefined(raw, "last_refreshed_at", "lastRefreshedAt", "LastRefreshedAt") || null,
    nextRefreshAt: firstDefined(raw, "next_refresh_at", "nextRefreshAt", "NextRefreshAt") || null,
    nextRetryAt: firstDefined(raw, "next_retry_at", "nextRetryAt", "NextRetryAt") || null,
    refreshFailures: Number(firstDefined(raw, "refresh_failures", "refreshFailures", "RefreshFailures") || 0),
  };
}

export function normalizeAutoCreation(raw = {}) {
  const value = raw && typeof raw === "object" ? raw : {};
  const plannedTimesRaw = firstDefined(
    value,
    "planned_times",
    "plannedTimes",
    "PlannedTimes",
  );
  const plannedTimes = Array.isArray(plannedTimesRaw)
    ? plannedTimesRaw
        .filter((planned) => planned !== null && planned !== undefined)
        .map((planned) => String(planned).trim())
        .filter(Boolean)
    : [];
  const plannedAt =
    firstDefined(value, "planned_at", "plannedAt", "PlannedAt") ||
    plannedTimes[0] ||
    null;
  const recentCreatedCountRaw = firstDefined(
    value,
    "recent_created_count",
    "recentCreatedCount",
    "RecentCreatedCount",
  );
  const recentCreatedCount =
    Number.isSafeInteger(recentCreatedCountRaw) && recentCreatedCountRaw >= 0
      ? recentCreatedCountRaw
      : null;
  const todayCreatedCountRaw = firstDefined(
    value,
    "today_created_count",
    "todayCreatedCount",
    "TodayCreatedCount",
  );
  const todayCreatedCount =
    Number.isSafeInteger(todayCreatedCountRaw) && todayCreatedCountRaw >= 0
      ? todayCreatedCountRaw
      : null;
  return {
    enabled: Boolean(firstDefined(value, "enabled", "Enabled")),
    status: firstDefined(value, "status", "Status") || "",
    nextRunAt:
      firstDefined(value, "next_run_at", "nextRunAt", "NextRunAt") || null,
    plannedAt,
    plannedTimes,
    recentCreatedCount,
    todayCreatedCount,
    recentCreatedSince:
      firstDefined(value, "recent_created_since", "recentCreatedSince", "RecentCreatedSince") || null,
    todayCreatedSince:
      firstDefined(value, "today_created_since", "todayCreatedSince", "TodayCreatedSince") || null,
    lastAttemptedAt:
      firstDefined(
        value,
        "last_attempted_at",
        "lastAttemptedAt",
        "LastAttemptedAt",
      ) || null,
    lastCreatedAt:
      firstDefined(
        value,
        "last_created_at",
        "lastCreatedAt",
        "LastCreatedAt",
      ) || null,
    lastAliasAddress:
      firstDefined(
        value,
        "last_alias_address",
        "lastAliasAddress",
        "LastAliasAddress",
      ) || "",
    lastError:
      firstDefined(value, "last_error", "lastError", "LastError") || "",
  };
}

export function normalizeAuditLog(raw = {}) {
  const rawAdminId = firstDefined(raw, "admin_id", "adminId", "AdminID");
  const adminIdNum = Number(rawAdminId);
  return {
    id: firstDefined(raw, "id", "ID"),
    adminId:
      rawAdminId !== null && rawAdminId !== undefined && Number.isInteger(adminIdNum) && adminIdNum > 0
        ? adminIdNum
        : null,
    username: firstDefined(raw, "username", "Username") || "",
    action: firstDefined(raw, "action", "Action") || "",
    resourceType:
      firstDefined(raw, "resource_type", "resourceType", "ResourceType") || "",
    resourceId:
      firstDefined(raw, "resource_id", "resourceId", "ResourceID") || "",
    result: firstDefined(raw, "result", "Result") || "",
    detail: firstDefined(raw, "detail", "Detail") || "",
    reason: firstDefined(raw, "reason", "Reason") || "",
    isProbe: Boolean(firstDefined(raw, "is_probe", "isProbe", "IsProbe")),
    requestId:
      firstDefined(raw, "request_id", "requestId", "RequestID") || "",
    summary:
      String(firstDefined(raw, "summary", "Summary") || "").trim(),
    summary_en:
      String(firstDefined(raw, "summary_en", "summaryEn", "SummaryEn") || "").trim(),
    actionLabel:
      String(firstDefined(raw, "action_label", "actionLabel", "ActionLabel") || "").trim(),
    actionLabelEn:
      String(firstDefined(raw, "action_label_en", "actionLabelEn", "ActionLabelEn") || "").trim(),
    createdAt:
      firstDefined(raw, "created_at", "createdAt", "CreatedAt") || null,
  };
}

export function normalizeMailGroup(raw = {}) {
  return {
    id: firstDefined(raw, "id", "ID"),
    name: firstDefined(raw, "name", "Name") || "",
    aliasCount:
      Number(firstDefined(raw, "alias_count", "aliasCount", "AliasCount")) ||
      0,
    createdAt:
      firstDefined(raw, "created_at", "createdAt", "CreatedAt") || null,
    updatedAt:
      firstDefined(raw, "updated_at", "updatedAt", "UpdatedAt") || null,
    warmup: normalizeAccountWarmup(firstDefined(raw, "warmup", "Warmup")),
    egressProfile: normalizeProxyEgressProfile(
      firstDefined(raw, "egress_profile", "egressProfile", "EgressProfile"),
    ),
  };
}

export function normalizeAliasDeletionJob(raw) {
  if (raw === null) return null;
  if (!raw || typeof raw !== "object" || Array.isArray(raw)) {
    throw Object.assign(new Error(tt("任务查询响应异常，删除结果待确认。", "Unexpected job status response; deletion result needs confirmation.")), {
      code: "INVALID_RESPONSE",
    });
  }

  const job = raw.job && typeof raw.job === "object" ? raw.job : raw;
  const rawResults = listFrom(job, "results", "items");
  const count = (...keys) => {
    const value = firstDefined(job, ...keys);
    return Number.isSafeInteger(value) && value >= 0 ? value : null;
  };
  const failed = count("failed", "Failed");
  const deferred = count("deferred", "Deferred");
  const waits = firstDefined(job, "waits", "Waits");
  return {
    jobId: firstDefined(job, "job_id", "jobId", "JobID") || "",
    status: firstDefined(job, "status", "Status") || "",
    requested: count("requested", "Requested"),
    processed: count("processed", "Processed"),
    deleted: count("deleted", "Deleted"),
    failed,
    deferred: deferred !== null && failed !== null && deferred <= failed ? deferred : 0,
    waits: Array.isArray(waits) ? waits.map(normalizeAliasDeletionWait).filter(Boolean) : [],
    results: rawResults.map((rawResult) => ({
      id: firstDefined(rawResult, "id", "ID"),
      address: firstDefined(rawResult, "address", "Address") || "",
      deleted: firstDefined(rawResult, "deleted", "Deleted") === true,
      code: firstDefined(rawResult, "code", "Code") || "",
      message: firstDefined(rawResult, "message", "Message") || "",
      localRetained:
        firstDefined(
          rawResult,
          "local_retained",
          "localRetained",
          "LocalRetained",
        ) === true,
    })),
    requestId: firstDefined(job, "request_id", "requestId", "RequestID") || "",
    createdAt:
      firstDefined(job, "created_at", "createdAt", "CreatedAt") || null,
    updatedAt:
      firstDefined(job, "updated_at", "updatedAt", "UpdatedAt") || null,
  };
}

export * from "./nativeFamilyNormalizers.js";
export * from "./deviceAndStoreNormalizers.js";
