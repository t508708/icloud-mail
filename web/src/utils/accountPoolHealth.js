import { locale, tt } from "../i18n/index.js";

function defineBilingualHealthMeta(base, zhLabel, enLabel, includeShort = false) {
  const descriptors = {
    label: {
      enumerable: true,
      get: () => tt(zhLabel, enLabel),
    },
  };
  if (includeShort) {
    descriptors.shortLabel = {
      enumerable: true,
      get: () => tt(zhLabel, enLabel),
    };
  }
  return Object.freeze(Object.defineProperties({ ...base }, descriptors));
}

export const ACCOUNT_HEALTH_BUCKETS = Object.freeze([
  defineBilingualHealthMeta({ key: "healthy", tone: "ok" }, "健康就绪", "Healthy"),
  defineBilingualHealthMeta({ key: "expiring", tone: "warn" }, "凭据临期", "Expiring Soon"),
  defineBilingualHealthMeta({ key: "throttled", tone: "warn" }, "限流或隔离", "Throttled"),
  defineBilingualHealthMeta({ key: "auth_invalid", tone: "err" }, "认证/收件待处理", "Auth Needed"),
  defineBilingualHealthMeta({ key: "locked", tone: "err" }, "已封禁", "Locked"),
  defineBilingualHealthMeta({ key: "disabled", tone: "challenge" }, "已停用", "Disabled"),
]);

export function normalizeAccountHealthBucket(value) {
  const key = String(value ?? "").trim().toLowerCase();
  return ACCOUNT_HEALTH_BUCKETS.some((item) => item.key === key) ? key : "all";
}

export function accountHealthBucketLabel(value) {
  void locale.value;
  const key = String(value ?? "").trim().toLowerCase();
  return ACCOUNT_HEALTH_BUCKETS.find((item) => item.key === key)?.label || tt("状态待更新", "Pending");
}

export function normalizeAccountHealthSummary(raw) {
  void locale.value;
  const counts = Object.fromEntries(ACCOUNT_HEALTH_BUCKETS.map(({ key }) =>
    [key, Math.max(0, Math.trunc(Number(raw?.counts?.[key]) || 0))],
  ));
  const ids = raw?.inspectableAccountIds ?? raw?.inspectable_account_ids;
  return {
    total: Math.max(0, Math.trunc(Number(raw?.total) || 0)),
    counts,
    tiers: ACCOUNT_HEALTH_BUCKETS.map((tier) => ({ ...tier, label: tier.label, count: counts[tier.key] })),
    inspectableAccountIds: [...new Set((Array.isArray(ids) ? ids : []).map(Number)
      .filter((id) => Number.isSafeInteger(id) && id > 0))],
    checkedAt: raw?.checkedAt ?? raw?.checked_at ?? null,
  };
}

export function resolveHealthInspectionIds(summary, canInspectAccount) {
  if (typeof canInspectAccount !== "function") return [];
  return normalizeAccountHealthSummary(summary).inspectableAccountIds.filter(canInspectAccount);
}
