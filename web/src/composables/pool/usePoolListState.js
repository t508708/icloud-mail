import { ref } from "vue";

export function usePoolListState({
  memberPage,
  leasePage,
  onReloadMembers,
  onReloadLeases,
  onReloadClients,
  onReloadAccounts,
}) {
  const memberPageSize = ref(50);
  const leasePageSize = ref(50);

  const memberSortBy = ref("");
  const memberSortOrder = ref("");
  const leaseSortBy = ref("");
  const leaseSortOrder = ref("");
  const clientSortBy = ref("");
  const clientSortOrder = ref("");
  const accountSortBy = ref("");
  const accountSortOrder = ref("");

  function changeMemberPageSize(nextSize) {
    memberPageSize.value = Number(nextSize) || 50;
    memberPage.value = 1;
    onReloadMembers?.();
  }

  function changeMemberSort({ sort = "", order = "" } = {}) {
    memberSortBy.value = sort;
    memberSortOrder.value = order;
    memberPage.value = 1;
    onReloadMembers?.();
  }

  function changeLeasePageSize(nextSize) {
    leasePageSize.value = Number(nextSize) || 50;
    leasePage.value = 1;
    onReloadLeases?.();
  }

  function changeLeaseSort({ sort = "", order = "" } = {}) {
    leaseSortBy.value = sort;
    leaseSortOrder.value = order;
    leasePage.value = 1;
    onReloadLeases?.();
  }

  function changeClientSort({ sort = "", order = "" } = {}) {
    clientSortBy.value = sort;
    clientSortOrder.value = order;
    onReloadClients?.();
  }

  function changeAccountSort({ sort = "", order = "" } = {}) {
    accountSortBy.value = sort;
    accountSortOrder.value = order;
    onReloadAccounts?.();
  }

  return {
    memberPageSize,
    leasePageSize,
    memberSortBy,
    memberSortOrder,
    leaseSortBy,
    leaseSortOrder,
    clientSortBy,
    clientSortOrder,
    accountSortBy,
    accountSortOrder,
    changeMemberPageSize,
    changeMemberSort,
    changeLeasePageSize,
    changeLeaseSort,
    changeClientSort,
    changeAccountSort,
  };
}
