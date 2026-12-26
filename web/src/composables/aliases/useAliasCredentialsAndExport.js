import { ElMessage, ElMessageBox } from "element-plus";
import { reactive, ref } from "vue";

import {
  exportAliasCredentials,
  exportAllAliasCredentials,
  revealAliasCredentials,
  rotateAllAliasCredentials,
} from "../../api/admin.js";
import { tt } from "../../i18n/index.js";
import {
  ALIAS_EXPORT_OTP,
  buildAliasExportText,
  buildAliasReceiveLink,
} from "../../utils/aliasExport.js";
import { createActionLock } from "../../utils/asyncState.js";
import { buildRecentMailDirectLink, copyText } from "../../utils/clipboard.js";
import { confirmationCancelled, showRequestError, successMessage } from "../../utils/feedback.js";
import { buildInboxShareLink } from "../../utils/inbox.js";
import {
  cancelTransitionSplash,
  triggerLogoutTransitionSplash,
} from "../../utils/splashPreference.js";
import {
  buildAliasesCsvText,
  buildAliasesJsonText,
  isAliasExportable,
  isAliasReceiveAvailable,
  isAliasShareLinkAvailable,
  isLegacyDirectLinkAvailable,
} from "./aliasPredicates.js";

function triggerTextFileDownload(content, filename, mimeType = "text/plain;charset=utf-8") {
  const url = URL.createObjectURL(new Blob([content], { type: mimeType }));
  try {
    const anchor = document.createElement("a");
    anchor.href = url;
    anchor.download = filename;
    document.body.appendChild(anchor);
    anchor.click();
    anchor.remove();
  } finally {
    setTimeout(() => URL.revokeObjectURL(url), 1000);
  }
}

export function useAliasCredentialsAndExport({
  auth,
  router,
  aliases,
  total,
  selectedAliases,
  selectedAliasIds,
  selectedAliasRecords,
  selectedAccountId,
  appliedAliasQuery,
  appliedGroupId,
  withoutLatestMail,
  withLatestMail,
  liveRefresh,
  beginAliasMutation,
  clearAliasSelection,
  resolveAccountIdentity,
}) {
  const exportingAll = ref(false);
  const exportingSelected = ref(false);
  const rotatingAllCredentials = ref(false);
  const exportDialogVisible = ref(false);
  const shareLinksDialog = ref({ open: false, alias: null });
  const copyLoading = reactive({});
  const copyLock = createActionLock();
  let viewActive = true;

  function deactivate() {
    viewActive = false;
  }

  function openExportDialog() {
    exportDialogVisible.value = true;
  }

  function openShareLinksDialog(row) {
    if (row?.id) shareLinksDialog.value = { open: true, alias: row };
  }

  function notifyCopyError(message = tt("复制失败，请检查剪贴板权限。", "Copy failed. Check clipboard permissions.")) {
    ElMessage({ type: "error", message, grouping: true });
  }

  async function copyAliases(items, format, scope) {
    const exportableItems = items.filter(isAliasExportable);
    if (!exportableItems.length) return;
    try {
      if (!(await copyText(buildAliasExportText(exportableItems, format)))) {
        throw new Error("clipboard rejected copy");
      }
      const label = format === ALIAS_EXPORT_OTP ? tt("取码链接", "OTP links") : "IMAP/OAuth";
      const scopeZh = scope === "selected" ? "勾选的 " : scope === "all" ? "全部 " : scope;
      const scopeEn = scope === "selected" ? "selected " : scope === "all" ? "all " : "";
      successMessage(
        tt(
          `已复制${scopeZh}${exportableItems.length} 个邮箱的${label}。`,
          `Copied ${label} for ${exportableItems.length} ${scopeEn}mailbox(es).`,
        ),
      );
    } catch {
      notifyCopyError();
    }
  }

  function notifyExportCompleteness({
    requestedCount = null,
    returnedCount = 0,
    exportedCount = 0,
    truncated = false,
    actionLabelZh = "导出",
    actionLabelEn = "Exported",
  } = {}) {
    const missingFromResponse =
      Number.isInteger(requestedCount) && requestedCount > returnedCount
        ? requestedCount - returnedCount
        : 0;
    const skippedIncomplete = Math.max(0, returnedCount - exportedCount);
    if (!truncated && missingFromResponse === 0 && skippedIncomplete === 0) return false;
    const detailsZh = [];
    const detailsEn = [];
    if (missingFromResponse > 0) {
      detailsZh.push(`${missingFromResponse} 项未返回`);
      detailsEn.push(`${missingFromResponse} missing from server response`);
    }
    if (skippedIncomplete > 0) {
      detailsZh.push(`${skippedIncomplete} 项缺少完整凭据已跳过`);
      detailsEn.push(`${skippedIncomplete} skipped due to missing credentials`);
    }
    if (truncated) {
      detailsZh.push("分页结果已截断，仅包含部分数据");
      detailsEn.push("paginated result was truncated (partial export)");
    }
    ElMessage.warning(
      tt(
        `已${actionLabelZh} ${exportedCount} 个邮箱（存在缺项：${detailsZh.join("，")}）。`,
        `${actionLabelEn} ${exportedCount} mailbox(es) with gaps (${detailsEn.join("; ")}).`,
      ),
    );
    return true;
  }

  function currentAliasExportFilters() {
    return {
      accountId: selectedAccountId.value,
      query: appliedAliasQuery.value,
      groupId: appliedGroupId.value === "none" ? "none" : appliedGroupId.value,
      withoutLatestMail: withoutLatestMail.value,
      withLatestMail: withLatestMail.value,
    };
  }

  async function runBulkCredentialExport({ scope, format, mode }) {
    const isSelected = scope === "selected";
    if (exportingAll.value || rotatingAllCredentials.value || (isSelected && exportingSelected.value)) {
      return;
    }
    const selectedIds = isSelected
      ? selectedAliases.value.map((alias) => alias?.id).filter((id) => id !== undefined && id !== null)
      : null;
    if (isSelected && !selectedIds.length) return;

    const busyRef = isSelected ? exportingSelected : exportingAll;
    busyRef.value = true;
    try {
      const page = isSelected
        ? await exportAliasCredentials({ ids: selectedIds }, auth.state.csrfToken)
        : await exportAllAliasCredentials(currentAliasExportFilters(), auth.state.csrfToken);
      if (!viewActive) return;
      const items = Array.isArray(page) ? page : Array.isArray(page?.items) ? page.items : [];
      const exportable = items.filter(isAliasExportable);
      if (!exportable.length) {
        ElMessage.warning(tt("没有可导出的完整密钥。", "No mailboxes with full credentials to export."));
        return;
      }
      const truncated = Boolean(items?.truncated || page?.truncated || page?.completeness?.truncated);
      if (mode === "copy") {
        await copyAliases(exportable, format, scope);
        notifyExportCompleteness({
          requestedCount: isSelected ? selectedIds.length : null,
          returnedCount: items.length,
          exportedCount: exportable.length,
          truncated,
          actionLabelZh: "复制",
          actionLabelEn: "Copied",
        });
      } else {
        const suffix = format === ALIAS_EXPORT_OTP ? "otp" : "imap";
        triggerTextFileDownload(
          buildAliasExportText(exportable, format),
          `icloud-aliases-${scope}-${suffix}.txt`,
        );
        const warned = notifyExportCompleteness({
          requestedCount: isSelected ? selectedIds.length : null,
          returnedCount: items.length,
          exportedCount: exportable.length,
          truncated,
        });
        if (!warned) {
          successMessage(
            isSelected
              ? tt(`已导出 ${exportable.length} 个勾选邮箱。`, `Exported ${exportable.length} selected mailbox(es).`)
              : tt(`已导出全部 ${exportable.length} 个邮箱。`, `Exported all ${exportable.length} mailbox(es).`),
          );
        }
      }
    } catch (error) {
      if (viewActive) {
        showRequestError(
          error,
          mode === "copy"
            ? tt("复制失败，请重试。", "Copy failed. Try again.")
            : tt("导出失败，请重试。", "Export failed. Try again."),
        );
      }
    } finally {
      busyRef.value = false;
    }
  }

  const copySelectedAliases = (format) => runBulkCredentialExport({ scope: "selected", format, mode: "copy" });
  const downloadSelectedAliasesFile = (format) => runBulkCredentialExport({ scope: "selected", format, mode: "download" });
  const downloadAllAliasesFile = (format) => runBulkCredentialExport({ scope: "all", format, mode: "download" });
  const copyAllAliases = (format) => runBulkCredentialExport({ scope: "all", format, mode: "copy" });

  async function exportStructuredAliases({
    scope = "current",
    fileType = "csv",
    includeCredentials = false,
    fetchSummaryAll,
  } = {}) {
    if (exportingAll.value || exportingSelected.value || rotatingAllCredentials.value) return;
    const isSelectedScope = scope === "selected";
    if (isSelectedScope && !selectedAliasIds.value.length) {
      ElMessage.warning(tt("请先勾选要导出的邮箱。", "Select mailboxes to export first."));
      return;
    }

    const busyRef = isSelectedScope ? exportingSelected : exportingAll;
    busyRef.value = true;
    try {
      const requestedCount = isSelectedScope ? selectedAliasIds.value.length : null;
      let rawRecords = [];
      let truncated = false;
      if (includeCredentials) {
        const page = isSelectedScope
          ? await exportAliasCredentials({ ids: [...selectedAliasIds.value] }, auth.state.csrfToken)
          : await exportAllAliasCredentials(currentAliasExportFilters(), auth.state.csrfToken);
        rawRecords = Array.isArray(page) ? page : page?.items || [];
        truncated = Boolean(rawRecords?.truncated || page?.truncated || page?.completeness?.truncated);
      } else if (isSelectedScope) {
        rawRecords = selectedAliasIds.value.map((id) => selectedAliasRecords.value.get(id)).filter(Boolean);
      } else if (typeof fetchSummaryAll === "function") {
        rawRecords = await fetchSummaryAll(currentAliasExportFilters());
        truncated = Boolean(rawRecords?.truncated || rawRecords?.completeness?.truncated);
      } else {
        rawRecords = [...aliases.value];
      }

      if (!viewActive) return;
      const records = includeCredentials ? rawRecords.filter(isAliasExportable) : rawRecords;
      if (!records.length) {
        ElMessage.warning(
          includeCredentials
            ? tt("没有包含完整明文凭据的邮箱可导出。", "No mailboxes with complete credentials to export.")
            : tt("没有符合条件的邮箱可导出。", "No matching mailboxes to export."),
        );
        return;
      }

      const scopeTag = isSelectedScope ? "selected" : "filtered";
      const isJson = fileType === "json";
      const content = (isJson ? buildAliasesJsonText : buildAliasesCsvText)(records, {
        includeCredentials,
        resolveAccountIdentity,
      });
      triggerTextFileDownload(
        content,
        `icloud-aliases-${scopeTag}.${isJson ? "json" : "csv"}`,
        isJson ? "application/json;charset=utf-8" : "text/csv;charset=utf-8",
      );
      exportDialogVisible.value = false;
      const warned = notifyExportCompleteness({
        requestedCount,
        returnedCount: rawRecords.length,
        exportedCount: records.length,
        truncated,
      });
      if (!warned) {
        successMessage(
          tt(
            `已导出 ${records.length} 个邮箱（${fileType.toUpperCase()}）。`,
            `Exported ${records.length} mailbox(es) (${fileType.toUpperCase()}).`,
          ),
        );
      }
    } catch (error) {
      if (viewActive) showRequestError(error, tt("导出失败，请重试。", "Export failed. Try again."));
    } finally {
      busyRef.value = false;
    }
  }

  function rotateAllCredentialsErrorMessage(error) {
    if (error?.code === "CURRENT_PASSWORD_INVALID") {
      return tt("管理员密码不对，请重输。", "Wrong admin password. Try again.");
    }
    if (error?.code === "RATE_LIMITED") {
      return tt("尝试太频繁，请 15 分钟后再试。", "Too many attempts. Wait 15 minutes.");
    }
    return tt(
      "重置请求失败，结果未知。已暂停自动刷新，请确认后手动刷新。",
      "Rotation failed with unknown status. Auto-refresh paused; verify and refresh manually.",
    );
  }

  async function rotateAllCredentials() {
    if (rotatingAllCredentials.value || exportingAll.value) return;
    rotatingAllCredentials.value = true;
    let currentPassword = "";
    let rotationSubmitted = false;
    try {
      currentPassword = String(
        (
          await ElMessageBox.prompt(
            tt(
              "这会重置所有旧链接、取码口令、API Key、IMAP 密码和 OAuth 密钥（旧邮箱会升为 V2，确认中的也会同步更换）。完成后需重新登录后台。请输入管理员密码继续。",
              "This resets all legacy links, OTP tokens, API keys, IMAP passwords, and OAuth keys (V1 upgrades to V2, including pending aliases). You'll be signed out. Enter admin password to continue.",
            ),
            tt("验证并重置全部密钥", "Verify & Rotate All Keys"),
            {
              type: "error",
              inputType: "password",
              inputPlaceholder: tt("管理员密码", "Admin password"),
              inputValidator: (value) =>
                (typeof value === "string" && value.length > 0) || tt("请输入管理员密码", "Enter admin password"),
              confirmButtonText: tt("验证并继续", "Verify & Continue"),
              cancelButtonText: tt("取消", "Cancel"),
              confirmButtonClass: "el-button--danger",
              autofocus: false,
            },
          )
        )?.value ?? "",
      );
      await ElMessageBox.prompt(
        tt("不可撤销。请输入 ROTATE_ALL 确认重置全部密钥。", "Cannot be undone. Type ROTATE_ALL to rotate all keys."),
        tt("最终确认", "Final Confirmation"),
        {
          type: "error",
          inputPlaceholder: "ROTATE_ALL",
          inputValidator: (value) => value === "ROTATE_ALL" || tt("请输入完整的 ROTATE_ALL", "Type ROTATE_ALL exactly"),
          confirmButtonText: tt("确认重置全部", "Rotate All"),
          cancelButtonText: tt("取消", "Cancel"),
          confirmButtonClass: "el-button--danger",
          autofocus: false,
        },
      );
      liveRefresh.stop();
      beginAliasMutation();
      rotationSubmitted = true;
      await rotateAllAliasCredentials(currentPassword, auth.state.csrfToken);
      currentPassword = "";
      aliases.value = [];
      total.value = 0;
      clearAliasSelection();
      ElMessage.closeAll();
      const rotateSplash = triggerLogoutTransitionSplash({ source: "credential-rotate" });
      auth.clearSession({ checked: false });
      try {
        await router.replace({ name: "login", query: { notice: "credentials_rotated" } });
      } catch (navError) {
        cancelTransitionSplash("credential-rotate-redirect-failed", { token: rotateSplash?.token });
        if (viewActive) {
          showRequestError(
            navError,
            tt("密钥已轮换，但跳转登录页失败，请手动刷新。", "Keys rotated, but redirect to sign-in failed. Please refresh."),
          );
        }
      }
    } catch (error) {
      if (confirmationCancelled(error)) return;
      if (!rotationSubmitted || error?.code === "CURRENT_PASSWORD_INVALID" || error?.code === "RATE_LIMITED") {
        if (viewActive) {
          if (rotationSubmitted) liveRefresh.start({ immediate: false });
          const message = rotateAllCredentialsErrorMessage(error);
          showRequestError({ ...error, message }, message);
        }
        return;
      }
      aliases.value = [];
      total.value = 0;
      clearAliasSelection();
      auth.clearSession({ checked: false });
      await router.replace({
        name: "login",
        query: {
          notice:
            error?.code === "CREDENTIALS_CHANGED"
              ? "credentials_changed"
              : error?.code === "ROTATION_RESULT_INVALID"
                ? "rotation_result_invalid"
                : "rotation_status_unknown",
        },
      });
    } finally {
      currentPassword = "";
      rotatingAllCredentials.value = false;
    }
  }

  async function resolveAliasCredentialsIfNeeded(row, hasPlainFields) {
    if (!row?.summaryOnly && hasPlainFields(row)) return row;
    if (row?.id === undefined || row?.id === null) {
      throw new Error(tt("缺少邮箱 ID，无法读取密钥。", "Missing mailbox ID."));
    }
    return revealAliasCredentials(row.id, auth.state.csrfToken);
  }

  async function runAliasSecretAction(
    alias,
    { suffix, trackLoading = true, hasPlain, execute, fetchFallback, failMessage },
  ) {
    const lockKey = `${alias?.id}:${suffix}`;
    if (!copyLock.acquire(lockKey)) return;
    if (trackLoading) copyLoading[lockKey] = true;
    try {
      const resolved = await resolveAliasCredentialsIfNeeded(alias, hasPlain);
      if (!viewActive) return;
      await execute(resolved);
    } catch (error) {
      if (!viewActive) return;
      if (error?.status) showRequestError(error, fetchFallback);
      else notifyCopyError(failMessage);
    } finally {
      if (trackLoading) delete copyLoading[lockKey];
      copyLock.release(lockKey);
    }
  }

  function copyAliasLine(alias, format) {
    if (!isAliasExportable(alias)) return;
    return runAliasSecretAction(alias, {
      suffix: format,
      hasPlain: (item) =>
        format === ALIAS_EXPORT_OTP
          ? Boolean(item?.otpUrlPath || item?.directLinkPath || item?.legacyDirectLinkPath)
          : Boolean(item?.imapPassword && item?.clientId && item?.refreshToken),
      execute: async (resolved) => {
        const copied = await copyText(buildAliasExportText([resolved], format));
        if (!viewActive) return;
        if (!copied) {
          notifyCopyError();
          return;
        }
        successMessage(
          format === ALIAS_EXPORT_OTP ? tt("已复制取码链接。", "Copied OTP link.") : tt("已复制 IMAP/OAuth。", "Copied IMAP/OAuth."),
        );
      },
      fetchFallback: tt("读取密钥失败，请重试。", "Failed to load credentials."),
      failMessage: tt("复制失败，请刷新后重试。", "Copy failed. Refresh and try again."),
    });
  }

  function copyLegacyDirectLink(alias) {
    if (!isLegacyDirectLinkAvailable(alias)) return;
    return runAliasSecretAction(alias, {
      suffix: "legacy-link",
      hasPlain: (item) => Boolean(item?.directLinkPath || item?.legacyDirectLinkPath),
      execute: async (resolved) => {
        const directLink = buildRecentMailDirectLink(resolved.directLinkPath || resolved.legacyDirectLinkPath);
        if (!(await copyText(directLink)) && viewActive) throw new Error("clipboard rejected copy");
        if (viewActive) successMessage(tt("已复制旧直达链接。", "Copied legacy direct link."));
      },
      fetchFallback: tt("读取旧链接失败，请重试。", "Failed to load legacy link."),
      failMessage: tt("复制失败，请刷新后重试。", "Copy failed. Refresh and try again."),
    });
  }

  function copyAliasShareLink(alias) {
    if (!isAliasShareLinkAvailable(alias)) return;
    return runAliasSecretAction(alias, {
      suffix: "share-link",
      hasPlain: (item) => Boolean(item?.inboxSharePath || item?.inbox_share_path),
      execute: async (resolved) => {
        const shareLink = buildInboxShareLink(resolved?.inboxSharePath || resolved?.inbox_share_path);
        if (!(await copyText(shareLink)) && viewActive) throw new Error("clipboard rejected copy");
        if (viewActive) successMessage(tt("已复制免登收件链接。", "Copied shareable inbox link."));
      },
      fetchFallback: tt("读取分享链接失败，请重试。", "Failed to load share link."),
      failMessage: tt("复制失败，请检查剪贴板权限。", "Copy failed. Check clipboard permissions."),
    });
  }

  function openAliasInbox(row) {
    if (!isAliasReceiveAvailable(row)) return;
    return runAliasSecretAction(row, {
      suffix: "open-inbox",
      trackLoading: false,
      hasPlain: (item) => Boolean(item?.otpUrlPath || item?.directLinkPath || item?.legacyDirectLinkPath),
      execute: (alias) => {
        const openedWindow = window.open(buildAliasReceiveLink(alias), "_blank", "noopener,noreferrer");
        if (openedWindow) openedWindow.opener = null;
      },
      fetchFallback: tt("读取取码链接失败，请重试。", "Failed to load OTP link."),
      failMessage: tt("打开失败，请刷新后重试。", "Failed to open link. Refresh and try again."),
    });
  }

  return {
    exportingAll,
    exportingSelected,
    rotatingAllCredentials,
    exportDialogVisible,
    shareLinksDialog,
    copyLoading,
    deactivate,
    openExportDialog,
    openShareLinksDialog,
    copyAliasLine,
    copyLegacyDirectLink,
    copyAliasShareLink,
    openAliasInbox,
    copySelectedAliases,
    downloadSelectedAliasesFile,
    currentAliasExportFilters,
    downloadAllAliasesFile,
    copyAllAliases,
    exportStructuredAliases,
    rotateAllCredentialsErrorMessage,
    rotateAllCredentials,
  };
}
