export const ALIAS_FULL_THRESHOLD = 740;
export const FAMILY_MAX_MEMBERS = 6;

export const VALID_ALIAS_BUCKETS = new Set(["all", "zero", "under_740", "full_740"]);
export const VALID_FAMILY_STATUSES = new Set([
  "all",
  "not_joined",
  "organizer",
  "organizer_open",
  "organizer_full",
  "member",
]);

export function normalizeAliasBucket(raw) {
  const clean = String(raw ?? "").trim().toLowerCase();
  return VALID_ALIAS_BUCKETS.has(clean) ? clean : "all";
}

export function normalizeFamilyStatusFilter(raw) {
  const clean = String(raw ?? "").trim().toLowerCase();
  return VALID_FAMILY_STATUSES.has(clean) ? clean : "all";
}

export function isAliasCountFull(rowOrCount) {
  const count = typeof rowOrCount === "number" ? rowOrCount : Number(rowOrCount?.aliasCount ?? rowOrCount?.alias_count ?? 0);
  return Number.isFinite(count) && count >= ALIAS_FULL_THRESHOLD;
}

export function resolveAccountFamilyStatus(row) {
  if (!row || row.mailboxType === "custom") return "";
  const raw = String(row.familyMembershipStatus ?? row.family_membership_status ?? "").trim().toLowerCase();
  if (raw === "organizer" || raw === "member" || raw === "not_joined") return raw;
  if (row.snapshot?.organizer) return "organizer";
  if (row.snapshot?.member) return "member";
  return "not_joined";
}

export function resolveFamilySeats(row) {
  const status = resolveAccountFamilyStatus(row);
  if (status !== "organizer") {
    return { status, current: 0, max: FAMILY_MAX_MEMBERS, remaining: 0, isFull: false };
  }
  const rawCount = Number(row?.familyMembersCount ?? row?.family_members_count ?? row?.snapshot?.membersCount ?? 0);
  const current = Math.max(1, Number.isFinite(rawCount) && rawCount > 0 ? Math.trunc(rawCount) : 1);
  const remaining = Math.max(0, FAMILY_MAX_MEMBERS - current);
  return {
    status,
    current,
    max: FAMILY_MAX_MEMBERS,
    remaining,
    isFull: remaining <= 0,
  };
}

export const QUICK_FILTER_PRESETS = Object.freeze([
  {
    key: "all",
    aliasBucket: "all",
    familyStatus: "all",
    labelZh: "全部",
    labelEn: "All",
  },
  {
    key: "unassigned_zero",
    aliasBucket: "zero",
    familyStatus: "not_joined",
    labelZh: "待分配新号 (0邮箱·未入组)",
    labelEn: "Fresh Unassigned (0 · No Family)",
  },
  {
    key: "assignable_under_740",
    aliasBucket: "under_740",
    familyStatus: "not_joined",
    labelZh: "可拉入 (<740·未入组)",
    labelEn: "Ready to Join (<740 · No Family)",
  },
  {
    key: "organizer_open",
    aliasBucket: "all",
    familyStatus: "organizer_open",
    labelZh: "有空位家庭组 (<6/6)",
    labelEn: "Open Families (<6/6)",
  },
  {
    key: "full_740",
    aliasBucket: "full_740",
    familyStatus: "all",
    labelZh: "已满额 (≥740)",
    labelEn: "Full (≥740)",
  },
]);

export function resolveActiveQuickPreset({ aliasBucket = "all", familyStatus = "all" } = {}) {
  const ab = normalizeAliasBucket(aliasBucket);
  const fs = normalizeFamilyStatusFilter(familyStatus);
  const hit = QUICK_FILTER_PRESETS.find((preset) => preset.aliasBucket === ab && preset.familyStatus === fs);
  return hit ? hit.key : "";
}

export function resolveAccountMarketKey(row) {
  const code = String(row?.marketCode ?? row?.market_code ?? "").trim().toUpperCase();
  if (code) return code;
  const label = String(row?.marketLabel ?? row?.market_label ?? row?.regionLabel ?? row?.region_label ?? "").trim().toUpperCase();
  if (label) return label;
  return String(row?.region ?? "").trim().toUpperCase();
}

export function isMarketLocallyCompatible(a, b) {
  const ka = resolveAccountMarketKey(a);
  const kb = resolveAccountMarketKey(b);
  if (!ka || !kb) return true;
  return ka === kb;
}

export function isNativeAuthenticated(row) {
  if (!row) return false;
  if (typeof row.nativeAuthenticated === "boolean") return row.nativeAuthenticated;
  const status = String(row.nativeSessionStatus ?? row.native_session_status ?? row.nativeStatus ?? row.native_status ?? "")
    .trim()
    .toLowerCase();
  if (!status) return true; // 未知时由后端权威判定，不前端误拦截
  return status === "authenticated";
}

/**
 * 过滤并排序组织者拉人候选列表（支持隐藏 ≥740、0 邮箱过滤、角色筛选、关键词搜索）。
 */
export function filterAndSortInviteCandidates(
  candidates = [],
  {
    hideFull740 = true,
    aliasFilter = "all", // all | zero | under_740 | full_740
    roleFilter = "all", // all | primary | member
    onlyEligible = true,
    query = "",
  } = {},
) {
  const list = Array.isArray(candidates) ? candidates : [];
  const needle = String(query || "").trim().toLowerCase();
  let hiddenFullCount = 0;

  const filtered = [];
  for (const item of list) {
    if (!item) continue;
    const count = Number(item.aliasCount ?? item.alias_count ?? 0) || 0;
    const isFull = count >= ALIAS_FULL_THRESHOLD;

    if (onlyEligible && !item.eligibleLocal) continue;
    if (roleFilter === "primary" && item.accountRole !== "primary") continue;
    if (roleFilter === "member" && item.accountRole !== "member") continue;

    if (aliasFilter === "zero" && count !== 0) continue;
    if (aliasFilter === "under_740" && isFull) {
      hiddenFullCount += 1;
      continue;
    }
    if (aliasFilter === "full_740" && !isFull) continue;
    if (aliasFilter === "all" && hideFull740 && isFull) {
      hiddenFullCount += 1;
      continue;
    }

    if (needle) {
      const hay = `${item.email || ""} ${item.name || ""} ${item.marketLabel || ""} ${item.regionLabel || ""}`.toLowerCase();
      if (!hay.includes(needle)) continue;
    }

    filtered.push({
      ...item,
      aliasCount: count,
      isFull740: isFull,
    });
  }

  // 排序：可拉入优先 -> 0 隐私邮箱优先 -> 隐私邮箱数升序 -> 子号优先 -> ID 升序
  filtered.sort((a, b) => {
    if (Boolean(a.eligibleLocal) !== Boolean(b.eligibleLocal)) return a.eligibleLocal ? -1 : 1;
    const aZero = a.aliasCount === 0 ? 0 : 1;
    const bZero = b.aliasCount === 0 ? 0 : 1;
    if (aZero !== bZero) return aZero - bZero;
    if (a.aliasCount !== b.aliasCount) return a.aliasCount - b.aliasCount;
    if (a.accountRole !== b.accountRole) return a.accountRole === "member" ? -1 : 1;
    return Number(a.accountId || 0) - Number(b.accountId || 0);
  });

  return {
    items: filtered,
    hiddenFullCount,
  };
}

/**
 * 过滤并排序可选目标家庭组织者列表（供单号入组或批量入组使用）。
 */
export function filterAndSortTargetOrganizers(
  accounts = [],
  {
    excludeAccountIds = [],
    referenceAccount = null,
    query = "",
    onlyOpen = true,
  } = {},
) {
  const excluded = new Set((excludeAccountIds || []).map((id) => Number(id)));
  const needle = String(query || "").trim().toLowerCase();
  const refMarket = referenceAccount ? resolveAccountMarketKey(referenceAccount) : "";
  const list = [];

  for (const row of Array.isArray(accounts) ? accounts : []) {
    if (!row || row.mailboxType === "custom" || row.enabled === false) continue;
    if (excluded.has(Number(row.id))) continue;
    const seats = resolveFamilySeats(row);
    if (seats.status !== "organizer") continue;
    if (onlyOpen && seats.isFull) continue;

    if (needle) {
      const hay = `${row.email || ""} ${row.name || ""} ${row.marketLabel || ""} ${row.regionLabel || ""}`.toLowerCase();
      if (!hay.includes(needle)) continue;
    }

    const rowMarket = resolveAccountMarketKey(row);
    const marketKnown = Boolean(refMarket && rowMarket);
    const marketCompatible = !marketKnown || refMarket === rowMarket;
    const nativeReady = isNativeAuthenticated(row);

    list.push({
      ...row,
      seats,
      marketCompatible,
      marketMismatch: marketKnown && !marketCompatible,
      nativeReady,
    });
  }

  // 排序：原生已登且同区有空位优先 -> 剩余空位降序 -> 邮箱升序
  list.sort((a, b) => {
    const aScore = (a.nativeReady ? 2 : 0) + (a.marketCompatible ? 4 : 0) + (!a.seats.isFull ? 1 : 0);
    const bScore = (b.nativeReady ? 2 : 0) + (b.marketCompatible ? 4 : 0) + (!b.seats.isFull ? 1 : 0);
    if (aScore !== bScore) return bScore - aScore;
    if (a.seats.remaining !== b.seats.remaining) return b.seats.remaining - a.seats.remaining;
    return String(a.email || "").localeCompare(String(b.email || ""));
  });

  return list;
}

/**
 * 批量入组前置校验：标记每个选中账号的冲突原因（已在组 / 停用 / 自定义域 / 同组织者 / 地区不符 / 未登原生 / ≥740 提示）。
 */
export function evaluateBatchJoinTargets(selectedAccounts = [], organizer = null) {
  const orgId = Number(organizer?.id || 0);
  const seats = organizer ? resolveFamilySeats(organizer) : { remaining: FAMILY_MAX_MEMBERS - 1, isFull: false };
  const items = [];
  let readyCount = 0;
  let blockerCount = 0;
  let full740WarnCount = 0;

  for (const row of Array.isArray(selectedAccounts) ? selectedAccounts : []) {
    if (!row) continue;
    const status = resolveAccountFamilyStatus(row);
    const aliasCount = Number(row.aliasCount ?? 0) || 0;
    const isFull740 = aliasCount >= ALIAS_FULL_THRESHOLD;
    let blockerCode = "";

    if (row.mailboxType === "custom") {
      blockerCode = "custom_mailbox";
    } else if (row.enabled === false) {
      blockerCode = "disabled";
    } else if (orgId > 0 && Number(row.id) === orgId) {
      blockerCode = "same_as_organizer";
    } else if (status === "organizer") {
      blockerCode = "already_organizer";
    } else if (status === "member") {
      blockerCode = "already_member";
    } else if (!isNativeAuthenticated(row)) {
      blockerCode = "native_login_required";
    } else if (organizer && !isMarketLocallyCompatible(organizer, row)) {
      blockerCode = "region_mismatch";
    }

    if (blockerCode) {
      blockerCount += 1;
    } else {
      readyCount += 1;
      if (isFull740) full740WarnCount += 1;
    }

    items.push({
      account: row,
      accountId: Number(row.id),
      aliasCount,
      isFull740,
      blockerCode,
      canJoin: !blockerCode,
    });
  }

  const exceedsSeats = Boolean(organizer && readyCount > seats.remaining);
  return {
    items,
    readyCount,
    blockerCount,
    full740WarnCount,
    remainingSeats: seats.remaining,
    exceedsSeats,
  };
}
