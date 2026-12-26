import { tt } from "../../i18n/index.js";
import { firstDefined, integerAtLeast, listFrom, normalizeListPage } from "../helpers.js";
import { isPlainObject } from "../../utils/coerce.js";
import { MAX_PAGE_SIZE } from "../../utils/pagination.js";
import { ALIAS_DELETION_OPERATION_LABELS } from "../../utils/aliasDeletionJob.js";
import { F, normalizeRecord } from "./schema.js";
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

export * from "./schema.js";

const DELETION_RETRY_AT_RE = /^\d{4}-\d{2}-\d{2}T\d{2}:\d{2}:\d{2}(?:\.\d{1,9})?(?:Z|[+-]\d{2}:\d{2})$/;
const SERVICE_CODE_RE = /^[A-Za-z0-9_.-]{1,64}$/;

export function normalizeMailTransportValue(value, fallback = "imap") {
  const v = String(value ?? "").trim().toLowerCase();
  return v === "apple_native" || v === "webmail" || v === "none" || v === "imap" ? v : fallback;
}

export function normalizeSyncProgress(raw) {
  if (!isPlainObject(raw)) return null;
  return normalizeRecord(raw, {
    active: F.bool(false),
    source: F.str(""),
    stage: F.str(""),
    percentage: F.fn((v) => {
      const val = typeof v === "string" ? v.trim() : v;
      if (val === undefined || val === null || val === "") return null;
      const num = Number(val);
      return Number.isFinite(num) ? Math.min(100, Math.max(0, num)) : null;
    }),
    startedAt: F.isoDate(null),
    updatedAt: F.isoDate(null),
  });
}

function dedupePageItemKey(item) {
  if (!item || typeof item !== "object") return "";
  const id = firstDefined(item, "id", "ID", "alias_id", "aliasId", "AliasID");
  if (id !== undefined && id !== null && String(id).trim() !== "") return `id:${String(id).trim()}`;
  const address = firstDefined(item, "address", "Address", "email", "Email");
  if (address !== undefined && address !== null && String(address).trim() !== "") {
    return `addr:${String(address).trim().toLowerCase()}`;
  }
  return "";
}

export async function collectOffsetPages(fetchPage, options = {}) {
  const { throwOnTruncated = false, maxPages: rawMaxPages, ...fetchOptions } = options || {};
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
    const page = await fetchPage({ ...fetchOptions, limit: MAX_PAGE_SIZE, offset });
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
  Object.defineProperty(items, "truncated", { value: truncated, enumerable: false, configurable: true });
  Object.defineProperty(items, "completeness", { value: completeness, enumerable: false, configurable: true });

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
  if (!isPlainObject(candidate)) return false;
  return (
    firstDefined(candidate, "created_count", "createdCount", "updated_count", "updatedCount", "synced_count", "syncedCount", "fetched_count", "fetchedCount") !== undefined &&
    firstDefined(candidate, "active_total", "activeTotal", "ActiveTotal", "disabled_total", "disabledTotal", "DisabledTotal") === undefined
  );
}

export function normalizeAccountDetail(data = {}, options = {}) {
  const accountRaw = data?.account || data || {};
  const account = normalizeAccount(accountRaw);
  const topTransport = firstDefined(data, "mail_transport", "mailTransport");
  if (topTransport !== undefined) {
    account.mailTransport = normalizeMailTransportValue(
      topTransport,
      account.receiveMode || (account.mailboxType === "custom" ? "imap" : "apple_native"),
    );
  }
  const aliasPage = normalizeListPage(data, normalizeAlias, ["aliases"], options);
  const paginationRaw = isPlainObject(data?.pagination) ? data.pagination : {};
  const explicitTotal = integerAtLeast(
    firstDefined(paginationRaw, "total", "Total") ?? firstDefined(data, "total", "Total"),
    0,
    null,
  );
  const explicitHasMore =
    firstDefined(paginationRaw, "has_more", "hasMore", "HasMore") ??
    firstDefined(data, "has_more", "hasMore", "HasMore");
  const total = explicitTotal !== null ? explicitTotal : Math.max(account.aliasCount, aliasPage.total);

  const preferredAliasSummaryRaw = firstDefined(data, "alias_summary", "aliasSummary", "AliasSummary");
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
  if (aliasSummary && firstDefined(accountRaw, "disabled_alias_count", "disabledAliasCount", "DisabledAliasCount") == null) {
    account.disabledAliasCount = aliasSummary.disabledTotal;
  }

  const warmup = account.warmup || normalizeAccountWarmup(firstDefined(data, "warmup", "Warmup")) || null;
  const egressProfile =
    account.egressProfile ||
    normalizeProxyEgressProfile(firstDefined(data, "egress_profile", "egressProfile", "EgressProfile")) ||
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
    appleSession: normalizeAppleSession(firstDefined(data, "apple_session", "appleSession", "AppleSession")),
    autoCreation: normalizeAutoCreation(firstDefined(data, "auto_creation", "autoCreation", "AutoCreation")),
    syncPending: Boolean(firstDefined(data, "sync_pending", "syncPending", "SyncPending")),
  };
}

export function appleSessionResult(data = {}) {
  const appleSession = normalizeAppleSession(firstDefined(data, "apple_session", "appleSession", "AppleSession"));
  return {
    status: firstDefined(data, "status", "Status") || appleSession?.status || "",
    appleSession,
    flow: firstDefined(data, "flow", "Flow") || "",
    challengeId: firstDefined(data, "challenge_id", "challengeId", "ChallengeID") || "",
    ...(data?.verification ? { verification: data.verification } : {}),
  };
}

const numOrZero = (v) => Number(v) || 0;

export function normalizeSyncSummary(raw = {}) {
  const base = normalizeRecord(raw, {
    total: F.fn(numOrZero, "total", "discovered"),
    createdCount: F.fn(numOrZero, "created_count", "created"),
    existingCount: F.fn(numOrZero, "existing_count", "existing"),
    inactiveCount: F.fn(numOrZero, "inactive_count", "inactive"),
    importedDisabledCount: F.fn(numOrZero, "imported_disabled_count", "imported_disabled", "filtered_out_count"),
    conflictCount: F.fn(numOrZero, "conflict_count", "conflicts"),
  });
  const removed = firstDefined(raw, "removed_count", "removedCount");
  const warning = firstDefined(raw, "directory_warning", "directoryWarning");
  return {
    ...(removed != null ? { removedCount: Number(removed) || 0 } : {}),
    ...(warning ? { directoryWarning: warning } : {}),
    ...base,
  };
}

function normalizeAliasEnvelope(raw = {}, fallbackAlias = {}) {
  const alias = normalizeAlias(typeof fallbackAlias === "string" ? { address: fallbackAlias } : fallbackAlias);
  return {
    alias,
    apiKey: firstDefined(raw, "api_key", "apiKey", "APIKey") || alias.apiKey,
    otpUrlPath:
      firstDefined(raw, "otp_url_path", "otpUrlPath", "OTPURLPath", "mail_api_direct_link", "mailApiDirectLink", "MailAPIDirectLink") ||
      alias.otpUrlPath ||
      alias.directLinkPath,
  };
}

export function normalizeCreatedAlias(raw = {}) {
  return normalizeAliasEnvelope(raw, firstDefined(raw, "alias", "Alias") || {});
}

export function normalizeAutoCreationResult(data) {
  const nested = firstDefined(data, "auto_creation", "autoCreation", "AutoCreation");
  return normalizeAutoCreation(nested === undefined ? data : nested);
}

export function aliasMutationResult(data = {}) {
  return normalizeAliasEnvelope(data, data.alias || data);
}

export function normalizeAliasDeletionWait(raw) {
  if (!isPlainObject(raw)) return null;
  const accountId = firstDefined(raw, "account_id", "accountId", "AccountID");
  const aliasId = firstDefined(raw, "alias_id", "aliasId", "AliasID");
  const operation = firstDefined(raw, "operation", "Operation");
  const retryAt = firstDefined(raw, "retry_at", "retryAt", "RetryAt");
  const attempt = firstDefined(raw, "attempt", "Attempt");
  const maxAttempts = firstDefined(raw, "max_attempts", "maxAttempts", "MaxAttempts");
  if (
    ![accountId, aliasId].every((id) => Number.isSafeInteger(id) && id >= 0) ||
    (accountId === 0 && aliasId === 0) ||
    typeof operation !== "string" ||
    !Object.hasOwn(ALIAS_DELETION_OPERATION_LABELS, operation) ||
    typeof retryAt !== "string" ||
    !DELETION_RETRY_AT_RE.test(retryAt) ||
    !Number.isFinite(Date.parse(retryAt)) ||
    !Number.isSafeInteger(attempt) ||
    attempt < 1 ||
    attempt > 3 ||
    maxAttempts !== 3
  ) {
    return null;
  }
  const wait = { accountId, aliasId, operation, retryAt, attempt, maxAttempts };
  const httpStatus = firstDefined(raw, "http_status", "httpStatus", "HTTPStatus");
  const serviceCode = firstDefined(raw, "service_code", "serviceCode", "ServiceCode");
  if (Number.isSafeInteger(httpStatus) && httpStatus >= 100 && httpStatus <= 599) wait.httpStatus = httpStatus;
  if (typeof serviceCode === "string" && SERVICE_CODE_RE.test(serviceCode)) wait.serviceCode = serviceCode;
  return wait;
}

export function normalizeNativeTrustedPhone(raw = {}) {
  const rec = normalizeRecord(raw, {
    id: F.intMin(1, 0, "id", "phone_id"),
    lastTwoDigits: F.trim(""),
    maskedNumber: F.trim("", "number_with_dial_code", "obfuscated_number", "number"),
    explicitLabel: F.trim("", "label"),
  });
  return {
    id: rec.id,
    lastTwoDigits: rec.lastTwoDigits,
    ...(rec.maskedNumber ? { number: rec.maskedNumber } : {}),
    get label() {
      return (
        rec.explicitLabel ||
        (rec.lastTwoDigits
          ? tt(`受信任手机号（尾号 ${rec.lastTwoDigits}）`, `Trusted phone (ending in ${rec.lastTwoDigits})`)
          : rec.maskedNumber
            ? tt(`受信任手机号（${rec.maskedNumber}）`, `Trusted phone (${rec.maskedNumber})`)
            : tt(`受信任手机号 #${rec.id || 1}`, `Trusted phone #${rec.id || 1}`))
      );
    },
  };
}

export function extractMailboxBootstrapWarning(raw = {}) {
  if (!isPlainObject(raw)) return "";
  const verificationRaw = firstDefined(raw, "verification", "Verification");
  const verification = isPlainObject(verificationRaw) ? verificationRaw : null;
  return String(
    firstDefined(raw, "mailbox_bootstrap_warning", "mailboxBootstrapWarning", "MailboxBootstrapWarning") ||
      (verification
        ? firstDefined(verification, "mailbox_bootstrap_warning", "mailboxBootstrapWarning", "MailboxBootstrapWarning")
        : "") ||
      "",
  ).trim();
}

const SHARED_VERIFICATION_SCHEMA = {
  method: F.str("", "method", "verification_method"),
  selectedPhoneId: F.posIntOrNull("selected_phone_id", "phone_id"),
  trustedPhones: F.fn(
    (v) => (Array.isArray(v) ? v.map(normalizeNativeTrustedPhone).filter((p) => p.id > 0) : []),
    "trusted_phones",
    "phones",
  ),
  requestAfter: F.isoDate(null),
  autoVerified: F.bool(false),
  verificationOwner: F.str(""),
  localCodeEligible: F.bool(false),
  trustedDeviceCount: F.int(0),
  noTrustedDevices: F.bool(false),
  phoneDiscoveryDegraded: F.bool(false),
  mailboxBootstrapWarning: (src) => extractMailboxBootstrapWarning(src),
  trustedDeviceNames: F.strArr(),
};

export function normalizeUnifiedVerificationMeta(source = {}) {
  return normalizeRecord(source, SHARED_VERIFICATION_SCHEMA);
}

export function normalizeNativeAuthActionResult(raw = {}) {
  const src = isPlainObject(raw) ? raw : {};
  const sessionRaw = firstDefined(src, "session", "Session");
  const session = isPlainObject(sessionRaw) ? normalizeNativeAuthStatus(sessionRaw) : null;
  return normalizeRecord(src, {
    status: F.str(session?.status || ""),
    session: () => session,
    challengeId: F.str(""),
    method: F.str(""),
    selectedPhoneId: F.posIntOrNull(),
    trustedPhones: F.fn((v) => (Array.isArray(v) ? v.map(normalizeNativeTrustedPhone).filter((p) => p.id > 0) : [])),
    requestAfter: F.isoDate(null),
    expiresAt: F.isoDate(null),
    autoVerified: F.bool(false),
    verificationOwner: F.str(""),
    localCodeEligible: F.bool(false),
    trustedDeviceCount: F.int(0),
    noTrustedDevices: F.bool(false),
    phoneDiscoveryDegraded: F.bool(false),
    deviceCredentialsSynced: F.bool(false),
    deviceSyncWarning: F.str(""),
    mailboxBootstrapWarning: () => extractMailboxBootstrapWarning(src),
    trustedDeviceNames: F.strArr(),
  });
}

const FAMILY_OVERVIEW_SUMMARY_SCHEMA = {
  totalICloudAccounts: F.int(0, "total_icloud_accounts"),
  nativeAuthenticated: F.int(0),
  inFamily: F.int(0),
  organizers: F.int(0),
  sharedStorageActive: F.int(0),
  staleCount: F.int(0),
};

export function normalizeFamilyOverviewSummary(raw = {}) {
  return normalizeRecord(raw, FAMILY_OVERVIEW_SUMMARY_SCHEMA);
}

export function normalizeRandomAliasResult(data = {}) {
  const rawCreated = listFrom(data, "created", "items");
  const rawAliases = listFrom(data, "aliases");
  const created = rawCreated.map((item) => normalizeAliasEnvelope(item, firstDefined(item, "alias", "Alias") || item));
  return {
    created,
    aliases: (rawAliases.length ? rawAliases : created.map((item) => item.alias)).map(normalizeAlias),
    count: Number(firstDefined(data, "count", "Count")) || created.length,
  };
}

export function normalizeAliasCreationJob(raw = {}) {
  const job = raw && Object.hasOwn(raw, "job") ? raw.job : raw;
  return job
    ? {
        ...job,
        target: Number(job.target) || 0,
        completed: Number(job.completed) || 0,
        status: job.status || "",
        last_error: job.last_error || "",
        next_run_at: job.next_run_at || null,
        entries: Array.isArray(job.entries) ? job.entries : [],
      }
    : null;
}
