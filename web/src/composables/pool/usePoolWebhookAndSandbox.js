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
import { useAbortableSlot } from "../useAsyncAction.js";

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

function summaryFieldForStatus(status) {
  if (status === "dead_letter") return "deadLetter";
  if (status === "failed" || status === "delivered") return status;
  return "pending";
}

function adjustSummaryAfterReplay(summary, previousStatus, nextStatus) {
  if (!summary || previousStatus === nextStatus) return summary;
  const next = { ...summary };
  const prevField = summaryFieldForStatus(previousStatus);
  const nextField = summaryFieldForStatus(nextStatus);
  next[prevField] = Math.max(0, (Number(next[prevField]) || 0) - 1);
  next[nextField] = (Number(next[nextField]) || 0) + 1;
  next.dead_letter = next.deadLetter;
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
  const isAlive = () => alive;

  const clientIdFilter = ref("");
  const statusFilter = ref("");
  const page = ref(1);
  const items = ref([]);
  const total = ref(0);
  const summary = ref(createEmptySummary());
  const error = ref(null);
  const lastReplayedDelivery = ref(null);

  const listSlot = useAbortableSlot({ isAlive, errorRef: error });
  const replaySlot = useAbortableSlot({
    isAlive,
    errorRef: error,
    idleValue: "",
    rejectWhenBusy: true,
  });
  const loading = listSlot.loading;
  const replayingId = replaySlot.loading;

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

  function loadDeliveries() {
    if (!canView.value) return Promise.resolve(undefined);
    return listSlot.run(async ({ signal, isCurrent }) => {
      const res = await fetchDeliveries(
        {
          client_id: clientIdFilter.value,
          status: statusFilter.value,
          limit: pageSize,
          offset: (page.value - 1) * pageSize,
        },
        { signal },
      );
      if (!isCurrent()) return undefined;
      items.value = Array.isArray(res?.items) ? res.items : [];
      total.value = Number(res?.total) || 0;
      summary.value = res?.summary || createEmptySummary();
      return res;
    });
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
    page.value = Math.max(1, Math.trunc(Number(nextPage) || 1));
    return loadDeliveries();
  }

  function replayRow(row) {
    if (!canReplayRow(row)) return Promise.resolve(null);
    const targetId = String(row.id);
    return replaySlot.run(
      async ({ signal, isCurrent }) => {
        const updated = await replayDelivery(row.id, {
          csrfToken: auth?.state?.csrfToken || "",
          signal,
        });
        if (!isCurrent()) return null;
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
      },
      { busy: targetId, fallbackValue: null },
    );
  }

  function resetDrawerState() {
    listSlot.abort();
    replaySlot.abort();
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
    abortList: listSlot.abort,
    abortReplay: replaySlot.abort,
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
  const cleanInitial = sanitizePoolApiKey(initialApiKey);
  const apiKey = ref(cleanInitial.startsWith("pool_") ? cleanInitial : "");
  const scenario = ref("lease");
  const error = ref(null);
  const result = ref(null);

  const runSlot = useAbortableSlot({
    isAlive: () => alive,
    errorRef: error,
    rejectWhenBusy: true,
  });
  const running = runSlot.loading;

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

  function runSimulation() {
    return runSlot.run(
      async ({ signal, isCurrent }) => {
        const res = await simulateSandbox(apiKey.value, requestPayload.value, { signal });
        if (!isCurrent()) return null;
        result.value = res;
        return res;
      },
      { fallbackValue: null },
    );
  }

  function resetSandboxSession() {
    runSlot.abort();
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
    abortSimulation: runSlot.abort,
    resetSandboxSession,
    dispose,
  };
}
