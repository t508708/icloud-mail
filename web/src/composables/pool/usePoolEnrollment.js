import { computed, nextTick, ref, watch } from "vue";
import { tt } from "../../i18n/index.js";
import { getAliasPage, getAllAliases } from "../../api/admin.js";
import { createCheckboxDragSelection } from "../../utils/checkboxDragSelection.js";
import {
  mergePoolPageSelection,
  poolAliasSelectable,
  submitPoolEnrollment,
} from "../../utils/poolEnrollment.js";

export function usePoolEnrollment({ busy, error, request, onEnrolled }) {
  const enrollOpen = ref(false);
  const enrollDraft = ref("");
  const enrollSearch = ref("");
  const enrollPage = ref(1);
  const enrollPageSize = 50;
  const enrollTotal = ref(0);
  const enrollItems = ref([]);
  const selected = ref([]);
  const enrollTable = ref(null);
  const enrollSelectionContainer = ref(null);
  const enrollProgress = ref("");
  const enrollLoading = ref(false);
  const enrollSelectingAll = ref(false);
  const enrollSubmitting = ref(false);

  const enrollLocked = computed(
    () =>
      busy.value ||
      enrollLoading.value ||
      enrollSelectingAll.value ||
      enrollSubmitting.value,
  );

  let enrollTicket = 0;
  let restoringEnrollSelection = false;
  let enrollAbortController;
  let enrollRestoreQueued = false;

  function isSelectable(row) {
    return poolAliasSelectable(row);
  }

  function setEnrollTable(instance) {
    enrollTable.value = instance || null;
  }

  function setEnrollSelectionContainer(element) {
    enrollSelectionContainer.value = element || null;
  }

  async function restoreEnrollSelection() {
    restoringEnrollSelection = true;
    try {
      await nextTick();
      const ids = new Set(selected.value);
      for (const row of enrollItems.value) {
        enrollTable.value?.toggleRowSelection(row, ids.has(row.id));
      }
      await nextTick();
    } finally {
      restoringEnrollSelection = false;
    }
  }

  function queueEnrollRestore() {
    if (enrollRestoreQueued) return;
    enrollRestoreQueued = true;
    void nextTick(async () => {
      try {
        await restoreEnrollSelection();
      } finally {
        enrollRestoreQueued = false;
      }
    });
  }

  const enrollDrag = createCheckboxDragSelection({
    getContainer: () => enrollSelectionContainer.value,
    getSelected: () => selected.value,
    isDisabled: () => enrollLocked.value || !enrollOpen.value,
    onChange: (ids) => {
      const disabled = new Set(
        enrollItems.value.filter((row) => !isSelectable(row)).map((row) => row.id),
      );
      selected.value = ids.filter((id) => !disabled.has(id));
      queueEnrollRestore();
    },
  });

  function beginEnrollRead() {
    enrollDrag.stop();
    enrollAbortController?.abort();
    const ticket = ++enrollTicket;
    enrollAbortController = new AbortController();
    return {
      signal: enrollAbortController.signal,
      current: () => enrollOpen.value && ticket === enrollTicket,
    };
  }

  async function loadEnroll() {
    const scope = beginEnrollRead();
    enrollLoading.value = true;
    error.value = null;
    try {
      const result = await getAliasPage("", { query: enrollSearch.value, enabled: true, limit: enrollPageSize, offset: (enrollPage.value - 1) * enrollPageSize, poolEnrollable: true, view: "summary", signal: scope.signal });
      if (!scope.current()) return;
      restoringEnrollSelection = true;
      enrollItems.value = result.items;
      enrollTotal.value = result.total;
      const stale = new Set(
        result.items.filter((row) => !isSelectable(row)).map((row) => row.id),
      );
      selected.value = selected.value.filter((id) => !stale.has(id));
      await restoreEnrollSelection();
    } catch (e) {
      if (scope.current() && e.name !== "AbortError") error.value = e;
    } finally {
      if (scope.current()) enrollLoading.value = false;
    }
  }

  async function openEnroll() {
    if (busy.value || enrollOpen.value) return;
    enrollOpen.value = true;
    enrollPage.value = 1;
    enrollDraft.value = "";
    enrollSearch.value = "";
    enrollProgress.value = "";
    selected.value = [];
    enrollItems.value = [];
    enrollTotal.value = 0;
    await loadEnroll();
  }

  function closeEnroll() {
    if (!enrollSubmitting.value) enrollOpen.value = false;
  }

  function resetEnroll() {
    enrollDrag.stop();
    ++enrollTicket;
    enrollAbortController?.abort();
    selected.value = [];
    enrollItems.value = [];
    enrollLoading.value = false;
    enrollSelectingAll.value = false;
  }

  watch(
    enrollOpen,
    (open) => {
      if (!open) resetEnroll();
    },
    { flush: "sync" },
  );

  function setEnrollRow(row, checked) {
    if (enrollLocked.value || !isSelectable(row)) return;
    const ids = new Set(selected.value);
    if (checked) ids.add(row.id);
    else ids.delete(row.id);
    selected.value = [...ids];
    queueEnrollRestore();
  }

  function onEnrollSelectionChange(rows) {
    if (restoringEnrollSelection || enrollLocked.value || !enrollOpen.value) return;
    selected.value = mergePoolPageSelection(
      selected.value,
      enrollItems.value,
      rows.filter(isSelectable),
    );
  }

  async function selectCurrentPage() {
    if (enrollLocked.value) return;
    selected.value = [
      ...new Set([
        ...selected.value,
        ...enrollItems.value.filter(isSelectable).map((row) => row.id),
      ]),
    ];
    await restoreEnrollSelection();
  }

  async function invertEnrollPage() {
    if (enrollLocked.value) return;
    const ids = new Set(selected.value);
    for (const row of enrollItems.value.filter(isSelectable)) {
      if (ids.has(row.id)) ids.delete(row.id);
      else ids.add(row.id);
    }
    selected.value = [...ids];
    await restoreEnrollSelection();
  }

  async function clearSelection() {
    if (enrollLocked.value) return;
    enrollDrag.stop();
    selected.value = [];
    await restoreEnrollSelection();
  }

  async function applyEnrollSearch() {
    if (enrollLocked.value) return;
    enrollSearch.value = enrollDraft.value.trim();
    enrollPage.value = 1;
    selected.value = [];
    await loadEnroll();
  }

  async function selectAllResults() {
    if (enrollLocked.value) return;
    const scope = beginEnrollRead();
    enrollSelectingAll.value = true;
    error.value = null;
    try {
      const items = await getAllAliases("", {
        query: enrollSearch.value,
        enabled: true,
        poolEnrollable: true,
        view: "summary",
        signal: scope.signal,
      });
      if (!scope.current()) return;
      selected.value = [...new Set(items.filter(isSelectable).map((row) => row.id))];
      await restoreEnrollSelection();
    } catch (e) {
      if (scope.current() && e.name !== "AbortError") error.value = e;
    } finally {
      if (scope.current()) enrollSelectingAll.value = false;
    }
  }

  async function changeEnrollPage(page) {
    if (enrollLocked.value) return;
    enrollPage.value = Math.max(1, Number(page) || 1);
    await loadEnroll();
  }

  async function enroll() {
    if (enrollLocked.value || !selected.value.length) return;
    enrollDrag.stop();
    const ticket = enrollTicket;
    const current = () => enrollOpen.value && ticket === enrollTicket;
    enrollSubmitting.value = true;
    error.value = null;
    try {
      await submitPoolEnrollment(
        selected.value,
        (ids) => request("/pool/members", "POST", { alias_ids: ids }),
        async ({ done, total, remaining }) => {
          selected.value = remaining;
          enrollProgress.value = tt("已完成 {done}/{total}", "Completed {done}/{total}", { done, total });
          await restoreEnrollSelection();
        },
        current,
      );
      if (current()) {
        enrollOpen.value = false;
        await onEnrolled?.();
      }
    } catch (e) {
      if (current()) error.value = e;
    } finally {
      enrollSubmitting.value = false;
    }
  }

  return {
    enrollOpen,
    enrollDraft,
    enrollSearch,
    enrollPage,
    enrollPageSize,
    enrollTotal,
    enrollItems,
    selected,
    enrollProgress,
    enrollLoading,
    enrollSelectingAll,
    enrollSubmitting,
    enrollLocked,
    enrollDrag,
    isSelectable,
    setEnrollTable,
    setEnrollSelectionContainer,
    openEnroll,
    closeEnroll,
    resetEnroll,
    setEnrollRow,
    onEnrollSelectionChange,
    selectCurrentPage,
    invertEnrollPage,
    clearSelection,
    applyEnrollSearch,
    selectAllResults,
    changeEnrollPage,
    enroll,
  };
}
