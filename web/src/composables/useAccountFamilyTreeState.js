import { computed, ref } from "vue";
import {
  buildAccountFamilyTree,
  formatAccountRegionBadge,
  paginateAccountFamilyTree,
} from "../utils/accountFamilyTree.js";

export function useAccountFamilyTreeState({ rawItems, currentPage, pageSize, searchQuery }) {
  const viewMode = ref("tree");
  const collapsedKeys = ref(new Set());

  const isTreeMode = computed(() => viewMode.value === "tree");

  const tree = computed(() =>
    isTreeMode.value
      ? buildAccountFamilyTree(rawItems.value, {
          collapsedKeys: collapsedKeys.value,
          searchQuery: searchQuery.value,
        })
      : null,
  );

  const pagedTree = computed(() =>
    tree.value
      ? paginateAccountFamilyTree(tree.value, {
          page: currentPage.value,
          pageSize: pageSize.value,
          collapsedKeys: collapsedKeys.value,
          searchQuery: searchQuery.value,
        })
      : null,
  );

  const collapsibleGroupKeys = computed(() => tree.value?.collapsibleGroupKeys || []);
  const allCollapsed = computed(
    () =>
      collapsibleGroupKeys.value.length > 0 &&
      collapsibleGroupKeys.value.every((key) => collapsedKeys.value.has(key)),
  );

  function toggleGroup(groupKey) {
    if (!groupKey) return;
    const next = new Set(collapsedKeys.value);
    if (next.has(groupKey)) next.delete(groupKey);
    else next.add(groupKey);
    collapsedKeys.value = next;
  }

  function toggleAll() {
    if (allCollapsed.value) {
      collapsedKeys.value = new Set();
    } else {
      collapsedKeys.value = new Set(collapsibleGroupKeys.value);
    }
  }

  return {
    viewMode,
    isTreeMode,
    collapsedKeys,
    tree,
    pagedTree,
    collapsibleGroupKeys,
    allCollapsed,
    toggleGroup,
    toggleAll,
    formatRegionBadge: formatAccountRegionBadge,
  };
}
