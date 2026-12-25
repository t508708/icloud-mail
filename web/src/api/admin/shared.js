import { tt } from "../../i18n/index.js";
import {
  firstDefined,
  integerAtLeast,
  listFrom,
  normalizeListPage,
} from "../helpers.js";
import { MAX_PAGE_SIZE } from "../../utils/pagination.js";
import { ALIAS_DELETION_OPERATION_LABELS } from "../../utils/aliasDeletionJob.js";
import {
  normalizeAccount,
  normalizeAccountWarmup,
  normalizeAlias,
  normalizeAliasCountSummary,
  normalizeAppleSession,
  normalizeAutoCreation,
  normalizeNativeAuthStatus,
  normalizeProxyEgressProfile,
} from "./normalizers.js";

export function normalizeMailTransportValue(value, fallback = "imap") {
  const v = String(value ?? "").trim().toLowerCase();
  if (v === "apple_native" || v === "webmail" || v === "none" || v === "imap") {
    return v;
  }
  return fallback;
}

export function normalizeSyncProgress(raw) {
  if (!raw || typeof raw !== "object" || Array.isArray(raw)) {
    return null;
  }

  const percentageRaw = firstDefined(raw, "percentage", "Percentage");
  const percentageValue =
    typeof percentageRaw === "string" ? percentageRaw.trim() : percentageRaw;
  const percentageNumber =
    percentageValue === undefined ||
    percentageValue === null ||
    percentageValue === ""
      ? Number.NaN
      : Number(percentageValue);

  return {
    active: Boolean(firstDefined(raw, "active", "Active")),
    source: firstDefined(raw, "source", "Source") || "",
    stage: firstDefined(raw, "stage", "Stage") || "",
    percentage: Number.isFinite(percentageNumber)
      ? Math.min(100, Math.max(0, percentageNumber))
      : null,
    startedAt:
      firstDefined(raw, "started_at", "startedAt", "StartedAt") || null,
    updatedAt:
      firstDefined(raw, "updated_at", "updatedAt", "UpdatedAt") || null,
  };
}

function dedupePageItemKey(item) {
  if (!item || typeof item !== "object") return "";
  const id = firstDefined(item, "id", "ID", "alias_id", "aliasId", "AliasID");
  if (id !== undefined && id !== null && String(id).trim() !== "") {
    return `id:${String(id).trim()}`;
  }
  const address = firstDefined(item, "address", "Address", "email", "Email");
  if (address !== undefined && address !== null && String(address).trim() !== "") {
    return `addr:${String(address).trim().toLowerCase()}`;
  }
  return "";
}

export async function collectOffsetPages(fetchPage, options = {}) {
  const {
    throwOnTruncated = false,
    maxPages: rawMaxPages,
    ...fetchOptions
  } = options || {};
  const items = [];
  const seenKeys = new Set();
  let offset = 0;
  let total = 0;
  let totalKnown = false;
  let deduplicatedCount = 0;
  let truncated = false;
  let truncationReason = "";
  const maximumPages = integerAtLeast(rawMaxPages, 1, 10000);

  for (let pageNumber = 0; pageNumber < maximumPages; pageNumber += 1) {
    const page = await fetchPage({
      ...fetchOptions,
      limit: MAX_PAGE_SIZE,
      offset,
    });
    const pageItems = Array.isArray(page?.items) ? page.items : [];
    for (const item of pageItems) {
      const key = dedupePageItemKey(item);
      if (key) {
        if (seenKeys.has(key)) {
          deduplicatedCount += 1;
          continue;
        }
        seenKeys.add(key);
      }
      items.push(item);
    }

    const reportedTotal = integerAtLeast(page?.total, 0, null);
    if (reportedTotal !== null && page?.totalKnown !== false) {
      total = reportedTotal;
      totalKnown = true;
    }

    const pageOffset = integerAtLeast(page?.offset, 0, offset);
    const nextOffset = pageOffset + pageItems.length;
    const reachedReportedTotal = totalKnown && total > 0 && nextOffset >= total;
    if (!page?.hasMore || reachedReportedTotal) {
      if (totalKnown && total > 0 && items.length < total && !page?.hasMore && pageItems.length === 0) {
        truncated = true;
        truncationReason = "short_read";
      }
      break;
    }
    if (pageItems.length === 0 || nextOffset <= offset) {
      truncated = true;
      truncationReason = pageItems.length === 0 ? "empty_page_with_has_more" : "non_advancing_offset";
      break;
    }
    if (pageNumber + 1 >= maximumPages) {
      truncated = true;
      truncationReason = "max_pages_reached";
      break;
    }
    offset = nextOffset;
  }

  const completeness = {
    complete: !truncated,
    truncated,
    truncationReason,
    reportedTotal: totalKnown ? total : null,
    fetchedCount: items.length,
    deduplicatedCount,
  };
  Object.defineProperty(items, "truncated", {
    value: truncated,
    enumerable: false,
    configurable: true,
  });
  Object.defineProperty(items, "completeness", {
    value: completeness,
    enumerable: false,
    configurable: true,
  });

  if (truncated && throwOnTruncated) {
    const err = new Error(
      tt(
        `分页拉取未完整（已获取 ${items.length} 条，原因：${truncationReason}）`,
        `Paginated fetch truncated (${items.length} fetched, reason: ${truncationReason})`,
      ),
    );
    err.code = "PAGINATION_TRUNCATED";
    err.completeness = completeness;
    throw err;
  }

  return items;
}

function isSyncDeltaSummary(candidate) {
  if (!candidate || typeof candidate !== "object" || Array.isArray(candidate)) return false;
  return (
    firstDefined(
      candidate,
      "created_count",
      "createdCount",
      "updated_count",
      "updatedCount",
      "synced_count",
      "syncedCount",
      "fetched_count",
      "fetchedCount",
    ) !== undefined &&
    firstDefined(
      candidate,
      "active_total",
      "activeTotal",
      "ActiveTotal",
      "disabled_total",
      "disabledTotal",
      "DisabledTotal",
    ) === undefined
  );
}

export function normalizeAccountDetail(data = {}, options = {}) {
  const accountRaw = data?.account || data || {};
  const account = normalizeAccount(accountRaw);
  if (firstDefined(data, "mail_transport", "mailTransport") !== undefined) {
    account.mailTransport = normalizeMailTransportValue(
      firstDefined(data, "mail_transport", "mailTransport"),
      account.receiveMode || "imap",
    );
  }
  const aliasPage = normalizeListPage(
    data,
    normalizeAlias,
    ["aliases"],
    options,
  );
  const paginationRaw =
    data && !Array.isArray(data) && typeof data.pagination === "object"
      ? data.pagination || {}
      : {};
  const explicitTotal = integerAtLeast(
    firstDefined(paginationRaw, "total", "Total") ??
      firstDefined(data, "total", "Total"),
    0,
    null,
  );
  const explicitHasMore =
    firstDefined(paginationRaw, "has_more", "hasMore", "HasMore") ??
    firstDefined(data, "has_more", "hasMore", "HasMore");
  const total =
    explicitTotal !== null
      ? explicitTotal
      : Math.max(account.aliasCount, aliasPage.total);
  const preferredAliasSummaryRaw = firstDefined(
    data,
    "alias_summary",
    "aliasSummary",
    "AliasSummary",
  );
  const fallbackSummaryRaw = firstDefined(data, "summary", "Summary");
  const aliasSummaryRaw =
    preferredAliasSummaryRaw !== undefined
      ? preferredAliasSummaryRaw
      : isSyncDeltaSummary(fallbackSummaryRaw)
        ? undefined
        : fallbackSummaryRaw;
  const aliasSummary = normalizeAliasCountSummary(aliasSummaryRaw, total);
  if (firstDefined(accountRaw, "alias_count", "aliasCount", "AliasCount") == null) {
    account.aliasCount = aliasSummary ? aliasSummary.activeTotal : total;
  }
  if (
    aliasSummary &&
    firstDefined(accountRaw, "disabled_alias_count", "disabledAliasCount", "DisabledAliasCount") == null
  ) {
    account.disabledAliasCount = aliasSummary.disabledTotal;
  }

  const warmup =
    account.warmup ||
    normalizeAccountWarmup(firstDefined(data, "warmup", "Warmup")) ||
    null;
  const egressProfile =
    account.egressProfile ||
    normalizeProxyEgressProfile(
      firstDefined(data, "egress_profile", "egressProfile", "EgressProfile"),
    ) ||
    null;
  if (warmup) account.warmup = warmup;
  if (egressProfile) account.egressProfile = egressProfile;

  return {
    account,
    warmup,
    egressProfile,
    aliases: aliasPage.items,
    aliasSummary,
    pagination: {
      total,
      limit: aliasPage.limit,
      offset: aliasPage.offset,
      hasMore:
        explicitHasMore === undefined
          ? aliasPage.offset + aliasPage.items.length < total
          : Boolean(explicitHasMore),
    },
    appleSession: normalizeAppleSession(
      firstDefined(data, "apple_session", "appleSession", "AppleSession"),
    ),
    autoCreation: normalizeAutoCreation(
      firstDefined(data, "auto_creation", "autoCreation", "AutoCreation"),
    ),
    syncPending: Boolean(
      firstDefined(data, "sync_pending", "syncPending", "SyncPending"),
    ),
  };
}

export function appleSessionResult(data = {}) {
  const appleSession = normalizeAppleSession(
    firstDefined(data, "apple_session", "appleSession", "AppleSession"),
  );
  return {
    status:
      firstDefined(data, "status", "Status") || appleSession?.status || "",
    appleSession,
    flow: firstDefined(data, "flow", "Flow") || "",
    challengeId:
      firstDefined(data, "challenge_id", "challengeId", "ChallengeID") || "",
    ...(data?.verification ? { verification: data.verification } : {}),
  };
}

export function normalizeSyncSummary(raw = {}) {
  return {
    ...(firstDefined(raw, "removed_count", "removedCount") != null
      ? { removedCount: Number(firstDefined(raw, "removed_count", "removedCount")) || 0 }
      : {}),
    ...(firstDefined(raw, "directory_warning", "directoryWarning")
      ? { directoryWarning: firstDefined(raw, "directory_warning", "directoryWarning") }
      : {}),
    total:
      Number(firstDefined(raw, "total", "Total", "discovered", "Discovered")) ||
      0,
    createdCount:
      Number(
        firstDefined(
          raw,
          "created_count",
          "createdCount",
          "CreatedCount",
          "created",
          "Created",
        ),
      ) ||
      0,
    existingCount:
      Number(
        firstDefined(
          raw,
          "existing_count",
          "existingCount",
          "ExistingCount",
          "existing",
          "Existing",
        ),
      ) ||
      0,
    inactiveCount:
      Number(
        firstDefined(
          raw,
          "inactive_count",
          "inactiveCount",
          "InactiveCount",
          "inactive",
          "Inactive",
        ),
      ) ||
      0,
    importedDisabledCount:
      Number(
        firstDefined(
          raw,
          "imported_disabled_count",
          "importedDisabledCount",
          "ImportedDisabledCount",
          "imported_disabled",
          "ImportedDisabled",
          "filtered_out_count",
          "filteredOutCount",
          "FilteredOutCount",
        ),
      ) ||
      0,
    conflictCount:
      Number(
        firstDefined(
          raw,
          "conflict_count",
          "conflictCount",
          "ConflictCount",
          "conflicts",
          "Conflicts",
        ),
      ) || 0,
  };
}

export function normalizeCreatedAlias(raw = {}) {
  const aliasRaw = firstDefined(raw, "alias", "Alias") || {};
  const alias = normalizeAlias(
    typeof aliasRaw === "string" ? { address: aliasRaw } : aliasRaw,
  );
  return {
    alias,
    apiKey:
      firstDefined(raw, "api_key", "apiKey", "APIKey") || alias.apiKey,
    otpUrlPath:
      firstDefined(
        raw,
        "otp_url_path",
        "otpUrlPath",
        "OTPURLPath",
        "mail_api_direct_link",
        "mailApiDirectLink",
        "MailAPIDirectLink",
      ) || alias.otpUrlPath || alias.directLinkPath,
  };
}

export function normalizeAutoCreationResult(data) {
  const nested = firstDefined(
    data,
    "auto_creation",
    "autoCreation",
    "AutoCreation",
  );
  return normalizeAutoCreation(nested === undefined ? data : nested);
}

export function aliasMutationResult(data = {}) {
  const alias = normalizeAlias(data.alias || data);
  return {
    alias,
    apiKey:
      firstDefined(data, "api_key", "apiKey", "APIKey") || alias.apiKey,
    otpUrlPath:
      firstDefined(
        data,
        "otp_url_path",
        "otpUrlPath",
        "OTPURLPath",
        "mail_api_direct_link",
        "mailApiDirectLink",
        "MailAPIDirectLink",
      ) || alias.otpUrlPath || alias.directLinkPath,
  };
}

export function normalizeAliasDeletionWait(raw) {
  if (!raw || typeof raw !== "object" || Array.isArray(raw)) return null;
  const accountId = firstDefined(raw, "account_id", "accountId", "AccountID");
  const aliasId = firstDefined(raw, "alias_id", "aliasId", "AliasID");
  const operation = firstDefined(raw, "operation", "Operation");
  const retryAt = firstDefined(raw, "retry_at", "retryAt", "RetryAt");
  const attempt = firstDefined(raw, "attempt", "Attempt");
  const maxAttempts = firstDefined(raw, "max_attempts", "maxAttempts", "MaxAttempts");
  if (![accountId, aliasId].every((id) => Number.isSafeInteger(id) && id >= 0) ||
      (accountId === 0 && aliasId === 0) ||
      typeof operation !== "string" || !Object.hasOwn(ALIAS_DELETION_OPERATION_LABELS, operation) ||
      typeof retryAt !== "string" ||
      !/^\d{4}-\d{2}-\d{2}T\d{2}:\d{2}:\d{2}(?:\.\d{1,9})?(?:Z|[+-]\d{2}:\d{2})$/.test(retryAt) ||
      !Number.isFinite(Date.parse(retryAt)) ||
      !Number.isSafeInteger(attempt) || attempt < 1 || attempt > 3 || maxAttempts !== 3) {
    return null;
  }

  const wait = { accountId, aliasId, operation, retryAt, attempt, maxAttempts };
  const httpStatus = firstDefined(raw, "http_status", "httpStatus", "HTTPStatus");
  const serviceCode = firstDefined(raw, "service_code", "serviceCode", "ServiceCode");
  if (Number.isSafeInteger(httpStatus) && httpStatus >= 100 && httpStatus <= 599) {
    wait.httpStatus = httpStatus;
  }
  if (typeof serviceCode === "string" && /^[A-Za-z0-9_.-]{1,64}$/.test(serviceCode)) {
    wait.serviceCode = serviceCode;
  }
  return wait;
}

export function normalizeNativeTrustedPhone(raw = {}) {
  const id = integerAtLeast(firstDefined(raw, "id", "ID", "phone_id", "phoneId"), 1, 0);
  const lastTwoDigits = String(
    firstDefined(raw, "last_two_digits", "lastTwoDigits", "LastTwoDigits") || "",
  ).trim();
  const maskedNumber = String(
    firstDefined(
      raw,
      "number_with_dial_code",
      "numberWithDialCode",
      "obfuscated_number",
      "obfuscatedNumber",
      "number",
      "Number",
    ) || "",
  ).trim();
  const explicitLabel = String(firstDefined(raw, "label", "Label") || "").trim();
  return {
    id,
    lastTwoDigits,
    ...(maskedNumber ? { number: maskedNumber } : {}),
    get label() {
      return (
        explicitLabel ||
        (lastTwoDigits
          ? tt(`受信任手机号（尾号 ${lastTwoDigits}）`, `Trusted phone (ending in ${lastTwoDigits})`)
          : maskedNumber
            ? tt(`受信任手机号（${maskedNumber}）`, `Trusted phone (${maskedNumber})`)
            : tt(`受信任手机号 #${id || 1}`, `Trusted phone #${id || 1}`))
      );
    },
  };
}

export function extractMailboxBootstrapWarning(raw = {}) {
  if (!raw || typeof raw !== "object" || Array.isArray(raw)) return "";
  const verificationRaw = firstDefined(raw, "verification", "Verification");
  const verification =
    verificationRaw && typeof verificationRaw === "object" && !Array.isArray(verificationRaw)
      ? verificationRaw
      : null;
  return String(
    firstDefined(
      raw,
      "mailbox_bootstrap_warning",
      "mailboxBootstrapWarning",
      "MailboxBootstrapWarning",
    ) ||
      (verification
        ? firstDefined(
            verification,
            "mailbox_bootstrap_warning",
            "mailboxBootstrapWarning",
            "MailboxBootstrapWarning",
          )
        : "") ||
      "",
  ).trim();
}

export function normalizeNativeAuthActionResult(raw = {}) {
  const source = raw && typeof raw === "object" && !Array.isArray(raw) ? raw : {};
  const sessionRaw = firstDefined(source, "session", "Session");
  const session =
    sessionRaw && typeof sessionRaw === "object" && !Array.isArray(sessionRaw)
      ? normalizeNativeAuthStatus(sessionRaw)
      : null;
  const phonesRaw = firstDefined(source, "trusted_phones", "trustedPhones", "TrustedPhones");
  const trustedPhones = Array.isArray(phonesRaw)
    ? phonesRaw.map(normalizeNativeTrustedPhone).filter((phone) => phone.id > 0)
    : [];
  const selectedPhoneRaw = firstDefined(
    source,
    "selected_phone_id",
    "selectedPhoneId",
    "SelectedPhoneID",
  );
  const selectedPhoneId = integerAtLeast(selectedPhoneRaw, 1, 0) || null;

  const trustedDeviceNamesRaw = firstDefined(
    source,
    "trusted_device_names",
    "trustedDeviceNames",
    "TrustedDeviceNames",
  );
  const trustedDeviceNames = Array.isArray(trustedDeviceNamesRaw)
    ? trustedDeviceNamesRaw.map((item) => String(item || "").trim()).filter(Boolean)
    : [];

  return {
    status: String(firstDefined(source, "status", "Status") || session?.status || ""),
    session,
    challengeId: String(
      firstDefined(source, "challenge_id", "challengeId", "ChallengeID") || "",
    ),
    method: String(firstDefined(source, "method", "Method") || ""),
    selectedPhoneId,
    trustedPhones,
    requestAfter:
      firstDefined(source, "request_after", "requestAfter", "RequestAfter") || null,
    expiresAt:
      firstDefined(source, "expires_at", "expiresAt", "ExpiresAt") || null,
    autoVerified: Boolean(firstDefined(source, "auto_verified", "autoVerified", "AutoVerified")),
    verificationOwner: String(
      firstDefined(source, "verification_owner", "verificationOwner", "VerificationOwner") || "",
    ),
    localCodeEligible: Boolean(
      firstDefined(source, "local_code_eligible", "localCodeEligible", "LocalCodeEligible"),
    ),
    trustedDeviceCount: integerAtLeast(
      firstDefined(source, "trusted_device_count", "trustedDeviceCount", "TrustedDeviceCount"),
      0,
      0,
    ),
    noTrustedDevices: Boolean(
      firstDefined(source, "no_trusted_devices", "noTrustedDevices", "NoTrustedDevices"),
    ),
    phoneDiscoveryDegraded: Boolean(
      firstDefined(
        source,
        "phone_discovery_degraded",
        "phoneDiscoveryDegraded",
        "PhoneDiscoveryDegraded",
      ),
    ),
    deviceCredentialsSynced: Boolean(
      firstDefined(
        source,
        "device_credentials_synced",
        "deviceCredentialsSynced",
        "DeviceCredentialsSynced",
      ),
    ),
    deviceSyncWarning: String(
      firstDefined(
        source,
        "device_sync_warning",
        "deviceSyncWarning",
        "DeviceSyncWarning",
      ) || "",
    ),
    mailboxBootstrapWarning: extractMailboxBootstrapWarning(source),
    trustedDeviceNames,
  };
}

export function normalizeUnifiedVerificationMeta(source = {}) {
  const src = source && typeof source === "object" && !Array.isArray(source) ? source : {};
  const phonesRaw = firstDefined(src, "trusted_phones", "trustedPhones", "TrustedPhones", "phones");
  const trustedPhones = Array.isArray(phonesRaw)
    ? phonesRaw.map(normalizeNativeTrustedPhone).filter((phone) => phone.id > 0)
    : [];
  const selectedPhoneRaw = firstDefined(
    src,
    "selected_phone_id",
    "selectedPhoneId",
    "SelectedPhoneID",
    "phone_id",
  );
  const selectedPhoneId = integerAtLeast(selectedPhoneRaw, 1, 0) || null;
  const trustedDeviceNamesRaw = firstDefined(
    src,
    "trusted_device_names",
    "trustedDeviceNames",
    "TrustedDeviceNames",
  );
  const trustedDeviceNames = Array.isArray(trustedDeviceNamesRaw)
    ? trustedDeviceNamesRaw.map((item) => String(item || "").trim()).filter(Boolean)
    : [];
  return {
    method: String(firstDefined(src, "method", "Method", "verification_method") || ""),
    selectedPhoneId,
    trustedPhones,
    requestAfter: firstDefined(src, "request_after", "requestAfter", "RequestAfter") || null,
    autoVerified: Boolean(firstDefined(src, "auto_verified", "autoVerified", "AutoVerified")),
    verificationOwner: String(
      firstDefined(src, "verification_owner", "verificationOwner", "VerificationOwner") || "",
    ),
    localCodeEligible: Boolean(
      firstDefined(src, "local_code_eligible", "localCodeEligible", "LocalCodeEligible"),
    ),
    trustedDeviceCount: integerAtLeast(
      firstDefined(src, "trusted_device_count", "trustedDeviceCount", "TrustedDeviceCount"),
      0,
      0,
    ),
    noTrustedDevices: Boolean(
      firstDefined(src, "no_trusted_devices", "noTrustedDevices", "NoTrustedDevices"),
    ),
    phoneDiscoveryDegraded: Boolean(
      firstDefined(
        src,
        "phone_discovery_degraded",
        "phoneDiscoveryDegraded",
        "PhoneDiscoveryDegraded",
      ),
    ),
    mailboxBootstrapWarning: extractMailboxBootstrapWarning(src),
    trustedDeviceNames,
  };
}

export function normalizeFamilyOverviewSummary(raw = {}) {
  const source = raw && typeof raw === "object" && !Array.isArray(raw) ? raw : {};
  return {
    totalICloudAccounts: integerAtLeast(
      firstDefined(
        source,
        "total_icloud_accounts",
        "totalICloudAccounts",
        "TotalICloudAccounts",
      ),
      0,
      0,
    ),
    nativeAuthenticated: integerAtLeast(
      firstDefined(
        source,
        "native_authenticated",
        "nativeAuthenticated",
        "NativeAuthenticated",
      ),
      0,
      0,
    ),
    inFamily: integerAtLeast(
      firstDefined(source, "in_family", "inFamily", "InFamily"),
      0,
      0,
    ),
    organizers: integerAtLeast(
      firstDefined(source, "organizers", "Organizers"),
      0,
      0,
    ),
    sharedStorageActive: integerAtLeast(
      firstDefined(
        source,
        "shared_storage_active",
        "sharedStorageActive",
        "SharedStorageActive",
      ),
      0,
      0,
    ),
    staleCount: integerAtLeast(
      firstDefined(source, "stale_count", "staleCount", "StaleCount"),
      0,
      0,
    ),
  };
}

export function normalizeRandomAliasResult(data = {}) {
  const rawCreated = listFrom(data, "created", "items");
  const rawAliases = listFrom(data, "aliases");
  const created = rawCreated.map((item) => {
    const rawAlias = firstDefined(item, "alias", "Alias") || item;
    const alias = normalizeAlias(
      typeof rawAlias === "string" ? { address: rawAlias } : rawAlias,
    );
    return {
      alias,
      apiKey:
        firstDefined(item, "api_key", "apiKey", "APIKey") || alias.apiKey,
      otpUrlPath:
        firstDefined(
          item,
          "otp_url_path",
          "otpUrlPath",
          "OTPURLPath",
          "mail_api_direct_link",
          "mailApiDirectLink",
          "MailAPIDirectLink",
        ) || alias.otpUrlPath || alias.directLinkPath,
    };
  });
  return {
    created,
    aliases: (rawAliases.length ? rawAliases : created.map((item) => item.alias)).map(
      normalizeAlias,
    ),
    count:
      Number(firstDefined(data, "count", "Count")) || created.length,
  };
}

export function normalizeAliasCreationJob(raw = {}) {
  const job = raw && Object.hasOwn(raw, "job") ? raw.job : raw;
  return job ? {
    ...job,
    target: Number(job.target) || 0,
    completed: Number(job.completed) || 0,
    status: job.status || "",
    last_error: job.last_error || "",
    next_run_at: job.next_run_at || null,
    entries: Array.isArray(job.entries) ? job.entries : [],
  } : null;
}
