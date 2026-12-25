import { tt } from "../../i18n/index.js";
import { ElMessage } from "element-plus";
import {
  computed,
  getCurrentInstance,
  onActivated,
  onBeforeUnmount,
  onDeactivated,
  ref,
  shallowRef,
  watch,
} from "vue";

import {
  controlBatchJob as defaultControlBatchJob,
  createBatchJob as defaultCreateBatchJob,
  getBatchJob as defaultGetBatchJob,
  getKeyRotationStatus as defaultGetKeyRotationStatus,
  getLatestAliasDeletionJob as defaultGetLatestAliasDeletionJob,
  getSystemMetrics as defaultGetSystemMetrics,
  listBatchJobs as defaultListBatchJobs,
} from "../../api/admin.js";
import { useAuth } from "../../stores/auth.js";
import {
  setBatchCenterCounts as defaultSetBatchCenterCounts,
  triggerBatchFlight as defaultTriggerBatchFlight,
} from "../../stores/batchCenter.js";
import { createActionLock, createLatestRequestGate } from "../../utils/asyncState.js";
import { TASKS_SORT_KEYS, resolveSortQuery } from "../../utils/listSort.js";
import { createLiveRefresh } from "../../utils/liveRefresh.js";

export const TASKS_PAGE_SIZE_OPTIONS = [20, 50, 100, 200];
export const TASK_ITEMS_PAGE_SIZE_OPTIONS = [20, 50, 100, 200];

function clampBatchLimit(raw, fallback = 50) {
  const num = Math.trunc(Number(raw));
  if (!Number.isFinite(num) || num < 1) return fallback;
  return Math.min(200, num);
}

function toNonNegInt(val) {
  const n = Number(val);
  return Number.isFinite(n) && n > 0 ? Math.trunc(n) : 0;
}

export function summarizeBackgroundRuntime(metrics) {
  if (!metrics || typeof metrics !== "object") {
    return {
      hasMetrics: false,
      hasSplitSchedule: false,
      syncWorkersActive: 0,
      syncReadyChannels: 0,
      syncReuseRatePct: null,
      autoCreateReadyAccounts: 0,
      autoCreateRunning: 0,
      autoCreatePending: 0,
      webhookAndMailPending: 0,
      apsConnected: 0,
      openCircuits: 0,
      daemonRunning: 0,
      daemonPending: 0,
      daemonDuePending: 0,
      daemonScheduledPeriodic: 0,
      daemonFailed: 0,
      imapTotalAcquires: null,
    };
  }
  const mailCap = metrics.capabilities?.mail_receiver || {};
  const plusCap = metrics.capabilities?.icloud_plus || {};
  const jobsByType = metrics.jobs_by_type || {};
  const plusJobs = jobsByType.plus_snapshot || {};
  const bizJobs = jobsByType.business_snapshot || {};
  const rawReuse = metrics.mail_sync?.conn_reuse_hit_rate_pct;
  const syncReuseRatePct =
    rawReuse != null && Number.isFinite(Number(rawReuse))
      ? Math.max(0, Math.min(100, Math.round(Number(rawReuse))))
      : null;
  const webhookPending = toNonNegInt(
    metrics.webhooks?.pending ??
      metrics.webhook_queue?.pending ??
      metrics.webhook_deliveries?.pending,
  );
  const unattributedPending = toNonNegInt(metrics.unattributed_pending);
  const rawAcquires = metrics.mail_sync?.total_acquires;
  const imapTotalAcquires =
    rawAcquires != null && Number.isFinite(Number(rawAcquires))
      ? toNonNegInt(rawAcquires)
      : null;
  const daemonPending = toNonNegInt(metrics.jobs?.pending);
  const hasSplitSchedule =
    metrics.jobs?.queued_due != null || metrics.jobs?.scheduled_periodic != null;
  const daemonDuePending = hasSplitSchedule
    ? toNonNegInt(metrics.jobs?.queued_due)
    : daemonPending;
  const daemonScheduledPeriodic = hasSplitSchedule
    ? toNonNegInt(metrics.jobs?.scheduled_periodic)
    : 0;

  return {
    hasMetrics: true,
    hasSplitSchedule,
    syncWorkersActive:
      toNonNegInt(mailCap.refreshing) + toNonNegInt(metrics.mail_sync?.active_workers),
    syncReadyChannels: toNonNegInt(mailCap.ready),
    syncReuseRatePct,
    imapTotalAcquires,
    autoCreateReadyAccounts: toNonNegInt(plusCap.ready),
    autoCreateRunning:
      toNonNegInt(plusJobs.running) + toNonNegInt(bizJobs.running) + toNonNegInt(plusCap.refreshing),
    autoCreatePending: toNonNegInt(plusJobs.pending) + toNonNegInt(bizJobs.pending),
    webhookAndMailPending: webhookPending + unattributedPending,
    apsConnected: toNonNegInt(metrics.aps?.connected ?? metrics.aps?.connections?.connected),
    openCircuits: toNonNegInt(metrics.egress_open_circuits),
    daemonRunning: toNonNegInt(metrics.jobs?.running),
    daemonPending,
    daemonDuePending,
    daemonScheduledPeriodic,
    daemonFailed: toNonNegInt(metrics.jobs?.failed),
  };
}

export function useTasksCenterState(options = {}) {
  const auth = options.auth || useAuth();
  const routeJobIdGetter = options.routeJobIdGetter || (() => 0);
  const onClearRouteJobId = options.onClearRouteJobId || (() => {});

  const api = {
    listBatchJobs: defaultListBatchJobs,
    getBatchJob: defaultGetBatchJob,
    controlBatchJob: defaultControlBatchJob,
    createBatchJob: defaultCreateBatchJob,
    getLatestAliasDeletionJob: defaultGetLatestAliasDeletionJob,
    getKeyRotationStatus: defaultGetKeyRotationStatus,
    getSystemMetrics: defaultGetSystemMetrics,
    ...(options.api || {}),
  };

  const notifySuccess =
    options.notifySuccess || ((msg) => ElMessage.success(msg));
  const syncBatchCounts =
    options.setBatchCenterCounts || defaultSetBatchCenterCounts;

  let isAlive = true;
  let writeOpGeneration = 0;

  const loading = ref(false);
  const error = ref(null);
  const statusFilter = ref("");

  const jobs = shallowRef([]);
  const jobsTotal = ref(0);
  const jobsPage = ref(1);
  const jobsPageSize = ref(clampBatchLimit(options.initialJobsPageSize, 50));
  const jobsSortBy = ref("");
  const jobsSortOrder = ref("");
  const pinnedJob = ref(null);

  const activeBatchCount = ref(0);
  const deadLetterCount = ref(0);
  const actingJobId = ref(null);
  const submittingJob = ref(false);

  const expandedJobId = ref(null);
  const deadLetterOnly = ref(false);
  const jobItems = shallowRef([]);
  const itemsTotal = ref(0);
  const itemsPage = ref(1);
  const itemsPageSize = ref(clampBatchLimit(options.initialItemsPageSize, 50));
  const itemsLoading = ref(false);

  const latestDeletionJob = ref(null);
  const keyRotation = ref(null);
  const metrics = shallowRef(null);

  const loadGate = createLatestRequestGate();
  const itemsGate = createLatestRequestGate();
  const pinGate = createLatestRequestGate();
  const actionLock = createActionLock();

  const jobsOffset = computed(
    () => Math.max(0, (jobsPage.value - 1) * jobsPageSize.value),
  );
  const itemsOffset = computed(
    () => Math.max(0, (itemsPage.value - 1) * itemsPageSize.value),
  );

  const routeJobIdOverride = ref(0);
  function readRawRouteJobId() {
    const raw = Number(routeJobIdGetter());
    return Number.isInteger(raw) && raw > 0 ? raw : 0;
  }
  function syncRouteJobId() {
    const latest = readRawRouteJobId();
    if (routeJobIdOverride.value !== latest) {
      routeJobIdOverride.value = latest;
    }
    return latest;
  }

  const highlightedJobId = computed(() => {
    const fromGetter = readRawRouteJobId();
    const fromSync = routeJobIdOverride.value;
    return fromGetter || fromSync || 0;
  });

  const targetPinnedJobId = computed(
    () => highlightedJobId.value || Number(expandedJobId.value) || 0,
  );

  const isJobInCurrentPage = (jobId) => {
    const target = Number(jobId);
    if (!target) return false;
    return jobs.value.some((item) => Number(item?.id) === target);
  };

  const visibleJobs = computed(() => {
    const pin = pinnedJob.value;
    const targetId = targetPinnedJobId.value;
    if (
      pin &&
      Number(pin.id) > 0 &&
      Number(pin.id) === targetId &&
      !isJobInCurrentPage(pin.id)
    ) {
      return [{ ...pin, _pinnedCrossPage: true }, ...jobs.value];
    }
    return jobs.value;
  });

  const jobsRangeStart = computed(() =>
    jobsTotal.value === 0 ? 0 : Math.min(jobsTotal.value, jobsOffset.value + 1),
  );
  const jobsRangeEnd = computed(() =>
    Math.min(jobsTotal.value, jobsOffset.value + jobs.value.length),
  );
  const itemsRangeStart = computed(() =>
    itemsTotal.value === 0 ? 0 : Math.min(itemsTotal.value, itemsOffset.value + 1),
  );
  const itemsRangeEnd = computed(() =>
    Math.min(itemsTotal.value, itemsOffset.value + jobItems.value.length),
  );

  function canGlobalPerm(perm) {
    return Boolean(
      auth.can?.(perm) &&
        (typeof auth.canAccount !== "function" || auth.canAccount(0, perm)),
    );
  }

  function canControlJob(job) {
    if (typeof job?.can_control === "boolean") return job.can_control;
    const kind = String(job?.kind || "").trim();
    if (kind === "alias_create" || kind === "alias_delete") {
      return Boolean(auth.canAnyAccount ? auth.canAnyAccount("write_hme_family") : auth.can?.("write_hme_family"));
    }
    if (kind === "account_sync" || kind === "mail_sync" || kind === "account_doctor") {
      return Boolean(auth.canAnyAccount ? auth.canAnyAccount("manage_account") : auth.can?.("manage_account"));
    }
    if (kind === "pool_enroll") {
      return Boolean(auth.canAnyAccount ? auth.canAnyAccount("manage_pool") : auth.can?.("manage_pool"));
    }
    if (kind === "key_reencrypt") {
      return canGlobalPerm("manage_keys");
    }
    return false;
  }

  async function fetchPinnedJobOnly(jobId) {
    const normalizedId = Number(jobId);
    if (!isAlive || !normalizedId || isJobInCurrentPage(normalizedId)) return;
    const reqKey = `pin:${normalizedId}`;
    const ticket = pinGate.begin(reqKey);
    try {
      const res = await api.getBatchJob(normalizedId, { limit: 1, offset: 0 });
      if (!isAlive || !pinGate.isCurrent(ticket, reqKey)) return;
      if (res?.job && Number(res.job.id) === normalizedId) {
        pinnedJob.value = res.job;
      }
    } catch (err) {
      if (!isAlive || !pinGate.isCurrent(ticket, reqKey)) return;
      if (err?.status === 404) {
        if (Number(pinnedJob.value?.id) === normalizedId) {
          pinnedJob.value = null;
        }
      } else {
        error.value = err;
      }
    }
  }

  async function loadJobItems(jobId) {
    const normalizedId = Number(jobId);
    if (!isAlive || !normalizedId) return;
    const limit = clampBatchLimit(itemsPageSize.value, 50);
    const offset = itemsOffset.value;
    const key = `${normalizedId}:${deadLetterOnly.value ? "dead" : "all"}:${limit}:${offset}`;
    const ticket = itemsGate.begin(key);
    itemsLoading.value = true;
    try {
      const res = await api.getBatchJob(normalizedId, {
        itemStatus: deadLetterOnly.value ? "dead_letter" : "",
        limit,
        offset,
      });
      if (
        !isAlive ||
        !itemsGate.isCurrent(ticket, key) ||
        Number(expandedJobId.value) !== normalizedId
      ) {
        return;
      }
      if (res?.job && Number(res.job.id) === normalizedId) {
        pinnedJob.value = res.job;
        const idx = jobs.value.findIndex((j) => Number(j?.id) === normalizedId);
        if (idx >= 0) {
          const next = [...jobs.value];
          next[idx] = { ...next[idx], ...res.job };
          jobs.value = next;
        }
      }
      const nextItems = Array.isArray(res?.items) ? res.items : [];
      const nextTotal = Number(res?.item_pagination?.total ?? nextItems.length) || 0;
      if (offset > 0 && offset >= nextTotal && nextTotal > 0) {
        itemsPage.value = Math.max(1, Math.ceil(nextTotal / limit));
        void loadJobItems(normalizedId);
        return;
      }
      jobItems.value = nextItems;
      itemsTotal.value = nextTotal;
    } catch (err) {
      if (!isAlive || !itemsGate.isCurrent(ticket, key)) return;
      if (err?.status === 404 && Number(pinnedJob.value?.id) === normalizedId) {
        pinnedJob.value = null;
      }
      error.value = err;
    } finally {
      if (isAlive && itemsGate.isCurrent(ticket, key)) {
        itemsLoading.value = false;
      }
    }
  }

  function toggleJobItems(jobId) {
    const normalizedId = Number(jobId);
    if (Number(expandedJobId.value) === normalizedId) {
      itemsGate.invalidate();
      expandedJobId.value = null;
      jobItems.value = [];
      itemsTotal.value = 0;
      itemsPage.value = 1;
      if (highlightedJobId.value !== normalizedId) {
        pinnedJob.value = null;
      }
      return;
    }
    expandedJobId.value = normalizedId;
    itemsPage.value = 1;
    void loadJobItems(normalizedId);
  }

  function reloadExpandedItems({ resetPage = true } = {}) {
    if (resetPage) itemsPage.value = 1;
    if (expandedJobId.value) void loadJobItems(expandedJobId.value);
  }

  function setJobsPage(nextPage) {
    const safePage = Math.max(1, Math.trunc(Number(nextPage) || 1));
    if (safePage === jobsPage.value) return;
    jobsPage.value = safePage;
    void loadAll();
  }

  function setJobsPageSize(nextSize) {
    const safeSize = clampBatchLimit(nextSize, 50);
    if (safeSize === jobsPageSize.value && jobsPage.value === 1) return;
    jobsPageSize.value = safeSize;
    jobsPage.value = 1;
    void loadAll();
  }

  function setItemsPage(nextPage) {
    const safePage = Math.max(1, Math.trunc(Number(nextPage) || 1));
    if (safePage === itemsPage.value) return;
    itemsPage.value = safePage;
    if (expandedJobId.value) void loadJobItems(expandedJobId.value);
  }

  function setItemsPageSize(nextSize) {
    const safeSize = clampBatchLimit(nextSize, 50);
    if (safeSize === itemsPageSize.value && itemsPage.value === 1) return;
    itemsPageSize.value = safeSize;
    itemsPage.value = 1;
    if (expandedJobId.value) void loadJobItems(expandedJobId.value);
  }

  function applyStatusFilter(val) {
    statusFilter.value = String(val ?? "");
    jobsPage.value = 1;
    void loadAll();
  }

  function setJobsSort(payload = {}) {
    const resolved = resolveSortQuery(payload, TASKS_SORT_KEYS);
    const nextSort = resolved.sort || "";
    const nextOrder = nextSort ? resolved.order : "";
    if (nextSort === jobsSortBy.value && nextOrder === jobsSortOrder.value && jobsPage.value === 1) {
      return;
    }
    jobsSortBy.value = nextSort;
    jobsSortOrder.value = nextOrder;
    jobsPage.value = 1;
    void loadAll();
  }

  function clearJobFocus() {
    const prevFocus = highlightedJobId.value;
    routeJobIdOverride.value = 0;
    if (prevFocus && Number(expandedJobId.value) === prevFocus && !isJobInCurrentPage(prevFocus)) {
      expandedJobId.value = null;
      jobItems.value = [];
      itemsTotal.value = 0;
      itemsPage.value = 1;
    }
    if (prevFocus && Number(expandedJobId.value) !== prevFocus) {
      pinnedJob.value = null;
    }
    onClearRouteJobId();
  }

  async function runJobAction(jobId, action) {
    if (!isAlive || !actionLock.acquire()) return false;
    const opGen = ++writeOpGeneration;
    actingJobId.value = jobId;
    error.value = null;
    try {
      await api.controlBatchJob(jobId, action, auth.state?.csrfToken || "");
      if (!isAlive || opGen !== writeOpGeneration) return false;
      notifySuccess(tt("任务控制指令已生效", "Job action applied"));
      await loadAll();
      return true;
    } catch (err) {
      if (!isAlive || opGen !== writeOpGeneration) return false;
      error.value = err;
      return false;
    } finally {
      actionLock.release();
      if (isAlive && opGen === writeOpGeneration) {
        actingJobId.value = null;
      }
    }
  }

  async function submitCreateJob(payload) {
    if (!isAlive || !actionLock.acquire("create")) return null;
    const opGen = ++writeOpGeneration;
    submittingJob.value = true;
    error.value = null;
    try {
      const res = await api.createBatchJob(payload, auth.state?.csrfToken || "");
      if (!isAlive || opGen !== writeOpGeneration) return null;
      notifySuccess(
        res?.reused
          ? tt("幂等命中已有批量任务", "Reused existing batch job")
          : tt("已投递分片批量任务", "Batch job queued"),
      );
      const count = Array.isArray(payload?.alias_ids)
        ? payload.alias_ids.length
        : Array.isArray(payload?.account_ids)
          ? payload.account_ids.length
          : 1;
      (options.triggerBatchFlight || defaultTriggerBatchFlight)({
        kind: payload?.kind || "batch",
        count: Math.max(1, count),
      });
      jobsPage.value = 1;
      if (res?.job?.id) {
        expandedJobId.value = res.job.id;
        pinnedJob.value = res.job;
        itemsPage.value = 1;
      }
      await loadAll();
      return res;
    } catch (err) {
      if (!isAlive || opGen !== writeOpGeneration) return null;
      error.value = err;
      return null;
    } finally {
      actionLock.release("create");
      if (isAlive && opGen === writeOpGeneration) {
        submittingJob.value = false;
      }
    }
  }

  async function loadAll({ silent = false } = {}) {
    if (!isAlive) return;
    syncRouteJobId();
    const limit = clampBatchLimit(jobsPageSize.value, 50);
    const offset = jobsOffset.value;
    const sortQuery = resolveSortQuery(
      { sort: jobsSortBy.value, order: jobsSortOrder.value },
      TASKS_SORT_KEYS,
    );
    const reqKey = `tasks:${statusFilter.value}:${limit}:${offset}:${sortQuery.sort || ""}:${sortQuery.order || ""}`;
    const ticket = loadGate.begin(reqKey);
    if (!silent) {
      loading.value = true;
      error.value = null;
    }

    const canDeletion = Boolean(
      auth.canAnyAccount ? auth.canAnyAccount("write_hme_family") : auth.can?.("write_hme_family"),
    );
    const canRotation = canGlobalPerm("manage_keys");
    const canMetrics = canGlobalPerm("view");

    const isRetryableError = (settled) =>
      settled.status === "rejected" &&
      Number(settled.reason?.status || 0) !== 403 &&
      settled.reason?.name !== "AbortError";

    try {
      const [batchRes, delRes, rotRes, metRes] = await Promise.allSettled([
        api.listBatchJobs({ status: statusFilter.value, limit, offset, ...sortQuery }),
        canDeletion ? api.getLatestAliasDeletionJob() : Promise.resolve(null),
        canRotation ? api.getKeyRotationStatus() : Promise.resolve(null),
        canMetrics ? api.getSystemMetrics() : Promise.resolve(null),
      ]);
      if (!isAlive || !loadGate.isCurrent(ticket, reqKey)) return true;

      let hadFailure = false;
      if (batchRes.status === "fulfilled") {
        const val = batchRes.value || {};
        const nextJobs = Array.isArray(val.items) ? val.items : [];
        const nextTotal = Number(val.pagination?.total ?? nextJobs.length) || 0;
        if (offset > 0 && offset >= nextTotal && nextTotal > 0) {
          jobsPage.value = Math.max(1, Math.ceil(nextTotal / limit));
          return loadAll({ silent });
        }
        jobs.value = nextJobs;
        jobsTotal.value = nextTotal;
        activeBatchCount.value = Math.max(0, Number(val.active_count) || 0);
        deadLetterCount.value = Math.max(0, Number(val.dead_letter_count) || 0);
        syncBatchCounts({
          activeCount: activeBatchCount.value,
          deadLetterCount: deadLetterCount.value,
        });
      } else {
        if (isRetryableError(batchRes)) {
          hadFailure = true;
        }
        if (!silent && batchRes.reason?.status !== 403) {
          error.value = batchRes.reason;
        }
      }

      if (delRes.status === "fulfilled" && delRes.value?.jobId) {
        latestDeletionJob.value = delRes.value;
      } else if (canDeletion && isRetryableError(delRes)) {
        hadFailure = true;
      }
      if (rotRes.status === "fulfilled" && rotRes.value) {
        keyRotation.value = rotRes.value;
      } else if (canRotation && isRetryableError(rotRes)) {
        hadFailure = true;
      }
      if (metRes.status === "fulfilled" && metRes.value) {
        metrics.value = metRes.value;
      } else if (canMetrics && isRetryableError(metRes)) {
        hadFailure = true;
      }

      const focusId = highlightedJobId.value;
      if (focusId > 0 && Number(expandedJobId.value) !== focusId) {
        expandedJobId.value = focusId;
        itemsPage.value = 1;
        await loadJobItems(focusId);
      } else if (expandedJobId.value) {
        await loadJobItems(expandedJobId.value);
      } else if (focusId > 0 && !isJobInCurrentPage(focusId)) {
        await fetchPinnedJobOnly(focusId);
      }
      return !hadFailure;
    } finally {
      if (isAlive && loadGate.isCurrent(ticket, reqKey)) {
        loading.value = false;
      }
    }
  }

  const liveRefresh = createLiveRefresh(() => loadAll({ silent: true }), {
    intervalMs: options.refreshIntervalMs ?? 6_000,
  });

  const stopFocusWatch = watch(highlightedJobId, (jobId, prevId) => {
    if (!isAlive) return;
    if (jobId > 0) {
      expandedJobId.value = jobId;
      itemsPage.value = 1;
      void loadJobItems(jobId);
    } else if (prevId > 0 && Number(expandedJobId.value) !== prevId) {
      pinnedJob.value = null;
    }
  });

  let resumePollingOnActivate = false;

  function deactivatePolling() {
    resumePollingOnActivate = resumePollingOnActivate || liveRefresh.isRunning();
    liveRefresh.stop();
  }

  function activatePolling({ immediate = false } = {}) {
    if (!isAlive) return;
    if (resumePollingOnActivate) {
      resumePollingOnActivate = false;
      void liveRefresh.start({ immediate });
    }
  }

  function dispose() {
    if (!isAlive) return;
    isAlive = false;
    resumePollingOnActivate = false;
    writeOpGeneration += 1;
    stopFocusWatch();
    liveRefresh.stop();
    loadGate.deactivate();
    itemsGate.deactivate();
    pinGate.deactivate();
  }

  if (getCurrentInstance()) {
    onDeactivated(() => {
      resumePollingOnActivate = resumePollingOnActivate || liveRefresh.isRunning();
      liveRefresh.stop();
    });
    onActivated(() => {
      activatePolling({ immediate: false });
    });
    onBeforeUnmount(dispose);
  }

  return {
    loading,
    error,
    statusFilter,
    jobs,
    visibleJobs,
    pinnedJob,
    jobsTotal,
    jobsPage,
    jobsPageSize,
    jobsSortBy,
    jobsSortOrder,
    jobsOffset,
    jobsRangeStart,
    jobsRangeEnd,
    activeBatchCount,
    deadLetterCount,
    actingJobId,
    submittingJob,
    expandedJobId,
    deadLetterOnly,
    jobItems,
    itemsTotal,
    itemsPage,
    itemsPageSize,
    itemsOffset,
    itemsRangeStart,
    itemsRangeEnd,
    itemsLoading,
    latestDeletionJob,
    keyRotation,
    metrics,
    highlightedJobId,
    liveRefresh,
    canControlJob,
    loadAll,
    loadJobItems,
    toggleJobItems,
    reloadExpandedItems,
    setJobsPage,
    setJobsPageSize,
    setItemsPage,
    setItemsPageSize,
    setJobsSort,
    applyStatusFilter,
    clearJobFocus,
    runJobAction,
    submitCreateJob,
    deactivatePolling,
    activatePolling,
    dispose,
  };
}
