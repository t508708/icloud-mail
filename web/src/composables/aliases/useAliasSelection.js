import { computed, ref } from "vue";

import { createCheckboxDragSelection } from "../../utils/checkboxDragSelection.js";
import { isAliasExportable } from "./aliasPredicates.js";

/**
 * 隐私邮箱跨页多选、拖拽连选与本页全选/反选状态管理。
 */
export function useAliasSelection({ aliases, isDisabled }) {
  const selectedAliasIds = ref([]);
  const selectedAliasRecords = ref(new Map());
  const aliasSelectionContainer = ref(null);
  const aliasSelectionActive = ref(false);

  function isAliasSelected(id) {
    return selectedAliasRecords.value.has(id);
  }

  const selectedAliases = computed(() =>
    selectedAliasIds.value
      .map((id) => selectedAliasRecords.value.get(id))
      .filter(Boolean)
      .filter(isAliasExportable),
  );

  const allAliasesSelected = computed(
    () =>
      aliases.value.length > 0 &&
      aliases.value.every((alias) => isAliasSelected(alias.id)),
  );

  // 保持既有命名以兼容批量选择工具条与视图测试。
  const someExportableAliasesSelected = computed(() => {
    const selectedCount = aliases.value.filter((alias) =>
      isAliasSelected(alias.id),
    ).length;
    return selectedCount > 0 && selectedCount < aliases.value.length;
  });

  function updateAliasSelection(ids) {
    const rows = new Map(aliases.value.map((alias) => [alias.id, alias]));
    const records = new Map();
    for (const id of ids) {
      const row = rows.get(id) || selectedAliasRecords.value.get(id);
      if (row) records.set(id, row);
    }
    selectedAliasRecords.value = records;
    selectedAliasIds.value = [...records.keys()];
  }

  const aliasDrag = createCheckboxDragSelection({
    getContainer: () => aliasSelectionContainer.value,
    getSelected: () => selectedAliasIds.value,
    isDisabled: () => Boolean(isDisabled?.()),
    onChange: updateAliasSelection,
    onActiveChange: (active) => {
      aliasSelectionActive.value = active;
    },
  });

  function clearAliasSelection() {
    aliasDrag.stop();
    selectedAliasIds.value = [];
    selectedAliasRecords.value = new Map();
  }

  function setAliasSelected(alias, selected) {
    if (isDisabled?.()) return;
    const selectedIds = new Set(selectedAliasIds.value);
    if (selected) selectedIds.add(alias.id);
    else selectedIds.delete(alias.id);
    selectedAliasIds.value = [...selectedIds];
    const records = new Map(selectedAliasRecords.value);
    if (selected) records.set(alias.id, alias);
    else records.delete(alias.id);
    selectedAliasRecords.value = records;
  }

  function applyAllAliasesSelected(selected) {
    if (isDisabled?.()) return;
    const pageIds = new Set(aliases.value.map((alias) => alias.id));
    const ids = selectedAliasIds.value.filter((id) => !pageIds.has(id));
    if (selected) ids.push(...aliases.value.map((alias) => alias.id));
    selectedAliasIds.value = [...new Set(ids)];
    const records = new Map(selectedAliasRecords.value);
    if (selected) aliases.value.forEach((alias) => records.set(alias.id, alias));
    else pageIds.forEach((id) => records.delete(id));
    selectedAliasRecords.value = records;
  }

  function invertCurrentPageSelection() {
    if (isDisabled?.()) return;
    const ids = new Set(selectedAliasIds.value);
    for (const alias of aliases.value) {
      if (ids.has(alias.id)) ids.delete(alias.id);
      else ids.add(alias.id);
    }
    updateAliasSelection([...ids]);
  }

  function syncSelectedRecordsFromPage(nextAliases) {
    const records = new Map(selectedAliasRecords.value);
    nextAliases.forEach((alias) => {
      if (records.has(alias.id)) {
        records.set(alias.id, alias);
      }
    });
    selectedAliasRecords.value = records;
  }

  return {
    selectedAliasIds,
    selectedAliasRecords,
    aliasSelectionContainer,
    aliasSelectionActive,
    selectedAliases,
    allAliasesSelected,
    someExportableAliasesSelected,
    aliasDrag,
    isAliasSelected,
    setAliasSelected,
    applyAllAliasesSelected,
    updateAliasSelection,
    invertCurrentPageSelection,
    clearAliasSelection,
    syncSelectedRecordsFromPage,
  };
}
