import { onBeforeUnmount, ref, toRaw, watch } from "vue";

import { tt } from "../../i18n/index.js";
import { getAccount, getAccountPage, getAliasPage, getAllAliases } from "../../api/admin.js";
import { setPageHeader } from "../../stores/page.js";
import { createLatestRequestGate } from "../../utils/asyncState.js";
import { createKeepaliveDueTracker, KEEPALIVE_IDLE_POLL_MS } from "../../utils/accountKeepaliveRefresh.js";
import { extractKeepaliveScheduleMeta } from "../../utils/keepaliveScheduleFormat.js";
import { createLiveRefresh } from "../../utils/liveRefresh.js";
import {
  ALL_PAGE_SIZE,
  normalizePageSize,
} from "../../utils/pagination.js";

// normalizeAlias returns flat rows. Compare every field, including locally revealed values.
function sameAliasPage(previous, next) {
  if (previous.length !== next.length) return false;
  return next.every((row, index) => {
    const old = toRaw(previous[index]);
    if (!old || old.id !== row.id) return false;
    const keys = Object.keys(row);
    return keys.length === Object.keys(old).length && keys.every((key) => Object.is(old[key], row[key]));
  });
}

export function buildAccountDetailTopbarSubtitle({
  isCustomMailbox = false,
  syncActive = false,
  hmeConnecting = false,
  deletionRunning = false,
} = {}) {
  if (deletionRunning) return tt("批量清理中 · 5s 自动刷新", "Batch cleanup · 5s refresh");
  if (hmeConnecting) return tt("连接 Apple 通道中 · 5s 自动刷新", "Connecting Apple · 5s refresh");
  if (syncActive) return tt("邮件同步中 · 5s 自动刷新", "Syncing mail · 5s refresh");
  if (isCustomMailbox) return tt("自定义域名主号 · 按需收件", "Custom domain · on-demand");
  return tt("账号列表 · 收件与隐私邮箱", "Accounts · mail & aliases");
}

export function isAccountNotFoundError(error) {
  if (!error) return false;
  const status = Number(error?.status ?? error?.statusCode ?? error?.response?.status ?? 0);
  if (status === 404) return true;
  const code = String(error?.code || "").trim().toUpperCase();
  if (code === "NOT_FOUND" || code === "ACCOUNT_NOT_FOUND" || code === "RESOURCE_NOT_FOUND") {
    return true;
  }
  const message = String(error?.message || "");
  return /资源不存在|账号不存在|主号不存在|account\s+not\s+found|\b404\b/i.test(message);
}

export function useAccountDetailPolling({
  route,
  account,
  aliases,
  currentPage,
  pageSize,
  total,
  appliedAliasQuery,
  aliasEnabledFilter,
  aliasSelectionActive,
  selectableAliases,
  selectedAliasRecords,
  appleSession,
  autoCreation,
  accountWarmup,
  hmeConnection,
  deletionState,
  syncActive,
  getDetailMutationPending,
  onClearSelectionStopDrag,
  onAccountNotFound,
  loadMailGroups,
  loadHMEConnection,
}) {
  const loading = ref(false);
  const loadError = ref(null);
  const detailLoadedOnce = ref(false);
  const isAccountNotFound = ref(false);
  const availableAccounts = ref([]);
  const isMobileViewport = ref(
    typeof window !== "undefined" && typeof window.matchMedia === "function"
      ? window.matchMedia('(max-width: 960px)').matches
      : false,
  );

  const detailGate = createLatestRequestGate();
  const keepaliveDueTracker = createKeepaliveDueTracker();
  let detailAbortController = null;
  let viewportMediaQuery = null;
  let viewActive = true;

  function handleViewportChange(event) {
    isMobileViewport.value = Boolean(event?.matches);
  }

  function isViewActive() {
    return viewActive;
  }

  function detailRouteKey(id = route.params.id) {
    return String(id || "");
  }

  function isCurrentAccount(accountId) {
    return (
      viewActive &&
      route.name === "account-detail" &&
      detailRouteKey() === String(accountId || "")
    );
  }

  function detailRequestKey(
    accountId = detailRouteKey(),
    page = currentPage.value,
    selectedPageSize = pageSize.value,
    query = appliedAliasQuery.value,
  ) {
    return `${accountId}\u0000${query}\u0000${aliasEnabledFilter.value}\u0000${page}\u0000${selectedPageSize}`;
  }

  function invalidateDetailRequests() {
    detailGate.invalidate();
    detailAbortController?.abort();
  }

  function beginDetailMutation() {
    invalidateDetailRequests();
    loading.value = false;
  }

  function updateAliasPage(rows, silent) {
    if (!silent || !sameAliasPage(toRaw(aliases.value), rows)) aliases.value = rows;
    const selected = selectedAliasRecords.value;
    if (!selected.size) return;

    // Refresh only selections on this page, keeping selections from other pages intact.
    const validIds = new Set(selectableAliases.value.map((alias) => alias.id));
    let updated;
    for (const alias of aliases.value) {
      if (!selected.has(alias.id)) continue;
      const valid = validIds.has(alias.id);
      if (valid && selected.get(alias.id) === alias) continue;
      updated ??= new Map(selected);
      if (valid) updated.set(alias.id, alias);
      else updated.delete(alias.id);
    }
    if (updated) selectedAliasRecords.value = updated;
  }

  async function loadAvailableAccountsHint(missingId, ticket) {
    const current = () => isCurrentAccount(missingId) && isAccountNotFound.value &&
      detailGate.isCurrent(ticket, detailRequestKey());
    try {
      const page = await getAccountPage({ limit: 8, offset: 0 });
      if (!current()) return;
      const items = Array.isArray(page?.items) ? page.items : [];
      availableAccounts.value = items
        .filter((item) => item?.id != null && String(item.id) !== String(missingId))
        .slice(0, 6);
    } catch {
      if (current()) availableAccounts.value = [];
    }
  }

  // 静默刷新遇到加载中/变更忙锁时不丢弃，记为待刷新，锁释放后补刷。
  let pendingSilentRefresh = false;
  function flushPendingRefresh() {
    if (!pendingSilentRefresh || !viewActive) return;
    if (loading.value || getDetailMutationPending()) return;
    pendingSilentRefresh = false;
    void loadDetail({ silent: true });
  }

  async function loadDetail({ silent = false, rethrowOnSilentError = false } = {}) {
    if (!viewActive) return false;
    if (silent && isAccountNotFound.value) return rethrowOnSilentError ? true : false;
    if (silent && aliasSelectionActive.value) return rethrowOnSilentError ? true : false;
    if (
      silent &&
      (loading.value || getDetailMutationPending())
    ) {
      pendingSilentRefresh = true;
      return rethrowOnSilentError ? true : false;
    }
    const accountId = detailRouteKey();
    const page = currentPage.value;
    const selectedPageSize = pageSize.value;
    const query = appliedAliasQuery.value;
    const enabled = aliasEnabledFilter.value === "" ? undefined : aliasEnabledFilter.value === "true";
    const requestKey = detailRequestKey(accountId, page, selectedPageSize, query);
    const ticket = detailGate.begin(requestKey);
    detailAbortController?.abort();
    const abortController = new AbortController();
    detailAbortController = abortController;
    if (!silent) {
      loading.value = true;
      detailLoadedOnce.value = true;
      if (isAccountNotFound.value) {
        isAccountNotFound.value = false;
        availableAccounts.value = [];
        liveRefresh.start({ immediate: false });
      }
      loadError.value = null;
    }
    try {
      let detail;
      let nextAliases;
      let aliasPage;
      if (selectedPageSize === ALL_PAGE_SIZE) {
        [detail, nextAliases] = await Promise.all([
          getAccount(accountId, {
            limit: 1,
            offset: 0,
            view: "summary",
            bypassCache: true,
            signal: abortController.signal,
          }).catch((err) => {
            if (err && typeof err === "object") err.__fromAccountFetch = true;
            throw err;
          }),
          getAllAliases(accountId, {
            signal: abortController.signal,
            query,
            enabled,
            view: "summary",
          }),
        ]);
      } else if (query || enabled !== undefined) {
        [detail, aliasPage] = await Promise.all([
          // Keep the account request focused on metadata. Its alias count is
          // the unfiltered total used by the automatic-creation panel.
          getAccount(accountId, {
            limit: 1,
            offset: 0,
            view: "summary",
            bypassCache: true,
            signal: abortController.signal,
          }).catch((err) => {
            if (err && typeof err === "object") err.__fromAccountFetch = true;
            throw err;
          }),
          getAliasPage(accountId, {
            limit: selectedPageSize,
            offset: (page - 1) * selectedPageSize,
            query,
            enabled,
            view: "summary",
            signal: abortController.signal,
          }),
        ]);
        nextAliases = Array.isArray(aliasPage?.items) ? aliasPage.items : [];
      } else {
        detail = await getAccount(accountId, {
          limit: selectedPageSize,
          offset: (page - 1) * selectedPageSize,
          view: "summary",
          bypassCache: true,
          signal: abortController.signal,
        }).catch((err) => {
          if (err && typeof err === "object") err.__fromAccountFetch = true;
          throw err;
        });
        nextAliases = Array.isArray(detail?.aliases) ? detail.aliases : [];
      }
      if (
        !viewActive ||
        !detailGate.isCurrent(ticket, detailRequestKey())
      ) {
        return rethrowOnSilentError ? true : false;
      }
      const allItems = selectedPageSize === ALL_PAGE_SIZE;
      const reportedTotal = Number(
        aliasPage?.total ?? detail?.pagination?.total,
      );
      const resolvedTotal = allItems
        ? nextAliases.length
        : Number.isFinite(reportedTotal) && reportedTotal >= 0
          ? Math.trunc(reportedTotal)
          : Math.max(Number(detail?.account?.aliasCount) || 0, nextAliases.length);
      const lastPage = allItems
        ? 1
        : Math.max(1, Math.ceil(resolvedTotal / selectedPageSize));
      if (!allItems && page > lastPage) {
        currentPage.value = lastPage;
        aliases.value = [];
        total.value = resolvedTotal;
        return await loadDetail({ silent, rethrowOnSilentError });
      }
      const firstSnapshot = !account.value;
      account.value = detail.account;
      keepaliveDueTracker.syncRows(detail.account ? [detail.account] : [], (row) =>
        extractKeepaliveScheduleMeta([row, detail.appleSession]),
      );
      updateAliasPage(nextAliases, silent);
      total.value = resolvedTotal;
      if (!silent || firstSnapshot) void loadMailGroups({ silent });
      appleSession.value = detail.appleSession;
      autoCreation.value = detail.autoCreation || null;
      if (accountWarmup) {
        accountWarmup.value = detail.account?.warmup ?? detail.warmup ?? null;
      }
      if (detail.account.mailboxType !== "custom") {
        void loadHMEConnection(detail.account.id);
      } else {
        hmeConnection.value = null;
      }
      detailLoadedOnce.value = true;
      if (isAccountNotFound.value) {
        isAccountNotFound.value = false;
        availableAccounts.value = [];
        liveRefresh.start({ immediate: false });
      }
      loadError.value = null;
      const isCustom = detail.account.mailboxType === "custom";
      const deletionRunning = Boolean(
        deletionState.value?.job && ["queued", "running"].includes(deletionState.value.job.status),
      );
      setPageHeader(
        isCustom ? `@${detail.account.emailSuffix}` : detail.account.email,
        buildAccountDetailTopbarSubtitle({
          isCustomMailbox: isCustom,
          syncActive: Boolean(syncActive.value),
          hmeConnecting: isHmeConnecting(),
          deletionRunning,
        }),
      );
      return true;
    } catch (error) {
      abortController.abort();
      if (
        error?.name === "AbortError" ||
        !viewActive ||
        !detailGate.isCurrent(ticket, detailRequestKey())
      ) {
        return rethrowOnSilentError ? true : false;
      }
      const confirmedAccountMissing =
        isAccountNotFoundError(error) &&
        (Boolean(error?.__fromAccountFetch) || !account.value);
      if (confirmedAccountMissing) {
        account.value = null;
        keepaliveDueTracker.clear();
        aliases.value = [];
        total.value = 0;
        appleSession.value = null;
        autoCreation.value = null;
        if (accountWarmup) accountWarmup.value = null;
        hmeConnection.value = null;
        detailLoadedOnce.value = true;
        isAccountNotFound.value = true;
        loadError.value = error;
        liveRefresh.stop();
        onAccountNotFound?.(accountId);
        setPageHeader(
          tt("账号 #{id}", "Account #{id}", { id: accountId || "-" }),
          tt("账号不存在或已被移除", "Account not found or removed"),
        );
        void loadAvailableAccountsHint(accountId, ticket);
        return false;
      }
      if (silent) {
        if (rethrowOnSilentError) {
          throw error;
        }
        return false;
      }
      detailLoadedOnce.value = true;
      isAccountNotFound.value = false;
      loadError.value = error;
      return false;
    } finally {
      if (
        !silent &&
        detailAbortController === abortController &&
        detailGate.isCurrent(ticket, detailRequestKey())
      ) {
        loading.value = false;
      }
      if (detailAbortController === abortController) {
        detailAbortController = null;
      }
      flushPendingRefresh();
    }
  }

  function handlePageChange(page) {
    if (pageSize.value === ALL_PAGE_SIZE) return;
    const nextPage = Math.max(1, Number(page) || 1);
    if (nextPage === currentPage.value) return;
    onClearSelectionStopDrag?.();
    currentPage.value = nextPage;
    aliases.value = [];
    loadError.value = null;
    void loadDetail();
  }

  function handlePageSizeChange(value) {
    const nextPageSize = normalizePageSize(value);
    if (nextPageSize === pageSize.value) return;
    pageSize.value = nextPageSize;
    onClearSelectionStopDrag?.();
    currentPage.value = 1;
    aliases.value = [];
    total.value = 0;
    loadError.value = null;
    invalidateDetailRequests();
    void loadDetail();
  }

  function isHmeConnecting() {
    const info = hmeConnection.value;
    return info?.state === "connecting" || Object.values(info?.channels || {}).some((channel) => {
      if (!channel || channel.status === "authenticated") return false;
      const status = channel.autoLoginStatus ?? channel.auto_login_status ?? channel.status;
      return ["connecting", "logging_in", "waiting_code"].includes(status) ||
        (status === "idle" && Boolean(channel.demandedAt ?? channel.demanded_at));
    });
  }

  const liveRefresh = createLiveRefresh(() => loadDetail({ silent: true, rethrowOnSilentError: true }), {
    getIntervalMs: () => {
      if (account.value && (account.value.enabled === false || account.value.enabled === 0)) {
        return KEEPALIVE_IDLE_POLL_MS;
      }
      if (
        syncActive.value ||
        isHmeConnecting() ||
        Boolean(deletionState.value?.job && ["queued", "running"].includes(deletionState.value.job.status))
      ) {
        return 5_000;
      }
      return keepaliveDueTracker.computeIntervalMs(account.value ? [account.value] : []);
    },
  });

  watch(
    isHmeConnecting,
    (next, prev) => {
      if (next !== prev && viewActive && liveRefresh.isRunning()) {
        liveRefresh.stop();
        liveRefresh.start({ immediate: false });
      }
    },
  );

  function resetNotFoundState() {
    detailLoadedOnce.value = false;
    loadError.value = null;
    availableAccounts.value = [];
    if (isAccountNotFound.value) {
      isAccountNotFound.value = false;
      if (viewActive) liveRefresh.start({ immediate: false });
    }
  }

  function startPolling() {
    if (typeof window !== "undefined" && typeof window.matchMedia === "function") {
      viewportMediaQuery = window.matchMedia('(max-width: 960px)');
      isMobileViewport.value = viewportMediaQuery.matches;
      viewportMediaQuery.addEventListener?.("change", handleViewportChange);
    }
    loadDetail();
    liveRefresh.start({ immediate: false });
  }

  function disposePolling() {
    viewActive = false;
    viewportMediaQuery?.removeEventListener?.("change", handleViewportChange);
    viewportMediaQuery = null;
    liveRefresh.stop();
    detailGate.deactivate();
    detailAbortController?.abort();
  }

  onBeforeUnmount(disposePolling);

  return {
    loading,
    loadError,
    detailLoadedOnce,
    isAccountNotFound,
    availableAccounts,
    isMobileViewport,
    isViewActive,
    detailRouteKey,
    isCurrentAccount,
    detailRequestKey,
    invalidateDetailRequests,
    beginDetailMutation,
    loadDetail,
    flushPendingRefresh,
    resetNotFoundState,
    handlePageChange,
    handlePageSizeChange,
    startPolling,
    disposePolling,
  };
}
