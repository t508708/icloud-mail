import { computed, ref } from "vue";
import { ElMessage, ElMessageBox } from "element-plus";

import { getAccountPage } from "../../api/admin.js";
import { buildPoolSharedMailboxesPath } from "../../api/pool.js";
import { tt } from "../../i18n/index.js";
import {
  buildProjectMailboxExportText,
  buildProjectMailboxFilename,
  collectProjectMailboxes,
} from "../../utils/projectMailboxExport.js";
import { useAbortableSlot } from "../useAsyncAction.js";
import { buildPoolQuery } from "./usePoolHelpers.js";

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
}) {
  const sharedClientId = ref("");
  const sharedAccountId = ref("");
  const sharedAccounts = ref([]);
  const sharedMailboxes = ref({ items: [], total: 0 });
  const sharedPage = ref(1);
  const sharedPageSizeRef = ref(50);
  const sharedSortBy = ref("");
  const sharedSortOrder = ref("");
  const sharedExporting = ref(false);

  let sharedAccountSearchTimer = null;
  let sharedDisposed = false;
  const isActive = () => !sharedDisposed && isAlive();

  const accountsSlot = useAbortableSlot({ isAlive: isActive, errorRef: error });
  const mailboxesSlot = useAbortableSlot({ isAlive: isActive, errorRef: error });
  const sharedAccountsLoading = accountsSlot.loading;
  const sharedLoading = mailboxesSlot.loading;

  const sharedHasSelection = computed(
    () =>
      clients.value.some((client) => client.id === sharedClientId.value) &&
      sharedAccounts.value.some((account) => account.id === sharedAccountId.value),
  );

  const sharedCanAssociate = computed(
    () =>
      sharedHasSelection.value &&
      clients.value.some((client) => client.id === sharedClientId.value && client.enabled),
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
    const accountID = Number(sharedAccountId.value);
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
    if (!clients.value.some((client) => client.id === sharedClientId.value)) {
      sharedClientId.value = "";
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

  async function bindSharedMailboxes() {
    if (!isActive() || !sharedCanAssociate.value || sharedExporting.value || sharedLoading.value) {
      return;
    }
    await mutate(async () => {
      await confirmBox(
        tt(
          "关联所选 Apple 主号下的全部隐私邮箱到当前项目？已有共享关联保持原状。",
          "Link all aliases from the selected Apple account to this project? Existing shared links remain unchanged.",
        ),
        tt("关联全部隐私邮箱", "Link All Aliases"),
      );
      if (!isActive() || !sharedCanAssociate.value) return false;
      const result = await request(
        `/pool/projects/${encodeURIComponent(sharedClientId.value)}/mailboxes`,
        "POST",
        { account_id: Number(sharedAccountId.value) },
      );
      if (!isActive()) return false;
      ElMessage.success(
        tt("新增 {added} 个关联，当前共 {linked} 个", "Added {added} links ({linked} total)", {
          added: result.added,
          linked: result.linked,
        }),
      );
      return true;
    });
  }

  async function removeSharedMailbox(row) {
    if (
      row?.source !== "shared" ||
      !sharedHasSelection.value ||
      sharedExporting.value ||
      sharedLoading.value ||
      !isActive()
    ) {
      return;
    }
    await mutate(async () => {
      await confirmBox(
        tt("移除 {addr} 与当前项目的共享关联？", "Unlink {addr} from this project?", {
          addr: row.address,
        }),
        tt("移除关联", "Unlink Alias"),
        { type: "warning" },
      );
      if (!isActive() || !sharedHasSelection.value) return false;
      await request(
        `/pool/projects/${encodeURIComponent(sharedClientId.value)}/mailboxes/${encodeURIComponent(row.alias_id)}`,
        "DELETE",
      );
      if (!isActive()) return false;
      ElMessage.success(tt("关联已移除", "Link removed"));
      return true;
    });
  }

  async function downloadSharedProjectScopedMailboxes() {
    if (
      !isActive() ||
      !sharedHasSelection.value ||
      busy.value ||
      sharedExporting.value ||
      sharedLoading.value
    ) {
      return;
    }
    const clientID = sharedClientId.value;
    const accountID = Number(sharedAccountId.value);
    const clientName = clients.value.find((client) => client.id === clientID)?.project;
    const accountEmail = sharedAccounts.value.find(
      (account) => account.id === sharedAccountId.value,
    )?.email;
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
      const url = URL.createObjectURL(new Blob([content], { type: "text/plain;charset=utf-8" }));
      try {
        const anchor = document.createElement("a");
        anchor.href = url;
        anchor.download = buildProjectMailboxFilename(clientName, accountEmail);
        document.body.appendChild(anchor);
        anchor.click();
        anchor.remove();
      } finally {
        setTimeout(() => URL.revokeObjectURL(url), 1000);
      }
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
    sharedAccounts,
    sharedAccountsLoading,
    sharedMailboxes,
    sharedPage,
    sharedPageSize: sharedPageSizeRef,
    sharedSortBy,
    sharedSortOrder,
    sharedLoading,
    sharedExporting,
    sharedHasSelection,
    sharedCanAssociate,
    searchSharedAccounts,
    loadSharedContext,
    loadSharedMailboxes,
    changeSharedSelection,
    changeSharedPageSize,
    changeSharedSort,
    bindSharedMailboxes,
    removeSharedMailbox,
    downloadSharedProjectScopedMailboxes,
    abortSharedRead: mailboxesSlot.abort,
    disposeSharedMailboxes,
  };
}
