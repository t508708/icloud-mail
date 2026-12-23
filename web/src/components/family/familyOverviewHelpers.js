import { t, tt } from "../../i18n/index.js";
import { resolveFamilyMembershipStatus } from "../../utils/accountFamilyTree.js";
import { resolveFamilyRolePresentation } from "./familyCapabilities.js";
import {
  PURE_HAN_RE,
  deriveFamilyPoolGroupKey,
  formatCapacity,
  isPersonalStorageMember,
  resolveMemberDisambiguator,
  resolveMemberDisplayName,
  resolveMemberEmailLabel,
  resolveMemberPrimaryName,
  resolveMemberRemainingCapacity,
  resolveMemberStorageMode,
  resolveMemberUsageBytes,
  resolveMemberUsageInfo,
  resolveQuotaAndPoolUsed,
  sanitizeMemberNameCandidate,
} from "./familyMemberCore.js";
import { reconcileFamilyOverviewItems } from "./familyOverviewReconcile.js";

export {
  PURE_HAN_RE,
  deriveFamilyPoolGroupKey,
  formatCapacity,
  isPersonalStorageMember,
  reconcileFamilyOverviewItems,
  resolveFamilyMembershipStatus,
  resolveMemberDisambiguator,
  resolveMemberDisplayName,
  resolveMemberEmailLabel,
  resolveMemberPrimaryName,
  resolveMemberRemainingCapacity,
  resolveMemberStorageMode,
  resolveMemberUsageBytes,
  resolveMemberUsageInfo,
  resolveQuotaAndPoolUsed,
  sanitizeMemberNameCandidate,
};

export const FAMILY_COLUMNS = Object.freeze([
  { key: "account", title: "Apple 账号", titleEn: "Account", width: 310, minWidth: 290, flexGrow: 3, sortableKey: "email" },
  { key: "nativeStatus", title: "设备连接", titleEn: "Device Session", width: 108, minWidth: 92, flexGrow: 1, sortableKey: "status" },
  { key: "role", title: "家庭角色", titleEn: "Family Role", width: 176, minWidth: 156, flexGrow: 1.4, sortableKey: "role" },
  { key: "members", title: "家庭成员", titleEn: "Family Members", width: 380, minWidth: 300, flexGrow: 3.2, align: "left", sortableKey: "member_count" },
  { key: "storage", title: "存储空间", titleEn: "Storage", width: 184, minWidth: 144, flexGrow: 1.8 },
  { key: "checkedAt", title: "最近刷新", titleEn: "Last Checked", width: 148, minWidth: 124, flexGrow: 1 },
  { key: "actions", title: "操作", titleEn: "Actions", width: 224, minWidth: 204, align: "right", fixed: "right" },
]);

export function getLocalizedFamilyColumns() { return FAMILY_COLUMNS.map((col) => ({ ...col, title: tt(col.title, col.titleEn) })); }

export const FAMILY_SORT_OPTIONS = Object.freeze([
  { key: "email", label: "账号", labelEn: "Account" },
  { key: "status", label: "连接状态", labelEn: "Session" },
  { key: "role", label: "家庭角色", labelEn: "Role" },
  { key: "member_count", label: "成员数", labelEn: "Members" },
]);
export function getLocalizedFamilySortOptions() { return FAMILY_SORT_OPTIONS.map((opt) => ({ ...opt, label: tt(opt.label, opt.labelEn) })); }

export const FAMILY_SUMMARY_CARDS = Object.freeze([
  { key: "totalICloudAccounts", label: "iCloud 账号", labelEn: "iCloud Accounts", filter: "all" },
  { key: "nativeAuthenticated", label: "设备已连接", labelEn: "Device Connected", filter: "authenticated" },
  { key: "inFamily", label: "已在家庭中", labelEn: "In Family", filter: "in_family" },
  { key: "organizers", label: "家庭组织者", labelEn: "Organizers", filter: "organizer" },
  { key: "sharedStorageActive", label: "共享池已启用", labelEn: "Shared Pool On", filter: "shared_storage" },
  { key: "staleCount", label: "快照待刷新", labelEn: "Needs Refresh", filter: "stale" },
]);
export function getLocalizedFamilySummaryCards() { return FAMILY_SUMMARY_CARDS.map((card) => ({ ...card, label: tt(card.label, card.labelEn) })); }

export const BACKEND_FAMILY_ROLE_FILTERS = Object.freeze(["all", "organizer", "member", "none", "unconnected"]);
const BACKEND_ROLE_SET = new Set(BACKEND_FAMILY_ROLE_FILTERS);
export function isFamilyRowStale(row) { return Boolean(row?.stale || row?.snapshot?.stale); }
export function resolveBackendFamilyRole(filterValue) {
  const normalized = String(filterValue || "all").trim() || "all";
  return BACKEND_ROLE_SET.has(normalized) ? normalized : "all";
}
export function isClientSideFamilyFilter(filterValue) {
  const normalized = String(filterValue || "all").trim() || "all";
  return !BACKEND_ROLE_SET.has(normalized);
}

export function isFamilyOrganizerRow(row) { return resolveFamilyMembershipStatus(row) === "organizer"; }
export function isFamilyMemberOnlyRow(row) { return resolveFamilyMembershipStatus(row) === "member"; }
export function isFamilyInGroupRow(row) {
  const status = resolveFamilyMembershipStatus(row);
  return status === "organizer" || status === "member";
}
function alignSnapshotWithMembership(snapshot, row = null) {
  if (!row) return snapshot;
  const status = resolveFamilyMembershipStatus(row);
  if (status === "unverified") return snapshot ? { ...snapshot, member: false, organizer: false } : null;
  if (!snapshot) {
    if (status === "organizer") return { member: true, organizer: true };
    if (status === "member") return { member: true, organizer: false };
    return null;
  }
  const inGroup = status === "organizer" || status === "member";
  const isOrg = status === "organizer";
  if (Boolean(snapshot.member) === inGroup && Boolean(snapshot.organizer) === isOrg) return snapshot;
  return { ...snapshot, member: inGroup, organizer: isOrg };
}

export function matchesFamilyOverviewFilter(row, filterValue = "all") {
  const normalized = String(filterValue || "all").trim() || "all";
  if (normalized === "all") return true;
  if (normalized === "stale") return isFamilyRowStale(row);
  const status = resolveFamilyMembershipStatus(row);
  if (normalized === "organizer") return status === "organizer";
  if (normalized === "member") return status === "member";
  if (normalized === "in_family") return status === "organizer" || status === "member";
  if (normalized === "none") return status === "not_joined";
  if (normalized === "authenticated") return row?.nativeStatus === "authenticated";
  if (normalized === "unconnected") return row?.nativeStatus !== "authenticated";
  if (normalized === "shared_storage") return Boolean(row?.snapshot?.storageEnabled && row?.snapshot?.storageParticipating);
  return true;
}

export function nextSummaryCardFilter(currentFilter, cardFilter) {
  const current = String(currentFilter || "all").trim() || "all";
  const target = String(cardFilter || "all").trim() || "all";
  if (target === "all") return "all";
  return current === target ? "all" : target;
}

const CLIENT_FILTER_PAGE_BATCH = 500;
const CLIENT_FILTER_SAFETY_MAX_ITEMS = 250_000;

export async function collectFilteredFamilyOverview(
  fetchPage,
  { query = "", role = "all", sortQuery = {}, signal, includeDisabled = false, maxItems = CLIENT_FILTER_SAFETY_MAX_ITEMS } = {},
) {
  const safeMax = Math.max(1, Number(maxItems) || CLIENT_FILTER_SAFETY_MAX_ITEMS);
  const collected = [];
  let latestSummary = null;
  let offset = 0;
  let truncated = false;
  const backendRole = resolveBackendFamilyRole(role);
  while (collected.length < safeMax) {
    const remaining = safeMax - collected.length;
    const pageResult = await fetchPage({
      query,
      role: backendRole,
      ...sortQuery,
      includeDisabled,
      limit: Math.min(CLIENT_FILTER_PAGE_BATCH, remaining),
      offset,
      signal,
    });
    if (pageResult?.summary) latestSummary = pageResult.summary;
    const batchItems = Array.isArray(pageResult?.items) ? pageResult.items : [];
    const accepted = batchItems.slice(0, remaining);
    collected.push(...accepted);
    const backendTotal = Number(pageResult?.total) || 0;
    const excessInBatch = batchItems.length > accepted.length;
    const reachedEnd =
      !excessInBatch &&
      (!pageResult?.hasMore || batchItems.length === 0 || (backendTotal > 0 && collected.length >= backendTotal));
    if (reachedEnd) break;
    if (collected.length >= safeMax) {
      truncated = true;
      break;
    }
    offset += accepted.length;
  }
  const matched = collected.filter((row) => matchesFamilyOverviewFilter(row, role));
  return { summary: latestSummary, items: matched, total: matched.length, truncated, totalComplete: !truncated, hasMore: truncated };
}

export function createEmptyFamilySummary() {
  return { totalICloudAccounts: 0, nativeAuthenticated: 0, inFamily: 0, organizers: 0, sharedStorageActive: 0, staleCount: 0 };
}
export function nativeStatusLabel(status) {
  return { authenticated: tt("在线", "Online"), delegate_failed: tt("待重连", "Reconnect"), expired: tt("待续期", "Expired"), login_required: tt("未连接", "Offline") }[status] || tt("未连接", "Offline");
}
export function nativeStatusTagType(status) {
  return status === "authenticated" ? "success" : (status === "delegate_failed" || status === "expired" ? "warning" : "info");
}
export function roleLabel(snapshot, capabilities = null, row = null) {
  const effective = alignSnapshotWithMembership(snapshot, row);
  if (!effective) return tt("未核验", "Unchecked");
  if (effective.member && effective.organizer) return t("accountsSec.family.roleOrganizer", {}, "家庭组织者");
  if (effective.member) return t("accountsSec.family.roleMember", {}, "家庭成员");
  const pres = resolveFamilyRolePresentation({ snapshot: effective, capabilities });
  if (pres.fullBlocked) return pres.overviewLabel;
  if (effective.eligibilityKnown && effective.eligible) return tt("未入组 · 可加入", "Standalone · Eligible");
  if (effective.eligibilityKnown && !effective.eligible) return tt("未入组 · 暂不满足", "Standalone · Ineligible");
  return t("accountsSec.family.roleStandalone", {}, "未加入家庭组");
}
export function roleTagType(snapshot, capabilities = null, row = null) {
  return resolveFamilyRolePresentation({ snapshot: alignSnapshotWithMembership(snapshot, row), capabilities }).tagType;
}
export function standaloneMembersNote(snapshot, capabilities = null, row = null) {
  return resolveFamilyRolePresentation({ snapshot: alignSnapshotWithMembership(snapshot, row), capabilities }).memberCellNote;
}
export function isStorageOverQuota(snapshot) {
  const { quotaBytes, poolUsedBytes, poolUsedKnown } = resolveQuotaAndPoolUsed(snapshot);
  return quotaBytes > 0 && poolUsedKnown && poolUsedBytes > quotaBytes;
}
export function storageLabel(snapshot, row = null) {
  const effective = alignSnapshotWithMembership(snapshot, row);
  if (!effective) return tt("待登录核验", "Sign in to check");
  if (!effective.member) return tt("个人 5 GB（未入组）", "Personal 5 GB");
  if (!effective.storageKnown) return tt("待确认", "Pending");
  if (isStorageOverQuota(effective)) return tt("已超套餐容量", "Over Quota");
  if (effective.storageSource === "personal") return t("accountsSec.family.storageSourcePersonal", {}, "使用个人免费 5 GB");
  if (effective.storageParticipating && effective.storageEnabled) return tt("已启用", "Enabled");
  if (effective.storageAvailable && !effective.storageParticipating) return tt("个人空间（可切共享）", "Personal (Pool Ready)");
  return tt("未启用", "Not Enabled");
}

export function summarizeDeduplicatedFamilyPools(rows = []) {
  const pools = new Map();
  for (const row of Array.isArray(rows) ? rows : []) {
    const snap = row?.snapshot;
    if (!isFamilyInGroupRow(row) || !(Number(snap?.storageBytes) > 0)) continue;
    const key = deriveFamilyPoolGroupKey(row);
    if (!key) continue;
    const prev = pools.get(key);
    const { quotaBytes: quota, poolUsedBytes: used, poolUsedKnown: usedKnown } = resolveQuotaAndPoolUsed(snap);
    if (!prev) pools.set(key, { quotaBytes: quota, usedBytes: usedKnown ? used : 0, usedKnown, participantRows: 1 });
    else {
      prev.quotaBytes = Math.max(prev.quotaBytes, quota);
      if (usedKnown) {
        prev.usedBytes = prev.usedKnown ? Math.max(prev.usedBytes, used) : used;
        prev.usedKnown = true;
      }
      prev.participantRows += 1;
    }
  }
  if (pools.size === 2) {
    const keys = [...pools.keys()];
    const orgKey = keys.find((k) => k.startsWith("org-acct:"));
    const defKey = keys.find((k) => k.startsWith("shared-default:"));
    if (orgKey && defKey) {
      const a = pools.get(orgKey);
      const b = pools.get(defKey);
      if (a.quotaBytes === b.quotaBytes) {
        if (b.usedKnown) {
          a.usedBytes = a.usedKnown ? Math.max(a.usedBytes, b.usedBytes) : b.usedBytes;
          a.usedKnown = true;
        }
        a.participantRows += b.participantRows;
        pools.delete(defKey);
      }
    }
  }
  let totalQuotaBytes = 0;
  let totalUsedBytes = 0;
  let knownUsedPools = 0;
  for (const p of pools.values()) {
    totalQuotaBytes += p.quotaBytes;
    if (p.usedKnown) {
      totalUsedBytes += p.usedBytes;
      knownUsedPools += 1;
    }
  }
  return {
    poolCount: pools.size,
    totalQuotaBytes,
    totalUsedBytes,
    usedBytesKnown: pools.size > 0 && knownUsedPools === pools.size,
  };
}

export function storageTagType(snapshot, row = null) {
  const effective = alignSnapshotWithMembership(snapshot, row);
  if (!effective || !effective.member || !effective.storageKnown) return "info";
  if (isStorageOverQuota(effective)) return "danger";
  if (effective.storageParticipating && effective.storageEnabled) return "success";
  if (effective.storageAvailable && !effective.storageParticipating) return "warning";
  return "info";
}

export function canRefreshRow(row) { return Boolean(row?.enabled && row?.nativeStatus === "authenticated"); }
export function canJoinSharedStorageRow(row) {
  const snap = row?.snapshot;
  return canRefreshRow(row) && isFamilyMemberOnlyRow(row) && Boolean(snap?.storageAvailable && !snap?.storageParticipating);
}
export function canEnableStorageSharingRow(row) {
  if (String(row?.accountRole || "").trim().toLowerCase() === "member") return false;
  const snap = row?.snapshot;
  return canRefreshRow(row) && isFamilyOrganizerRow(row) && Boolean(snap && !(snap.storageParticipating && snap.storageEnabled));
}

export function isPrimaryFamilyOverviewRow(row) {
  if (String(row?.accountRole || "").trim().toLowerCase() === "member") return false;
  return isFamilyOrganizerRow(row);
}

export function formatCompactFamilyMembers(snapshot, { selfEmail = "" } = {}) {
  const members = Array.isArray(snapshot?.members) ? snapshot.members : [];
  if (!members.length) return [];
  return members.map((m, idx) => {
    const email = resolveMemberEmailLabel(m, (m?.isSelf || m?.self) ? selfEmail : "");
    const storage = resolveMemberStorageMode(m, snapshot);
    const remaining = resolveMemberRemainingCapacity(m, snapshot);
    return {
      key: m?.memberKey || m?.dsid || m?.localAccountId || m?.appleId || `member-${idx}`,
      email,
      storageMode: storage.mode,
      storageLabel: storage.label,
      storageTagType: storage.tagType,
      remainingKnown: remaining.known,
      remainingBytes: remaining.bytes,
      remainingShort: remaining.shortText,
      remainingText: remaining.text,
      raw: m,
    };
  });
}

export function resolveSnapshotRemainingText(snapshot) {
  if (!snapshot) return "-";
  if (snapshot.storageSource === "personal") {
    const selfMember = Array.isArray(snapshot.members)
      ? snapshot.members.find((m) => m?.isSelf || m?.self)
      : null;
    if (selfMember) {
      return resolveMemberRemainingCapacity(selfMember, snapshot).text;
    }
    return "-";
  }
  const { quotaBytes, poolUsedBytes, poolUsedKnown } = resolveQuotaAndPoolUsed(snapshot);
  if (quotaBytes > 0 && poolUsedKnown) {
    const remaining = Math.max(0, quotaBytes - poolUsedBytes);
    const shortText = remaining === 0 ? "0 MB" : (formatCapacity(remaining) || "0 MB");
    return tt("剩余 {cap}", "{cap} left", { cap: shortText });
  }
  if (quotaBytes > 0) {
    return tt("余量未知", "Remaining unknown");
  }
  return "-";
}

const UNIQUE_CURRENCY_MARKETS = {
  CNY: { code: "CN", zh: "中国大陆", en: "China Mainland" },
  BRL: { code: "BR", zh: "巴西", en: "Brazil" },
  JPY: { code: "JP", zh: "日本", en: "Japan" },
  HKD: { code: "HK", zh: "中国香港", en: "Hong Kong" },
  TWD: { code: "TW", zh: "中国台湾", en: "Taiwan" },
  GBP: { code: "GB", zh: "英国", en: "United Kingdom" },
  KRW: { code: "KR", zh: "韩国", en: "South Korea" },
  SGD: { code: "SG", zh: "新加坡", en: "Singapore" },
  CAD: { code: "CA", zh: "加拿大", en: "Canada" },
  AUD: { code: "AU", zh: "澳大利亚", en: "Australia" },
  TRY: { code: "TR", zh: "土耳其", en: "Turkey" },
  NGN: { code: "NG", zh: "尼日利亚", en: "Nigeria" },
  MYR: { code: "MY", zh: "马来西亚", en: "Malaysia" },
};

const UNIQUE_COUNTRY_TO_CURRENCY = Object.fromEntries(
  Object.entries(UNIQUE_CURRENCY_MARKETS).map(([cur, meta]) => [meta.code, cur]),
);

export function resolveEffectiveOverviewRegion(item) {
  const raw = String(item?.region || "").trim().toLowerCase();
  if (raw === "cn" || raw === "chn" || raw === "icloud.com.cn") return "cn";
  if (raw === "global" || raw === "icloud.com") return "global";
  return "";
}

export function formatOverviewRegionArea(item) {
  const region = resolveEffectiveOverviewRegion(item);
  if (region === "cn") return "icloud.com.cn";
  if (region === "global") return "icloud.com";
  return "";
}

export function formatAccountMarketTag(item) {
  const explicit = String(item?.marketLabel || "").trim();
  if (explicit) return explicit;
  const cur = String(item?.storeCurrency || "").trim().toUpperCase();
  if (cur) {
    const unique = UNIQUE_CURRENCY_MARKETS[cur];
    if (unique) return tt(unique.zh, unique.en);
    return tt(`${cur} 区`, `${cur} Region`);
  }
  return formatOverviewRegionArea(item);
}

function extractAccountMarket(item) {
  const rawSf = String(item?.storeFrontPrefix || "").trim();
  const sfMatch = rawSf.match(/^(\d{6})/);
  const sf = sfMatch ? sfMatch[1] : "";
  let cur = String(item?.storeCurrency || "").trim().toUpperCase();
  let mc = String(item?.marketCode || "").trim().toUpperCase();
  if (!mc && cur && UNIQUE_CURRENCY_MARKETS[cur]) {
    mc = UNIQUE_CURRENCY_MARKETS[cur].code;
  }
  if (!mc && !sf && !cur && resolveEffectiveOverviewRegion(item) === "cn") {
    mc = "CN";
  }
  if (!cur && mc && UNIQUE_COUNTRY_TO_CURRENCY[mc]) {
    cur = UNIQUE_COUNTRY_TO_CURRENCY[mc];
  }
  return { sf, mc, cur };
}

export function checkAccountMarketsCompatible(selfItem, orgItem) {
  if (!selfItem || !orgItem) return { compatible: true, reason: "" };
  const a = extractAccountMarket(selfItem);
  const b = extractAccountMarket(orgItem);
  let compatible = true;
  if (a.sf && b.sf) {
    compatible = a.sf === b.sf;
  } else if (a.mc && b.mc) {
    compatible = a.mc === b.mc;
  } else if (a.cur && b.cur) {
    compatible = a.cur === b.cur;
  }
  if (compatible) return { compatible: true, reason: "" };
  return {
    compatible: false,
    reason: tt("地区不一致", "Region mismatch"),
  };
}

function isConfirmedFamilyOrganizer(item) {
  return isFamilyOrganizerRow(item);
}

export function buildJoinOrganizerSelection(collected = [], selfAccountId = null, selfHint = null) {
  const items = Array.isArray(collected) ? collected : [];
  const selfIdStr = String(selfAccountId ?? "");
  const selfItem = items.find((item) => String(item?.accountId) === selfIdStr) || selfHint || null;

  const options = items
    .filter(
      (item) =>
        String(item?.accountId) !== selfIdStr &&
        item?.enabled &&
        item?.nativeStatus === "authenticated" &&
        isConfirmedFamilyOrganizer(item),
    )
    .map((item) => {
      const familyFull = Boolean(
        item?.capabilities?.familyFull ||
          Number(item?.snapshot?.membersCount || 0) >= 6,
      );
      const compat = selfItem
        ? checkAccountMarketsCompatible(selfItem, item)
        : { compatible: true, reason: "" };
      const regionMismatch = !compat.compatible;
      const joinDisabled = familyFull || regionMismatch;
      const joinDisabledReason = familyFull
        ? tt("已满员 6/6", "Full 6/6")
        : regionMismatch
          ? compat.reason
          : "";
      return {
        ...item,
        familyFull,
        regionMismatch,
        joinDisabled,
        joinDisabledReason,
      };
    });

  const eligibleList = options.filter((item) => !item.joinDisabled);
  const preferred =
    eligibleList.find((item) => item.snapshot?.storageParticipating) ||
    eligibleList[0] ||
    null;

  return {
    options,
    preferredAccountId: preferred ? preferred.accountId : null,
  };
}
