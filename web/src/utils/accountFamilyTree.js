import { isEnglishLocale, tt } from "../i18n/index.js";

// ISO 3166 alpha-2 -> 中文名（与后端 marketCountryNamesZH 保持一致）
const ISO2_TO_ZH = {
  CN: "中国大陆", US: "美国", HK: "中国香港", MO: "中国澳门", TW: "中国台湾",
  JP: "日本", KR: "韩国", SG: "新加坡", GB: "英国", CA: "加拿大",
  AU: "澳大利亚", NZ: "新西兰", DE: "德国", FR: "法国", IT: "意大利",
  ES: "西班牙", NL: "荷兰", AT: "奥地利", BE: "比利时", FI: "芬兰",
  GR: "希腊", IE: "爱尔兰", LU: "卢森堡", PT: "葡萄牙", BR: "巴西",
  TR: "土耳其", NG: "尼日利亚", MY: "马来西亚", IN: "印度", ID: "印度尼西亚",
  PH: "菲律宾", TH: "泰国", VN: "越南", MX: "墨西哥", RU: "俄罗斯",
  AE: "阿联酋", SA: "沙特", IL: "以色列", CH: "瑞士", SE: "瑞典",
  NO: "挪威", DK: "丹麦", PL: "波兰", CZ: "捷克", HU: "匈牙利",
  RO: "罗马尼亚", CL: "智利", CO: "哥伦比亚", PE: "秘鲁", EG: "埃及",
  PK: "巴基斯坦", ZA: "南非",
};

const ISO3_TO_ISO2 = {
  CHN: "CN", USA: "US", HKG: "HK", TWN: "TW", JPN: "JP", SGP: "SG", GBR: "GB", CAN: "CA", AUS: "AU",
  KOR: "KR", TUR: "TR", NGA: "NG", MYS: "MY", DEU: "DE", FRA: "FR", ITA: "IT", ESP: "ES", NLD: "NL",
  AUT: "AT", BEL: "BE", FIN: "FI", GRC: "GR", IRL: "IE", LUX: "LU", PRT: "PT", NZL: "NZ", DNK: "DK",
  NOR: "NO", SWE: "SE", CHE: "CH", IND: "IN", MEX: "MX", RUS: "RU", IDN: "ID", PHL: "PH", THA: "TH",
  VNM: "VN", ZAF: "ZA", BRA: "BR", ARE: "AE", SAU: "SA", ISR: "IL", POL: "PL", CZE: "CZ", HUN: "HU",
  ROU: "RO", CHL: "CL", COL: "CO", PER: "PE", EGY: "EG", PAK: "PK", MAC: "MO",
};

// 中文名/别名 -> ISO2；英文徽章沿用旧习惯（英国显示 UK）
const ZH_TO_ISO2 = (() => {
  const map = {
    大陆: "CN", 国区: "CN", 中国: "CN", 美区: "US", 日区: "JP", 香港: "HK", 港区: "HK",
    澳门: "MO", 台湾: "TW", 台区: "TW", 沙特阿拉伯: "SA", 阿拉伯联合酋长国: "AE",
  };
  for (const [code, name] of Object.entries(ISO2_TO_ZH)) map[name] = code;
  return map;
})();

function iso2ToEnBadge(code) {
  return code === "GB" ? "UK" : code;
}

export function formatAccountRegionBadge(row) {
  if (!row || row.mailboxType === "custom") return "";
  const raw = String(row.marketLabel || row.regionLabel || "").trim();
  if (!raw) return "";
  const upper = raw.toUpperCase();
  let iso2 = "";
  if (/^[A-Z]{3}$/.test(upper) && ISO3_TO_ISO2[upper]) iso2 = ISO3_TO_ISO2[upper];
  else if (/^[A-Z]{2}$/.test(upper) && (ISO2_TO_ZH[upper] || upper === "UK")) iso2 = upper === "UK" ? "GB" : upper;
  else if (ZH_TO_ISO2[raw]) iso2 = ZH_TO_ISO2[raw];
  if (!isEnglishLocale()) {
    // 中文界面：ISO 代码（如 CHN/CN）转为中文名，已是中文则原样
    return iso2 && raw !== ISO2_TO_ZH[iso2] && /^[A-Za-z]+$/.test(raw) ? ISO2_TO_ZH[iso2] : raw;
  }
  if (iso2) return iso2ToEnBadge(iso2);
  const currencyMatch = raw.match(/^([A-Z]{2,4})\s*区$/);
  if (currencyMatch) return currencyMatch[1];
  return raw;
}

function resolveRowId(row) {
  const id = Number(row?.id ?? row?.accountId);
  return Number.isFinite(id) && id > 0 ? Math.trunc(id) : 0;
}

export function resolveFamilyMembershipStatus(row) {
  const explicit = String(row?.familyMembershipStatus || row?.membershipStatus || "")
    .trim()
    .toLowerCase();
  if (explicit === "organizer" || explicit === "member") return explicit;
  if (explicit === "not_joined" || explicit === "none" || explicit === "standalone") return "not_joined";
  if (explicit === "unverified" || explicit === "unknown") return "unverified";
  if (row?.snapshot?.organizer) return "organizer";
  if (row?.snapshot?.member) return "member";
  if (row?.mailboxType === "custom") return "";
  if (row && Object.prototype.hasOwnProperty.call(row, "snapshot") && !row.snapshot) return "unverified";
  return "not_joined";
}

function resolveGroupKey(row) {
  return String(row?.familyGroupKey || row?.snapshot?.familyGroupKey || "").trim();
}

function isKeyCollapsed(key, collapsedKeys, forceExpand) {
  if (forceExpand || !key) return false;
  if (collapsedKeys instanceof Set) return collapsedKeys.has(key);
  if (Array.isArray(collapsedKeys)) return collapsedKeys.includes(key);
  return false;
}

function resolveStandaloneHint(row, status) {
  if (!row || row.mailboxType === "custom") return "";
  if (status === "member") {
    const orgEmail = String(row.familyOrganizerEmail || "").trim();
    return orgEmail ? tt(`主号 ${orgEmail}`, `Organizer ${orgEmail}`) : tt("外部家庭组", "External Family");
  }
  if (row.accountRole === "member" && status === "not_joined") {
    return tt("未入组", "Not Joined");
  }
  return "";
}

function flattenTreeGroups(groups, { collapsedKeys = new Set(), searchQuery = "" } = {}) {
  const forceExpand = Boolean(String(searchQuery || "").trim());
  const visibleRows = [];
  for (const group of groups) {
    if (group.role === "organizer") {
      const childCount = group.children.length;
      const collapsed = childCount > 0 && isKeyCollapsed(group.key, collapsedKeys, forceExpand);
      const totalMembers =
        Number(group.item.familyMembersCount || group.item.snapshot?.membersCount || 0) ||
        (childCount > 0 ? childCount + 1 : 0);
      visibleRows.push({
        ...group.item,
        _treeRole: "organizer",
        _treeGroupKey: group.key,
        _treeChildCount: childCount,
        _treeTotalMembers: totalMembers,
        _treeCollapsed: collapsed,
        _treeDepth: 0,
        _treeStandaloneHint: "",
      });
      if (!collapsed) {
        const orgEmail = String(group.item.email || "").trim();
        for (let i = 0; i < childCount; i += 1) {
          const child = group.children[i];
          visibleRows.push({
            ...child,
            _treeRole: "member",
            _treeGroupKey: group.key,
            _treeDepth: 1,
            _treeIsLastChild: i === childCount - 1,
            _treeOrganizerEmail: orgEmail || String(child.familyOrganizerEmail || "").trim(),
            _treeStandaloneHint: "",
          });
        }
      }
    } else {
      const status = resolveFamilyMembershipStatus(group.item);
      visibleRows.push({
        ...group.item,
        _treeRole: "standalone",
        _treeGroupKey: group.key,
        _treeChildCount: 0,
        _treeTotalMembers: 0,
        _treeCollapsed: false,
        _treeDepth: 0,
        _treeStandaloneHint: resolveStandaloneHint(group.item, status),
      });
    }
  }
  return visibleRows;
}

export function buildAccountFamilyTree(items = [], { collapsedKeys = new Set(), searchQuery = "" } = {}) {
  const list = Array.isArray(items) ? items : [];
  const referencedOrgIds = new Set();
  for (const row of list) {
    if (resolveFamilyMembershipStatus(row) !== "member") continue;
    const orgId = Number(row?.familyOrganizerAccountId) || 0;
    const rowId = resolveRowId(row);
    if (orgId > 0 && orgId !== rowId) {
      referencedOrgIds.add(orgId);
    }
  }

  const orgById = new Map();
  const orgsByGroupKey = new Map();
  const organizerRowIndices = new Set();

  for (let i = 0; i < list.length; i += 1) {
    const row = list[i];
    if (!row || row.mailboxType === "custom") continue;
    const rowId = resolveRowId(row);
    const status = resolveFamilyMembershipStatus(row);
    const isOrg = status === "organizer" || (rowId > 0 && referencedOrgIds.has(rowId));
    if (!isOrg) continue;
    const rawGroupKey = resolveGroupKey(row);
    const groupKey = rawGroupKey || (rowId > 0 ? `org:${rowId}` : `org-idx:${i}`);
    const entry = { key: groupKey, role: "organizer", item: row, children: [] };
    organizerRowIndices.add(i);
    if (rowId > 0) orgById.set(rowId, entry);
    if (rawGroupKey) {
      const existing = orgsByGroupKey.get(rawGroupKey) || [];
      existing.push(entry);
      orgsByGroupKey.set(rawGroupKey, existing);
    }
  }

  const uniqueOrgByGroupKey = new Map();
  for (const [gk, entries] of orgsByGroupKey.entries()) {
    if (entries.length === 1) uniqueOrgByGroupKey.set(gk, entries[0]);
  }

  const attachedRowIndices = new Set();
  for (let i = 0; i < list.length; i += 1) {
    if (organizerRowIndices.has(i)) continue;
    const row = list[i];
    if (!row || row.mailboxType === "custom") continue;
    const status = resolveFamilyMembershipStatus(row);
    if (status !== "member") continue;
    const orgId = Number(row.familyOrganizerAccountId) || 0;
    const rowId = resolveRowId(row);
    let parent = null;
    if (orgId > 0 && orgId !== rowId && orgById.has(orgId)) {
      parent = orgById.get(orgId);
    } else {
      const gk = resolveGroupKey(row);
      if (gk && uniqueOrgByGroupKey.has(gk)) {
        parent = uniqueOrgByGroupKey.get(gk);
      }
    }
    if (parent) {
      parent.children.push(row);
      attachedRowIndices.add(i);
    }
  }

  const topGroups = [];
  const emittedOrgs = new Set();
  for (let i = 0; i < list.length; i += 1) {
    if (attachedRowIndices.has(i)) continue;
    const row = list[i];
    if (organizerRowIndices.has(i)) {
      const rowId = resolveRowId(row);
      const gk = resolveGroupKey(row);
      const entry =
        (rowId > 0 ? orgById.get(rowId) : null) ||
        (gk ? (orgsByGroupKey.get(gk) || []).find((e) => e.item === row) : null);
      if (entry && !emittedOrgs.has(entry)) {
        emittedOrgs.add(entry);
        topGroups.push(entry);
      }
      continue;
    }
    const rowId = resolveRowId(row);
    topGroups.push({
      key: rowId > 0 ? `row:${rowId}` : `row-idx:${i}`,
      role: "standalone",
      item: row,
      children: [],
    });
  }

  const collapsibleGroupKeys = topGroups
    .filter((g) => g.role === "organizer" && g.children.length > 0)
    .map((g) => g.key);

  const visibleRows = flattenTreeGroups(topGroups, { collapsedKeys, searchQuery });

  return {
    topGroups,
    collapsibleGroupKeys,
    visibleRows,
    totalItems: list.length,
  };
}

export function paginateAccountFamilyTree(
  tree,
  { page = 1, pageSize = 20, collapsedKeys = new Set(), searchQuery = "" } = {},
) {
  const groups = Array.isArray(tree?.topGroups) ? tree.topGroups : [];
  const safeSize = Math.max(1, Number(pageSize) || 20);
  const totalGroups = groups.length;
  const totalPages = Math.max(1, Math.ceil(totalGroups / safeSize));
  const safePage = Math.min(Math.max(1, Number(page) || 1), totalPages);
  const start = (safePage - 1) * safeSize;
  const pageGroups = groups.slice(start, start + safeSize);
  const visibleRows = flattenTreeGroups(pageGroups, { collapsedKeys, searchQuery });
  return {
    page: safePage,
    pageSize: safeSize,
    totalGroups,
    totalPages,
    pageGroups,
    visibleRows,
  };
}
