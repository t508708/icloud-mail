<template>
  <section class="page-stack pool-page">
      <SectionHeader class="lg-crystal-bar lg-conic-rim" :title="tt('邮箱池', 'Mailbox Pool')" :description="tt('管理池内库存、租约分配与项目密钥。', 'Manage pool inventory, leases, and API keys.')">
        <template #actions>
          <PoolPublicStatusPopover v-if="auth.canAccount(0, 'view')" />
          <el-button plain @click="openSandboxDialog()" data-i18n="poolSec.header.sandboxBtn">{{ tt("沙箱调试", "Sandbox") }}</el-button>
          <el-button v-if="auth.canAccount(0, 'view')" plain @click="openWebhookDrawer()" data-i18n="poolSec.header.webhookDrawerBtn">{{ tt("推送流水", "Webhooks") }}</el-button>
          <el-button :loading="loading" @click="refresh(true)" data-i18n="common.refresh">{{ tt("刷新", "Refresh") }}</el-button>
        </template>
      </SectionHeader>

      <RequestAlert v-if="error" :error="error" closable @close="error = null" />

      <PoolCommercialBar ref="commercialBarRef" v-model:days="usageDays" :enrolled-total="enrolledTotal" :auto-load="false" @change="changeUsageDays" @error="error = $event" />

      <el-tabs v-model="tab" @tab-change="refreshTab">
        <el-tab-pane :label="tt('池内库存', 'Inventory')" name="members">
          <PoolMembersTab
            v-model:member-state="memberState" v-model:search="search" v-model:member-page="memberPage"
            :member-page-size="memberPageSize" :sort-by="memberSortBy" :sort-order="memberSortOrder"
            :members="members" :enrolled-total="enrolledTotal" :loaded="membersLoaded" :loading="loading || membersLoading" :busy="busy"
            @size-change="changeMemberPageSize" @sort-change="changeMemberSort" @reload="loadMembers()"
            @open-enroll="openEnroll" @open-inbox="openInboxDrawer" @show-credentials="showCredentials" @toggle-member="setMember" @member-action="handleMemberAction"
          />
        </el-tab-pane>

        <el-tab-pane :label="tt('租约记录', 'Leases')" name="leases">
          <PoolLeasesTab
            v-model:lease-state="leaseState" v-model:client-filter="clientFilter" v-model:lease-page="leasePage"
            v-model:include-released="includeReleasedLeases"
            :lease-page-size="leasePageSize" :sort-by="leaseSortBy" :sort-order="leaseSortOrder"
            :leases="leases" :clients="clients" :loaded="leasesLoaded" :loading="loading || leasesLoading" :busy="busy"
            @size-change="changeLeasePageSize" @sort-change="handleLeaseSortChange" @reload="loadLeases()"
            @open-inbox="openInboxDrawer" @act-lease="actLease" @show-credentials="showCredentials"
          />
        </el-tab-pane>

        <el-tab-pane :label="tt('项目密钥', 'API Keys')" name="clients">
          <PoolClientsTab
            v-model:project-name="projectName" v-model:project-mode="projectMode" :filter-keyword="clientSearchKeyword"
            :sort-by="clientSortBy" :sort-order="clientSortOrder" :clients="clients" :clients-loaded="clientsLoaded"
            :project-overviews="projectOverviews" :pool-available="poolAvailable"
            :usage-days="usageDays" :usage-summary-loaded="usageSummaryLoaded"
            :loading="loading" :clients-loading="clientsLoading" :busy="busy"
            @update:filter-keyword="updateClientFilterKeyword" @sort-change="changeClientSort"
            @create-client="createClient" @open-create-rule="openCreateClientRuleDialog" @open-commercial="openCommercialDialog"
            @open-webhook-deliveries="openWebhookDrawer" @open-project-leases="openProjectLeases" @open-project-shared="openProjectShared"
            @open-edit-rule="openEditClientRuleDialog" @update-client="updateClient" @client-action="handleClientAction"
          />
        </el-tab-pane>

        <el-tab-pane :label="t('poolSec.tabs.shared', {}, '项目共用邮箱')" name="shared">
          <PoolSharedTab
            v-model:shared-client-id="sharedClientId" v-model:shared-account-id="sharedAccountId" v-model:shared-claim-count="sharedClaimCount" v-model:shared-page="sharedPage"
            :clients="clients" :shared-accounts="sharedAccounts" :shared-accounts-loading="sharedAccountsLoading"
            :shared-mailboxes="sharedMailboxes" :shared-page-size="sharedPageSize" :sort-by="sharedSortBy" :sort-order="sharedSortOrder"
            :shared-loading="sharedLoading" :shared-exporting="sharedExporting" :shared-claiming="sharedClaiming" :shared-has-selection="sharedHasSelection"
            :shared-can-associate="sharedCanAssociate" :search-shared-accounts="searchSharedAccounts" :loading="loading" :busy="busy"
            @size-change="changeSharedPageSize" @sort-change="changeSharedSort" @change-selection="changeSharedSelection"
            @claim-mailboxes="claimAndExportSharedMailboxes" @download-mailboxes="downloadSharedProjectScopedMailboxes"
            @remove-mailbox="removeSharedMailbox" @reload-mailboxes="loadSharedMailboxes()" @open-inbox="openInboxDrawer"
          />
        </el-tab-pane>

        <el-tab-pane :label="tt('自动补号', 'Auto-Fill')" name="accounts">
          <PoolAccountsTab
            :accounts="accounts" :loaded="accountsLoaded" :loading="loading || accountsLoading" :busy="busy"
            :sort-by="accountSortBy" :sort-order="accountSortOrder" @sort-change="changeAccountSort"
            @toggle-auto-enroll="toggleAutoEnroll" @toggle-auto-create="toggleAutoCreate" @save-account="saveAccount"
            @enroll-missing="enrollAccountMissing" @enable-all-auto-enroll="enableAllAutoEnroll"
          />
        </el-tab-pane>

        <el-tab-pane :label="tt('接入指南', 'API Guide')" name="api">
          <PoolApiGuideTab />
        </el-tab-pane>
      </el-tabs>

      <PoolEnrollDialog
        v-model:open="enrollOpen" v-model:draft="enrollDraft"
        :items="enrollItems" :selected="selected" :total="enrollTotal" :page="enrollPage" :page-size="enrollPageSize"
        :progress="enrollProgress" :loading="enrollLoading" :selecting-all="enrollSelectingAll"
        :submitting="enrollSubmitting" :locked="enrollLocked" :error="error" :is-selectable="isSelectable"
        :set-table-ref="setEnrollTable" :set-container-ref="setEnrollSelectionContainer" :on-pointer-down="enrollDrag.pointerDown"
        @clear-error="error = null" @apply-search="applyEnrollSearch" @select-page="selectCurrentPage"
        @invert-page="invertEnrollPage" @select-all="selectAllResults" @clear-selection="clearSelection"
        @selection-change="onEnrollSelectionChange" @toggle-row="setEnrollRow" @page-change="changeEnrollPage"
        @close="closeEnroll" @submit="enroll"
      />

      <PoolRuleAndSecretDialogs
        v-model:secret-open="secretOpen" v-model:rule-dialog-open="ruleDialogOpen"
        :secret-title="secretTitle" :secret="secret" :rule-form="ruleForm" :busy="busy"
        @clear-secret="secret = ''" @copy-secret="copySecret" @apply-preset="applyPresetToRuleForm" @submit-rule="submitClientRuleDialog"
      />

      <MailboxInboxDrawer v-model="inboxDrawer.open" :alias-id="inboxDrawer.aliasId" :address="inboxDrawer.address" />
      <PoolClientCommercialDialog v-model="commercialDialogOpen" :client="commercialClient" :csrf-token="auth.state.csrfToken" @saved="refreshClientsAfterPolicy" />
      <PoolWebhookDeliveriesDrawer v-model="webhookDrawerOpen" :initial-client-id="webhookDrawerClientId" :clients="clients" />
      <PoolSandboxDialog v-model="sandboxDialogOpen" :recent-api-key="secret" />
  </section>
</template>

<script setup>
import { computed, onActivated, onBeforeUnmount, onMounted, ref, shallowReactive, shallowRef, watch } from "vue";
import { useRoute, useRouter } from "vue-router";
import { ElMessage, ElMessageBox } from "element-plus";
import { apiRequest } from "../api/client.js";
import { getAccountPage, getPoolUsageSummary } from "../api/admin.js";
import { buildPoolAccountsPath, buildPoolClientsPath, buildPoolLeasesPath, buildPoolMembersPath } from "../api/pool.js";
import MailboxInboxDrawer from "../components/MailboxInboxDrawer.vue";
import PoolClientCommercialDialog from "../components/PoolClientCommercialDialog.vue";
import PoolCommercialBar from "../components/PoolCommercialBar.vue";
import RequestAlert from "../components/RequestAlert.vue";
import SectionHeader from "../components/SectionHeader.vue";
import PoolAccountsTab from "../components/pool/PoolAccountsTab.vue";
import PoolApiGuideTab from "../components/pool/PoolApiGuideTab.vue";
import PoolClientsTab from "../components/pool/PoolClientsTab.vue";
import PoolEnrollDialog from "../components/pool/PoolEnrollDialog.vue";
import PoolLeasesTab from "../components/pool/PoolLeasesTab.vue";
import PoolMembersTab from "../components/pool/PoolMembersTab.vue";
import PoolPublicStatusPopover from "../components/pool/PoolPublicStatusPopover.vue";
import PoolRuleAndSecretDialogs from "../components/pool/PoolRuleAndSecretDialogs.vue";
import PoolSandboxDialog from "../components/pool/PoolSandboxDialog.vue";
import PoolSharedTab from "../components/pool/PoolSharedTab.vue";
import PoolWebhookDeliveriesDrawer from "../components/pool/PoolWebhookDeliveriesDrawer.vue";
import { usePoolClientActions } from "../composables/pool/usePoolClientActions.js";
import { usePoolEnrollment } from "../composables/pool/usePoolEnrollment.js";
import { usePoolListState } from "../composables/pool/usePoolListState.js";
import { usePoolSharedMailboxes } from "../composables/pool/usePoolSharedMailboxes.js";
import * as i18nMod from "../i18n/index.js";
import { useAuth } from "../stores/auth.js";
import { buildProjectMailboxExportText } from "../utils/projectMailboxExport.js";

defineOptions({ name: "PoolView" });
const _i18n = typeof i18nMod !== "undefined" && typeof i18nMod.useI18n === "function" ? i18nMod.useI18n() : null;
const t = _i18n ? _i18n.t : (_k, _p, fb) => fb || "";
const isEnglish = _i18n?.isEnglish ?? { value: false };
const tt = _i18n && typeof _i18n.tt === "function" ? _i18n.tt : (zh, en) => (isEnglish.value ? en : zh);

function parseRouteClientId(query) {
  const raw = query?.client_id;
  return (Array.isArray(raw) ? String(raw[0] ?? "") : String(raw ?? "")).trim();
}

const route = useRoute();
const router = useRouter();
const auth = useAuth();
const initialRouteClientId = parseRouteClientId(route.query);
const tab = ref(initialRouteClientId ? "clients" : "members");
const clientSearchKeyword = ref(initialRouteClientId);
const loading = ref(true);
const busy = ref(false);
const error = ref(null);
const commercialBarRef = ref(null);

const members = shallowRef({ items: [], total: 0 }), enrolledTotal = ref(null), leases = shallowRef({ items: [], total: 0 });
const clients = shallowRef([]), accounts = shallowRef([]);
const membersLoaded = ref(false), membersLoading = ref(false);
const leasesLoaded = ref(false), leasesLoading = ref(false);
const accountsLoaded = ref(false), accountsLoading = ref(false);
const clientsLoaded = ref(false), clientsLoading = ref(false);
const commercialDialogOpen = ref(false), commercialClient = shallowRef(null);
const webhookDrawerOpen = ref(false), webhookDrawerClientId = ref(""), sandboxDialogOpen = ref(false);
const usageDays = ref(7), usageItems = shallowRef([]), projectOverviews = shallowRef([]);
const poolAvailable = ref(null), usageSummaryLoaded = ref(false);

const memberState = ref(""), leaseState = ref(""), includeReleasedLeases = ref(false);
const search = ref(""), clientFilter = ref(""), memberPage = ref(1), leasePage = ref(1);

let clientsInFlight, clientsController, poolRefreshController, usageSummaryController;
let poolRefreshTicket = 0, memberReadTicket = 0, leaseReadTicket = 0, accountReadTicket = 0, usageReadTicket = 0;
let poolViewActive = true, skipFirstActivated = true;
const isPoolViewActive = () => poolViewActive;
const request = (path, method = "GET", body, signal) => apiRequest(path, { method, body, signal, csrfToken: auth.state.csrfToken });

const {
  memberPageSize, leasePageSize, memberSortBy, memberSortOrder, leaseSortBy, leaseSortOrder,
  clientSortBy, clientSortOrder, accountSortBy, accountSortOrder,
  changeMemberPageSize, changeMemberSort, changeLeasePageSize, changeLeaseSort, changeClientSort, changeAccountSort,
} = usePoolListState({
  memberPage, leasePage,
  onReloadMembers: () => void loadMembers(),
  onReloadLeases: () => void loadLeases(),
  onReloadClients: () => void reloadSortedClients(),
  onReloadAccounts: () => void loadPoolAccounts(),
});
leaseSortBy.value = "created_at";
leaseSortOrder.value = "desc";

function handleLeaseSortChange(payload = {}) {
  const incomingSort = String(payload?.sort ?? payload?.sortBy ?? "").trim();
  const incomingOrder = String(payload?.order ?? payload?.sortOrder ?? "").trim().toLowerCase();
  if (!incomingSort) {
    const nextOrder = leaseSortBy.value === "created_at" && leaseSortOrder.value === "desc" ? "asc" : "desc";
    changeLeaseSort({ sort: "created_at", order: nextOrder });
    return;
  }
  changeLeaseSort({ sort: incomingSort, order: incomingOrder === "asc" ? "asc" : "desc" });
}

async function attempt(fn) {
  if (!poolViewActive) return undefined;
  try {
    return await fn();
  } catch (e) {
    if (poolViewActive && e.name !== "AbortError") error.value = e;
    return undefined;
  }
}

async function mutate(fn) {
  if (!poolViewActive || busy.value) return;
  busy.value = true;
  error.value = null;
  try {
    const committed = await fn();
    if (!poolViewActive || committed === false) return;
    enrolledTotal.value = null;
    await refresh(true);
  } catch (e) {
    if (!poolViewActive) return;
    if (e !== "cancel" && e !== "close") error.value = e;
  } finally {
    if (poolViewActive) busy.value = false;
  }
}

const {
  projectName, projectMode, secretOpen, secretTitle, secret, inboxDrawer, ruleDialogOpen, ruleForm,
  openInboxDrawer, openCreateClientRuleDialog, openEditClientRuleDialog, applyPresetToRuleForm,
  submitClientRuleDialog, createClient, updateClient, copyClientKey, deleteClient, showCredentials, copySecret,
} = usePoolClientActions({ request, attempt, mutate, isAlive: isPoolViewActive });

const {
  sharedClientId, sharedAccountId, sharedClaimCount, sharedAccounts, sharedAccountsLoading, sharedMailboxes,
  sharedPage, sharedPageSize, sharedSortBy, sharedSortOrder, sharedLoading, sharedExporting, sharedClaiming,
  sharedHasSelection, sharedCanAssociate, searchSharedAccounts, loadSharedContext, loadSharedMailboxes,
  changeSharedSelection, changeSharedPageSize, changeSharedSort, claimAndExportSharedMailboxes, removeSharedMailbox,
  downloadSharedProjectScopedMailboxes, abortSharedRead, disposeSharedMailboxes,
} = usePoolSharedMailboxes({
  tab, clients, busy, error, request, mutate, isAlive: isPoolViewActive,
  fetchAccountsPage: (normalizedQuery, signal) =>
    getAccountPage({ query: normalizedQuery, limit: 50, offset: 0, signal }),
  exportProjectText: (items) =>
    buildProjectMailboxExportText(items, location.origin, { preferProjectToken: true }),
});

const {
  enrollOpen, enrollDraft, enrollPage, enrollPageSize, enrollTotal, enrollItems, selected,
  enrollProgress, enrollLoading, enrollSelectingAll, enrollSubmitting, enrollLocked, enrollDrag,
  isSelectable, setEnrollTable, setEnrollSelectionContainer, openEnroll, closeEnroll, resetEnroll,
  setEnrollRow, onEnrollSelectionChange, selectCurrentPage, invertEnrollPage, clearSelection,
  applyEnrollSearch, selectAllResults, changeEnrollPage, enroll,
} = usePoolEnrollment({ busy, error, request, onEnrolled: () => { enrolledTotal.value = null; return refresh(true); } });

const canReadUsageSummary = computed(() => auth.canAccount(0, "view") || auth.canAccount(0, "manage_keys"));

async function loadUsageSummary(daysOverride, signal) {
  if (!canReadUsageSummary.value) return;
  const targetDays = Number(daysOverride ?? usageDays.value) || 7;
  const ticket = ++usageReadTicket;
  let ownController = null;
  let effectiveSignal = signal instanceof AbortSignal ? signal : undefined;
  if (!effectiveSignal) {
    usageSummaryController?.abort();
    ownController = new AbortController();
    usageSummaryController = ownController;
    effectiveSignal = ownController.signal;
  }
  try {
    const res = await getPoolUsageSummary({ days: targetDays }, { signal: effectiveSignal });
    if (poolViewActive && ticket === usageReadTicket && res) {
      usageItems.value = Array.isArray(res?.items) ? res.items : [];
      projectOverviews.value = Array.isArray(res?.projects) ? res.projects : [];
      poolAvailable.value = res?.pool_available !== undefined && res?.pool_available !== null ? Number(res.pool_available) : null;
      usageSummaryLoaded.value = true;
    }
  } catch (e) {
    if (poolViewActive && ticket === usageReadTicket && e?.name !== "AbortError") {
      // Keep previous summary intact when a background period switch fails transiently.
    }
  } finally {
    if (ownController && usageSummaryController === ownController) {
      usageSummaryController = null;
    }
  }
}

function changeUsageDays(nextDays) {
  const days = Number(nextDays ?? usageDays.value) || 7;
  usageDays.value = days;
  if (tab.value === "clients" || usageSummaryLoaded.value) {
    void loadUsageSummary(days);
  }
}
function openCommercialDialog(row) { commercialClient.value = row; commercialDialogOpen.value = true; }
function openWebhookDrawer(clientId = "") { webhookDrawerClientId.value = clientId == null ? "" : String(clientId); webhookDrawerOpen.value = true; }
function openSandboxDialog() { sandboxDialogOpen.value = true; }
function openProjectLeases(clientId) {
  clientFilter.value = String(clientId ?? "");
  leaseState.value = "";
  leasePage.value = 1;
  tab.value = "leases";
  void loadLeases();
}
function openProjectShared(clientId) {
  sharedClientId.value = String(clientId ?? "");
  sharedPage.value = 1;
  tab.value = "shared";
  void loadSharedMailboxes();
}
function refreshClientsAfterPolicy() { clientsLoaded.value = false; void refresh(true); }

function handleClientAction(command, row) {
  switch (command) {
    case "key": return copyClientKey(row);
    case "commercial": return openCommercialDialog(row);
    case "deliveries": return openWebhookDrawer(row.id);
    case "rule": return openEditClientRuleDialog(row);
    case "rotate": return updateClient(row, true);
    case "toggle": return updateClient(row, false);
    case "delete": return deleteClient(row);
    default: return undefined;
  }
}

function handleMemberAction(command, row) {
  if (command === "mail") return openInboxDrawer(row.alias_id, row.address);
  if (command === "credentials") return showCredentials(row.alias_id);
  if (command === "toggle") return setMember(row);
  return undefined;
}

async function loadMembers(signal, { silent = false } = {}) {
  const ticket = ++memberReadTicket;
  if (!silent) membersLoading.value = true;
  try {
    await attempt(async () => {
      const result = await request(
        buildPoolMembersPath({
          state: memberState.value,
          q: search.value,
          limit: memberPageSize.value,
          offset: (memberPage.value - 1) * memberPageSize.value,
          sort: memberSortBy.value,
          order: memberSortOrder.value,
        }),
        "GET",
        undefined,
        signal instanceof AbortSignal ? signal : undefined,
      );
      if (ticket === memberReadTicket && result) {
        members.value = result;
        membersLoaded.value = true;
        if (!memberState.value && !String(search.value || "").trim()) {
          enrolledTotal.value = Number(result.total) || 0;
        } else if (enrolledTotal.value === null) {
          const allRes = await request(buildPoolMembersPath({ limit: 1, offset: 0 }), "GET", undefined, signal instanceof AbortSignal ? signal : undefined).catch(() => null);
          if (ticket === memberReadTicket && allRes && allRes.total != null) enrolledTotal.value = Number(allRes.total) || 0;
        }
      }
    });
  } finally {
    if (ticket === memberReadTicket) {
      membersLoading.value = false;
      if (!(signal instanceof AbortSignal && signal.aborted)) membersLoaded.value = true;
    }
  }
}

async function loadLeases(signal, { silent = false } = {}) {
  const ticket = ++leaseReadTicket;
  if (!silent) leasesLoading.value = true;
  try {
    await attempt(async () => {
      const result = await request(
        buildPoolLeasesPath({
          state: leaseState.value,
          client_id: clientFilter.value,
          include_released: includeReleasedLeases.value,
          limit: leasePageSize.value,
          offset: (leasePage.value - 1) * leasePageSize.value,
          sort: leaseSortBy.value,
          order: leaseSortOrder.value,
        }),
        "GET",
        undefined,
        signal instanceof AbortSignal ? signal : undefined,
      );
      if (ticket === leaseReadTicket && result) {
        leases.value = result;
        leasesLoaded.value = true;
      }
    });
  } finally {
    if (ticket === leaseReadTicket) {
      leasesLoading.value = false;
      if (!(signal instanceof AbortSignal && signal.aborted)) leasesLoaded.value = true;
    }
  }
}

async function loadPoolAccounts(signal, { silent = false } = {}) {
  const ticket = ++accountReadTicket;
  if (!silent) accountsLoading.value = true;
  try {
    await attempt(async () => {
      const result = await request(
        buildPoolAccountsPath({ sort: accountSortBy.value, order: accountSortOrder.value }),
        "GET",
        undefined,
        signal instanceof AbortSignal ? signal : undefined,
      );
      if (ticket === accountReadTicket && result) {
        // The target and enrollment controls edit these two fields in place.
        accounts.value = result.map((row) => shallowReactive({ ...row }));
        accountsLoaded.value = true;
      }
    });
  } finally {
    if (ticket === accountReadTicket) {
      accountsLoading.value = false;
      if (!(signal instanceof AbortSignal && signal.aborted)) accountsLoaded.value = true;
    }
  }
}

function loadClients(force = false, { silent = false } = {}) {
  if (clientsInFlight && !force) return clientsInFlight;
  clientsController?.abort();
  const controller = new AbortController();
  clientsController = controller;
  if (!silent) clientsLoading.value = true;
  const promise = request(
    buildPoolClientsPath({ sort: clientSortBy.value, order: clientSortOrder.value }),
    "GET", undefined, controller.signal,
  ).then((result) => {
    if (poolViewActive && clientsController === controller && result) {
      clients.value = result;
      clientsLoaded.value = true;
    }
  }).catch((err) => {
    if (clientsController === controller && !controller.signal.aborted) throw err;
  }).finally(() => {
    if (clientsInFlight === promise) {
      clientsInFlight = undefined;
      clientsController = null;
      clientsLoading.value = false;
    }
  });
  clientsInFlight = promise;
  return promise;
}

async function reloadSortedClients() {
  await attempt(() => loadClients(true));
}

async function refresh(forceClients = false, { silent = false } = {}) {
  const ticket = ++poolRefreshTicket;
  poolRefreshController?.abort();
  const controller = new AbortController();
  poolRefreshController = controller;
  const activeTab = tab.value;
  if (activeTab !== "shared") abortSharedRead();
  if (!silent) loading.value = true;
  error.value = null;
  if (forceClients) {
    if (commercialBarRef.value?.refreshSla) {
      void commercialBarRef.value.refreshSla();
    } else {
      Promise.resolve().then(() => void commercialBarRef.value?.refreshSla?.());
    }
  }
  try {
    const clientsPromise =
      forceClients || !clientsLoaded.value
        ? loadClients(forceClients, { silent })
        : Promise.resolve();
    const enrolledTotalPromise =
      activeTab !== "members" && enrolledTotal.value === null
        ? request(buildPoolMembersPath({ limit: 1, offset: 0 }), "GET", undefined, controller.signal)
            .then((allRes) => {
              if (ticket === poolRefreshTicket && allRes && allRes.total != null) {
                enrolledTotal.value = Number(allRes.total) || 0;
              }
            })
            .catch(() => {})
        : Promise.resolve();
    await Promise.all([
      clientsPromise,
      enrolledTotalPromise,
      activeTab === "members"
        ? loadMembers(controller.signal, { silent })
        : activeTab === "leases"
          ? loadLeases(controller.signal, { silent })
          : activeTab === "shared"
            ? clientsPromise.then(() => loadSharedContext(controller.signal))
            : activeTab === "accounts"
              ? loadPoolAccounts(controller.signal, { silent })
              : activeTab === "clients" && canReadUsageSummary.value
                ? loadUsageSummary(usageDays.value, controller.signal)
                : Promise.resolve(),
    ]);
  } catch (e) {
    if (ticket === poolRefreshTicket && e.name !== "AbortError") error.value = e;
  } finally {
    if (ticket === poolRefreshTicket) loading.value = false;
  }
}

function refreshTab() {
  const hasCached =
    (tab.value === "members" && membersLoaded.value) ||
    (tab.value === "leases" && leasesLoaded.value) ||
    (tab.value === "accounts" && accountsLoaded.value) ||
    (tab.value === "clients" && clientsLoaded.value);
  return refresh(false, { silent: hasCached });
}

function updateClientFilterKeyword(value) {
  const nextValue = String(value ?? "");
  clientSearchKeyword.value = nextValue;
  const routeClientId = parseRouteClientId(route.query);
  if (routeClientId && nextValue.trim() !== routeClientId) {
    const nextQuery = { ...route.query };
    delete nextQuery.client_id;
    void router.replace({ query: nextQuery });
  }
}

watch(
  () => route.query?.client_id,
  (nextRaw, prevRaw) => {
    const incomingClientId = parseRouteClientId({ client_id: nextRaw });
    if (!incomingClientId) {
      const prevClientId = parseRouteClientId({ client_id: prevRaw });
      if (prevClientId && clientSearchKeyword.value.trim() === prevClientId) {
        clientSearchKeyword.value = "";
      }
      return;
    }
    clientSearchKeyword.value = incomingClientId;
    if (tab.value !== "clients") {
      tab.value = "clients";
      void refresh(false);
    } else if (!clientsLoaded.value && !clientsLoading.value) {
      void refresh(false);
    }
  },
);

async function setMember(row) {
  await mutate(() =>
    request("/pool/members/" + row.alias_id, "PATCH", {
      state: row.state === "paused" ? "available" : "paused",
    }),
  );
}

async function actLease(row, action) {
  const isOrphan = action === "release" && row?.state === "used" && (!row?.alias_id || Number(row.alias_id) === 0);
  const isSharedRelease = action === "release" && row?.lease_mode === "shared";
  const msg = isOrphan
    ? t("poolSec.messages.orphanRetireMsg")
    : isSharedRelease
      ? t("poolSec.messages.sharedReleaseMsg")
      : action === "release"
        ? t("poolSec.messages.leaseReleaseMsg")
        : t("poolSec.messages.leaseCommitMsg");
  const title = isOrphan
    ? t("poolSec.messages.orphanRetireTitle")
    : isSharedRelease
      ? t("poolSec.messages.sharedReleaseTitle")
      : action === "release"
        ? t("poolSec.messages.leaseReleaseTitle")
        : t("poolSec.messages.leaseCommitTitle");
  await mutate(async () => {
    await ElMessageBox.confirm(msg, title);
    if (!poolViewActive) return false;
    await request("/pool/leases/" + row.id + "/" + action, "POST");
  });
}

async function saveAccount(row) {
  await mutate(async () => {
    const res = await request("/pool/accounts/" + row.account_id, "PUT", { auto_enroll: row.auto_enroll, target: row.target });
    if (!poolViewActive) return false;
    const enrolledCount = Number(res?.enrolled_count) || 0;
    ElMessage.success(
      row.auto_enroll && enrolledCount > 0
        ? t("poolSec.messages.autoEnrollOnEnrolled", { count: enrolledCount })
        : t("poolSec.messages.accountSaved"),
    );
  });
}

async function toggleAutoEnroll(row, enabled) {
  const previous = !enabled;
  await mutate(async () => {
    const res = await request("/pool/accounts/" + row.account_id, "PUT", { auto_enroll: Boolean(enabled), target: row.target });
    if (!poolViewActive) return false;
    const enrolledCount = Number(res?.enrolled_count) || 0;
    if (enabled) {
      ElMessage.success(
        enrolledCount > 0
          ? t("poolSec.messages.autoEnrollOnEnrolled", { count: enrolledCount })
          : t("poolSec.messages.autoEnrollOn"),
      );
    } else {
      ElMessage.success(t("poolSec.messages.autoEnrollOff"));
    }
  });
  if (poolViewActive && error.value) row.auto_enroll = previous;
}

async function toggleAutoCreate(row, enabled) {
  const willEnableAutoEnroll = Boolean(enabled) && !row.auto_enroll;
  const previousAutoEnroll = Boolean(row.auto_enroll);
  const previousAutoCreate = Boolean(row.auto_create);
  let firstStepSucceeded = false;
  await mutate(async () => {
    const nextAutoEnroll = willEnableAutoEnroll ? true : row.auto_enroll;
    try {
      await request("/pool/accounts/" + row.account_id, "PUT", {
        auto_enroll: nextAutoEnroll,
        target: row.target,
      });
      firstStepSucceeded = true;
      if (!poolViewActive) return false;
      row.auto_enroll = nextAutoEnroll;
      await request("/accounts/" + row.account_id + "/aliases/auto-create", "PUT", { enabled });
      if (!poolViewActive) return false;
      row.auto_create = enabled;
      if (willEnableAutoEnroll) {
        ElMessage.success(t("poolSec.messages.autoCreateWithEnrollOn"));
      }
    } catch (err) {
      if (poolViewActive) {
        row.auto_enroll = firstStepSucceeded ? nextAutoEnroll : previousAutoEnroll;
        row.auto_create = previousAutoCreate;
        if (firstStepSucceeded) {
          ElMessage.warning(
            tt(
              willEnableAutoEnroll
                ? "部分成功：已开启自动入池，但开启自动创建失败，正在重新同步当前行状态。"
                : "部分成功：入池策略已提交，但更新自动创建失败，正在重新同步当前行状态。",
              willEnableAutoEnroll
                ? "Partial success: auto-enroll was enabled, but enabling auto-create failed. Syncing latest row state."
                : "Partial success: pool account policy updated, but toggling auto-create failed. Syncing latest row state.",
            ),
          );
        }
        void loadPoolAccounts(undefined, { silent: true });
      }
      throw err;
    }
  });
}

async function enrollAccountMissing(row) {
  await mutate(async () => {
    const res = await request("/pool/accounts/" + row.account_id + "/enroll-missing", "POST");
    if (!poolViewActive) return false;
    const enrolledCount = Number(res?.enrolled_count) || 0;
    ElMessage.success(
      enrolledCount > 0
        ? t("poolSec.messages.enrollMissingDone", { count: enrolledCount })
        : t("poolSec.messages.enrollMissingNone"),
    );
  });
}

async function enableAllAutoEnroll() {
  await mutate(async () => {
    const res = await request("/pool/accounts/auto-enroll-all", "POST");
    if (!poolViewActive) return false;
    const accountsUpdated = Number(res?.accounts_updated) || 0;
    const enrolledCount = Number(res?.enrolled_count) || 0;
    if (accountsUpdated > 0 && enrolledCount > 0) {
      ElMessage.success(t("poolSec.messages.enableAllAutoEnrollDone", { accounts: accountsUpdated, count: enrolledCount }));
    } else if (accountsUpdated > 0) {
      ElMessage.success(t("poolSec.messages.enableAllAutoEnrollAccountsOnly", { accounts: accountsUpdated }));
    } else if (enrolledCount > 0) {
      ElMessage.success(t("poolSec.messages.enrollMissingDone", { count: enrolledCount }));
    } else {
      ElMessage.info(t("poolSec.messages.enableAllAutoEnrollNone"));
    }
  });
}

onBeforeUnmount(() => {
  poolViewActive = false;
  clientsController?.abort();
  usageSummaryController?.abort();
  ElMessageBox.close();
  ++poolRefreshTicket;
  ++memberReadTicket;
  ++leaseReadTicket;
  ++accountReadTicket;
  ++usageReadTicket;
  poolRefreshController?.abort();
  disposeSharedMailboxes();
  resetEnroll();
});

onMounted(() => refresh(true));

onActivated(() => {
  if (skipFirstActivated) {
    skipFirstActivated = false;
    return;
  }
  void refresh(true, { silent: true });
});
</script>

<style scoped>
.pool-page {
  --pool-fixed-glass-bg: var(--lg-table-sticky-occlude-bg, rgba(246, 250, 255, 0.84));
  --pool-fixed-glass-hover-bg: var(--lg-table-sticky-occlude-hover-bg, rgba(232, 243, 255, 0.90));
}
.pool-page,
.pool-page :deep(.el-tabs),
.pool-page :deep(.el-tab-pane) { width: 100%; max-width: 100%; min-width: 0; }
.pool-page :deep(.el-tabs > .el-tabs__content),
.pool-page :deep(.el-tabs__content) { overflow: visible !important; min-width: 0; max-width: 100%; }
.pool-page :deep(.kpi-grid strong),
.pool-page :deep(.el-input-number input),
.pool-page :deep(.el-table .cell) { font-variant-numeric: tabular-nums lining-nums; }
.pool-page :deep(.pool-toolbar.list-sticky-toolbar),
.pool-page :deep(.pool-toolbar) { position: sticky; top: var(--admin-topbar-sticky-offset, 66px); z-index: 32; isolation: isolate; pointer-events: auto; scroll-margin-top: 136px; }
.pool-page :deep(.pool-toolbar::before),
.pool-page :deep(.pool-toolbar::after),
.pool-page :deep(.list-sticky-toolbar::before),
.pool-page :deep(.list-sticky-toolbar::after) { pointer-events: none !important; }
.pool-page :deep(.pool-toolbar > *),
.pool-page :deep(.pool-toolbar .el-select),
.pool-page :deep(.pool-toolbar .el-select__wrapper),
.pool-page :deep(.pool-toolbar .el-input),
.pool-page :deep(.pool-toolbar .el-input__wrapper),
.pool-page :deep(.pool-toolbar .el-button),
.pool-page :deep(.pool-toolbar .list-sort-bar) { position: relative; z-index: 4; pointer-events: auto !important; scroll-margin-top: 140px; }
.pool-page :deep(.pool-table-viewport) { position: relative; z-index: 1; display: flex; flex-direction: column; gap: 14px; padding-bottom: 16px; }
.pool-page :deep(.pool-table-viewport .list-pagination),
.pool-page :deep(.list-pagination) { position: static !important; bottom: auto !important; margin-top: 12px !important; transform: none !important; }
@media (max-width: 900px) {
  .pool-page { padding-bottom: 24px; }
  .pool-page :deep(.pool-toolbar.list-sticky-toolbar),
  .pool-page :deep(.pool-filter-bar.list-sticky-toolbar),
  .pool-page :deep(.pool-toolbar),
  .pool-page :deep(.list-sticky-toolbar) { position: relative !important; top: auto !important; z-index: 2; }
}
.pool-page :deep(.pool-table-viewport .el-loading-mask) { z-index: 12; }
.pool-page :deep(.el-table__empty-text) { line-height: 1.8; padding: 20px 0; width: 80%; }
.pool-page :deep(.pool-table-scroll.lg-crystal-panel) { border-radius: var(--lg-radius-md, 16px); }
.pool-page :deep(.pool-table-scroll.lg-crystal-panel .el-table) { --el-bg-color: transparent; --el-fill-color-blank: transparent; --el-table-bg-color: transparent; --el-table-tr-bg-color: transparent; --el-table-header-bg-color: transparent; background-color: transparent; }
.pool-page :deep(.pool-table-scroll.lg-crystal-panel .el-table__inner-wrapper),
.pool-page :deep(.pool-table-scroll.lg-crystal-panel .el-table__header-wrapper),
.pool-page :deep(.pool-table-scroll.lg-crystal-panel .el-table__body-wrapper),
.pool-page :deep(.pool-table-scroll.lg-crystal-panel .el-table tr:not(.is-highlighted-client)),
.pool-page :deep(.pool-table-scroll.lg-crystal-panel .el-table th.el-table__cell:not(.el-table-fixed-column--right):not(.el-table-fixed-column--left)),
.pool-page :deep(.pool-table-scroll.lg-crystal-panel .el-table tr:not(.is-highlighted-client) > td.el-table__cell:not(.el-table-fixed-column--right):not(.el-table-fixed-column--left)) { background-color: transparent; }
.pool-page :deep(.pool-table-scroll.lg-crystal-panel .el-table__body tr:hover > td.el-table__cell) { background-color: var(--lg-table-row-hover-bg, var(--row-hover)); }
.pool-page :deep(.pool-table-scroll.lg-crystal-panel .el-table:is(.is-scrolling-none, .is-scrolling-right) th.el-table-fixed-column--right),
.pool-page :deep(.pool-table-scroll.lg-crystal-panel .el-table:is(.is-scrolling-none, .is-scrolling-right) td.el-table-fixed-column--right),
.pool-page :deep(.pool-table-scroll.lg-crystal-panel .el-table:is(.is-scrolling-none, .is-scrolling-left) th.el-table-fixed-column--left),
.pool-page :deep(.pool-table-scroll.lg-crystal-panel .el-table:is(.is-scrolling-none, .is-scrolling-left) td.el-table-fixed-column--left),
.pool-page :deep(.pool-table-scroll.lg-crystal-panel .el-table th.pool-col-actions:not(.el-table-fixed-column--right)),
.pool-page :deep(.pool-table-scroll.lg-crystal-panel .el-table td.pool-col-actions:not(.el-table-fixed-column--right)) {
  background: transparent !important;
  background-color: transparent !important;
  background-image: none !important;
  -webkit-backdrop-filter: none !important;
  backdrop-filter: none !important;
  box-shadow: none !important;
}
.pool-page :deep(.pool-table-scroll.lg-crystal-panel .el-table:is(.is-scrolling-none, .is-scrolling-right) .el-table__body tr:hover > td.el-table-fixed-column--right),
.pool-page :deep(.pool-table-scroll.lg-crystal-panel .el-table:is(.is-scrolling-none, .is-scrolling-left) .el-table__body tr:hover > td.el-table-fixed-column--left),
.pool-page :deep(.pool-table-scroll.lg-crystal-panel .el-table .el-table__body tr:hover > td.pool-col-actions:not(.el-table-fixed-column--right)) {
  background: var(--lg-table-row-hover-bg, var(--row-hover)) !important;
  background-color: var(--lg-table-row-hover-bg, var(--row-hover)) !important;
}
.pool-page :deep(.pool-table-scroll.lg-crystal-panel .el-table:is(.is-scrolling-left, .is-scrolling-middle) th.el-table-fixed-column--right),
.pool-page :deep(.pool-table-scroll.lg-crystal-panel .el-table:is(.is-scrolling-left, .is-scrolling-middle) td.el-table-fixed-column--right) {
  background: var(--lg-table-fixed-glass-bg, var(--pool-fixed-glass-bg)) !important;
  -webkit-backdrop-filter: none !important;
  backdrop-filter: none !important;
  box-shadow: var(--lg-table-sticky-right-shadow, inset 1px 0 0 var(--border)) !important;
}
.pool-page :deep(.pool-table-scroll.lg-crystal-panel .el-table:is(.is-scrolling-right, .is-scrolling-middle) th.el-table-fixed-column--left),
.pool-page :deep(.pool-table-scroll.lg-crystal-panel .el-table:is(.is-scrolling-right, .is-scrolling-middle) td.el-table-fixed-column--left) {
  background: var(--lg-table-fixed-glass-bg, var(--pool-fixed-glass-bg)) !important;
  -webkit-backdrop-filter: none !important;
  backdrop-filter: none !important;
  box-shadow: var(--lg-table-sticky-left-shadow, inset -1px 0 0 var(--border)) !important;
}
.pool-page :deep(.pool-table-scroll.lg-crystal-panel .el-table:is(.is-scrolling-left, .is-scrolling-middle) .el-table__body tr:hover > td.el-table-fixed-column--right),
.pool-page :deep(.pool-table-scroll.lg-crystal-panel .el-table:is(.is-scrolling-right, .is-scrolling-middle) .el-table__body tr:hover > td.el-table-fixed-column--left) {
  background: var(--lg-table-fixed-cell-hover-bg, var(--lg-table-fixed-glass-bg, var(--pool-fixed-glass-hover-bg))) !important;
}
.pool-page :deep(th.pool-col-actions .cell),
.pool-page :deep(td.pool-col-actions .cell) {
  display: flex;
  align-items: center;
  justify-content: center;
  width: 100%;
  text-align: center;
}
.pool-page :deep(.pool-col-actions .list-row-actions) {
  display: inline-flex;
  align-items: center;
  justify-content: center;
  width: 100%;
  padding-right: 0;
}
.pool-page :deep(.pool-col-actions .el-button) { white-space: nowrap; }
.pool-page :deep(.pool-table-scroll .el-table__fixed),
.pool-page :deep(.pool-table-scroll .el-table__fixed-right),
.pool-page :deep(.pool-table-scroll .el-table__fixed-right-patch) {
  background: transparent !important;
  background-color: transparent !important;
}
.pool-page :deep(.pool-table-scroll.lg-crystal-panel .el-table:is(.is-scrolling-right, .is-scrolling-middle) .el-table-fixed-column--left.is-last-column) { border-right: 1px solid var(--border); }
</style>
