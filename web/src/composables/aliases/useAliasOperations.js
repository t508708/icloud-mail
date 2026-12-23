import { ElMessage, ElMessageBox } from "element-plus";
import { computed, reactive, ref, watch } from "vue";
import { tt } from "../../i18n/index.js";

import {
  createAlias,
  createAliasNow,
  createMailGroup,
  deleteAlias,
  moveAliasToGroup,
  setAliasEnabled,
  updateAlias,
  updateMailGroup,
} from "../../api/admin.js";
import { createAliasDeletionVisibility } from "../../utils/aliasDeletionVisibility.js";
import { createActionLock } from "../../utils/asyncState.js";
import {
  confirmationCancelled,
  showRequestError,
  successMessage,
} from "../../utils/feedback.js";
import {
  isAliasConfirmationPending,
  parseRouteAccountId,
  parseRouteAliasQuery,
} from "./aliasPredicates.js";

function mergeAliasNotePatch(existing, updated, nextLabel) {
  const merged = { ...existing, ...updated };
  for (const key of [
    "apiKey", "apiKeyPrefix", "imapPassword", "clientId", "refreshToken",
    "otpUrlPath", "inboxSharePath", "directLinkPath", "legacyDirectLinkPath",
    "accountEmail", "groupName",
  ]) {
    if (!updated?.[key] && existing?.[key]) merged[key] = existing[key];
  }
  merged.label = updated?.label !== undefined ? updated.label : nextLabel;
  return merged;
}

export function batchDeleteAccountState(detail) {
  const account = detail?.account;
  const mailboxType = String(account?.mailboxType || "")
    .trim()
    .toLowerCase();
  const status = String(account?.lastSyncStatus || "")
    .trim()
    .toLowerCase();
  const syncError = String(account?.lastSyncError || "").trim();
  if (mailboxType !== "icloud") return "custom";
  if (status === "error" || syncError) return "error";
  if (detail?.appleSession?.status !== "authenticated") return "login";
  return "ok";
}

export function useAliasDeletionState() {
  const deletionState = ref({});
  const deletionResultsExpanded = ref(false);
  const deletionProgressVisible = ref(false);
  const deletionVisibility = createAliasDeletionVisibility({
    onChange: (visible) => {
      deletionProgressVisible.value = visible;
    },
  });
  watch(
    () => deletionState.value,
    (state) => deletionVisibility.update(state),
    { immediate: true, deep: true },
  );

  const deletionJob = computed(() => deletionState.value.job);
  const deletionJobBlocked = computed(() => deletionState.value.blocked);
  const deletionPercentage = computed(() => deletionJob.value?.requested
    ? Math.min(100, Math.max(0, deletionJob.value.processed / deletionJob.value.requested * 100))
    : 0);
  const deletionRecentFailures = computed(() =>
    (deletionJob.value?.results || []).filter((item) => !item.deleted).slice(-5).reverse(),
  );
  const deletionWaits = computed(() => deletionJob.value?.status === "running"
    ? deletionJob.value.waits || []
    : []);
  const deletionJobType = computed(() => {
    if (deletionState.value.uncertain || deletionWaits.value.length || deletionJob.value?.failed || deletionJob.value?.status === "interrupted") return "warning";
    return deletionJob.value?.status === "completed" ? "success" : "info";
  });
  const deletionStatusLabel = computed(() => {
    if (deletionState.value.submitting) return tt("提交中", "Submitting");
    if (deletionState.value.uncertain) return tt("结果待确认", "Needs check");
    if (deletionState.value.recovering) return tt("恢复中", "Recovering");
    if (deletionWaits.value.length) return tt("运行中（限流等待）", "Running (rate-limited)");
    return {
      queued: tt("排队中", "Queued"),
      running: tt("运行中", "Running"),
      completed: tt("已完成", "Done"),
      interrupted: tt("已中断", "Interrupted"),
    }[deletionJob.value?.status] || tt("查询中", "Checking");
  });

  return {
    deletionState,
    deletionResultsExpanded,
    deletionProgressVisible,
    deletionVisibility,
    deletionJob,
    deletionJobBlocked,
    deletionPercentage,
    deletionRecentFailures,
    deletionWaits,
    deletionJobType,
    deletionStatusLabel,
  };
}

export function useAliasCrudAndGroups({
  auth,
  aliases,
  groups,
  selectedAccountId,
  beginAliasMutation,
  loadAliases,
  loadGroups,
}) {
  const groupDialogVisible = ref(false);
  const groupNameDraft = ref("");
  const editingGroupId = ref(null);
  const groupSaving = ref(false);
  const groupDeletingId = ref(null);

  const createDialogVisible = ref(false);
  const creatingAlias = ref(false);
  const createError = ref(null);

  const noteDialogVisible = ref(false);
  const editingNoteAlias = ref(null);
  const noteDraft = ref("");
  const noteSaving = ref(false);
  const noteError = ref(null);

  const togglingAliasIds = reactive({});
  const deletingSingleIds = reactive({});
  const rowActionLock = createActionLock();
  let crudActive = true;

  function deactivate() {
    crudActive = false;
  }

  function openGroupDialog(group = null) {
    editingGroupId.value = group?.id ?? null;
    groupNameDraft.value = group?.name || "";
    groupDialogVisible.value = true;
  }

  function editGroup(group) {
    openGroupDialog(group);
  }

  function cancelGroupEdit() {
    editingGroupId.value = null;
    groupNameDraft.value = "";
  }

  async function saveGroup() {
    const name = groupNameDraft.value.trim();
    if (!name || groupSaving.value) return;
    beginAliasMutation();
    groupSaving.value = true;
    try {
      if (editingGroupId.value) {
        const updated = await updateMailGroup(
          editingGroupId.value,
          name,
          auth.state.csrfToken,
        );
        if (!crudActive) return;
        groups.value = groups.value
          .map((group) => (group.id === updated.id ? updated : group))
          .sort((left, right) => left.name.localeCompare(right.name));
        successMessage(tt("分组已更新。", "Group updated."));
      } else {
        const created = await createMailGroup(name, auth.state.csrfToken);
        if (!crudActive) return;
        groups.value = [...groups.value, created].sort((left, right) =>
          left.name.localeCompare(right.name),
        );
        successMessage(tt("分组已创建。", "Group created."));
      }
      cancelGroupEdit();
      await loadAliases();
    } catch (error) {
      if (!crudActive) return;
      showRequestError(error, tt("保存分组失败，请重试。", "Failed to save group."));
    } finally {
      if (crudActive) groupSaving.value = false;
    }
  }

  function openCreateDialog() {
    createError.value = null;
    createDialogVisible.value = true;
  }

  async function submitCreateAlias(payload = {}) {
    if (creatingAlias.value) return false;
    const accountId = payload.accountId || selectedAccountId.value;
    if (!accountId) {
      ElMessage.warning(tt("请先选择 Apple 主号。", "Select an Apple account first."));
      return false;
    }
    const mode = payload.mode === "manual" ? "manual" : "apple_random";
    if (mode === "manual" && !String(payload.address || "").trim()) {
      ElMessage.warning(tt("请输入邮箱地址。", "Enter an email address."));
      return false;
    }
    const normalizedLabel = Array.from(String(payload.label || "").trim())
      .slice(0, 120)
      .join("");
    const normalizedGroupId =
      payload.groupId !== undefined &&
      payload.groupId !== null &&
      String(payload.groupId).trim() !== ""
        ? payload.groupId
        : null;

    beginAliasMutation();
    creatingAlias.value = true;
    createError.value = null;
    try {
      let createdAlias = null;
      if (mode === "manual") {
        const result = await createAlias(
          accountId,
          {
            address: String(payload.address || "").trim(),
            label: normalizedLabel,
          },
          auth.state.csrfToken,
        );
        createdAlias = result?.alias || result;
      } else {
        createdAlias = await createAliasNow(
          accountId,
          auth.state.csrfToken,
          ["auto", "apple_account", "icloud_web"].includes(payload?.channel) ? payload.channel : "auto",
          {
            label: normalizedLabel,
            groupId: normalizedGroupId,
          },
        );
      }

      if (!crudActive) return false;
      if (
        normalizedLabel &&
        createdAlias?.id &&
        !String(createdAlias.label || "").trim()
      ) {
        try {
          createdAlias = await updateAlias(
            createdAlias.id,
            { label: normalizedLabel },
            auth.state.csrfToken,
          );
        } catch {
          // Legacy fallback note write failure should not hide successful creation.
        }
      }
      if (!crudActive) return false;
      if (
        normalizedGroupId &&
        createdAlias?.id &&
        String(createdAlias.groupId ?? "") !== String(normalizedGroupId)
      ) {
        try {
          createdAlias = await moveAliasToGroup(
            createdAlias.id,
            normalizedGroupId,
            auth.state.csrfToken,
          );
        } catch {
          // Group assignment failure should not hide successful creation.
        }
      }
      if (!crudActive) return false;

      createDialogVisible.value = false;
      await Promise.all([loadAliases(), loadGroups({ silent: true })]);
      if (!crudActive) return false;
      successMessage(
        mode === "manual"
          ? tt("邮箱已登记，复制时按需读取密钥。", "Mailbox saved. Keys load on copy.")
          : tt("已新建 1 个随机隐私邮箱。", "Created 1 Hide My Email address."),
      );
      return true;
    } catch (error) {
      if (!crudActive) return false;
      createError.value = error;
      if (
        error?.code === "APPLE_ALIAS_CONFIRMATION_PENDING" ||
        error?.code === "ALIAS_CREATED_DETAILS_PENDING"
      ) {
        await loadAliases({ silent: true });
      }
      return false;
    } finally {
      if (crudActive) creatingAlias.value = false;
    }
  }

  async function toggleAliasEnabled(alias) {
    if (!alias?.id || isAliasConfirmationPending(alias)) return;
    if (!alias.accountEnabled) {
      ElMessage.warning(tt("主号已暂停，请先启用主号。", "Account is paused. Enable it first."));
      return;
    }
    if (!auth.canAccount(alias.accountId, "manage_account")) {
      ElMessage.warning(tt("无权管理此主号的邮箱。", "No permission to manage this account's mailboxes."));
      return;
    }
    const lockKey = `toggle:${alias.id}`;
    if (!rowActionLock.acquire(lockKey)) return;
    const nextEnabled = !(alias.configuredEnabled ?? alias.enabled);
    togglingAliasIds[alias.id] = true;
    beginAliasMutation();
    try {
      const updated = await setAliasEnabled(
        alias.id,
        nextEnabled,
        auth.state.csrfToken,
      );
      if (!crudActive) return;
      aliases.value = aliases.value.map((item) =>
        item.id === updated.id ? updated : item,
      );
      await loadAliases({ silent: true });
      if (!crudActive) return;
      successMessage(nextEnabled ? tt("邮箱已启用。", "Mailbox enabled.") : tt("邮箱已停用。", "Mailbox disabled."));
    } catch (error) {
      if (!crudActive) return;
      showRequestError(error, tt("更新失败，请重试。", "Update failed. Try again."));
    } finally {
      delete togglingAliasIds[alias.id];
      rowActionLock.release(lockKey);
    }
  }

  async function removeSingleLocalAlias(alias) {
    if (!alias?.id) return;
    if (!auth.canAccount(alias.accountId, "manage_account")) {
      ElMessage.warning(tt("无权删除此邮箱记录。", "No permission to delete this mailbox."));
      return;
    }
    const lockKey = `delete:${alias.id}`;
    if (!rowActionLock.acquire(lockKey)) return;
    try {
      await ElMessageBox.confirm(
        tt(
          `确定删除「${alias.address}」的本地记录吗？不可撤销。`,
          `Delete local record for "${alias.address}"? Cannot be undone.`,
        ),
        tt("删除邮箱记录", "Delete Mailbox"),
        {
          type: "warning",
          confirmButtonText: tt("删除", "Delete"),
          cancelButtonText: tt("取消", "Cancel"),
          confirmButtonClass: "el-button--danger",
          autofocus: false,
        },
      );
    } catch (error) {
      rowActionLock.release(lockKey);
      if (confirmationCancelled(error)) return;
      return;
    }

    if (!crudActive) {
      rowActionLock.release(lockKey);
      return;
    }
    deletingSingleIds[alias.id] = true;
    beginAliasMutation();
    try {
      await deleteAlias(alias.id, auth.state.csrfToken);
      if (!crudActive) return;
      await Promise.all([loadAliases(), loadGroups({ silent: true })]);
      if (!crudActive) return;
      successMessage(tt("记录已删除。", "Mailbox deleted."));
    } catch (error) {
      if (!crudActive) return;
      showRequestError(error, tt("删除失败，请重试。", "Delete failed. Try again."));
    } finally {
      delete deletingSingleIds[alias.id];
      rowActionLock.release(lockKey);
    }
  }

  function canEditAliasNote(alias) {
    if (!alias?.id) return false;
    return (
      auth.canAccount(alias.accountId, "manage_account") ||
      auth.canAccount(alias.accountId, "write_hme_family")
    );
  }

  function openEditNoteDialog(alias) {
    if (!alias?.id) return;
    if (!canEditAliasNote(alias)) {
      ElMessage({ type: "warning", message: tt("无权编辑此备注。", "No permission to edit this note.") });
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
    if (!canEditAliasNote(target)) {
      ElMessage({ type: "warning", message: tt("无权编辑此备注。", "No permission to edit this note.") });
      return false;
    }
    const nextLabel = Array.from(String(draftValue ?? "").trim())
      .slice(0, 120)
      .join("");
    const lockKey = `note:${target.id}`;
    if (!rowActionLock.acquire(lockKey)) return false;
    noteSaving.value = true;
    noteError.value = null;
    beginAliasMutation();
    try {
      const updated = await updateAlias(
        target.id,
        { label: nextLabel },
        auth.state.csrfToken,
      );
      if (!crudActive) return false;
      const resolvedLabel =
        updated?.label !== undefined ? updated.label : nextLabel;
      aliases.value = aliases.value.map((item) =>
        item.id === target.id
          ? mergeAliasNotePatch(item, updated, resolvedLabel)
          : item,
      );
      noteDialogVisible.value = false;
      editingNoteAlias.value = null;
      successMessage(
        resolvedLabel
          ? tt("备注已更新。", "Note updated.")
          : tt("备注已清空。", "Note cleared."),
      );
      return true;
    } catch (error) {
      if (!crudActive) return false;
      noteError.value = error;
      showRequestError(error, tt("保存备注失败，请重试。", "Failed to save note."));
      return false;
    } finally {
      if (crudActive) noteSaving.value = false;
      rowActionLock.release(lockKey);
    }
  }

  return {
    deactivate,
    groupDialogVisible,
    groupNameDraft,
    editingGroupId,
    groupSaving,
    groupDeletingId,
    createDialogVisible,
    creatingAlias,
    createError,
    noteDialogVisible,
    editingNoteAlias,
    noteDraft,
    noteSaving,
    noteError,
    togglingAliasIds,
    deletingSingleIds,
    openGroupDialog,
    editGroup,
    cancelGroupEdit,
    saveGroup,
    openCreateDialog,
    submitCreateAlias,
    openEditNoteDialog,
    saveAliasNote,
    toggleAliasEnabled,
    removeSingleLocalAlias,
  };
}

export function useAliasRouteSync({
  route,
  router,
  selectedAccountId,
  keywordDraft,
  appliedAliasQuery,
  onExternalAccountChange,
}) {
  function syncAccountRouteQuery() {
    const currentQueryId = String(route.query?.account_id ?? route.query?.accountId ?? "").trim();
    const nextQueryId =
      selectedAccountId.value === "" || selectedAccountId.value == null
        ? ""
        : String(selectedAccountId.value);
    const currentKeyword = parseRouteAliasQuery(route.query);
    const nextKeyword = appliedAliasQuery
      ? String(appliedAliasQuery.value ?? "").trim()
      : currentKeyword;
    if (currentQueryId === nextQueryId && currentKeyword === nextKeyword) return;
    const nextQuery = { ...route.query };
    delete nextQuery.accountId;
    if (nextQueryId) nextQuery.account_id = nextQueryId;
    else delete nextQuery.account_id;
    if (appliedAliasQuery) {
      if (nextKeyword) nextQuery.query = nextKeyword;
      else delete nextQuery.query;
    }
    void router.replace({ query: nextQuery });
  }

  watch(
    () => [route.query.account_id, route.query.accountId, route.query.query],
    () => {
      const incomingAccount = parseRouteAccountId(route.query);
      const accountChanged = String(incomingAccount) !== String(selectedAccountId.value);
      const incomingQuery = parseRouteAliasQuery(route.query);
      const queryChanged = Boolean(
        appliedAliasQuery && incomingQuery !== String(appliedAliasQuery.value ?? ""),
      );
      if (!accountChanged && !queryChanged) return;
      if (accountChanged) {
        selectedAccountId.value = incomingAccount;
      }
      if (queryChanged) {
        if (keywordDraft) keywordDraft.value = incomingQuery;
        appliedAliasQuery.value = incomingQuery;
      }
      onExternalAccountChange?.();
    },
  );

  return { syncAccountRouteQuery };
}
