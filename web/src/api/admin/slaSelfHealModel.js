import { isEnglish, tt } from "../../i18n/index.js";
import { firstDefined, integerAtLeast, listFrom } from "../helpers.js";

export const SELF_HEAL_STATES = Object.freeze(["healthy", "quarantined", "probing", "manual_required"]);

export const SELF_HEAL_STATE_META = Object.freeze({
  healthy: Object.freeze({
    key: "healthy",
    get label() { return tt("健康在线", "Healthy"); },
    get shortLabel() { return tt("健康", "Healthy"); },
    badgeTone: "lg-badge--ok",
    actionable: false,
  }),
  quarantined: Object.freeze({
    key: "quarantined",
    get label() { return tt("风控隔离冷却", "Quarantined"); },
    get shortLabel() { return tt("隔离中", "Quarantined"); },
    badgeTone: "lg-badge--warn",
    actionable: true,
  }),
  probing: Object.freeze({
    key: "probing",
    get label() { return tt("受控探测恢复中", "Probing"); },
    get shortLabel() { return tt("探测中", "Probing"); },
    badgeTone: "lg-badge--info",
    actionable: false,
  }),
  manual_required: Object.freeze({
    key: "manual_required",
    get label() { return tt("待人工介入", "Manual Required"); },
    get shortLabel() { return tt("需人工", "Manual"); },
    badgeTone: "lg-badge--err",
    actionable: true,
  }),
});

const SELF_HEAL_REASON_LABELS_ZH = Object.freeze({
  auth_required: "认证会话失效或需二次验证",
  auth_invalid: "认证凭据已失效需重新验证",
  invalid_credentials: "账号密码或会话令牌未通过核验",
  two_factor_required: "需要完成二次安全验证",
  account_locked: "账号触发 Apple 安全保护限制",
  onboarding_incomplete: "托管设备首次绑定尚未完成",
  aps_not_registered: "Apple 推送通道尚未注册就绪",
  session_expired: "长效能力会话已过期需续签",
  network_error: "上游网络链路波动或连接中断",
  upstream_timeout: "上游服务响应超时",
  cooldown_active: "处于风控退避冷却保护期",
  risk_control: "触发上游账号风控限制",
  rate_limited: "触发上游请求限流保护",
  automatic_probe: "冷却窗口到期自动启动探测",
  manual_probe: "管理员手动触发受控探测",
  probe_succeeded: "受控健康探测通过并恢复在线",
  probe_failed: "受控健康探测未通过",
  probe_timeout: "受控健康探测执行超时",
  account_disabled: "主号已停用无法继续自动恢复",
});

export const SELF_HEAL_REASON_LABELS_EN = Object.freeze({
  auth_required: "Session expired or 2FA required",
  auth_invalid: "Credentials expired; re-authentication required",
  invalid_credentials: "Password or session token rejected",
  two_factor_required: "Two-factor verification required",
  account_locked: "Account locked by Apple security protection",
  onboarding_incomplete: "Managed device onboarding incomplete",
  aps_not_registered: "Apple push channel not registered",
  session_expired: "Long-lived session expired; renewal required",
  network_error: "Upstream network instability or disconnect",
  upstream_timeout: "Upstream response timed out",
  cooldown_active: "In risk-control backoff cooldown",
  risk_control: "Upstream risk-control restriction triggered",
  rate_limited: "Upstream rate limit triggered",
  automatic_probe: "Automated probe started after cooldown",
  manual_probe: "Controlled probe triggered by operator",
  probe_succeeded: "Health probe passed; account recovered",
  probe_failed: "Controlled health probe failed",
  probe_timeout: "Controlled health probe timed out",
  account_disabled: "Account disabled; auto-recovery paused",
});

export const SELF_HEAL_REASON_LABELS = Object.freeze(
  Object.defineProperties(
    {},
    Object.fromEntries(
      Object.keys(SELF_HEAL_REASON_LABELS_ZH).map((key) => [
        key,
        {
          enumerable: true,
          get() {
            return tt(SELF_HEAL_REASON_LABELS_ZH[key], SELF_HEAL_REASON_LABELS_EN[key]);
          },
        },
      ]),
    ),
  ),
);

const ZH_REASON_REVERSE_MAP = Object.freeze(
  Object.fromEntries(Object.entries(SELF_HEAL_REASON_LABELS_ZH).map(([k, zh]) => [zh, k])),
);

export function unwrapSlaEnvelope(raw) {
  if (!raw || typeof raw !== "object" || Array.isArray(raw)) return {};
  if (raw.data && typeof raw.data === "object" && !Array.isArray(raw.data)) return raw.data;
  return raw;
}

function cleanTimestamp(value) {
  if (typeof value !== "string") return null;
  const trimmed = value.trim();
  return !trimmed || trimmed.startsWith("0001-01-01") ? null : trimmed;
}

function parseOptionalNumber(value) {
  if (value === undefined || value === null || value === "") return null;
  const num = Number(value);
  return Number.isFinite(num) ? num : null;
}

function clampPercentOrNull(value) {
  const num = parseOptionalNumber(value);
  if (num === null) return null;
  return Math.round(Math.min(100, Math.max(0, num)) * 100) / 100;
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
  if (isEnglish.value) {
    if (SELF_HEAL_REASON_LABELS_EN[key]) return SELF_HEAL_REASON_LABELS_EN[key];
    return /[\u4e00-\u9fff]/.test(raw) ? "Upstream check notice" : raw.replaceAll("_", " ");
  }
  return SELF_HEAL_REASON_LABELS_ZH[key] || raw;
}

export const humanizeSlaReasonCode = formatSelfHealReasonCode;

export function normalizeSelfHealState(value, fallback = "") {
  const raw = String(value ?? "").trim().toLowerCase();
  if (!raw) return fallback;
  if (SELF_HEAL_STATES.includes(raw)) return raw;
  if (raw === "ok" || raw === "ready" || raw === "normal" || raw === "recovered") return "healthy";
  if (raw === "cooldown" || raw === "isolated" || raw === "quarantine" || raw === "backoff") return "quarantined";
  if (raw === "probe" || raw === "recovering" || raw === "half_open") return "probing";
  if (raw === "action_required" || raw === "manual" || raw === "failed" || raw === "exhausted") return "manual_required";
  return fallback;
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

export function resolveTransitionEffectiveState(row) {
  if (!row || typeof row !== "object") return "";
  return normalizeSelfHealState(row.current_state || row.state || row.to_state || row.status, "");
}

export function isAttentionSelfHealItem(item) {
  if (!item || typeof item !== "object" || Array.isArray(item)) return false;
  const accountId = integerAtLeast(firstDefined(item, "account_id", "accountId", "AccountID"), 0, 0);
  if (accountId <= 0) return false;
  return normalizeSelfHealState(firstDefined(item, "current_state", "state", "status"), "healthy") !== "healthy";
}

function formatFallbackAccountLabel(accountId) {
  return accountId > 0 ? tt(`主号 #${accountId}`, `Account #${accountId}`) : "-";
}

export function normalizeAccountSelfHealItem(raw = {}, index = 0) {
  const src = raw && typeof raw === "object" && !Array.isArray(raw) ? raw : {};
  const accountId = integerAtLeast(firstDefined(src, "account_id", "accountId", "AccountID"), 0, 0);
  const rawEmail = String(firstDefined(src, "account_email", "accountEmail", "email", "apple_id", "appleId", "username") ?? "").trim();
  const state = normalizeSelfHealState(firstDefined(src, "state", "current_state", "currentState", "status"), "healthy");
  const consecutiveErrors = integerAtLeast(firstDefined(src, "consecutive_errors", "consecutiveErrors", "consecutive_failures", "consecutiveFailures"), 0, 0);
  const probeAttempts = integerAtLeast(firstDefined(src, "probe_attempts", "probeAttempts", "attempt_count", "attemptCount"), 0, 0);
  const nextProbeAt = cleanTimestamp(firstDefined(src, "next_probe_at", "nextProbeAt", "cooldown_until", "cooldownUntil"));
  const lastProbeAt = cleanTimestamp(firstDefined(src, "last_probe_at", "lastProbeAt"));
  const lastTransitionAt = cleanTimestamp(firstDefined(src, "last_transition_at", "lastTransitionAt"));
  const updatedAt = cleanTimestamp(firstDefined(src, "updated_at", "updatedAt"));
  const explicitReasonCode = String(firstDefined(src, "reason_code", "reasonCode") ?? "").trim();
  const lastErrorCode = String(firstDefined(src, "last_error_code", "lastErrorCode", "error_code", "errorCode", "reason_code", "reasonCode") ?? "").trim();
  const reasonCode = explicitReasonCode || lastErrorCode;
  const explicitReason = String(firstDefined(src, "reason", "trigger_reason", "triggerReason", "detail", "message") ?? "").trim();

  return {
    uid: accountId > 0 ? `acc-${accountId}` : `acc-idx-${index}`,
    account_id: accountId,
    account_email: rawEmail,
    email: rawEmail,
    get account_label() { return rawEmail || formatFallbackAccountLabel(accountId); },
    state,
    current_state: state,
    reason_code: reasonCode,
    last_error_code: lastErrorCode,
    get reason() {
      const fb = explicitReason && explicitReason !== "-" ? formatSelfHealReasonCode(explicitReason) : "";
      return (reasonCode ? formatSelfHealReasonCode(reasonCode) : "") || fb || "-";
    },
    consecutive_errors: consecutiveErrors,
    consecutive_failures: consecutiveErrors,
    probe_attempts: probeAttempts,
    attempt_count: probeAttempts,
    next_probe_at: nextProbeAt,
    cooldown_until: nextProbeAt,
    last_probe_at: lastProbeAt,
    last_transition_at: lastTransitionAt,
    updated_at: updatedAt,
  };
}

export function normalizeSelfHealTransition(raw = {}, index = 0, accountSnapshot = null) {
  const src = raw && typeof raw === "object" && !Array.isArray(raw) ? raw : {};
  const id = firstDefined(src, "id", "ID", "transition_id", "transitionId") ?? null;
  const accountId = integerAtLeast(firstDefined(src, "account_id", "accountId", "AccountID"), 0, 0);
  const rawEmail = String(firstDefined(src, "account_email", "accountEmail", "email", "apple_id", "appleId", "username") ?? "").trim() || String(accountSnapshot?.account_email ?? "").trim();
  const fromState = normalizeSelfHealState(firstDefined(src, "from_state", "fromState", "prev_state", "previous_state", "old_state"), "");
  const toState = normalizeSelfHealState(firstDefined(src, "to_state", "toState", "next_state", "new_state", "state", "status"), "healthy");
  const liveState = accountSnapshot ? normalizeSelfHealState(accountSnapshot.state, "") : "";
  const explicitCurrent = liveState || normalizeSelfHealState(firstDefined(src, "current_state", "currentState", "account_state", "accountState"), "");
  const effectiveState = explicitCurrent || toState;
  const occurredAt = cleanTimestamp(firstDefined(src, "occurred_at", "occurredAt", "transitioned_at", "transitionedAt", "created_at", "createdAt", "updated_at", "timestamp"));
  const rowNextProbe = cleanTimestamp(firstDefined(src, "next_probe_at", "nextProbeAt", "cooldown_until", "cooldownUntil"));
  const nextProbeAt = accountSnapshot ? accountSnapshot.next_probe_at : rowNextProbe;
  const reasonCode = String(firstDefined(src, "reason_code", "reasonCode") ?? "").trim();
  const explicitReason = String(firstDefined(src, "reason", "trigger_reason", "triggerReason", "detail", "message", "error_code", "errorCode") ?? "").trim();
  const rawRowAttempts = firstDefined(src, "probe_attempts", "probeAttempts", "attempt_count", "attemptCount", "attempts", "self_heal_attempts", "retry_count");
  const probeAttempts = accountSnapshot
    ? integerAtLeast(accountSnapshot.probe_attempts, 0, integerAtLeast(rawRowAttempts, 0, 0))
    : integerAtLeast(rawRowAttempts, 0, 0);

  return {
    id,
    uid: id !== null && id !== "" ? `tr-${id}` : `tr-${accountId}-${occurredAt || index}-${index}`,
    account_id: accountId,
    get account_email() { return rawEmail || formatFallbackAccountLabel(accountId); },
    from_state: fromState,
    to_state: toState,
    current_state: explicitCurrent,
    state: effectiveState,
    reason_code: reasonCode,
    get reason() {
      const fb = explicitReason && explicitReason !== "-" ? formatSelfHealReasonCode(explicitReason) : "";
      return (reasonCode ? formatSelfHealReasonCode(reasonCode) : "") || fb || "-";
    },
    probe_attempts: probeAttempts,
    attempt_count: probeAttempts,
    next_probe_at: nextProbeAt,
    cooldown_until: nextProbeAt,
    last_error_code: accountSnapshot?.last_error_code || "",
    occurred_at: occurredAt,
  };
}

function normalizeSlaWindow(
  windowRaw = {},
  fallbackAvailability = null,
  fallbackP95 = null,
  fallbackHealRate = null,
  fallbackArchiveLagP95 = null,
  fallbackBackfillExcluded = 0,
  fallbackSampleCount = null,
) {
  const src = windowRaw && typeof windowRaw === "object" && !Array.isArray(windowRaw) ? windowRaw : {};
  const availabilityPct = clampPercentOrNull(firstDefined(src, "availability_pct", "availabilityPct", "availability") ?? fallbackAvailability);
  const p95DeliveryMs = nonNegMsOrNull(firstDefined(src, "p95_delivery_ms", "p95DeliveryMs", "e2e_p95_ms", "p95_ms") ?? fallbackP95);
  const p95ArchiveLagMs = nonNegMsOrNull(firstDefined(src, "p95_archive_lag_ms", "p95ArchiveLagMs", "archive_lag_p95_ms") ?? fallbackArchiveLagP95);
  const backfillExcludedSamples = integerAtLeast(firstDefined(src, "backfill_excluded_samples", "backfillExcludedSamples") ?? fallbackBackfillExcluded, 0, 0);
  const selfHealSuccessRatePct = clampPercentOrNull(firstDefined(src, "self_heal_success_rate_pct", "selfHealSuccessRatePct", "self_heal_success_pct") ?? fallbackHealRate);
  const rawSampleValue = firstDefined(
    src, "sample_count", "sampleCount", "sample_count_24h", "total_24h", "sample_count_7d", "total_7d",
    "delivery_samples", "deliverySamples", "total_checks", "total_deliveries", "evaluated_samples", "total_samples",
  ) ?? fallbackSampleCount;
  const deliverySamples = integerAtLeast(rawSampleValue, 0, 0);
  const completedProbes = integerAtLeast(firstDefined(src, "completed_probes", "completedProbes"), 0, 0);
  const evaluatedAccounts = integerAtLeast(firstDefined(src, "evaluated_accounts", "evaluatedAccounts"), 0, 0);
  const evaluationBasis = String(firstDefined(src, "evaluation_basis", "evaluationBasis") ?? "").trim();
  const sampleBasisZh = String(firstDefined(src, "sample_basis_zh", "sampleBasisZh") ?? "").trim();
  const sampleBasisEn = String(firstDefined(src, "sample_basis_en", "sampleBasisEn") ?? "").trim();
  const hasSamples = deliverySamples > 0;

  return {
    availability_pct: availabilityPct,
    availability_text: formatSlaPercent(availabilityPct),
    get display_availability_text() {
      return !hasSamples || availabilityPct === null ? tt("暂无样本", "No samples") : formatSlaPercent(availabilityPct);
    },
    p95_delivery_ms: p95DeliveryMs,
    p95_delivery_text: formatDeliveryLatencyMs(p95DeliveryMs, "--", { compact: true }),
    p95_delivery_full_text: formatDeliveryLatencyMs(p95DeliveryMs),
    p95_archive_lag_ms: p95ArchiveLagMs,
    p95_archive_lag_text: formatDeliveryLatencyMs(p95ArchiveLagMs),
    backfill_excluded_samples: backfillExcludedSamples,
    self_heal_success_rate_pct: selfHealSuccessRatePct,
    self_heal_success_rate_text: formatSlaPercent(selfHealSuccessRatePct),
    delivery_samples: deliverySamples,
    sample_count: deliverySamples,
    has_samples: hasSamples,
    get sample_badge_text() {
      return hasSamples ? tt(`样本 ${deliverySamples}`, `${deliverySamples} samples`) : tt("暂无样本", "No samples");
    },
    completed_probes: completedProbes,
    evaluated_accounts: evaluatedAccounts,
    evaluation_basis: evaluationBasis,
    sample_basis_zh: sampleBasisZh,
    sample_basis_en: sampleBasisEn,
  };
}

function hasExplicitStateCounts(countsObj) {
  if (!countsObj || typeof countsObj !== "object" || Array.isArray(countsObj)) return false;
  return firstDefined(countsObj, "healthy", "Healthy", "quarantined", "Quarantined", "probing", "Probing", "manual_required", "manualRequired", "ManualRequired") !== undefined;
}

export function normalizeSystemSlaSummary(raw = {}) {
  const root = unwrapSlaEnvelope(raw);
  const isEmptyInput = raw === null || raw === undefined || (typeof raw === "object" && !Array.isArray(raw) && Object.keys(root).length === 0);
  const windowsObj = root.windows && typeof root.windows === "object" && !Array.isArray(root.windows) ? root.windows : {};
  const win24Raw = windowsObj["24h"] || windowsObj.h24 || root.window_24h || root.window24h || root.sla_24h || root.last_24h || {};
  const win7dRaw = windowsObj["7d"] || windowsObj.d7 || root.window_7d || root.window7d || root.sla_7d || root.last_7d || {};

  const topAvailability = clampPercentOrNull(firstDefined(root, "availability_pct", "availabilityPct"));
  const avail24 = clampPercentOrNull(firstDefined(root, "availability_24h_pct", "availability_pct_24h", "availability24hPct") ?? firstDefined(win24Raw, "availability_pct", "availabilityPct") ?? topAvailability);
  const avail7d = clampPercentOrNull(firstDefined(root, "availability_7d_pct", "availability_pct_7d", "availability7dPct") ?? firstDefined(win7dRaw, "availability_pct", "availabilityPct") ?? topAvailability);

  const topP95 = nonNegMsOrNull(firstDefined(root, "p95_delivery_ms", "p95DeliveryMs", "e2e_p95_ms"));
  const p9524 = nonNegMsOrNull(firstDefined(root, "p95_delivery_24h_ms", "p95_delivery_ms_24h") ?? firstDefined(win24Raw, "p95_delivery_ms", "p95DeliveryMs") ?? topP95);
  const p957d = nonNegMsOrNull(firstDefined(root, "p95_delivery_7d_ms", "p95_delivery_ms_7d") ?? firstDefined(win7dRaw, "p95_delivery_ms", "p95DeliveryMs") ?? topP95);

  const topHealRate = clampPercentOrNull(firstDefined(root, "self_heal_success_rate_pct", "selfHealSuccessRatePct", "self_heal_success_pct"));
  const healRate24 = clampPercentOrNull(firstDefined(root, "self_heal_success_rate_24h_pct", "self_heal_success_rate_pct_24h") ?? firstDefined(win24Raw, "self_heal_success_rate_pct", "selfHealSuccessRatePct") ?? topHealRate);
  const healRate7d = clampPercentOrNull(firstDefined(root, "self_heal_success_rate_7d_pct", "self_heal_success_rate_pct_7d") ?? firstDefined(win7dRaw, "self_heal_success_rate_pct", "selfHealSuccessRatePct") ?? topHealRate);

  const topSamples = firstDefined(root, "sample_count", "sampleCount", "total_delivery_samples", "delivery_samples", "deliverySamples");
  const samples24Fallback = firstDefined(root, "sample_count_24h", "sampleCount24h", "total_24h", "total24h", "delivery_samples_24h") ?? topSamples;
  const samples7dFallback = firstDefined(root, "sample_count_7d", "sampleCount7d", "total_7d", "total7d", "delivery_samples_7d") ?? topSamples;

  const win24 = normalizeSlaWindow(win24Raw, avail24, p9524, healRate24, nonNegMsOrNull(firstDefined(root, "p95_archive_lag_24h_ms", "p95_archive_lag_ms_24h")), integerAtLeast(firstDefined(root, "backfill_excluded_24h_samples"), 0, 0), samples24Fallback);
  const win7d = normalizeSlaWindow(win7dRaw, avail7d, p957d, healRate7d, nonNegMsOrNull(firstDefined(root, "p95_archive_lag_7d_ms", "p95_archive_lag_ms_7d")), integerAtLeast(firstDefined(root, "backfill_excluded_7d_samples"), 0, 0), samples7dFallback);

  const items = (Array.isArray(root.items) ? root.items : []).map((entry, idx) => normalizeAccountSelfHealItem(entry, idx));
  const accountSnapshotMap = new Map();
  for (const snap of items) {
    if (snap.account_id > 0) accountSnapshotMap.set(snap.account_id, snap);
  }

  const countsRaw =
    (root.state_counts && typeof root.state_counts === "object" && root.state_counts) ||
    (root.status_counts && typeof root.status_counts === "object" && root.status_counts) ||
    (root.account_counts && typeof root.account_counts === "object" && root.account_counts) ||
    (root.counts && typeof root.counts === "object" && root.counts) ||
    (root.accounts_by_state && typeof root.accounts_by_state === "object" && root.accounts_by_state) ||
    (root.states && typeof root.states === "object" && root.states) ||
    root;

  let healthy = integerAtLeast(firstDefined(countsRaw, "healthy", "Healthy"), 0, 0);
  let quarantined = integerAtLeast(firstDefined(countsRaw, "quarantined", "Quarantined"), 0, 0);
  let probing = integerAtLeast(firstDefined(countsRaw, "probing", "Probing"), 0, 0);
  let manualRequired = integerAtLeast(firstDefined(countsRaw, "manual_required", "manualRequired", "ManualRequired"), 0, 0);
  if (!hasExplicitStateCounts(countsRaw) && items.length > 0) {
    for (const snap of items) {
      if (snap.state === "quarantined") quarantined += 1;
      else if (snap.state === "probing") probing += 1;
      else if (snap.state === "manual_required") manualRequired += 1;
      else healthy += 1;
    }
  }

  const sumStates = healthy + quarantined + probing + manualRequired;
  const totalAccounts = integerAtLeast(
    firstDefined(countsRaw, "total", "total_accounts", "totalAccounts") ?? firstDefined(root, "total_accounts", "totalAccounts"),
    0,
    sumStates > 0 ? sumStates : items.length,
  );

  const recentTransitions = listFrom(root, "recent_transitions", "recentTransitions", "transitions", "events").map((item, idx) => {
    const rowAccId = integerAtLeast(firstDefined(item, "account_id", "accountId", "AccountID"), 0, 0);
    return normalizeSelfHealTransition(item, idx, accountSnapshotMap.get(rowAccId) || null);
  });

  const primaryAvailability = topAvailability ?? win24.availability_pct ?? win7d.availability_pct;
  const primaryP95 = topP95 ?? win24.p95_delivery_ms ?? win7d.p95_delivery_ms;
  const primaryHealRate = topHealRate ?? win24.self_heal_success_rate_pct ?? win7d.self_heal_success_rate_pct;
  const topArchiveLagP95 = nonNegMsOrNull(firstDefined(root, "p95_archive_lag_ms", "p95ArchiveLagMs", "archive_lag_p95_ms"));
  const primaryArchiveLagP95 = topArchiveLagP95 ?? win24.p95_archive_lag_ms ?? win7d.p95_archive_lag_ms;
  const topBackfillExcluded = integerAtLeast(firstDefined(root, "backfill_excluded_samples", "backfillExcludedSamples"), 0, 0);

  let activeBackfillSamples = topBackfillExcluded;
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
    availability_pct: primaryAvailability,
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
    self_heal_success_rate_pct: primaryHealRate,
    windows: { "24h": win24, "7d": win7d },
    healthy,
    quarantined,
    probing,
    manual_required: manualRequired,
    total_accounts: totalAccounts,
    state_counts: { healthy, quarantined, probing, manual_required: manualRequired, total: totalAccounts },
    items,
    recent_transitions: recentTransitions,
  };
}

export function extractAttentionAccounts(summaryOrItems) {
  const rawList = Array.isArray(summaryOrItems) ? summaryOrItems : Array.isArray(summaryOrItems?.items) ? summaryOrItems.items : [];
  return rawList
    .map((entry, idx) => (entry && typeof entry === "object" && "account_label" in entry && "cooldown_until" in entry ? entry : normalizeAccountSelfHealItem(entry, idx)))
    .filter((item) => isAttentionSelfHealItem(item));
}

export function filterAttentionAccountsByState(attentionItems = [], stateFilter = "all") {
  const list = Array.isArray(attentionItems) ? attentionItems : [];
  const key = String(stateFilter || "all").trim().toLowerCase();
  if (!key || key === "all") return list;
  if (key === "healthy") return [];
  return list.filter((item) => resolveTransitionEffectiveState(item) === key);
}

export function hasActiveSelfHealAttention(summary) {
  if (!summary || typeof summary !== "object") return false;
  if (extractAttentionAccounts(summary).length > 0) return true;
  const counts = summary.state_counts && typeof summary.state_counts === "object" ? summary.state_counts : summary;
  return (
    integerAtLeast(firstDefined(counts, "quarantined"), 0, 0) > 0 ||
    integerAtLeast(firstDefined(counts, "probing"), 0, 0) > 0 ||
    integerAtLeast(firstDefined(counts, "manual_required"), 0, 0) > 0
  );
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
  const accountId = integerAtLeast(firstDefined(root, "account_id", "accountId", "AccountID"), 0, integerAtLeast(fallbackAccountId, 0, 0));
  const nextState = normalizeSelfHealState(firstDefined(root, "state", "to_state", "toState", "status", "current_state"), "probing");
  const probeAttempts = integerAtLeast(firstDefined(root, "probe_attempts", "probeAttempts", "attempt_count", "attemptCount"), 0, 0);
  const consecutiveErrors = integerAtLeast(firstDefined(root, "consecutive_errors", "consecutiveErrors", "consecutive_failures", "consecutiveFailures"), 0, 0);
  const lastErrorCode = String(firstDefined(root, "last_error_code", "lastErrorCode", "error_code", "errorCode", "reason_code", "reasonCode") ?? "").trim();
  const lastProbeAt = cleanTimestamp(firstDefined(root, "last_probe_at", "lastProbeAt", "probed_at", "probedAt"));
  const nextProbeAt = cleanTimestamp(firstDefined(root, "next_probe_at", "nextProbeAt", "cooldown_until", "cooldownUntil"));
  const updatedAt = cleanTimestamp(firstDefined(root, "updated_at", "updatedAt"));

  return {
    ok: root.ok !== undefined ? Boolean(root.ok) : nextState === "healthy",
    recovered: nextState === "healthy",
    account_id: accountId,
    state: nextState,
    probe_attempts: probeAttempts,
    consecutive_errors: consecutiveErrors,
    consecutive_failures: consecutiveErrors,
    last_error_code: lastErrorCode,
    last_probe_at: lastProbeAt,
    next_probe_at: nextProbeAt,
    cooldown_until: nextProbeAt,
    probed_at: lastProbeAt || updatedAt,
    message: String(firstDefined(root, "message", "detail", "reason") ?? "").trim(),
  };
}
