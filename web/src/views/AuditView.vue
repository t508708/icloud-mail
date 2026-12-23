<template>
  <section class="page-stack virtual-list-page" aria-labelledby="audit-section-title">
    <SectionHeader v-if="!embedded" id="audit-section-title" class="lg-crystal-bar lg-conic-rim" :title="t('recordsSec.auditTitle')" :description="t('recordsSec.auditSubtitle')">
      <template #actions>
        <el-tooltip :content="t('recordsSec.refreshAuditTip')" placement="bottom">
          <el-button :icon="Refresh" circle :loading="loading" :aria-label="t('recordsSec.refreshAuditTip')" @click="loadAuditLogs()" />
        </el-tooltip>
      </template>
    </SectionHeader>

    <div class="audit-filter-bar list-sticky-toolbar lg-crystal-bar lg-conic-rim" role="search" :aria-label="t('recordsSec.filterAuditAria')">
      <el-input
        v-model="usernameFilter" class="audit-username-input" clearable maxlength="64" :prefix-icon="Search"
        :placeholder="t('recordsSec.searchAuditPlaceholder')" :aria-label="t('recordsSec.searchAuditPlaceholder')"
        @keyup.enter="applyAuditFilters" @clear="applyAuditFilters"
      />
      <el-select v-model="actionFilter" clearable :placeholder="t('recordsSec.allActionsPlaceholder')" :aria-label="t('recordsSec.allActionsPlaceholder')" @change="applyAuditFilters">
        <el-option v-for="opt in actionFilterOptions" :key="opt.value" :label="opt.label" :value="opt.value" />
      </el-select>
      <el-select v-model="resourceFilter" clearable :placeholder="t('recordsSec.allResourcesPlaceholder')" :aria-label="t('recordsSec.allResourcesPlaceholder')" @change="applyAuditFilters">
        <el-option v-for="(label, key) in resourceLabels" :key="key" :label="label" :value="key" />
      </el-select>
      <el-select v-model="resultFilter" clearable :placeholder="t('recordsSec.allResultsPlaceholder')" :aria-label="t('recordsSec.allResultsPlaceholder')" @change="applyAuditFilters">
        <el-option :label="t('recordsSec.resultSucceeded')" value="success" />
        <el-option :label="t('recordsSec.resultPartial')" value="partial" />
        <el-option :label="t('recordsSec.resultDegraded')" value="degraded" />
        <el-option :label="t('recordsSec.resultFailed')" value="failed" />
      </el-select>
      <el-input
        v-model="requestIdFilter" class="audit-request-input" clearable maxlength="128" :prefix-icon="Search"
        :placeholder="t('recordsSec.requestIdPlaceholder')" :aria-label="t('recordsSec.requestIdPlaceholder')"
        @keyup.enter="applyAuditFilters" @clear="clearRequestIdFilter"
      />
      <el-checkbox v-model="hideRoutineNoise" size="small" @change="applyAuditFilters">{{ t("recordsSec.hideRoutineAuditLabel") }}</el-checkbox>
      <el-checkbox v-model="hidePoolApi" size="small" @change="applyAuditFilters">{{ t("recordsSec.hidePoolApiLabel") }}</el-checkbox>
      <el-tag v-if="adminIdFilter" closable effect="plain" type="info" @close="clearAdminIdFilter">
        {{ t("recordsSec.operatorIdTag", { id: adminIdFilter }) }}
      </el-tag>
      <el-button type="primary" :icon="Search" @click="applyAuditFilters">{{ t("recordsSec.queryBtn") }}</el-button>
      <el-button v-if="hasActiveAuditFilters" @click="resetAuditFilters">{{ t("recordsSec.resetFiltersBtn") }}</el-button>
      <SortableColumnHeader label="ID" sort-key="id" :active-sort="sortBy" :active-order="sortOrder" pill @sort-change="handleSortChange" />
      <span v-if="(loading || !hasLoadedOnce) && total <= 0" class="audit-count-pill is-loading" role="status" aria-live="polite">
        {{ t("recordsSec.loadingPill") }}
      </span>
      <span v-else-if="total > 0" class="audit-count-pill" :aria-busy="loading ? 'true' : 'false'">
        {{ t("recordsSec.totalCountPill", { n: formatNumber(total) }) }}<template v-if="loading">{{ t("recordsSec.refreshingSuffix") }}</template>
      </span>
      <el-button v-if="embedded" :icon="Refresh" circle :loading="loading" :aria-label="t('recordsSec.refreshAuditTip')" @click="loadAuditLogs()" />
    </div>

    <div v-if="(loading || !hasLoadedOnce) && logs.length === 0 && !loadError" class="lg-crystal-panel lg-conic-rim loading-panel">
      <el-skeleton :rows="7" animated role="status" aria-live="polite" aria-busy="true" :aria-label="t('recordsSec.loadingAuditAria')" />
    </div>

    <div v-else-if="loadError && logs.length === 0" class="load-failed">
      <RequestAlert :error="loadError" />
      <el-button :icon="Refresh" @click="loadAuditLogs()">{{ t("recordsSec.reloadBtn") }}</el-button>
    </div>

    <EmptyState
      v-else-if="logs.length === 0"
      class="lg-crystal-card lg-conic-rim"
      :title="hasActiveAuditFilters ? t('recordsSec.emptyAuditFiltered') : t('recordsSec.emptyAudit')"
      :description="hasActiveAuditFilters ? t('recordsSec.emptyAuditFilteredHint') : (hideRoutineNoise ? t('recordsSec.emptyAuditRoutineHiddenHint') : '')"
    >
      <el-button v-if="hasActiveAuditFilters" @click="resetAuditFilters">{{ t("recordsSec.resetFiltersBtn") }}</el-button>
    </EmptyState>

    <template v-else>
      <RequestAlert v-if="loadError" :error="loadError" closable @close="loadError = null" />
      <p v-if="isMobileViewport && (pageSize > 100 || pageSize === ALL_PAGE_SIZE)" class="swipe-table-hint">{{ t("common.swipeTableHint") }}</p>

      <div
        v-if="!isMobileViewport || pageSize > 100 || pageSize === ALL_PAGE_SIZE"
        class="data-panel desktop-data-table virtual-list-table"
        :class="{ 'lg-crystal-panel lg-conic-rim': true, 'desktop-data-table--force': pageSize > 100 || pageSize === ALL_PAGE_SIZE }"
        :aria-busy="loading"
      >
        <VirtualDataTable
          :columns="auditColumns" :data="logs" row-key="id" fill-height :row-height="56"
          :loading="loading" :sort-by="sortBy" :sort-order="sortOrder" @row-click="openAuditDetail" @sort-change="handleSortChange"
        >
          <template #cell="{ column, row }">
            <div
              class="audit-row-click-zone"
              :role="column.key === 'action' ? 'button' : undefined"
              :tabindex="column.key === 'action' ? 0 : undefined"
              @click="openAuditDetail(row)"
              @keydown.enter.prevent="openAuditDetail(row)"
            >
              <template v-if="column.key === 'createdAt'">{{ formatTime(row.createdAt, { seconds: true }) }}</template>
              <template v-else-if="column.key === 'username'">
                <span class="audit-operator-cell">
                  <span class="audit-operator-name" :title="row.username || t('recordsSec.systemActor')">{{ row.username || t("recordsSec.systemActor") }}</span>
                  <span v-if="isProbeAuditRow(row)" class="lg-badge lg-badge--info audit-probe-badge">{{ tt("内部探针", "Internal Probe") }}</span>
                </span>
              </template>
              <template v-else-if="column.key === 'action'">
                <strong class="audit-action" :title="actionLabel(row.action)">{{ actionLabel(row.action) }}</strong>
              </template>
              <template v-else-if="column.key === 'resource'">
                <span class="audit-resource" :title="resourceLabel(row.resourceType, row.resourceId, row.action)">
                  {{ resourceLabel(row.resourceType, row.resourceId, row.action) }}
                </span>
              </template>
              <template v-else-if="column.key === 'detail'">
                <span class="audit-detail" :title="sanitizeAuditSummary(summaryText(row) || formatAuditDetail(row.detail, row))">
                  {{ sanitizeAuditSummary(summaryText(row) || formatAuditDetail(row.detail, row)) }}
                </span>
              </template>
              <template v-else-if="column.key === 'result'">
                <span class="lg-badge audit-result" :class="resultMeta(row.result, row).badgeClass">{{ resultMeta(row.result, row).label }}</span>
              </template>
              <template v-else-if="column.key === 'requestId'">
                <code class="audit-request-id">{{ row.requestId || "-" }}</code>
              </template>
            </div>
          </template>
        </VirtualDataTable>
      </div>

      <div v-if="pageSize <= 100 && pageSize > ALL_PAGE_SIZE && isMobileViewport" class="mobile-record-list lg-crystal-tray" :aria-busy="loading">
        <article
          v-for="log in logs" :key="log.id" class="mobile-record lg-crystal-card lg-conic-rim audit-mobile-clickable"
          role="button" tabindex="0" @click="openAuditDetail(log)" @keydown.enter.prevent="openAuditDetail(log)"
        >
          <header class="mobile-record__header">
            <div class="primary-stack">
              <strong :title="actionLabel(log.action)">{{ actionLabel(log.action) }}</strong>
              <small>{{ formatTime(log.createdAt, { seconds: true }) }}</small>
            </div>
            <span class="lg-badge audit-result" :class="resultMeta(log.result, log).badgeClass">{{ resultMeta(log.result, log).label }}</span>
          </header>
          <dl class="mobile-kv-list lg-crystal-subrow">
            <div>
              <dt>{{ t("recordsSec.auditColActor") }}</dt>
              <dd>
                <span>{{ log.username || t("recordsSec.systemActor") }}</span>
                <span v-if="isProbeAuditRow(log)" class="lg-badge lg-badge--info audit-probe-badge">{{ tt("内部探针", "Internal Probe") }}</span>
              </dd>
            </div>
            <div><dt>{{ t("recordsSec.auditColResource") }}</dt><dd>{{ resourceLabel(log.resourceType, log.resourceId, log.action) }}</dd></div>
            <div><dt>{{ t("recordsSec.auditColSummary") }}</dt><dd class="audit-detail" :title="sanitizeAuditSummary(summaryText(log))">{{ sanitizeAuditSummary(summaryText(log)) }}</dd></div>
            <div><dt>{{ t("recordsSec.colRequestId") }}</dt><dd><code class="audit-request-id">{{ log.requestId || "-" }}</code></dd></div>
          </dl>
        </article>
      </div>

      <ListPagination
        :page="currentPage" :page-size="pageSize" :total="total" :loading="loading"
        :aria-label="t('recordsSec.auditPaginationAria')" @change="handlePageChange" @size-change="handlePageSizeChange"
      />
    </template>

    <el-drawer v-model="detailDrawerVisible" class="audit-detail-drawer lg-drawer-surface lg-tier-3 lg-crystal-panel" :title="tt('审计记录详情', 'Audit Record Details')" size="min(560px, 94vw)" append-to-body destroy-on-close>
      <div v-if="selectedAudit" class="audit-drawer-body lg-tabular">
        <dl class="audit-drawer-meta lg-crystal-subrow">
          <div><dt>{{ t("recordsSec.auditColTime") }}</dt><dd>{{ formatTime(selectedAudit.createdAt, { seconds: true }) }}</dd></div>
          <div><dt>{{ t("recordsSec.auditColActor") }}</dt><dd><span>{{ selectedAudit.username || t("recordsSec.systemActor") }}</span><span v-if="isProbeAuditRow(selectedAudit)" class="lg-badge lg-badge--info audit-probe-badge">{{ tt("内部探针", "Internal Probe") }}</span></dd></div>
          <div><dt>{{ t("recordsSec.auditColAction") }}</dt><dd><strong>{{ actionLabel(selectedAudit.action) }}</strong></dd></div>
          <div><dt>{{ t("recordsSec.auditColResource") }}</dt><dd>{{ resourceLabel(selectedAudit.resourceType, selectedAudit.resourceId, selectedAudit.action) }}</dd></div>
          <div><dt>{{ t("recordsSec.auditColResult") }}</dt><dd><span class="lg-badge audit-result" :class="resultMeta(selectedAudit.result, selectedAudit).badgeClass">{{ resultMeta(selectedAudit.result, selectedAudit).label }}</span></dd></div>
          <div><dt>{{ tt("客户端 IP", "Client IP") }}</dt><dd><code>{{ resolveAuditClientIp(selectedAudit) }}</code></dd></div>
          <div class="audit-drawer-meta__wide"><dt>{{ t("recordsSec.colRequestId") }}</dt><dd><code>{{ selectedAudit.requestId || "—" }}</code></dd></div>
        </dl>
        <section class="audit-drawer-section">
          <h4>{{ tt("操作摘要", "Event Summary") }}</h4>
          <p class="audit-drawer-summary lg-crystal-subrow">{{ summaryText(selectedAudit) }}</p>
        </section>
        <section v-if="selectedAuditKvPairs.length" class="audit-drawer-section">
          <h4>{{ tt("结构化摘要明细", "Structured Detail Fields") }}</h4>
          <dl class="audit-drawer-kv lg-crystal-subrow">
            <div v-for="item in selectedAuditKvPairs" :key="item.key"><dt>{{ item.label }}</dt><dd>{{ item.value }}</dd></div>
          </dl>
        </section>
        <details class="audit-detail-raw lg-crystal-subrow">
          <summary>{{ tt("高级诊断", "Advanced Diagnostics") }}</summary>
          <dl class="audit-drawer-kv audit-drawer-kv--raw">
            <div><dt>{{ tt("记录编号", "Record ID") }}</dt><dd><code>{{ selectedAudit.id || "—" }}</code></dd></div>
            <div v-if="selectedAudit.adminId"><dt>{{ tt("操作员编号", "Operator ID") }}</dt><dd><code>{{ selectedAudit.adminId }}</code></dd></div>
            <div><dt>{{ tt("原始动作码", "Action Code") }}</dt><dd><code>{{ selectedAudit.action || "—" }}</code></dd></div>
            <div><dt>{{ tt("资源类型码", "Resource Type") }}</dt><dd><code>{{ selectedAudit.resourceType || "—" }}</code></dd></div>
            <div v-if="selectedAudit.resourceId"><dt>{{ tt("资源标识", "Resource ID") }}</dt><dd><code>{{ selectedAudit.resourceId }}</code></dd></div>
            <div v-if="selectedAudit.detail" class="audit-drawer-meta__wide"><dt>{{ tt("原始明细载荷", "Raw Detail") }}</dt><dd><pre class="audit-raw-pre">{{ selectedAudit.detail }}</pre></dd></div>
          </dl>
        </details>
      </div>
    </el-drawer>
  </section>
</template>

<script setup>
import { Refresh, Search } from "@element-plus/icons-vue";
import { computed, onActivated, onBeforeUnmount, onMounted, ref, shallowRef, watch } from "vue";
import { useRoute, useRouter } from "vue-router";

import { getAllAuditLogs, getAuditLogs } from "../api/admin.js";
import EmptyState from "../components/EmptyState.vue";
import ListPagination from "../components/ListPagination.vue";
import RequestAlert from "../components/RequestAlert.vue";
import SectionHeader from "../components/SectionHeader.vue";
import SortableColumnHeader from "../components/SortableColumnHeader.vue";
import VirtualDataTable from "../components/VirtualDataTable.vue";
import { useI18n } from "../i18n/index.js";
import { createLatestRequestGate } from "../utils/asyncState.js";
import {
  auditActionLabel, formatAuditActionDisplay, formatAuditDetail,
  formatAuditResultDisplay, humanizeCodeToken, isFailedAuditRow, isRoutineAuditEntry,
} from "../utils/audit.js";
import { formatNumber, formatTime } from "../utils/format.js";
import { AUDIT_SORT_KEYS, resolveSortQuery } from "../utils/listSort.js";
import { ALL_PAGE_SIZE, DEFAULT_PAGE_SIZE, normalizePageSize } from "../utils/pagination.js";

defineOptions({ name: "AuditView" });
const props = defineProps({ embedded: { type: Boolean, default: false } });
const { t, tt, isEnglish, pickLocalized } = useI18n();

const resourceLabels = computed(() => ({
  admin: t("recordsSec.resAdmin"), admin_operator: t("recordsSec.resAdminOperator"),
  account: t("recordsSec.resAccount"), account_grant: t("recordsSec.resAccountGrant"),
  alias: t("recordsSec.resAlias"), mail_group: t("recordsSec.resMailGroup"),
  pool: t("recordsSec.resPool"), pool_client: t("recordsSec.resPoolClient"),
  pool_request: t("recordsSec.resPoolRequest"), pool_lease: t("recordsSec.resPoolLease"),
  pool_retirement_operation: t("recordsSec.resPoolRetire"), batch_job: t("recordsSec.resBatchJob"),
  archive: t("recordsSec.resArchive"), unattributed_message: t("recordsSec.resUnattributed"),
  webhook_delivery: t("recordsSec.resWebhook"), challenge: t("recordsSec.resChallenge"),
  trusted_device: t("recordsSec.resTrustedDevice"), key_rotation: t("recordsSec.resKeyRotation"),
  mail_receiver: t("recordsSec.resMailReceiver"),
}));

const RESULT_TONE_BY_KEY = {
  success: "success", succeeded: "success", ok: "success", approve: "success", approved: "success",
  healthy: "success", authenticated: "success", ready: "success",
  partial: "warning", degraded: "warning", disabled: "warning", review: "warning",
  quarantined: "warning", verification_required: "warning",
  failed: "danger", failure: "danger", error: "danger", denied: "danger", deny: "danger", manual_required: "danger",
};

const pageSize = ref(DEFAULT_PAGE_SIZE);
const isMobileViewport = ref(
  typeof window !== "undefined" && typeof window.matchMedia === "function"
    ? window.matchMedia('(max-width: 960px)').matches
    : false,
);
let viewportMediaQuery = null;
function handleViewportChange(event) { isMobileViewport.value = Boolean(event?.matches); }
const route = useRoute();
const router = useRouter();

const auditColumns = computed(() => [
  { key: "createdAt", title: t("recordsSec.auditColTime"), width: 164, minWidth: 152, flexGrow: 1, sortableKey: "created_at" },
  { key: "username", title: t("recordsSec.auditColActor"), width: 190, minWidth: 170, flexGrow: 1.2, sortableKey: "username" },
  { key: "action", title: t("recordsSec.auditColAction"), width: 168, minWidth: 150, flexGrow: 1.1, sortableKey: "action" },
  { key: "resource", title: t("recordsSec.auditColResource"), width: 158, minWidth: 150, flexGrow: 1 },
  { key: "detail", title: t("recordsSec.auditColSummary"), width: 210, minWidth: 156, flexGrow: 1.9 },
  { key: "result", title: t("recordsSec.auditColResult"), width: 102, minWidth: 92, sortableKey: "result" },
  { key: "requestId", title: t("recordsSec.colRequestId"), width: 156, minWidth: 132, flexGrow: 1 },
]);

const actionFilterOptions = computed(() => [
  { label: t("recordsSec.actLogin"), value: "login" }, { label: t("recordsSec.actLogout"), value: "logout" },
  { label: t("recordsSec.actCreateAccount"), value: "create@account" }, { label: t("recordsSec.actUpdateAccount"), value: "update@account" },
  { label: t("recordsSec.actDeleteAccount"), value: "delete@account" }, { label: t("recordsSec.actCreateAlias"), value: "create@alias" },
  { label: t("recordsSec.actCreateAliasManual"), value: "alias_create_manual" }, { label: t("recordsSec.actAutoCreateSet"), value: "alias_auto_create_set" },
  { label: t("recordsSec.actDeleteAlias"), value: "delete@alias" }, { label: t("recordsSec.actChallengeSubmit"), value: "challenge_submit" },
  { label: t("recordsSec.actChallengeApprove"), value: "challenge_approve" }, { label: t("recordsSec.actChallengeDeny"), value: "challenge_deny" },
  { label: t("recordsSec.actPoolClaim"), value: "pool_claim" }, { label: t("recordsSec.actPoolCommit"), value: "pool_commit" },
  { label: t("recordsSec.actPoolRelease"), value: "pool_release" }, { label: t("recordsSec.actKeyRotationStart"), value: "key_rotation_start" },
]);

function parseCompositeActionFilter(rawAction, rawResource) {
  const act = String(rawAction || "").trim(), res = String(rawResource || "").trim();
  if (!act.includes("@")) return { action: act, resourceType: res, conflict: false };
  const [baseAction, impliedResource] = act.split("@");
  if (res && impliedResource && res !== impliedResource) return { action: baseAction, resourceType: res, conflict: true };
  return { action: baseAction, resourceType: res || impliedResource || "", conflict: false };
}

const logs = shallowRef([]), currentPage = ref(1), total = ref(0), sortBy = ref(""), sortOrder = ref("");
const actionFilter = ref(""), resourceFilter = ref(""), resultFilter = ref("");
// #14: Enabled by default so routine logins & health probes never flood page 1-2
const hideRoutineNoise = ref(true), hidePoolApi = ref(false);
const usernameFilter = ref(typeof route.query?.username === "string" ? route.query.username.trim() : "");
const adminIdFilter = ref(typeof route.query?.admin_id === "string" ? route.query.admin_id.trim() : "");
const requestIdFilter = ref(typeof route.query?.request_id === "string" ? route.query.request_id.trim() : "");
const hasActiveAuditFilters = computed(() =>
  Boolean(actionFilter.value || resourceFilter.value || resultFilter.value || !hideRoutineNoise.value || hidePoolApi.value || usernameFilter.value.trim() || adminIdFilter.value || requestIdFilter.value.trim()),
);
const loading = ref(false), hasLoadedOnce = ref(false), loadError = ref(null);
const loadGate = createLatestRequestGate();
let listAbortController = null, viewActive = true;

function currentFilterKey() {
  return `${actionFilter.value}\u0000${resourceFilter.value}\u0000${resultFilter.value}\u0000${hideRoutineNoise.value ? "1" : "0"}\u0000${hidePoolApi.value ? "1" : "0"}\u0000${usernameFilter.value.trim()}\u0000${adminIdFilter.value}\u0000${requestIdFilter.value.trim()}\u0000${sortBy.value}\u0000${sortOrder.value}`;
}

function handleSortChange(payload = {}) {
  const resolved = resolveSortQuery(payload, AUDIT_SORT_KEYS);
  const nextSort = resolved.sort || "";
  const nextOrder = nextSort ? resolved.order : "";
  if (nextSort === sortBy.value && nextOrder === sortOrder.value && currentPage.value === 1) return;
  sortBy.value = nextSort;
  sortOrder.value = nextOrder;
  currentPage.value = 1;
  loadError.value = null;
  void loadAuditLogs();
}

function replaceAuditRouteQuery(nextQuery) {
  if (props.embedded || route.name === "records") {
    void router.replace({ name: "records", query: { ...nextQuery, tab: "audit" } });
    return;
  }
  void router.replace({ name: "audit", query: nextQuery });
}

function applyAuditFilters() {
  const trimmedReq = requestIdFilter.value.trim();
  const currentReq = typeof route.query?.request_id === "string" ? route.query.request_id.trim() : "";
  if (trimmedReq !== currentReq) {
    const query = { ...route.query };
    if (trimmedReq) query.request_id = trimmedReq;
    else delete query.request_id;
    replaceAuditRouteQuery(query);
  }
  currentPage.value = 1;
  logs.value = [];
  total.value = 0;
  void loadAuditLogs();
}

function clearRequestIdFilter() {
  requestIdFilter.value = "";
  const query = { ...route.query };
  delete query.request_id;
  replaceAuditRouteQuery(query);
  applyAuditFilters();
}

function clearAdminIdFilter() {
  adminIdFilter.value = "";
  const query = { ...route.query };
  delete query.admin_id;
  replaceAuditRouteQuery(query);
  applyAuditFilters();
}

function resetAuditFilters() {
  actionFilter.value = "";
  resourceFilter.value = "";
  resultFilter.value = "";
  hideRoutineNoise.value = true;
  hidePoolApi.value = false;
  usernameFilter.value = "";
  adminIdFilter.value = "";
  requestIdFilter.value = "";
  if (route.query?.admin_id || route.query?.username || route.query?.request_id) {
    const query = { ...route.query };
    delete query.admin_id;
    delete query.username;
    delete query.request_id;
    replaceAuditRouteQuery(query);
  }
  applyAuditFilters();
}

watch(
  () => [route.query?.admin_id, route.query?.username, route.query?.request_id],
  ([nextAdminId, nextUsername, nextRequestId]) => {
    const normalizedId = typeof nextAdminId === "string" ? nextAdminId.trim() : "";
    const normalizedName = typeof nextUsername === "string" ? nextUsername.trim() : "";
    const normalizedReqId = typeof nextRequestId === "string" ? nextRequestId.trim() : "";
    if (
      normalizedId !== adminIdFilter.value ||
      normalizedName !== usernameFilter.value ||
      normalizedReqId !== requestIdFilter.value.trim()
    ) {
      adminIdFilter.value = normalizedId;
      usernameFilter.value = normalizedName;
      requestIdFilter.value = normalizedReqId;
      applyAuditFilters();
    }
  },
);

const AUDIT_SNAKE_LABELS = {
  auth_login: ["管理员登录", "Admin Sign-In"], auth_logout: ["退出登录", "Admin Sign-Out"], account_sync: ["同步主号", "Account Sync"],
  account_doctor: ["设备诊断", "Device Diagnosis"], account_create: ["创建主号", "Create Account"], account_update: ["更新主号", "Update Account"],
  account_delete: ["删除主号", "Delete Account"], account_grant: ["主号授权", "Account Grant"], alias_create: ["创建隐私邮箱", "Create Alias"],
  alias_delete: ["删除隐私邮箱", "Delete Alias"], alias_update: ["更新隐私邮箱", "Update Alias"], alias_reveal: ["查看邮箱凭据", "Reveal Alias Credentials"],
  alias_create_manual: ["手动创建邮箱", "Manual Alias Creation"], alias_auto_create_set: ["配置自动补池", "Configure Auto-Replenish"], pool_lease: ["号码池租约", "Pool Lease"],
  pool_claim: ["申领池邮箱", "Pool Claim"], pool_commit: ["确认池分配", "Pool Commit"], pool_release: ["释放池租约", "Pool Release"],
  pool_retire: ["退役池成员", "Pool Retire"], pool_client: ["接入客户端", "Pool Client"], pool_request: ["配额请求", "Pool Request"],
  pool_retirement_operation: ["池退役操作", "Pool Retirement"], challenge_submit: ["提交验证码", "Submit Verification Code"], challenge_approve: ["批准登录验证", "Approve Verification"],
  challenge_deny: ["拒绝登录验证", "Deny Verification"], trusted_device: ["受信任设备", "Trusted Device"], local_virtual_device: ["本机虚拟设备", "Local Virtual Device"],
  external_device: ["外部苹果设备", "External Apple Device"], aps_approval: ["推送登录审批", "Push Sign-In Approval"], circle_pairing: ["安全圈配对", "Security Circle Pairing"],
  device_onboard: ["设备接入", "Device Onboarding"], native_login: ["原生登录", "Native Sign-In"], account_web: ["网页账户会话", "Account Web Session"],
  icloud_web: ["iCloud 网页会话", "iCloud Web Session"], store_login: ["商店登录", "Store Sign-In"], key_rotation: ["密钥轮换", "Key Rotation"],
  key_rotation_start: ["启动密钥轮换", "Start Key Rotation"], key_reencrypt: ["凭据重加密", "Credential Re-encryption"], batch_job: ["批量任务", "Batch Job"],
  mail_group: ["邮件分组", "Mail Group"], mail_receiver: ["收件节点", "Mail Receiver"], unattributed_message: ["待归属邮件", "Unattributed Mail"],
  webhook_delivery: ["Webhook 投递", "Webhook Delivery"], admin_operator: ["后台操作员", "Admin Operator"], verification_required: ["需二次验证", "Verification Required"],
  manual_required: ["需人工处理", "Manual Action Required"], partial_failed: ["部分失败", "Partially Failed"], dead_letter: ["死信待重试", "Dead Letter"],
  retry_wait: ["等待重试", "Awaiting Retry"], configured_key: ["已配置主密钥", "Configured Key"],
};

function sanitizeAuditSummary(rawText) {
  const input = String(rawText ?? "").trim();
  if (!input) return "";
  const emails = [];
  const masked = input.replace(/[A-Za-z0-9._%+-]+@[A-Za-z0-9.-]+\.[A-Za-z]{2,}/g, (email) => {
    const idx = emails.push(email) - 1;
    return `\uE000EMAIL${idx}\uE001`;
  });
  const cleaned = masked
    .replace(/\bclaim_[A-Za-z0-9_-]{3,}\b/gi, () => tt("已认领会话", "Claimed Session"))
    .replace(/\bk(\d{4})q([1-4])\b/gi, (_, y, q) => tt(`${y} Q${q} 轮换密钥`, `${y} Q${q} Rotation Key`))
    .replace(/\b[a-z][a-z0-9]*(?:_[a-z0-9]+)+\b/gi, (tok) => {
      const low = tok.toLowerCase();
      if (AUDIT_SNAKE_LABELS[low]) return tt(AUDIT_SNAKE_LABELS[low][0], AUDIT_SNAKE_LABELS[low][1]);
      const dict = resourceLabels.value;
      if (Object.hasOwn(dict, low) && !dict[low].includes("_")) return dict[low];
      const humanized = humanizeCodeToken(low, isEnglish.value);
      return humanized && !humanized.includes("_") ? humanized : low.replaceAll("_", " ");
    });
  return cleaned.replace(/\uE000EMAIL(\d+)\uE001/g, (_, idx) => emails[Number(idx)] || "");
}

// #24: Never expose raw snake_case action codes in table rows or titles
function actionLabel(action) {
  const raw = String(action || "").trim().toLowerCase();
  if (AUDIT_SNAKE_LABELS[raw]) return tt(AUDIT_SNAKE_LABELS[raw][0], AUDIT_SNAKE_LABELS[raw][1]);
  const mapped = auditActionLabel(action);
  const resolved = !mapped || /[_.:/-]/.test(mapped) ? formatAuditActionDisplay(action) : mapped;
  return sanitizeAuditSummary(resolved);
}

function resourceLabel(type, id, action = "") {
  const normalizedId = id == null ? "" : String(id).trim();
  const hasRealId = Boolean(normalizedId && normalizedId !== "0");
  const dict = resourceLabels.value;
  if (String(action || "").startsWith("key_rotation_") && (!type || type === "account") && !hasRealId) {
    return dict.key_rotation;
  }
  const lowType = String(type || "").trim().toLowerCase();
  const typeLabel = Object.hasOwn(dict, type)
    ? dict[type]
    : AUDIT_SNAKE_LABELS[lowType]
      ? tt(AUDIT_SNAKE_LABELS[lowType][0], AUDIT_SNAKE_LABELS[lowType][1])
      : type ? sanitizeAuditSummary(humanizeCodeToken(type, isEnglish.value)) : t("recordsSec.systemActor");
  if (normalizedId.toLowerCase() === "batch") return t("recordsSec.batchResourceSuffix", { label: typeLabel });
  const cleanId = hasRealId ? sanitizeAuditSummary(normalizedId) : "";
  return hasRealId ? `${typeLabel} #${cleanId}` : typeLabel;
}

function summaryText(row) {
  const localizedSummary = String(pickLocalized(row, "summary") || "").trim();
  const fallbackSummary = () => `${actionLabel(row?.action)} · ${resourceLabel(row?.resourceType, row?.resourceId, row?.action)}`;
  if (localizedSummary) {
    if (isEnglish.value && /[\u4e00-\u9fff]/.test(localizedSummary) && !row?.summary_en) {
      const detailFallback = formatAuditDetail(row?.detail, row);
      if (detailFallback && detailFallback !== "-" && !/[\u4e00-\u9fff]/.test(detailFallback)) return sanitizeAuditSummary(detailFallback);
      return sanitizeAuditSummary(fallbackSummary());
    }
    return sanitizeAuditSummary(localizedSummary);
  }
  const detailText = formatAuditDetail(row?.detail, row);
  if (detailText && detailText !== "-") {
    if (isEnglish.value && /[\u4e00-\u9fff]/.test(detailText)) return sanitizeAuditSummary(fallbackSummary());
    return sanitizeAuditSummary(detailText);
  }
  return sanitizeAuditSummary(fallbackSummary());
}

function isProbeAuditRow(row) {
  if (row?.isProbe || row?.is_probe) return true;
  const user = String(row?.username || "").toLowerCase();
  const detail = String(row?.detail || "").toLowerCase();
  return user.includes("probe_") || detail.includes("probe_recovery_user");
}

function shouldHideRoutineAuditRow(row) {
  if (isProbeAuditRow(row)) return true;
  if (actionFilter.value === "login" || actionFilter.value === "logout") return false;
  return isRoutineAuditEntry(row);
}

function resultBadgeClass(type) {
  if (type === "success") return "lg-badge--ok";
  if (type === "warning") return "lg-badge--warn";
  if (type === "danger") return "lg-badge--err";
  return "lg-badge--info";
}

function resultMeta(result, row = null) {
  const key = String(result ?? "").trim().toLowerCase();
  const label = formatAuditResultDisplay(result, row);
  const type = RESULT_TONE_BY_KEY[key] || (isFailedAuditRow(row) ? "danger" : "success");
  return { label, type, badgeClass: resultBadgeClass(type) };
}

const detailDrawerVisible = ref(false);
const selectedAudit = shallowRef(null);
function openAuditDetail(row) {
  if (!row || typeof row !== "object") return;
  selectedAudit.value = row;
  detailDrawerVisible.value = true;
}

const AUDIT_DETAIL_FIELD_LABELS = {
  ip: ["客户端 IP", "Client IP"], client_ip: ["客户端 IP", "Client IP"], remote_ip: ["远端地址", "Remote IP"], remote_addr: ["远端地址", "Remote Address"],
  account_id: ["主号编号", "Account ID"], account_email: ["主号邮箱", "Account Email"], apple_id: ["Apple 账号", "Apple ID"], email: ["邮箱地址", "Email"],
  alias_id: ["别名编号", "Alias ID"], alias_email: ["隐私邮箱", "Alias Email"], alias: ["隐私邮箱", "Alias Email"], address: ["邮箱地址", "Email Address"],
  client_id: ["接入客户端", "Client ID"], lease_id: ["租约编号", "Lease ID"], request_id: ["请求编号", "Request ID"], challenge_id: ["验证编号", "Challenge ID"],
  job_id: ["任务编号", "Task ID"], batch_id: ["批次编号", "Batch ID"], admin_id: ["操作员编号", "Operator ID"], username: ["操作员", "Operator"],
  target_key_id: ["目标密钥", "Target Key"], active_key_id: ["当前密钥", "Active Key"], key_id: ["密钥标识", "Key Label"],
  count: ["处理数量", "Count"], total: ["总计条目", "Total"], requested: ["请求数量", "Requested"], processed: ["已处理数", "Processed"],
  deleted: ["已删除数", "Deleted"], failed: ["失败数量", "Failed"], status: ["当前状态", "Status"], state: ["状态", "State"],
  result: ["执行结果", "Result"], reason: ["原因说明", "Reason"], mode: ["运行模式", "Mode"], method: ["验证方式", "Method"],
  purpose: ["业务用途", "Purpose"], channel: ["通道类型", "Channel"], age_seconds: ["会话存活时长", "Session Age"],
  authenticated: ["认证状态", "Authentication Status"], expires: ["过期时间", "Expires At"], expires_at: ["过期时间", "Expires At"],
  next_renew: ["下次续期时间", "Next Renewal"], next_renew_at: ["下次续期时间", "Next Renewal"], keepalive: ["保活状态", "Keepalive"],
  elapsed_ms: ["处理耗时", "Elapsed"], latency_ms: ["响应耗时", "Latency"], status_code: ["响应状态码", "Status Code"],
};

function normalizeAuditFieldKey(rawK) {
  return String(rawK || "").trim().replace(/([a-z0-9])([A-Z])/g, "$1_$2").replace(/[\s.-]+/g, "_").toLowerCase();
}
function humanizeAuditFieldKey(rawK) {
  const norm = normalizeAuditFieldKey(rawK);
  const hit = AUDIT_DETAIL_FIELD_LABELS[norm];
  if (hit) return tt(hit[0], hit[1]);
  if (AUDIT_SNAKE_LABELS[norm]) return tt(AUDIT_SNAKE_LABELS[norm][0], AUDIT_SNAKE_LABELS[norm][1]);
  const fallback = humanizeCodeToken(norm, isEnglish.value);
  return !isEnglish.value && /^[A-Za-z\s]+$/.test(fallback) ? `扩展字段（${norm}）` : fallback;
}
function formatAuditFieldVal(normKey, rawV) {
  const str = String(rawV ?? "").trim().replace(/^['"]|['"]$/g, "");
  if (!str) return "—";
  const low = str.toLowerCase();
  if (low === "true" || low === "false") {
    const b = low === "true";
    if (normKey === "authenticated") return b ? tt("已认证", "Authenticated") : tt("未认证", "Unauthenticated");
    return b ? tt("是", "Yes") : tt("否", "No");
  }
  if ((normKey.endsWith("_at") || normKey === "expires" || normKey === "next_renew") && /^\d{4}-\d{2}-\d{2}[T\s]/.test(str)) {
    return formatTime(str, { seconds: true });
  }
  if (normKey === "age_seconds" && /^\d+$/.test(str)) return tt(`${str} 秒`, `${str}s`);
  return sanitizeAuditSummary(str);
}
function extractRawAuditMap(row) {
  if (!row) return {};
  const map = {};
  if (row.reason) map.reason = row.reason;
  const raw = String(row.detail || "").trim();
  if (!raw || raw.toLowerCase() === "[redacted]") return map;
  if (raw.startsWith("{") && raw.endsWith("}")) {
    try {
      const parsed = JSON.parse(raw);
      if (parsed && typeof parsed === "object" && !Array.isArray(parsed)) Object.assign(map, parsed);
      return map;
    } catch { /* fallthrough */ }
  }
  for (const [, k, v] of raw.matchAll(/([A-Za-z][A-Za-z0-9_.-]*)\s*=\s*("[^"]*"|'[^']*'|[^\s,;|]+)/g)) {
    map[k] = v.replace(/^['"]|['"]$/g, "");
  }
  return map;
}
function resolveAuditClientIp(row) {
  const direct = row?.ip || row?.clientIp || row?.client_ip || row?.remoteIp || row?.remote_ip || "";
  if (direct) return String(direct).trim();
  const map = extractRawAuditMap(row);
  return map.ip || map.client_ip || map.clientIp || map.remote_ip || map.remote_addr || "—";
}
const selectedAuditKvPairs = computed(() => {
  const map = extractRawAuditMap(selectedAudit.value);
  return Object.entries(map)
    .filter(([, v]) => v !== null && v !== undefined && String(v).trim() !== "")
    .map(([k, v], i) => {
      const norm = normalizeAuditFieldKey(k);
      return { key: `${norm}-${i}`, label: humanizeAuditFieldKey(k), value: formatAuditFieldVal(norm, v) };
    });
});

async function loadAuditLogs({ silent = false } = {}) {
  const page = currentPage.value;
  const selectedPageSize = pageSize.value;
  const requestKey = `${currentFilterKey()}\u0000${page}\u0000${selectedPageSize}`;
  const ticket = loadGate.begin(requestKey);
  listAbortController?.abort();
  const abortController = new AbortController();
  listAbortController = abortController;
  if (!silent) {
    loading.value = true;
    loadError.value = null;
  }
  try {
    const parsedFilter = parseCompositeActionFilter(actionFilter.value, resourceFilter.value);
    if (parsedFilter.conflict) {
      logs.value = [];
      total.value = 0;
      hasLoadedOnce.value = true;
      return;
    }
    const filterOpts = {
      action: parsedFilter.action,
      resourceType: parsedFilter.resourceType,
      result: resultFilter.value,
      adminId: adminIdFilter.value,
      username: usernameFilter.value.trim(),
      excludePoolApi: hidePoolApi.value,
      excludeRoutine: hideRoutineNoise.value,
      ...resolveSortQuery({ sort: sortBy.value, order: sortOrder.value }, AUDIT_SORT_KEYS),
      signal: abortController.signal,
    };
    const reqNeedle = requestIdFilter.value.trim().toLowerCase();
    const clientFilteredMode = Boolean(reqNeedle);
    const result = selectedPageSize === ALL_PAGE_SIZE || clientFilteredMode
      ? { items: await getAllAuditLogs({ ...filterOpts, requestId: requestIdFilter.value.trim() }) }
      : await getAuditLogs({
          limit: selectedPageSize,
          offset: (page - 1) * selectedPageSize,
          requestId: requestIdFilter.value.trim(),
          ...filterOpts,
        });
    if (!viewActive || !loadGate.isCurrent(ticket, `${currentFilterKey()}\u0000${currentPage.value}\u0000${pageSize.value}`)) return;
    const rawItems = Array.isArray(result?.items) ? result.items : [];
    const filteredItems = rawItems.filter((item) => {
      if (reqNeedle && !String(item?.requestId || "").toLowerCase().includes(reqNeedle)) return false;
      if (hideRoutineNoise.value && shouldHideRoutineAuditRow(item)) return false;
      return true;
    });
    const nextTotal = clientFilteredMode ? filteredItems.length : Math.max(0, Number(result?.total) || 0);
    const allItems = selectedPageSize === ALL_PAGE_SIZE;
    const nextItems = clientFilteredMode && !allItems
      ? filteredItems.slice((page - 1) * selectedPageSize, page * selectedPageSize)
      : filteredItems;
    const resolvedTotal = allItems ? nextItems.length : nextTotal;
    const lastPage = allItems ? 1 : Math.max(1, Math.ceil(resolvedTotal / selectedPageSize));
    if (!allItems && page > lastPage) {
      currentPage.value = lastPage;
      logs.value = [];
      total.value = resolvedTotal;
      void loadAuditLogs();
      return;
    }
    logs.value = nextItems;
    total.value = resolvedTotal;
    hasLoadedOnce.value = true;
  } catch (error) {
    if (error?.name !== "AbortError" && viewActive && loadGate.isCurrent(ticket, `${currentFilterKey()}\u0000${currentPage.value}\u0000${pageSize.value}`)) {
      loadError.value = error;
      hasLoadedOnce.value = true;
    }
  } finally {
    if (listAbortController === abortController && loadGate.isCurrent(ticket, `${currentFilterKey()}\u0000${currentPage.value}\u0000${pageSize.value}`)) {
      loading.value = false;
      hasLoadedOnce.value = true;
    }
    if (listAbortController === abortController) listAbortController = null;
  }
}

function handlePageChange(page) {
  if (pageSize.value === ALL_PAGE_SIZE) return;
  const nextPage = Math.max(1, Number(page) || 1);
  if (nextPage === currentPage.value) return;
  currentPage.value = nextPage;
  logs.value = [];
  loadError.value = null;
  void loadAuditLogs();
}

function handlePageSizeChange(value) {
  const nextPageSize = normalizePageSize(value);
  if (nextPageSize === pageSize.value) return;
  pageSize.value = nextPageSize;
  currentPage.value = 1;
  logs.value = [];
  total.value = 0;
  loadError.value = null;
  loadGate.invalidate();
  void loadAuditLogs();
}

onMounted(() => {
  if (typeof window !== "undefined" && typeof window.matchMedia === "function") {
    viewportMediaQuery = window.matchMedia('(max-width: 960px)');
    isMobileViewport.value = viewportMediaQuery.matches;
    viewportMediaQuery.addEventListener?.("change", handleViewportChange);
  }
  void loadAuditLogs();
});

onActivated(() => {
  if (hasLoadedOnce.value) void loadAuditLogs({ silent: true });
});

onBeforeUnmount(() => {
  viewActive = false;
  viewportMediaQuery?.removeEventListener?.("change", handleViewportChange);
  viewportMediaQuery = null;
  loadGate.deactivate();
  listAbortController?.abort();
});
</script>

<style scoped>
.audit-action { color: var(--el-text-color-primary); font-weight: 600; }
.audit-action, .audit-resource { display: inline-block; max-width: 100%; line-height: 1.35; white-space: normal; word-break: break-word; overflow-wrap: anywhere; }
.audit-result { min-width: 64px; justify-content: center; white-space: nowrap; }
.audit-operator-cell { display: inline-flex; align-items: center; gap: 6px; max-width: 100%; min-width: 0; }
.audit-operator-name { min-width: 0; overflow: hidden; text-overflow: ellipsis; white-space: nowrap; }
.audit-probe-badge { flex-shrink: 0; font-size: 11px; padding: 1px 6px; white-space: nowrap; }
.audit-count-pill { margin-left: auto; display: inline-flex; align-items: center; min-width: 76px; justify-content: center; padding: 4px 10px; border-radius: 999px; border: 1px solid var(--border); background: transparent; color: var(--text-secondary); font-size: 12px; font-variant-numeric: tabular-nums; white-space: nowrap; }
.audit-count-pill.is-loading { border-style: dashed; animation: audit-pill-pulse 1.5s ease-in-out infinite; }
@keyframes audit-pill-pulse { 0%, 100% { opacity: 0.92; } 50% { opacity: 0.52; } }
.audit-request-id { overflow-wrap: anywhere; }
.audit-filter-bar { display: flex; align-items: center; flex-wrap: wrap; gap: 10px; padding: 12px 16px; border-radius: 16px; }
.audit-filter-bar .el-select { width: 180px; min-width: 160px; }
.audit-username-input, .audit-request-input { width: 204px; }
.audit-detail { color: var(--el-text-color-regular); font-size: 12px; overflow: hidden; text-overflow: ellipsis; white-space: nowrap; display: inline-block; max-width: 100%; }
.swipe-table-hint { margin: 0; color: var(--text-secondary); font-size: 12px; }
.audit-row-click-zone { display: flex; align-items: center; width: 100%; height: 100%; min-width: 0; cursor: pointer; }
.audit-row-click-zone:hover .audit-action, .audit-mobile-clickable:hover .primary-stack strong { color: var(--primary); }
.audit-mobile-clickable, :deep(.el-table-v2__row), :deep(.virtual-data-table__cell) { cursor: pointer; }
.audit-drawer-body { position: relative; z-index: 4; isolation: isolate; display: flex; flex-direction: column; gap: 14px; }
.audit-drawer-meta, .audit-drawer-kv { margin: 0; padding: 12px 14px; border-radius: 12px; display: grid; grid-template-columns: repeat(2, minmax(0, 1fr)); gap: 10px 14px; }
.audit-drawer-meta > div, .audit-drawer-kv > div { display: flex; flex-direction: column; gap: 3px; min-width: 0; }
.audit-drawer-meta__wide { grid-column: 1 / -1; }
.audit-drawer-meta dt, .audit-drawer-kv dt { font-size: 11.5px; color: var(--text-secondary); }
.audit-drawer-meta dd, .audit-drawer-kv dd { margin: 0; font-size: 13px; color: var(--text); word-break: break-word; overflow-wrap: anywhere; display: flex; align-items: center; flex-wrap: wrap; gap: 6px; }
.audit-drawer-section { display: flex; flex-direction: column; gap: 6px; }
.audit-drawer-section h4 { margin: 0; font-size: 13px; font-weight: 650; color: var(--text-secondary); }
.audit-drawer-summary { margin: 0; padding: 11px 14px; border-radius: 12px; font-size: 13px; line-height: 1.5; word-break: break-word; }
.audit-detail-raw { padding: 10px 14px; border-radius: 12px; }
.audit-detail-raw summary { cursor: pointer; font-size: 12.5px; font-weight: 600; color: var(--text-secondary); }
.audit-drawer-kv--raw { padding: 10px 0 0; }
.audit-raw-pre { position: relative; z-index: 4; margin: 0; white-space: pre-wrap; word-break: break-all; font-size: 11.5px; color: var(--text-secondary); }
:global(html body .el-drawer.audit-detail-drawer::before) { z-index: 1 !important; pointer-events: none !important; }
:global(html body .el-drawer.audit-detail-drawer .el-drawer__header) { position: relative; z-index: 4; isolation: isolate; margin-bottom: 0; background: transparent !important; border-bottom: 1px solid var(--border); }
:global(html body .el-drawer.audit-detail-drawer .el-drawer__body) { position: relative; z-index: 4; isolation: isolate; background: transparent !important; }
</style>
