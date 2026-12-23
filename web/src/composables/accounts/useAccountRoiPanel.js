import { computed, ref, watch } from "vue";
import {
  computeAccountRoiDispositionCounts,
  filterAndSortAccountRoiItems,
  normalizeAccountRoiPayload,
  normalizeRoiDispositionFilter,
  normalizeRoiRoleFilter,
  normalizeRoiSortKey,
  resolveNextRoiDisposition,
} from "../../utils/accountRoi.js";
import { tt } from "../../i18n/index.js";
import { createLatestRequestGate } from "../../utils/asyncState.js";

export const ROI_DISPOSITION_PILLS = Object.freeze([
  { get label() { return tt("全部资产", "All"); }, value: "all" },
  { get label() { return tt("异常待修", "Needs Fix"); }, value: "action_required" },
  { get label() { return tt("长期闲置", "Idle"); }, value: "idle" },
  { get label() { return tt("低产预警", "Low Yield"); }, value: "low_yield" },
  { get label() { return tt("冷却受限", "Cooldown"); }, value: "throttled" },
  { get label() { return tt("高产主力", "Core"); }, value: "healthy_core" },
]);

export function useAccountRoiPanel({
  route,
  router,
  auth,
  fetchRoi,
  openBatch,
  loadGate = createLatestRequestGate(),
} = {}) {
  const initialDisposition = normalizeRoiDispositionFilter(
    route?.query?.disposition ?? route?.query?.roi ?? route?.query?.tier,
    "all",
  );
  const dispositionFilter = ref(initialDisposition);
  const roleFilter = ref(normalizeRoiRoleFilter(route?.query?.role, "all"));
  const searchQuery = ref(String(route?.query?.q || ""));
  const sortBy = ref(normalizeRoiSortKey(route?.query?.sort, "roi_score_asc"));
  const loading = ref(false);
  const loadError = ref(null);
  const rawPayload = ref(null);
  const loadedScope = ref(null);
  const baselineByRole = ref({});
  const selectedIds = ref([]);

  let abortCtrl = null;
  let routeSyncDepth = 0;

  const model = computed(() =>
    rawPayload.value ? normalizeAccountRoiPayload(rawPayload.value) : null,
  );

  const activeSourceItems = computed(() => {
    if (!model.value) return [];
    const scope = loadedScope.value;
    const currentQ = searchQuery.value.trim().toLowerCase();
    const scopeCoversDisposition =
      scope && (scope.disposition === "all" || scope.disposition === dispositionFilter.value);
    const scopeCoversRole =
      scope && (scope.role === "all" || scope.role === roleFilter.value);
    const scopeCoversQ =
      scope && (!scope.q || (currentQ && currentQ.includes(scope.q.toLowerCase())));

    if (scopeCoversDisposition && scopeCoversRole && scopeCoversQ) {
      return model.value.items;
    }
    return (
      baselineByRole.value[roleFilter.value] ||
      baselineByRole.value.all ||
      model.value.items
    );
  });

  const filteredItems = computed(() =>
    filterAndSortAccountRoiItems(activeSourceItems.value, {
      disposition: dispositionFilter.value,
      role: roleFilter.value,
      query: searchQuery.value,
      sort: sortBy.value,
    }),
  );

  const pillCounts = computed(() => {
    const roleBaseline = baselineByRole.value[roleFilter.value];
    if (Array.isArray(roleBaseline) && roleBaseline.length > 0) {
      return computeAccountRoiDispositionCounts(model.value?.summary, roleBaseline);
    }
    if (roleFilter.value !== "all" && Array.isArray(baselineByRole.value.all)) {
      const scoped = baselineByRole.value.all.filter(
        (item) => item.accountRole === roleFilter.value,
      );
      if (scoped.length > 0) {
        return computeAccountRoiDispositionCounts(model.value?.summary, scoped);
      }
    }
    return computeAccountRoiDispositionCounts(model.value?.summary, null);
  });

  const hasActiveFilters = computed(
    () =>
      dispositionFilter.value !== "all" ||
      roleFilter.value !== "all" ||
      Boolean(searchQuery.value.trim()),
  );

  const selectedSet = computed(() => new Set(selectedIds.value));
  const allSelected = computed(
    () =>
      filteredItems.value.length > 0 &&
      filteredItems.value.every((item) => selectedSet.value.has(item.accountId)),
  );
  const canSyncSelected = computed(
    () =>
      selectedIds.value.length > 0 &&
      selectedIds.value.every((id) => auth?.canAccount?.(id, "manage_account")),
  );
  const candidateLowIds = computed(() =>
    filteredItems.value
      .filter(
        (item) =>
          item.disposition === "action_required" ||
          item.disposition === "idle" ||
          item.disposition === "low_yield",
      )
      .map((item) => item.accountId),
  );

  watch(filteredItems, (visibleItems) => {
    if (selectedIds.value.length === 0) return;
    const visibleSet = new Set(visibleItems.map((item) => item.accountId));
    const pruned = selectedIds.value.filter((id) => visibleSet.has(id));
    if (pruned.length !== selectedIds.value.length) {
      selectedIds.value = pruned;
    }
  });

  async function syncDispositionToRoute(nextDisposition, { clearSearchAndRole = false } = {}) {
    if (!router || typeof router.replace !== "function") return;
    const normalized = normalizeRoiDispositionFilter(nextDisposition, "all");
    const targetQueryDisp = normalized !== "all" ? normalized : undefined;
    const currentQueryDisp = route?.query?.disposition
      ? String(route.query.disposition)
      : undefined;
    const hasRouteSearchOrRole = Boolean(route?.query?.q || route?.query?.role);
    if (
      route?.query?.tab === "roi" &&
      currentQueryDisp === targetQueryDisp &&
      !(clearSearchAndRole && hasRouteSearchOrRole)
    ) {
      return;
    }
    const query = { ...(route?.query || {}), tab: "roi" };
    if (targetQueryDisp) query.disposition = targetQueryDisp;
    else delete query.disposition;
    if (clearSearchAndRole) {
      delete query.q;
      delete query.role;
    }
    delete query.roi;
    delete query.tier;
    routeSyncDepth += 1;
    try {
      await router.replace({ name: "accounts", query });
    } finally {
      routeSyncDepth = Math.max(0, routeSyncDepth - 1);
    }
  }

  async function loadRoi() {
    const reqDisp = normalizeRoiDispositionFilter(dispositionFilter.value, "all");
    const reqRole = normalizeRoiRoleFilter(roleFilter.value, "all");
    const reqQ = searchQuery.value.trim();
    const reqSort = normalizeRoiSortKey(sortBy.value, "roi_score_asc");
    if (reqDisp !== dispositionFilter.value) dispositionFilter.value = reqDisp;
    if (reqRole !== roleFilter.value) roleFilter.value = reqRole;
    if (reqSort !== sortBy.value) sortBy.value = reqSort;

    const key = `${reqDisp}|${reqRole}|${reqQ}|${reqSort}`;
    const ticket = loadGate.begin(key);
    abortCtrl?.abort();
    const ctrl = new AbortController();
    abortCtrl = ctrl;
    loading.value = true;
    loadError.value = null;
    try {
      const data = await fetchRoi(
        { disposition: reqDisp, role: reqRole, q: reqQ, sort: reqSort },
        { signal: ctrl.signal },
      );
      if (!loadGate.isCurrent(ticket, key)) return;
      const normalized = normalizeAccountRoiPayload(data);
      rawPayload.value = data;
      loadedScope.value = {
        disposition: reqDisp,
        role: reqRole,
        q: reqQ,
        sort: reqSort,
      };
      const containsUnfilteredMix =
        !reqQ &&
        (reqDisp === "all" ||
          normalized.items.some((item) => item.disposition !== reqDisp));
      if (containsUnfilteredMix) {
        baselineByRole.value = {
          ...baselineByRole.value,
          [reqRole]: normalized.items,
        };
      }
      const visibleSet = new Set(filteredItems.value.map((item) => item.accountId));
      selectedIds.value = selectedIds.value.filter((id) => visibleSet.has(id));
    } catch (err) {
      if (err?.name !== "AbortError" && loadGate.isCurrent(ticket, key)) {
        loadError.value = err;
      }
    } finally {
      if (loadGate.isCurrent(ticket, key)) {
        loading.value = false;
      }
    }
  }

  function selectDisposition(clickedVal, { toggle = true, forceReload = false } = {}) {
    const nextVal = toggle
      ? resolveNextRoiDisposition(dispositionFilter.value, clickedVal)
      : normalizeRoiDispositionFilter(clickedVal, "all");
    const changed = nextVal !== dispositionFilter.value;
    const currentRole = normalizeRoiRoleFilter(roleFilter.value, "all");
    const currentQ = searchQuery.value.trim();
    const scopeMatches =
      loadedScope.value?.disposition === nextVal &&
      loadedScope.value?.role === currentRole &&
      loadedScope.value?.q === currentQ;
    dispositionFilter.value = nextVal;
    void syncDispositionToRoute(nextVal);
    if (!forceReload && !changed && scopeMatches && rawPayload.value && !loadError.value) {
      return Promise.resolve();
    }
    return loadRoi();
  }

  function resetFilters() {
    searchQuery.value = "";
    roleFilter.value = "all";
    dispositionFilter.value = "all";
    void syncDispositionToRoute("all", { clearSearchAndRole: true });
    return loadRoi();
  }

  function toggleRow(accountId, checked) {
    if (checked) {
      if (!selectedSet.value.has(accountId)) {
        selectedIds.value = [...selectedIds.value, accountId];
      }
    } else {
      selectedIds.value = selectedIds.value.filter((id) => id !== accountId);
    }
  }

  function toggleSelectAll(checked) {
    selectedIds.value = checked ? filteredItems.value.map((item) => item.accountId) : [];
  }

  function selectAllCandidates() {
    selectedIds.value = [...candidateLowIds.value];
  }

  function launchBatch(kind) {
    if (typeof openBatch === "function") {
      openBatch({
        kind,
        accountIds: selectedIds.value,
        autoHeal: kind === "account_doctor" && canSyncSelected.value,
      });
    }
  }

  if (route) {
    watch(
      () => route.query?.disposition ?? route.query?.roi ?? route.query?.tier,
      (next) => {
        if (routeSyncDepth > 0) return;
        const resolved = normalizeRoiDispositionFilter(next, "all");
        if (resolved !== dispositionFilter.value) {
          dispositionFilter.value = resolved;
          void loadRoi();
        }
      },
    );
  }

  function dispose() {
    abortCtrl?.abort();
    loadGate.deactivate();
  }

  return {
    dispositionPills: ROI_DISPOSITION_PILLS,
    dispositionFilter,
    roleFilter,
    searchQuery,
    sortBy,
    loading,
    loadError,
    model,
    filteredItems,
    pillCounts,
    hasActiveFilters,
    selectedIds,
    selectedSet,
    allSelected,
    canSyncSelected,
    candidateLowIds,
    loadRoi,
    selectDisposition,
    resetFilters,
    toggleRow,
    toggleSelectAll,
    selectAllCandidates,
    launchBatch,
    dispose,
  };
}
