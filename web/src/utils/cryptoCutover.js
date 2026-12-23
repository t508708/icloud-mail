import { isEnglish, tt } from "../i18n/index.js";

const toInt = (v) => {
  const n = Number(v);
  return Number.isFinite(n) && n >= 0 ? Math.trunc(n) : 0;
};

const TARGET_CATALOG_RAW = [
  { name: "apple_native_devices", table: "apple_native_devices", column: "device_ciphertext", prefix: "an2", zh: "虚拟 Mac 硬件身份档案", en: "Virtual Mac Device Identity" },
  { name: "apple_native_sessions", table: "apple_native_sessions", column: "session_ciphertext", prefix: "ans2", zh: "Apple 原生设备认证会话", en: "Native Apple Auth Sessions" },
  { name: "apple_aps_devices", table: "apple_aps_devices", column: "encrypted_payload", prefix: "aap2", zh: "设备推送证书与私钥", en: "APS Push Certificates & Keys" },
  { name: "apple_store_sessions", table: "apple_store_sessions", column: "encrypted_payload", prefix: "ast2", zh: "App Store 订阅与回执会话", en: "App Store Billing Sessions" },
  { name: "device_generations", table: "device_generations", column: "encrypted_bundle", prefix: "dg2", zh: "持久设备代次冻结快照", en: "Device Generation Snapshots" },
  { name: "accounts", table: "accounts", column: "password_ciphertext", prefix: "ap2", zh: "主账号基础登录凭据", en: "Account Primary Credentials" },
  { name: "mail_receivers", table: "mail_receivers", column: "password_ciphertext", prefix: "mrp2", zh: "邮件接收通道 IMAP 凭据", en: "Mail Receiver IMAP Credentials" },
  { name: "account_proxy_configs:endpoint", table: "account_proxy_configs", column: "endpoint_ciphertext", prefix: "apc2", zh: "账号独立出口代理地址", en: "Account Egress Proxy Endpoints" },
  { name: "account_proxy_configs:upstream", table: "account_proxy_configs", column: "upstream_ciphertext", prefix: "apc2", zh: "账号独立出口上游鉴权", en: "Account Egress Upstream Auth" },
  { name: "pool_clients", table: "pool_clients", column: "webhook_secret_ciphertext", prefix: "whs2", zh: "邮箱池客户 Webhook 签名密钥", en: "Pool Client Webhook Secrets" },
  { name: "pending_alias_api_keys", table: "pending_alias_api_keys", column: "api_key_ciphertext", prefix: "ak2", zh: "待发放隐藏邮箱 API 密钥", en: "Pending Alias API Keys" },
  { name: "hme_creation_intents", table: "hme_creation_intents", column: "api_key_ciphertext", prefix: "ak2i", zh: "隐藏邮箱创建意图暂存密钥", en: "Alias Creation Intent Keys" },
  { name: "aliases", table: "aliases", column: "credential_ciphertext", prefix: "mc2", zh: "隐藏邮箱专属访问凭据", en: "Hide My Email Access Credentials" },
  { name: "apple_web_sessions", table: "apple_web_sessions", column: "session_ciphertext", prefix: "as2", zh: "iCloud Web 热备会话", en: "iCloud Web Standby Sessions" },
  { name: "apple_account_sessions", table: "apple_account_sessions", column: "session_ciphertext", prefix: "as2", zh: "Apple Account Web 会话", en: "Apple Account Web Sessions" },
  { name: "account_auto_login_configs", table: "account_auto_login_configs", column: "credentials_ciphertext", prefix: "al2", zh: "无人值守自动保活凭据", en: "Auto-Keepalive Credentials" },
  { name: "apple_family_invitations", table: "apple_family_invitations", column: "encrypted_invite_code", prefix: "afi2", zh: "家庭共享加密邀请码", en: "Family Sharing Invite Codes" },
  { name: "device_app_passwords", table: "device_app_passwords", column: "password_ciphertext", prefix: "app2", zh: "设备专用密码托管凭据", en: "Managed App-Specific Passwords" },
  { name: "apple_store_sessions:framework", table: "apple_store_sessions", column: "store_framework_state_enc", prefix: "as2", zh: "商店框架状态", en: "Store Framework State" },
  { name: "apple_app_passwords", table: "apple_app_passwords", column: "password_enc", prefix: "as2", zh: "Apple 应用专用密码", en: "Apple App-Specific Passwords" },
];

export const TARGET_CATALOG = Object.freeze(
  TARGET_CATALOG_RAW.map((entry) =>
    Object.freeze({
      name: entry.name,
      table: entry.table,
      column: entry.column,
      prefix: entry.prefix,
      labelZh: entry.zh,
      labelEn: entry.en,
      get label() {
        return isEnglish.value ? entry.en : entry.zh;
      },
    }),
  ),
);

export function summarizeInventoryTargetCounts(targets = TARGET_CATALOG) {
  const source = Array.isArray(targets) && targets.length > 0 ? targets : TARGET_CATALOG;
  const tables = new Set();
  let columnCount = 0;
  for (const item of source) {
    if (!item || typeof item !== "object") continue;
    const rawTable = String(item.table || "").trim();
    const rawName = String(item.name || "").trim();
    const groupKey = rawTable
      ? rawTable
      : rawName === "account_proxy_endpoint" || rawName === "account_proxy_upstream"
        ? "account_proxy_configs"
        : rawName;
    if (groupKey) tables.add(groupKey);
    columnCount += 1;
  }
  if (columnCount <= 0 || tables.size <= 0) {
    const fallbackTables = new Set(TARGET_CATALOG.map((item) => item.table));
    return { tableCount: fallbackTables.size, columnCount: TARGET_CATALOG.length };
  }
  return {
    tableCount: tables.size,
    columnCount,
  };
}

const DEFAULT_TARGET_COUNTS = Object.freeze(summarizeInventoryTargetCounts(TARGET_CATALOG));

const TARGET_META_MAP = new Map(TARGET_CATALOG.map((item) => [item.name, item]));

function buildStage2Summary(tableCount, columnCount) {
  return isEnglish.value
    ? `All ${tableCount} tables (${columnCount} columns) are 100% upgraded to v2 envelopes; ready to block unkeyed tokens.`
    : `${tableCount} 表 ${columnCount} 列非空密文已 100% 升级为 v2 信封，可安全开启无标识派生令牌拦截。`;
}

export const CUTOVER_STAGE_META = Object.freeze({
  stage0_v1_compat: Object.freeze({
    index: 0,
    tone: "lg-badge--info",
    get badge() {
      return tt("阶段 0 · 双读兼容写 v1", "Stage 0 · Dual-Read / v1 Write");
    },
    get summary() {
      return tt(
        "当前仍以旧版 v1 信封写入新数据（全量支持 v1/v2 双读），随时可开启 v2 写入进入迁移。",
        "New writes use legacy v1 envelopes with v1/v2 dual-read active. Enable v2 writes anytime to begin migration.",
      );
    },
  }),
  stage1_v2_reencrypting: Object.freeze({
    index: 1,
    tone: "lg-badge--warn",
    get badge() {
      return tt("阶段 1 · v2 写入与存量迁移中", "Stage 1 · v2 Write & Re-encrypting");
    },
    get summary() {
      return tt(
        "新写入已采用带 kid 的 v2 信封，库内尚有存量 v1 密文待逐批在线重加密。",
        "New writes use keyed v2 envelopes; remaining legacy v1 ciphertexts are ready for online batch re-encryption.",
      );
    },
  }),
  stage2_v2_covered: Object.freeze({
    index: 2,
    tone: "lg-badge--ok",
    get badge() {
      return tt("阶段 2 · 全表 v2 覆盖就绪", "Stage 2 · 100% v2 Coverage");
    },
    get summary() {
      return buildStage2Summary(DEFAULT_TARGET_COUNTS.tableCount, DEFAULT_TARGET_COUNTS.columnCount);
    },
  }),
  stage3_strict_keyed: Object.freeze({
    index: 3,
    tone: "lg-badge--ok",
    get badge() {
      return tt("阶段 3 · 强标识令牌强制态", "Stage 3 · Strict Keyed Tokens");
    },
    get summary() {
      return tt(
        "已拒绝无密钥标识旧版派生令牌；挂载新活动主密钥并完成换钥后即可退役 primary。",
        "Unkeyed legacy tokens are blocked. Activate a named master key and finish re-encryption to retire primary.",
      );
    },
  }),
  stage4_primary_retired: Object.freeze({
    index: 4,
    tone: "lg-badge--ok",
    get badge() {
      return tt("阶段 4 · 初代主密钥已退役", "Stage 4 · Primary Key Retired");
    },
    get summary() {
      return tt(
        "全库密文已绑定新一代命名主密钥且初代 primary 已安全退役，完成终态闭环。",
        "All ciphertexts are bound to the named active key and the legacy primary key is permanently retired.",
      );
    },
  }),
});

export function clampCoveragePct(v2Count, nonEmptyRows) {
  const nonEmpty = toInt(nonEmptyRows);
  const v2 = toInt(v2Count);
  if (nonEmpty <= 0) return 100;
  if (v2 <= 0) return 0;
  if (v2 >= nonEmpty) return 100;
  return Math.min(99.99, Math.round((v2 / nonEmpty) * 10000) / 100);
}

export function formatPct(pct) {
  if (pct == null) return tt("待核查", "Pending");
  const n = Number(pct);
  if (!Number.isFinite(n) || n <= 0) return "0%";
  if (n >= 100) return "100%";
  return `${n.toFixed(n % 1 === 0 ? 0 : 2)}%`;
}

export function isInventoryFullyCovered(inv) {
  if (!inv) return false;
  return (
    inv.v2CoveragePct === 100 &&
    inv.legacyEnvelopeCount === 0 &&
    inv.unkeyedCount === 0 &&
    inv.corruptCount === 0
  );
}

export function canExecuteCutoverAction(
  action,
  model,
  { canManageKeys = true, forbidden = false, stale = false, loading = false, submittingAction = "" } = {},
) {
  if (!action || !model || !canManageKeys || forbidden || stale || loading || Boolean(submittingAction)) {
    return false;
  }
  const isTerminalRetired = Boolean(model.primaryRetired || model.cutoverStage === "stage4_primary_retired");
  if (action === "reencrypt") return Boolean(model.gates?.canStartReencrypt) && !model.jobBusy;
  if (action === "reject_on") return !model.rejectUnkeyedTokens && Boolean(model.gates?.canRejectUnkeyedTokens);
  if (action === "reject_off") {
    return (
      Boolean(model.rejectUnkeyedTokens) &&
      !model.envRejectUnkeyedTokens &&
      !isTerminalRetired
    );
  }
  if (action === "retire") {
    return Boolean(model.gates?.canRetirePrimary) && !isTerminalRetired;
  }
  return false;
}

export function formatKeyDistribution(byKeyId = {}) {
  const entries = Object.entries(byKeyId || {}).filter(([, count]) => toInt(count) > 0);
  if (!entries.length) return tt("空表（无密文）", "Empty (no ciphertext)");
  return entries
    .sort((a, b) => toInt(b[1]) - toInt(a[1]))
    .map(([kid, count]) => `${kid}: ${toInt(count)}`)
    .join(" · ");
}

function inferCutoverStage({
  v2WriteEnabled,
  rejectUnkeyedTokens,
  activeKeyId,
  inv,
  explicitPrimaryRetired,
  allOnNamedActiveKey,
}) {
  if (!v2WriteEnabled) return "stage0_v1_compat";
  if (inv.legacyEnvelopeCount > 0 || inv.unkeyedCount > 0 || inv.corruptCount > 0) return "stage1_v2_reencrypting";
  if (!rejectUnkeyedTokens) return "stage2_v2_covered";
  if (explicitPrimaryRetired === false || inv.boundKeyId === "primary") {
    return "stage3_strict_keyed";
  }
  if (
    explicitPrimaryRetired === true &&
    inv.primaryCount === 0 &&
    (!activeKeyId || activeKeyId !== "primary")
  ) {
    return "stage4_primary_retired";
  }
  if (
    inv.readyToRetirePrimary &&
    activeKeyId &&
    activeKeyId !== "primary" &&
    inv.primaryCount === 0 &&
    ((inv.boundKeyId && inv.boundKeyId !== "primary") || allOnNamedActiveKey)
  ) {
    return "stage4_primary_retired";
  }
  return "stage3_strict_keyed";
}

function resolveLocalizedTargetLabel(t, meta) {
  const domainLabel = String(t?.domain_label || "").trim();
  const domainLabelEn = String(t?.domain_label_en || "").trim();
  if (isEnglish.value) {
    if (domainLabelEn) return domainLabelEn;
    if (meta?.labelEn) return meta.labelEn;
    const candidate = domainLabel || String(t?.label || "").trim();
    if (candidate && !/[\u4e00-\u9fff]/.test(candidate)) return candidate;
    return String(t?.name || meta?.name || "").replaceAll("_", " ");
  }
  return domainLabel || meta?.label || t?.label || t?.name || "";
}

export function normalizeKeyInventoryPayload(raw = {}) {
  const invRaw = raw?.inventory || {};
  const legacyEnvelopeCount = toInt(invRaw.legacy_envelope_count ?? invRaw.legacy_count);
  const unkeyedCount = toInt(invRaw.unkeyed_count);
  const corruptCount = toInt(invRaw.corrupt_count);
  const primaryCount = toInt(invRaw.primary_count);

  const rawTargets = Array.isArray(invRaw.targets) ? invRaw.targets : [];
  const isDomainTargetPayload = rawTargets.some((t) => Boolean(t?.domain_label));
  const rawTargetMap = new Map(rawTargets.map((t) => [t?.name, t]));
  const byTargetLegacy = invRaw.by_target && typeof invRaw.by_target === "object" ? invRaw.by_target : {};

  function normalizeTargetRecord(t, meta = null) {
    const targetByKeyId = t.by_key_id && typeof t.by_key_id === "object" ? t.by_key_id : {};
    const targetV2ByKeyId =
      t.v2_by_key_id && typeof t.v2_by_key_id === "object"
        ? Object.fromEntries(Object.entries(t.v2_by_key_id).map(([kid, count]) => [kid, toInt(count)]))
        : null;
    const targetKeyedSum = Object.entries(targetByKeyId).reduce(
      (sum, [kid, count]) => (kid === "corrupt" ? sum : sum + toInt(count)),
      0,
    );
    const corrupt = toInt(t.corrupt_count);
    const nonEmpty = t.non_empty_rows != null ? toInt(t.non_empty_rows) : targetKeyedSum + corrupt;
    const v1 = toInt(t.v1_legacy_count ?? t.legacy_count);
    const unkeyed = toInt(t.unkeyed_count);
    const v2 = t.v2_count != null ? toInt(t.v2_count) : Math.max(0, nonEmpty - Math.max(v1, unkeyed) - corrupt);
    return {
      name: t.name || meta?.name || "",
      get label() {
        return resolveLocalizedTargetLabel(t, meta);
      },
      table: t.table || meta?.table || "",
      column: t.column || meta?.column || "-",
      prefix: t.v2_envelope_prefix || meta?.prefix || "v2",
      hasRecords: t.has_records != null ? Boolean(t.has_records) : nonEmpty > 0,
      totalRows: t.total_rows != null ? toInt(t.total_rows) : nonEmpty,
      nonEmptyRows: nonEmpty,
      activeRows: t.active_rows != null ? toInt(t.active_rows) : null,
      inactiveRows: t.inactive_rows != null ? toInt(t.inactive_rows) : null,
      v1LegacyCount: v1,
      v2Count: v2,
      unkeyedCount: unkeyed,
      primaryCount: toInt(t.primary_count),
      corruptCount: corrupt,
      byKeyId: targetByKeyId,
      v2ByKeyId: targetV2ByKeyId,
      v2CoveragePct: clampCoveragePct(v2, nonEmpty),
    };
  }

  let targets = [];
  if (isDomainTargetPayload) {
    targets = rawTargets
      .filter((t) => t && t.name)
      .map((t) => normalizeTargetRecord(t, TARGET_META_MAP.get(t.name)));
  } else {
    targets = TARGET_CATALOG.map((meta) => {
      const t = rawTargetMap.get(meta.name);
      if (t) {
        return normalizeTargetRecord(t, meta);
      }
      const buckets = byTargetLegacy[meta.name] || {};
      const corrupt = toInt(buckets.corrupt);
      const unkeyed = toInt(buckets.unkeyed);
      const byKeyId = Object.fromEntries(Object.entries(buckets).filter(([k]) => k !== "corrupt"));
      const nonEmpty = Object.values(buckets).reduce((s, v) => s + toInt(v), 0);
      const namedV2 = Object.entries(byKeyId)
        .filter(([k]) => k !== "primary" && k !== "unkeyed")
        .reduce((s, [, v]) => s + toInt(v), 0);
      const primaryRows = toInt(byKeyId.primary);
      const versionUnknown = nonEmpty > 0 && (primaryRows > 0 || unkeyed > 0);
      return {
        name: meta.name,
        get label() {
          return meta.label;
        },
        table: meta.table,
        column: meta.column,
        prefix: meta.prefix,
        totalRows: nonEmpty,
        nonEmptyRows: nonEmpty,
        v1LegacyCount: unkeyed,
        v2Count: namedV2,
        unkeyedCount: unkeyed,
        primaryCount: primaryRows,
        corruptCount: corrupt,
        byKeyId,
        versionUnknown,
        v2CoveragePct: versionUnknown ? null : clampCoveragePct(namedV2, nonEmpty),
      };
    });

    for (const extra of rawTargets) {
      if (extra?.name && !TARGET_META_MAP.has(extra.name)) {
        targets.push(normalizeTargetRecord(extra, null));
      }
    }
  }

  const aggregatedTargetByKeyId = {};
  let hasTargetV2ByKeyId = false;
  const aggregatedTargetV2ByKeyId = {};
  for (const target of targets) {
    for (const [kid, count] of Object.entries(target.byKeyId || {})) {
      if (kid !== "corrupt" && toInt(count) > 0) {
        aggregatedTargetByKeyId[kid] = (aggregatedTargetByKeyId[kid] || 0) + toInt(count);
      }
    }
    if (target.v2ByKeyId && typeof target.v2ByKeyId === "object") {
      hasTargetV2ByKeyId = true;
      for (const [kid, count] of Object.entries(target.v2ByKeyId)) {
        if (kid !== "corrupt" && toInt(count) > 0) {
          aggregatedTargetV2ByKeyId[kid] = (aggregatedTargetV2ByKeyId[kid] || 0) + toInt(count);
        }
      }
    }
  }
  const byKeyId =
    invRaw.by_key_id && typeof invRaw.by_key_id === "object" && Object.keys(invRaw.by_key_id).length > 0
      ? Object.fromEntries(Object.entries(invRaw.by_key_id).map(([kid, count]) => [kid, toInt(count)]))
      : aggregatedTargetByKeyId;
  const v2ByKeyId =
    invRaw.v2_by_key_id && typeof invRaw.v2_by_key_id === "object"
      ? Object.fromEntries(Object.entries(invRaw.v2_by_key_id).map(([kid, count]) => [kid, toInt(count)]))
      : hasTargetV2ByKeyId
        ? aggregatedTargetV2ByKeyId
        : null;
  const keyedRowSum = Object.entries(byKeyId).reduce(
    (sum, [kid, count]) => (kid === "corrupt" ? sum : sum + toInt(count)),
    0,
  );
  const targetNonEmptySum = targets.reduce((sum, t) => sum + t.nonEmptyRows, 0);
  const totalNonEmpty =
    invRaw.total_non_empty != null ? toInt(invRaw.total_non_empty) : Math.max(keyedRowSum + corruptCount, targetNonEmptySum);
  const explicitV2 =
    invRaw.v2_count != null
      ? toInt(invRaw.v2_count)
      : Math.max(0, totalNonEmpty - Math.max(legacyEnvelopeCount, unkeyedCount) - corruptCount);
  const totalRows = invRaw.total_rows != null ? toInt(invRaw.total_rows) : totalNonEmpty;

  const nonZeroKeyEntries = Object.entries(byKeyId).filter(([kid, count]) => kid !== "corrupt" && toInt(count) > 0);
  const boundKeyId = String(invRaw.bound_key_id || "");
  const explicitPrimaryRetired =
    raw?.primary_retired != null
      ? Boolean(raw.primary_retired)
      : invRaw?.primary_retired != null
        ? Boolean(invRaw.primary_retired)
        : null;
  const inferredNamedKey =
    boundKeyId && boundKeyId !== "primary"
      ? boundKeyId
      : nonZeroKeyEntries.length === 1 && nonZeroKeyEntries[0][0] !== "primary" && nonZeroKeyEntries[0][0] !== "unkeyed"
        ? nonZeroKeyEntries[0][0]
        : "";
  const activeKeyId =
    raw?.active_key_id != null && String(raw.active_key_id) !== ""
      ? String(raw.active_key_id)
      : explicitPrimaryRetired === true && inferredNamedKey
        ? inferredNamedKey
        : primaryCount === 0 && inferredNamedKey && raw?.active_key_id == null
          ? inferredNamedKey
          : "primary";

  const cleanCiphertexts =
    legacyEnvelopeCount === 0 && unkeyedCount === 0 && primaryCount === 0 && corruptCount === 0;
  const allOnNamedActiveKey =
    Boolean(activeKeyId && activeKeyId !== "primary") &&
    cleanCiphertexts &&
    nonZeroKeyEntries.length > 0 &&
    nonZeroKeyEntries.every(([kid]) => kid === activeKeyId);

  const v2WriteEnabled =
    raw?.v2_write_enabled != null
      ? Boolean(raw.v2_write_enabled)
      : Boolean(explicitPrimaryRetired === true || raw?.cutover_stage === "stage4_primary_retired" || allOnNamedActiveKey);
  const rejectUnkeyedTokens =
    raw?.reject_unkeyed_tokens != null
      ? Boolean(raw.reject_unkeyed_tokens)
      : Boolean(explicitPrimaryRetired === true || raw?.cutover_stage === "stage4_primary_retired" || allOnNamedActiveKey);
  const readyToRetirePrimary =
    invRaw.ready_to_retire_primary != null
      ? Boolean(invRaw.ready_to_retire_primary)
      : Boolean(explicitPrimaryRetired === true || (cleanCiphertexts && (allOnNamedActiveKey || invRaw.primary_count != null)));
  const loadedKeyIds = Array.isArray(raw?.loaded_key_ids) ? raw.loaded_key_ids : [];
  const job = raw?.job || raw?.latest_job || null;
  const jobBusy = Boolean(job && ["running", "queued"].includes(String(job.status || "").toLowerCase()));

  const { tableCount, columnCount } = summarizeInventoryTargetCounts(targets);
  const inventory = {
    tableCount,
    columnCount,
    totalRows,
    totalNonEmpty,
    v2Count: explicitV2,
    v2CoveragePct: clampCoveragePct(explicitV2, totalNonEmpty),
    primaryCount,
    unkeyedCount,
    legacyEnvelopeCount,
    corruptCount,
    boundKeyId,
    readyToRetirePrimary,
    byKeyId,
    v2ByKeyId,
    targets,
    pendingTargetCount: targets.filter((t) => t.versionUnknown || t.v1LegacyCount > 0 || t.unkeyedCount > 0 || t.corruptCount > 0).length,
    coveredTargetCount: targets.filter((t) => !t.versionUnknown && t.v1LegacyCount === 0 && t.unkeyedCount === 0 && t.corruptCount === 0).length,
    activeTargetCount: targets.filter((t) => t.nonEmptyRows > 0 || t.versionUnknown || t.v1LegacyCount > 0 || t.unkeyedCount > 0 || t.corruptCount > 0).length,
    coveredActiveTargetCount: targets.filter((t) => t.nonEmptyRows > 0 && !t.versionUnknown && t.v1LegacyCount === 0 && t.unkeyedCount === 0 && t.corruptCount === 0).length,
    emptyTargetCount: targets.filter((t) => t.nonEmptyRows === 0 && !t.versionUnknown && t.v1LegacyCount === 0 && t.unkeyedCount === 0 && t.corruptCount === 0).length,
  };

  const stageKey = CUTOVER_STAGE_META[raw?.cutover_stage]
    ? raw.cutover_stage
    : inferCutoverStage({
        v2WriteEnabled,
        rejectUnkeyedTokens,
        activeKeyId,
        inv: inventory,
        explicitPrimaryRetired,
        allOnNamedActiveKey,
      });
  const baseStageMeta = CUTOVER_STAGE_META[stageKey];
  const stageMeta =
    stageKey === "stage2_v2_covered"
      ? {
          index: baseStageMeta.index,
          tone: baseStageMeta.tone,
          get badge() {
            return baseStageMeta.badge;
          },
          get summary() {
            return buildStage2Summary(tableCount, columnCount);
          },
        }
      : baseStageMeta;
  const primaryRetired =
    stageKey === "stage4_primary_retired" || Boolean(explicitPrimaryRetired === true && cleanCiphertexts);
  inventory.primaryRetired = primaryRetired;

  const gates = {
    canStartReencrypt:
      raw?.gates?.can_start_reencrypt != null
        ? Boolean(raw.gates.can_start_reencrypt)
        : v2WriteEnabled && !jobBusy,
    canRejectUnkeyedTokens:
      raw?.gates?.can_reject_unkeyed_tokens != null
        ? Boolean(raw.gates.can_reject_unkeyed_tokens)
        : v2WriteEnabled && legacyEnvelopeCount === 0 && unkeyedCount === 0 && corruptCount === 0,
    canRetirePrimary:
      raw?.gates?.can_retire_primary != null
        ? Boolean(raw.gates.can_retire_primary)
        : v2WriteEnabled && rejectUnkeyedTokens && inventory.readyToRetirePrimary && activeKeyId !== "" && activeKeyId !== "primary",
  };

  const configuredV2 = raw?.configured_v2_write_enabled ?? raw?.env_v2_write_enabled;
  const configuredReject = raw?.configured_reject_unkeyed_tokens ?? raw?.env_reject_unkeyed_tokens;

  return {
    activeKeyId,
    loadedKeyIds,
    v2WriteEnabled,
    rejectUnkeyedTokens,
    primaryRetired,
    envV2WriteEnabled: configuredV2 != null ? Boolean(configuredV2) : v2WriteEnabled,
    envRejectUnkeyedTokens: Boolean(configuredReject),
    cutoverStage: stageKey,
    stageMeta,
    gates,
    job,
    jobBusy,
    inventory,
  };
}

export function resolveKeyRotationJobCounts(job) {
  if (!job || typeof job !== "object") {
    return { total: 0, rotated: 0, processed: 0, alreadyCurrent: 0 };
  }
  const total = toInt(job.total_rows ?? job.total_records);
  const rotated = toInt(job.rotated_rows ?? job.rotated_records);
  const explicitProcessed = job.processed_rows ?? job.processed_records;
  const status = String(job.status || "").trim().toLowerCase();
  const processed =
    explicitProcessed != null
      ? toInt(explicitProcessed)
      : status === "completed" && total > 0
        ? total
        : rotated;
  const alreadyCurrent =
    job.already_current_records != null
      ? toInt(job.already_current_records)
      : Math.max(0, processed - rotated);
  return { total, rotated, processed, alreadyCurrent };
}

export function resolveCutoverAlert(model, { canManageKeys = true, stale = false } = {}) {
  if (!model) return null;
  const { inventory, job, jobBusy } = model;
  if (inventory.corruptCount > 0) {
    return {
      tone: "lg-badge--err",
      label: tt("密文完整性告警", "Ciphertext Integrity Alert"),
      message: tt(
        `检测到 ${inventory.corruptCount} 条无法解析信封头的异常密文，系统已自动阻断令牌收紧与主密钥退役，请先按切换手册核查对应表记录。`,
        `Detected ${inventory.corruptCount} corrupt ciphertext row(s). Token tightening and primary key retirement are blocked until resolved.`,
      ),
    };
  }
  if (jobBusy) {
    const { total, rotated, processed, alreadyCurrent } = resolveKeyRotationJobCounts(job);
    const detailNote =
      alreadyCurrent > 0
        ? tt(
            `（重加密 ${rotated}，原已最新 ${alreadyCurrent}）`,
            ` (${rotated} re-encrypted, ${alreadyCurrent} already current)`,
          )
        : "";
    return {
      tone: "lg-badge--info",
      label: tt("在线换钥进行中", "Online Re-encryption Running"),
      message: tt(
        `正在后台逐批重加密至密钥 ${job?.target_key_id || model.activeKeyId}：已扫描处理 ${processed} / ${total} 条记录${detailNote}，业务读写零中断。`,
        `Re-encrypting to key ${job?.target_key_id || model.activeKeyId}: scanned ${processed} / ${total} rows${detailNote} with zero downtime.`,
      ),
    };
  }
  if (job?.last_error || job?.last_error_message) {
    return {
      tone: "lg-badge--warn",
      label: tt("上次换钥中断", "Re-encryption Interrupted"),
      message: tt(
        `最近换钥任务停留在状态 ${job.status || "failed"}：${job.last_error || job.last_error_message}（支持断点续跑）。`,
        `Last rotation job stopped at ${job.status || "failed"}: ${job.last_error || job.last_error_message} (resumable).`,
      ),
    };
  }
  if (stale) {
    return {
      tone: "lg-badge--warn",
      label: tt("离线快照", "Cached Snapshot"),
      message: tt(
        "最新盘点刷新失败，当前展示上一次成功盘点的快照，危险切换按钮已临时锁定。",
        "Latest inventory refresh failed. Showing last cached snapshot with cutover actions temporarily locked.",
      ),
    };
  }
  if (!canManageKeys) {
    return {
      tone: "lg-badge--info",
      label: tt("只读观察视角", "Read-Only View"),
      message: tt(
        "当前管理员账号未授予全局 manage_keys 权限，仅可查看状态或需由超级管理员执行密钥切换动作。",
        "Your account lacks global manage_keys permission. Cutover actions require a super administrator.",
      ),
    };
  }
  return null;
}
