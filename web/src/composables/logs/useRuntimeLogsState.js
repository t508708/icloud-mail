import { computed, onMounted, reactive, ref, shallowRef, watch } from "vue";

import {
  getAccountPage,
  getAllRuntimeLogs,
  getAutoCreateLogRun,
  getRuntimeLogRun,
  getRuntimeLogs,
} from "../../api/admin.js";
import { tt } from "../../i18n/index.js";
import { RUNTIME_LOGS_SORT_KEYS, resolveSortQuery } from "../../utils/listSort.js";
import { ALL_PAGE_SIZE, DEFAULT_PAGE_SIZE, normalizePageSize } from "../../utils/pagination.js";
import { isRoutineProbeRuntimeLog, normalizeRuntimeLogLevel } from "../../utils/runtimeLogs.js";
import { useManagedPolling } from "../useManagedPolling.js";

const ACCOUNT_OPTION_LIMIT = 50;
const selectableLevels = new Set(["debug", "info", "warn", "error"]);

function sameLogPage(previous, next) {
  if (previous.length !== next.length) return false;
  if (!next.length) return true;
  const fields = Object.keys(next[0]).filter((key) => key !== "attributes");
  return next.every((row, index) => {
    const old = previous[index];
    for (const key of fields) {
      if (row[key] !== old[key]) return false;
    }
    const keys = Object.keys(row.attributes);
    const oldKeys = Object.keys(old.attributes);
    return (
      keys.length === oldKeys.length &&
      keys.every((key, i) => key === oldKeys[i] && row.attributes[key] === old.attributes[key])
    );
  });
}

function queryValue(value) {
  return String(Array.isArray(value) ? value[0] || "" : value || "").trim();
}

export function formatAccountIdentity(account) {
  if (account?.mailboxType === "custom") {
    const suffix = String(account?.emailSuffix || "").replace(/^@+/, "");
    if (suffix) return `@${suffix}`;
  }
  return account?.email || "";
}

export function useRuntimeLogsState({ embeddedRef, route, router }) {
  function routeFilterState() {
    const rawLevel = queryValue(route.query.level);
    const level = rawLevel ? normalizeRuntimeLogLevel(rawLevel) : "";
    const accountId = queryValue(route.query.account_id);
    return {
      level: selectableLevels.has(level) ? level : "",
      accountId: /^\d+$/.test(accountId) && Number(accountId) > 0 ? accountId : "",
      query: queryValue(route.query.query) || queryValue(route.query.request_id),
    };
  }

  const initialFilters = routeFilterState();
  const logs = shallowRef([]);
  const hideProbes = ref(true);
  const withoutProbes = computed(() => logs.value.filter((item) => !isRoutineProbeRuntimeLog(item)));
  const displayedLogs = computed(() => (hideProbes.value ? withoutProbes.value : logs.value));
  const accounts = ref([]);
  const filters = reactive({
    level: initialFilters.level,
    accountId: initialFilters.accountId,
  });
  const keywordDraft = ref(initialFilters.query);
  const appliedKeyword = ref(initialFilters.query);
  const loading = ref(false);
  const loadError = ref(null);
  const accountsLoading = ref(false);
  const accountsLoadError = ref(null);
  const currentPage = ref(1);
  const pageSize = ref(DEFAULT_PAGE_SIZE);
  const total = ref(0);
  const bufferCapacity = ref(0);
  const isRingBufferFull = ref(false);
  const sortBy = ref("");
  const sortOrder = ref("");
  const autoRefreshEnabled = ref(true);
  const detailVisible = ref(false);
  const selectedLog = ref(null);
  const detailFlowLogs = ref([]);
  const detailFlowLoading = ref(false);
  const detailFlowError = ref(null);

  let latestRequest = null;
  let latestRequestKey = "";
  let accountSearchTimer = null;

  const polling = useManagedPolling(() => loadLatestLogs({ silent: true }), {
    intervalMs: 5_000,
    onDeactivate: () => {
      logRequestGate.invalidate();
      listAbort.abort();
      latestRequest = null;
    },
  });
  const logRequestGate = polling.createGate();
  const detailRequestGate = polling.createGate();
  const accountLoadGate = polling.createGate();
  const listAbort = polling.createAbortSlot();
  const detailFlowAbort = polling.createAbortSlot();

  polling.onCleanup(() => {
    if (accountSearchTimer !== null) {
      clearTimeout(accountSearchTimer);
      accountSearchTimer = null;
    }
  });

  const currentFilterKey = computed(() =>
    [filters.level, filters.accountId, appliedKeyword.value, sortBy.value, sortOrder.value].join("\u0000"),
  );
  const hasActiveFilters = computed(() =>
    Boolean(filters.level || filters.accountId || keywordDraft.value.trim()),
  );
  const hasAppliedFilters = computed(() =>
    Boolean(filters.level || filters.accountId || appliedKeyword.value),
  );

  function currentLogRequestKey(
    filterKey = currentFilterKey.value,
    page = currentPage.value,
    size = pageSize.value,
  ) {
    return `${filterKey}\u0000${page}\u0000${size}`;
  }

  function accountLabel(accountId) {
    if (accountId === null || accountId === undefined || accountId === "") return "-";
    const account = accounts.value.find((item) => String(item.id) === String(accountId));
    return formatAccountIdentity(account) || tt("主号 #{id}", "Account #{id}", { id: accountId });
  }

  async function loadAccounts({ query = "" } = {}) {
    const normalizedQuery = String(query || "").trim();
    const ticket = accountLoadGate.begin(normalizedQuery);
    accountsLoading.value = true;
    accountsLoadError.value = null;
    try {
      const result = await getAccountPage({
        limit: ACCOUNT_OPTION_LIMIT,
        offset: 0,
        query: normalizedQuery,
      });
      if (!polling.isAlive() || !accountLoadGate.isCurrent(ticket, normalizedQuery)) return;
      const nextAccounts = Array.isArray(result?.items) ? result.items : [];
      const selected = accounts.value.find(
        (account) => String(account.id) === String(filters.accountId),
      );
      accounts.value =
        selected && !nextAccounts.some((account) => String(account.id) === String(selected.id))
          ? [selected, ...nextAccounts]
          : nextAccounts;
    } catch (error) {
      if (polling.isAlive() && accountLoadGate.isCurrent(ticket, normalizedQuery)) {
        accountsLoadError.value = error;
      }
    } finally {
      if (accountLoadGate.isCurrent(ticket, normalizedQuery)) accountsLoading.value = false;
    }
  }

  function searchAccounts(query) {
    if (accountSearchTimer !== null) clearTimeout(accountSearchTimer);
    accountSearchTimer = setTimeout(() => {
      accountSearchTimer = null;
      void loadAccounts({ query });
    }, query ? 220 : 0);
  }

  function currentRequestOptions(page = currentPage.value) {
    return {
      level: filters.level,
      query: appliedKeyword.value,
      accountId: filters.accountId,
      limit: pageSize.value,
      offset: (page - 1) * pageSize.value,
      ...resolveSortQuery({ sort: sortBy.value, order: sortOrder.value }, RUNTIME_LOGS_SORT_KEYS),
    };
  }

  function loadLatestLogs({ silent = false, force = false } = {}) {
    if (polling.isSuspended() || !polling.isAlive()) return Promise.resolve(false);
    const page = currentPage.value;
    const selectedPageSize = pageSize.value;
    const requestKey = currentLogRequestKey(currentFilterKey.value, page, selectedPageSize);
    if (!force && latestRequest && latestRequestKey === requestKey) return latestRequest;

    const ticket = logRequestGate.begin(requestKey);
    const abortController = listAbort.next();
    if (!silent) {
      loading.value = true;
      loadError.value = null;
    }

    const request = (async () => {
      try {
        const requestOptions = { ...currentRequestOptions(page), signal: abortController.signal };
        const result =
          selectedPageSize === ALL_PAGE_SIZE
            ? { items: await getAllRuntimeLogs(requestOptions) }
            : await getRuntimeLogs(requestOptions);
        if (!logRequestGate.isCurrent(ticket, currentLogRequestKey())) return false;

        const items = Array.isArray(result?.items) ? result.items : [];
        const reportedTotal = Number(result?.total);
        const allItems = selectedPageSize === ALL_PAGE_SIZE;
        const nextTotal = allItems
          ? items.length
          : Number.isFinite(reportedTotal)
            ? Math.max(0, reportedTotal)
            : (page - 1) * selectedPageSize + items.length + (result?.hasMore ? 1 : 0);
        const lastPage = allItems ? 1 : Math.max(1, Math.ceil(nextTotal / selectedPageSize));
        if (!allItems && page > lastPage) {
          currentPage.value = lastPage;
          logs.value = [];
          total.value = nextTotal;
          void loadLatestLogs({ force: true });
          return false;
        }
        if (!sameLogPage(logs.value, items)) logs.value = items;
        total.value = nextTotal;
        if (Number(result?.bufferCapacity) > 0) bufferCapacity.value = Number(result.bufferCapacity);
        if (typeof result?.isRingBufferFull === "boolean") {
          isRingBufferFull.value = result.isRingBufferFull;
        }
        loadError.value = null;
        return true;
      } catch (error) {
        if (error?.name !== "AbortError" && logRequestGate.isCurrent(ticket, currentLogRequestKey())) {
          loadError.value = error;
        }
        return false;
      } finally {
        if (latestRequest === request) {
          latestRequest = null;
          latestRequestKey = "";
        }
        if (
          listAbort.isCurrent(abortController) &&
          logRequestGate.isCurrent(ticket, currentLogRequestKey())
        ) {
          loading.value = false;
        }
        listAbort.release(abortController);
      }
    })();

    latestRequest = request;
    latestRequestKey = requestKey;
    return request;
  }

  function updateRouteQuery() {
    const query = {};
    const isRecords = embeddedRef.value || route.name === "records";
    if (isRecords) query.tab = "runtime";
    if (filters.level) query.level = filters.level;
    if (filters.accountId) query.account_id = filters.accountId;
    if (appliedKeyword.value) query.query = appliedKeyword.value;
    void router.replace({ name: isRecords ? "records" : "logs", query });
  }

  function reloadForFilters({ updateRoute = true } = {}) {
    logRequestGate.invalidate();
    currentPage.value = 1;
    logs.value = [];
    total.value = 0;
    loadError.value = null;
    if (updateRoute) updateRouteQuery();
    void loadLatestLogs({ force: true });
  }

  function refreshLatestLogs() {
    return loadLatestLogs({ force: true });
  }

  function handleSortChange(payload = {}) {
    const resolved = resolveSortQuery(payload, RUNTIME_LOGS_SORT_KEYS);
    const nextSort = resolved.sort || "";
    const nextOrder = nextSort ? resolved.order : "";
    if (nextSort === sortBy.value && nextOrder === sortOrder.value && currentPage.value === 1) return;
    sortBy.value = nextSort;
    sortOrder.value = nextOrder;
    currentPage.value = 1;
    loadError.value = null;
    logRequestGate.invalidate();
    void loadLatestLogs({ force: true });
  }

  function handlePageChange(page) {
    if (pageSize.value === ALL_PAGE_SIZE) return;
    const nextPage = Math.max(1, Number(page) || 1);
    if (nextPage === currentPage.value) return;
    if (nextPage > 1 && autoRefreshEnabled.value) autoRefreshEnabled.value = false;
    currentPage.value = nextPage;
    logs.value = [];
    total.value = 0;
    loadError.value = null;
    void loadLatestLogs({ force: true });
  }

  function handlePageSizeChange(value) {
    const nextPageSize = normalizePageSize(value);
    if (nextPageSize === pageSize.value) return;
    pageSize.value = nextPageSize;
    currentPage.value = 1;
    logs.value = [];
    total.value = 0;
    loadError.value = null;
    logRequestGate.invalidate();
    void loadLatestLogs({ force: true });
  }

  function applyFilters() {
    appliedKeyword.value = keywordDraft.value.trim();
    reloadForFilters();
  }

  function resetFilters() {
    filters.level = "";
    filters.accountId = "";
    keywordDraft.value = "";
    appliedKeyword.value = "";
    reloadForFilters();
  }

  function logFlowKey(log) {
    const autoCreateRunId = String(log?.autoCreateRunId || "").trim();
    if (autoCreateRunId) return `auto-create:${autoCreateRunId}`;
    const syncRunId = String(log?.syncRunId || "").trim();
    return syncRunId ? `sync:${syncRunId}` : "";
  }

  async function loadSelectedLogFlow() {
    const log = selectedLog.value;
    const autoCreateRunId = String(log?.autoCreateRunId || "").trim();
    const syncRunId = String(log?.syncRunId || "").trim();
    const flowKey = logFlowKey(log);
    if (!flowKey || !detailVisible.value) return;

    const ctrl = detailFlowAbort.next();
    const ticket = detailRequestGate.begin(flowKey);
    detailFlowLoading.value = true;
    detailFlowError.value = null;

    try {
      const nextLogs = autoCreateRunId
        ? await getAutoCreateLogRun(autoCreateRunId, { accountId: log.accountId, signal: ctrl.signal })
        : await getRuntimeLogRun(syncRunId, { accountId: log.accountId, signal: ctrl.signal });
      if (detailRequestGate.isCurrent(ticket, logFlowKey(selectedLog.value)) && detailVisible.value) {
        detailFlowLogs.value = nextLogs;
      }
    } catch (error) {
      if (
        error?.name !== "AbortError" &&
        detailRequestGate.isCurrent(ticket, logFlowKey(selectedLog.value)) &&
        detailVisible.value
      ) {
        detailFlowError.value = error;
      }
    } finally {
      if (detailRequestGate.isCurrent(ticket, logFlowKey(selectedLog.value))) {
        detailFlowLoading.value = false;
      }
      detailFlowAbort.release(ctrl);
    }
  }

  function openLogDetail(log) {
    detailFlowAbort.abort();
    detailRequestGate.invalidate();
    selectedLog.value = log;
    detailFlowLogs.value = [];
    detailFlowError.value = null;
    detailFlowLoading.value = Boolean(logFlowKey(log));
    detailVisible.value = true;
    if (logFlowKey(log)) void loadSelectedLogFlow();
  }

  watch(autoRefreshEnabled, (enabled) => {
    if (enabled && !polling.isSuspended()) {
      logRequestGate.invalidate();
      void loadLatestLogs({ force: true });
      void polling.start({ immediate: false });
    } else {
      polling.stop();
    }
  });

  watch(detailVisible, (visible) => {
    if (visible) return;
    detailFlowAbort.abort();
    detailRequestGate.invalidate();
    detailFlowLoading.value = false;
  });

  function syncRouteFilters() {
    if (polling.isSuspended() || (embeddedRef.value && route.name !== "records")) return;
    const next = routeFilterState();
    if (
      next.level === filters.level &&
      next.accountId === filters.accountId &&
      next.query === appliedKeyword.value
    ) {
      return;
    }
    filters.level = next.level;
    filters.accountId = next.accountId;
    keywordDraft.value = next.query;
    appliedKeyword.value = next.query;
    reloadForFilters({ updateRoute: false });
  }

  watch(
    () => [route.query.level, route.query.account_id, route.query.query, route.query.request_id],
    syncRouteFilters,
  );

  function resumeLogs() {
    if (!polling.isSuspended()) return;
    polling.setSuspended(false);
    syncRouteFilters();
    if (!latestRequest) void loadLatestLogs({ silent: true });
    if (autoRefreshEnabled.value) void polling.start({ immediate: false });
  }

  onMounted(() => {
    void loadAccounts();
    void loadLatestLogs({ force: true });
    if (autoRefreshEnabled.value) void polling.start({ immediate: false });
  });

  return {
    logs,
    hideProbes,
    displayedLogs,
    accounts,
    filters,
    keywordDraft,
    loading,
    loadError,
    accountsLoading,
    accountsLoadError,
    currentPage,
    pageSize,
    total,
    bufferCapacity,
    isRingBufferFull,
    sortBy,
    sortOrder,
    autoRefreshEnabled,
    detailVisible,
    selectedLog,
    detailFlowLogs,
    detailFlowLoading,
    detailFlowError,
    hasActiveFilters,
    hasAppliedFilters,
    accountLabel,
    searchAccounts,
    refreshLatestLogs,
    resumeLogs,
    handleSortChange,
    handlePageChange,
    handlePageSizeChange,
    applyFilters,
    resetFilters,
    loadSelectedLogFlow,
    openLogDetail,
  };
}
