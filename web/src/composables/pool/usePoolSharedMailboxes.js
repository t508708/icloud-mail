import { computed, ref } from "vue";
import { ElMessage, ElMessageBox } from "element-plus";

import { getAccountPage } from "../../api/admin.js";
import {
  buildPoolSharedMailboxesClaimPath,
  buildPoolSharedMailboxesPath,
} from "../../api/pool.js";
import { tt } from "../../i18n/index.js";
import {
  buildProjectMailboxExportText,
  buildProjectMailboxFilename,
  collectProjectMailboxes,
  MAX_PROJECT_CLAIM_COUNT,
  parseSharedClaimCount,
} from "../../utils/projectMailboxExport.js";
import { useAbortableSlot } from "../useAsyncAction.js";
import { buildPoolQuery } from "./usePoolHelpers.js";

export { parseSharedClaimCount };

function triggerProjectTxtDownload(content, filename) {
  const url = URL.createObjectURL(new Blob([content], { type: "text/plain;charset=utf-8" }));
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

export function usePoolSharedMailboxes({
  tab,
  clients,
  busy,
  error,
  request,
  mutate,
  isAlive = () => true,
  confirmBox = (message, title, options) => ElMessageBox.confirm(message, title, options),
  fetchAccountsPage = (normalizedQuery, signal) =>
    getAccountPage({ query: normalizedQuery, limit: 50, offset: 0, signal }),
  exportProjectText = (items) =>
    buildProjectMailboxExportText(items, location.origin, { preferProjectToken: true }),
  downloadTxt = triggerProjectTxtDownload,
}) {
  const sharedClientId = ref("");
  const sharedAccountId = ref("");
  const sharedClaimCount = ref("");
  const sharedAccounts = ref([]);
  const sharedMailboxes = ref({ items: [], total: 0 });
  const sharedPage = ref(1);
  const sharedPageSizeRef = ref(50);
  const sharedSortBy = ref("");
  const sharedSortOrder = ref("");
  const sharedExporting = ref(false);
  const sharedClaiming = ref(false);

  let sharedAccountSearchTimer = null;
  let sharedDisposed = false;
  const isActive = () => !sharedDisposed && isAlive();

  const accountsSlot = useAbortableSlot({ isAlive: isActive, errorRef: error });
  const mailboxesSlot = useAbortableSlot({ isAlive: isActive, errorRef: error });
  const sharedAccountsLoading = accountsSlot.loading;
  const sharedLoading = mailboxesSlot.loading;

  const sharedClients = computed(() =>
    (clients.value || []).filter((client) => (client?.mode || "exclusive") === "shared"),
  );

  const sharedHasSelection = computed(
    () => sharedClients.value.some((client) => client.id === sharedClientId.value),
  );

  const sharedCanAssociate = computed(
    () =>
      sharedHasSelection.value &&
      sharedClients.value.some((client) => client.id === sharedClientId.value && client.enabled),
  );

  function loadSharedAccounts(rawQuery = "", externalSignal) {
    const normalizedQuery = String(rawQuery ?? "").trim();
    const previousSelected = sharedAccounts.value.find(
      (account) => account.id === sharedAccountId.value,
    );
    return accountsSlot.run(
      async ({ signal, isCurrent }) => {
        const page = await fetchAccountsPage(normalizedQuery, signal);
        if (!isCurrent()) return;
        const accountsList = Array.isArray(page?.items) ? page.items : [];
        sharedAccounts.value = accountsList.filter(
          (account) => account.enabled && account.mailboxType === "icloud",
        );
        if (
          previousSelected?.enabled &&
          previousSelected.mailboxType === "icloud" &&
          !sharedAccounts.value.some((account) => account.id === previousSelected.id)
        ) {
          sharedAccounts.value = [previousSelected, ...sharedAccounts.value];
        }
      },
      { clearError: false, externalSignal },
    );
  }

  function searchSharedAccounts(rawQuery = "") {
    if (sharedAccountSearchTimer !== null) {
      clearTimeout(sharedAccountSearchTimer);
      sharedAccountSearchTimer = null;
    }
    const normalizedQuery = String(rawQuery ?? "").trim();
    accountsSlot.abort();
    sharedAccountSearchTimer = setTimeout(() => {
      sharedAccountSearchTimer = null;
      void loadSharedAccounts(normalizedQuery);
    }, normalizedQuery ? 220 : 0);
  }

  function loadSharedMailboxes(signal) {
    if (!sharedHasSelection.value) {
      mailboxesSlot.abort();
      sharedMailboxes.value = { items: [], total: 0 };
      return Promise.resolve();
    }
    const clientID = sharedClientId.value;
    const accountID = Number(sharedAccountId.value) || 0;
    const sharedPageSize = sharedPageSizeRef.value;
    return mailboxesSlot.run(
      async ({ signal: ctrlSignal, isCurrent }) => {
        let result;
        do {
          result = await request(
            buildPoolSharedMailboxesPath(clientID, {
              account_id: accountID,
              limit: sharedPageSize,
              offset: (sharedPage.value - 1) * sharedPageSize,
              sort: sharedSortBy.value,
              order: sharedSortOrder.value,
            }),
            "GET",
            undefined,
            ctrlSignal,
          );
          if (!isCurrent()) return;
          if (sharedPage.value > 1 && result.total <= (sharedPage.value - 1) * sharedPageSize) {
            sharedPage.value = Math.max(1, Math.ceil(result.total / sharedPageSize));
          } else {
            break;
          }
        } while (true);
        sharedMailboxes.value = result;
      },
      { clearError: false, externalSignal: signal },
    );
  }

  async function loadSharedContext(signal) {
    await loadSharedAccounts("", signal);
    if (signal?.aborted || tab.value !== "shared") return;
    if (!sharedAccounts.value.some((account) => account.id === sharedAccountId.value)) {
      sharedAccountId.value = "";
      sharedPage.value = 1;
    }
    if (!sharedClients.value.some((account) => account.id === sharedClientId.value)) {
      sharedClientId.value = sharedClients.value[0]?.id ?? "";
      sharedPage.value = 1;
    }
    await loadSharedMailboxes(signal);
  }

  function changeSharedSelection() {
    sharedPage.value = 1;
    sharedMailboxes.value = { items: [], total: 0 };
    void loadSharedMailboxes();
  }

  function changeSharedPageSize(nextSize) {
    sharedPageSizeRef.value = Number(nextSize) || 50;
    sharedPage.value = 1;
    void loadSharedMailboxes();
  }

  function changeSharedSort({ sort = "", order = "" } = {}) {
    sharedSortBy.value = sort;
    sharedSortOrder.value = order;
    sharedPage.value = 1;
    void loadSharedMailboxes();
  }

  async function claimAndExportSharedMailboxes() {
    if (
      !isActive() ||
      !sharedCanAssociate.value ||
      sharedExporting.value ||
      sharedClaiming.value ||
      sharedLoading.value
    ) {
      return;
    }
    const parsedCount = parseSharedClaimCount(sharedClaimCount.value);
    if (!parsedCount.valid) {
      ElMessage.warning(
        tt(
          `领取数量需为 1~${MAX_PROJECT_CLAIM_COUNT} 的整数，留空代表领取全部。`,
          `Claim count must be an integer between 1 and ${MAX_PROJECT_CLAIM_COUNT}, or leave blank for all.`,
        ),
      );
      return;
    }
    const requestedCount = parsedCount.count;
    const clientID = sharedClientId.value;
    const accountID = Number(sharedAccountId.value) || 0;
    const clientName = clients.value.find((client) => client.id === clientID)?.project || clientID;
    const accountEmail =
      accountID > 0
        ? sharedAccounts.value.find((account) => account.id === accountID)?.email || `#${accountID}`
        : "";
    const scopeLabel = accountEmail
      ? tt(`主号 ${accountEmail}`, `account ${accountEmail}`)
      : tt("全部启用 iCloud 主号", "all enabled iCloud accounts");
    const countLabel =
      requestedCount !== null
        ? tt(`${requestedCount} 个未领邮箱`, `${requestedCount} unclaimed alias(es)`)
        : tt("全部可领邮箱", "all claimable aliases");

    await mutate(async () => {
      await confirmBox(
        tt(
          `从「${scopeLabel}」跨主号均衡为共用项目「${clientName}」领取 ${countLabel}，并立即导出本次新领取的 TXT？（同一邮箱本项目领过一次即不可重领，不同共用项目可并发领取）`,
          `Claim ${countLabel} evenly across ${scopeLabel} for shared project "${clientName}" and export the newly claimed TXT? (Each alias can only be claimed once per project, while other shared projects may claim concurrently.)`,
        ),
        tt("领取并导出共用邮箱", "Claim & Export Shared Aliases"),
      );
      if (!isActive() || !sharedCanAssociate.value) return false;
      sharedClaiming.value = true;
      try {
        const body = { account_id: accountID };
        if (requestedCount !== null) {
          body.count = requestedCount;
        }
        const result = await request(
          buildPoolSharedMailboxesClaimPath(clientID),
          "POST",
          body,
        );
        if (!isActive()) return false;
        const items = Array.isArray(result?.items) ? result.items : [];
        const added = Number(result?.added ?? items.length) || 0;
        const linked = Number(result?.linked ?? 0) || 0;
        if (!items.length) {
          ElMessage.info(
            tt(
              "当前范围内没有可为该项目新领取的隐私邮箱（当前持有 {linked} 个）",
              "No new claimable aliases available in scope ({linked} currently held)",
              { linked },
            ),
          );
          return false;
        }
        const content = exportProjectText(items);
        downloadTxt(
          content,
          buildProjectMailboxFilename(
            clientName,
            accountEmail || "all-accounts",
            `claim-${items.length}`,
          ),
        );
        if (requestedCount !== null && items.length < requestedCount) {
          ElMessage.warning(
            tt(
              "申请 {requested} 个，实际新领取并导出 {added} 个（已无更多未关联邮箱），项目当前共 {linked} 个",
              "Requested {requested}, claimed and exported {added} new alias(es) (no more unlinked), {linked} total",
              { requested: requestedCount, added, linked },
            ),
          );
        } else {
          ElMessage.success(
            tt(
              "已新领取并导出 {added} 个共用邮箱，项目当前共 {linked} 个",
              "Claimed and exported {added} new alias(es) ({linked} total)",
              { added, linked },
            ),
          );
        }
        return true;
      } finally {
        if (!sharedDisposed) sharedClaiming.value = false;
      }
    });
  }

  async function removeSharedMailbox(row) {
    if (
      row?.source !== "shared" ||
      !sharedHasSelection.value ||
      sharedExporting.value ||
      sharedClaiming.value ||
      sharedLoading.value ||
      !isActive()
    ) {
      return;
    }
    await mutate(async () => {
      await confirmBox(
        tt(
          "确认退租 {addr}？退租后该项目取码权限立即关闭且不可再次领到此邮箱，不影响其他共用项目。",
          "Release {addr}? Code access for this project closes immediately and this project cannot re-claim it; other shared projects are unaffected.",
          { addr: row.address },
        ),
        tt("主动退租", "Release Mailbox"),
        { type: "warning" },
      );
      if (!isActive() || !sharedHasSelection.value) return false;
      await request(
        `/pool/projects/${encodeURIComponent(sharedClientId.value)}/mailboxes/${encodeURIComponent(row.alias_id)}`,
        "DELETE",
      );
      if (!isActive()) return false;
      ElMessage.success(tt("已退租，该项目不可再领此邮箱", "Released; this project cannot re-claim this alias"));
      return true;
    });
  }

  async function downloadSharedProjectScopedMailboxes() {
    if (
      !isActive() ||
      !sharedHasSelection.value ||
      busy.value ||
      sharedExporting.value ||
      sharedClaiming.value ||
      sharedLoading.value
    ) {
      return;
    }
    const clientID = sharedClientId.value;
    const accountID = Number(sharedAccountId.value) || 0;
    const clientName = clients.value.find((client) => client.id === clientID)?.project;
    const accountEmail =
      accountID > 0
        ? sharedAccounts.value.find((account) => account.id === accountID)?.email
        : "all-accounts";
    sharedExporting.value = true;
    error.value = null;
    try {
      const items = await collectProjectMailboxes(
        ({ limit, offset }) =>
          request(
            `/pool/projects/${encodeURIComponent(clientID)}/mailboxes?` +
              buildPoolQuery({ account_id: accountID, limit, offset }),
          ),
        sharedPageSizeRef.value,
      );
      if (sharedDisposed) return;
      if (!items.length) {
        ElMessage.info(tt("当前选择下没有关联邮箱", "No linked mailboxes found"));
        return;
      }
      const content = exportProjectText(items);
      downloadTxt(content, buildProjectMailboxFilename(clientName, accountEmail));
    } catch (e) {
      if (!sharedDisposed) error.value = e;
    } finally {
      if (!sharedDisposed) sharedExporting.value = false;
    }
  }

  function disposeSharedMailboxes() {
    sharedDisposed = true;
    if (sharedAccountSearchTimer !== null) {
      clearTimeout(sharedAccountSearchTimer);
      sharedAccountSearchTimer = null;
    }
    accountsSlot.abort();
    mailboxesSlot.abort();
  }

  return {
    sharedClientId,
    sharedAccountId,
    sharedClaimCount,
    sharedAccounts,
    sharedAccountsLoading,
    sharedMailboxes,
    sharedPage,
    sharedPageSize: sharedPageSizeRef,
    sharedSortBy,
    sharedSortOrder,
    sharedLoading,
    sharedExporting,
    sharedClaiming,
    sharedHasSelection,
    sharedCanAssociate,
    searchSharedAccounts,
    loadSharedContext,
    loadSharedMailboxes,
    changeSharedSelection,
    changeSharedPageSize,
    changeSharedSort,
    claimAndExportSharedMailboxes,
    removeSharedMailbox,
    downloadSharedProjectScopedMailboxes,
    abortSharedRead: mailboxesSlot.abort,
    disposeSharedMailboxes,
  };
}
