import { ElMessage, ElMessageBox } from "element-plus";
import { computed, reactive, ref } from "vue";

import * as adminApi from "../../api/admin.js";
import {
  createAlias,
  deleteAlias,
  getAliasDeletionJob,
  getLatestAliasDeletionJob,
  getMailGroups,
  moveAliasToGroup as moveAliasToGroupRequest,
  rotateAlias,
  setAliasEnabled,
  startAliasDeletionJob,
  updateAlias,
} from "../../api/admin.js";
import { apiRequest } from "../../api/client.js";
import { tt } from "../../i18n/index.js";
import {
  ALIAS_EXPORT_IMAP,
  ALIAS_EXPORT_OTP,
  buildAliasExportText,
} from "../../utils/aliasExport.js";
import {
  createAliasDeletionController,
  createAliasDeletionStorage,
  isAliasDeletionJobActive,
  isAliasDeletionJobTerminal,
} from "../../utils/aliasDeletionJob.js";
import {
  createActionLock,
  createLatestRequestGate,
} from "../../utils/asyncState.js";
import { createCheckboxDragSelection } from "../../utils/checkboxDragSelection.js";
import { buildRecentMailDirectLink, copyText } from "../../utils/clipboard.js";
import {
  confirmationCancelled,
  showRequestError,
  successMessage,
} from "../../utils/feedback.js";
import { ADMIN_BASE_PATH } from "../../utils/runtimePath.js";
import { isAppleSessionInvalid } from "./useAccountMailSync.js";

export function isAliasConfirmationPending(item) {
  return (
    !item?.enabled &&
    String(item?.lastSyncError || "").trim() === "APPLE_ALIAS_CONFIRMATION_PENDING"
  );
}

export function isAliasV2(item) {
  if (isAliasConfirmationPending(item) || item?.credentialMode === "legacy") {
    return false;
  }
  if (item?.apiKey && item?.imapPassword && item?.clientId && item?.refreshToken) {
    return true;
  }
  if (item?.canRevealCredentials === false) {
    return false;
  }
  if (item?.hasImapPassword !== undefined || item?.hasOauthCredentials !== undefined) {
    return Boolean(item?.hasImapPassword && item?.hasOauthCredentials);
  }
  return item?.credentialMode === "v2" && Number(item?.credentialVersion) > 0;
}

export function isLegacyDirectLinkAvailable(item) {
  if (isAliasConfirmationPending(item) || item?.credentialMode !== "legacy") {
    return false;
  }
  if (item?.directLinkPath) {
    return true;
  }
  if (item?.canRevealCredentials === false) {
    return false;
  }
  if (item?.hasLegacyDirectLink !== undefined) {
    return Boolean(item?.hasLegacyDirectLink);
  }
  return Boolean(item?.id);
}

export function aliasRotationLabel(item) {
  return item?.credentialMode === "v2"
    ? tt("更换全部密钥", "Rotate All Keys")
    : tt("更换 API Key", "Rotate API Key");
}

export const aliasColumns = Object.freeze([
  { key: "selection", title: "", width: 42, minWidth: 42, align: "center" },
  { key: "address", dataKey: "address", get title() { return tt("隐私邮箱", "Hide My Email"); }, width: 184, minWidth: 168, flexGrow: 1.0 },
  { key: "group", get title() { return tt("分组", "Group"); }, width: 98, minWidth: 92, flexGrow: 0.4 },
  { key: "latestReceivedAt", dataKey: "latestReceivedAt", get title() { return tt("最新邮件", "Latest Mail"); }, width: 138, minWidth: 132, flexGrow: 0.4 },
  { key: "syncStatus", get title() { return tt("同步状态", "Sync Status"); }, width: 196, minWidth: 188, flexGrow: 0.75 },
  { key: "enabled", dataKey: "enabled", get title() { return tt("启用", "Enabled"); }, width: 64, minWidth: 60, align: "center" },
  { key: "actions", get title() { return tt("复制 / 操作", "Copy / Actions"); }, width: 396, minWidth: 388, align: "right", fixed: "right" },
]);

export function useAliasNoteEditor({
  getCsrfToken,
  canEditAlias = () => true,
  onUpdated,
  onBeginMutation,
  onSessionInvalid,
} = {}) {
  const noteDialogVisible = ref(false);
  const editingNoteAlias = ref(null);
  const noteDraft = ref("");
  const noteSaving = ref(false);
  const noteError = ref(null);
  const noteLock = createActionLock();

  function openEditNoteDialog(alias) {
    if (!alias?.id) return;
    if (!canEditAlias(alias)) {
      ElMessage({ type: "warning", message: tt("没有权限修改备注。", "No permission to edit this note.") });
      return;
    }
    editingNoteAlias.value = alias;
    noteDraft.value = String(alias.label || "");
    noteError.value = null;
    noteDialogVisible.value = true;
  }

  async function saveAliasNote(draftValue = noteDraft.value) {
    const target = editingNoteAlias.value;
    if (!target?.id || noteSaving.value) return false;
    if (!canEditAlias(target)) {
      ElMessage({ type: "warning", message: tt("没有权限修改备注。", "No permission to edit this note.") });
      return false;
    }
    const nextLabel = Array.from(String(draftValue ?? "").trim()).slice(0, 120).join("");
    if (!noteLock.acquire(target.id)) return false;
    noteSaving.value = true;
    noteError.value = null;
    onBeginMutation?.();
    try {
      const updated = await updateAlias(target.id, { label: nextLabel }, getCsrfToken?.() || "");
      const resolvedLabel = updated?.label !== undefined ? updated.label : nextLabel;
      const merged = { ...target, ...updated };
      for (const key of [
        "apiKey", "apiKeyPrefix", "imapPassword", "clientId", "refreshToken",
        "otpUrlPath", "inboxSharePath", "directLinkPath", "legacyDirectLinkPath",
        "accountEmail", "groupName",
      ]) {
        if (!updated?.[key] && target?.[key]) merged[key] = target[key];
      }
      merged.label = resolvedLabel;
      onUpdated?.(merged, target);
      noteDialogVisible.value = false;
      editingNoteAlias.value = null;
      successMessage(
        resolvedLabel
          ? tt("备注已更新。", "Note updated.")
          : tt("备注已清空。", "Note cleared."),
      );
      return true;
    } catch (error) {
      if (error?.code === "AUTH_REQUIRED" || error?.code === "SESSION_EXPIRED") onSessionInvalid?.();
      noteError.value = error;
      showRequestError(error, tt("备注保存失败，请重试。", "Failed to save note. Please retry."));
      return false;
    } finally {
      noteSaving.value = false;
      noteLock.release(target.id);
    }
  }

  return { noteDialogVisible, editingNoteAlias, noteDraft, noteSaving, noteError, openEditNoteDialog, saveAliasNote };
}

export function useAccountAliases({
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
  loading,
  loadError,
  isViewActive,
  detailRouteKey,
  isCurrentAccount,
  detailRequestKey,
  invalidateDetailRequests,
  beginDetailMutation,
  getDetailMutationPending,
  loadDetail,
  openAppleLogin,
  redirectExpiredSession,
}) {
  const batchDeleteConfirming = ref(false);
  const groups = ref([]);
  const groupsLoading = ref(false);
  const groupsError = ref(null);
  const groupMoveLoading = reactive({});
  const createLoading = ref(false);
  const aliasFormRef = ref(null);
  const aliasFormError = ref(null);
  const manualAliasLoading = ref(false);
  const batchOperationLoading = ref(false);
  const copyLoading = reactive({});
  const toggleLoading = reactive({});
  const rotateLoading = reactive({});
  const deleteLoading = reactive({});
  const aliasForm = reactive({ address: "", label: "" });

  const groupsLoadGate = createLatestRequestGate();
  let createGeneration = 0;
  const aliasActionLock = createActionLock();
  let deletionController = null;

  const selectedAliasIds = computed(() => [...selectedAliasRecords.value.keys()]);
  const hasAliasSearch = computed(() =>
    Boolean(aliasQueryDraft.value.trim() || appliedAliasQuery.value || aliasEnabledFilter.value),
  );
  const selectableAliases = computed(() =>
    aliases.value.filter(
      (alias) => String(alias.accountId) === detailRouteKey() && !isAliasConfirmationPending(alias),
    ),
  );
  const allAliasesSelected = computed(
    () =>
      selectedAliasRecords.value.size > 0 &&
      selectableAliases.value.length > 0 &&
      selectableAliases.value.every((alias) => selectedAliasRecords.value.has(alias.id)),
  );
  const someAliasesSelected = computed(
    () =>
      selectedAliasRecords.value.size > 0 &&
      selectableAliases.value.some((a) => selectedAliasRecords.value.has(a.id)) &&
      !allAliasesSelected.value,
  );
  const aliasSelectionBusy = computed(
    () => loading.value || batchDeleteConfirming.value || deletionState.value.blocked,
  );
  const visibleAliasColumns = computed(() => {
    const columns = aliasColumns.map((column) => ({ ...column, title: column.title }));
    return isCustomMailbox.value ? columns.filter((column) => column.key !== "selection") : columns;
  });

  const aliasDrag = createCheckboxDragSelection({
    getContainer: () => aliasSelectionContainer.value,
    getSelected: () => selectedAliasIds.value,
    isDisabled: (id) =>
      aliasSelectionBusy.value || aliases.value.some((a) => a.id === id && isAliasConfirmationPending(a)),
    onChange: (ids) => {
      const next = new Map(selectedAliasRecords.value);
      const selected = new Set(ids);
      for (const row of selectableAliases.value) {
        if (selected.has(row.id)) next.set(row.id, row);
        else next.delete(row.id);
      }
      selectedAliasRecords.value = next;
    },
    onActiveChange: (active) => {
      aliasSelectionActive.value = active;
    },
  });

  function clearAliasSelection() {
    aliasDrag?.stop();
    selectedAliasRecords.value = new Map();
  }

  function setAliasSelected(alias, checked) {
    if (aliasSelectionBusy.value || !selectableAliases.value.some((item) => item.id === alias.id)) return;
    const next = new Map(selectedAliasRecords.value);
    if (checked) next.set(alias.id, alias);
    else next.delete(alias.id);
    selectedAliasRecords.value = next;
  }

  function setAllAliasesSelected(checked) {
    if (aliasSelectionBusy.value) return;
    const next = new Map(selectedAliasRecords.value);
    for (const alias of selectableAliases.value) {
      if (checked) next.set(alias.id, alias);
      else next.delete(alias.id);
    }
    selectedAliasRecords.value = next;
  }

  function invertCurrentPageSelection() {
    if (aliasSelectionBusy.value) return;
    const next = new Map(selectedAliasRecords.value);
    for (const alias of selectableAliases.value) {
      if (next.has(alias.id)) next.delete(alias.id);
      else next.set(alias.id, alias);
    }
    selectedAliasRecords.value = next;
  }

  function resetAliasSearchResults() {
    clearAliasSelection();
    currentPage.value = 1;
    aliases.value = [];
    total.value = 0;
    loadError.value = null;
    invalidateDetailRequests();
    void loadDetail();
  }

  function applyAliasSearch() {
    const query = aliasQueryDraft.value.trim();
    if (query === appliedAliasQuery.value) return;
    appliedAliasQuery.value = query;
    resetAliasSearchResults();
  }

  function clearAliasSearch() {
    if (!hasAliasSearch.value) return;
    aliasQueryDraft.value = "";
    appliedAliasQuery.value = "";
    aliasEnabledFilter.value = "";
    resetAliasSearchResults();
  }

  function applyAliasEnabledFilter() {
    resetAliasSearchResults();
  }

  function replaceAlias(updated) {
    aliases.value = aliases.value.map((item) => (item.id === updated.id ? { ...item, ...updated } : item));
  }

  const noteEditor = useAliasNoteEditor({
    getCsrfToken: () => auth.state.csrfToken,
    canEditAlias: (alias) => {
      const targetAccountId = alias?.accountId ?? account.value?.id;
      if (typeof auth.canAccount !== "function") return true;
      return auth.canAccount(targetAccountId, "manage_account") || auth.canAccount(targetAccountId, "write_hme_family");
    },
    onBeginMutation: () => beginDetailMutation(),
    onUpdated: (updated) => {
      if (isCurrentAccount(account.value?.id)) replaceAlias(updated);
    },
    onSessionInvalid: () => redirectExpiredSession(),
  });

  function isSessionInvalid(error) {
    return error?.code === "AUTH_REQUIRED" || error?.code === "SESSION_EXPIRED";
  }

  async function loadMailGroups({ silent = false } = {}) {
    const ticket = groupsLoadGate.begin("groups");
    if (!silent) {
      groupsLoading.value = true;
      groupsError.value = null;
    }
    try {
      const nextGroups = await getMailGroups();
      if (!groupsLoadGate.isCurrent(ticket, "groups")) return false;
      groups.value = nextGroups;
      groupsError.value = null;
      return true;
    } catch (error) {
      if (!silent && groupsLoadGate.isCurrent(ticket, "groups")) {
        groupsError.value = error;
      }
      return false;
    } finally {
      if (groupsLoadGate.isCurrent(ticket, "groups")) {
        groupsLoading.value = false;
      }
    }
  }

  async function addAlias() {
    const accountId = account.value?.id;
    if (!accountId || createLoading.value || !isCurrentAccount(accountId)) return;
    const ticket = ++createGeneration;
    const current = () => ticket === createGeneration && isCurrentAccount(accountId);
    beginDetailMutation();
    createLoading.value = true;
    try {
      aliasFormError.value = null;
      const valid = await aliasFormRef.value?.validate().catch(() => false);
      if (!valid || !current()) return;
      await createAlias(
        accountId,
        { address: aliasForm.address.trim(), label: aliasForm.label.trim() },
        auth.state.csrfToken,
      );
      if (!current()) return;
      await loadDetail();
      if (!current()) return;
      Object.assign(aliasForm, { address: "", label: "" });
      aliasFormRef.value?.resetFields();
      successMessage(tt("已添加隐私邮箱，可在列表中复制密钥。", "Alias added. Copy credentials from the list."));
    } catch (error) {
      if (!current()) return;
      aliasFormError.value = error;
      if (isSessionInvalid(error)) redirectExpiredSession();
    } finally {
      if (current()) createLoading.value = false;
    }
  }

  async function rotateKey(alias) {
    if (isAliasConfirmationPending(alias) || !aliasActionLock.acquire(alias.id)) return;
    beginDetailMutation();
    const accountId = account.value.id;
    let sessionInvalid = false;
    rotateLoading[alias.id] = true;
    const rotateCompleteBundle = alias?.credentialMode === "v2";
    try {
      await ElMessageBox.confirm(
        rotateCompleteBundle
          ? tt(
            "更换后，旧 API Key、取码链接、IMAP 密码和令牌都会失效。确定继续吗？",
            "Old API key, code link, IMAP password, and tokens will stop working. Continue?",
          )
          : tt(
            "更换后，旧 API Key 和直达链接会失效，邮件已读状态不变。确定继续吗？",
            "Old API key and direct link will stop working; read states stay unchanged. Continue?",
          ),
        tt("{action}：{address}", "{action}: {address}", {
          action: aliasRotationLabel(alias),
          address: alias.address,
        }),
        {
          type: "warning",
          confirmButtonText: tt("继续更换", "Rotate"),
          cancelButtonText: tt("取消", "Cancel"),
          autofocus: false,
        },
      );
      if (!isCurrentAccount(accountId)) return;
      const result = await rotateAlias(alias.id, auth.state.csrfToken, alias.credentialMode);
      if (!isCurrentAccount(accountId)) return;
      replaceAlias({ ...result.alias, apiKey: result.apiKey || result.alias.apiKey });
      successMessage(
        rotateCompleteBundle
          ? tt("全部密钥已更换，旧密钥已失效。", "All keys rotated. Old keys are revoked.")
          : tt("API Key 已更换，请在列表中复制新密钥。", "API Key rotated. Copy the new key from the list."),
      );
    } catch (error) {
      if (confirmationCancelled(error)) return;
      sessionInvalid = isSessionInvalid(error);
      if (!isCurrentAccount(accountId)) return;
      showRequestError(
        error,
        rotateCompleteBundle
          ? tt("更换全部密钥失败，请重试。", "Failed to rotate all keys. Please retry.")
          : tt("更换 API Key 失败，请重试。", "Failed to rotate API Key. Please retry."),
      );
    } finally {
      delete rotateLoading[alias.id];
      aliasActionLock.release(alias.id);
      if (sessionInvalid) redirectExpiredSession();
    }
  }

  function isCopying(alias) {
    return Boolean(
      copyLoading[`${alias?.id}:otp`] ||
        copyLoading[`${alias?.id}:imap`] ||
        copyLoading[`${alias?.id}:legacy-link`],
    );
  }

  function isAliasActionBusy(alias) {
    const id = alias?.id;
    return Boolean(
      batchDeleteConfirming.value ||
        deletionState.value.blocked ||
        isCopying(alias) ||
        toggleLoading[id] ||
        rotateLoading[id] ||
        deleteLoading[id] ||
        groupMoveLoading[id],
    );
  }

  function hasAliasSecretsForFormat(alias, format) {
    if (format === ALIAS_EXPORT_OTP) {
      return Boolean(alias?.otpUrlPath || alias?.directLinkPath || alias?.legacyDirectLinkPath);
    }
    if (format === ALIAS_EXPORT_IMAP) {
      return Boolean(alias?.imapPassword && alias?.clientId && alias?.refreshToken);
    }
    return Boolean(alias?.apiKey && alias?.otpUrlPath);
  }

  async function ensureAliasRevealed(alias, accountId) {
    if (!alias?.id) return alias;
    let revealedRaw = null;
    if (typeof adminApi.revealAliasCredentials === "function") {
      const res = await adminApi.revealAliasCredentials(alias.id, auth.state.csrfToken);
      revealedRaw = res?.alias || res || null;
    } else {
      const data = await apiRequest(`/aliases/${encodeURIComponent(alias.id)}/reveal`, {
        method: "POST",
        body: {},
        csrfToken: auth.state.csrfToken,
      });
      revealedRaw = data?.alias || data || null;
    }
    if (!revealedRaw) return alias;
    const normalized =
      typeof adminApi.normalizeAlias === "function"
        ? adminApi.normalizeAlias(revealedRaw)
        : revealedRaw;
    const merged = {
      ...alias,
      ...normalized,
      apiKey: normalized.apiKey || alias.apiKey || "",
      imapPassword: normalized.imapPassword || alias.imapPassword || "",
      clientId: normalized.clientId || alias.clientId || "",
      refreshToken: normalized.refreshToken || alias.refreshToken || "",
      otpUrlPath: normalized.otpUrlPath || alias.otpUrlPath || "",
      inboxSharePath: normalized.inboxSharePath || alias.inboxSharePath || "",
      directLinkPath: normalized.directLinkPath || alias.directLinkPath || "",
      legacyDirectLinkPath: normalized.legacyDirectLinkPath || alias.legacyDirectLinkPath || "",
    };
    if (isCurrentAccount(accountId)) replaceAlias(merged);
    return merged;
  }

  async function copyAliasCredentials(alias, format) {
    const loadingKey = `${alias?.id}:${format}`;
    if (isAliasConfirmationPending(alias) || !aliasActionLock.acquire(alias.id)) return;
    const accountId = account.value.id;
    copyLoading[loadingKey] = true;
    try {
      const resolvedAlias = hasAliasSecretsForFormat(alias, format)
        ? alias
        : await ensureAliasRevealed(alias, accountId);
      if (!isCurrentAccount(accountId)) return;
      const copied = await copyText(buildAliasExportText([resolvedAlias], format));
      if (!isCurrentAccount(accountId)) return;
      if (!copied) {
        ElMessage({
          type: "error",
          message: tt("复制失败，请检查剪贴板权限。", "Copy failed. Check clipboard permissions."),
          grouping: true,
        });
        return;
      }
      successMessage(
        format === ALIAS_EXPORT_OTP
          ? tt("已复制取码链接。", "Code link copied.")
          : tt("已复制 IMAP/OAuth 信息。", "IMAP/OAuth credentials copied."),
      );
    } catch {
      if (!isCurrentAccount(accountId)) return;
      ElMessage({
        type: "error",
        message: tt("复制失败，请刷新后重试。", "Copy failed. Refresh and retry."),
        grouping: true,
      });
    } finally {
      delete copyLoading[loadingKey];
      aliasActionLock.release(alias.id);
    }
  }

  async function copyLegacyDirectLink(alias) {
    const lockKey = `${alias?.id}:legacy-link`;
    if (!isLegacyDirectLinkAvailable(alias) || !aliasActionLock.acquire(alias.id)) return;
    const accountId = account.value.id;
    copyLoading[lockKey] = true;
    try {
      const resolvedAlias = alias?.directLinkPath ? alias : await ensureAliasRevealed(alias, accountId);
      if (!isCurrentAccount(accountId)) return;
      const copied = await copyText(buildRecentMailDirectLink(resolvedAlias.directLinkPath));
      if (!isCurrentAccount(accountId)) return;
      if (!copied) throw new Error("clipboard rejected copy");
      successMessage(tt("已复制旧直达链接。", "Legacy link copied."));
    } catch {
      if (!isCurrentAccount(accountId)) return;
      ElMessage({
        type: "error",
        message: tt("旧直达链接复制失败，请刷新后重试。", "Failed to copy legacy link. Refresh and retry."),
        grouping: true,
      });
    } finally {
      delete copyLoading[lockKey];
      aliasActionLock.release(alias.id);
    }
  }

  async function toggleAlias(alias, enabled) {
    if (
      !alias.accountEnabled ||
      isAliasConfirmationPending(alias) ||
      alias.configuredEnabled === enabled ||
      !aliasActionLock.acquire(alias.id)
    ) {
      return;
    }
    beginDetailMutation();
    const accountId = account.value.id;
    toggleLoading[alias.id] = true;
    try {
      const updated = await setAliasEnabled(alias.id, Boolean(enabled), auth.state.csrfToken);
      if (!isCurrentAccount(accountId)) return;
      replaceAlias(updated);
      if (aliasEnabledFilter.value !== "") await loadDetail();
      successMessage(enabled ? tt("已启用。", "Alias enabled.") : tt("已停用。", "Alias disabled."));
    } catch (error) {
      if (!isCurrentAccount(accountId)) return;
      showRequestError(error, tt("状态更新失败，请重试。", "Failed to update status. Please retry."));
    } finally {
      delete toggleLoading[alias.id];
      aliasActionLock.release(alias.id);
    }
  }

  async function moveAliasToGroup(alias, groupValue) {
    if (!alias || !aliasActionLock.acquire(alias.id)) return;
    beginDetailMutation();
    groupMoveLoading[alias.id] = true;
    const accountId = account.value?.id;
    try {
      const updated = await moveAliasToGroupRequest(
        alias.id,
        groupValue === "" || groupValue == null ? null : groupValue,
        auth.state.csrfToken,
      );
      if (!isCurrentAccount(accountId)) return;
      replaceAlias(updated);
      await loadMailGroups();
      successMessage(tt("分组已更新。", "Group updated."));
    } catch (error) {
      if (isCurrentAccount(accountId)) {
        showRequestError(error, tt("切换分组失败，请重试。", "Failed to move group. Please retry."));
      }
    } finally {
      delete groupMoveLoading[alias.id];
      aliasActionLock.release(alias.id);
    }
  }

  async function removeAlias(alias) {
    if (isAliasConfirmationPending(alias) || !aliasActionLock.acquire(alias.id)) return;
    beginDetailMutation();
    const accountId = account.value.id;
    deleteLoading[alias.id] = true;
    const customMailbox = isCustomMailbox.value;
    try {
      await ElMessageBox.confirm(
        customMailbox
          ? tt(
            "将永久删除此邮箱及本地所有相关数据，无法恢复。确定继续吗？",
            "Permanently delete this address and all local data. This cannot be undone. Continue?",
          )
          : tt(
            "将从 iCloud 永久删除此邮箱及本地所有相关数据，无法恢复。确定继续吗？",
            "Permanently delete this alias from iCloud and remove all local data. This cannot be undone. Continue?",
          ),
        customMailbox
          ? tt("永久删除 {address}", "Delete {address}", { address: alias.address })
          : tt("从 iCloud 删除 {address}", "Delete {address} from iCloud", { address: alias.address }),
        {
          type: "warning",
          confirmButtonText: tt("永久删除", "Delete"),
          cancelButtonText: tt("取消", "Cancel"),
          confirmButtonClass: "el-button--danger",
          autofocus: false,
        },
      );
      if (!isCurrentAccount(accountId)) return;
      await deleteAlias(alias.id, auth.state.csrfToken);
      if (!isCurrentAccount(accountId)) return;
      await loadDetail();
      if (!isCurrentAccount(accountId)) return;
      successMessage(
        customMailbox
          ? tt("邮箱已永久删除。", "Address deleted.")
          : tt("邮箱已从 iCloud 和本地删除。", "Alias deleted from iCloud and locally."),
      );
    } catch (error) {
      if (confirmationCancelled(error)) return;
      if (!isCurrentAccount(accountId)) return;
      if (isAppleSessionInvalid(error)) {
        if (appleSession.value) appleSession.value = { ...appleSession.value, status: "expired" };
        openAppleLogin({ error });
        return;
      }
      showRequestError(error, tt("删除失败，本地记录已保留，请重试。", "Delete failed. Local record kept; please retry."));
    } finally {
      delete deleteLoading[alias.id];
      aliasActionLock.release(alias.id);
    }
  }

  async function deleteSelectedAliases() {
    if (!isViewActive() || !auth.state.username || isCustomMailbox.value || loading.value || getDetailMutationPending()) return;
    const ids = [...selectedAliasIds.value];
    if (!ids.length) return;
    const controller = deletionController;
    const username = auth.state.username;
    const contextKey = detailRequestKey();
    batchDeleteConfirming.value = true;
    beginDetailMutation();
    try {
      await ElMessageBox.confirm(
        tt(
          "将从 iCloud 永久删除所选 {count} 个邮箱，并清除本地记录。删除后无法恢复。",
          "Permanently delete {count} selected alias(es) from iCloud and clear local records. This cannot be undone.",
          { count: ids.length },
        ),
        tt("批量永久删除", "Delete Selected"),
        {
          type: "warning",
          confirmButtonText: tt("永久删除", "Delete"),
          cancelButtonText: tt("取消", "Cancel"),
          confirmButtonClass: "el-button--danger",
          autofocus: false,
        },
      );
      if (
        !isViewActive() ||
        controller !== deletionController ||
        username !== auth.state.username ||
        contextKey !== detailRequestKey() ||
        deletionState.value.blocked ||
        ids.length !== selectedAliasIds.value.length ||
        !ids.every((id) => selectedAliasRecords.value.has(id))
      ) {
        return;
      }
      await controller.submit(ids, auth.state.csrfToken);
    } catch (error) {
      if (!confirmationCancelled(error)) {
        showRequestError(error, tt("批量删除提交失败。", "Failed to submit batch deletion."));
      }
    } finally {
      batchDeleteConfirming.value = false;
      if (isViewActive()) void loadDetail({ silent: true });
    }
  }

  function makeDeletionController() {
    const username = auth.state.username;
    let refreshedTerminal = "";
    const seenActiveJobs = new Set();
    return createAliasDeletionController({
      startJob: startAliasDeletionJob,
      getJob: getAliasDeletionJob,
      getLatestJob: getLatestAliasDeletionJob,
      storage: createAliasDeletionStorage(ADMIN_BASE_PATH, username),
      onChange: (state) => {
        if (!isViewActive() || auth.state.username !== username) return;
        const previousJob = deletionState.value.job;
        if (state.job && (isAliasDeletionJobActive(state.job) || state.uncertain || state.submitting)) {
          seenActiveJobs.add(state.job.jobId);
        }
        deletionState.value = state;
        if (state.job && state.job.jobId !== previousJob?.jobId) clearAliasSelection();
        const terminalKey = isAliasDeletionJobTerminal(state.job)
          ? `${state.job.jobId}:${state.job.status}:${state.job.processed}`
          : "";
        if (terminalKey && state.job && seenActiveJobs.has(state.job.jobId) && !state.blocked && terminalKey !== refreshedTerminal) {
          refreshedTerminal = terminalKey;
          seenActiveJobs.delete(state.job.jobId);
          clearAliasSelection();
          void loadDetail({ silent: true });
        }
      },
    });
  }

  function initDeletionController() {
    deletionController?.stop();
    deletionController = makeDeletionController();
    deletionState.value = deletionController.getState();
    if (isViewActive() && auth.state.username) void deletionController.start();
  }

  function refreshDeletionJob() {
    return deletionController?.refresh({ latest: true });
  }

  function acknowledgeDeletionState() {
    if (!deletionController?.acknowledgeUnmatched()) return;
    clearAliasSelection();
    void loadDetail();
  }

  function hasPendingAliasMutations() {
    return (
      batchDeleteConfirming.value ||
      deletionState.value.blocked ||
      manualAliasLoading.value ||
      createLoading.value ||
      noteEditor.noteSaving.value ||
      Object.keys(groupMoveLoading).length > 0 ||
      aliasActionLock.hasAny()
    );
  }

  function resetAliasStateForAccountChange() {
    createGeneration++;
    createLoading.value = false;
    aliasFormError.value = null;
    Object.assign(aliasForm, { address: "", label: "" });
    groupsLoadGate.invalidate();
    groupsLoading.value = false;
    groupsError.value = null;
    clearAliasSelection();
    manualAliasLoading.value = false;
    batchOperationLoading.value = false;
    noteEditor.noteDialogVisible.value = false;
    noteEditor.editingNoteAlias.value = null;
  }

  function stopDeletionPolling() {
    deletionController?.stop();
  }

  function disposeAliases() {
    createGeneration++;
    aliasDrag.stop();
    deletionController?.stop();
    groupsLoadGate.deactivate();
  }

  return {
    batchDeleteConfirming, groups, groupsLoading, groupsError, groupMoveLoading,
    createLoading, aliasFormRef, aliasFormError, manualAliasLoading, batchOperationLoading,
    copyLoading, toggleLoading, rotateLoading, deleteLoading, aliasForm,
    selectedAliasIds, hasAliasSearch, selectableAliases, allAliasesSelected,
    someAliasesSelected, aliasSelectionBusy, visibleAliasColumns, aliasDrag,
    ...noteEditor,
    clearAliasSelection, setAliasSelected, setAllAliasesSelected, invertCurrentPageSelection,
    resetAliasSearchResults, applyAliasSearch, clearAliasSearch, applyAliasEnabledFilter,
    loadMailGroups, addAlias, rotateKey, isAliasActionBusy,
    copyAliasCredentials, copyLegacyDirectLink, toggleAlias, moveAliasToGroup,
    removeAlias, deleteSelectedAliases, initDeletionController, refreshDeletionJob, stopDeletionPolling,
    acknowledgeDeletionState, hasPendingAliasMutations, resetAliasStateForAccountChange, disposeAliases,
  };
}
