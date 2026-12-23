<template>
  <section class="page-stack records-center-page" aria-labelledby="records-center-title">
    <SectionHeader id="records-center-title" class="lg-crystal-bar lg-conic-rim" :title="t('recordsSec.title')" :description="t('recordsSec.subtitle')">
      <template #actions>
        <div ref="tabTrackRef" class="lg-segmented" role="tablist" :aria-label="t('recordsSec.tabSwitcherAria')">
          <span class="lg-segmented__thumb" :style="thumbStyle" aria-hidden="true" />
          <button
            v-for="tab in recordTabs" :key="tab.key" type="button" role="tab" class="lg-segmented__btn"
            :class="{ 'is-active': activeTab === tab.key }"
            :aria-selected="activeTab === tab.key ? 'true' : 'false'"
            :data-seg-active="activeTab === tab.key ? 'true' : 'false'"
            @click="selectTab(tab.key)"
          >
            {{ tab.label }}
          </button>
        </div>
      </template>
    </SectionHeader>

    <Transition name="lg-swap" :duration="{ enter: 120, leave: 0 }">
      <div v-if="activeTab === 'audit'" key="audit" class="records-tab-stage">
        <AuditView embedded />
      </div>

      <div v-else-if="activeTab === 'sync'" key="sync" class="page-stack records-tab-stage" :aria-label="t('recordsSec.syncPanelAria')">
      <div class="sync-log-filters list-sticky-toolbar lg-crystal-bar lg-conic-rim" role="search" :aria-label="t('recordsSec.syncFilterAria')">
        <el-select
          v-model="syncFilters.accountId" class="sync-filter-select" filterable remote reserve-keyword clearable
          :loading="accountsLoading" :remote-method="searchSyncAccounts"
          :placeholder="t('recordsSec.allAccounts')" :aria-label="t('recordsSec.allAccounts')" @change="applySyncFilters"
        >
          <el-option :label="t('recordsSec.allAccounts')" value="" />
          <el-option v-for="acc in accountOptions" :key="acc.id" :label="formatAccountOption(acc)" :value="String(acc.id)" />
        </el-select>

        <el-input
          v-model="syncFilters.syncRunId" class="sync-filter-input" clearable
          :placeholder="t('recordsSec.syncRunFilterPlaceholder')" :aria-label="t('recordsSec.syncRunFilterPlaceholder')"
          @keyup.enter="applySyncFilters" @clear="applySyncFilters"
        />
        <el-input
          v-model="syncFilters.autoCreateRunId" class="sync-filter-input" clearable
          :placeholder="t('recordsSec.autoCreateRunFilterPlaceholder')" :aria-label="t('recordsSec.autoCreateRunFilterPlaceholder')"
          @keyup.enter="applySyncFilters" @clear="applySyncFilters"
        />
        <el-input
          v-model="syncFilters.requestId" class="sync-filter-input" clearable
          :placeholder="t('recordsSec.reqOrKeywordPlaceholder')" :aria-label="t('recordsSec.reqOrKeywordPlaceholder')"
          @keyup.enter="applySyncFilters" @clear="applySyncFilters"
        />

        <label class="sync-failed-toggle">
          <span>{{ t("recordsSec.onlyFailedLabel") }}</span>
          <el-switch v-model="syncFilters.onlyFailed" @change="applySyncFilters" />
        </label>
        <el-checkbox v-model="syncFilters.hideProbes" size="small" @change="applySyncFilters">
          {{ t("recordsSec.hideProbesLabel") }}
        </el-checkbox>

        <div class="sync-filter-actions">
          <SortableColumnHeader label="ID" sort-key="id" :active-sort="syncSortBy" :active-order="syncSortOrder" pill @sort-change="handleSyncSortChange" />
          <span v-if="(syncLoading || !syncLoadedOnce) && syncLogs.length === 0" class="sync-count-pill is-loading" role="status" aria-live="polite">
            {{ t("recordsSec.loadingPill") }}
          </span>
          <span v-else-if="syncTotal > 0" class="sync-count-pill" :aria-busy="syncLoading ? 'true' : 'false'">
            {{ t("recordsSec.totalCountPill", { n: formatNumber(syncTotal) }) }}<template v-if="syncRingBufferFull && syncBufferCapacity > 0">{{ t("recordsSec.ringFullSuffix", { cap: formatNumber(syncBufferCapacity) }) }}</template><template v-if="syncLoading">{{ t("recordsSec.refreshingSuffix") }}</template>
          </span>
          <el-button type="primary" :icon="Search" @click="applySyncFilters">{{ t("recordsSec.queryBtn") }}</el-button>
          <el-button v-if="hasActiveSyncFilters" :icon="RefreshLeft" @click="resetSyncFilters">{{ t("recordsSec.resetBtn") }}</el-button>
          <el-button :icon="Refresh" circle :loading="syncLoading" :aria-label="t('recordsSec.refreshLogsTip')" @click="loadSyncLogs()" />
        </div>
      </div>

      <RequestAlert v-if="syncError" :error="syncError" closable @close="syncError = null" />

      <div v-if="(syncLoading || !syncLoadedOnce) && syncLogs.length === 0 && !syncError" class="lg-crystal-panel lg-conic-rim loading-panel">
        <el-skeleton :rows="6" animated role="status" :aria-label="t('recordsSec.loadingSyncAria')" />
      </div>

      <EmptyState
        v-else-if="syncLogs.length === 0"
        :title="hasActiveSyncFilters ? t('recordsSec.emptySyncFiltered') : t('recordsSec.emptySync')"
        :description="t('recordsSec.emptySyncHint')"
      >
        <el-button v-if="hasActiveSyncFilters" @click="resetSyncFilters">{{ t("recordsSec.resetFiltersBtn") }}</el-button>
      </EmptyState>

      <template v-else>
        <p class="swipe-table-hint">{{ t("common.swipeTableHint") }}</p>
        <div class="lg-crystal-panel lg-conic-rim sync-log-table-panel pool-table-viewport">
          <el-table :data="pagedSyncLogs" size="small" border style="width: 100%">
            <el-table-column :label="t('recordsSec.colTime')" width="175">
              <template #header>
                <SortableColumnHeader :label="t('recordsSec.colTime')" sort-key="time" :active-sort="syncSortBy" :active-order="syncSortOrder" @sort-change="handleSyncSortChange" />
              </template>
              <template #default="{ row }">{{ formatTime(row.time, { seconds: true }) }}</template>
            </el-table-column>
            <el-table-column :label="t('recordsSec.colLevel')" width="100">
              <template #header>
                <SortableColumnHeader :label="t('recordsSec.colLevel')" sort-key="level" :active-sort="syncSortBy" :active-order="syncSortOrder" @sort-change="handleSyncSortChange" />
              </template>
              <template #default="{ row }">
                <el-tag class="sync-level-badge" :type="runtimeLogLevelMeta(row.level).type" effect="plain" size="small" disable-transitions>
                  {{ runtimeLogLevelMeta(row.level).label }}
                </el-tag>
              </template>
            </el-table-column>
            <el-table-column :label="t('recordsSec.colAccount')" min-width="188">
              <template #default="{ row }">{{ resolveAccountLabel(row.accountId, row) }}</template>
            </el-table-column>
            <el-table-column :label="t('recordsSec.colStage')" min-width="190">
              <template #default="{ row }">
                <div class="sync-run-cell">
                  <el-tag v-if="row.syncRunId" size="small" type="primary" effect="plain" class="sync-run-tag" disable-transitions @click="filterBySyncRun(row.syncRunId)">
                    {{ t("recordsSec.syncRunBadge", { id: row.syncRunId.slice(0, 10) }) }}
                  </el-tag>
                  <el-tag v-else-if="row.autoCreateRunId" size="small" type="success" effect="plain" class="sync-run-tag" disable-transitions @click="filterByAutoCreateRun(row.autoCreateRunId)">
                    {{ t("recordsSec.autoCreateRunBadge", { id: row.autoCreateRunId.slice(0, 10) }) }}
                  </el-tag>
                  <el-tag v-else size="small" type="info" effect="plain" class="sync-stage-tag" disable-transitions>
                    {{ formatSyncStageBadge(row) }}
                  </el-tag>
                </div>
              </template>
            </el-table-column>
            <el-table-column :label="t('recordsSec.colSummaryReason')" min-width="280">
              <template #default="{ row }">
                <div class="sync-msg-cell">
                  <span>{{ formatRuntimeLogListMessage(row) }}</span>
                  <small v-if="row.errorDetail || row.errorCode" class="sync-err-detail">
                    {{ [row.errorCode, formatRuntimeLogErrorText(row.errorDetail)].filter(Boolean).join(" · ") }}
                  </small>
                </div>
              </template>
            </el-table-column>
            <el-table-column :label="t('recordsSec.colRequestId')" width="160">
              <template #default="{ row }"><code class="sync-req-id">{{ row.requestId || "-" }}</code></template>
            </el-table-column>
            <el-table-column :label="t('recordsSec.colTimeline')" width="96" fixed="right" align="right">
              <template #default="{ row }">
                <el-button size="small" :icon="View" plain @click="openSyncTimeline(row)">{{ t("recordsSec.detailShortBtn") }}</el-button>
              </template>
            </el-table-column>
          </el-table>
        </div>

        <ListPagination
          :page="syncPage" :page-size="syncPageSize" :total="syncTotal" :loading="syncLoading"
          :aria-label="t('recordsSec.syncPaginationAria')" @change="handleSyncPageChange" @size-change="handleSyncPageSizeChange"
        />
      </template>

      <RuntimeLogDetailDialog
        v-model="detailVisible" :log="selectedLog" :flow-logs="detailFlowLogs"
        :flow-loading="detailFlowLoading" :flow-error="detailFlowError"
        :account-label="resolveAccountLabel(selectedLog?.accountId, selectedLog)"
        @retry-flow="loadSelectedTimeline"
      />
    </div>

      <div v-else key="runtime" class="records-tab-stage">
        <LogsView embedded />
      </div>
    </Transition>
  </section>
</template>

<script setup>
import { Refresh, RefreshLeft, Search, View } from "@element-plus/icons-vue";
import { computed, onActivated, onBeforeUnmount, onDeactivated, onMounted, reactive, ref, shallowRef, watch } from "vue";
import { useRoute, useRouter } from "vue-router";

import {
  getAccountPage, getAllRuntimeLogs, getAutoCreateLogRun,
  getRuntimeLogRun, getRuntimeLogs, getWarnAndErrorRuntimeLogsPage,
} from "../api/admin.js";
import EmptyState from "../components/EmptyState.vue";
import ListPagination from "../components/ListPagination.vue";
import RequestAlert from "../components/RequestAlert.vue";
import RuntimeLogDetailDialog from "../components/RuntimeLogDetailDialog.vue";
import SectionHeader from "../components/SectionHeader.vue";
import SortableColumnHeader from "../components/SortableColumnHeader.vue";
import { useLiquidSegmented } from "../composables/useLiquidMotion.js";
import { useI18n } from "../i18n/index.js";
import { createLatestRequestGate } from "../utils/asyncState.js";
import { formatNumber, formatTime } from "../utils/format.js";
import { RUNTIME_LOGS_SORT_KEYS, resolveSortQuery } from "../utils/listSort.js";
import { ALL_PAGE_SIZE, DEFAULT_PAGE_SIZE, normalizePageSize } from "../utils/pagination.js";
import {
  formatRuntimeLogErrorText, formatRuntimeLogListMessage, isRoutineProbeRuntimeLog,
  runtimeLogLevelMeta,
} from "../utils/runtimeLogs.js";
import AuditView from "./AuditView.vue";
import LogsView from "./LogsView.vue";

defineOptions({ name: "RecordsCenterView" });

const { t, tt } = useI18n();
const route = useRoute();
const router = useRouter();
const tabTrackRef = ref(null);

const recordTabs = computed(() => [
  { key: "audit", label: t("recordsSec.tabAudit") },
  { key: "sync", label: t("recordsSec.tabSync") },
  { key: "runtime", label: t("recordsSec.tabRuntime") },
]);

function queryStr(val) {
  return String(Array.isArray(val) ? val[0] || "" : val || "").trim();
}
function resolveRecordsTab(query = route.query) {
  const raw = queryStr(query?.tab);
  if (raw === "audit" || raw === "sync" || raw === "runtime") return raw;
  if (queryStr(query?.sync_run_id) || queryStr(query?.auto_create_run_id)) return "sync";
  return queryStr(query?.level) ? "runtime" : "audit";
}

const activeTab = ref(resolveRecordsTab(route.query));
const { thumbStyle } = useLiquidSegmented(tabTrackRef, activeTab);

function selectTab(nextTab) {
  const normalized = resolveRecordsTab({ tab: nextTab });
  activeTab.value = normalized;
  void router.replace({ name: "records", query: { ...route.query, tab: normalized } });
}

const syncFilters = reactive({
  accountId: queryStr(route.query?.account_id),
  syncRunId: queryStr(route.query?.sync_run_id),
  autoCreateRunId: queryStr(route.query?.auto_create_run_id),
  requestId: queryStr(route.query?.request_id) || queryStr(route.query?.query),
  onlyFailed: queryStr(route.query?.only_failed) === "1" || queryStr(route.query?.level) === "error",
  hideProbes: true,
});

const hasActiveSyncFilters = computed(() =>
  Boolean(
    syncFilters.accountId || syncFilters.syncRunId.trim() || syncFilters.autoCreateRunId.trim() ||
      syncFilters.requestId.trim() || syncFilters.onlyFailed || !syncFilters.hideProbes,
  ),
);

const syncLoading = ref(false);
const syncLoadedOnce = ref(false);
const syncError = ref(null);
const syncLogs = shallowRef([]);
const syncTotal = ref(0);
const syncBufferCapacity = ref(0);
const syncRingBufferFull = ref(false);
const syncPage = ref(1);
const syncPageSize = ref(DEFAULT_PAGE_SIZE);

const isClientPagedSync = computed(() =>
  Boolean(syncFilters.syncRunId.trim() || syncFilters.autoCreateRunId.trim()),
);

const pagedSyncLogs = computed(() => {
  if (!isClientPagedSync.value || syncPageSize.value === ALL_PAGE_SIZE || syncPageSize.value <= 0) {
    return syncLogs.value;
  }
  const start = (syncPage.value - 1) * syncPageSize.value;
  return syncLogs.value.slice(start, start + syncPageSize.value);
});

function handleSyncPageChange(nextPage) {
  syncPage.value = Math.max(1, Number(nextPage) || 1);
  if (!isClientPagedSync.value) void loadSyncLogs();
}
function handleSyncPageSizeChange(nextSize) {
  syncPageSize.value = normalizePageSize(nextSize);
  syncPage.value = 1;
  if (!isClientPagedSync.value) void loadSyncLogs();
}

const syncSortBy = ref("");
const syncSortOrder = ref("");
const accountOptions = shallowRef([]);
const accountLookupCache = shallowRef({});
const accountsLoading = ref(false);
let accountsPreloaded = false;
const syncGate = createLatestRequestGate();
const detailGate = createLatestRequestGate();
const accountGate = createLatestRequestGate();
let syncAbort = null;
let detailAbort = null;
let accountTimer = null;

const detailVisible = ref(false);
const selectedLog = shallowRef(null);
const detailFlowLogs = shallowRef([]);
const detailFlowLoading = ref(false);
const detailFlowError = ref(null);

function formatAccountOption(acc) {
  if (acc?.mailboxType === "custom" && acc?.emailSuffix) return `@${String(acc.emailSuffix).replace(/^@+/, "")}`;
  const fallback = typeof tt === "function" ? tt(`主号 #${acc?.id}`, `Account #${acc?.id}`) : `主号 #${acc?.id}`;
  return acc?.email || fallback;
}

function resolveAccountLabel(accountId, row = null) {
  const directEmail = String(
    row?.accountEmail || row?.email || row?.account_email ||
      row?.attributes?.account_email || row?.attributes?.accountEmail || row?.attributes?.email || "",
  ).trim();
  if (directEmail) return directEmail;
  const resolvedId = accountId ?? row?.accountId ?? row?.account_id;
  if (!resolvedId) return "-";
  const key = String(resolvedId);
  const hit = accountOptions.value.find((item) => String(item?.id) === key) || accountLookupCache.value[key];
  if (hit) return formatAccountOption(hit);
  return typeof tt === "function" ? tt(`主号 #${resolvedId}`, `Account #${resolvedId}`) : `主号 #${resolvedId}`;
}

async function loadSyncAccountOptions(rawQuery = "") {
  const q = String(rawQuery || "").trim();
  const ticket = accountGate.begin(q);
  accountsLoading.value = true;
  try {
    const res = await getAccountPage({ limit: 200, offset: 0, query: q });
    if (!accountGate.isCurrent(ticket, q)) return;
    const items = Array.isArray(res?.items) ? res.items : [];
    accountOptions.value = items;
    if (items.length > 0) {
      const nextCache = { ...accountLookupCache.value };
      for (const item of items) {
        if (item?.id != null) nextCache[String(item.id)] = item;
      }
      accountLookupCache.value = nextCache;
    }
    if (!q) accountsPreloaded = true;
  } catch {
    // Non-blocking preload
  } finally {
    if (accountGate.isCurrent(ticket, q)) accountsLoading.value = false;
  }
}

function ensureSyncAccountOptionsLoaded() {
  if (!accountsPreloaded && !accountsLoading.value) void loadSyncAccountOptions();
}

function searchSyncAccounts(q) {
  if (accountTimer !== null) clearTimeout(accountTimer);
  accountTimer = setTimeout(() => {
    accountTimer = null;
    void loadSyncAccountOptions(q);
  }, q ? 220 : 0);
}

function classifySyncStageText(text) {
  if (!text) return "";
  const lower = String(text).toLowerCase();
  const loc = (zh, en) => (typeof tt === "function" ? tt(zh, en) : zh);
  if (/key_rotation|key-rotation|keyrotation|reencrypt|密钥轮换|重加密/.test(lower)) return loc("密钥轮换", "Key Rotation");
  if (/autocreate|auto_create|alias|hmesync|hme|隐私邮箱|自动创建/.test(lower)) return loc("隐私邮箱任务", "Alias Task");
  if (/imap|syncer|(?:^|[^a-z])mail(?:[^a-z]|$)|(?:^|[^a-z])sync(?:[^a-z]|$)|邮件同步|收件同步|目录对账/.test(lower)) return loc("邮件同步", "Mail Sync");
  if (/applefamily|applenative|family|家庭|会话/.test(lower)) return loc("家庭与会话", "Family & Session");
  return "";
}

function formatSyncStageBadge(row) {
  const defaultBadge = typeof tt === "function" ? tt("后台任务", "Background Task") : "后台任务";
  if (!row || typeof row !== "object") return defaultBadge;
  const primaryContext = [row.source, row.operation, row.syncStage, row.autoCreateStage, row.failedStage].filter(Boolean).join(" ");
  return classifySyncStageText(primaryContext) || classifySyncStageText(row.message) || defaultBadge;
}

async function loadSyncLogs({ silent = false } = {}) {
  syncAbort?.abort();
  const controller = new AbortController();
  syncAbort = controller;
  const syncRunId = syncFilters.syncRunId.trim();
  const autoCreateRunId = syncFilters.autoCreateRunId.trim();
  const reqOrKeyword = syncFilters.requestId.trim();
  const sortQuery = resolveSortQuery({ sort: syncSortBy.value, order: syncSortOrder.value }, RUNTIME_LOGS_SORT_KEYS);
  const runScoped = Boolean(syncRunId || autoCreateRunId);
  const page = Math.max(1, Number(syncPage.value) || 1);
  const size = syncPageSize.value;
  const key = [
    syncFilters.accountId, syncRunId, autoCreateRunId, reqOrKeyword,
    syncFilters.onlyFailed ? "1" : "0", syncFilters.hideProbes ? "1" : "0",
    sortQuery.sort || "", sortQuery.order || "", runScoped ? "run" : `${page}:${size}`,
  ].join("|");
  const ticket = syncGate.begin(key);
  if (!silent) {
    syncLoading.value = true;
    syncError.value = null;
  }

  try {
    let items = [];
    let resolvedTotal = 0;
    let clientMode = false;

    if (autoCreateRunId) {
      items = await getAutoCreateLogRun(autoCreateRunId, { accountId: syncFilters.accountId || undefined, signal: controller.signal });
      clientMode = true;
    } else if (syncRunId) {
      items = await getRuntimeLogRun(syncRunId, { accountId: syncFilters.accountId || undefined, signal: controller.signal });
      clientMode = true;
    } else {
      const commonOpts = {
        category: "sync", accountId: syncFilters.accountId || undefined,
        query: reqOrKeyword || undefined, ...sortQuery, signal: controller.signal,
      };
      if (size === ALL_PAGE_SIZE && !syncFilters.onlyFailed) {
        items = await getAllRuntimeLogs(commonOpts);
        resolvedTotal = items.length;
      } else {
        const pageRes = syncFilters.onlyFailed
          ? await getWarnAndErrorRuntimeLogsPage(size === ALL_PAGE_SIZE ? { ...commonOpts, all: true } : { ...commonOpts, limit: size, offset: (page - 1) * size })
          : await getRuntimeLogs({ ...commonOpts, limit: size, offset: (page - 1) * size });
        items = Array.isArray(pageRes?.items) ? pageRes.items : [];
        resolvedTotal = Number.isFinite(Number(pageRes?.total)) ? Math.max(0, Number(pageRes.total)) : items.length;
        if (!syncGate.isCurrent(ticket, key)) return;
        if (Number(pageRes?.bufferCapacity) > 0) syncBufferCapacity.value = Number(pageRes.bufferCapacity);
        if (typeof pageRes?.isRingBufferFull === "boolean") syncRingBufferFull.value = pageRes.isRingBufferFull;
      }
    }

    if (!syncGate.isCurrent(ticket, key)) return;

    if (syncFilters.hideProbes) {
      const beforeLen = items.length;
      items = items.filter((item) => !isRoutineProbeRuntimeLog(item));
      if (clientMode || resolvedTotal === beforeLen) resolvedTotal = items.length;
    }

    if (runScoped) {
      if (syncFilters.onlyFailed) items = items.filter((item) => item.level === "error" || item.level === "warn" || item.failedStage);
      if (reqOrKeyword) {
        const needle = reqOrKeyword.toLowerCase();
        items = items.filter((item) => String(item.requestId || "").toLowerCase().includes(needle) || String(item.message || "").toLowerCase().includes(needle));
      }
      resolvedTotal = items.length;
    }

    if (!clientMode && size !== ALL_PAGE_SIZE && resolvedTotal > 0) {
      const lastPage = Math.max(1, Math.ceil(resolvedTotal / size));
      if (page > lastPage) {
        syncPage.value = lastPage;
        void loadSyncLogs({ silent });
        return;
      }
    }

    syncLogs.value = items;
    syncTotal.value = clientMode ? items.length : resolvedTotal;
  } catch (err) {
    if (err?.name !== "AbortError" && syncGate.isCurrent(ticket, key)) syncError.value = err;
  } finally {
    if (syncGate.isCurrent(ticket, key)) {
      syncLoading.value = false;
      syncLoadedOnce.value = true;
    }
    if (syncAbort === controller) syncAbort = null;
  }
}

function syncUrlForSyncTab() {
  const query = { tab: "sync" };
  if (syncFilters.accountId) query.account_id = syncFilters.accountId;
  if (syncFilters.syncRunId.trim()) query.sync_run_id = syncFilters.syncRunId.trim();
  if (syncFilters.autoCreateRunId.trim()) query.auto_create_run_id = syncFilters.autoCreateRunId.trim();
  if (syncFilters.requestId.trim()) query.request_id = syncFilters.requestId.trim();
  if (syncFilters.onlyFailed) query.only_failed = "1";
  void router.replace({ name: "records", query });
}

function handleSyncSortChange(payload = {}) {
  const resolved = resolveSortQuery(payload, RUNTIME_LOGS_SORT_KEYS);
  syncSortBy.value = resolved.sort || "";
  syncSortOrder.value = resolved.sort ? resolved.order : "";
  syncPage.value = 1;
  void loadSyncLogs();
}

function applySyncFilters() {
  syncPage.value = 1;
  syncUrlForSyncTab();
  void loadSyncLogs();
}

function resetSyncFilters() {
  syncFilters.accountId = "";
  syncFilters.syncRunId = "";
  syncFilters.autoCreateRunId = "";
  syncFilters.requestId = "";
  syncFilters.onlyFailed = false;
  syncFilters.hideProbes = true;
  applySyncFilters();
}

function filterBySyncRun(runId) {
  syncFilters.syncRunId = runId;
  syncFilters.autoCreateRunId = "";
  applySyncFilters();
}

function filterByAutoCreateRun(runId) {
  syncFilters.autoCreateRunId = runId;
  syncFilters.syncRunId = "";
  applySyncFilters();
}

function flowKeyFor(log) {
  if (log?.autoCreateRunId) return `auto:${log.autoCreateRunId}`;
  if (log?.syncRunId) return `sync:${log.syncRunId}`;
  return "";
}

async function loadSelectedTimeline() {
  const log = selectedLog.value;
  const key = flowKeyFor(log);
  if (!key || !detailVisible.value) return;
  detailAbort?.abort();
  const controller = new AbortController();
  detailAbort = controller;
  const ticket = detailGate.begin(key);
  detailFlowLoading.value = true;
  detailFlowError.value = null;
  try {
    const flow = log.autoCreateRunId
      ? await getAutoCreateLogRun(log.autoCreateRunId, { accountId: log.accountId, signal: controller.signal })
      : await getRuntimeLogRun(log.syncRunId, { accountId: log.accountId, signal: controller.signal });
    if (detailGate.isCurrent(ticket, flowKeyFor(selectedLog.value)) && detailVisible.value) detailFlowLogs.value = flow;
  } catch (err) {
    if (err?.name !== "AbortError" && detailGate.isCurrent(ticket, flowKeyFor(selectedLog.value)) && detailVisible.value) detailFlowError.value = err;
  } finally {
    if (detailGate.isCurrent(ticket, flowKeyFor(selectedLog.value))) detailFlowLoading.value = false;
  }
}

function openSyncTimeline(row) {
  detailAbort?.abort();
  detailGate.invalidate();
  selectedLog.value = row;
  detailFlowLogs.value = [];
  detailFlowError.value = null;
  const hasFlow = Boolean(flowKeyFor(row));
  detailFlowLoading.value = hasFlow;
  detailVisible.value = true;
  if (hasFlow) void loadSelectedTimeline();
}

let recordsActive = true;
let lastQuery = route.query;
function applyRecordsQuery(nextQuery) {
  const changed = nextQuery !== lastQuery;
  lastQuery = nextQuery;
  activeTab.value = resolveRecordsTab(nextQuery);
  if (activeTab.value !== "sync") return;
  if (changed) {
    syncFilters.accountId = queryStr(nextQuery?.account_id);
    syncFilters.syncRunId = queryStr(nextQuery?.sync_run_id);
    syncFilters.autoCreateRunId = queryStr(nextQuery?.auto_create_run_id);
    syncFilters.requestId = queryStr(nextQuery?.request_id) || queryStr(nextQuery?.query);
    syncFilters.onlyFailed = queryStr(nextQuery?.only_failed) === "1" || queryStr(nextQuery?.level) === "error";
    syncPage.value = 1;
  }
  ensureSyncAccountOptionsLoaded();
  void loadSyncLogs({ silent: !changed && syncLoadedOnce.value });
}

watch(() => route.query, (query) => {
  if (recordsActive && (!route.name || route.name === "records") && query !== lastQuery) applyRecordsQuery(query);
});
onMounted(() => applyRecordsQuery(route.query));
onActivated(() => {
  if (recordsActive) return;
  recordsActive = true;
  applyRecordsQuery(route.query);
});
onDeactivated(() => {
  recordsActive = false;
  syncAbort?.abort();
  syncGate.invalidate();
  syncLoading.value = false;
});

onBeforeUnmount(() => {
  if (accountTimer !== null) clearTimeout(accountTimer);
  syncAbort?.abort();
  detailAbort?.abort();
  syncGate.deactivate();
  detailGate.deactivate();
  accountGate.deactivate();
});
</script>

<style scoped>
.sync-log-filters { display: flex; align-items: center; flex-wrap: wrap; gap: 10px; padding: 12px 16px; border-radius: 16px; }
.sync-filter-select { width: 228px; min-width: 220px; }
.sync-filter-input { width: 196px; }
.sync-failed-toggle { display: inline-flex; align-items: center; gap: 6px; font-size: 12.5px; color: var(--text-secondary); white-space: nowrap; }
.sync-filter-actions { display: inline-flex; align-items: center; gap: 8px; margin-left: auto; }
.sync-count-pill { display: inline-flex; align-items: center; min-width: 76px; justify-content: center; padding: 4px 10px; border-radius: 999px; border: 1px solid var(--border); background: transparent; color: var(--text-secondary); font-size: 12px; font-variant-numeric: tabular-nums; white-space: nowrap; }
.sync-count-pill.is-loading { border-style: dashed; animation: sync-pill-pulse 1.5s ease-in-out infinite; }
@keyframes sync-pill-pulse { 0%, 100% { opacity: 0.92; } 50% { opacity: 0.52; } }
.sync-level-badge { min-width: 56px; justify-content: center; white-space: nowrap; }
.sync-log-table-panel { padding: 12px; }
.sync-run-cell { display: flex; align-items: center; gap: 6px; }
.sync-run-tag { cursor: pointer; white-space: nowrap; }
.sync-msg-cell { display: flex; flex-direction: column; gap: 3px; }
.sync-err-detail { color: var(--el-color-danger); font-size: 11.5px; }
.sync-req-id { font-size: 11.5px; overflow-wrap: anywhere; }
.sync-stage-tag { max-width: 100%; white-space: nowrap; }
.swipe-table-hint { margin: 0; color: var(--text-secondary); font-size: 12px; }
</style>
