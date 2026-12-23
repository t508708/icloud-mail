<template>
  <section
    class="page-stack virtual-list-page"
    aria-labelledby="logs-section-title"
  >
    <SectionHeader
      v-if="!embedded"
      id="logs-section-title"
      class="lg-crystal-bar lg-conic-rim"
      :title="t('recordsSec.logsTitle')"
      :description="t('recordsSec.logsSubtitle', { cap: formatNumber(bufferCapacity || 2000) })"
    >
      <template #actions>
        <div class="runtime-log-auto-refresh">
          <span>{{ t("recordsSec.autoRefreshLabel") }}</span>
          <el-switch
            v-model="autoRefreshEnabled"
            :aria-label="t('recordsSec.autoRefreshAria')"
          />
        </div>
        <el-tooltip :content="t('recordsSec.refreshLogsTip')" placement="bottom">
          <el-button
            :icon="Refresh"
            circle
            :loading="loading"
            :aria-label="t('recordsSec.refreshLogsTip')"
            @click="refreshLatestLogs"
          />
        </el-tooltip>
      </template>
    </SectionHeader>

    <RuntimeLogFilterBar
      v-model:level="filters.level"
      v-model:account-id="filters.accountId"
      v-model:keyword="keywordDraft"
      v-model:auto-refresh="autoRefreshEnabled"
      :accounts="accounts"
      :accounts-loading="accountsLoading"
      :has-active-filters="hasActiveFilters"
      :embedded="embedded"
      :loading="loading"
      :search-accounts="searchAccounts"
      :format-account-identity="localizedAccountIdentity"
      @apply="applyFilters"
      @reset="resetFilters"
      @refresh="refreshLatestLogs"
    />

    <div class="list-sort-bar lg-crystal-bar lg-conic-rim" role="group" :aria-label="t('recordsSec.sortBarAria')">
      <span class="list-sort-bar__label">{{ t("recordsSec.sortLabel") }}</span>
      <SortableColumnHeader
        label="ID"
        sort-key="id"
        :active-sort="sortBy"
        :active-order="sortOrder"
        pill
        @sort-change="handleSortChange"
      />
      <SortableColumnHeader
        :label="t('recordsSec.colTime')"
        sort-key="time"
        :active-sort="sortBy"
        :active-order="sortOrder"
        pill
        @sort-change="handleSortChange"
      />
      <SortableColumnHeader
        :label="t('recordsSec.colLevel')"
        sort-key="level"
        :active-sort="sortBy"
        :active-order="sortOrder"
        pill
        @sort-change="handleSortChange"
      />
      <el-checkbox v-model="hideProbes" size="small" class="runtime-log-probe-toggle">
        {{ t("recordsSec.hideProbesLabel") }}
      </el-checkbox>
      <span v-if="isRingBufferFull || (bufferCapacity > 0 && total >= bufferCapacity) || total >= 2000" class="runtime-log-ring-hint">
        {{ t("recordsSec.ringBufferFullHint", { cap: formatNumber(bufferCapacity || 2000) }) }}
      </span>
    </div>

    <RequestAlert
      v-if="accountsLoadError"
      :error="accountsLoadError"
      closable
      @close="accountsLoadError = null"
    />

    <div v-if="(loading || !hasLoadedOnce) && logs.length === 0 && !loadError" class="lg-crystal-panel lg-conic-rim loading-panel">
      <el-skeleton :rows="7" animated role="status" aria-live="polite" aria-busy="true" :aria-label="t('recordsSec.loadingLogsAria')" />
    </div>

    <div v-else-if="loadError && logs.length === 0" class="load-failed">
      <RequestAlert :error="loadError" />
      <el-button :icon="Refresh" @click="refreshLatestLogs">{{ t("recordsSec.reloadBtn") }}</el-button>
    </div>

    <EmptyState
      v-else-if="displayedLogs.length === 0"
      :title="hasAppliedFilters || hideProbes ? t('recordsSec.emptyRuntimeFiltered') : t('recordsSec.emptyRuntime')"
      :description="hasAppliedFilters || hideProbes ? t('recordsSec.emptyRuntimeFilteredHint') : t('recordsSec.emptyRuntimeHint')"
    />

    <template v-else>
      <RequestAlert
        v-if="loadError"
        :error="loadError"
        closable
        @close="loadError = null"
      />

      <div
        v-if="!isMobileViewport || pageSize > 100 || pageSize === ALL_PAGE_SIZE"
        class="data-panel desktop-data-table virtual-list-table"
        :class="{
          'lg-crystal-panel lg-conic-rim': true,
          'desktop-data-table--force': pageSize > 100 || pageSize === ALL_PAGE_SIZE,
        }"
        :aria-busy="loading"
      >
        <VirtualDataTable
          :columns="runtimeLogColumns"
          :data="displayedLogs"
          row-key="id"
          fill-height
          :row-height="64"
          :loading="loading"
          :sort-by="sortBy"
          :sort-order="sortOrder"
          @sort-change="handleSortChange"
        >
          <template #cell="{ column, row }">
            <template v-if="column.key === 'time'">
              <span class="runtime-log-tabular">{{ formatTime(row.time, { seconds: true }) }}</span>
            </template>
            <template v-else-if="column.key === 'level'">
              <el-tag
                class="runtime-log-level"
                :type="runtimeLogLevelMeta(row.level).type"
                effect="plain"
                size="small"
                disable-transitions
              >
                {{ runtimeLogLevelMeta(row.level).label }}
              </el-tag>
            </template>
            <template v-else-if="column.key === 'source'">
              <code class="runtime-log-source">{{ formatRuntimeLogSourceLabel(row.source) }}</code>
            </template>
            <template v-else-if="column.key === 'message'">
              <p class="runtime-log-message">{{ formatRuntimeLogListMessage(row) }}</p>
            </template>
            <template v-else-if="column.key === 'httpMeta'">
              <div v-if="row.httpStatus != null || row.elapsedMs != null || row.attributes?.status != null || row.attributes?.duration_ms != null" class="primary-stack runtime-log-tabular">
                <span class="runtime-log-http-line">
                  <span>{{ formatStatusAndLatency(row) }}</span>
                  <span v-if="Number(row.elapsedMs ?? row.attributes?.duration_ms) >= 3000" class="runtime-log-slow-pill">
                    {{ t("recordsSec.slowReqPill") }}
                  </span>
                </span>
                <small v-if="row.attributes?.suppressed_count">
                  {{ t("recordsSec.suppressedReadsHint", { n: formatNumber(row.attributes.suppressed_count) }) }}
                </small>
              </div>
              <span v-else>-</span>
            </template>
            <template v-else-if="column.key === 'accountId'">
              {{ localizedAccountLabel(row.accountId) }}
            </template>
            <template v-else-if="column.key === 'actions'">
              <el-tooltip :content="t('recordsSec.viewDetailBtn')" placement="top">
                <el-button
                  :icon="View"
                  circle
                  :aria-label="t('recordsSec.viewLogDetailAria', { id: row.id })"
                  @click="openLogDetail(row)"
                />
              </el-tooltip>
            </template>
          </template>
        </VirtualDataTable>
      </div>

      <RuntimeLogMobileList
        v-if="pageSize <= 100 && pageSize > ALL_PAGE_SIZE && isMobileViewport"
        :logs="displayedLogs"
        :loading="loading"
        :account-label="localizedAccountLabel"
        @select="openLogDetail"
      />

      <ListPagination
        :page="currentPage"
        :page-size="pageSize"
        :total="total"
        :loading="loading"
        :aria-label="t('recordsSec.logsPaginationAria')"
        @change="handlePageChange"
        @size-change="handlePageSizeChange"
      />
    </template>

    <RuntimeLogDetailDialog
      v-model="detailVisible"
      :log="selectedLog"
      :flow-logs="detailFlowLogs"
      :flow-loading="detailFlowLoading"
      :flow-error="detailFlowError"
      :account-label="localizedAccountLabel(selectedLog?.accountId)"
      @retry-flow="loadSelectedLogFlow"
    />
  </section>
</template>

<script setup>
import { Refresh, View } from "@element-plus/icons-vue";
import { computed, onActivated, onBeforeUnmount, onMounted, ref, watch } from "vue";
import { useRoute, useRouter } from "vue-router";

import EmptyState from "../components/EmptyState.vue";
import ListPagination from "../components/ListPagination.vue";
import RequestAlert from "../components/RequestAlert.vue";
import RuntimeLogDetailDialog from "../components/RuntimeLogDetailDialog.vue";
import SectionHeader from "../components/SectionHeader.vue";
import SortableColumnHeader from "../components/SortableColumnHeader.vue";
import VirtualDataTable from "../components/VirtualDataTable.vue";
import RuntimeLogFilterBar from "../components/logs/RuntimeLogFilterBar.vue";
import RuntimeLogMobileList from "../components/logs/RuntimeLogMobileList.vue";
import {
  formatAccountIdentity,
  useRuntimeLogsState,
} from "../composables/logs/useRuntimeLogsState.js";
import { useI18n } from "../i18n/index.js";
import { formatNumber, formatTime } from "../utils/format.js";
import { ALL_PAGE_SIZE } from "../utils/pagination.js";
import {
  formatRuntimeLogListMessage,
  formatRuntimeLogSourceLabel,
  runtimeLogLevelMeta,
} from "../utils/runtimeLogs.js";

function formatHttpDuration(msRaw) {
  if (msRaw === null || msRaw === undefined || msRaw === "") return "";
  const ms = Number(msRaw);
  if (!Number.isFinite(ms) || ms < 0) return "";
  if (ms >= 1000) return `${(ms / 1000).toFixed(1)} s`;
  return `${Math.round(ms)} ms`;
}

function formatStatusAndLatency(row) {
  const status = row?.httpStatus ?? row?.attributes?.status;
  const dur = formatHttpDuration(row?.elapsedMs ?? row?.attributes?.duration_ms);
  if (status != null && dur) return `${status} / ${dur}`;
  if (status != null) return String(status);
  return dur || "-";
}

defineOptions({ name: "LogsView" });

const props = defineProps({
  embedded: { type: Boolean, default: false },
});

const { t, isEnglish } = useI18n();

// #24: No raw API path column in the main table; raw request path is shown only inside RuntimeLogDetailDialog
const runtimeLogColumns = computed(() => [
  { key: "time", title: t("recordsSec.colTime"), width: 172, flexGrow: 1, sortableKey: "time" },
  { key: "level", title: t("recordsSec.colLevel"), width: 92, sortableKey: "level" },
  { key: "source", title: t("recordsSec.colSource"), width: 136, flexGrow: 0.9 },
  { key: "message", title: t("recordsSec.colActionMsg"), width: 310, flexGrow: 2.8 },
  { key: "httpMeta", title: t("recordsSec.colStatusElapsed"), width: 148 },
  { key: "accountId", title: t("recordsSec.colAccount"), width: 164, flexGrow: 1 },
  { key: "actions", title: t("recordsSec.colActions"), width: 70, align: "right", fixed: "right" },
]);

const route = useRoute();
const router = useRouter();
const embeddedRef = computed(() => props.embedded);

const isMobileViewport = ref(
  typeof window !== "undefined" && typeof window.matchMedia === "function"
    ? window.matchMedia('(max-width: 960px)').matches
    : false,
);
let viewportMediaQuery = null;
function handleViewportChange(event) {
  isMobileViewport.value = Boolean(event?.matches);
}

const {
  logs,
  hideProbes,
  displayedLogs,
  accounts,
  filters,
  keywordDraft,
  loading,
  loadError,
  accountsLoading,
  accountsLoadError,
  currentPage,
  pageSize,
  total,
  bufferCapacity,
  isRingBufferFull,
  sortBy,
  sortOrder,
  autoRefreshEnabled,
  detailVisible,
  selectedLog,
  detailFlowLogs,
  detailFlowLoading,
  detailFlowError,
  hasActiveFilters,
  hasAppliedFilters,
  accountLabel,
  searchAccounts,
  refreshLatestLogs,
  resumeLogs,
  handleSortChange,
  handlePageChange,
  handlePageSizeChange,
  applyFilters,
  resetFilters,
  loadSelectedLogFlow,
  openLogDetail,
} = useRuntimeLogsState({
  embeddedRef,
  route,
  router,
});

function localizedAccountIdentity(account) {
  const raw = formatAccountIdentity(account);
  if (raw) return raw;
  return account?.id ? t("recordsSec.accountTag", { id: account.id }) : "-";
}

function localizedAccountLabel(accountId) {
  const raw = accountLabel(accountId);
  if (!raw || raw === "-") return "-";
  if (isEnglish.value) {
    return raw.replace(/^主号\s*#/, "Account #");
  }
  return raw;
}

const hasLoadedOnce = ref(false);
let sawLoadingStart = false;
watch(
  [loading, () => logs.value.length, loadError],
  ([isLoading, count, err]) => {
    if (isLoading) sawLoadingStart = true;
    if (count > 0 || err || (sawLoadingStart && !isLoading)) {
      hasLoadedOnce.value = true;
    }
  },
  { immediate: true },
);

onMounted(() => {
  if (typeof window !== "undefined" && typeof window.matchMedia === "function") {
    viewportMediaQuery = window.matchMedia('(max-width: 960px)');
    isMobileViewport.value = viewportMediaQuery.matches;
    viewportMediaQuery.addEventListener?.("change", handleViewportChange);
  }
});

onActivated(resumeLogs);

onBeforeUnmount(() => {
  viewportMediaQuery?.removeEventListener?.("change", handleViewportChange);
  viewportMediaQuery = null;
});
</script>

<style scoped>
.runtime-log-tabular {
  font-variant-numeric: tabular-nums;
}

.runtime-log-auto-refresh {
  display: inline-flex;
  min-height: 32px;
  align-items: center;
  gap: 8px;
  color: var(--text-secondary);
  font-size: 13px;
  white-space: nowrap;
}

.runtime-log-level {
  min-width: 56px;
  justify-content: center;
  white-space: nowrap;
}

.runtime-log-source {
  overflow-wrap: anywhere;
  font-size: 12px;
}

.runtime-log-message {
  display: -webkit-box;
  margin: 0;
  overflow: hidden;
  line-height: 1.5;
  overflow-wrap: anywhere;
  -webkit-box-orient: vertical;
  -webkit-line-clamp: 2;
}

.runtime-log-probe-toggle {
  margin-left: 6px;
}

.runtime-log-ring-hint {
  margin-left: auto;
  font-size: 12px;
  color: var(--text-secondary);
}

.runtime-log-http-line {
  display: inline-flex;
  align-items: center;
  gap: 6px;
  flex-wrap: wrap;
}

.runtime-log-slow-pill {
  display: inline-block;
  padding: 1px 6px;
  border-radius: 999px;
  font-size: 11px;
  font-weight: 600;
  color: var(--lg-warn-fg);
  background: var(--lg-warn-bg);
  border: 1px solid var(--lg-warn-rim);
  white-space: nowrap;
}
</style>
