import { tt } from "../i18n/index.js";

const ON_DEMAND_BUSINESS_CAPABILITIES = new Set(["store", "icloud_plus"]);

export function isOnDemandBusinessCapability(key) {
  return ON_DEMAND_BUSINESS_CAPABILITIES.has(String(key || "").trim().toLowerCase());
}

export function isAccountDisabled(account) {
  return Boolean(account && (account.enabled === false || account.enabled === 0));
}

export function filterMemberAccountIds(key, ids, accounts = []) {
  if (!Array.isArray(ids) || ids.length === 0 || !Array.isArray(accounts) || accounts.length === 0) {
    return Array.isArray(ids) ? ids : [];
  }
  const onDemand = isOnDemandBusinessCapability(key);
  const excludedIds = new Set(
    accounts
      .filter(
        (account) =>
          isAccountDisabled(account) ||
          (onDemand && String(account?.accountRole || account?.account_role || "").trim().toLowerCase() === "member"),
      )
      .map((account) => String(account.id)),
  );
  return excludedIds.size > 0 ? ids.filter((id) => !excludedIds.has(String(id))) : ids;
}

export function humanizeStandbyReasonCode(code) {
  const normalized = String(code || "").trim().toLowerCase();
  if (normalized === "standby_session_failed") {
    return tt(
      "冷备会话认证失效、已撤销或处于上游退避状态，触发后端冷备失活判定。",
      "Standby session failed authentication, was revoked, or hit backoff.",
    );
  }
  if (normalized === "standby_stale") {
    return tt(
      "该账号在当前冷备通道的最近成功确认时间已超过 72 小时，触发后端冷备失活判定。",
      "Last successful confirmation on this standby channel exceeded 72 hours.",
    );
  }
  if (normalized === "standby_missing_timestamp") {
    return tt(
      "通道处于就绪态但缺少 last_success_at / updated_at 有效确认时间戳，触发后端冷备失活判定（非业务故障）。",
      "Channel is ready but lacks a valid confirmation timestamp, triggering standby_degraded (not an outage).",
    );
  }
  if (normalized === "standby_multiple") {
    return tt(
      "当前通道同时存在冷备会话失效、超 72 小时未确认或缺确认时间戳等多重原因，后端将其列入冷备失活名单。",
      "Multiple standby degradation causes detected (failed session, >72h stale, or missing timestamp).",
    );
  }
  return "";
}

/**
 * Extracts backend standby_degraded attribution (account_ids + reason_code) for a capability.
 * In mixed-role scenarios apple_recent can list the healthy primary entry ("icloud_web") before
 * the degraded companion entry ("icloud_web_standby"); always prioritize standby_degraded entries.
 */
export function extractStandbyDegradedContext(key, tile = {}, selfCheck = null, accounts = []) {
  const matching = Array.isArray(selfCheck?.apple_recent)
    ? selfCheck.apple_recent.filter((item) => {
        const name = String(item?.name || item?.capability || item?.key || "").trim().toLowerCase();
        return name === key || name === `standby:${key}` || name === `${key}_standby`;
      })
    : [];
  const degradedEntries = matching.filter(
    (item) => String(item?.status || "").trim().toLowerCase() === "standby_degraded",
  );
  const isStandbyName = (item) => {
    const name = String(item?.name || item?.capability || item?.key || "").trim().toLowerCase();
    return name === `${key}_standby` || name === `standby:${key}`;
  };
  const standbyNamedEntry = matching.find(isStandbyName) || null;
  const primaryRecentEntry =
    matching.find((item) => String(item?.name || item?.capability || item?.key || "").trim().toLowerCase() === key) ||
    null;
  const standbyDegradedEntry = degradedEntries.find(isStandbyName) || degradedEntries[0] || null;

  const tileReportsStandbyDegraded = Boolean(
    tile?.standbyDegraded || tile?.companionStandbyDegraded || degradedEntries.length > 0,
  );
  const capRecent =
    primaryRecentEntry ||
    standbyDegradedEntry ||
    standbyNamedEntry ||
    selfCheck?.apple_capabilities_recent?.[key] ||
    selfCheck?.apple_capabilities_recent?.[tile?.key] ||
    null;
  const standbyDetail =
    standbyDegradedEntry ||
    selfCheck?.standby_degraded_details?.[key] ||
    selfCheck?.standby_capabilities?.[key] ||
    selfCheck?.capabilities?.[key] ||
    standbyNamedEntry ||
    capRecent ||
    null;

  const rawBackendAccountIds = [
    ...(Array.isArray(tile?.degradedAccountIds) ? tile.degradedAccountIds : []),
    ...(Array.isArray(tile?.accountIds) ? tile.accountIds : []),
    ...degradedEntries.flatMap((entry) => [
      ...(Array.isArray(entry?.account_ids) ? entry.account_ids : []),
      ...(Array.isArray(entry?.accountIds) ? entry.accountIds : []),
    ]),
    ...(Array.isArray(standbyDetail?.account_ids) ? standbyDetail.account_ids : []),
    ...(Array.isArray(standbyDetail?.accountIds) ? standbyDetail.accountIds : []),
  ];
  const filteredBackendAccountIds = filterMemberAccountIds(key, rawBackendAccountIds, accounts);
  const backendDegradedAccountIds = filteredBackendAccountIds.length
    ? new Set(filteredBackendAccountIds.map((id) => String(id)))
    : null;
  const backendDegradedReason = String(
    tile?.degradedReason ||
      standbyDegradedEntry?.reason_code ||
      standbyDetail?.reason_code ||
      standbyDetail?.degraded_reason ||
      standbyDetail?.reason ||
      "",
  ).trim();
  const reasonNorm = backendDegradedReason.toLowerCase();
  const allFlaggedExcluded = rawBackendAccountIds.length > 0 && filteredBackendAccountIds.length === 0;
  const effectiveTileReportsStandbyDegraded = isOnDemandBusinessCapability(key)
    ? Boolean(
        tileReportsStandbyDegraded &&
          !allFlaggedExcluded &&
          reasonNorm !== "standby_stale" &&
          reasonNorm !== "standby_missing_timestamp" &&
          (reasonNorm === "standby_session_failed" || Boolean(tile?.standbyDegraded && !reasonNorm)),
      )
    : Boolean(tileReportsStandbyDegraded && !allFlaggedExcluded);

  return {
    tileReportsStandbyDegraded: effectiveTileReportsStandbyDegraded,
    capRecent,
    backendDegradedAccountIds,
    backendDegradedReason,
  };
}
