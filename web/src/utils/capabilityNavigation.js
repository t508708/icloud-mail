import { isEnglishLocale, tt } from "../i18n/index.js";

const META_DEFS = {
  device_aps: {
    key: "device_aps", detailSection: "aps", detailFocus: "device_aps",
    zh: ["虚拟 Mac 与推送", "推送长连 / 受信态", "诊断虚拟设备", "查看虚拟设备"],
    en: ["Virtual Mac & Push", "Push & trust state", "Diagnose Device", "View Device"],
  },
  gsa_native: {
    key: "gsa_native", detailSection: "aps", detailFocus: "gsa_native",
    zh: ["Apple 原生认证", "原生会话与自动续签", "恢复原生认证", "查看原生认证"],
    en: ["Apple Native Auth", "Native session & auto-renew", "Restore Native Auth", "View Native Auth"],
  },
  icloud_plus: {
    key: "icloud_plus", detailSection: "icloud-plus", detailFocus: "icloud_plus",
    zh: ["隐藏邮箱 (iCloud+)", "别名同步与创建", "排查 iCloud+ 权益", "管理 iCloud+"],
    en: ["Hide My Email", "Alias sync & create", "Check iCloud+ Plan", "Manage iCloud+"],
  },
  mail_receiver: {
    key: "mail_receiver", detailSection: "mail", detailFocus: "mail_receiver",
    zh: ["邮件接收通道", "实时收件与投递", "修复收件配置", "查看收件配置"],
    en: ["Mail Receiver", "Live mail delivery", "Fix Mail Receiver", "View Mail Settings"],
  },
  family: {
    key: "family", detailSection: "family", detailFocus: "family",
    zh: ["Apple 家庭共享", "组织者与成员", "修复家庭共享", "查看家庭共享"],
    en: ["Family Sharing", "Organizer & members", "Fix Family Sharing", "View Family Sharing"],
  },
  store: {
    key: "store", detailSection: "icloud-plus", detailFocus: "store",
    zh: ["App Store 订阅", "内购与账单会话", "重连订阅会话", "管理订阅会话"],
    en: ["App Store Billing", "Subscription & billing", "Reconnect Store", "Manage Store Session"],
  },
  account_web: {
    key: "account_web", detailSection: "mail", detailFocus: "account_web",
    zh: ["账号网页会话", "account.apple.com", "处理账号网页会话", "查看账号网页会话"],
    en: ["Account Web Session", "account.apple.com", "Refresh Web Session", "View Web Session"],
  },
  icloud_web: {
    key: "icloud_web", detailSection: "mail", detailFocus: "icloud_web",
    zh: ["iCloud 网页会话", "icloud.com 会话", "处理 iCloud 网页会话", "查看 iCloud 网页会话"],
    en: ["iCloud Web Session", "icloud.com session", "Refresh iCloud Web", "View iCloud Web"],
  },
};

export const CAPABILITY_META = Object.freeze(
  Object.fromEntries(
    Object.entries(META_DEFS).map(([k, d]) => [
      k,
      Object.defineProperties(
        { key: d.key, detailSection: d.detailSection, detailFocus: d.detailFocus },
        {
          label: { enumerable: true, get: () => tt(d.zh[0], d.en[0]) },
          subtitle: { enumerable: true, get: () => tt(d.zh[1], d.en[1]) },
          brokenActionLabel: { enumerable: true, get: () => tt(d.zh[2], d.en[2]) },
          readyActionLabel: { enumerable: true, get: () => tt(d.zh[3], d.en[3]) },
        },
      ),
    ]),
  ),
);

export const VALID_CAPABILITY_KEYS = new Set(Object.keys(CAPABILITY_META));

export const VALID_CAPABILITY_STATES = new Set([
  "all", "broken", "recovering", "ready", "standby", "not_configured",
]);

const STATE_OPT_DEFS = [
  ["broken", "需介入异常", "Needs Action"],
  ["recovering", "恢复中", "Recovering"],
  ["ready", "在线就绪", "Ready"],
  ["standby", "冷备休眠", "Standby"],
  ["not_configured", "未启用", "Not Enabled"],
  ["all", "全部主号", "All Accounts"],
];

export const CAPABILITY_STATE_OPTIONS = Object.freeze(
  STATE_OPT_DEFS.map(([value, zh, en]) =>
    Object.defineProperties({ value }, { label: { enumerable: true, get: () => tt(zh, en) } }),
  ),
);

export function normalizeCapabilityKey(raw) {
  const key = String(raw || "").trim().toLowerCase();
  const aliases = {
    apple_native_auth: "gsa_native",
    apple_account_web: "account_web",
    icloud_web_hme: "icloud_web",
    apple_store_session: "store",
    family_sharing: "family",
  };
  const resolved = aliases[key] || key;
  return VALID_CAPABILITY_KEYS.has(resolved) ? resolved : "";
}

export function normalizeCapabilityStateFilter(raw, fallback = "all") {
  const val = String(raw || "").trim().toLowerCase();
  return VALID_CAPABILITY_STATES.has(val) ? val : fallback;
}

export function capabilityStatusLabel(status) {
  const s = String(status || "").trim().toLowerCase();
  const map = {
    ready: ["在线就绪", "Ready"],
    standby: ["冷备休眠", "Standby"],
    standby_ready: ["冷备就绪", "Keepalive Ready"],
    standby_degraded: ["冷备失活", "Standby Inactive"],
    standby_unconfigured: ["冷备未启用", "Standby Off"],
    refreshing: ["刷新恢复中", "Refreshing"],
    backoff: ["退避重试中", "Backing Off"],
    action_required: ["需人工介入", "Needs Action"],
    revoked: ["凭据已失效", "Revoked"],
    not_configured: ["未启用", "Not Enabled"],
  };
  if (map[s]) return tt(map[s][0], map[s][1]);
  return s || tt("未启用", "Not Enabled");
}

export function capabilityBucketTagType(bucket) {
  const b = String(bucket || "").trim().toLowerCase();
  if (b === "ready") return "success";
  if (b === "broken") return "danger";
  if (b === "recovering") return "warning";
  return "info";
}

export function normalizeCapabilityFocus(raw) {
  if (!raw || typeof raw !== "object") return null;
  const capability = normalizeCapabilityKey(raw.capability || raw.Capability);
  if (!capability) return null;
  const status = String(raw.status || raw.Status || "not_configured").trim();
  const bucket = String(raw.bucket || raw.Bucket || "not_configured").trim();
  const meta = CAPABILITY_META[capability];
  const nextRetryAt =
    raw.next_retry_at ||
    raw.nextRetryAt ||
    raw.next_attempt_at ||
    raw.nextAttemptAt ||
    raw.backoff_until ||
    raw.backoffUntil ||
    null;
  const retryAfterRaw = Number(raw.retry_after_seconds ?? raw.retryAfterSeconds ?? 0);
  const retryAfterSeconds = Number.isFinite(retryAfterRaw) && retryAfterRaw > 0 ? Math.trunc(retryAfterRaw) : 0;
  return {
    capability,
    label: meta?.label || capability,
    status,
    statusLabel: capabilityStatusLabel(status),
    bucket,
    tagType: capabilityBucketTagType(bucket),
    lastErrorCode: String(raw.last_error_code || raw.lastErrorCode || "").trim(),
    lastErrorMessage: String(raw.last_error_message || raw.lastErrorMessage || "").trim(),
    lastSuccessAt: raw.last_success_at || raw.lastSuccessAt || null,
    nextRetryAt,
    retryAfterSeconds,
  };
}

export function resolveSharedAbnormalCapabilityState({
  isStandby = false,
  isMixedRole = false,
  hasRoleCounts = false,
  rawReady = 0,
  rawBroken = 0,
  rawRecovering = 0,
  rawStandby = 0,
  rawNotConfigured = 0,
} = {}) {
  if (!hasRoleCounts) {
    if (isMixedRole) return "all";
    const candidateKinds = isStandby
      ? (rawReady > 0 ? 1 : 0) + (rawBroken > 0 ? 1 : 0) + (rawRecovering > 0 ? 1 : 0) + (rawStandby > 0 ? 1 : 0) + (rawNotConfigured > 0 ? 1 : 0)
      : (rawBroken > 0 ? 1 : 0) + (rawRecovering > 0 ? 1 : 0) + (rawStandby + rawNotConfigured > 0 ? 1 : 0);
    if (candidateKinds > 1) return "all";
  }
  if (rawBroken > 0 && rawRecovering > 0) return "all";
  if (rawBroken > 0) return "broken";
  if (rawRecovering > 0) return "recovering";
  return "all";
}

export function resolvePreferredTileState(tile = {}) {
  const hasRawBuckets = tile.rawBrokenBucketCount !== undefined || tile.rawRecoveringBucketCount !== undefined;
  if (hasRawBuckets) {
    const hasRoleCounts = Boolean(tile.hasRoleBuckets);
    const rawReady = hasRoleCounts ? Number(tile.effectiveReadyBucketCount ?? tile.ready) || 0 : Number(tile.rawReadyBucketCount ?? tile.ready) || 0;
    const rawBroken = hasRoleCounts ? Number(tile.effectiveBrokenBucketCount ?? tile.rawBrokenBucketCount) || 0 : Number(tile.rawBrokenBucketCount) || 0;
    const rawRecovering = hasRoleCounts ? Number(tile.effectiveRecoveringBucketCount ?? tile.rawRecoveringBucketCount) || 0 : Number(tile.rawRecoveringBucketCount) || 0;
    const rawStandby = Number(tile.rawStandbyBucketCount ?? tile.standbyDormant) || 0;
    const rawNotConfigured = Number(tile.rawNotConfiguredBucketCount ?? tile.notConfigured) || 0;

    if (!tile.standby) {
      const tileAbnormal = (Number(tile.broken) || 0) > 0 || (Number(tile.recovering) || 0) > 0 || Boolean(tile.companionStandbyDegraded);
      if (tileAbnormal) {
        const coreAbnormal = (Number(tile.broken) || 0) > 0 || (Number(tile.recovering) || 0) > 0;
        if (hasRoleCounts && coreAbnormal) {
          if ((Number(tile.broken) || 0) > 0 && (Number(tile.recovering) || 0) > 0) return "all";
          if ((Number(tile.broken) || 0) > 0) return rawBroken > 0 ? "broken" : "all";
          if ((Number(tile.recovering) || 0) > 0) return rawRecovering > 0 ? "recovering" : "all";
        }
        return resolveSharedAbnormalCapabilityState({
          isStandby: Boolean(!coreAbnormal && tile.companionStandbyDegraded),
          isMixedRole: Boolean(!hasRoleCounts && tile.companionStandbyDegraded),
          hasRoleCounts,
          rawReady: Number(tile.rawReadyBucketCount) || rawReady,
          rawBroken: coreAbnormal ? rawBroken : Number(tile.rawBrokenBucketCount) || 0,
          rawRecovering: coreAbnormal ? rawRecovering : Number(tile.rawRecoveringBucketCount) || 0,
          rawStandby,
          rawNotConfigured,
        });
      }
      if ((Number(tile.ready) || 0) > 0 || tile.primaryStatus === "healthy") return "ready";
      return "all";
    }

    const standbyAbnormal = tile.hasAuthoritativeStatus
      ? Boolean(tile.standbyDegraded)
      : Boolean(tile.standbyDegraded || tile.staleOnlyStandbyDegraded || rawBroken > 0 || rawRecovering > 0);
    if (standbyAbnormal) {
      return resolveSharedAbnormalCapabilityState({
        isStandby: true, isMixedRole: false, hasRoleCounts,
        rawReady, rawBroken, rawRecovering, rawStandby, rawNotConfigured,
      });
    }
    if (tile.primaryStatus === "standby" || (Number(tile.standbyDormant) || 0) > 0) return "standby";
    if (tile.primaryStatus === "standby_ready" || ["healthy", "ok", "pass"].includes(String(tile.primaryStatus || "")) || (Number(tile.ready) || 0) > 0) {
      return "ready";
    }
    return "all";
  }
  if ((Number(tile.broken) || Number(tile.standbyUnready) || 0) > 0) return "broken";
  if ((Number(tile.standbyDormant) || 0) > 0) return "standby";
  if ((Number(tile.standbyPending) || 0) > 0) return "broken";
  if ((Number(tile.recovering) || 0) > 0) return "recovering";
  if ((Number(tile.ready) || 0) > 0) return "ready";
  return "all";
}

function buildDeviceCapabilityRoute(state, abnormal = false) {
  if (state === "broken") return { name: "devices", query: { filter: "broken", action: "open_doctor" } };
  if (state === "recovering") return { name: "devices", query: { filter: "recovering", action: "open_doctor" } };
  if (abnormal) return { name: "devices", query: { filter: state === "all" ? "all" : "broken", action: "open_doctor" } };
  return { name: "devices" };
}

export function resolveCapabilityTileRoute(tile = {}) {
  const key = normalizeCapabilityKey(tile.key);
  const state = resolvePreferredTileState(tile);
  const isTileAbnormal =
    (Number(tile.broken) || 0) > 0 ||
    (Number(tile.recovering) || 0) > 0 ||
    Boolean(tile.companionStandbyDegraded) ||
    Boolean(tile.standby && (tile.standbyDegraded || tile.staleOnlyStandbyDegraded));
  if (key === "device_aps") return buildDeviceCapabilityRoute(state, isTileAbnormal);
  if (key === "family" && state !== "broken" && state !== "recovering") return { name: "family" };
  if (key) return { name: "accounts", query: { capability: key, capability_state: state } };
  if (tile.route === "accounts") {
    if ((Number(tile.broken) || 0) > 0) return { name: "accounts", query: { health: "auth_invalid" } };
    if ((Number(tile.recovering) || 0) > 0) return { name: "accounts", query: { health: "throttled" } };
  }
  return { name: tile.route || "accounts" };
}

function resolveObservabilityCapabilityState(
  isStandbySuffix,
  abnormal,
  { standby, status = "", buckets = null, roleBuckets = null } = {},
) {
  const st = String(status || "").trim().toLowerCase();
  const isStandby = typeof standby === "boolean" ? standby : isStandbySuffix || st === "standby" || st.startsWith("standby_") || st === "idle";
  const hasRoleBuckets = roleBuckets && typeof roleBuckets === "object" && !Array.isArray(roleBuckets);
  const effectiveBuckets = hasRoleBuckets ? roleBuckets : buckets;
  const hasBuckets = effectiveBuckets && typeof effectiveBuckets === "object" && !Array.isArray(effectiveBuckets);

  if (abnormal) {
    if (isStandbySuffix && !hasRoleBuckets) return "all";
    if (hasBuckets) {
      const rawReady = (Number(effectiveBuckets.ready) || 0) + (Number(effectiveBuckets.standby_ready) || 0);
      const rawBroken = (Number(effectiveBuckets.action_required) || 0) + (Number(effectiveBuckets.revoked) || 0) + (Number(effectiveBuckets.error) || 0);
      const rawRecovering = (Number(effectiveBuckets.refreshing) || 0) + (Number(effectiveBuckets.backoff) || 0);
      const rawStandby = Number(effectiveBuckets.standby) || 0;
      const rawNotConfigured = (Number(effectiveBuckets.not_configured) || 0) + (Number(effectiveBuckets.standby_unconfigured) || 0);
      return resolveSharedAbnormalCapabilityState({
        isStandby, isMixedRole: Boolean(isStandbySuffix && !hasRoleBuckets), hasRoleCounts: hasRoleBuckets,
        rawReady, rawBroken, rawRecovering, rawStandby, rawNotConfigured,
      });
    }
    return isStandby ? "all" : "broken";
  }
  if (isStandby) {
    if (st === "standby") return "standby";
    if (st === "standby_unconfigured" || st === "idle") {
      return hasBuckets && (Number(buckets.not_configured) || 0) > 0 ? "not_configured" : "all";
    }
    if (!st && hasBuckets && (Number(buckets.standby) || 0) > 0 && (Number(buckets.ready) || 0) === 0) return "standby";
  }
  return "ready";
}

export function resolveObservabilityCheckAction(
  rawName,
  abnormal,
  { canManageKeys = false, standby, status = "", buckets = null, roleBuckets = null } = {},
) {
  const raw = String(rawName || "").trim();
  if (raw === "keyring") {
    return canManageKeys ? { label: tt("密钥环管理 ↗", "Keyring ↗"), to: { name: "security", query: { tab: "keyring" } } } : null;
  }
  if (raw === "sidecar" || raw.startsWith("sidecar:")) return { label: tt("受信设备台 ↗", "Trusted Devices ↗"), to: { name: "devices" } };
  if (raw === "challenges") return { label: tt("待办验证 ↗", "Verifications ↗"), to: { name: "approvals", query: { status: "pending" } } };
  if (raw === "hme_alias" && !abnormal) return { label: tt("隐私邮箱目录 ↗", "Hide My Email ↗"), to: { name: "aliases" } };
  if (raw === "apple_capabilities" || raw === "required_capabilities") {
    return {
      label: abnormal ? tt("排查异常账号 ↗", "Check Accounts ↗") : tt("查看账号台账 ↗", "All Accounts ↗"),
      to: { name: "accounts", query: abnormal ? { health: "auth_invalid" } : undefined },
    };
  }
  const isStandbySuffix = raw.toLowerCase().endsWith("_standby");
  const capKey = normalizeCapabilityKey(isStandbySuffix ? raw.slice(0, -8) : raw);
  if (capKey === "family" && !abnormal) return { label: tt("家庭共享编排 ↗", "Family Sharing ↗"), to: { name: "family" } };
  if (capKey) {
    const meta = CAPABILITY_META[capKey];
    const capTitle = String(meta?.label || tt("就绪", "Ready")).trim();
    const needsSpace = /^[A-Za-z0-9]/.test(capTitle);
    const capabilityState = resolveObservabilityCapabilityState(isStandbySuffix, abnormal, { standby, status, buckets, roleBuckets });
    if (capKey === "device_aps") {
      return {
        label: abnormal ? tt("定位异常设备 ↗", "Inspect Devices ↗") : tt("受信设备台 ↗", "Trusted Devices ↗"),
        to: buildDeviceCapabilityRoute(capabilityState, abnormal),
      };
    }
    return {
      label: abnormal
        ? tt("定位异常账号 ↗", "Inspect Accounts ↗")
        : isEnglishLocale()
          ? `View ${capTitle} ↗`
          : `查看${needsSpace ? " " : ""}${capTitle}账号 ↗`,
      to: { name: "accounts", query: { capability: capKey, capability_state: capabilityState } },
    };
  }
  if (["scheduler", "runtime", "runtime_storage", "account_leases"].includes(raw)) {
    return { label: tt("任务中心 ↗", "Batch Tasks ↗"), to: { name: "tasks", query: { focus: "scheduler" } } };
  }
  return null;
}

export function resolveAccountCapabilityTarget(accountId, capabilityKey, bucket = "") {
  const key = normalizeCapabilityKey(capabilityKey);
  const meta = CAPABILITY_META[key];
  if (!meta) {
    return { label: tt("进入详情", "Details"), buttonType: "primary", to: { name: "account-detail", params: { id: accountId } } };
  }
  const isAbnormal = bucket === "broken" || bucket === "recovering";
  return {
    label: isAbnormal ? meta.brokenActionLabel : meta.readyActionLabel,
    buttonType: isAbnormal ? "warning" : "primary",
    to: { name: "account-detail", params: { id: accountId }, query: { section: meta.detailSection, focus: meta.detailFocus } },
  };
}

export function resolveEffectiveDeviceAction(query = {}) {
  const explicit = String(query?.action || "").trim();
  if (explicit) return explicit;
  const filter = String(query?.filter || "").trim().toLowerCase();
  return ["broken", "recovering", "expiring", "all"].includes(filter) ? "open_doctor" : "";
}

const isEligibleDeviceAccount = (item) =>
  Boolean(item) && String(item?.mailboxType || item?.mailbox_type || "icloud").toLowerCase() !== "custom";
const isDeviceAccountEnabled = (item) => item?.enabled !== false && item?.enabled !== 0;

async function scanDeviceAccountsByQuery(getAccountPageFn, baseQuery, signal) {
  const PAGE_SIZE = 100;
  let offset = 0, disabledFallback = null;
  const seenIds = new Set();

  while (!signal?.aborted) {
    const res = await getAccountPageFn({ limit: PAGE_SIZE, offset, mailboxType: "icloud", ...baseQuery, signal });
    if (signal?.aborted) return { enabledMatch: null, disabledFallback: null };
    const items = Array.isArray(res?.items) ? res.items : [];
    if (items.length === 0) break;

    let identifiedCount = 0, newIdentifiedCount = 0;
    for (const item of items) {
      if (item && item.id !== undefined && item.id !== null && String(item.id) !== "") {
        identifiedCount += 1;
        const idKey = String(item.id);
        if (!seenIds.has(idKey)) { seenIds.add(idKey); newIdentifiedCount += 1; }
      }
      if (!isEligibleDeviceAccount(item)) continue;
      if (isDeviceAccountEnabled(item)) return { enabledMatch: item, disabledFallback };
      if (!disabledFallback) disabledFallback = item;
    }

    const totalNum = Number(res?.total);
    const hasExplicitTotal = Number.isFinite(totalNum) && totalNum >= 0;
    const normalizedTotal = hasExplicitTotal ? Math.trunc(totalNum) : -1;
    const pageOffset = Number(res?.offset);
    const nextOffset = Number.isFinite(pageOffset) && pageOffset >= 0 ? Math.trunc(pageOffset) + items.length : offset + items.length;
    const effectiveLimit = Number.isFinite(Number(res?.limit)) && Number(res?.limit) >= 1 ? Math.trunc(Number(res.limit)) : PAGE_SIZE;
    const hasMore =
      typeof res?.hasMore === "boolean"
        ? res.hasMore
        : typeof res?.has_more === "boolean"
          ? res.has_more
          : hasExplicitTotal
            ? nextOffset < normalizedTotal
            : items.length >= effectiveLimit;
    if (!hasMore || nextOffset <= offset || (identifiedCount > 0 && newIdentifiedCount === 0)) break;
    offset = nextOffset;
  }
  return { enabledMatch: null, disabledFallback };
}

export async function resolveDeviceFilterAccount(getAccountPageFn, rawFilter, signal) {
  const filter = String(rawFilter || "").trim().toLowerCase();
  if (signal?.aborted || typeof getAccountPageFn !== "function" || !["broken", "recovering", "expiring", "all"].includes(filter)) {
    return null;
  }
  try {
    const queries =
      filter === "all"
        ? ["broken", "recovering", "not_configured", "standby"].map((capabilityState) => ({ capability: "device_aps", capabilityState }))
        : [filter === "expiring" ? { apsExpiring: true } : { capability: "device_aps", capabilityState: filter }];
    let firstDisabledFallback = null;
    for (const query of queries) {
      if (signal?.aborted) return null;
      const { enabledMatch, disabledFallback } = await scanDeviceAccountsByQuery(getAccountPageFn, query, signal);
      if (signal?.aborted) return null;
      if (enabledMatch) return enabledMatch;
      if (!firstDisabledFallback && disabledFallback) firstDisabledFallback = disabledFallback;
    }
    return firstDisabledFallback;
  } catch {
    return null;
  }
}
