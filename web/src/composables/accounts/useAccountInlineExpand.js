import { computed, onActivated, onBeforeUnmount, onDeactivated, onMounted, ref } from "vue";
import { getAccountReadiness } from "../../api/admin.js";
import { onApprovalChanged } from "../useApprovalRealtimeSync.js";

/**
 * Stage 4 Pilot 1: In-place account quick-expand state & lazy read-only readiness loader.
 * Keeps AccountsView.vue under the strict < 750 line engineering budget.
 */
export function useAccountInlineExpand(displayedAccounts) {
  const expandedAccountId = ref(null);
  const expandOriginOffsetY = ref(0);
  const readinessCache = ref({});
  const expandedReadinessLoading = ref(false);
  const expandedReadinessError = ref(false);
  let readinessAbortController = null;

  const expandedAccountIndex = computed(() =>
    displayedAccounts.value.findIndex((item) => item.id === expandedAccountId.value),
  );
  const expandedAccount = computed(() =>
    expandedAccountIndex.value >= 0 ? displayedAccounts.value[expandedAccountIndex.value] : null,
  );
  const expandedReadiness = computed(() => {
    const id = expandedAccountId.value;
    return id != null ? readinessCache.value[id] || null : null;
  });
  const expandOriginStyle = computed(() => ({
    "--lg-expand-origin-y": `${Math.min(180, Math.max(0, expandOriginOffsetY.value))}px`,
  }));

  async function loadExpandedReadiness(account) {
    readinessAbortController?.abort();
    readinessAbortController = null;
    if (!account || account.mailboxType === "custom" || account.enabled === false || account.enabled === 0) {
      expandedReadinessLoading.value = false;
      expandedReadinessError.value = false;
      return;
    }
    const id = account.id;
    const controller = new AbortController();
    readinessAbortController = controller;
    expandedReadinessLoading.value = true;
    expandedReadinessError.value = false;
    try {
      const res = await getAccountReadiness(id, { signal: controller.signal, bypassCache: true });
      if (readinessAbortController === controller && expandedAccountId.value === id) {
        readinessCache.value = { ...readinessCache.value, [id]: res?.data || res || {} };
      }
    } catch (err) {
      if (readinessAbortController === controller && err?.name !== "AbortError" && expandedAccountId.value === id) {
        expandedReadinessError.value = true;
      }
    } finally {
      if (readinessAbortController === controller) {
        readinessAbortController = null;
        expandedReadinessLoading.value = false;
      }
    }
  }

  function invalidateReadinessCache(accountId = null) {
    if (accountId == null) readinessCache.value = {};
    else {
      const next = { ...readinessCache.value };
      delete next[accountId];
      readinessCache.value = next;
    }
    if (accountId != null && expandedAccountId.value === accountId) void loadExpandedReadiness(expandedAccount.value);
  }

  function closeInlineExpand() {
    readinessAbortController?.abort();
    readinessAbortController = null;
    expandedAccountId.value = null;
    expandedReadinessLoading.value = false;
    expandedReadinessError.value = false;
  }

  function toggleInlineExpand(row, event) {
    if (!row) return;
    if (expandedAccountId.value === row.id) {
      closeInlineExpand();
      return;
    }
    const rect = event?.currentTarget?.getBoundingClientRect?.();
    expandOriginOffsetY.value = rect ? Math.max(0, Math.round(rect.top - 180)) : 24;
    expandedAccountId.value = row.id;
    void loadExpandedReadiness(row);
  }

  function navigateInlineExpand(delta) {
    const idx = expandedAccountIndex.value;
    const next = displayedAccounts.value[idx + delta];
    if (!next) return;
    expandedAccountId.value = next.id;
    void loadExpandedReadiness(next);
  }

  function handleInlineExpandKeydown(event) {
    if (event?.key === "Escape" && expandedAccountId.value != null) {
      closeInlineExpand();
    }
  }

  let keydownAttached = false;
  let stopApprovalSync = null;
  function handleRealtimeSync() {
    const id = expandedAccountId.value;
    if (id != null && expandedAccount.value && expandedAccount.value.enabled !== false && expandedAccount.value.enabled !== 0) {
      invalidateReadinessCache(id);
    } else if (Object.keys(readinessCache.value).length > 0) {
      readinessCache.value = {};
    }
  }
  function attachListeners() {
    if (!stopApprovalSync) stopApprovalSync = onApprovalChanged(handleRealtimeSync);
    if (keydownAttached || typeof document === "undefined") return;
    document.addEventListener("keydown", handleInlineExpandKeydown, true);
    keydownAttached = true;
  }
  function detachListeners() {
    stopApprovalSync?.();
    stopApprovalSync = null;
    if (!keydownAttached || typeof document === "undefined") return;
    document.removeEventListener("keydown", handleInlineExpandKeydown, true);
    keydownAttached = false;
  }

  onMounted(attachListeners);
  onActivated(attachListeners);
  onDeactivated(detachListeners);
  onBeforeUnmount(() => {
    detachListeners();
    closeInlineExpand();
  });

  return {
    expandedAccountId,
    expandedAccountIndex,
    expandedAccount,
    expandedReadiness,
    expandedReadinessLoading,
    expandedReadinessError,
    expandOriginStyle,
    toggleInlineExpand,
    closeInlineExpand,
    navigateInlineExpand,
    invalidateReadinessCache,
  };
}
