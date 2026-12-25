import { tt } from "../i18n/index.js";
import { apiRequest } from "./client.js";
import { useAuth } from "../stores/auth.js";

const safeNonNegInt = (v, fb = 0) => {
  if (v === null || v === undefined || typeof v === "boolean") return fb;
  if (typeof v === "string" && v.trim() === "") return fb;
  const n = Number(v);
  return Number.isFinite(n) && n >= 0 ? Math.trunc(n) : fb;
};
const safeBool = (v, fb = false) => {
  if (typeof v === "boolean") return v;
  if (v === null || v === undefined) return fb;
  if (typeof v === "string") {
    const lower = v.trim().toLowerCase();
    if (lower === "true" || lower === "1") return true;
    if (lower === "false" || lower === "0") return false;
    return fb;
  }
  return Boolean(v);
};
const clampPercent = (v) => (!Number.isFinite(Number(v)) || Number(v) <= 0 ? 0 : Number(v) >= 100 ? 100 : Math.round(Number(v) * 10) / 10);
const cleanTimestamp = (v) => (typeof v === "string" && v.trim() && !v.trim().startsWith("0001-01-01") ? v.trim() : null);

export const GOVERNANCE_MIB = 1024 ** 2;
export const GOVERNANCE_GIB = 1024 ** 3;
export const GOVERNANCE_DISK_LIMIT_MIN_BYTES = 64 * GOVERNANCE_MIB;
export const GOVERNANCE_DISK_LIMIT_MAX_BYTES = 1024 * GOVERNANCE_GIB;

export const DEFAULT_RESOURCE_GOVERNANCE_POLICY = Object.freeze({
  auto_cleanup_enabled: true,
  disk_limit_bytes: 10 * GOVERNANCE_GIB,
  disk_retention_days: 0,
  metadata_retention_days: 0,
  keep_latest_per_alias: 5,
  clear_evicted_search_body: true,
  batch_job_retention_days: 90,
  unattributed_retention_days: 30,
  orphan_file_gc_enabled: true,
  updated_at: null,
});

export function formatGovernanceBytes(value) {
  const bytes = safeNonNegInt(value, 0);
  if (bytes >= 1024 ** 4) return `${(bytes / 1024 ** 4).toFixed(2)} TB`;
  if (bytes >= 1024 ** 3) return `${(bytes / 1024 ** 3).toFixed(2)} GB`;
  if (bytes >= 1024 ** 2) return `${(bytes / 1024 ** 2).toFixed(1)} MB`;
  if (bytes >= 1024) return `${(bytes / 1024).toFixed(1)} KB`;
  return `${bytes} B`;
}

export function formatGovernancePct(value) {
  return `${clampPercent(value).toFixed(1)}%`;
}

export function bytesToGovernanceGB(bytes) {
  const safe = safeNonNegInt(bytes, 0);
  if (safe === 0) return 0;
  return Number((safe / GOVERNANCE_GIB).toFixed(4));
}

export function governanceGBToBytes(gb) {
  const numeric = Number(gb);
  if (!Number.isFinite(numeric) || numeric <= 0) return 0;
  return Math.round(numeric * GOVERNANCE_GIB);
}

export function normalizeResourceGovernancePolicy(raw = {}) {
  const src = raw && typeof raw === "object" && !Array.isArray(raw) ? raw : {};
  const d = DEFAULT_RESOURCE_GOVERNANCE_POLICY;
  return {
    auto_cleanup_enabled: safeBool(src.auto_cleanup_enabled ?? src.autoCleanupEnabled, d.auto_cleanup_enabled),
    disk_limit_bytes: safeNonNegInt(src.disk_limit_bytes ?? src.diskLimitBytes, d.disk_limit_bytes),
    disk_retention_days: safeNonNegInt(src.disk_retention_days ?? src.diskRetentionDays, d.disk_retention_days),
    metadata_retention_days: safeNonNegInt(src.metadata_retention_days ?? src.metadataRetentionDays, d.metadata_retention_days),
    keep_latest_per_alias: Math.max(1, safeNonNegInt(src.keep_latest_per_alias ?? src.keepLatestPerAlias, d.keep_latest_per_alias)),
    clear_evicted_search_body: safeBool(src.clear_evicted_search_body ?? src.clearEvictedSearchBody, d.clear_evicted_search_body),
    batch_job_retention_days: safeNonNegInt(src.batch_job_retention_days ?? src.batchJobRetentionDays, d.batch_job_retention_days),
    unattributed_retention_days: safeNonNegInt(src.unattributed_retention_days ?? src.unattributedRetentionDays, d.unattributed_retention_days),
    orphan_file_gc_enabled: safeBool(src.orphan_file_gc_enabled ?? src.orphanFileGcEnabled, d.orphan_file_gc_enabled),
    updated_at: cleanTimestamp(src.updated_at ?? src.updatedAt),
  };
}

export function buildResourceGovernancePolicyPayload(input = {}, { partial = false } = {}) {
  const src = input && typeof input === "object" && !Array.isArray(input) ? input : {};
  const pick = (snake, camel) => {
    if (Object.prototype.hasOwnProperty.call(src, snake) && src[snake] !== undefined) return src[snake];
    if (camel && Object.prototype.hasOwnProperty.call(src, camel) && src[camel] !== undefined) return src[camel];
    return undefined;
  };
  if (partial) {
    const body = {};
    const autoCleanup = pick("auto_cleanup_enabled", "autoCleanupEnabled");
    if (autoCleanup !== undefined) body.auto_cleanup_enabled = safeBool(autoCleanup, DEFAULT_RESOURCE_GOVERNANCE_POLICY.auto_cleanup_enabled);
    const rawBytes = pick("disk_limit_bytes", "diskLimitBytes");
    const rawGB = pick("disk_limit_gb", "diskLimitGB");
    if (rawBytes !== undefined && rawBytes !== null) {
      body.disk_limit_bytes = safeNonNegInt(rawBytes, DEFAULT_RESOURCE_GOVERNANCE_POLICY.disk_limit_bytes);
    } else if (rawGB !== undefined && rawGB !== null) {
      body.disk_limit_bytes = governanceGBToBytes(rawGB);
    }
    const diskRet = pick("disk_retention_days", "diskRetentionDays");
    if (diskRet !== undefined) body.disk_retention_days = safeNonNegInt(diskRet, 0);
    const metaRet = pick("metadata_retention_days", "metadataRetentionDays");
    if (metaRet !== undefined) body.metadata_retention_days = safeNonNegInt(metaRet, 0);
    const keepLatest = pick("keep_latest_per_alias", "keepLatestPerAlias");
    if (keepLatest !== undefined) body.keep_latest_per_alias = safeNonNegInt(keepLatest, DEFAULT_RESOURCE_GOVERNANCE_POLICY.keep_latest_per_alias);
    const clearEvicted = pick("clear_evicted_search_body", "clearEvictedSearchBody");
    if (clearEvicted !== undefined) body.clear_evicted_search_body = safeBool(clearEvicted, DEFAULT_RESOURCE_GOVERNANCE_POLICY.clear_evicted_search_body);
    const batchRet = pick("batch_job_retention_days", "batchJobRetentionDays");
    if (batchRet !== undefined) body.batch_job_retention_days = safeNonNegInt(batchRet, DEFAULT_RESOURCE_GOVERNANCE_POLICY.batch_job_retention_days);
    const unattrRet = pick("unattributed_retention_days", "unattributedRetentionDays");
    if (unattrRet !== undefined) body.unattributed_retention_days = safeNonNegInt(unattrRet, DEFAULT_RESOURCE_GOVERNANCE_POLICY.unattributed_retention_days);
    const orphanGc = pick("orphan_file_gc_enabled", "orphanFileGcEnabled");
    if (orphanGc !== undefined) body.orphan_file_gc_enabled = safeBool(orphanGc, DEFAULT_RESOURCE_GOVERNANCE_POLICY.orphan_file_gc_enabled);
    return body;
  }

  const rawBytes = src.disk_limit_bytes ?? src.diskLimitBytes;
  const diskLimitBytes = rawBytes !== undefined && rawBytes !== null
    ? safeNonNegInt(rawBytes, 0)
    : governanceGBToBytes(src.disk_limit_gb ?? src.diskLimitGB ?? 0);
  return {
    auto_cleanup_enabled: safeBool(src.auto_cleanup_enabled ?? src.autoCleanupEnabled, DEFAULT_RESOURCE_GOVERNANCE_POLICY.auto_cleanup_enabled),
    disk_limit_bytes: diskLimitBytes,
    disk_retention_days: safeNonNegInt(src.disk_retention_days ?? src.diskRetentionDays, 0),
    metadata_retention_days: safeNonNegInt(src.metadata_retention_days ?? src.metadataRetentionDays, 0),
    keep_latest_per_alias: safeNonNegInt(src.keep_latest_per_alias ?? src.keepLatestPerAlias, DEFAULT_RESOURCE_GOVERNANCE_POLICY.keep_latest_per_alias),
    clear_evicted_search_body: safeBool(src.clear_evicted_search_body ?? src.clearEvictedSearchBody, DEFAULT_RESOURCE_GOVERNANCE_POLICY.clear_evicted_search_body),
    batch_job_retention_days: safeNonNegInt(src.batch_job_retention_days ?? src.batchJobRetentionDays, DEFAULT_RESOURCE_GOVERNANCE_POLICY.batch_job_retention_days),
    unattributed_retention_days: safeNonNegInt(src.unattributed_retention_days ?? src.unattributedRetentionDays, DEFAULT_RESOURCE_GOVERNANCE_POLICY.unattributed_retention_days),
    orphan_file_gc_enabled: safeBool(src.orphan_file_gc_enabled ?? src.orphanFileGcEnabled, DEFAULT_RESOURCE_GOVERNANCE_POLICY.orphan_file_gc_enabled),
  };
}

export function validateResourceGovernancePolicy(input = {}) {
  const payload = buildResourceGovernancePolicyPayload(input);
  if (
    payload.disk_limit_bytes !== 0 &&
    (payload.disk_limit_bytes < GOVERNANCE_DISK_LIMIT_MIN_BYTES || payload.disk_limit_bytes > GOVERNANCE_DISK_LIMIT_MAX_BYTES)
  ) {
    return tt(
      "磁盘上限必须为 0（不限）或 64 MiB ~ 1 TiB（0.0625 ~ 1024 GB）",
      "Disk cap must be 0 (Unlimited) or between 64 MiB and 1 TiB (0.0625–1024 GB)",
    );
  }
  if (payload.disk_retention_days < 0 || payload.disk_retention_days > 3650) {
    return tt("磁盘保留天数必须在 0 ~ 3650 之间", "Disk retention days must be between 0 and 3650");
  }
  if (
    payload.metadata_retention_days !== 0 &&
    (payload.metadata_retention_days < 7 || payload.metadata_retention_days > 3650)
  ) {
    return tt(
      "数据库元数据保留天数必须为 0（不删除历史记录）或 7 ~ 3650 天",
      "DB metadata retention days must be 0 (never delete history) or 7–3650 days",
    );
  }
  if (payload.keep_latest_per_alias < 1 || payload.keep_latest_per_alias > 100) {
    return tt("每别名保底条数必须在 1 ~ 100 之间", "Minimum kept messages per alias must be between 1 and 100");
  }
  if (payload.batch_job_retention_days < 7 || payload.batch_job_retention_days > 3650) {
    return tt("批量任务保留天数必须在 7 ~ 3650 之间", "Batch job retention days must be between 7 and 3650");
  }
  if (payload.unattributed_retention_days < 7 || payload.unattributed_retention_days > 3650) {
    return tt("未归属邮件保留天数必须在 7 ~ 3650 之间", "Unattributed mail retention days must be between 7 and 3650");
  }
  return "";
}

export function normalizeArchiveGovernance(raw = {}) {
  const src = raw && typeof raw === "object" && !Array.isArray(raw) ? raw : {};
  const maxBytes = safeNonNegInt(src.max_bytes ?? src.maxBytes, 0);
  const usedBytes = safeNonNegInt(src.used_bytes ?? src.usedBytes, 0);
  const unlimited = maxBytes === 0;
  const rawPct = src.usage_pct ?? src.usagePct;
  const usagePct = unlimited
    ? 0
    : rawPct !== undefined && rawPct !== null && Number.isFinite(Number(rawPct))
      ? clampPercent(rawPct)
      : maxBytes > 0 ? clampPercent((usedBytes / maxBytes) * 100) : 0;
  const retentionDays = safeNonNegInt(src.retention_days ?? src.retentionDays, 0);
  return {
    configured: Boolean(src.configured),
    unlimited,
    max_bytes: maxBytes,
    used_bytes: usedBytes,
    usage_pct: usagePct,
    usage_pct_text: formatGovernancePct(usagePct),
    used_bytes_text: formatGovernanceBytes(usedBytes),
    get max_bytes_text() {
      return unlimited ? tt("不限", "Unlimited") : formatGovernanceBytes(maxBytes);
    },
    retention_days: retentionDays,
    get retention_label() {
      if (retentionDays === 0 && unlimited) {
        return tt("容量不限（不按容量上限淘汰）", "Unlimited capacity (no cap eviction)");
      }
      return retentionDays === 0
        ? tt("仅按容量上限 FIFO 淘汰", "Capacity-only FIFO eviction")
        : tt(`${retentionDays} 天自动淘汰`, `Auto-evict after ${retentionDays} day(s)`);
    },
    available_messages: safeNonNegInt(src.available_messages ?? src.availableMessages, 0),
    evicted_messages: safeNonNegInt(src.evicted_messages ?? src.evictedMessages, 0),
    oversized_messages: safeNonNegInt(src.oversized_messages ?? src.oversizedMessages, 0),
    missing_messages: safeNonNegInt(src.missing_messages ?? src.missingMessages, 0),
    oldest_available_at: cleanTimestamp(src.oldest_available_at ?? src.oldestAvailableAt),
  };
}

export function normalizeResourceGovernance(raw = {}) {
  const root = raw && typeof raw === "object" && !Array.isArray(raw)
    ? (raw.data && typeof raw.data === "object" && !Array.isArray(raw.data) ? raw.data : raw)
    : {};
  return {
    checked_at: cleanTimestamp(root.checked_at ?? root.checkedAt) || "",
    policy: normalizeResourceGovernancePolicy(root.policy),
    archive: normalizeArchiveGovernance(root.archive),
    clients: (Array.isArray(root.clients) ? root.clients : []).map((item, idx) => {
      const c = item && typeof item === "object" ? item : {};
      const activeLeases = safeNonNegInt(c.active_leases ?? c.activeLeases, 0);
      const sharedAliases = safeNonNegInt(c.shared_aliases ?? c.sharedAliases, 0);
      const hasOccupiedField = c.occupied_aliases != null || c.occupiedAliases != null;
      const occupiedAliases = hasOccupiedField
        ? safeNonNegInt(c.occupied_aliases ?? c.occupiedAliases, 0)
        : activeLeases + sharedAliases;
      const archivedMessages = safeNonNegInt(c.archived_messages ?? c.archivedMessages, 0);
      const archivedBytes = safeNonNegInt(c.archived_bytes ?? c.archivedBytes, 0);
      const hasStorageShare = c.storage_share_pct != null || c.storageSharePct != null;
      const storageSharePct = clampPercent(c.storage_share_pct ?? c.storageSharePct);
      const costSharePct = clampPercent(c.cost_share_pct ?? c.costSharePct);
      return {
        client_id: c.client_id ?? c.clientId ?? idx + 1,
        client_name: String(c.client_name ?? c.clientName ?? c.project ?? "").trim() || "-",
        enabled: Boolean(c.enabled),
        active_leases: activeLeases,
        shared_aliases: sharedAliases,
        has_occupied_aliases: hasOccupiedField,
        occupied_aliases: occupiedAliases,
        archived_messages: archivedMessages,
        archived_bytes: archivedBytes,
        archived_bytes_text: formatGovernanceBytes(archivedBytes),
        has_storage_share: hasStorageShare,
        storage_share_pct: storageSharePct,
        storage_share_pct_text: formatGovernancePct(storageSharePct),
        claimed_today: safeNonNegInt(c.claimed_today ?? c.claimedToday, 0),
        claims_7d: safeNonNegInt(c.claims_7d ?? c.claims7d, 0),
        commits_7d: safeNonNegInt(c.commits_7d ?? c.commits7d, 0),
        webhook_deliveries_7d: safeNonNegInt(c.webhook_deliveries_7d ?? c.webhookDeliveries7d, 0),
        activity_units_7d: safeNonNegInt(c.activity_units_7d ?? c.activityUnits7d, 0),
        cost_share_pct: costSharePct,
        cost_share_pct_text: formatGovernancePct(costSharePct),
      };
    }),
  };
}

export async function updateResourceGovernancePolicy(payload = {}, optionsOrCsrf = {}) {
  const partial = typeof optionsOrCsrf === "object" && Boolean(optionsOrCsrf?.partial);
  const body = buildResourceGovernancePolicyPayload(payload, { partial });
  const csrfToken = typeof optionsOrCsrf === "string" ? optionsOrCsrf : optionsOrCsrf?.csrfToken || useAuth().state.csrfToken;
  const signal = typeof optionsOrCsrf === "object" ? optionsOrCsrf?.signal : undefined;
  const data = await apiRequest("/system/resource-governance/policy", { method: "PUT", body, csrfToken, signal });
  const res = data?.data && typeof data.data === "object" && !Array.isArray(data.data) ? data.data : data || {};
  const hasArchive = Boolean(res.archive && typeof res.archive === "object" && !Array.isArray(res.archive));
  return {
    policy: normalizeResourceGovernancePolicy(res.policy),
    archive: hasArchive ? normalizeArchiveGovernance(res.archive) : null,
    archive_refresh_error: Boolean(res.archive_refresh_error ?? data?.archive_refresh_error),
  };
}

export async function pruneResourceGovernance(payload = {}, optionsOrCsrf = {}) {
  const rawDays = payload?.retention_days ?? payload?.retentionDays;
  const body = rawDays !== undefined && rawDays !== null && rawDays !== "" ? { retention_days: Math.min(3650, safeNonNegInt(rawDays, 0)) } : {};
  const csrfToken = typeof optionsOrCsrf === "string" ? optionsOrCsrf : optionsOrCsrf?.csrfToken || useAuth().state.csrfToken;
  const signal = typeof optionsOrCsrf === "object" ? optionsOrCsrf?.signal : undefined;
  const data = await apiRequest("/system/resource-governance/prune", { method: "POST", body, csrfToken, signal });
  const res = data?.data || data || {};
  const freedBytes = safeNonNegInt(res.retention_freed_bytes, 0);
  return {
    applied_retention_days: safeNonNegInt(res.applied_retention_days, 0),
    retention_evicted_messages: safeNonNegInt(res.retention_evicted_messages, 0),
    retention_freed_bytes: freedBytes,
    retention_freed_bytes_text: formatGovernanceBytes(freedBytes),
    archive: normalizeArchiveGovernance(res.archive),
  };
}
