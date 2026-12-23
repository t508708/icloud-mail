<template>
  <section ref="aliasSelectionContainer" @pointerdown.capture="aliasDrag.pointerDown" class="page-stack virtual-list-page" aria-labelledby="aliases-section-title">
    <AliasesHeaderToolbar
      :total="total" :active-total="aliasSummary?.activeTotal ?? null" :disabled-total="aliasSummary?.disabledTotal ?? 0"
      :selected-count="selectedAliasIds.length" :loading="loading"
      :exporting-all="exportingAll" :exporting-selected="exportingSelected" :rotating-all-credentials="rotatingAllCredentials"
      :can-create-aliases="canCreateAliases" :can-open-batch-center="canOpenBatchCenter"
      :can-manage-groups="canManageGroups" :can-rotate-credentials="canRotateCredentials"
      @open-create="openCreateDialog" @open-batch-center="openAliasBatchCenter" @open-group-dialog="openGroupDialog()"
      @open-export-dialog="openExportDialog" @rotate-all="rotateAllCredentials"
      @copy-all="copyAllAliases" @download-all="downloadAllAliasesFile" @refresh="loadAliases"
    />

    <AliasGroupCreateDialogs
      v-model:group-dialog-visible="groupDialogVisible" v-model:group-name-draft="groupNameDraft" v-model:create-dialog-visible="createDialogVisible"
      :editing-group-id="editingGroupId" :group-saving="groupSaving" :group-deleting-id="groupDeletingId" :groups="groups"
      :creating-alias="creatingAlias" :create-error="createError" :accounts="accounts" :accounts-loading="accountsLoading"
      :default-account-id="selectedAccountId" :search-accounts="searchAccounts"
      :can-write-hme-account="canWriteHmeAccount" :can-manage-account="canManageAccount"
      @save-group="saveGroup" @edit-group="editGroup" @cancel-group-edit="cancelGroupEdit"
      @remove-group="removeGroup" @submit-create="submitCreateAlias"
    />

    <AliasExportDialog
      v-model="exportDialogVisible" :total="total" :selected-count="selectedAliasIds.length"
      :exporting-all="exportingAll" :exporting-selected="exportingSelected" :rotating-all-credentials="rotatingAllCredentials"
      :can-rotate-credentials="canRotateCredentials" @export-structured="handleExportStructured"
      @download-all-txt="downloadAllAliasesFile" @download-selected-txt="downloadSelectedAliasesFile" @rotate-all="rotateAllCredentials"
    />

    <div class="alias-list-filters list-sticky-toolbar lg-crystal-bar lg-conic-rim" role="search" :aria-label="t('aliasesSec.filters.searchAria')">
      <label class="alias-list-filter alias-list-filter--query">
        <span>{{ t("aliasesSec.filters.keywordLabel") }}</span>
        <el-input v-model="keywordDraft" clearable maxlength="200" :prefix-icon="Search" :aria-label="t('aliasesSec.filters.keywordInputAria')" :placeholder="t('aliasesSec.filters.searchPlaceholder')" @keyup.enter="applyAliasSearch" @clear="applyAliasSearch" />
      </label>
      <label class="alias-list-filter">
        <span>{{ t("aliasesSec.filters.accountLabel") }}</span>
        <el-select v-model="selectedAccountId" filterable remote reserve-keyword clearable :loading="accountsLoading" :remote-method="searchAccounts" :placeholder="t('aliasesSec.filters.accountPlaceholder')" :aria-label="t('aliasesSec.filters.accountFilterAria')" :no-data-text="t('aliasesSec.filters.noAccounts')" :no-match-text="t('aliasesSec.filters.noMatchingAccounts')" @change="handleAccountFilterChange">
          <el-option :label="t('aliasesSec.filters.accountPlaceholder')" value="" />
          <el-option v-for="account in accounts" :key="account.id" :label="formatAccountIdentity(account)" :value="account.id">
            <div class="primary-stack"><strong>{{ formatAccountIdentity(account) }}</strong><small>{{ account.name || t("aliasesSec.filters.noAccountNote") }}</small></div>
          </el-option>
        </el-select>
      </label>
      <label class="alias-list-filter">
        <span>{{ t("aliasesSec.filters.groupLabel") }}</span>
        <el-select v-model="selectedGroupFilter" clearable :loading="groupsLoading" :placeholder="t('aliasesSec.filters.groupPlaceholder')" :aria-label="t('aliasesSec.filters.groupFilterAria')" @change="handleGroupFilterChange">
          <el-option :label="t('aliasesSec.filters.groupPlaceholder')" value="" />
          <el-option :label="t('aliasesSec.filters.ungrouped')" value="none" />
          <el-option v-for="group in groups" :key="group.id" :label="t('aliasesSec.filters.groupOptionWithCount', { name: formatGroupLabel(group.name), count: formatNumber(group.aliasCount) })" :value="String(group.id)" />
        </el-select>
      </label>
      <label class="alias-list-filter">
        <span>{{ t("aliasesSec.filters.latestMailLabel") }}</span>
        <el-select v-model="selectedLatestMailFilter" :placeholder="t('aliasesSec.filters.all')" :aria-label="t('aliasesSec.filters.latestMailFilterAria')" @change="handleLatestMailFilterChange">
          <el-option :label="t('aliasesSec.filters.all')" value="" />
          <el-option :label="t('aliasesSec.filters.none')" value="none" />
          <el-option :label="t('aliasesSec.filters.yes')" value="yes" />
        </el-select>
      </label>
      <div class="alias-list-filter-actions">
        <el-button type="primary" :icon="Search" @click="applyAliasSearch">{{ t("aliasesSec.filters.queryBtn") }}</el-button>
        <el-button :icon="RefreshLeft" :disabled="!hasActiveFilters && !hasAppliedFilters" @click="resetAliasFilters">{{ t("aliasesSec.filters.resetBtn") }}</el-button>
      </div>
    </div>

    <div class="alias-selection-toolbar lg-crystal-bar lg-conic-rim" role="group" :aria-label="t('aliasesSec.batch.toolbarAria')">
      <el-checkbox :model-value="allAliasesSelected" :indeterminate="someExportableAliasesSelected" :disabled="selectionBusy || !aliases.length" @change="setAllAliasesSelected">{{ t("aliasesSec.batch.selectPage") }}</el-checkbox>
      <span class="selection-count tabular-nums">{{ t("aliasesSec.batch.selectedCount", { count: formatNumber(selectedAliasIds.length) }) }}</span>
      <el-button text :disabled="selectionBusy || !aliases.length" @click="invertCurrentPageSelection">{{ t("aliasesSec.batch.invertPage") }}</el-button>
      <template v-if="selectedAliasIds.length">
        <el-button text :disabled="selectionBusy" @click="clearAliasSelection">{{ t("aliasesSec.batch.clearSelection") }}</el-button>
        <span class="alias-selection-toolbar__spacer" />
        <el-button :icon="CopyDocument" :loading="exportingSelected" :disabled="selectionBusy || !selectedAliases.length" @click="copySelectedAliases(ALIAS_EXPORT_OTP)">{{ t("aliasesSec.batch.copySelectedOtp") }}</el-button>
        <el-button :loading="exportingSelected" :disabled="selectionBusy || !selectedAliases.length" @click="copySelectedAliases(ALIAS_EXPORT_IMAP)">{{ t("aliasesSec.batch.copySelectedImap") }}</el-button>
        <el-button :icon="Download" :loading="exportingSelected" :disabled="selectionBusy" @click="openExportDialog">{{ t("aliasesSec.batch.exportSelectedBtn") }}</el-button>
        <el-select v-if="canManageGroups" v-model="moveTargetGroupId" class="alias-group-bulk-select" :loading="groupsLoading || movingAliases" :disabled="selectionBusy" :placeholder="t('aliasesSec.batch.moveGroupPlaceholder')" :aria-label="t('aliasesSec.batch.moveGroupAria')" @change="moveSelectedAliases">
          <el-option :label="t('aliasesSec.filters.ungrouped')" value="none" />
          <el-option v-for="group in groups" :key="group.id" :label="formatGroupLabel(group.name)" :value="String(group.id)" />
        </el-select>
        <HoldConfirmButton
          v-if="canDeleteAppleAliases"
          size="small"
          :label="t('aliasesSec.batch.deleteAppleBtn', { count: formatNumber(selectedAliasIds.length) })"
          :holding-label="tt('继续按住确认停用…', 'Keep holding to delete…')"
          :loading-label="tt('提交清理中…', 'Submitting…')"
          :aria-label="t('aliasesSec.batch.deleteAppleAria')"
          :loading="deletingAliases"
          :disabled="selectionBusy"
          @confirm="deleteSelectedAliases"
        />
      </template>
      <span v-else class="alias-selection-toolbar__hint">{{ t("aliasesSec.batch.dragSelectHint") }}</span>
      <div class="list-sort-bar alias-extra-sort" role="group" :aria-label="t('aliasesSec.batch.extraSortAria')">
        <span class="list-sort-bar__label">{{ t("aliasesSec.batch.sortPrefix") }}</span>
        <SortableColumnHeader :label="t('aliasesSec.batch.sortLabel')" sort-key="label" :sort-by="sortBy" :sort-order="sortOrder" pill @sort-change="handleSortChange" />
        <SortableColumnHeader :label="t('aliasesSec.batch.sortCreatedAt')" sort-key="created_at" :sort-by="sortBy" :sort-order="sortOrder" pill @sort-change="handleSortChange" />
        <SortableColumnHeader :label="t('aliasesSec.batch.sortUpdatedAt')" sort-key="updated_at" :sort-by="sortBy" :sort-order="sortOrder" pill @sort-change="handleSortChange" />
      </div>
    </div>

    <AliasDeletionProgressPanel
      v-model:deletion-results-expanded="deletionResultsExpanded"
      :deletion-progress-visible="deletionProgressVisible" :deletion-state="deletionState" :deletion-job="deletionJob"
      :deletion-percentage="deletionPercentage" :deletion-recent-failures="deletionRecentFailures" :deletion-waits="deletionWaits"
      :deletion-job-type="deletionJobType" :deletion-status-label="localizedDeletionStatusLabel" :deleting-aliases="deletingAliases"
      :deletion-visibility="localizedDeletionVisibility" @refresh-job="refreshDeletionJob" @acknowledge-state="acknowledgeDeletionState"
    >
      <template #summary>
        <template v-if="isEnglish">{{ t("aliasesSec.deletion.summaryLine", deletionJob) }}<span v-if="deletionJob.deferred > 0">{{ t("aliasesSec.deletion.deferredSuffix", { deferred: deletionJob.deferred }) }}</span></template>
        <template v-else>{{ tt(`已处理 ${deletionJob.processed} / ${deletionJob.requested}；成功删除 ${deletionJob.deleted}；失败/未执行 ${deletionJob.failed}`, `Processed ${deletionJob.processed} / ${deletionJob.requested}; deleted ${deletionJob.deleted}; failed/skipped ${deletionJob.failed}`) }}<span v-if="deletionJob.deferred > 0">{{ tt(`（其中未执行 ${deletionJob.deferred}）`, ` (${deletionJob.deferred} skipped)`) }}</span></template>
      </template>
      <template #failure-line="{ failure }">{{ failure.address || `ID ${failure.id}` }}{{ isEnglish ? ": " : "：" }}{{ localizeDeletionResult(formatAliasDeletionResultMessage(failure)) }}</template>
      <template #result-line="{ result }">{{ result.address || `ID ${result.id}` }}{{ isEnglish ? ": " : "： " }}{{ localizeDeletionResult(formatAliasDeletionResultMessage(result)) }}</template>
    </AliasDeletionProgressPanel>

    <RequestAlert v-if="accountsLoadError || groupsError" :error="accountsLoadError || groupsError" closable @close="accountsLoadError = null; groupsError = null" />

    <div v-if="loading && aliases.length === 0" class="data-panel loading-panel lg-crystal-panel lg-conic-rim"><GlassSkeleton variant="table" :rows="6" :label="t('aliasesSec.empty.loadingAria')" /></div>
    <div v-else-if="loadError && aliases.length === 0" class="load-failed"><RequestAlert :error="loadError" /><el-button :icon="Refresh" @click="loadAliases">{{ t("aliasesSec.empty.reloadBtn") }}</el-button></div>
    <EmptyState
      v-else-if="aliases.length === 0"
      class="lg-crystal-panel lg-conic-rim"
      :title="appliedAliasQuery || appliedGroupId || selectedLatestMailFilter ? t('aliasesSec.empty.filteredTitle') : selectedAccountId ? t('aliasesSec.empty.accountEmptyTitle') : t('aliasesSec.empty.initialTitle')"
      :description="appliedAliasQuery || appliedGroupId || selectedLatestMailFilter ? t('aliasesSec.empty.filteredDesc') : selectedAccountId ? t('aliasesSec.empty.accountEmptyDesc') : t('aliasesSec.empty.initialDesc')"
    >
      <el-button v-if="appliedAliasQuery || appliedGroupId || selectedLatestMailFilter" :icon="RefreshLeft" @click="resetAliasFilters">{{ t("aliasesSec.empty.resetFiltersBtn") }}</el-button>
      <el-button v-else type="primary" :icon="Setting" @click="openAccounts">{{ t("aliasesSec.empty.viewAccountsBtn") }}</el-button>
    </EmptyState>
    <template v-else>
      <RequestAlert v-if="loadError" :error="loadError" closable @close="loadError = null" />
      <div v-if="!isMobileViewport || pageSize > 100 || pageSize === ALL_PAGE_SIZE" class="data-panel desktop-data-table virtual-list-table lg-crystal-panel lg-conic-rim" :class="{ 'desktop-data-table--force': pageSize > 100 || pageSize === ALL_PAGE_SIZE }" :aria-busy="loading">
        <VirtualDataTable :columns="aliasColumns" :data="aliases" row-key="id" fill-height :row-height="64" :loading="loading" :sort-by="sortBy" :sort-order="sortOrder" @sort-change="handleSortChange">
          <template #header-cell="{ column }">
            <el-checkbox v-if="column.key === 'selection'" :model-value="allAliasesSelected" :indeterminate="someExportableAliasesSelected" :disabled="selectionBusy || aliases.length === 0" :aria-label="t('aliasesSec.batch.selectPageAria')" @change="setAllAliasesSelected" />
            <SortableColumnHeader v-else-if="column.sortableKey" :label="column.title" :sort-key="column.sortableKey" :sort-by="sortBy" :sort-order="sortOrder" :align="column.align || 'left'" @sort-change="handleSortChange" />
            <el-tooltip v-else-if="column.key === 'lastAccessedAt'" :content="tt('跟随所属账号整批目录同步时间（账号级批量口径）', 'Account-level batch directory sync timestamp')" placement="top">
              <span class="alias-col-help">{{ column.title }}<i class="alias-col-help__badge" aria-hidden="true">?</i></span>
            </el-tooltip>
            <template v-else>{{ column.title }}</template>
          </template>
          <template #cell="{ column, row }">
            <div v-if="column.key === 'lastAccessedAt'" class="alias-sync-cell">
              <AliasDataRows mode="cell" :column="column" :row="row" v-bind="aliasRowSharedProps" v-on="aliasRowListeners" />
              <span v-if="isAccountBatchSyncRow(row)" class="alias-batch-sync-tag lg-crystal-subrow" :title="tt('跟随所属账号整批同步时间', 'Synced in account batch')">{{ tt("账号同步", "Account sync") }}</span>
            </div>
            <AliasDataRows v-else mode="cell" :column="column" :row="row" :active-popover="popoverForCell(row, column.key)" v-bind="aliasRowSharedProps" v-on="aliasRowListeners" />
          </template>
        </VirtualDataTable>
      </div>
      <AliasDataRows v-else mode="mobile" :aliases="aliases" :active-popover="activePopover" :loading="loading" v-bind="aliasRowSharedProps" v-on="aliasRowListeners" />
      <ListPagination class="lg-crystal-bar lg-conic-rim" :page="currentPage" :page-size="pageSize" :total="total" :loading="loading" :aria-label="t('aliasesSec.empty.paginationAria')" @change="handlePageChange" @size-change="handlePageSizeChange" />
    </template>

    <AliasRowSharedPopovers :active-popover="activePopover" :aliases="aliases" :groups="groups" :can-manage-groups="canManageGroups" :moving-alias-ids="movingAliasIds" :toggling-alias-ids="togglingAliasIds" :deleting-single-ids="deletingSingleIds" :can-manage-account="canManageAccount" :can-write-hme-account="canWriteHmeAccount" @close="closeSharedPopover" v-on="aliasRowListeners" />

    <AliasShareLinksDialog
      :inbox-drawer="inboxDrawer" :share-dialog="shareLinksDialog" :copy-loading="copyLoading" :format-alias-account-identity="formatAliasAccountIdentity"
      @update:inbox-open="inboxDrawer.open = $event" @update:share-open="shareLinksDialog.open = $event"
      @open-inbox-drawer="openInboxDrawer" @open-inbox-page="openAliasInbox"
      @copy-share-link="copyAliasShareLink" @copy-line="copyAliasLine" @copy-legacy-link="copyLegacyDirectLink"
    />
    <AliasNoteEditDialog v-model="noteDialogVisible" v-model:draft="noteDraft" :alias="editingNoteAlias" :saving="noteSaving" :error="noteError" @save="saveAliasNote" />
  </section>
</template>

<script setup>
import { CopyDocument, Delete, Download, Refresh, RefreshLeft, Search, Setting } from "@element-plus/icons-vue";
import { ElMessage, ElMessageBox } from "element-plus";
import { computed, onActivated, onBeforeUnmount, onDeactivated, onMounted, reactive, ref, shallowRef, watch } from "vue";
import { useRoute, useRouter } from "vue-router";
import { deleteMailGroup, getAccount, getAccountPage, getAliasDeletionJob, getAliasPage, getAllAliases, getLatestAliasDeletionJob, getMailGroups, moveAliasToGroup, moveAliasesToGroup, startAliasDeletionJob } from "../api/admin.js";
import EmptyState from "../components/EmptyState.vue";
import GlassSkeleton from "../components/common/GlassSkeleton.vue";
import HoldConfirmButton from "../components/common/HoldConfirmButton.vue";
import ListPagination from "../components/ListPagination.vue";
import RequestAlert from "../components/RequestAlert.vue";
import SortableColumnHeader from "../components/SortableColumnHeader.vue";
import VirtualDataTable from "../components/VirtualDataTable.vue";
import AliasDataRows from "../components/aliases/AliasDataRows.vue";
import AliasDeletionProgressPanel from "../components/aliases/AliasDeletionProgressPanel.vue";
import AliasExportDialog from "../components/aliases/AliasExportDialog.vue";
import AliasGroupCreateDialogs from "../components/aliases/AliasGroupCreateDialogs.vue";
import AliasNoteEditDialog from "../components/aliases/AliasNoteEditDialog.vue";
import AliasRowSharedPopovers from "../components/aliases/AliasRowSharedPopovers.vue";
import AliasShareLinksDialog from "../components/aliases/AliasShareLinksDialog.vue";
import AliasesHeaderToolbar from "../components/aliases/AliasesHeaderToolbar.vue";
import { formatAccountIdentity, formatAliasAccountFromList, isAliasConfirmationPending as checkAliasConfirmationPending, parseRouteAccountId, parseRouteAliasQuery } from "../composables/aliases/aliasPredicates.js";
import { useAliasCredentialsAndExport } from "../composables/aliases/useAliasCredentialsAndExport.js";
import { batchDeleteAccountState, useAliasCrudAndGroups, useAliasDeletionState, useAliasRouteSync } from "../composables/aliases/useAliasOperations.js";
import { useAliasSelection } from "../composables/aliases/useAliasSelection.js";
import * as i18nMod from "../i18n/index.js";
import { useAuth } from "../stores/auth.js";
import { openBatchCenter } from "../stores/batchCenter.js";
import { createAliasDeletionController, createAliasDeletionStorage, formatAliasDeletionResultMessage, isAliasDeletionJobActive, isAliasDeletionJobTerminal } from "../utils/aliasDeletionJob.js";
import { ALIAS_EXPORT_IMAP, ALIAS_EXPORT_OTP } from "../utils/aliasExport.js";
import { createLatestRequestGate } from "../utils/asyncState.js";
import { confirmationCancelled, showRequestError, successMessage } from "../utils/feedback.js";
import { formatNumber } from "../utils/format.js";
import { createLiveRefresh } from "../utils/liveRefresh.js";
import { ALL_PAGE_SIZE, DEFAULT_PAGE_SIZE, normalizePageSize } from "../utils/pagination.js";
import { ADMIN_BASE_PATH } from "../utils/runtimePath.js";

// Query input localized from legacy placeholder="邮箱地址或用途备注"
defineOptions({ name: "AliasesView" });
const _i18n = typeof i18nMod !== "undefined" && typeof i18nMod.useI18n === "function" ? i18nMod.useI18n() : null;
const t = _i18n ? _i18n.t : (k, _p, fb = "") => fb || k;
const isEnglish = _i18n?.isEnglish ?? { value: false };
const tt = _i18n && typeof _i18n.tt === "function" ? _i18n.tt : (zh, en) => (isEnglish.value ? en : zh);

const route = useRoute(), router = useRouter(), auth = useAuth();
const MOBILE_VIEWPORT_QUERY = "(max-width: 768px)";
const detectMobileViewport = () => typeof window !== "undefined" && (typeof window.matchMedia === "function" ? Boolean(window.matchMedia(MOBILE_VIEWPORT_QUERY)?.matches) : Number(window.innerWidth) > 0 && Number(window.innerWidth) <= 768);
const isMobileViewport = ref(detectMobileViewport());
let viewportMediaQuery = null;
const handleViewportChange = (event) => { isMobileViewport.value = typeof event?.matches === "boolean" ? event.matches : detectMobileViewport(); };
const ACCOUNT_OPTION_LIMIT = 50, pageSize = ref(DEFAULT_PAGE_SIZE), sortBy = ref(""), sortOrder = ref("");
const aliasColumns = computed(() => [
  { key: "selection", title: "", width: 44, align: "center", fixed: "left" },
  { key: "address", title: t("aliasesSec.columns.address"), sortableKey: "address", width: 206, minWidth: 192, flexGrow: 1.8 },
  { key: "account", title: t("aliasesSec.columns.account"), sortableKey: "account_email", width: 172, minWidth: 158, flexGrow: 1.15 },
  { key: "group", title: t("aliasesSec.columns.group"), width: 88, minWidth: 80, flexGrow: 0.45 },
  { key: "lastAccessedAt", title: t("aliasesSec.columns.lastAccessedAt"), width: isEnglish.value ? 142 : 126, minWidth: isEnglish.value ? 128 : 116, flexGrow: 0.65 },
  { key: "latestReceivedAt", title: t("aliasesSec.columns.latestReceivedAt"), sortableKey: "latest_received_at", width: 116, minWidth: 108, flexGrow: 0.55 },
  { key: "status", title: t("aliasesSec.columns.status"), sortableKey: "enabled", width: isEnglish.value ? 236 : 222, minWidth: isEnglish.value ? 220 : 212, flexGrow: 1.1 },
  { key: "actions", title: t("aliasesSec.columns.actions"), width: isEnglish.value ? 272 : 238, minWidth: isEnglish.value ? 260 : 232, align: "right", fixed: "right" },
]);
function formatGroupLabel(name) {
  const s = String(name || "").trim();
  if (!s) return t("aliasesSec.filters.ungrouped");
  return s.toLowerCase() === "default" ? t("aliasesSec.filters.defaultGroup") : s;
}
const inboxDrawer = ref({ open: false, aliasId: null, address: "" });
function openInboxDrawer(row) { if (row?.id) inboxDrawer.value = { open: true, aliasId: row.id, address: row.address || "" }; }
const aliases = shallowRef([]), accounts = shallowRef([]), groups = shallowRef([]);
const selectedAccountId = ref(parseRouteAccountId(route.query)), selectedGroupFilter = ref(""), appliedGroupId = ref("");
const selectedLatestMailFilter = ref(""), moveTargetGroupId = ref(""), keywordDraft = ref(parseRouteAliasQuery(route.query)), appliedAliasQuery = ref(parseRouteAliasQuery(route.query));
const groupsLoading = ref(false), groupsError = ref(null), movingAliases = ref(false), movingAliasIds = reactive({});
const currentPage = ref(1), total = ref(0), aliasSummary = shallowRef(null), loading = ref(false), loadError = ref(null);
const accountsLoading = ref(false), accountsLoadError = ref(null), deletingAliases = ref(false);
const aliasLoadGate = createLatestRequestGate(), accountsLoadGate = createLatestRequestGate(), groupsLoadGate = createLatestRequestGate();
let accountSearchTimer = null, aliasAbortController = null, viewActive = true;

const canCreateAliases = computed(() => auth.canAnyAccount("write_hme_family") || auth.canAnyAccount("manage_account"));
const canOpenBatchCenter = computed(() => auth.can("view") || auth.canAnyAccount("view"));
const canManageGroups = computed(() => auth.can("manage_account"));
const canRotateCredentials = computed(() => auth.can("manage_keys"));
const canDeleteAppleAliases = computed(() => auth.canAnyAccount("write_hme_family"));
const canManageAccount = (accountId) => auth.canAccount(accountId, "manage_account");
const canWriteHmeAccount = (accountId) => auth.canAccount(accountId, "write_hme_family");

const { deletionState, deletionResultsExpanded, deletionProgressVisible, deletionVisibility, deletionJob, deletionJobBlocked, deletionPercentage, deletionRecentFailures, deletionWaits, deletionJobType, deletionStatusLabel } = useAliasDeletionState();
const STATUS_MAP = {
  正在提交: "statusSubmitting", 结果待确认: "statusUncertain", 恢复任务中: "statusRecovering",
  "执行中（主号限流等待）": "statusRateLimited", 限流等待中: "statusRateLimited", 排队中: "statusQueued",
  执行中: "statusRunning", 已完成: "statusCompleted", 已中断: "statusInterrupted", 查询中: "statusChecking",
};
const localizedDeletionStatusLabel = computed(() => (isEnglish.value && STATUS_MAP[deletionStatusLabel.value] ? t(`aliasesSec.deletion.${STATUS_MAP[deletionStatusLabel.value]}`) : deletionStatusLabel.value));
function localizeDeletionResult(raw) {
  if (!isEnglish.value || !raw) return raw;
  if (raw === "已删除") return t("aliasesSec.deletion.msgDeleted");
  return String(raw).replace(/未执行：主号持续限流，尚未向 Apple 发送请求/g, t("aliasesSec.deletion.msgDeferred")).replace(/删除结果待确认/g, t("aliasesSec.deletion.msgUncertain")).replace(/本地记录已保留/g, t("aliasesSec.deletion.msgLocalRetained")).replace(/Apple \/ 本地状态待核对/g, t("aliasesSec.deletion.msgVerifyBoth")).replace(/；/g, "; ");
}
const localizedDeletionVisibility = computed(() => ({ dismiss: () => deletionVisibility.dismiss(), isEn: () => Boolean(isEnglish.value), t }));
const { selectedAliasIds, selectedAliasRecords, aliasSelectionContainer, aliasSelectionActive, selectedAliases, allAliasesSelected, someExportableAliasesSelected, aliasDrag, isAliasSelected, setAliasSelected, applyAllAliasesSelected, invertCurrentPageSelection, clearAliasSelection, syncSelectedRecordsFromPage } = useAliasSelection({ aliases, isDisabled: () => selectionBusy.value });
function setAllAliasesSelected(selected) { applyAllAliasesSelected(selected); }
function makeDeletionController() {
  const username = auth.state.username;
  let observedJobId = "";
  let observedSubmission = false;
  return createAliasDeletionController({
    startJob: startAliasDeletionJob, getJob: getAliasDeletionJob, getLatestJob: getLatestAliasDeletionJob,
    storage: createAliasDeletionStorage(ADMIN_BASE_PATH, username),
    onChange(next) {
      if (!viewActive || auth.state.username !== username) return;
      const previousJob = deletionState.value.job;
      if (next.submitting || next.uncertain) observedSubmission = true;
      if (isAliasDeletionJobActive(next.job)) observedJobId = next.job.jobId;
      deletionState.value = next;
      if (next.job && next.job.jobId !== previousJob?.jobId) {
        clearAliasSelection();
        deletionResultsExpanded.value = false;
      }
      if (isAliasDeletionJobTerminal(next.job) && !next.blocked && (observedSubmission || observedJobId === next.job.jobId)) {
        observedSubmission = false;
        observedJobId = "";
        clearAliasSelection();
        void Promise.all([loadAliases({ silent: true }), loadAccounts({ silent: true }), loadGroups({ silent: true })]);
      }
    },
  });
}

let deletionController = makeDeletionController();
deletionState.value = deletionController.getState();
watch(() => auth.state.username, () => {
  deletionController.stop(); deletionController = makeDeletionController();
  deletionState.value = deletionController.getState(); deletionResultsExpanded.value = false; clearAliasSelection();
  if (viewActive && auth.state.username) void deletionController.start();
}, { flush: "sync" });

function refreshDeletionJob() { return deletionController.refresh({ latest: true }); }
function acknowledgeDeletionState() { if (deletionController.acknowledgeUnmatched()) { clearAliasSelection(); void loadAliases(); } }

const withoutLatestMail = computed(() => selectedLatestMailFilter.value === "none");
const withLatestMail = computed(() => selectedLatestMailFilter.value === "yes");
const hasActiveFilters = computed(() => Boolean(selectedAccountId.value || selectedGroupFilter.value || selectedLatestMailFilter.value || keywordDraft.value.trim()));
const hasAppliedFilters = computed(() => Boolean(selectedAccountId.value || appliedGroupId.value || selectedLatestMailFilter.value || appliedAliasQuery.value));

function isAccountBatchSyncRow(row) {
  const rawTs = String(row?.lastAccessedAt ?? row?.last_accessed_at ?? row?.syncedAt ?? row?.synced_at ?? "").trim();
  if (!rawTs || rawTs.startsWith("0001-") || rawTs.startsWith("1970-")) return false;
  const parsed = Date.parse(rawTs);
  if (!Number.isFinite(parsed) || parsed <= 0) return false;
  const scope = String(row?.sync_time_scope ?? row?.syncTimeScope ?? "").trim().toLowerCase();
  if (["alias", "single", "individual", "message", "mail"].includes(scope)) return false;
  if (scope) return true;
  if (row?.batchSynced === false || row?.batch_synced === false) return false;
  return true;
}
function isAliasConfirmationPending(alias) { return checkAliasConfirmationPending(alias); }
function formatAliasAccountIdentity(alias) { return formatAliasAccountFromList(alias, accounts.value); }

const liveRefresh = createLiveRefresh(
  () => Promise.all([loadAliases({ silent: true }), loadGroups({ silent: true })]).then((res) => (res.includes(false) ? false : undefined)),
  { getIntervalMs: () => (deletionWaits.value.length || ["queued", "running"].includes(deletionJob.value?.status) ? 5_000 : undefined) },
);

const {
  exportingAll, exportingSelected, rotatingAllCredentials, exportDialogVisible, shareLinksDialog, copyLoading,
  deactivate: deactivateCredentialsAndExport, openExportDialog, openShareLinksDialog, copyAliasLine, copyLegacyDirectLink,
  copyAliasShareLink, openAliasInbox, copySelectedAliases, downloadSelectedAliasesFile, downloadAllAliasesFile, copyAllAliases,
  exportStructuredAliases, rotateAllCredentials,
} = useAliasCredentialsAndExport({
  auth, router, aliases, total, selectedAliases, selectedAliasIds, selectedAliasRecords, selectedAccountId,
  appliedAliasQuery, appliedGroupId, withoutLatestMail, withLatestMail, liveRefresh, beginAliasMutation,
  clearAliasSelection, resolveAccountIdentity: formatAliasAccountIdentity,
});

const {
  deactivate: deactivateCrudAndGroups, groupDialogVisible, groupNameDraft, editingGroupId, groupSaving, groupDeletingId, createDialogVisible, creatingAlias,
  createError, noteDialogVisible, editingNoteAlias, noteDraft, noteSaving, noteError, togglingAliasIds, deletingSingleIds, openGroupDialog, editGroup, cancelGroupEdit, saveGroup,
  openCreateDialog, submitCreateAlias, openEditNoteDialog, saveAliasNote, toggleAliasEnabled, removeSingleLocalAlias,
} = useAliasCrudAndGroups({ auth, aliases, groups, selectedAccountId, beginAliasMutation, loadAliases, loadGroups });

const selectionBusy = computed(() => loading.value || deletionJobBlocked.value || deletingAliases.value || movingAliases.value || exportingAll.value || exportingSelected.value || rotatingAllCredentials.value);
const activePopover = shallowRef(null);
function closeSharedPopover() { activePopover.value = null; }
function openSharedPopover(type, row, event) {
  if (!row?.id) return;
  if (activePopover.value?.type === type && activePopover.value?.row?.id === row.id) { activePopover.value = null; return; }
  const anchorEl = event?.currentTarget || event?.target || null;
  activePopover.value = { type, row, anchorEl, rect: anchorEl?.getBoundingClientRect?.() || null };
}
const popoverColumns = { group: "group", more: "actions" };
function popoverForCell(row, column) {
  const active = activePopover.value;
  return active && active.row.id === row.id && popoverColumns[active.type] === column ? active : null;
}
const aliasRowSharedProps = computed(() => ({
  groups: groups.value, selectionBusy: selectionBusy.value, canManageGroups: canManageGroups.value,
  movingAliasIds, togglingAliasIds, deletingSingleIds, copyLoading, isAliasSelected, formatAliasAccountIdentity, canManageAccount, canWriteHmeAccount,
}));
const aliasRowListeners = {
  "toggle-select": setAliasSelected, "open-account": openAccount, "move-alias": moveAlias, "open-group-picker": openSharedPopover.bind(null, "group"), "open-more-menu": openSharedPopover.bind(null, "more"),
  "open-inbox-drawer": openInboxDrawer, "open-inbox-page": openAliasInbox, "open-share-dialog": openShareLinksDialog, "copy-line": copyAliasLine,
  "copy-share-link": copyAliasShareLink, "copy-legacy-link": copyLegacyDirectLink, "edit-note": openEditNoteDialog, "toggle-enabled": toggleAliasEnabled, "delete-local": removeSingleLocalAlias,
};

const { syncAccountRouteQuery } = useAliasRouteSync({
  route, router, selectedAccountId, keywordDraft, appliedAliasQuery,
  onExternalAccountChange: () => {
    currentPage.value = 1; clearAliasSelection(); aliases.value = []; total.value = 0; aliasSummary.value = null; loadError.value = null; void loadAliases();
  },
});

async function loadAccounts({ silent = false, query = "" } = {}) {
  const normalizedQuery = String(query || "").trim();
  const ticket = accountsLoadGate.begin(normalizedQuery);
  if (!silent) { accountsLoading.value = true; accountsLoadError.value = null; }
  try {
    const result = await getAccountPage({ limit: ACCOUNT_OPTION_LIMIT, offset: 0, query: normalizedQuery });
    if (!accountsLoadGate.isCurrent(ticket, normalizedQuery)) return;
    const nextAccounts = Array.isArray(result?.items) ? result.items : [];
    const selected = accounts.value.find((acc) => String(acc.id) === String(selectedAccountId.value));
    accounts.value = selected && !nextAccounts.some((acc) => String(acc.id) === String(selected.id)) ? [selected, ...nextAccounts] : nextAccounts;
    accountsLoadError.value = null;
  } catch (error) {
    if (accountsLoadGate.isCurrent(ticket, normalizedQuery) && !silent) accountsLoadError.value = error;
  } finally {
    if (accountsLoadGate.isCurrent(ticket, normalizedQuery)) accountsLoading.value = false;
  }
}

function searchAccounts(query) {
  if (accountSearchTimer !== null) window.clearTimeout(accountSearchTimer);
  accountSearchTimer = window.setTimeout(() => { accountSearchTimer = null; void loadAccounts({ query }); }, query ? 220 : 0);
}

async function loadGroups({ silent = false } = {}) {
  const ticket = groupsLoadGate.begin("groups");
  if (!silent) { groupsLoading.value = true; groupsError.value = null; }
  try {
    const nextGroups = await getMailGroups();
    if (!groupsLoadGate.isCurrent(ticket, "groups")) return;
    groups.value = nextGroups;
    groupsError.value = null;
  } catch (error) {
    if (!silent && groupsLoadGate.isCurrent(ticket, "groups")) groupsError.value = error;
    if (silent) return false;
  } finally {
    if (groupsLoadGate.isCurrent(ticket, "groups")) groupsLoading.value = false;
  }
}

async function loadAliases({ silent = false } = {}) {
  if (rotatingAllCredentials.value) return;
  if (silent && (aliasSelectionActive.value || loading.value || deletingAliases.value || movingAliases.value)) return;
  const accountId = selectedAccountId.value, query = appliedAliasQuery.value, groupId = appliedGroupId.value;
  const latestMailFilter = selectedLatestMailFilter.value, withoutLatestMailOnly = withoutLatestMail.value, withLatestMailOnly = withLatestMail.value;
  const page = currentPage.value, selectedPageSize = pageSize.value, sort = sortBy.value, order = sortOrder.value;
  const requestKey = `${accountId}\u0000${groupId}\u0000${query}\u0000${latestMailFilter}\u0000${page}\u0000${selectedPageSize}\u0000${sort}\u0000${order}`;
  const ticket = aliasLoadGate.begin(requestKey);
  aliasAbortController?.abort();
  const abortController = new AbortController();
  aliasAbortController = abortController;
  if (!silent) { loading.value = true; loadError.value = null; }
  try {
    const result = selectedPageSize === ALL_PAGE_SIZE
      ? { items: await getAllAliases(accountId, { view: "summary", query, groupId, withoutLatestMail: withoutLatestMailOnly, withLatestMail: withLatestMailOnly, sort, order, signal: abortController.signal }) }
      : await getAliasPage(accountId, { view: "summary", limit: selectedPageSize, offset: (page - 1) * selectedPageSize, query, groupId, withoutLatestMail: withoutLatestMailOnly, withLatestMail: withLatestMailOnly, sort, order, signal: abortController.signal });
    if (!aliasLoadGate.isCurrent(ticket, `${selectedAccountId.value}\u0000${appliedGroupId.value}\u0000${appliedAliasQuery.value}\u0000${selectedLatestMailFilter.value}\u0000${currentPage.value}\u0000${pageSize.value}\u0000${sortBy.value}\u0000${sortOrder.value}`)) return;
    const nextTotal = Math.max(0, Number(result?.total) || 0), nextAliases = Array.isArray(result?.items) ? result.items : [];
    const allItems = selectedPageSize === ALL_PAGE_SIZE, resolvedTotal = allItems ? nextAliases.length : nextTotal;
    const lastPage = allItems ? 1 : Math.max(1, Math.ceil(resolvedTotal / selectedPageSize));
    if (!allItems && page > lastPage) { currentPage.value = lastPage; aliases.value = []; total.value = resolvedTotal; void loadAliases(); return; }
    aliases.value = nextAliases; total.value = resolvedTotal;
    if (allItems) {
      const activeCount = nextAliases.filter((a) => a.enabled && !isAliasConfirmationPending(a)).length;
      aliasSummary.value = { activeTotal: activeCount, disabledTotal: Math.max(0, nextAliases.length - activeCount), allTotal: nextAliases.length };
    } else aliasSummary.value = result?.summary || null;
    syncSelectedRecordsFromPage(nextAliases); loadError.value = null;
  } catch (error) {
    if (error?.name !== "AbortError" && aliasLoadGate.isCurrent(ticket, `${selectedAccountId.value}\u0000${appliedGroupId.value}\u0000${appliedAliasQuery.value}\u0000${selectedLatestMailFilter.value}\u0000${currentPage.value}\u0000${pageSize.value}\u0000${sortBy.value}\u0000${sortOrder.value}`) && !silent) loadError.value = error;
    if (silent) return false;
  } finally {
    if (aliasAbortController === abortController && aliasLoadGate.isCurrent(ticket, `${selectedAccountId.value}\u0000${appliedGroupId.value}\u0000${appliedAliasQuery.value}\u0000${selectedLatestMailFilter.value}\u0000${currentPage.value}\u0000${pageSize.value}\u0000${sortBy.value}\u0000${sortOrder.value}`)) loading.value = false;
    if (aliasAbortController === abortController) aliasAbortController = null;
  }
}

function fetchFilteredSummaryAliases() {
  return getAllAliases(selectedAccountId.value, { view: "summary", query: appliedAliasQuery.value, groupId: appliedGroupId.value, withoutLatestMail: withoutLatestMail.value, withLatestMail: withLatestMail.value });
}
function handleExportStructured(options) { return exportStructuredAliases({ ...options, fetchSummaryAll: fetchFilteredSummaryAliases }); }
function beginAliasMutation() {
  aliasDrag.stop(); aliasLoadGate.invalidate(); groupsLoadGate.invalidate();
  aliasAbortController?.abort(); loading.value = false; groupsLoading.value = false;
}
function reloadAliasesForFilters() {
  closeSharedPopover(); currentPage.value = 1; syncAccountRouteQuery(); clearAliasSelection();
  aliases.value = []; total.value = 0; loadError.value = null; void loadAliases();
}
function applyAliasSearch() {
  const query = keywordDraft.value.trim();
  if (query === appliedAliasQuery.value) return;
  appliedAliasQuery.value = query; reloadAliasesForFilters();
}
function handleAccountFilterChange(value) { selectedAccountId.value = value == null ? "" : value; appliedAliasQuery.value = keywordDraft.value.trim(); reloadAliasesForFilters(); }
function handleGroupFilterChange(value) { selectedGroupFilter.value = value == null ? "" : String(value); appliedGroupId.value = selectedGroupFilter.value; appliedAliasQuery.value = keywordDraft.value.trim(); reloadAliasesForFilters(); }
function handleLatestMailFilterChange(value) { selectedLatestMailFilter.value = value === "none" || value === "yes" ? value : ""; appliedAliasQuery.value = keywordDraft.value.trim(); reloadAliasesForFilters(); }
function resetAliasFilters() {
  if (!hasActiveFilters.value && !hasAppliedFilters.value) return;
  keywordDraft.value = ""; appliedAliasQuery.value = ""; selectedAccountId.value = "";
  selectedGroupFilter.value = ""; appliedGroupId.value = ""; selectedLatestMailFilter.value = ""; reloadAliasesForFilters();
}
function handlePageChange(page) {
  if (pageSize.value === ALL_PAGE_SIZE) return;
  const nextPage = Math.max(1, Number(page) || 1);
  if (nextPage === currentPage.value) return;
  closeSharedPopover(); aliasDrag.stop(); currentPage.value = nextPage; aliases.value = []; loadError.value = null; void loadAliases();
}
function handlePageSizeChange(value) {
  const nextPageSize = normalizePageSize(value);
  if (nextPageSize === pageSize.value) return;
  closeSharedPopover(); aliasDrag.stop(); pageSize.value = nextPageSize; currentPage.value = 1;
  aliases.value = []; total.value = 0; loadError.value = null; aliasLoadGate.invalidate(); void loadAliases();
}
function handleSortChange({ sort = "", order = "" } = {}) {
  closeSharedPopover(); aliasDrag.stop(); sortBy.value = sort; sortOrder.value = order; currentPage.value = 1; loadError.value = null; void loadAliases();
}

async function deleteSelectedAliases() {
  if (!viewActive || !auth.state.username || deletingAliases.value || deletionJobBlocked.value || movingAliases.value || exportingAll.value || rotatingAllCredentials.value || !selectedAliasIds.value.length) return;
  const controller = deletionController, username = auth.state.username;
  const isCurrent = () => viewActive && deletionController === controller && auth.state.username === username;
  const selectedIds = [...selectedAliasIds.value];
  const selected = selectedIds.map((id) => selectedAliasRecords.value.get(id)).filter(Boolean);
  if (selected.length !== selectedIds.length) {
    clearAliasSelection();
    showRequestError({ message: t("aliasesSec.messages.listChangedError", {}, "列表已发生变化，请刷新后重新选择隐私邮箱。") }, t("aliasesSec.messages.batchDeleteAborted", {}, "批量删除未执行。"));
    return;
  }
  if (selected.some(isAliasConfirmationPending)) { ElMessage.warning(t("aliasesSec.messages.pendingCannotDelete", {}, "等待 Apple 目录确认的隐私邮箱暂时不能批量删除。")); return; }
  deletingAliases.value = true; liveRefresh.stop(); beginAliasMutation();
  try {
    const accountIds = [...new Set(selected.map((alias) => String(alias.accountId)))];
    const details = await Promise.all(accountIds.map((accountId) => getAccount(accountId, { limit: 1, offset: 0 })));
    if (!isCurrent()) return;
    const states = details.map(batchDeleteAccountState);
    if (states.includes("custom")) { ElMessage.warning(t("aliasesSec.messages.onlyIcloudSupported", {}, "批量删除仅支持 Apple 已登录的 iCloud 主号。")); return; }
    if (states.includes("error")) { ElMessage.warning(t("aliasesSec.messages.accountSyncErrorFirst", {}, "所选 iCloud 主号存在同步错误，请先处理错误后再批量删除。")); return; }
    if (states.includes("login")) { ElMessage.warning(t("aliasesSec.messages.accountLoginFirst", {}, "请先让所选 iCloud 主号完成 Apple 登录，再批量删除隐私邮箱。")); return; }
    await ElMessageBox.confirm(
      t("aliasesSec.messages.batchDeleteConfirmBody", { count: selected.length }, `将从 Apple 永久删除所选的 ${selected.length} 个隐私邮箱，并清除本项目中的对应记录。Apple 端删除不可恢复，继续吗？`),
      t("aliasesSec.messages.batchDeleteConfirmTitle", {}, "从 Apple 批量永久删除隐私邮箱"),
      { type: "warning", confirmButtonText: t("aliasesSec.messages.continueDeleteBtn", {}, "继续删除"), cancelButtonText: t("aliasesSec.messages.cancelBtn", {}, "取消"), confirmButtonClass: "el-button--danger", autofocus: false },
    );
    if (!isCurrent()) return;
    await ElMessageBox.prompt(t("aliasesSec.messages.finalPromptBody", {}, "这是 Apple 端不可恢复的操作。请输入 DELETE_APPLE_ALIASES 以确认。"), t("aliasesSec.messages.finalPromptTitle", {}, "最终确认批量删除"), {
      type: "error", inputPlaceholder: "DELETE_APPLE_ALIASES",
      inputValidator: (value) => value === "DELETE_APPLE_ALIASES" || t("aliasesSec.messages.finalPromptInvalid", {}, "请输入完整的 DELETE_APPLE_ALIASES"),
      confirmButtonText: t("aliasesSec.messages.permanentDeleteBtn", {}, "永久删除"), cancelButtonText: t("aliasesSec.messages.cancelBtn", {}, "取消"), confirmButtonClass: "el-button--danger", autofocus: false,
    });
    if (!isCurrent()) return;
    const submitted = await controller.submit(selectedIds, auth.state.csrfToken);
    if (!isCurrent()) return;
    if (submitted) clearAliasSelection();
    else ElMessage.warning(t("aliasesSec.messages.jobStateChangedWarn", {}, "删除任务状态已变化，请先查看任务进度。"));
  } catch (error) {
    if (!isCurrent() || confirmationCancelled(error)) return;
    showRequestError(error, t("aliasesSec.messages.jobSubmitFailed", {}, "删除任务未提交，请检查提示后再操作。"));
  } finally {
    deletingAliases.value = false;
    if (viewActive) liveRefresh.start({ immediate: false });
  }
}

async function removeGroup(group) {
  if (!group || groupDeletingId.value) return;
  const label = formatGroupLabel(group.name);
  try {
    await ElMessageBox.confirm(
      group.aliasCount ? t("aliasesSec.messages.deleteGroupWithAliasesConfirm", { name: label, count: group.aliasCount }) : t("aliasesSec.messages.deleteGroupEmptyConfirm", { name: label }),
      t("aliasesSec.messages.deleteGroupTitle"),
      { type: "warning", confirmButtonText: t("aliasesSec.messages.deleteBtn"), cancelButtonText: t("aliasesSec.messages.cancelBtn"), confirmButtonClass: "el-button--danger", autofocus: false },
    );
  } catch { return; }
  if (!viewActive) return;
  groupDeletingId.value = group.id; beginAliasMutation();
  try {
    await deleteMailGroup(group.id, auth.state.csrfToken);
    if (!viewActive) return;
    groups.value = groups.value.filter((item) => item.id !== group.id);
    if (editingGroupId.value === group.id) { cancelGroupEdit(); }
    if (selectedGroupFilter.value === String(group.id)) { selectedGroupFilter.value = ""; appliedGroupId.value = ""; reloadAliasesForFilters(); }
    else await loadAliases();
    if (viewActive) successMessage(t("aliasesSec.messages.groupDeletedSuccess"));
  } catch (error) {
    if (viewActive) showRequestError(error, t("aliasesSec.messages.groupDeleteFailed"));
  } finally { if (viewActive) groupDeletingId.value = null; }
}

async function moveSelectedAliases(groupValue) {
  if (!selectedAliasIds.value.length || movingAliases.value || deletingAliases.value || deletionJobBlocked.value) return;
  beginAliasMutation(); movingAliases.value = true;
  moveTargetGroupId.value = groupValue == null ? "" : String(groupValue);
  const targetGroupId = moveTargetGroupId.value === "none" ? null : moveTargetGroupId.value;
  try {
    await moveAliasesToGroup(selectedAliasIds.value, targetGroupId || null, auth.state.csrfToken);
    if (!viewActive) return;
    clearAliasSelection(); await Promise.all([loadAliases(), loadGroups()]);
    if (viewActive) successMessage(t("aliasesSec.messages.batchMovedSuccess"));
  } catch (error) {
    if (viewActive) showRequestError(error, t("aliasesSec.messages.batchMoveFailed"));
  } finally { if (viewActive) { movingAliases.value = false; moveTargetGroupId.value = ""; } }
}

async function moveAlias(alias, groupValue) {
  if (!alias || movingAliasIds[alias.id]) return;
  beginAliasMutation(); movingAliasIds[alias.id] = true;
  try {
    const updated = await moveAliasToGroup(alias.id, groupValue === "" || groupValue == null ? null : groupValue, auth.state.csrfToken);
    if (!viewActive) return;
    aliases.value = aliases.value.map((item) => (item.id === updated.id ? updated : item));
    await Promise.all([loadAliases(), loadGroups()]);
    if (viewActive) successMessage(t("aliasesSec.messages.singleMovedSuccess"));
  } catch (error) {
    if (viewActive) showRequestError(error, t("aliasesSec.messages.singleMoveFailed"));
  } finally { delete movingAliasIds[alias.id]; }
}

function openAccounts() { router.push({ name: "accounts" }); }
function openAccount(id) { router.push({ name: "account-detail", params: { id } }); }
function openAliasBatchCenter() { return selectedAliasIds.value.length > 0 ? openBatchCenter({ kind: "alias_delete", aliasIds: selectedAliasIds.value }) : openBatchCenter({ kind: "alias_create", accountIds: selectedAccountId.value ? [Number(selectedAccountId.value)] : [] }); }
function stopAliasRefreshAndRequests() {
  closeSharedPopover();
  if (accountSearchTimer !== null) { window.clearTimeout(accountSearchTimer); accountSearchTimer = null; }
  aliasAbortController?.abort(); liveRefresh.stop();
}
onMounted(() => {
  if (auth.state.username) void deletionController.start(); handleViewportChange();
  if (typeof window !== "undefined") {
    viewportMediaQuery = typeof window.matchMedia === "function" ? window.matchMedia(MOBILE_VIEWPORT_QUERY) : null;
    viewportMediaQuery?.addEventListener ? viewportMediaQuery.addEventListener("change", handleViewportChange) : viewportMediaQuery?.addListener?.(handleViewportChange);
    window.addEventListener("resize", handleViewportChange, { passive: true });
  }
  loadAccounts(); loadGroups(); loadAliases(); liveRefresh.start({ immediate: false });
});
onActivated(() => {
  if (viewActive) return; viewActive = true;
  deletionVisibility.resume(); if (auth.state.username) void deletionController.resume();
  liveRefresh.start({ immediate: false }); void Promise.all([loadAliases({ silent: true }), loadGroups({ silent: true })]);
});
onDeactivated(() => { viewActive = false; aliasDrag.stop(); deletionController.pause(); deletionVisibility.pause(); stopAliasRefreshAndRequests(); });
onBeforeUnmount(() => {
  viewActive = false; aliasDrag.stop(); deletionController.stop(); deletionVisibility.stop(); stopAliasRefreshAndRequests();
  if (viewportMediaQuery) { viewportMediaQuery.removeEventListener ? viewportMediaQuery.removeEventListener("change", handleViewportChange) : viewportMediaQuery.removeListener?.(handleViewportChange); viewportMediaQuery = null; }
  if (typeof window !== "undefined") window.removeEventListener("resize", handleViewportChange);
  deactivateCredentialsAndExport(); deactivateCrudAndGroups(); aliasLoadGate.deactivate(); accountsLoadGate.deactivate(); groupsLoadGate.deactivate();
});
</script>

<style scoped>
.tabular-nums { font-variant-numeric: tabular-nums lining-nums; }
.alias-col-help { display: inline-flex; align-items: center; gap: 4px; cursor: help; }
.alias-col-help__badge { display: inline-flex; align-items: center; justify-content: center; width: 14px; height: 14px; border-radius: 999px; border: 1px solid var(--border-strong, var(--border)); font-style: normal; font-size: 10px; line-height: 1; color: var(--text-muted, var(--text-secondary)); }
.alias-sync-cell { display: flex; flex-direction: column; align-items: flex-start; gap: 2px; min-width: 0; }
.alias-batch-sync-tag { display: inline-flex; align-items: center; padding: 0 5px; border-radius: 999px; color: var(--text-muted, var(--text-secondary)); font-size: 10.5px; line-height: 16px; white-space: nowrap; cursor: help; }
:deep(.el-table-v2__right .list-row-actions), :deep(.el-table-v2__right .alias-row-actions) { gap: 6px; flex-wrap: nowrap; }
:deep(.el-table-v2__right .el-button + .el-button) { margin-left: 0 !important; }
.virtual-list-table.lg-crystal-panel :deep(.virtual-data-table), .virtual-list-table.lg-crystal-panel :deep(.el-table-v2__main), .virtual-list-table.lg-crystal-panel :deep(.el-table-v2__header-wrapper), .virtual-list-table.lg-crystal-panel :deep(.el-table-v2__header), .virtual-list-table.lg-crystal-panel :deep(.el-table-v2__header-row) { background: transparent !important; }
.virtual-list-table.lg-crystal-panel :deep(.el-table-v2__row), .virtual-list-table.lg-crystal-panel :deep(.virtual-table__row) { background-color: transparent !important; }
.virtual-list-table.lg-crystal-panel :deep(.el-table-v2__row:hover), .virtual-list-table.lg-crystal-panel :deep(.virtual-table__row:hover) { background-color: var(--lg-table-row-hover-bg, var(--row-hover)) !important; }
.virtual-list-table.lg-crystal-panel :deep(.el-table-v2__right), .virtual-list-table.lg-crystal-panel :deep(.el-table-v2__left) { background: var(--lg-table-fixed-glass-bg, var(--lg-table-fixed-cell-bg, transparent)); }
.alias-selection-toolbar { display: flex; align-items: center; flex-wrap: wrap; gap: 8px; padding: 8px 12px; border-radius: 14px; }
.selection-count, .alias-selection-toolbar__hint { color: var(--text-secondary); font-size: 12px; }
.alias-selection-toolbar__hint { margin-right: 8px; }
.alias-extra-sort { margin-left: auto; }
.alias-selection-toolbar__spacer { flex: 1; }
.alias-group-bulk-select { width: 150px; }
.alias-list-filters { display: grid; grid-template-columns: minmax(200px, 1.3fr) minmax(160px, 1fr) minmax(160px, 1fr) minmax(130px, 0.75fr) auto; align-items: end; gap: 10px; padding: 10px 14px; border-radius: 12px; }
.alias-list-filter { display: grid; min-width: 0; gap: 6px; }
.alias-list-filter > span { color: var(--text-secondary); font-size: 12px; font-weight: 600; }
.alias-list-filter-actions { display: flex; align-items: center; gap: 8px; }
@media (max-width: 1280px) { .alias-list-filters { grid-template-columns: minmax(220px, 1.25fr) minmax(180px, 1fr); } .alias-list-filter-actions { grid-column: 1 / -1; justify-content: flex-end; } }
@media (max-width: 720px) { .alias-list-filters { grid-template-columns: minmax(0, 1fr); padding: 14px; } .alias-list-filter-actions > .el-button { min-width: 0; flex: 1 1 0; } .alias-list-filter-actions { grid-column: auto; } }
</style>
