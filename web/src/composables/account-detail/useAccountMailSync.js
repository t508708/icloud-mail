import { ElMessage, ElMessageBox } from "element-plus";
import { computed, ref, toRaw } from "vue";

import {
  deleteAppleSession,
  syncAccount,
  syncAccountAliases,
  updateAccountMailTransport,
} from "../../api/admin.js";
import { tt } from "../../i18n/index.js";
import {
  confirmationCancelled,
  showRequestError,
  successMessage,
} from "../../utils/feedback.js";
import { mailboxReceiveRule } from "../../utils/imap.js";
import { emitApprovalChanged } from "../useApprovalRealtimeSync.js";

export function isIMAPAuthenticationFailure(value) {
  const message = String(value || "").toLowerCase();
  return message.includes("imap_authentication_paused") ||
    /imap.{0,40}(authentication|auth failed|login failed|invalid credentials)|(?:authentication|auth) (?:failed|rejected)|invalid credentials/.test(message);
}

export function isAppleSessionInvalid(error) {
  return (
    error?.code === "APPLE_LOGIN_REQUIRED" ||
    error?.code === "APPLE_AUTH_REQUIRED" ||
    error?.code === "APPLE_SESSION_EXPIRED"
  );
}

export function useAccountMailSync({
  account,
  auth,
  isCustomMailbox,
  hmeConnection,
  appleSession,
  appleSessionAuthenticated,
  autoCreation,
  aliasSyncSummary,
  readinessCardRef,
  randomAliasLoading,
  manualAliasLoading,
  autoCreationLoading,
  isCurrentAccount,
  beginDetailMutation,
  getDetailMutationPending,
  loadDetail,
  openAppleLogin,
}) {
  const syncLoading = ref(false);
  const mailTransportLoading = ref(false);
  const aliasesSyncLoading = ref(false);
  const appleDisconnectLoading = ref(false);
  let generation = 0;

  function resetMailSync() {
    generation++;
    syncLoading.value = false;
    mailTransportLoading.value = false;
    aliasesSyncLoading.value = false;
    appleDisconnectLoading.value = false;
  }

  function captureOperation(accountId) {
    const ticket = generation;
    return () => ticket === generation && isCurrentAccount(accountId);
  }

  const syncActive = computed(() => Boolean(account.value?.syncProgress?.active));

  const canUseWebMail = computed(
    () =>
      !isCustomMailbox.value &&
      account.value?.receiveMode !== "apple_native" &&
      !hmeConnection.value?.localDeviceReady &&
      mailboxReceiveRule(account.value || {}) !== "icloud-forwarded",
  );

  const canSwitchToNativeMail = computed(
    () =>
      !isCustomMailbox.value &&
      account.value?.receiveMode !== "apple_native" &&
      !account.value?.receiverId &&
      (hmeConnection.value?.channels?.appleNative?.status === "authenticated" ||
        Boolean(hmeConnection.value?.localDeviceReady)),
  );

  const receiveRuleLabel = computed(() => {
    if (!isCustomMailbox.value && account.value?.receiveMode === "apple_native") {
      return tt("iCloud 隐私邮箱 + Apple 原生设备直连", "iCloud Alias + Apple Native Direct");
    }
    if (!isCustomMailbox.value && account.value?.receiveMode === "none" && !account.value?.receiverId) {
      return tt("纯设备模式（不收件）", "Device-Only (No Mail Sync)");
    }
    switch (mailboxReceiveRule(account.value || {})) {
      case "custom":
        return tt("自定义域名邮箱", "Custom Domain Mailbox");
      case "icloud-forwarded":
        return tt("iCloud 隐私邮箱 + 转发第三方 IMAP", "iCloud Alias + Forwarded IMAP");
      default:
        return tt("iCloud 隐私邮箱 + iCloud IMAP", "iCloud Alias + iCloud IMAP");
    }
  });

  async function syncNow() {
    if (!account.value?.enabled || account.value.mailTransport === "webmail" || syncLoading.value || syncActive.value || randomAliasLoading.value || manualAliasLoading.value || account.value.receiveMode !== "apple_native" && isIMAPAuthenticationFailure(account.value.lastSyncError)) return;
    beginDetailMutation();
    const accountId = account.value.id;
    const current = captureOperation(accountId);
    syncLoading.value = true;
    try {
      const detail = await syncAccount(accountId, auth.state.csrfToken);
      if (!current()) return;
      account.value = detail.account;
      if (detail.autoCreation) {
        autoCreation.value = detail.autoCreation;
      }
      await loadDetail();
      if (!current()) return;
      emitApprovalChanged({ source: "account-mail-sync", accountId });
      if (detail.syncPending) {
        ElMessage({ type: "warning", message: tt("同步已在后台进行。", "Sync is running in the background.") });
      } else {
        successMessage(tt("同步完成。", "Sync completed."));
      }
    } catch (error) {
      if (!current()) return;
      showRequestError(error, tt("同步失败，请检查连接。", "Sync failed. Check connection."));
      await loadDetail();
    } finally {
      if (current()) syncLoading.value = false;
    }
  }

  async function changeMailTransport(transport) {
    const switchingToNative = transport === "apple_native";
    if (
      (!switchingToNative && !canUseWebMail.value) ||
      (switchingToNative && !canSwitchToNativeMail.value) ||
      mailTransportLoading.value ||
      !account.value?.enabled ||
      syncActive.value ||
      getDetailMutationPending() ||
      (!switchingToNative && account.value.mailTransport === transport) ||
      (switchingToNative && account.value.receiveMode === "apple_native")
    ) {
      return;
    }
    if (transport === "webmail" && !appleSessionAuthenticated.value) {
      openAppleLogin();
      return;
    }
    const accountId = account.value.id;
    const current = captureOperation(accountId);
    const previous = account.value;
    beginDetailMutation();
    mailTransportLoading.value = true;
    const optimistic = {
      ...account.value,
      mailTransport: transport,
      ...(switchingToNative ? { receiveMode: "apple_native" } : {}),
    };
    account.value = optimistic;
    try {
      const next = await updateAccountMailTransport(accountId, transport, auth.state.csrfToken);
      if (!current()) return;
      account.value = {
        ...account.value,
        mailTransport: next,
        ...(switchingToNative ? { receiveMode: "apple_native" } : {}),
      };
      await loadDetail();
      if (!current()) return;
      readinessCardRef?.value?.reload?.();
      emitApprovalChanged({ source: "account-mail-transport", accountId });
      if (switchingToNative) {
        successMessage(tt("已启用 Apple 设备收件。", "Apple native mail enabled."));
      }
    } catch (error) {
      if (!current()) return;
      if (toRaw(account.value) === optimistic) account.value = previous;
      showRequestError(error, tt("切换收件方式失败。", "Failed to switch mail mode."));
    } finally {
      if (current()) mailTransportLoading.value = false;
    }
  }

  function syncAliasesFromApple() {
    if (aliasesSyncLoading.value || autoCreationLoading.value) {
      return;
    }
    performAliasesSync();
  }

  async function performAliasesSync({ afterAuthentication = false } = {}) {
    if (
      aliasesSyncLoading.value ||
      autoCreationLoading.value ||
      !account.value
    ) {
      return;
    }
    const accountId = account.value.id;
    const current = captureOperation(accountId);
    beginDetailMutation();
    aliasesSyncLoading.value = true;
    try {
      const result = await syncAccountAliases(accountId, auth.state.csrfToken);
      if (!current()) return;
      account.value = result.account;
      appleSession.value = result.appleSession || appleSession.value;
      if (result.autoCreation) {
        autoCreation.value = result.autoCreation;
      }
      aliasSyncSummary.value = result.summary;
      const detailLoaded = await loadDetail();
      if (!current()) return;
      emitApprovalChanged({ source: "account-alias-sync", accountId });
      if (!detailLoaded) {
        ElMessage({
          type: "warning",
          message: tt("同步完成，但列表刷新失败，请手动刷新。", "Synced, but list refresh failed. Please reload."),
        });
        return;
      }
      const capacityNotice = result.summary.importedDisabledCount
        ? tt("，{count} 个因上限暂未启用", ", {count} disabled (limit reached)", {
          count: result.summary.importedDisabledCount,
        })
        : "";
      const createdNotice = result.summary.createdCount
        ? tt("，新增 {count} 个", ", {count} added", { count: result.summary.createdCount })
        : tt("，无新增", ", none added");
      const removedNotice = result.summary.removedCount !== undefined
        ? tt("，清理 {count} 个", ", {count} removed", { count: result.summary.removedCount })
        : "";
      const directoryNotice = result.summary.directoryWarning
        ? tt("；部分未核对，未清理缺失项", "; partial check, missing items kept")
        : "";
      successMessage(
        tt(
          "地址同步完成，Apple 共 {total} 个{created}{capacity}{removed}{directory}。",
          "Directory synced: {total} total on Apple{created}{capacity}{removed}{directory}.",
          {
            total: result.summary.total,
            created: createdNotice,
            capacity: capacityNotice,
            removed: removedNotice,
            directory: directoryNotice,
          },
        ),
      );
    } catch (error) {
      if (!current()) return;
      if (isAppleSessionInvalid(error)) {
        if (appleSession.value) {
          appleSession.value = { ...appleSession.value, status: "expired" };
        }
        if (afterAuthentication) {
          showRequestError({
            ...error,
            message: tt(
              "登录成功，但读取邮箱目录失败：{detail}",
              "Signed in, but failed to load directory: {detail}",
              { detail: error.message || tt("请查看操作日志。", "Check logs for details.") },
            ),
          });
          return;
        }
        openAppleLogin({ error, resumeSync: true });
        return;
      }
      showRequestError(error, tt("隐私邮箱同步失败，请重试。", "Alias sync failed. Please retry."));
    } finally {
      if (current()) aliasesSyncLoading.value = false;
    }
  }

  async function disconnectAppleSession() {
    if (
      !appleSessionAuthenticated.value ||
      autoCreationLoading.value ||
      appleDisconnectLoading.value ||
      !account.value
    ) {
      return;
    }
    const accountId = account.value.id;
    const current = captureOperation(accountId);
    beginDetailMutation();
    appleDisconnectLoading.value = true;
    try {
      await ElMessageBox.confirm(
        tt(
          "退出后，创建核验、停用与删除需重新登录 Apple；已登录的其他连接不受影响。",
          "After signing out, creating checks, disabling, and deleting require signing in again. Other active connections stay unaffected.",
        ),
        tt("退出 Apple 登录", "Sign Out of Apple"),
        {
          type: "warning",
          confirmButtonText: tt("退出登录", "Sign Out"),
          cancelButtonText: tt("取消", "Cancel"),
          autofocus: false,
        },
      );
      if (!current()) return;
      await deleteAppleSession(accountId, auth.state.csrfToken);
      if (!current()) return;
      appleSession.value = null;
      aliasSyncSummary.value = null;
      emitApprovalChanged({ source: "apple-session-disconnect", accountId });
      successMessage(tt("已退出 Apple 登录。", "Signed out of Apple."));
    } catch (error) {
      if (confirmationCancelled(error)) return;
      if (!current()) return;
      showRequestError(error, tt("退出登录失败，请重试。", "Sign-out failed. Please retry."));
    } finally {
      if (current()) appleDisconnectLoading.value = false;
    }
  }

  return {
    resetMailSync,
    syncLoading,
    mailTransportLoading,
    aliasesSyncLoading,
    appleDisconnectLoading,
    syncActive,
    canUseWebMail,
    canSwitchToNativeMail,
    receiveRuleLabel,
    syncNow,
    changeMailTransport,
    syncAliasesFromApple,
    performAliasesSync,
    disconnectAppleSession,
  };
}
