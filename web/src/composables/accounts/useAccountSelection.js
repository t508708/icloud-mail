import { computed, ref, watch } from "vue";

import { createCheckboxDragSelection } from "../../utils/checkboxDragSelection.js";

function normalizeAccountId(raw) {
  const id = Number(raw);
  return Number.isSafeInteger(id) && id > 0 ? id : 0;
}

export function isAccountMemberRole(row) {
  if (!row || row.mailboxType === "custom") return false;
  const status = String(row.familyMembershipStatus || "").trim().toLowerCase();
  if (status === "organizer") return false;
  if (status === "member") return true;
  return String(row.accountRole || "").trim().toLowerCase() === "member";
}

/**
 * 账号列表多选与拖拽连选状态管理（桌面虚拟表 + 移动端卡片共用）。
 */
export function useAccountSelection({
  visibleRows,
  allLoadedRows = visibleRows,
  tree = null,
  isDisabled = () => false,
  filterResetDeps = null,
} = {}) {
  const selectedIds = ref([]);
  const selectedRecords = ref(new Map());
  const selectionContainer = ref(null);
  const isDragging = ref(false);

  const selectedIdSet = computed(() => new Set(selectedIds.value));

  const visibleRowList = computed(() => (Array.isArray(visibleRows?.value) ? visibleRows.value : []));
  const loadedRowList = computed(() => (Array.isArray(allLoadedRows?.value) ? allLoadedRows.value : []));

  const visibleIdSet = computed(() => {
    const set = new Set();
    for (const row of visibleRowList.value) {
      const id = normalizeAccountId(row?.id);
      if (id > 0) set.add(id);
    }
    return set;
  });

  const rowLookupMap = computed(() => {
    const map = new Map();
    for (const row of loadedRowList.value) {
      const id = normalizeAccountId(row?.id);
      if (id > 0) map.set(id, row);
    }
    for (const row of visibleRowList.value) {
      const id = normalizeAccountId(row?.id);
      if (id > 0) map.set(id, row);
    }
    return map;
  });

  function isSelected(id) {
    const normalized = normalizeAccountId(id);
    return normalized > 0 && selectedIdSet.value.has(normalized);
  }

  const selectedCount = computed(() => selectedIds.value.length);

  const selectedPrimaryCount = computed(() => {
    let count = 0;
    for (const id of selectedIds.value) {
      const row = rowLookupMap.value.get(id) || selectedRecords.value.get(id);
      if (!isAccountMemberRole(row)) count += 1;
    }
    return count;
  });

  const selectedMemberCount = computed(() => {
    let count = 0;
    for (const id of selectedIds.value) {
      const row = rowLookupMap.value.get(id) || selectedRecords.value.get(id);
      if (isAccountMemberRole(row)) count += 1;
    }
    return count;
  });

  const hiddenSelectedCount = computed(() => {
    let count = 0;
    for (const id of selectedIds.value) {
      if (!visibleIdSet.value.has(id)) count += 1;
    }
    return count;
  });

  const isAllVisibleSelected = computed(() => {
    const rows = visibleRowList.value;
    if (!rows.length) return false;
    return rows.every((row) => isSelected(row?.id));
  });

  const isIndeterminate = computed(() => {
    const rows = visibleRowList.value;
    if (!rows.length) return false;
    let count = 0;
    for (const row of rows) {
      if (isSelected(row?.id)) count += 1;
    }
    return count > 0 && count < rows.length;
  });

  function commitSelection(ids) {
    const lookup = rowLookupMap.value;
    const prevRecords = selectedRecords.value;
    const nextRecords = new Map();
    const nextIds = [];
    for (const rawId of ids) {
      const id = normalizeAccountId(rawId);
      if (!id || nextRecords.has(id)) continue;
      const row = lookup.get(id) || prevRecords.get(id) || { id };
      nextRecords.set(id, row);
      nextIds.push(id);
    }
    selectedRecords.value = nextRecords;
    selectedIds.value = nextIds;
  }

  const drag = createCheckboxDragSelection({
    getContainer: () => selectionContainer.value,
    getSelected: () => selectedIds.value,
    isDisabled: () => Boolean(isDisabled?.()),
    onChange: commitSelection,
    onActiveChange: (active) => {
      isDragging.value = active;
    },
  });

  function clearSelection() {
    drag.stop();
    if (!selectedIds.value.length && selectedRecords.value.size === 0) return;
    selectedIds.value = [];
    selectedRecords.value = new Map();
  }

  function toggleRow(idOrRow, forceSelected) {
    if (isDisabled?.()) return;
    const rowObj = idOrRow && typeof idOrRow === "object" ? idOrRow : null;
    const id = normalizeAccountId(rowObj ? rowObj.id : idOrRow);
    if (!id) return;

    const shouldSelect =
      typeof forceSelected === "boolean" ? forceSelected : !selectedIdSet.value.has(id);
    const nextIds = new Set(selectedIds.value);
    const nextRecords = new Map(selectedRecords.value);
    if (shouldSelect) {
      nextIds.add(id);
      nextRecords.set(id, rowObj || rowLookupMap.value.get(id) || nextRecords.get(id) || { id });
    } else {
      nextIds.delete(id);
      nextRecords.delete(id);
    }
    selectedRecords.value = nextRecords;
    selectedIds.value = [...nextIds];
  }

  function toggleAllVisible(forceSelected) {
    if (isDisabled?.()) return;
    const rows = visibleRowList.value;
    if (!rows.length) return;
    const shouldSelect =
      typeof forceSelected === "boolean" ? forceSelected : !isAllVisibleSelected.value;

    const pageIds = new Set();
    for (const row of rows) {
      const id = normalizeAccountId(row?.id);
      if (id) pageIds.add(id);
    }

    const nextIds = selectedIds.value.filter((id) => !pageIds.has(id));
    const nextRecords = new Map(selectedRecords.value);
    if (shouldSelect) {
      for (const row of rows) {
        const id = normalizeAccountId(row?.id);
        if (!id) continue;
        nextIds.push(id);
        nextRecords.set(id, row);
      }
    } else {
      for (const id of pageIds) {
        nextRecords.delete(id);
      }
    }
    selectedRecords.value = nextRecords;
    selectedIds.value = [...new Set(nextIds)];
  }

  function selectOnlyRole(role) {
    if (isDisabled?.()) return 0;
    const wantMember = String(role || "").trim().toLowerCase() === "member";
    const matched = [];
    for (const row of visibleRowList.value) {
      const id = normalizeAccountId(row?.id);
      if (!id) continue;
      if (isAccountMemberRole(row) === wantMember) {
        matched.push(id);
      }
    }
    commitSelection(matched);
    return matched.length;
  }

  function findAttachedMembersForSelectedPrimaries() {
    const selected = selectedIdSet.value;
    if (!selected.size) return [];

    const selectedPrimaryIds = new Set();
    const selectedGroupKeys = new Set();
    for (const id of selected) {
      const row = rowLookupMap.value.get(id) || selectedRecords.value.get(id);
      if (!row || isAccountMemberRole(row)) continue;
      selectedPrimaryIds.add(id);
      const gk = String(row.familyGroupKey || row._treeGroupKey || "").trim();
      if (gk && !gk.startsWith("row:")) {
        selectedGroupKeys.add(gk);
      }
    }

    const memberIds = new Set();
    // 1. 若有已构建的家庭树，优先精确采集挂靠在该主号分组下的全部本地子号（含折叠项）
    const topGroups = tree?.value?.topGroups;
    if (Array.isArray(topGroups)) {
      for (const group of topGroups) {
        if (group?.role !== "organizer") continue;
        const orgId = normalizeAccountId(group?.item?.id);
        if (!orgId || !selectedPrimaryIds.has(orgId)) continue;
        for (const child of group.children || []) {
          const cid = normalizeAccountId(child?.id);
          if (cid && cid !== orgId) memberIds.add(cid);
        }
      }
    }

    // 2. 兜底扫描所有已加载账号记录（覆盖列表模式或未挂载到 tree 的场景）
    for (const row of rowLookupMap.value.values()) {
      const id = normalizeAccountId(row?.id);
      if (!id || selectedPrimaryIds.has(id) || !isAccountMemberRole(row)) continue;
      const orgId = normalizeAccountId(row.familyOrganizerAccountId);
      const gk = String(row.familyGroupKey || "").trim();
      if ((orgId && selectedPrimaryIds.has(orgId)) || (gk && selectedGroupKeys.has(gk))) {
        memberIds.add(id);
      }
    }

    return [...memberIds];
  }

  const attachedMemberCandidatesCount = computed(() => {
    const candidates = findAttachedMembersForSelectedPrimaries();
    return candidates.filter((id) => !selectedIdSet.value.has(id)).length;
  });

  function selectAttachedMembersOfSelected() {
    if (isDisabled?.()) return 0;
    const candidates = findAttachedMembersForSelectedPrimaries();
    const toAdd = candidates.filter((id) => !selectedIdSet.value.has(id));
    if (!toAdd.length) return 0;
    commitSelection([...selectedIds.value, ...toAdd]);
    return toAdd.length;
  }

  function pruneMissingIds(validIdSet) {
    if (!selectedIds.value.length) return;
    const valid = validIdSet instanceof Set ? validIdSet : new Set(validIdSet || []);
    const filtered = selectedIds.value.filter((id) => valid.has(id));
    if (filtered.length !== selectedIds.value.length) {
      commitSelection(filtered);
    }
  }

  function syncRecords(nextRows = []) {
    if (!selectedRecords.value.size || !Array.isArray(nextRows) || !nextRows.length) return;
    let changed = false;
    const nextRecords = new Map(selectedRecords.value);
    for (const row of nextRows) {
      const id = normalizeAccountId(row?.id);
      if (id && nextRecords.has(id)) {
        nextRecords.set(id, row);
        changed = true;
      }
    }
    if (changed) {
      selectedRecords.value = nextRecords;
    }
  }

  if (filterResetDeps) {
    watch(filterResetDeps, () => {
      clearSelection();
    });
  }

  return {
    selectedIds,
    selectedIdSet,
    selectedRecords,
    selectionContainer,
    isDragging,
    selectedCount,
    selectedPrimaryCount,
    selectedMemberCount,
    hiddenSelectedCount,
    isAllVisibleSelected,
    isIndeterminate,
    attachedMemberCandidatesCount,
    drag,
    isSelected,
    toggleRow,
    toggleAllVisible,
    selectOnlyRole,
    selectAttachedMembersOfSelected,
    clearSelection,
    pruneMissingIds,
    syncRecords,
  };
}
