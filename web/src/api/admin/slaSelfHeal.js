import { computed, ref } from "vue";

import { tt } from "../../i18n/index.js";
import { fetchEnrichedSystemSlaSummary as getSystemSlaSummary } from "../../utils/slaSelfHealModel.js";
import { createLatestRequestGate } from "../../utils/asyncState.js";
import { ApiError, apiRequest } from "../client.js";
import { firstDefined, integerAtLeast } from "../helpers.js";
import {
  SELF_HEAL_STATES,
  SELF_HEAL_STATE_META,
  extractAttentionAccounts,
  filterAttentionAccountsByState,
  formatSelfHealReasonCode,
  formatSlaPercent,
  getSelfHealStateMeta,
  hasActiveSelfHealAttention,
  hasWindowExpiredAttentionAccounts,
  isSelfHealAccountLocked,
  isSelfHealProbeActionableState,
  isSteadyIdleSlaSummary,
  normalizeSelfHealProbeResult,
  normalizeSelfHealState,
  normalizeSystemSlaSummary,
  resolveTransitionEffectiveState,
  resolveTransitionsEmptyKind,
} from "./slaSelfHealModel.js";

export * from "./slaSelfHealModel.js";

export { getSystemSlaSummary };

export async function triggerAccountSelfHealProbe(accountId, csrfToken, options = {}) {
  const id = integerAtLeast(accountId, 1, 0);
  if (id <= 0) {
    throw new ApiError({
      status: 400,
      code: "INVALID_ACCOUNT_ID",
      message: tt("无效的主号 ID，无法触发自愈探测。", "Invalid account ID. Cannot start health probe."),
    });
  }
  const resolvedCsrf =
    typeof csrfToken === "string"
      ? csrfToken
      : typeof options?.csrfToken === "string"
        ? options.csrfToken
        : "";
  const signal = options && typeof options === "object" ? options.signal : undefined;
  const data = await apiRequest(`/accounts/${encodeURIComponent(String(id))}/self-heal/probe`, {
    method: "POST",
    csrfToken: resolvedCsrf,
    signal,
  });
  return normalizeSelfHealProbeResult(data, id);
}

function isEndpointNotReadyError(err) {
  const status = Number(err?.status || 0);
  const code = String(err?.code || "").trim().toUpperCase();
  return (
    status === 404 ||
    status === 405 ||
    status === 501 ||
    code === "NOT_FOUND" ||
    code === "UNIMPLEMENTED" ||
    code === "ENDPOINT_NOT_READY"
  );
}

function buildUnrecoveredProbeWarning(accountId, res) {
  const stateLabel = getSelfHealStateMeta(res?.state).label;
  const errCode = String(res?.last_error_code ?? "").trim();
  const reasonDesc = errCode ? formatSelfHealReasonCode(errCode) : "";
  const errDetail = errCode
    ? reasonDesc && reasonDesc !== errCode
      ? tt(`，诊断原因：${reasonDesc} (${errCode})`, `, reason: ${reasonDesc} (${errCode})`)
      : tt(`，错误码：${errCode}`, `, code: ${errCode}`)
    : "";
  return res?.message || tt(
    `主号 #${accountId} 探测未恢复，当前状态：${stateLabel}${errDetail}`,
    `Account #${accountId} did not recover; current status: ${stateLabel}${errDetail}`,
  );
}

function resolveRowAccountId(row) {
  if (!row || typeof row !== "object") return 0;
  return integerAtLeast(firstDefined(row, "account_id", "accountId", "AccountID"), 1, 0);
}

export function createSlaSelfHealPanelState({
  auth,
  fetchSummary = getSystemSlaSummary,
  probeAccount = triggerAccountSelfHealProbe,
  notifySuccess = null,
  notifyWarning = null,
  notifyError = null,
} = {}) {
  const loading = ref(false);
  const loaded = ref(false);
  const stale = ref(false);
  const restricted = ref(false);
  const endpointNotReady = ref(false);
  const error = ref(null);
  const activeStateFilter = ref("all");
  const summary = ref(normalizeSystemSlaSummary({}));
  const probingAccountIds = ref(new Set());

  const loadGate = createLatestRequestGate();
  let isAlive = true;
  let loadAbortCtrl = null;
  const probeAbortMap = new Map();

  const canViewSla = computed(() =>
    Boolean((typeof auth?.can === "function" && auth.can("view")) || auth?.canAnyAccount?.("view")),
  );

  function canManageRowAccount(row) {
    const accountId = resolveRowAccountId(row);
    if (accountId <= 0 || typeof auth?.canAccount !== "function") return false;
    return Boolean(auth.canAccount(accountId, "manage_account"));
  }

  function isActionableRow(row) {
    const accountId = resolveRowAccountId(row);
    if (accountId <= 0) return false;
    if (isSelfHealAccountLocked(row)) return false;
    return isSelfHealProbeActionableState(resolveTransitionEffectiveState(row));
  }

  function canProbeRow(row) {
    return isActionableRow(row) && canManageRowAccount(row);
  }

  function isProbingAccount(accountId) {
    const id = integerAtLeast(accountId, 1, 0);
    return id > 0 && probingAccountIds.value.has(id);
  }

  const stateCards = computed(() => {
    const counts = summary.value.state_counts;
    const denom = counts.total > 0 ? counts.total : 1;
    return SELF_HEAL_STATES.map((key) => {
      const meta = SELF_HEAL_STATE_META[key];
      const count = counts[key] || 0;
      const ratioPct = counts.total > 0 ? Math.round((count / denom) * 100) : 0;
      return { ...meta, count, ratioPct };
    });
  });

  const attentionAccounts = computed(() => extractAttentionAccounts(summary.value));

  const filteredAttentionAccounts = computed(() =>
    filterAttentionAccountsByState(attentionAccounts.value, activeStateFilter.value),
  );

  const hasAttentionAccounts = computed(() => hasActiveSelfHealAttention(summary.value));

  const transitionsAgedOut = computed(() => hasWindowExpiredAttentionAccounts(summary.value));

  const isSteadyIdle = computed(() => isSteadyIdleSlaSummary(summary.value));

  const transitionsEmptyKind = computed(() => resolveTransitionsEmptyKind(summary.value));

  const postureBadgeTone = computed(() => {
    if (endpointNotReady.value) return "lg-badge--info";
    if (
      summary.value.manual_required > 0 ||
      attentionAccounts.value.some((item) => item.state === "manual_required")
    ) {
      return "lg-badge--err";
    }
    if (hasAttentionAccounts.value) return "lg-badge--warn";
    if (
      summary.value.availability_24h_pct !== null &&
      summary.value.availability_24h_pct < 95
    ) {
      return "lg-badge--warn";
    }
    return "lg-badge--ok";
  });

  const postureBadgeText = computed(() => {
    if (endpointNotReady.value) return tt("待采集样本", "Waiting for samples");
    const manualCount = Math.max(
      summary.value.manual_required,
      attentionAccounts.value.filter((item) => item.state === "manual_required").length,
    );
    if (manualCount > 0) return tt(`${manualCount} 个主号需人工介入`, `${manualCount} account(s) need attention`);
    const activeRisk = Math.max(
      summary.value.quarantined + summary.value.probing,
      attentionAccounts.value.length,
    );
    if (activeRisk > 0) return tt(`${activeRisk} 个主号自愈闭环中`, `${activeRisk} account(s) recovering`);
    if (
      summary.value.availability_24h_pct !== null &&
      summary.value.availability_24h_pct < 95
    ) {
      return tt(
        `24h 可用率偏低 ${formatSlaPercent(summary.value.availability_24h_pct)}（当前主号已恢复在线）`,
        `Low 24h availability ${formatSlaPercent(summary.value.availability_24h_pct)} (all accounts online now)`,
      );
    }
    return tt(`共 ${summary.value.total_accounts} 个主号运行平稳`, `${summary.value.total_accounts} account(s) healthy`);
  });

  const filteredTransitions = computed(() => {
    const list = summary.value.recent_transitions || [];
    if (activeStateFilter.value === "all") return list;
    return list.filter((row) => resolveTransitionEffectiveState(row) === activeStateFilter.value);
  });

  function setStateFilter(nextKey) {
    if (!isAlive) return;
    const key = String(nextKey || "all");
    if (key === "all" || SELF_HEAL_STATES.includes(key)) activeStateFilter.value = key;
  }

  async function loadSlaSummary() {
    if (!isAlive) return false;
    if (!canViewSla.value) {
      loadAbortCtrl?.abort();
      loadAbortCtrl = null;
      restricted.value = true;
      loading.value = false;
      error.value = null;
      return false;
    }

    const ticket = loadGate.begin("sla-self-heal-load");
    loadAbortCtrl?.abort();
    const ctrl = new AbortController();
    loadAbortCtrl = ctrl;

    restricted.value = false;
    loading.value = true;
    error.value = null;

    try {
      const res = await fetchSummary({ signal: ctrl.signal });
      if (!isAlive || ctrl.signal.aborted || !loadGate.isCurrent(ticket)) return false;
      const normalized = fetchSummary === getSystemSlaSummary ? res : normalizeSystemSlaSummary(res);
      summary.value = normalized;
      loaded.value = true;
      stale.value = false;
      endpointNotReady.value = !normalized.has_data;
      return true;
    } catch (err) {
      if (!isAlive || ctrl.signal.aborted || err?.name === "AbortError" || !loadGate.isCurrent(ticket)) {
        return false;
      }
      if (isEndpointNotReadyError(err)) {
        if (!loaded.value) {
          summary.value = normalizeSystemSlaSummary({});
          endpointNotReady.value = true;
          error.value = null;
        } else {
          stale.value = true;
        }
        return false;
      }
      endpointNotReady.value = false;
      stale.value = loaded.value;
      error.value = err;
      return false;
    } finally {
      if (isAlive && loadGate.isCurrent(ticket)) loading.value = false;
    }
  }

  async function handleTriggerProbe(row) {
    if (!isAlive || !canProbeRow(row)) return false;
    const accountId = resolveRowAccountId(row);
    if (accountId <= 0 || probingAccountIds.value.has(accountId)) return false;

    const nextSet = new Set(probingAccountIds.value);
    nextSet.add(accountId);
    probingAccountIds.value = nextSet;

    const ctrl = new AbortController();
    probeAbortMap.set(accountId, ctrl);

    try {
      const csrfToken = auth?.state?.csrfToken || "";
      const res = await probeAccount(accountId, csrfToken, { signal: ctrl.signal });
      if (!isAlive || ctrl.signal.aborted) return false;

      const state = normalizeSelfHealState(res?.state, "probing");
      if (state === "healthy") {
        notifySuccess?.(
          res?.message || tt(`主号 #${accountId} 健康探测通过，已恢复在线状态`, `Account #${accountId} passed health probe and is online`),
        );
      } else if (state === "quarantined" || state === "manual_required") {
        const warnFn = notifyWarning || notifyError;
        warnFn?.(buildUnrecoveredProbeWarning(accountId, res));
      } else {
        notifySuccess?.(
          res?.message || tt(`已向主号 #${accountId} 下发受控自愈探测指令`, `Health probe started for account #${accountId}`),
        );
      }
      await loadSlaSummary();
      return true;
    } catch (err) {
      if (!isAlive || ctrl.signal.aborted || err?.name === "AbortError") return false;
      notifyError?.(err?.message || tt("触发自愈探测失败，请稍后重试。", "Failed to start health probe. Please try again."));
      return false;
    } finally {
      if (probeAbortMap.get(accountId) === ctrl) probeAbortMap.delete(accountId);
      if (isAlive) {
        const cleaned = new Set(probingAccountIds.value);
        cleaned.delete(accountId);
        probingAccountIds.value = cleaned;
      }
    }
  }

  function dispose() {
    isAlive = false;
    loadGate.deactivate();
    loadAbortCtrl?.abort();
    loadAbortCtrl = null;
    for (const ctrl of probeAbortMap.values()) ctrl.abort();
    probeAbortMap.clear();
  }

  return {
    loading,
    loaded,
    stale,
    restricted,
    endpointNotReady,
    error,
    activeStateFilter,
    summary,
    probingAccountIds,
    canViewSla,
    stateCards,
    attentionAccounts,
    filteredAttentionAccounts,
    hasAttentionAccounts,
    transitionsAgedOut,
    isSteadyIdle,
    transitionsEmptyKind,
    postureBadgeTone,
    postureBadgeText,
    filteredTransitions,
    isActionableRow,
    canManageRowAccount,
    canProbeRow,
    isProbingAccount,
    setStateFilter,
    loadSlaSummary,
    handleTriggerProbe,
    dispose,
    isAlive: () => isAlive,
  };
}
