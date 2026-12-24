import { ElMessageBox } from "element-plus";
import { computed, onBeforeUnmount, onMounted, ref, shallowRef, watch } from "vue";

import { t, tt } from "../../i18n/index.js";
import { deleteAccount, setAccountWarmupExempt } from "../../api/admin.js";
import { invalidateApiCache } from "../../api/client.js";
import { emitApprovalChanged } from "../useApprovalRealtimeSync.js";
import { createActionLock } from "../../utils/asyncState.js";
import {
  confirmationCancelled,
  showRequestError,
  successMessage,
} from "../../utils/feedback.js";
import { DEFAULT_PAGE_SIZE } from "../../utils/pagination.js";
import { useAccountAliases } from "./useAccountAliases.js";
import {
  appleLoginRules,
  appleVerificationRules,
  useAccountAppleAuth,
} from "./useAccountAppleAuth.js";
import { useAccountAutoCreation } from "./useAccountAutoCreation.js";
import { useAccountDetailPolling } from "./useAccountDetailPolling.js";
import { useAccountMailSync } from "./useAccountMailSync.js";

export function useAccountDetailWorkspace({
  route,
  router,
  auth,
  readinessCardRef,
  detailSection,
  hasVisitedFamilySection,
  forwardingExpanded,
  appleFamilyLoading,
  appleLocalCodeFilling,
  buildAppleLoginPayload,
}) {
  const account = shallowRef(null);
  const aliases = shallowRef([]);
  const currentPage = ref(1);
  const pageSize = ref(DEFAULT_PAGE_SIZE);
  const total = ref(0);
  const aliasQueryDraft = ref("");
  const appliedAliasQuery = ref("");
  const aliasEnabledFilter = ref("");
  const selectedAliasRecords = shallowRef(new Map());
  const aliasSelectionContainer = ref(null);
  const aliasSelectionActive = ref(false);
  const deletionState = ref({ job: null, blocked: true, recovering: true });
  const appleSession = shallowRef(null);
  const appleAccountSession = shallowRef(null);
  const hmeConnection = shallowRef(null);
  const autoCreation = shallowRef(null);
  const accountWarmup = shallowRef(null);
  const warmupExemptLoading = ref(false);
  const aliasSyncSummary = shallowRef(null);
  const accountDeleteLoading = ref(false);
  const appleConnectionLoading = ref(false);
  const inboxDrawer = ref({ open: false, aliasId: null, address: "" });
  const accountDeleteLock = createActionLock();

  const isCustomMailbox = computed(() => account.value?.mailboxType === "custom");
  const syncActive = computed(() => Boolean(account.value?.syncProgress?.active));
  const appleSessionAuthenticated = computed(
    () => appleSession.value?.status === "authenticated",
  );
  const appleAccountAuthenticated = computed(
    () => appleAccountSession.value?.status === "authenticated",
  );
  const isWebMailAuthRequired = computed(
    () =>
      String(account.value?.lastSyncError || "").includes("WEB_MAIL_AUTH_REQUIRED") ||
      hmeConnection.value?.requiredAction?.code === "webmail_auth_required",
  );

  const bridge = {
    selectableAliases: null,
    randomAliasLoading: null,
    autoCreationLoading: null,
    detailMutationPending: null,
    stopAliasDrag: null,
    stopDeletionPolling: null,
    loadMailGroups: null,
    loadHMEConnection: null,
    openAppleLogin: null,
    performSetAutoCreation: null,
    performAliasesSync: null,
  };

  const polling = useAccountDetailPolling({
    route,
    account,
    aliases,
    currentPage,
    pageSize,
    total,
    appliedAliasQuery,
    aliasEnabledFilter,
    aliasSelectionActive,
    selectableAliases: computed(() => bridge.selectableAliases?.value ?? []),
    selectedAliasRecords,
    appleSession,
    autoCreation,
    accountWarmup,
    hmeConnection,
    deletionState,
    syncActive,
    getDetailMutationPending: () => bridge.detailMutationPending?.() ?? false,
    onClearSelectionStopDrag: () => bridge.stopAliasDrag?.(),
    onAccountNotFound: () => {
      resetAccountOperations();
      bridge.stopDeletionPolling?.();
    },
    loadMailGroups: (opts) => bridge.loadMailGroups?.(opts),
    loadHMEConnection: (id) => bridge.loadHMEConnection?.(id),
  });

  function redirectExpiredSession() {
    if (!polling.isViewActive() || route.name === "login") return;
    auth.clearSession({ checked: false });
    router.replace({
      name: "login",
      query: { notice: "session_expired", redirect: route.fullPath },
    });
  }

  const aliasesDomain = useAccountAliases({
    account,
    auth,
    isCustomMailbox,
    appleSession,
    aliases,
    currentPage,
    total,
    aliasQueryDraft,
    appliedAliasQuery,
    aliasEnabledFilter,
    selectedAliasRecords,
    aliasSelectionContainer,
    aliasSelectionActive,
    deletionState,
    loading: polling.loading,
    loadError: polling.loadError,
    detailLoadedOnce: polling.detailLoadedOnce,
    isAccountNotFound: polling.isAccountNotFound,
    availableAccounts: polling.availableAccounts,
    isViewActive: polling.isViewActive,
    detailRouteKey: polling.detailRouteKey,
    isCurrentAccount: polling.isCurrentAccount,
    detailRequestKey: polling.detailRequestKey,
    invalidateDetailRequests: polling.invalidateDetailRequests,
    beginDetailMutation: polling.beginDetailMutation,
    getDetailMutationPending: () => bridge.detailMutationPending?.() ?? false,
    loadDetail: polling.loadDetail,
    openAppleLogin: (opts) => bridge.openAppleLogin?.(opts),
    redirectExpiredSession,
  });

  const appleAuth = useAccountAppleAuth({
    account,
    auth,
    appleSession,
    hmeConnection,
    readinessCardRef,
    isViewActive: polling.isViewActive,
    isCurrentAccount: polling.isCurrentAccount,
    beginDetailMutation: polling.beginDetailMutation,
    loadDetail: polling.loadDetail,
    buildAppleLoginPayload: (form) => buildAppleLoginPayload(form, hmeConnection),
    onResumeAutoCreation: () => bridge.performSetAutoCreation?.(true),
    onResumeAliasSync: () => bridge.performAliasesSync?.({ afterAuthentication: true }),
  });

  const mailSync = useAccountMailSync({
    account,
    auth,
    isCustomMailbox,
    hmeConnection,
    appleSession,
    appleSessionAuthenticated,
    autoCreation,
    aliasSyncSummary,
    readinessCardRef,
    randomAliasLoading: computed(() => bridge.randomAliasLoading?.value ?? false),
    manualAliasLoading: aliasesDomain.manualAliasLoading,
    autoCreationLoading: computed(() => bridge.autoCreationLoading?.value ?? false),
    isCurrentAccount: polling.isCurrentAccount,
    beginDetailMutation: polling.beginDetailMutation,
    getDetailMutationPending: () => bridge.detailMutationPending?.() ?? false,
    loadDetail: polling.loadDetail,
    openAppleLogin: appleAuth.openAppleLogin,
  });

  const autoCreationDomain = useAccountAutoCreation({
    account,
    auth,
    appleSession,
    autoCreation,
    detailLoading: polling.loading,
    detailLoadedOnce: polling.detailLoadedOnce,
    syncLoading: mailSync.syncLoading,
    syncActive,
    manualAliasLoading: aliasesDomain.manualAliasLoading,
    aliasesSyncLoading: mailSync.aliasesSyncLoading,
    appleDisconnectLoading: mailSync.appleDisconnectLoading,
    appleConnectionLoading,
    appleAuthLoading: appleAuth.appleAuthLoading,
    isCurrentAccount: polling.isCurrentAccount,
    beginDetailMutation: polling.beginDetailMutation,
    loadDetail: polling.loadDetail,
    openAppleLogin: appleAuth.openAppleLogin,
  });

  const appleConnectionBlocked = computed(
    () =>
      aliasesDomain.batchOperationLoading.value ||
      appleAuth.hmeAutoConnecting.value ||
      appleAuth.appleAuthLoading.value ||
      mailSync.appleDisconnectLoading.value ||
      mailSync.aliasesSyncLoading.value ||
      autoCreationDomain.autoCreationLoading.value ||
      autoCreationDomain.randomAliasLoading.value ||
      deletionState.value.blocked ||
      aliasesDomain.batchDeleteConfirming.value,
  );

  const appleAliasControlsDisabled = computed(
    () =>
      autoCreationDomain.autoCreationLoading.value ||
      aliasesDomain.manualAliasLoading.value ||
      appleConnectionLoading.value ||
      appleAuth.appleAuthLoading.value,
  );

  function detailMutationPending() {
    return (
      mailSync.mailTransportLoading.value ||
      mailSync.syncLoading.value ||
      mailSync.aliasesSyncLoading.value ||
      appleAuth.appleAuthLoading.value ||
      appleConnectionLoading.value ||
      mailSync.appleDisconnectLoading.value ||
      accountDeleteLoading.value ||
      warmupExemptLoading.value ||
      appleFamilyLoading.value ||
      aliasesDomain.hasPendingAliasMutations() ||
      autoCreationDomain.hasPendingGenerationMutations()
    );
  }

  // 忙锁释放后补刷被吞掉的静默刷新
  watch(detailMutationPending, (pending) => {
    if (!pending) polling.flushPendingRefresh();
  });

  Object.assign(bridge, {
    selectableAliases: aliasesDomain.selectableAliases,
    randomAliasLoading: autoCreationDomain.randomAliasLoading,
    autoCreationLoading: autoCreationDomain.autoCreationLoading,
    detailMutationPending,
    stopAliasDrag: () => aliasesDomain.aliasDrag.stop(),
    stopDeletionPolling: () => aliasesDomain.stopDeletionPolling(),
    loadMailGroups: aliasesDomain.loadMailGroups,
    loadHMEConnection: appleAuth.loadHMEConnection,
    openAppleLogin: appleAuth.openAppleLogin,
    performSetAutoCreation: autoCreationDomain.performSetAutoCreation,
    performAliasesSync: mailSync.performAliasesSync,
  });

  function openInboxDrawer(row) {
    if (!row?.id) return;
    inboxDrawer.value = { open: true, aliasId: row.id, address: row.address || "" };
  }

  let lastReadinessReloadAt = 0;
  function onAliasCreationChange(job) {
    if (!job || !polling.isCurrentAccount(job.account_id)) return;
    polling.loadDetail();
    // 创建任务/手动探测会改变 HME 就绪状态；节流 3s 刷新就绪卡，避免轮询风暴
    const now = Date.now();
    if (now - lastReadinessReloadAt >= 3000) {
      lastReadinessReloadAt = now;
      readinessCardRef?.value?.reload?.();
    }
  }

  const canManageWarmup = computed(() => {
    const id = account.value?.id;
    if (!id) return false;
    return auth.canAccount(id, "manage_account");
  });

  async function toggleAccountWarmupExempt() {
    const accountId = account.value?.id;
    if (!accountId || warmupExemptLoading.value || !canManageWarmup.value) return;
    const current = accountWarmup.value || account.value?.warmup || null;
    const nextExempt = !Boolean(current?.exempt);
    warmupExemptLoading.value = true;
    let shouldSilentRefresh = false;
    try {
      const updated = await setAccountWarmupExempt(
        accountId,
        { exempt: nextExempt },
        auth.state.csrfToken,
      );
      if (!polling.isCurrentAccount(accountId)) return;
      invalidateApiCache({ path: `/accounts/${encodeURIComponent(accountId)}` });
      if (updated && typeof updated === "object") {
        accountWarmup.value = updated;
        if (account.value) {
          account.value = { ...account.value, warmup: updated };
        }
      }
      successMessage(
        nextExempt
          ? t("accountsSec.detail.warmupExemptedToast", {}, "已豁免该账号预热限速")
          : t("accountsSec.detail.warmupRestoredToast", {}, "已恢复该账号预热节奏"),
      );
      shouldSilentRefresh = true;
    } catch (error) {
      if (!polling.isCurrentAccount(accountId)) return;
      showRequestError(
        error,
        t("accountsSec.detail.warmupToggleFailedToast", {}, "更新预热豁免状态失败，请稍后重试"),
      );
    } finally {
      if (polling.isCurrentAccount(accountId)) {
        warmupExemptLoading.value = false;
      }
    }
    if (shouldSilentRefresh && polling.isCurrentAccount(accountId)) {
      await polling.loadDetail({ silent: true });
    }
  }

  function editAccount() {
    router.push({ name: "account-edit", params: { id: account.value.id } });
  }

  async function removeAccount(options) {
    if (!accountDeleteLock.acquire()) return;
    polling.beginDetailMutation();
    const accountId = account.value.id;
    const accountIdentity = isCustomMailbox.value
      ? `@${account.value.emailSuffix}`
      : account.value.email;
    accountDeleteLoading.value = true;
    try {
      if (!options?.skipConfirm) {
        await ElMessageBox.confirm(
          tt("确定删除主号 {id} 及其全部数据吗？", "Delete account {id} and all its data?", { id: accountIdentity }),
          tt("删除主号", "Delete Account"),
          {
            type: "warning",
            confirmButtonText: tt("删除主号", "Delete Account"),
            cancelButtonText: tt("取消", "Cancel"),
            confirmButtonClass: "el-button--danger",
            autofocus: false,
          },
        );
      }
      if (!polling.isCurrentAccount(accountId)) return;
      await deleteAccount(accountId, auth.state.csrfToken);
      if (!polling.isCurrentAccount(accountId)) return;
      invalidateApiCache({ path: "/accounts" });
      emitApprovalChanged({ source: "account-delete", accountId });
      successMessage(tt("主号及其全部数据已删除。", "Account and all its data deleted."));
      await router.replace({ name: "accounts" });
    } catch (error) {
      if (confirmationCancelled(error)) return;
      if (!polling.isCurrentAccount(accountId)) return;
      showRequestError(error, tt("主号删除失败，请稍后重试。", "Failed to delete account. Please retry."));
    } finally {
      accountDeleteLoading.value = false;
      accountDeleteLock.release();
    }
  }

  const receptionProps = computed(() => ({
    account: account.value,
    isCustomMailbox: isCustomMailbox.value,
    canUseWebMail: mailSync.canUseWebMail.value,
    canSwitchToNativeMail: mailSync.canSwitchToNativeMail.value,
    receiveRuleLabel: mailSync.receiveRuleLabel.value,
    isWebMailAuthRequired: isWebMailAuthRequired.value,
    syncLoading: mailSync.syncLoading.value,
    syncActive: syncActive.value,
    mailTransportLoading: mailSync.mailTransportLoading.value,
    randomAliasLoading: autoCreationDomain.randomAliasLoading.value,
    manualAliasLoading: aliasesDomain.manualAliasLoading.value,
    hmeAutoConnecting: appleAuth.hmeAutoConnecting.value,
    mutationPending: detailMutationPending(),
  }));

  const receptionEvents = {
    "change-transport": mailSync.changeMailTransport,
    "edit-account": editAccount,
    "sync-now": mailSync.syncNow,
    "reconnect-webmail": () => appleAuth.triggerAutoHMEConnect("webmail"),
    "open-apple-login": () => appleAuth.openAppleLogin(),
  };

  const workspaceProps = computed(() => ({
    account: account.value,
    isCustomMailbox: isCustomMailbox.value,
    csrfToken: auth.state.csrfToken,
    connectionBusy:
      appleAliasControlsDisabled.value ||
      mailSync.aliasesSyncLoading.value ||
      mailSync.appleDisconnectLoading.value,
    aliasesSyncLoading: mailSync.aliasesSyncLoading.value,
    appleAliasControlsDisabled: appleAliasControlsDisabled.value,
    appleDisconnectLoading: mailSync.appleDisconnectLoading.value,
    aliasSyncSummary: aliasSyncSummary.value,
    autoCreation: autoCreation.value,
    warmup: accountWarmup.value || account.value?.warmup || null,
    warmupExemptLoading: warmupExemptLoading.value,
    canManageWarmup: canManageWarmup.value,
    autoCreationLoading: autoCreationDomain.autoCreationLoading.value,
    autoCreationToggleDisabled: autoCreationDomain.autoCreationToggleDisabled.value,
    autoCreationStatusLabel: autoCreationDomain.autoCreationStatusLabel,
    autoCreationStatusType: autoCreationDomain.autoCreationStatusType,
    randomAliasLoading: autoCreationDomain.randomAliasLoading.value,
    syncLoading: mailSync.syncLoading.value,
    syncActive: syncActive.value,
    loading: polling.loading.value,
    loadError: polling.loadError.value,
    isMobileViewport: polling.isMobileViewport.value,
    aliases: aliases.value,
    visibleAliasColumns: aliasesDomain.visibleAliasColumns.value,
    currentPage: currentPage.value,
    pageSize: pageSize.value,
    total: total.value,
    appliedAliasQuery: appliedAliasQuery.value,
    hasAliasSearch: aliasesDomain.hasAliasSearch.value,
    selectableAliases: aliasesDomain.selectableAliases.value,
    selectedAliasIds: aliasesDomain.selectedAliasIds.value,
    allAliasesSelected: aliasesDomain.allAliasesSelected.value,
    someAliasesSelected: aliasesDomain.someAliasesSelected.value,
    aliasSelectionBusy: aliasesDomain.aliasSelectionBusy.value,
    mutationPending: detailMutationPending(),
    batchDeleteConfirming: aliasesDomain.batchDeleteConfirming.value,
    deletionState: deletionState.value,
    groups: aliasesDomain.groups.value,
    groupsLoading: aliasesDomain.groupsLoading.value,
    groupMoveLoading: aliasesDomain.groupMoveLoading,
    copyLoading: aliasesDomain.copyLoading,
    toggleLoading: aliasesDomain.toggleLoading,
    rotateLoading: aliasesDomain.rotateLoading,
    deleteLoading: aliasesDomain.deleteLoading,
    isAliasActionBusy: aliasesDomain.isAliasActionBusy,
    aliasForm: aliasesDomain.aliasForm,
    createLoading: aliasesDomain.createLoading.value,
  }));

  const workspaceEvents = {
    "sync-directory": mailSync.syncAliasesFromApple,
    "toggle-warmup-exempt": toggleAccountWarmupExempt,
    "manual-busy": (busy) => {
      aliasesDomain.manualAliasLoading.value = busy;
    },
    "creation-change": onAliasCreationChange,
    "generate-random": autoCreationDomain.generateRandomAliases,
    "apply-search": aliasesDomain.applyAliasSearch,
    "apply-enabled-filter": aliasesDomain.applyAliasEnabledFilter,
    "clear-search": aliasesDomain.clearAliasSearch,
    "select-all": aliasesDomain.setAllAliasesSelected,
    "select-row": aliasesDomain.setAliasSelected,
    "invert-selection": aliasesDomain.invertCurrentPageSelection,
    "clear-selection": aliasesDomain.clearAliasSelection,
    "delete-selected": aliasesDomain.deleteSelectedAliases,
    "refresh-deletion": aliasesDomain.refreshDeletionJob,
    "acknowledge-deletion": aliasesDomain.acknowledgeDeletionState,
    reload: polling.loadDetail,
    "page-change": polling.handlePageChange,
    "page-size-change": polling.handlePageSizeChange,
    "move-group": aliasesDomain.moveAliasToGroup,
    "toggle-alias": aliasesDomain.toggleAlias,
    "open-inbox": openInboxDrawer,
    "copy-credentials": aliasesDomain.copyAliasCredentials,
    "copy-legacy-link": aliasesDomain.copyLegacyDirectLink,
    "rotate-key": aliasesDomain.rotateKey,
    "remove-alias": aliasesDomain.removeAlias,
    "add-alias": aliasesDomain.addAlias,
  };

  const dialogsProps = computed(() => ({
    appleAuthStep: appleAuth.appleAuthStep.value,
    appleAuthError: appleAuth.appleAuthError.value,
    appleAuthLoading: appleAuth.appleAuthLoading.value,
    appleLocalCodeFilling: appleLocalCodeFilling.value,
    localDeviceReady: Boolean(hmeConnection.value?.localDeviceReady),
    appleLoginForm: appleAuth.appleLoginForm,
    appleLoginRules,
    appleVerificationForm: appleAuth.appleVerificationForm,
    appleVerificationRules,
    verificationHint: appleAuth.appleVerificationHint(),
    verificationActionLabel: appleAuth.appleVerificationActionLabel(),
    appleWebVerification: appleAuth.appleWebVerification.value,
    beforeClose: appleAuth.closeAppleAuthDialog,
    inboxAliasId: inboxDrawer.value.aliasId,
    inboxAddress: inboxDrawer.value.address,
  }));

  const dialogsEvents = {
    "clear-auth-error": () => {
      appleAuth.appleAuthError.value = null;
    },
    "submit-login": appleAuth.submitAppleLogin,
    "submit-verification": appleAuth.submitAppleVerification,
    "request-code": appleAuth.requestAppleVerificationCodeNow,
    "cancel-auth": appleAuth.cancelAppleAuth,
    "back-to-login": appleAuth.returnToAppleLogin,
  };

  function resetAccountOperations() {
    appleAuth.resetAccountAuth();
    mailSync.resetMailSync();
    aliasesDomain.resetAliasStateForAccountChange();
  }

  watch(() => route.params.id, (id, previousId) => {
    if (id && id !== previousId) {
      const wasNotFound = polling.isAccountNotFound.value;
      polling.invalidateDetailRequests();
      polling.resetNotFoundState();
      polling.loading.value = false;
      resetAccountOperations();
      account.value = null;
      aliases.value = [];
      currentPage.value = 1;
      total.value = 0;
      aliasQueryDraft.value = "";
      appliedAliasQuery.value = "";
      aliasEnabledFilter.value = "";
      hasVisitedFamilySection.value = detailSection.value !== "mail";
      forwardingExpanded.value = false;
      appleSession.value = null;
      appleAccountSession.value = null;
      hmeConnection.value = null;
      autoCreation.value = null;
      accountWarmup.value = null;
      warmupExemptLoading.value = false;
      aliasSyncSummary.value = null;
      appleConnectionLoading.value = false;
      autoCreationDomain.resetGenerationState();
      if (wasNotFound && auth.state.username) {
        aliasesDomain.initDeletionController({ shouldStart: true });
      }
      polling.loadDetail();
    }
  });

  watch(() => auth.state.username, () => {
    aliasesDomain.initDeletionController({ shouldStart: Boolean(auth.state.username) });
  }, { flush: "sync" });

  onMounted(() => {
    aliasesDomain.initDeletionController({ shouldStart: true });
    polling.startPolling();
  });

  onBeforeUnmount(() => {
    appleAuth.resetAccountAuth();
    mailSync.resetMailSync();
    aliasesDomain.disposeAliases();
    autoCreationDomain.disposeGeneration();
  });

  return {
    account,
    aliases,
    total,
    aliasQueryDraft,
    aliasEnabledFilter,
    aliasSelectionContainer,
    appleSession,
    appleAccountSession,
    hmeConnection,
    autoCreation,
    accountWarmup,
    accountDeleteLoading,
    appleConnectionLoading,
    inboxDrawer,
    isCustomMailbox,
    appleSessionAuthenticated,
    appleAccountAuthenticated,
    isWebMailAuthRequired,
    appleConnectionBlocked,
    loading: polling.loading,
    loadError: polling.loadError,
    detailLoadedOnce: polling.detailLoadedOnce,
    isAccountNotFound: polling.isAccountNotFound,
    availableAccounts: polling.availableAccounts,
    isViewActive: polling.isViewActive,
    isCurrentAccount: polling.isCurrentAccount,
    loadDetail: polling.loadDetail,
    groupsError: aliasesDomain.groupsError,
    aliasFormRef: aliasesDomain.aliasFormRef,
    aliasFormError: aliasesDomain.aliasFormError,
    manualAliasLoading: aliasesDomain.manualAliasLoading,
    batchOperationLoading: aliasesDomain.batchOperationLoading,
    aliasDrag: aliasesDomain.aliasDrag,
    hmeAutoConnecting: appleAuth.hmeAutoConnecting,
    appleAuthVisible: appleAuth.appleAuthVisible,
    appleAuthError: appleAuth.appleAuthError,
    appleAuthDialogRef: appleAuth.appleAuthDialogRef,
    appleVerificationForm: appleAuth.appleVerificationForm,
    appleCodeMethod: appleAuth.appleCodeMethod,
    appleCodePhoneId: appleAuth.appleCodePhoneId,
    openAppleLogin: appleAuth.openAppleLogin,
    loadHMEConnection: appleAuth.loadHMEConnection,
    triggerAutoHMEConnect: appleAuth.triggerAutoHMEConnect,
    disconnectAppleSession: mailSync.disconnectAppleSession,
    randomAliasCount: autoCreationDomain.randomAliasCount,
    randomAliasError: autoCreationDomain.randomAliasError,
    autoCreationControlDisabled: autoCreationDomain.autoCreationControlDisabled,
    performSetAutoCreation: autoCreationDomain.performSetAutoCreation,
    editAccount,
    removeAccount,
    receptionProps,
    receptionEvents,
    workspaceProps,
    workspaceEvents,
    dialogsProps,
    dialogsEvents,
  };
}
