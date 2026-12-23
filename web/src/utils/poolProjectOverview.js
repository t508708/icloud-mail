function toNonNegInt(value) {
  const num = Number(value);
  return Number.isFinite(num) && num >= 0 ? Math.trunc(num) : 0;
}

export function normalizeProjectOverview(raw = {}) {
  const src = raw && typeof raw === "object" ? raw : {};
  return {
    clientId: String(src.client_id ?? src.clientId ?? "").trim(),
    project: String(src.project ?? "").trim(),
    enabled: src.enabled !== false,
    expired: Boolean(src.expired),
    webhookEnabled: Boolean(src.webhook_enabled ?? src.webhookEnabled),
    poolAvailable: toNonNegInt(src.pool_available ?? src.poolAvailable),
    claimableNow: toNonNegInt(src.claimable_now ?? src.claimableNow),
    claimableLimitReason: String(src.claimable_limit_reason ?? src.claimableLimitReason ?? "").trim(),
    usedActive: toNonNegInt(src.used_active ?? src.usedActive),
    usedSuspended: toNonNegInt(src.used_suspended ?? src.usedSuspended),
    leasingNow: toNonNegInt(src.leasing_now ?? src.leasingNow),
    sharedAliases: toNonNegInt(src.shared_aliases ?? src.sharedAliases),
    quotaOccupied: toNonNegInt(src.quota_occupied ?? src.quotaOccupied),
    totalUsedAllTime: toNonNegInt(src.total_used_all_time ?? src.totalUsedAllTime),
    totalClaimsAllTime: toNonNegInt(src.total_claims_all_time ?? src.totalClaimsAllTime),
    claimsToday: toNonNegInt(src.claims_today ?? src.claimsToday),
    claims24h: toNonNegInt(src.claims_24h ?? src.claims24h),
    claimsInWindow: toNonNegInt(src.claims_in_window ?? src.claimsInWindow),
    webhookDeliveredInWindow: toNonNegInt(
      src.webhook_delivered_in_window ?? src.webhookDeliveredInWindow,
    ),
    webhookFailedInWindow: toNonNegInt(src.webhook_failed_in_window ?? src.webhookFailedInWindow),
    lastClaimAt: src.last_claim_at ?? src.lastClaimAt ?? null,
  };
}

export function indexProjectOverviews(payload = {}) {
  const src = payload && typeof payload === "object" ? payload : {};
  const list = Array.isArray(src.projects) ? src.projects : [];
  const byClientId = new Map();
  for (const item of list) {
    const normalized = normalizeProjectOverview(item);
    if (normalized.clientId) byClientId.set(normalized.clientId, normalized);
  }
  const hasPoolAvailable = src.pool_available !== undefined && src.pool_available !== null;
  return {
    days: toNonNegInt(src.days) || 7,
    poolAvailable: hasPoolAvailable ? toNonNegInt(src.pool_available) : null,
    byClientId,
    list: Array.from(byClientId.values()),
  };
}

export function resolveClientOverview(row, overviewMap, fallbackPoolAvailable = null) {
  const clientId = String(row?.id ?? row?.client_id ?? "").trim();
  if (clientId && overviewMap instanceof Map && overviewMap.has(clientId)) {
    return overviewMap.get(clientId);
  }
  const enabled = row?.enabled !== false;
  const expiresAt = row?.expires_at ?? row?.expiresAt;
  const expired = Boolean(expiresAt && Number.isFinite(Date.parse(expiresAt)) && Date.parse(expiresAt) <= Date.now());
  const poolAvail = fallbackPoolAvailable === null || fallbackPoolAvailable === undefined ? 0 : toNonNegInt(fallbackPoolAvailable);
  let claimableNow = poolAvail;
  let claimableLimitReason = "";
  if (!enabled) {
    claimableNow = 0;
    claimableLimitReason = "disabled";
  } else if (expired) {
    claimableNow = 0;
    claimableLimitReason = "expired";
  } else if (claimableNow === 0 && fallbackPoolAvailable !== null && fallbackPoolAvailable !== undefined) {
    claimableLimitReason = "pool_empty";
  }
  return {
    clientId,
    project: String(row?.project ?? row?.name ?? "").trim(),
    enabled,
    expired,
    webhookEnabled: Boolean(row?.webhook_enabled ?? row?.webhookEnabled),
    poolAvailable: poolAvail,
    claimableNow,
    claimableLimitReason,
    usedActive: 0,
    usedSuspended: 0,
    leasingNow: 0,
    sharedAliases: 0,
    quotaOccupied: 0,
    totalUsedAllTime: 0,
    totalClaimsAllTime: 0,
    claimsToday: 0,
    claims24h: 0,
    claimsInWindow: 0,
    webhookDeliveredInWindow: 0,
    webhookFailedInWindow: 0,
    lastClaimAt: null,
  };
}

export function resolveClaimableTone(overview) {
  const reason = String(overview?.claimableLimitReason || "");
  if (reason === "disabled" || reason === "expired") return "muted";
  if (reason === "pool_empty") return "danger";
  if (reason === "daily_limit" || reason === "active_limit") {
    return toNonNegInt(overview?.claimableNow) === 0 ? "danger" : "warning";
  }
  return toNonNegInt(overview?.claimableNow) > 0 ? "success" : "muted";
}

export function summarizePoolProjects(clients = [], overviewMap = new Map(), poolAvailable = null) {
  const safeClients = Array.isArray(clients) ? clients : [];
  let enabledProjects = 0;
  let activeProjects = 0;
  let totalUsedActive = 0;
  let totalUsedSuspended = 0;
  let totalLeasingNow = 0;
  let totalSharedAliases = 0;
  let totalClaimsInWindow = 0;
  let totalUsedAllTime = 0;
  const highlighted = [];
  const seen = new Set();

  for (const row of safeClients) {
    const ov = resolveClientOverview(row, overviewMap, poolAvailable);
    if (ov.clientId) seen.add(ov.clientId);
    if (row?.enabled !== false) enabledProjects += 1;
    totalUsedActive += ov.usedActive;
    totalUsedSuspended += ov.usedSuspended;
    totalLeasingNow += ov.leasingNow;
    totalSharedAliases += ov.sharedAliases;
    totalClaimsInWindow += ov.claimsInWindow;
    totalUsedAllTime += ov.totalUsedAllTime;

    const hasSignal =
      ov.usedActive > 0 ||
      ov.usedSuspended > 0 ||
      ov.leasingNow > 0 ||
      ov.sharedAliases > 0 ||
      ov.claimsInWindow > 0;
    if (hasSignal) {
      activeProjects += 1;
      highlighted.push({
        clientId: ov.clientId,
        project: ov.project || String(row?.project ?? row?.name ?? ""),
        usedActive: ov.usedActive,
        usedSuspended: ov.usedSuspended,
        leasingNow: ov.leasingNow,
        sharedAliases: ov.sharedAliases,
        claimsInWindow: ov.claimsInWindow,
        score: ov.claimsInWindow * 100000 + ov.leasingNow * 10000 + ov.usedActive * 10 + ov.sharedAliases,
      });
    }
  }

  if (overviewMap instanceof Map) {
    for (const [id, ov] of overviewMap.entries()) {
      if (seen.has(id)) continue;
      totalUsedActive += ov.usedActive;
      totalUsedSuspended += ov.usedSuspended;
      totalLeasingNow += ov.leasingNow;
      totalSharedAliases += ov.sharedAliases;
      totalClaimsInWindow += ov.claimsInWindow;
      totalUsedAllTime += ov.totalUsedAllTime;
      if (ov.usedActive > 0 || ov.usedSuspended > 0 || ov.leasingNow > 0 || ov.sharedAliases > 0 || ov.claimsInWindow > 0) {
        activeProjects += 1;
        highlighted.push({
          clientId: ov.clientId,
          project: ov.project,
          usedActive: ov.usedActive,
          usedSuspended: ov.usedSuspended,
          leasingNow: ov.leasingNow,
          sharedAliases: ov.sharedAliases,
          claimsInWindow: ov.claimsInWindow,
          score: ov.claimsInWindow * 100000 + ov.leasingNow * 10000 + ov.usedActive * 10 + ov.sharedAliases,
        });
      }
    }
  }

  highlighted.sort((a, b) => b.score - a.score || a.project.localeCompare(b.project));
  return {
    sharedPoolAvailable: poolAvailable === null || poolAvailable === undefined ? null : toNonNegInt(poolAvailable),
    totalProjects: safeClients.length,
    enabledProjects,
    activeProjects,
    totalUsedActive,
    totalUsedSuspended,
    totalLeasingNow,
    totalSharedAliases,
    totalClaimsInWindow,
    totalUsedAllTime,
    highlightedProjects: highlighted.slice(0, 8),
  };
}

export function summarizePoolAccountAutoEnroll(accounts = []) {
  const list = Array.isArray(accounts) ? accounts : [];
  let enabledTotal = 0;
  let disabledAutoEnrollCount = 0;
  let unenrolledAliasesTotal = 0;
  let accountsWithUnenrolled = 0;

  for (const row of list) {
    if (row?.enabled === false) continue;
    enabledTotal += 1;
    if (!row?.auto_enroll) disabledAutoEnrollCount += 1;
    const missing = toNonNegInt(row?.unenrolled_eligible);
    if (missing > 0) {
      unenrolledAliasesTotal += missing;
      accountsWithUnenrolled += 1;
    }
  }
  return {
    enabledTotal,
    disabledAutoEnrollCount,
    unenrolledAliasesTotal,
    accountsWithUnenrolled,
    needsAttention: disabledAutoEnrollCount > 0 || unenrolledAliasesTotal > 0,
  };
}

export function resolvePoolMembersScopeBreakdown(members = {}) {
  const src = members && typeof members === "object" ? members : {};
  const rawSuspended = src.suspended_count ?? src.suspendedCount;
  const rawDisabledAlias = src.disabled_alias_count ?? src.disabledAliasCount;
  const rawUnpooledEligible = src.unpooled_eligible_count ?? src.unpooledEligibleCount;
  const hasSplitFields =
    (rawSuspended !== undefined && rawSuspended !== null) ||
    (rawDisabledAlias !== undefined && rawDisabledAlias !== null) ||
    (rawUnpooledEligible !== undefined && rawUnpooledEligible !== null);
  return {
    hasSplitFields,
    suspendedCount: toNonNegInt(rawSuspended),
    disabledAliasCount: toNonNegInt(rawDisabledAlias),
    unpooledEligibleCount: toNonNegInt(rawUnpooledEligible),
    excludedInactiveCount: toNonNegInt(src.excluded_inactive_count ?? src.excludedInactiveCount),
  };
}
