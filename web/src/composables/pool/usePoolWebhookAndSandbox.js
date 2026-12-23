import { computed, ref } from "vue";
import { tt } from "../../i18n/index.js";
import {
  DEFAULT_WEBHOOK_DELIVERY_LIMIT,
  buildSandboxRequestPayload,
  isReplayableWebhookStatus,
  listPoolWebhookDeliveries,
  normalizePoolWebhookDelivery,
  replayPoolWebhookDelivery,
  sanitizePoolApiKey,
  simulatePoolSandbox,
} from "../../api/admin/webhookDeliveries.js";
import { useAuth } from "../../stores/auth.js";

function createEmptySummary() {
  return {
    total: 0,
    deadLetter: 0,
    dead_letter: 0,
    failed: 0,
    delivered: 0,
    pending: 0,
  };
}

function adjustSummaryAfterReplay(summary, previousStatus, nextStatus) {
  if (!summary || previousStatus === nextStatus) return summary;
  const next = { ...summary };
  const dec = (field) => {
    next[field] = Math.max(0, (Number(next[field]) || 0) - 1);
  };
  const inc = (field) => {
    next[field] = (Number(next[field]) || 0) + 1;
  };

  if (previousStatus === "dead_letter") {
    dec("deadLetter");
    next.dead_letter = next.deadLetter;
  } else if (previousStatus === "failed") {
    dec("failed");
  } else if (previousStatus === "delivered") {
    dec("delivered");
  } else {
    dec("pending");
  }

  if (nextStatus === "dead_letter") {
    inc("deadLetter");
    next.dead_letter = next.deadLetter;
  } else if (nextStatus === "failed") {
    inc("failed");
  } else if (nextStatus === "delivered") {
    inc("delivered");
  } else {
    inc("pending");
  }
  return next;
}

function mergeReplayedDelivery(previousRow, updated) {
  const prev = previousRow && typeof previousRow === "object" ? previousRow : {};
  const next = updated && typeof updated === "object" ? updated : {};
  const nextStatus = String(next.status || "pending").trim().toLowerCase();
  const nextError =
    nextStatus === "delivered"
      ? String(next.errorSummary ?? "")
      : String(next.errorSummary || prev.errorSummary || "");
  const nextCanReplay =
    typeof next.can_replay === "boolean"
      ? next.can_replay
      : typeof next.canReplay === "boolean"
        ? next.canReplay
        : isReplayableWebhookStatus(nextStatus);

  const merged = normalizePoolWebhookDelivery({
    ...prev,
    ...next,
    id: next.id ?? prev.id,
    deliveryId:
      next.deliveryId && next.deliveryId !== String(next.id ?? "")
        ? next.deliveryId
        : prev.deliveryId || next.deliveryId,
    clientId: next.clientId ?? prev.clientId,
    project: next.project || prev.project,
    event: next.event || prev.event,
    targetUrl: next.targetUrl || prev.targetUrl,
    status: nextStatus,
    canReplay: nextCanReplay,
    can_replay: nextCanReplay,
    httpStatus: next.httpStatus || prev.httpStatus,
    durationMs: next.durationMs || prev.durationMs,
    attempts: next.attempts || prev.attempts,
    maxAttempts: next.maxAttempts || prev.maxAttempts,
    errorSummary: nextError,
    signature: next.signature || prev.signature,
    createdAt: next.createdAt || prev.createdAt,
    updatedAt: next.replayedAt || next.updatedAt || prev.updatedAt,
    replayedAt: next.replayedAt || prev.replayedAt,
  });
  merged.replayedQueued = nextStatus === "pending";
  return merged;
}

export function usePoolWebhookDeliveriesController({
  auth = useAuth(),
  fetchDeliveries = listPoolWebhookDeliveries,
  replayDelivery = replayPoolWebhookDelivery,
  pageSize = DEFAULT_WEBHOOK_DELIVERY_LIMIT,
  onReplaySuccess = null,
} = {}) {
  let alive = true;
  let listSeq = 0;
  let replaySeq = 0;
  let listAbortCtrl = null;
  let replayAbortCtrl = null;

  const clientIdFilter = ref("");
  const statusFilter = ref("");
  const page = ref(1);
  const items = ref([]);
  const total = ref(0);
  const summary = ref(createEmptySummary());
  const loading = ref(false);
  const replayingId = ref("");
  const error = ref(null);
  const lastReplayedDelivery = ref(null);

  const canView = computed(() => Boolean(auth?.canAccount?.(0, "view")));
  const canReplay = computed(() =>
    Boolean(auth?.canAccount?.(0, "manage_account") || auth?.can?.("manage_account")),
  );

  function canReplayRow(row) {
    return Boolean(
      canReplay.value &&
        row &&
        row.id != null &&
        String(row.id).trim() !== "" &&
        isReplayableWebhookStatus(row),
    );
  }

  function abortList() {
    listSeq += 1;
    if (listAbortCtrl) {
      listAbortCtrl.abort();
      listAbortCtrl = null;
    }
    loading.value = false;
  }

  function abortReplay() {
    replaySeq += 1;
    if (replayAbortCtrl) {
      replayAbortCtrl.abort();
      replayAbortCtrl = null;
    }
    replayingId.value = "";
  }

  async function loadDeliveries() {
    if (!canView.value) return undefined;
    if (!alive) return undefined;
    if (listAbortCtrl) {
      listAbortCtrl.abort();
    }
    const ctrl = new AbortController();
    listAbortCtrl = ctrl;
    const seq = ++listSeq;
    loading.value = true;
    error.value = null;

    try {
      const res = await fetchDeliveries(
        {
          client_id: clientIdFilter.value,
          status: statusFilter.value,
          limit: pageSize,
          offset: (page.value - 1) * pageSize,
        },
        { signal: ctrl.signal },
      );
      if (!alive || ctrl.signal.aborted || seq !== listSeq) {
        return undefined;
      }
      items.value = Array.isArray(res?.items) ? res.items : [];
      total.value = Number(res?.total) || 0;
      summary.value = res?.summary || createEmptySummary();
      return res;
    } catch (err) {
      if (!alive || ctrl.signal.aborted || seq !== listSeq || err?.name === "AbortError") {
        return undefined;
      }
      error.value = err;
      return undefined;
    } finally {
      if (alive && seq === listSeq) {
        if (listAbortCtrl === ctrl) listAbortCtrl = null;
        loading.value = false;
      }
    }
  }

  function setFilters({ clientId, status } = {}) {
    if (clientId !== undefined) {
      clientIdFilter.value = clientId == null ? "" : String(clientId).trim();
    }
    if (status !== undefined) {
      statusFilter.value = String(status ?? "").trim();
    }
    page.value = 1;
    return loadDeliveries();
  }

  function changePage(nextPage) {
    const normalized = Math.max(1, Math.trunc(Number(nextPage) || 1));
    page.value = normalized;
    return loadDeliveries();
  }

  async function replayRow(row) {
    if (!alive || !canReplayRow(row) || replayingId.value) {
      return null;
    }
    if (replayAbortCtrl) {
      replayAbortCtrl.abort();
    }
    const ctrl = new AbortController();
    replayAbortCtrl = ctrl;
    const seq = ++replaySeq;
    const targetId = String(row.id);
    replayingId.value = targetId;
    error.value = null;

    try {
      const updated = await replayDelivery(row.id, {
        csrfToken: auth?.state?.csrfToken || "",
        signal: ctrl.signal,
      });
      if (!alive || ctrl.signal.aborted || seq !== replaySeq) {
        return null;
      }
      const merged = mergeReplayedDelivery(row, updated);
      const idx = items.value.findIndex((item) => String(item?.id) === targetId);
      if (idx >= 0) {
        const prevStatus = items.value[idx].status;
        const nextItems = items.value.slice();
        nextItems[idx] = merged;
        items.value = nextItems;
        summary.value = adjustSummaryAfterReplay(summary.value, prevStatus, merged.status);
      }
      lastReplayedDelivery.value = merged;
      if (typeof onReplaySuccess === "function") {
        onReplaySuccess(merged);
      }
      return merged;
    } catch (err) {
      if (!alive || ctrl.signal.aborted || seq !== replaySeq || err?.name === "AbortError") {
        return null;
      }
      error.value = err;
      return null;
    } finally {
      if (alive && seq === replaySeq) {
        if (replayAbortCtrl === ctrl) replayAbortCtrl = null;
        replayingId.value = "";
      }
    }
  }

  function resetDrawerState() {
    abortList();
    abortReplay();
    error.value = null;
    lastReplayedDelivery.value = null;
  }

  function dispose() {
    alive = false;
    resetDrawerState();
  }

  return {
    pageSize,
    clientIdFilter,
    statusFilter,
    page,
    items,
    total,
    summary,
    loading,
    replayingId,
    error,
    lastReplayedDelivery,
    canView,
    canReplay,
    canReplayRow,
    loadDeliveries,
    setFilters,
    changePage,
    replayRow,
    abortList,
    abortReplay,
    resetDrawerState,
    dispose,
  };
}

export function maskSandboxBearerKey(rawKey) {
  const clean = sanitizePoolApiKey(rawKey);
  if (!clean) return tt("Bearer pool_<请填入项目API_Key>", "Bearer pool_<your_project_api_key>");
  if (clean.length <= 12) return `Bearer ${clean.slice(0, 6)}***`;
  return `Bearer ${clean.slice(0, 9)}...${clean.slice(-4)}`;
}

export function usePoolSandboxController({
  simulateSandbox = simulatePoolSandbox,
  initialApiKey = "",
} = {}) {
  let alive = true;
  let runSeq = 0;
  let sandboxAbortCtrl = null;

  const cleanInitial = sanitizePoolApiKey(initialApiKey);
  const apiKey = ref(cleanInitial.startsWith("pool_") ? cleanInitial : "");
  const scenario = ref("lease");
  const running = ref(false);
  const error = ref(null);
  const result = ref(null);

  const requestPayload = computed(() => buildSandboxRequestPayload(scenario.value));

  const maskedAuthHeader = computed(() => maskSandboxBearerKey(apiKey.value));
  const requestPreviewJson = computed(() => JSON.stringify(requestPayload.value, null, 2));
  const responsePreviewJson = computed(() =>
    result.value ? JSON.stringify(result.value.raw ?? result.value.data, null, 2) : "",
  );

  function applyRecentKey(candidateKey, { onlyIfEmpty = false } = {}) {
    const clean = sanitizePoolApiKey(candidateKey);
    if (!clean.startsWith("pool_")) return false;
    if (onlyIfEmpty && sanitizePoolApiKey(apiKey.value)) return false;
    apiKey.value = clean;
    return true;
  }

  function abortSimulation() {
    runSeq += 1;
    if (sandboxAbortCtrl) {
      sandboxAbortCtrl.abort();
      sandboxAbortCtrl = null;
    }
    running.value = false;
  }

  async function runSimulation() {
    if (!alive || running.value) return null;
    if (sandboxAbortCtrl) {
      sandboxAbortCtrl.abort();
    }
    const ctrl = new AbortController();
    sandboxAbortCtrl = ctrl;
    const seq = ++runSeq;
    running.value = true;
    error.value = null;

    try {
      const res = await simulateSandbox(apiKey.value, requestPayload.value, {
        signal: ctrl.signal,
      });
      if (!alive || ctrl.signal.aborted || seq !== runSeq) {
        return null;
      }
      result.value = res;
      return res;
    } catch (err) {
      if (!alive || ctrl.signal.aborted || seq !== runSeq || err?.name === "AbortError") {
        return null;
      }
      error.value = err;
      return null;
    } finally {
      if (alive && seq === runSeq) {
        if (sandboxAbortCtrl === ctrl) sandboxAbortCtrl = null;
        running.value = false;
      }
    }
  }

  function resetSandboxSession() {
    abortSimulation();
    error.value = null;
  }

  function dispose() {
    alive = false;
    resetSandboxSession();
  }

  return {
    apiKey,
    scenario,
    running,
    error,
    result,
    requestPayload,
    maskedAuthHeader,
    requestPreviewJson,
    responsePreviewJson,
    applyRecentKey,
    runSimulation,
    abortSimulation,
    resetSandboxSession,
    dispose,
  };
}
