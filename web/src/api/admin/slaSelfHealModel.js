import { isEnglish, tt } from "../../i18n/index.js";
import { firstDefined, integerAtLeast, listFrom } from "../helpers.js";
import { cleanTimestamp, createLocalizedMap, isPlainObject, unwrapApiData } from "../../utils/coerce.js";
import { F, normalizeRecord } from "./schema.js";

export const SELF_HEAL_STATES = Object.freeze(["healthy", "quarantined", "probing", "manual_required"]);

const STATE_META_DEFS = {
  healthy: ["健康在线", "Healthy", "健康", "Healthy", "lg-badge--ok", false],
  quarantined: ["风控隔离冷却", "Quarantined", "隔离中", "Quarantined", "lg-badge--warn", true],
  probing: ["受控探测恢复中", "Probing", "探测中", "Probing", "lg-badge--info", false],
  manual_required: ["待人工介入", "Manual Required", "需人工", "Manual", "lg-badge--err", true],
};

export const SELF_HEAL_STATE_META = Object.freeze(
  Object.fromEntries(
    Object.entries(STATE_META_DEFS).map(([key, [labelZh, labelEn, shortZh, shortEn, badgeTone, actionable]]) => [
      key,
      Object.freeze({
        key,
        get label() { return tt(labelZh, labelEn); },
        get shortLabel() { return tt(shortZh, shortEn); },
        badgeTone,
        actionable,
      }),
    ]),
  ),
);

const SELF_HEAL_REASON_PAIRS = Object.freeze({
  auth_required: ["认证会话失效或需二次验证", "Session expired or 2FA required"],
  auth_invalid: ["认证凭据已失效需重新验证", "Credentials expired; re-authentication required"],
  invalid_credentials: ["账号密码或会话令牌未通过核验", "Password or session token rejected"],
  two_factor_required: ["需要完成二次安全验证", "Two-factor verification required"],
  apple_account_locked: ["Apple 账号已封禁或永久锁定（不可自愈）", "Apple account permanently locked or banned (unrecoverable)"],
  account_locked: ["账号触发 Apple 安全保护限制", "Account locked by Apple security protection"],
  onboarding_incomplete: ["托管设备首次绑定尚未完成", "Managed device onboarding incomplete"],
  aps_not_registered: ["Apple 推送通道尚未注册就绪", "Apple push channel not registered"],
  session_expired: ["长效能力会话已过期需续签", "Long-lived session expired; renewal required"],
  network_error: ["上游网络链路波动或连接中断", "Upstream network instability or disconnect"],
  upstream_timeout: ["上游服务响应超时", "Upstream response timed out"],
  cooldown_active: ["处于风控退避冷却保护期", "In risk-control backoff cooldown"],
  risk_control: ["触发上游账号风控限制", "Upstream risk-control restriction triggered"],
  rate_limited: ["触发上游请求限流保护", "Upstream rate limit triggered"],
  automatic_probe: ["冷却窗口到期自动启动探测", "Automated probe started after cooldown"],
  manual_probe: ["管理员手动触发受控探测", "Controlled probe triggered by operator"],
  probe_succeeded: ["受控健康探测通过并恢复在线", "Health probe passed; account recovered"],
  probe_failed: ["受控健康探测未通过", "Controlled health probe failed"],
  probe_timeout: ["受控健康探测执行超时", "Controlled health probe timed out"],
  account_disabled: ["主号已停用无法继续自动恢复", "Account disabled; auto-recovery paused"],
});

export const SELF_HEAL_REASON_LABELS_EN = Object.freeze(
  Object.fromEntries(Object.entries(SELF_HEAL_REASON_PAIRS).map(([k, [, en]]) => [k, en])),
);
export const SELF_HEAL_REASON_LABELS = createLocalizedMap(SELF_HEAL_REASON_PAIRS);

const ZH_REASON_REVERSE_MAP = Object.freeze(
  Object.fromEntries(Object.entries(SELF_HEAL_REASON_PAIRS).map(([k, [zh]]) => [zh, k])),
);

export const unwrapSlaEnvelope = unwrapApiData;

function parseOptionalNumber(value) {
  if (value === undefined || value === null || value === "") return null;
  const num = Number(value);
  return Number.isFinite(num) ? num : null;
}

function clampPercentOrNull(value) {
  const num = parseOptionalNumber(value);
  return num === null ? null : Math.round(Math.min(100, Math.max(0, num)) * 100) / 100;
}

function nonNegMsOrNull(value) {
  const num = parseOptionalNumber(value);
  return num === null ? null : Math.max(0, Math.round(num));
}

function formatCommaInteger(ms) {
  return String(Math.trunc(ms)).replace(/\B(?=(\d{3})+(?!\d))/g, ",");
}

function formatScaledUnit(value, unit) {
  const fixed = value.toFixed(1);
  return `${fixed.endsWith(".0") ? fixed.slice(0, -2) : fixed}${unit}`;
}

export function formatSlaPercent(value, fallback = "--") {
  const pct = clampPercentOrNull(value);
  return pct === null ? fallback : `${pct.toFixed(2)}%`;
}

export function formatDeliveryLatencyMs(value, fallback = "--", options = {}) {
  const ms = nonNegMsOrNull(value);
  if (ms === null) return fallback;
  if (ms < 10000) return `${ms} ms`;
  const human = ms < 60000 ? formatScaledUnit(ms / 1000, "s") : ms < 3600000 ? formatScaledUnit(ms / 60000, "m") : formatScaledUnit(ms / 3600000, "h");
  return options?.compact ? human : `${human} (${formatCommaInteger(ms)} ms)`;
}

export function formatSelfHealReasonCode(code) {
  const raw = String(code ?? "").trim();
  if (!raw) return "";
  const key = ZH_REASON_REVERSE_MAP[raw] || raw.toLowerCase();
  const pair = SELF_HEAL_REASON_PAIRS[key];
  if (isEnglish.value) {
    if (pair) return pair[1];
    return /[\u4e00-\u9fff]/.test(raw) ? "Upstream check notice" : raw.replaceAll("_", " ");
  }
  return pair ? pair[0] : raw;
}

export const humanizeSlaReasonCode = formatSelfHealReasonCode;

const STATE_ALIASES = Object.freeze({
  ok: "healthy", ready: "healthy", normal: "healthy", recovered: "healthy",
  cooldown: "quarantined", isolated: "quarantined", quarantine: "quarantined", backoff: "quarantined",
  probe: "probing", recovering: "probing", half_open: "probing",
  action_required: "manual_required", manual: "manual_required", failed: "manual_required", exhausted: "manual_required",
});

export function normalizeSelfHealState(value, fallback = "") {
  const raw = String(value ?? "").trim().toLowerCase();
  if (!raw) return fallback;
  if (SELF_HEAL_STATES.includes(raw)) return raw;
  return STATE_ALIASES[raw] || fallback;
}

export function getSelfHealStateMeta(state) {
  const key = normalizeSelfHealState(state, "");
  return SELF_HEAL_STATE_META[key] || {
    key: key || "unknown",
    label: state ? String(state) : tt("未知状态", "Unknown"),
    shortLabel: state ? String(state) : "-",
    badgeTone: "lg-badge--info",
    actionable: false,
  };
}

export function isSelfHealProbeActionableState(state) {
  const normalized = normalizeSelfHealState(state, "");
  return normalized === "quarantined" || normalized === "manual_required";
}

export function isSelfHealAccountLocked(row) {
  if (!row || typeof row !== "object") return false;
  if (row.account_locked === true || row.accountLocked === true) return true;
  const riskState = String(row.risk_state ?? row.riskState ?? "").trim().toLowerCase();
  if (riskState === "frozen_locked") return true;
  const healthBucket = String(row.health_bucket ?? row.healthBucket ?? "").trim().toLowerCase();
  if (healthBucket === "locked") return true;
  const lastErr = String(row.last_error_code ?? row.lastErrorCode ?? "").trim().toUpperCase();
  if (lastErr === "APPLE_ACCOUNT_LOCKED") return true;
  const reasonCode = String(row.reason_code ?? row.reasonCode ?? "").trim().toUpperCase();
  return reasonCode === "APPLE_ACCOUNT_LOCKED";
}

export function resolveTransitionEffectiveState(row) {
  if (!row || typeof row !== "object") return "";
  return normalizeSelfHealState(row.current_state || row.state || row.to_state || row.status, "");
}

export function isAttentionSelfHealItem(item) {
  if (!isPlainObject(item)) return false;
  if (integerAtLeast(firstDefined(item, "account_id", "accountId", "AccountID"), 0, 0) <= 0) return false;
  return normalizeSelfHealState(firstDefined(item, "current_state", "state", "status"), "healthy") !== "healthy";
}

function formatFallbackAccountLabel(accountId) {
  return accountId > 0 ? tt(`主号 #${accountId}`, `Account #${accountId}`) : "-";
}

function formatEffectiveReason(reasonCode, explicitReason) {
  const fb = explicitReason && explicitReason !== "-" ? formatSelfHealReasonCode(explicitReason) : "";
  return (reasonCode ? formatSelfHealReasonCode(reasonCode) : "") || fb || "-";
}

export function normalizeAccountSelfHealItem(raw = {}, index = 0) {
  const rec = normalizeRecord(raw, {
    account_id: F.int(0),
    account_email: F.trim("", "account_email", "email", "apple_id", "username"),
    state: F.fn((v) => normalizeSelfHealState(v, "healthy"), "state", "current_state", "status"),
    consecutive_errors: F.int(0, "consecutive_errors", "consecutive_failures"),
    probe_attempts: F.int(0, "probe_attempts", "attempt_count"),
    next_probe_at: F.ts("next_probe_at", "cooldown_until"),
    last_probe_at: F.ts(),
    last_transition_at: F.ts(),
    updated_at: F.ts(),
    explicitReasonCode: F.trim("", "reason_code"),
    last_error_code: F.trim("", "last_error_code", "error_code", "reason_code"),
    explicitReason: F.trim("", "reason", "trigger_reason", "detail", "message"),
    risk_state: F.lower("", "risk_state", "riskState"),
    health_bucket: F.lower("", "health_bucket", "healthBucket"),
    explicitAccountLocked: (src) => {
      const explicit = firstDefined(src, "account_locked", "accountLocked", "AccountLocked");
      return typeof explicit === "boolean" ? explicit : null;
    },
  });
  const reasonCode = rec.explicitReasonCode || rec.last_error_code;
  const accountLocked =
    rec.explicitAccountLocked !== null
      ? rec.explicitAccountLocked
      : rec.risk_state === "frozen_locked" ||
        rec.health_bucket === "locked" ||
        rec.last_error_code.toUpperCase() === "APPLE_ACCOUNT_LOCKED" ||
        reasonCode.toUpperCase() === "APPLE_ACCOUNT_LOCKED";
  return {
    uid: rec.account_id > 0 ? `acc-${rec.account_id}` : `acc-idx-${index}`,
    account_id: rec.account_id,
    account_email: rec.account_email,
    email: rec.account_email,
    get account_label() { return rec.account_email || formatFallbackAccountLabel(rec.account_id); },
    state: rec.state,
    current_state: rec.state,
    risk_state: rec.risk_state,
    health_bucket: rec.health_bucket,
    account_locked: accountLocked,
    reason_code: reasonCode,
    last_error_code: rec.last_error_code,
    get reason() { return formatEffectiveReason(reasonCode, rec.explicitReason); },
    consecutive_errors: rec.consecutive_errors,
    consecutive_failures: rec.consecutive_errors,
    probe_attempts: rec.probe_attempts,
    attempt_count: rec.probe_attempts,
    next_probe_at: rec.next_probe_at,
    cooldown_until: rec.next_probe_at,
    last_probe_at: rec.last_probe_at,
    last_transition_at: rec.last_transition_at,
    updated_at: rec.updated_at,
  };
}

export function normalizeSelfHealTransition(raw = {}, index = 0, accountSnapshot = null) {
  const src = isPlainObject(raw) ? raw : {};
  const rec = normalizeRecord(src, {
    id: F.raw(null, "id", "transition_id"),
    account_id: F.int(0),
    rawEmail: F.trim("", "account_email", "email", "apple_id", "username"),
    from_state: F.fn((v) => normalizeSelfHealState(v, ""), "from_state", "prev_state", "previous_state", "old_state"),
    to_state: F.fn((v) => normalizeSelfHealState(v, "healthy"), "to_state", "next_state", "new_state", "state", "status"),
    explicitCurrent: F.fn((v) => normalizeSelfHealState(v, ""), "current_state", "account_state"),
    occurred_at: F.ts("occurred_at", "transitioned_at", "created_at", "updated_at", "timestamp"),
    rowNextProbe: F.ts("next_probe_at", "cooldown_until"),
    reason_code: F.trim(""),
    last_error_code: F.trim("", "last_error_code", "error_code"),
    explicitReason: F.trim("", "reason", "trigger_reason", "detail", "message", "error_code"),
    risk_state: F.lower("", "risk_state", "riskState"),
    health_bucket: F.lower("", "health_bucket", "healthBucket"),
    explicitAccountLocked: (rawSrc) => {
      const explicit = firstDefined(rawSrc, "account_locked", "accountLocked", "AccountLocked");
      return typeof explicit === "boolean" ? explicit : null;
    },
    rawRowAttempts: F.int(0, "probe_attempts", "attempt_count", "attempts", "self_heal_attempts", "retry_count"),
  });
  const rawEmail = rec.rawEmail || String(accountSnapshot?.account_email ?? "").trim();
  const explicitCurrent = (accountSnapshot ? normalizeSelfHealState(accountSnapshot.state, "") : "") || rec.explicitCurrent;
  const nextProbeAt = accountSnapshot ? accountSnapshot.next_probe_at : rec.rowNextProbe;
  const probeAttempts = accountSnapshot ? integerAtLeast(accountSnapshot.probe_attempts, 0, rec.rawRowAttempts) : rec.rawRowAttempts;
  const lastErrorCode = accountSnapshot?.last_error_code || rec.last_error_code || "";
  const riskState = accountSnapshot?.risk_state || rec.risk_state || "";
  const healthBucket = accountSnapshot?.health_bucket || rec.health_bucket || "";
  const accountLocked =
    rec.explicitAccountLocked !== null
      ? rec.explicitAccountLocked
      : Boolean(accountSnapshot?.account_locked) ||
        riskState === "frozen_locked" ||
        healthBucket === "locked" ||
        lastErrorCode.toUpperCase() === "APPLE_ACCOUNT_LOCKED" ||
        rec.reason_code.toUpperCase() === "APPLE_ACCOUNT_LOCKED";

  return {
    id: rec.id,
    uid: rec.id !== null && rec.id !== "" ? `tr-${rec.id}` : `tr-${rec.account_id}-${rec.occurred_at || index}-${index}`,
    account_id: rec.account_id,
    get account_email() { return rawEmail || formatFallbackAccountLabel(rec.account_id); },
    from_state: rec.from_state,
    to_state: rec.to_state,
    current_state: explicitCurrent,
    state: explicitCurrent || rec.to_state,
    risk_state: riskState,
    health_bucket: healthBucket,
    account_locked: accountLocked,
    reason_code: rec.reason_code,
    get reason() { return formatEffectiveReason(rec.reason_code, rec.explicitReason); },
    probe_attempts: probeAttempts,
    attempt_count: probeAttempts,
    next_probe_at: nextProbeAt,
    cooldown_until: nextProbeAt,
    last_error_code: lastErrorCode,
    occurred_at: rec.occurred_at,
  };
}

function normalizeSlaWindow(windowRaw = {}, fallbacks = {}) {
  const rec = normalizeRecord(windowRaw, {
    availability_pct: F.fn((v) => clampPercentOrNull(v ?? fallbacks.availability), "availability_pct", "availability"),
    p95_delivery_ms: F.fn((v) => nonNegMsOrNull(v ?? fallbacks.p95), "p95_delivery_ms", "e2e_p95_ms", "p95_ms"),
    p95_archive_lag_ms: F.fn((v) => nonNegMsOrNull(v ?? fallbacks.archiveLagP95), "p95_archive_lag_ms", "archive_lag_p95_ms"),
    backfill_excluded_samples: F.fn((v) => integerAtLeast(v ?? fallbacks.backfillExcluded ?? 0, 0, 0)),
    self_heal_success_rate_pct: F.fn((v) => clampPercentOrNull(v ?? fallbacks.healRate), "self_heal_success_rate_pct", "self_heal_success_pct"),
    delivery_samples: F.fn(
      (v) => integerAtLeast(v ?? fallbacks.sampleCount, 0, 0),
      "sample_count", "sample_count_24h", "total_24h", "sample_count_7d", "total_7d",
      "delivery_samples", "total_checks", "total_deliveries", "evaluated_samples", "total_samples",
    ),
    completed_probes: F.int(0),
    evaluated_accounts: F.int(0),
    evaluation_basis: F.trim(""),
    sample_basis_zh: F.trim(""),
    sample_basis_en: F.trim(""),
  });
  const hasSamples = rec.delivery_samples > 0;
  return {
    ...rec,
    availability_text: formatSlaPercent(rec.availability_pct),
    get display_availability_text() {
      return !hasSamples || rec.availability_pct === null ? tt("暂无样本", "No samples") : formatSlaPercent(rec.availability_pct);
    },
    p95_delivery_text: formatDeliveryLatencyMs(rec.p95_delivery_ms, "--", { compact: true }),
    p95_delivery_full_text: formatDeliveryLatencyMs(rec.p95_delivery_ms),
    p95_archive_lag_text: formatDeliveryLatencyMs(rec.p95_archive_lag_ms),
    self_heal_success_rate_text: formatSlaPercent(rec.self_heal_success_rate_pct),
    sample_count: rec.delivery_samples,
    has_samples: hasSamples,
    get sample_badge_text() {
      return hasSamples ? tt(`样本 ${rec.delivery_samples}`, `${rec.delivery_samples} samples`) : tt("暂无样本", "No samples");
    },
  };
}

function hasExplicitStateCounts(countsObj) {
  return isPlainObject(countsObj) && firstDefined(countsObj, "healthy", "Healthy", "quarantined", "Quarantined", "probing", "Probing", "manual_required", "manualRequired", "ManualRequired") !== undefined;
}

export function normalizeSystemSlaSummary(raw = {}) {
  const root = unwrapSlaEnvelope(raw);
  const isEmptyInput = raw === null || raw === undefined || (isPlainObject(raw) && Object.keys(root).length === 0);
  const windowsObj = isPlainObject(root.windows) ? root.windows : {};
  const win24Raw = windowsObj["24h"] || windowsObj.h24 || root.window_24h || root.window24h || root.sla_24h || root.last_24h || {};
  const win7dRaw = windowsObj["7d"] || windowsObj.d7 || root.window_7d || root.window7d || root.sla_7d || root.last_7d || {};

  const topAvailability = clampPercentOrNull(firstDefined(root, "availability_pct", "availabilityPct"));
  const topP95 = nonNegMsOrNull(firstDefined(root, "p95_delivery_ms", "p95DeliveryMs", "e2e_p95_ms"));
  const topHealRate = clampPercentOrNull(firstDefined(root, "self_heal_success_rate_pct", "selfHealSuccessRatePct", "self_heal_success_pct"));
  const topSamples = firstDefined(root, "sample_count", "sampleCount", "total_delivery_samples", "delivery_samples", "deliverySamples");

  const win24 = normalizeSlaWindow(win24Raw, {
    availability: clampPercentOrNull(firstDefined(root, "availability_24h_pct", "availability_pct_24h", "availability24hPct") ?? firstDefined(win24Raw, "availability_pct", "availabilityPct") ?? topAvailability),
    p95: nonNegMsOrNull(firstDefined(root, "p95_delivery_24h_ms", "p95_delivery_ms_24h") ?? firstDefined(win24Raw, "p95_delivery_ms", "p95DeliveryMs") ?? topP95),
    healRate: clampPercentOrNull(firstDefined(root, "self_heal_success_rate_24h_pct", "self_heal_success_rate_pct_24h") ?? firstDefined(win24Raw, "self_heal_success_rate_pct", "selfHealSuccessRatePct") ?? topHealRate),
    archiveLagP95: nonNegMsOrNull(firstDefined(root, "p95_archive_lag_24h_ms", "p95_archive_lag_ms_24h")),
    backfillExcluded: integerAtLeast(firstDefined(root, "backfill_excluded_24h_samples"), 0, 0),
    sampleCount: firstDefined(root, "sample_count_24h", "sampleCount24h", "total_24h", "total24h", "delivery_samples_24h") ?? topSamples,
  });
  const win7d = normalizeSlaWindow(win7dRaw, {
    availability: clampPercentOrNull(firstDefined(root, "availability_7d_pct", "availability_pct_7d", "availability7dPct") ?? firstDefined(win7dRaw, "availability_pct", "availabilityPct") ?? topAvailability),
    p95: nonNegMsOrNull(firstDefined(root, "p95_delivery_7d_ms", "p95_delivery_ms_7d") ?? firstDefined(win7dRaw, "p95_delivery_ms", "p95DeliveryMs") ?? topP95),
    healRate: clampPercentOrNull(firstDefined(root, "self_heal_success_rate_7d_pct", "self_heal_success_rate_pct_7d") ?? firstDefined(win7dRaw, "self_heal_success_rate_pct", "selfHealSuccessRatePct") ?? topHealRate),
    archiveLagP95: nonNegMsOrNull(firstDefined(root, "p95_archive_lag_7d_ms", "p95_archive_lag_ms_7d")),
    backfillExcluded: integerAtLeast(firstDefined(root, "backfill_excluded_7d_samples"), 0, 0),
    sampleCount: firstDefined(root, "sample_count_7d", "sampleCount7d", "total_7d", "total7d", "delivery_samples_7d") ?? topSamples,
  });

  const items = (Array.isArray(root.items) ? root.items : []).map((entry, idx) => normalizeAccountSelfHealItem(entry, idx));
  const accountSnapshotMap = new Map(items.filter((s) => s.account_id > 0).map((s) => [s.account_id, s]));

  const countsRaw = [root.state_counts, root.status_counts, root.account_counts, root.counts, root.accounts_by_state, root.states].find(isPlainObject) || root;
  const counts = normalizeRecord(countsRaw, { healthy: F.int(0), quarantined: F.int(0), probing: F.int(0), manual_required: F.int(0) });
  if (!hasExplicitStateCounts(countsRaw) && items.length > 0) {
    for (const snap of items) counts[counts[snap.state] !== undefined ? snap.state : "healthy"] += 1;
  }
  const sumStates = counts.healthy + counts.quarantined + counts.probing + counts.manual_required;
  const totalAccounts = integerAtLeast(
    firstDefined(countsRaw, "total", "total_accounts", "totalAccounts") ?? firstDefined(root, "total_accounts", "totalAccounts"),
    0,
    sumStates > 0 ? sumStates : items.length,
  );

  const recentTransitions = listFrom(root, "recent_transitions", "recentTransitions", "transitions", "events").map((item, idx) => {
    const rowAccId = integerAtLeast(firstDefined(item, "account_id", "accountId", "AccountID"), 0, 0);
    return normalizeSelfHealTransition(item, idx, accountSnapshotMap.get(rowAccId) || null);
  });

  const primaryP95 = topP95 ?? win24.p95_delivery_ms ?? win7d.p95_delivery_ms;
  const topArchiveLagP95 = nonNegMsOrNull(firstDefined(root, "p95_archive_lag_ms", "p95ArchiveLagMs", "archive_lag_p95_ms"));
  const primaryArchiveLagP95 = topArchiveLagP95 ?? win24.p95_archive_lag_ms ?? win7d.p95_archive_lag_ms;
  let activeBackfillSamples = integerAtLeast(firstDefined(root, "backfill_excluded_samples", "backfillExcludedSamples"), 0, 0);
  let activeBackfillLagMs = primaryArchiveLagP95;
  if (activeBackfillSamples === 0) {
    if (win24.backfill_excluded_samples > 0) {
      activeBackfillSamples = win24.backfill_excluded_samples;
      activeBackfillLagMs = win24.p95_archive_lag_ms ?? topArchiveLagP95;
    } else if (win7d.backfill_excluded_samples > 0) {
      activeBackfillSamples = win7d.backfill_excluded_samples;
      activeBackfillLagMs = win7d.p95_archive_lag_ms ?? topArchiveLagP95;
    }
  }

  return {
    has_data: !isEmptyInput,
    generated_at: cleanTimestamp(firstDefined(root, "generated_at", "generatedAt", "checked_at", "checkedAt")) || "",
    availability_pct: topAvailability ?? win24.availability_pct ?? win7d.availability_pct,
    availability_24h_pct: win24.availability_pct,
    availability_7d_pct: win7d.availability_pct,
    sample_count_24h: win24.sample_count,
    sample_count_7d: win7d.sample_count,
    p95_delivery_ms: primaryP95,
    p95_delivery_raw_ms_text: primaryP95 !== null ? `${formatCommaInteger(primaryP95)} ms` : "",
    p95_delivery_24h_ms: win24.p95_delivery_ms,
    p95_delivery_7d_ms: win7d.p95_delivery_ms,
    p95_archive_lag_ms: primaryArchiveLagP95,
    p95_archive_lag_24h_ms: win24.p95_archive_lag_ms,
    p95_archive_lag_7d_ms: win7d.p95_archive_lag_ms,
    backfill_excluded_samples: activeBackfillSamples,
    get backfill_excluded_note() {
      if (activeBackfillSamples <= 0) return "";
      return activeBackfillLagMs !== null
        ? tt(
            `已剔除 ${activeBackfillSamples} 封离线回补样本（含回补归档滞后 P95: ${formatDeliveryLatencyMs(activeBackfillLagMs)}）`,
            `Excluded ${activeBackfillSamples} offline backfill sample(s) (archive lag P95: ${formatDeliveryLatencyMs(activeBackfillLagMs)})`,
          )
        : tt(`已剔除 ${activeBackfillSamples} 封离线回补样本`, `Excluded ${activeBackfillSamples} offline backfill sample(s)`);
    },
    self_heal_success_rate_pct: topHealRate ?? win24.self_heal_success_rate_pct ?? win7d.self_heal_success_rate_pct,
    windows: { "24h": win24, "7d": win7d },
    ...counts,
    total_accounts: totalAccounts,
    state_counts: { ...counts, total: totalAccounts },
    items,
    recent_transitions: recentTransitions,
  };
}

export function extractAttentionAccounts(summaryOrItems) {
  const rawList = Array.isArray(summaryOrItems) ? summaryOrItems : Array.isArray(summaryOrItems?.items) ? summaryOrItems.items : [];
  return rawList
    .map((entry, idx) => (isPlainObject(entry) && "account_label" in entry && "cooldown_until" in entry ? entry : normalizeAccountSelfHealItem(entry, idx)))
    .filter(isAttentionSelfHealItem);
}

export function filterAttentionAccountsByState(attentionItems = [], stateFilter = "all") {
  const list = Array.isArray(attentionItems) ? attentionItems : [];
  const key = String(stateFilter || "all").trim().toLowerCase();
  if (!key || key === "all") return list;
  return key === "healthy" ? [] : list.filter((item) => resolveTransitionEffectiveState(item) === key);
}

export function hasActiveSelfHealAttention(summary) {
  if (!summary || typeof summary !== "object") return false;
  if (extractAttentionAccounts(summary).length > 0) return true;
  const counts = isPlainObject(summary.state_counts) ? summary.state_counts : summary;
  return ["quarantined", "probing", "manual_required"].some((k) => integerAtLeast(firstDefined(counts, k), 0, 0) > 0);
}

export function isSteadyIdleSlaSummary(summary) {
  if (!summary || typeof summary !== "object") return true;
  const transitions = Array.isArray(summary.recent_transitions) ? summary.recent_transitions : [];
  return !hasActiveSelfHealAttention(summary) && transitions.length === 0;
}

export function hasWindowExpiredAttentionAccounts(summary) {
  if (!summary || typeof summary !== "object") return false;
  const transitions = Array.isArray(summary.recent_transitions) ? summary.recent_transitions : [];
  return hasActiveSelfHealAttention(summary) && transitions.length === 0;
}

export function resolveTransitionsEmptyKind(summary) {
  const transitions = Array.isArray(summary?.recent_transitions) ? summary.recent_transitions : [];
  if (transitions.length > 0) return "none";
  return hasActiveSelfHealAttention(summary) ? "aged_out" : "steady_idle";
}

export function normalizeSelfHealProbeResult(raw = {}, fallbackAccountId = 0) {
  const root = unwrapSlaEnvelope(raw);
  return normalizeRecord(root, {
    state: F.fn((v) => normalizeSelfHealState(v, "probing"), "state", "to_state", "status", "current_state"),
    ok: F.fn((v, _s, out) => (v !== undefined ? Boolean(v) : out.state === "healthy")),
    recovered: (_s, out) => out.state === "healthy",
    account_id: F.int(integerAtLeast(fallbackAccountId, 0, 0)),
    probe_attempts: F.int(0, "probe_attempts", "attempt_count"),
    consecutive_errors: F.int(0, "consecutive_errors", "consecutive_failures"),
    consecutive_failures: (_s, out) => out.consecutive_errors,
    last_error_code: F.trim("", "last_error_code", "error_code", "reason_code"),
    last_probe_at: F.ts("last_probe_at", "probed_at"),
    next_probe_at: F.ts("next_probe_at", "cooldown_until"),
    cooldown_until: (_s, out) => out.next_probe_at,
    probed_at: (_s, out) => out.last_probe_at || cleanTimestamp(firstDefined(root, "updated_at", "updatedAt")),
    message: F.trim("", "message", "detail", "reason"),
  });
}
