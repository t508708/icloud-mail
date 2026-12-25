import { tt } from "../i18n/index.js";
import { formatAccountRegionBadge } from "./accountFamilyTree.js";

function bilingualMeta(zh, en, extra = {}) {
  const obj = { ...extra, labelZh: zh, labelEn: en };
  Object.defineProperty(obj, "label", {
    enumerable: true,
    get() {
      return tt(zh, en);
    },
  });
  return Object.freeze(obj);
}

export const DISPOSITION_META = Object.freeze({
  action_required: bilingualMeta("异常待修", "Action Needed", { badgeTone: "lg-badge--err", tagType: "danger" }),
  throttled: bilingualMeta("冷却受限", "Cooling Down", { badgeTone: "lg-badge--warn", tagType: "warning" }),
  idle: bilingualMeta("长期闲置", "Long Idle", { badgeTone: "lg-badge--info", tagType: "info" }),
  low_yield: bilingualMeta("低产预警", "Low Yield", { badgeTone: "lg-badge--warn", tagType: "warning" }),
  healthy_core: bilingualMeta("高产主力", "Healthy Core", { badgeTone: "lg-badge--ok", tagType: "success" }),
  unknown: bilingualMeta("状态未知", "Unknown", { badgeTone: "lg-badge--warn", tagType: "warning" }),
});

export const VALID_ROI_DISPOSITIONS = Object.freeze([
  "all",
  "action_required",
  "idle",
  "low_yield",
  "throttled",
  "healthy_core",
  "unknown",
]);

export const VALID_ROI_ROLES = Object.freeze(["all", "primary", "member"]);

export const VALID_ROI_SORTS = Object.freeze([
  "roi_score_asc",
  "roi_score_desc",
  "messages_desc",
  "aliases_desc",
  "throttles_desc",
  "age_desc",
]);

const LABEL_TO_DISPOSITION = Object.freeze({
  全部资产: "all",
  异常待修: "action_required",
  长期闲置: "idle",
  低产预警: "low_yield",
  冷却受限: "throttled",
  高产主力: "healthy_core",
  状态未知: "unknown",
});

export const ROLE_TEMPLATE_META = Object.freeze({
  super_admin: {
    label: "超级管理员",
    badgeTone: "lg-badge--err",
    desc: "全平台主号、密钥环、号池与操作员最高治理权限",
  },
  ops: {
    label: "日常运维",
    badgeTone: "lg-badge--info",
    desc: "管理账号同步、隐藏邮箱与家庭共享、审批 2FA 登录，不含计费与主密钥权限",
  },
  support_readonly: {
    label: "客服只读",
    badgeTone: "lg-badge--ok",
    desc: "全局或指定主号只读巡检、状态排障与审计查阅，零写操作风险",
  },
  client_portal: {
    label: "客户自助",
    badgeTone: "lg-badge--warn",
    desc: "严格隔离至绑定主号范围与关联号池客户端的只读看板权限",
  },
  custom: {
    label: "自定义授权",
    badgeTone: "lg-badge--info",
    desc: "按原子权限与单账号白名单手工微调的组合策略",
  },
});

export const BATCH_KIND_META = Object.freeze({
  account_doctor: { label: "批量设备体检", badgeTone: "lg-badge--info" },
  account_sync: { label: "批量账号同步", badgeTone: "lg-badge--ok" },
  alias_create: { label: "批量创建隐私邮箱", badgeTone: "lg-badge--info" },
  alias_delete: { label: "批量删除隐私邮箱", badgeTone: "lg-badge--warn" },
});

export const BATCH_STATUS_META = Object.freeze({
  queued: { label: "排队待跑", badgeTone: "lg-badge--info" },
  running: { label: "分片执行中", badgeTone: "lg-badge--info" },
  paused: { label: "已暂停", badgeTone: "lg-badge--warn" },
  waiting: { label: "等待恢复", badgeTone: "lg-badge--warn" },
  completed: { label: "全部完成", badgeTone: "lg-badge--ok" },
  partial_failed: { label: "部分死信", badgeTone: "lg-badge--warn" },
  dead_letter: { label: "进入死信", badgeTone: "lg-badge--err" },
  cancelled: { label: "已取消", badgeTone: "lg-badge--info" },
});

function num(value, fallback = 0) {
  const n = Number(value);
  return Number.isFinite(n) ? n : fallback;
}

export function normalizeRoiDispositionFilter(raw, fallback = "all") {
  const trimmed = String(raw ?? "").trim();
  if (!trimmed) return fallback;
  if (Object.hasOwn(LABEL_TO_DISPOSITION, trimmed)) {
    return LABEL_TO_DISPOSITION[trimmed];
  }
  const lowered = trimmed.toLowerCase();
  return VALID_ROI_DISPOSITIONS.includes(lowered) ? lowered : fallback;
}

export function normalizeRoiRoleFilter(raw, fallback = "all") {
  const lowered = String(raw ?? "").trim().toLowerCase();
  return VALID_ROI_ROLES.includes(lowered) ? lowered : fallback;
}

export function normalizeRoiSortKey(raw, fallback = "roi_score_asc") {
  const lowered = String(raw ?? "").trim().toLowerCase();
  return VALID_ROI_SORTS.includes(lowered) ? lowered : fallback;
}

export function resolveNextRoiDisposition(currentFilter, clickedValue) {
  const current = normalizeRoiDispositionFilter(currentFilter, "all");
  const target = normalizeRoiDispositionFilter(clickedValue, "all");
  if (target === "all") return "all";
  return current === target ? "all" : target;
}

function parseStrictBoolean(value, fallback = false) {
  if (typeof value === "boolean") return value;
  if (value === null || value === undefined) return fallback;
  if (typeof value === "number") return Number.isFinite(value) ? value !== 0 : fallback;
  if (typeof value === "string") {
    const lower = value.trim().toLowerCase();
    if (["true", "1", "yes", "on"].includes(lower)) return true;
    if (["false", "0", "no", "off", ""].includes(lower)) return false;
  }
  return fallback;
}

export function normalizeAccountRoiItem(raw = {}) {
  const rawDisp = String(raw?.disposition ?? raw?.Disposition ?? "").trim();
  const mappedDisp = Object.hasOwn(LABEL_TO_DISPOSITION, rawDisp)
    ? LABEL_TO_DISPOSITION[rawDisp]
    : rawDisp.toLowerCase();
  const disposition = Object.hasOwn(DISPOSITION_META, mappedDisp)
    ? mappedDisp
    : "unknown";
  const roiScore = Math.max(0, Math.min(100, Math.round(num(raw.roi_score ?? raw.roiScore, 0))));
  const accountRole =
    String(raw.account_role || raw.accountRole || raw.role || "primary").trim().toLowerCase() === "member"
      ? "member"
      : "primary";
  const mailboxType = String(raw.mailbox_type || raw.mailboxType || "icloud");
  const regionBadge = formatAccountRegionBadge({
    mailboxType,
    marketLabel: raw.market_label ?? raw.marketLabel,
    regionLabel: raw.region_label ?? raw.regionLabel,
  });
  return {
    accountId: num(raw.account_id ?? raw.accountId, 0),
    name: String(raw.name || ""),
    email: String(raw.email || ""),
    mailboxType,
    accountRole,
    roleLabel: accountRole === "member" ? tt("子号", "Member") : tt("主号", "Primary"),
    regionBadge,
    enabled: parseStrictBoolean(raw.enabled, true),
    createdAt: raw.created_at || raw.createdAt || null,
    ageDays: Math.max(0, Number(num(raw.age_days ?? raw.ageDays, 0).toFixed(1))),
    totalAliases: num(raw.total_aliases ?? raw.totalAliases, 0),
    activeAliases: num(raw.active_aliases ?? raw.activeAliases, 0),
    lifetimeCreatedCount: num(raw.lifetime_created_count ?? raw.lifetimeCreatedCount, 0),
    poolAvailableCount: num(raw.pool_available_count ?? raw.poolAvailableCount, 0),
    poolLeasedCount: num(raw.pool_leased_count ?? raw.poolLeasedCount, 0),
    poolConsumedCount: num(raw.pool_consumed_count ?? raw.poolConsumedCount, 0),
    totalMessagesReceived: num(raw.total_messages_received ?? raw.totalMessagesReceived, 0),
    verificationMessagesCount: num(
      raw.verification_messages_count ?? raw.verificationMessagesCount,
      0,
    ),
    messagesLast7d: num(raw.messages_last_7d ?? raw.messagesLast7d, 0),
    latestMessageAt: raw.latest_message_at || raw.latestMessageAt || null,
    capabilitiesTotal: num(raw.capabilities_total ?? raw.capabilitiesTotal, 0),
    capabilitiesReady: num(raw.capabilities_ready ?? raw.capabilitiesReady, 0),
    availabilityPct: Math.max(0, Math.min(100, num(raw.availability_pct ?? raw.availabilityPct, 0))),
    lastSyncStatus: String(raw.last_sync_status || raw.lastSyncStatus || "pending"),
    cooldownActive: parseStrictBoolean(raw.cooldown_active ?? raw.cooldownActive, false),
    cooldownUntil: raw.cooldown_until || raw.cooldownUntil || null,
    throttleCount: num(raw.throttle_count ?? raw.throttleCount, 0),
    lastThrottledAt: raw.last_throttled_at || raw.lastThrottledAt || null,
    roiScore,
    disposition,
    dispositionMeta: DISPOSITION_META[disposition],
    dispositionReason: String(raw.disposition_reason || raw.dispositionReason || ""),
  };
}

export function filterAndSortAccountRoiItems(items = [], filters = {}) {
  if (!Array.isArray(items) || items.length === 0) return [];
  const disposition = normalizeRoiDispositionFilter(filters?.disposition, "all");
  const role = normalizeRoiRoleFilter(filters?.role, "all");
  const keyword = String(filters?.query ?? filters?.q ?? "").trim().toLowerCase();
  const sort = normalizeRoiSortKey(filters?.sort, "roi_score_asc");

  const normalizedList = items.map((entry) =>
    entry && typeof entry === "object" && entry.dispositionMeta && typeof entry.accountId === "number"
      ? entry
      : normalizeAccountRoiItem(entry),
  );

  const matched = normalizedList.filter((item) => {
    if (disposition !== "all" && item.disposition !== disposition) return false;
    if (role !== "all" && item.accountRole !== role) return false;
    if (keyword) {
      const emailHit = item.email.toLowerCase().includes(keyword);
      const nameHit = item.name.toLowerCase().includes(keyword);
      if (!emailHit && !nameHit) return false;
    }
    return true;
  });

  return matched.sort((a, b) => {
    let diff = 0;
    switch (sort) {
      case "roi_score_desc":
        diff = b.roiScore - a.roiScore;
        break;
      case "messages_desc":
        diff = b.totalMessagesReceived - a.totalMessagesReceived;
        break;
      case "aliases_desc":
        diff = b.totalAliases - a.totalAliases || b.activeAliases - a.activeAliases;
        break;
      case "throttles_desc":
        diff = b.throttleCount - a.throttleCount;
        break;
      case "age_desc":
        diff = b.ageDays - a.ageDays;
        break;
      case "roi_score_asc":
      default:
        diff = a.roiScore - b.roiScore;
        break;
    }
    return diff !== 0 ? diff : (a.accountId || 0) - (b.accountId || 0);
  });
}

export function computeAccountRoiDispositionCounts(summary = null, baselineItems = null) {
  const counts = {
    all: 0,
    action_required: 0,
    idle: 0,
    low_yield: 0,
    throttled: 0,
    healthy_core: 0,
  };

  if (Array.isArray(baselineItems) && baselineItems.length > 0) {
    for (const raw of baselineItems) {
      const item =
        raw && typeof raw === "object" && raw.dispositionMeta
          ? raw
          : normalizeAccountRoiItem(raw);
      counts.all += 1;
      if (Object.hasOwn(counts, item.disposition)) {
        counts[item.disposition] += 1;
      }
    }
    return counts;
  }

  if (!summary || typeof summary !== "object") return counts;
  const total = Math.max(0, Math.trunc(num(summary.totalAccounts ?? summary.total_accounts, 0)));
  const actionRequired = Math.max(
    0,
    Math.trunc(num(summary.actionRequiredAccounts ?? summary.action_required_accounts, 0)),
  );
  const idle = Math.max(0, Math.trunc(num(summary.idleAccounts ?? summary.idle_accounts, 0)));
  const lowYield = Math.max(
    0,
    Math.trunc(num(summary.lowYieldAccounts ?? summary.low_yield_accounts, 0)),
  );
  const throttled = Math.max(
    0,
    Math.trunc(num(summary.throttledAccounts ?? summary.throttled_accounts, 0)),
  );
  counts.all = total;
  counts.action_required = actionRequired;
  counts.idle = idle;
  counts.low_yield = lowYield;
  counts.throttled = throttled;
  counts.healthy_core = Math.max(0, total - actionRequired - idle - lowYield - throttled);
  return counts;
}

export function normalizeAccountRoiPayload(raw = {}) {
  const s = raw?.summary && typeof raw.summary === "object" ? raw.summary : {};
  const items = Array.isArray(raw?.items) ? raw.items.map(normalizeAccountRoiItem) : [];
  const totalMessages = num(s.total_messages_received ?? s.totalMessagesReceived, 0);
  const totalVerificationHits = num(s.total_verification_hits ?? s.totalVerificationHits, 0);
  const idleAccounts = num(s.idle_accounts ?? s.idleAccounts, 0);
  const lowYieldAccounts = num(s.low_yield_accounts ?? s.lowYieldAccounts, 0);
  const actionRequiredAccounts = num(s.action_required_accounts ?? s.actionRequiredAccounts, 0);

  const derivedPrimary = items.filter((item) => item.accountRole !== "member").length;
  const derivedMember = items.filter((item) => item.accountRole === "member").length;

  return {
    generatedAt: raw?.generated_at || raw?.generatedAt || null,
    summary: {
      totalAccounts: num(s.total_accounts ?? s.totalAccounts, items.length),
      enabledAccounts: num(s.enabled_accounts ?? s.enabledAccounts, 0),
      primaryAccounts: num(s.primary_accounts ?? s.primaryAccounts, derivedPrimary),
      memberAccounts: num(s.member_accounts ?? s.memberAccounts, derivedMember),
      totalActiveAliases: num(s.total_active_aliases ?? s.totalActiveAliases, 0),
      totalLifetimeAliasesCreated: num(
        s.total_lifetime_aliases_created ?? s.totalLifetimeAliasesCreated,
        0,
      ),
      totalPoolAvailable: num(s.total_pool_available ?? s.totalPoolAvailable, 0),
      totalMessagesReceived: totalMessages,
      totalVerificationHits,
      verificationHitRatePct:
        totalMessages > 0 ? Number(((totalVerificationHits / totalMessages) * 100).toFixed(1)) : 0,
      avgAvailabilityPct: Number(num(s.avg_availability_pct ?? s.avgAvailabilityPct, 0).toFixed(1)),
      avgRoiScore: Number(num(s.avg_roi_score ?? s.avgRoiScore, 0).toFixed(1)),
      throttledAccounts: num(s.throttled_accounts ?? s.throttledAccounts, 0),
      idleAccounts,
      lowYieldAccounts,
      actionRequiredAccounts,
      pendingDispositionCount: idleAccounts + lowYieldAccounts + actionRequiredAccounts,
    },
    items,
  };
}
