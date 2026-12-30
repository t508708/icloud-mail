<template>
  <div class="pool-tab-panel">
    <div class="pool-toolbar lg-crystal-bar lg-conic-rim">
      <el-input
        :model-value="projectName"
        :placeholder="t('poolSec.clients.projectNamePlaceholder', {}, '项目名称，如 ChatGPT / DeepSeek')"
        maxlength="80"
        @update:model-value="emit('update:projectName', $event)"
      />
      <el-select
        :model-value="projectMode"
        class="pool-mode-select"
        teleported
        popper-class="pool-lease-filter-popper"
        @update:model-value="emit('update:projectMode', $event)"
      >
        <el-option value="shared" :label="t('poolSec.clients.modeSharedOption', {}, '共用模式（跨项目并发）')" />
        <el-option value="exclusive" :label="t('poolSec.clients.modeExclusiveOption', {}, '独占模式（买断独享）')" />
      </el-select>
      <el-button type="primary" :loading="busy" @click="emit('create-client')">
        {{ t("poolSec.clients.createKeyBtn", {}, "创建项目 Key") }}
      </el-button>
      <el-button @click="emit('open-create-rule')">{{ t("poolSec.clients.presetCreateBtn", {}, "按预设新建…") }}</el-button>
    </div>

    <p class="pool-hint">
      {{ t("poolSec.clients.topHint") }}
    </p>

    <slot name="commercial-bar" />

    <div class="pool-filter-bar list-sticky-toolbar lg-crystal-bar lg-conic-rim" role="search" :aria-label="t('poolSec.clients.filterRegionAria', {}, '筛选项目列表')">
      <el-input
        :model-value="filterKeyword"
        clearable
        maxlength="80"
        :placeholder="t('poolSec.clients.filterPlaceholder', {}, '按项目名或 ID 筛选…')"
        :aria-label="t('poolSec.clients.filterAria', {}, '按项目名称或 client_id 筛选')"
        @update:model-value="emit('update:filterKeyword', $event)"
        @clear="clearClientFilter"
      />
      <template v-if="normalizedFilter">
        <span class="pool-filter-count pool-tabular">
          <template v-if="isInitialLoading">{{ t("poolSec.table.loading", {}, "加载中…") }}</template>
          <template v-else>{{ t("poolSec.clients.filterCount", { matched: filteredClients.length, total: clients.length }) }}</template>
        </span>
        <el-button link type="primary" @click="clearClientFilter">
          {{ t("poolSec.clients.showAllBtn", {}, "查看全部") }}
        </el-button>
      </template>
      <div class="list-sort-bar pool-filter-bar__sort" role="group" :aria-label="t('poolSec.clients.sortGroupAria', {}, '项目排序')">
        <span class="list-sort-bar__label">{{ t("poolSec.clients.sortLabel", {}, "排序：") }}</span>
        <SortableColumnHeader
          :label="t('poolSec.clients.sortId', {}, 'ID')"
          sort-key="id"
          :sort-by="sortBy"
          :sort-order="sortOrder"
          pill
          @sort-change="emit('sort-change', $event)"
        />
        <SortableColumnHeader
          :label="t('poolSec.clients.sortRpm', {}, '限流 RPM')"
          sort-key="rate_limit_rpm"
          :sort-by="sortBy"
          :sort-order="sortOrder"
          pill
          @sort-change="emit('sort-change', $event)"
        />
        <SortableColumnHeader
          :label="t('poolSec.clients.sortMaxLeases', {}, '最大租约')"
          sort-key="max_active_leases"
          :sort-by="sortBy"
          :sort-order="sortOrder"
          pill
          @sort-change="emit('sort-change', $event)"
        />
      </div>
    </div>

    <div
      v-if="canViewUsage && (usageSummaryLoaded || clients.length > 0)"
      class="pool-overview-panel lg-crystal-bar lg-conic-rim"
      role="region"
      :aria-label="t('poolSec.clients.overviewRegionAria')"
    >
      <div class="pool-overview-kpis pool-tabular">
        <span
          class="pool-overview-pill lg-crystal-subrow"
          :title="t('poolSec.clients.overviewSharedPoolHint')"
        >
          <span class="pool-overview-pill__label">{{ t("poolSec.clients.overviewSharedPool") }}</span>
          <strong class="pool-overview-pill__value is-success">
            {{ usageSummaryLoaded && projectSummary.sharedPoolAvailable !== null ? formatNumber(projectSummary.sharedPoolAvailable) : "—" }}
          </strong>
        </span>

        <span
          class="pool-overview-pill lg-crystal-subrow"
          :title="t('poolSec.clients.overviewUsedActiveHint')"
        >
          <span class="pool-overview-pill__label">{{ t("poolSec.clients.overviewUsedActive") }}</span>
          <strong class="pool-overview-pill__value">
            {{ usageSummaryLoaded ? formatNumber(projectSummary.totalUsedActive) : "—" }}
          </strong>
          <small v-if="usageSummaryLoaded && projectSummary.totalLeasingNow > 0" class="pool-overview-pill__sub">
            {{ t("poolSec.clients.overviewLeasingSub", { count: formatNumber(projectSummary.totalLeasingNow) }) }}
          </small>
          <small v-if="usageSummaryLoaded && projectSummary.totalSharedAliases > 0" class="pool-overview-pill__sub">
            {{ t("poolSec.clients.overviewSharedSub", { count: formatNumber(projectSummary.totalSharedAliases) }) }}
          </small>
        </span>

        <span class="pool-overview-pill lg-crystal-subrow">
          <span class="pool-overview-pill__label">{{ t("poolSec.clients.overviewWindowClaims", { days: usageDays }) }}</span>
          <strong class="pool-overview-pill__value">
            {{ usageSummaryLoaded ? formatNumber(projectSummary.totalClaimsInWindow) : "—" }}
          </strong>
          <small v-if="usageSummaryLoaded && projectSummary.totalUsedAllTime > 0" class="pool-overview-pill__sub">
            {{ t("poolSec.clients.overviewAllTimeSub", { count: formatNumber(projectSummary.totalUsedAllTime) }) }}
          </small>
        </span>

        <span class="pool-overview-pill lg-crystal-subrow">
          <span class="pool-overview-pill__label">{{ t("poolSec.clients.overviewActiveProjects") }}</span>
          <strong class="pool-overview-pill__value">
            {{
              usageSummaryLoaded
                ? t("poolSec.clients.overviewActiveProjectsSub", {
                    active: formatNumber(projectSummary.activeProjects),
                    enabled: formatNumber(projectSummary.enabledProjects),
                  })
                : "—"
            }}
          </strong>
        </span>
      </div>

      <div v-if="usageSummaryLoaded" class="pool-overview-highlights">
        <template v-if="projectSummary.highlightedProjects.length > 0">
          <span class="pool-usage-scope">{{ t("poolSec.clients.overviewHighlightsLabel") }}</span>
          <button
            v-for="item in projectSummary.highlightedProjects"
            :key="item.clientId || item.project"
            type="button"
            class="pool-usage-chip pool-usage-chip--interactive pool-tabular lg-crystal-subrow"
            :class="{ 'is-active': isProjectChipSelected(item) }"
            :title="t('poolSec.clients.overviewChipTitle', { project: item.project })"
            @click="toggleProjectChipFilter(item)"
          >
            <strong>{{ item.project || t("poolSec.clients.unnamedProject") }}</strong>
            <span v-if="item.usedActive > 0">· {{ t("poolSec.clients.overviewChipUsed", { count: formatNumber(item.usedActive) }) }}</span>
            <span v-if="item.sharedAliases > 0">· {{ t("poolSec.clients.overviewChipShared", { count: formatNumber(item.sharedAliases) }) }}</span>
            <span v-if="item.claimsInWindow > 0" class="pool-chip-accent">· {{ t("poolSec.clients.overviewChipWindow", { days: usageDays, count: formatNumber(item.claimsInWindow) }) }}</span>
          </button>
        </template>
        <span v-else class="pool-usage-scope">
          {{ t("poolSec.clients.overviewNoActiveProjects", { days: usageDays }) }}
        </span>
      </div>
    </div>

    <div class="pool-table-viewport">
      <div ref="tableScrollRef" class="pool-table-scroll lg-crystal-panel lg-conic-rim" role="region" :aria-label="t('poolSec.clients.tableRegionAria', {}, '项目 API Key 列表')" tabindex="0">
        <el-table
          :data="filteredClients"
          v-loading="loading || clientsLoading"
          class="pool-table"
          :row-class-name="resolveClientRowClass"
          :empty-text="
            isInitialLoading
              ? t('poolSec.clients.loadingText', {}, '正在加载项目列表…')
              : normalizedFilter
                ? t('poolSec.clients.emptyFiltered', {}, '无匹配项目')
                : t('poolSec.clients.emptyInitial', {}, '暂无业务项目')
          "
        >
          <el-table-column prop="project" min-width="145">
            <template #header>
              <SortableColumnHeader
                :label="t('poolSec.clients.colProject', {}, '项目')"
                sort-key="name"
                :sort-by="sortBy"
                :sort-order="sortOrder"
                @sort-change="emit('sort-change', $event)"
              />
            </template>
            <template #default="{ row }">
              <div class="pool-client-title">
                <div class="pool-client-title__row">
                  <span>{{ row.project }}</span>
                  <el-tag
                    size="small"
                    effect="plain"
                    :type="(row.mode || 'exclusive') === 'shared' ? 'success' : 'info'"
                  >
                    {{
                      (row.mode || 'exclusive') === 'shared'
                        ? t('poolSec.clients.modeSharedTag', {}, '共用')
                        : t('poolSec.clients.modeExclusiveTag', {}, '独占')
                    }}
                  </el-tag>
                </div>
                <small v-if="row.id != null" class="field-help pool-tabular">ID: {{ row.id }}</small>
              </div>
            </template>
          </el-table-column>

          <el-table-column :label="t('poolSec.clients.colQuotaUsage')" min-width="220">
            <template #default="{ row }">
              <div v-if="usageSummaryLoaded" class="pool-metric-cell pool-tabular">
                <div class="pool-metric-primary">
                  <span
                    class="pool-metric-item"
                    :title="t('poolSec.clients.claimableTooltip', { pool: formatNumber(getOverview(row).poolAvailable), claimable: formatNumber(getOverview(row).claimableNow) })"
                  >
                    <span class="pool-metric-label">{{ t("poolSec.clients.claimableLabel") }}</span>
                    <strong :class="'is-' + resolveClaimableTone(getOverview(row))">
                      {{ formatNumber(getOverview(row).claimableNow) }}
                    </strong>
                    <span v-if="formatClaimableReason(getOverview(row))" class="pool-reason-pill" :class="'is-' + resolveClaimableTone(getOverview(row))">
                      {{ formatClaimableReason(getOverview(row)) }}
                    </span>
                  </span>
                  <span class="pool-metric-sep" aria-hidden="true">·</span>
                  <span
                    class="pool-metric-item"
                    :title="t('poolSec.clients.usedDetailTooltip', { active: formatNumber(getOverview(row).usedActive), suspended: formatNumber(getOverview(row).usedSuspended), total: formatNumber(getOverview(row).totalUsedAllTime) })"
                  >
                    <span class="pool-metric-label">{{ t("poolSec.clients.usedLabel") }}</span>
                    <button
                      v-if="getOverview(row).usedActive > 0 || getOverview(row).totalUsedAllTime > 0"
                      type="button"
                      class="pool-metric-link"
                      :title="t('poolSec.clients.jumpLeasesTitle')"
                      @click="emit('open-project-leases', row.id)"
                    >
                      {{ formatNumber(getOverview(row).usedActive) }}
                    </button>
                    <span v-else class="pool-metric-zero">0</span>
                  </span>
                </div>
                <div class="pool-metric-sub">
                  <template v-if="hasSecondaryOccupancy(getOverview(row))">
                    <span v-if="getOverview(row).leasingNow > 0">
                      {{ t("poolSec.clients.subLeasing", { count: formatNumber(getOverview(row).leasingNow) }) }}
                    </span>
                    <span v-if="getOverview(row).usedSuspended > 0">
                      {{ t("poolSec.clients.subSuspended", { count: formatNumber(getOverview(row).usedSuspended) }) }}
                    </span>
                    <button
                      v-if="getOverview(row).sharedAliases > 0"
                      type="button"
                      class="pool-metric-sublink"
                      :title="t('poolSec.clients.jumpSharedTitle')"
                      @click="emit('open-project-shared', row.id)"
                    >
                      {{ t("poolSec.clients.subShared", { count: formatNumber(getOverview(row).sharedAliases) }) }}
                    </button>
                    <span v-if="getOverview(row).totalUsedAllTime > getOverview(row).usedActive">
                      {{ t("poolSec.clients.subAllTime", { count: formatNumber(getOverview(row).totalUsedAllTime) }) }}
                    </span>
                  </template>
                  <span v-else-if="getOverview(row).usedActive === 0" class="pool-metric-muted">
                    {{ t("poolSec.clients.noUsageYet") }}
                  </span>
                </div>
              </div>
              <span v-else class="pool-metric-muted">—</span>
            </template>
          </el-table-column>

          <el-table-column :label="t('poolSec.clients.colWindowActivity', { days: usageDays })" min-width="180">
            <template #default="{ row }">
              <div v-if="usageSummaryLoaded" class="pool-metric-cell pool-tabular">
                <div class="pool-metric-primary">
                  <template v-if="getOverview(row).claimsInWindow > 0">
                    <strong>{{ t("poolSec.clients.windowClaimsCount", { count: formatNumber(getOverview(row).claimsInWindow) }) }}</strong>
                    <span v-if="getOverview(row).claims24h > 0" class="pool-delta-pill">
                      {{ t("poolSec.clients.windowClaims24h", { count: formatNumber(getOverview(row).claims24h) }) }}
                    </span>
                  </template>
                  <span v-else class="pool-metric-muted">
                    {{ t("poolSec.clients.windowNoClaims", { days: usageDays }) }}
                  </span>
                </div>
                <div class="pool-metric-sub">
                  <span v-if="getOverview(row).lastClaimAt">
                    {{ t("poolSec.clients.lastClaimAt", { time: formatPoolDate(getOverview(row).lastClaimAt) }) }}
                  </span>
                  <button
                    v-if="shouldShowWebhookMetric(row, getOverview(row))"
                    type="button"
                    class="pool-metric-sublink"
                    :title="t('poolSec.clients.jumpWebhooksTitle')"
                    @click="emit('open-webhook-deliveries', row.id)"
                  >
                    <template v-if="getOverview(row).webhookDeliveredInWindow > 0 || getOverview(row).webhookFailedInWindow > 0">
                      {{ t("poolSec.clients.webhookWindowOk", { ok: formatNumber(getOverview(row).webhookDeliveredInWindow) }) }}<template v-if="getOverview(row).webhookFailedInWindow > 0">{{ t("poolSec.clients.webhookWindowFail", { fail: formatNumber(getOverview(row).webhookFailedInWindow) }) }}</template>
                    </template>
                    <template v-else>{{ t("poolSec.clients.webhookWindowNone") }}</template>
                  </button>
                </div>
              </div>
              <span v-else class="pool-metric-muted">—</span>
            </template>
          </el-table-column>

          <el-table-column :label="t('poolSec.clients.colPolicy', {}, '收码过滤与推送策略')" min-width="210">
            <template #default="{ row }">
              <div class="pool-rule-summary">{{ describeProjectRule(row) }}</div>
              <small class="field-help pool-policy-meta pool-tabular">
                <template v-if="row.webhook_enabled || row.webhookEnabled">{{ t("poolSec.clients.metaWebhookOn") }}</template>
                <template v-if="row.daily_claim_limit || row.dailyClaimLimit">{{ t("poolSec.clients.metaDailyLimit", { limit: formatNumber(row.daily_claim_limit || row.dailyClaimLimit) }) }}</template>
                <template v-if="row.request_rate || row.requestRate">{{ t("poolSec.clients.metaRpm", { rpm: formatNumber(row.request_rate || row.requestRate) }) }}</template>
                <template v-if="row.expires_at || row.expiresAt">{{ t("poolSec.clients.metaExpires", { time: formatPoolDate(row.expires_at || row.expiresAt) }) }}</template>
                <template v-if="!(row.webhook_enabled || row.webhookEnabled || row.daily_claim_limit || row.dailyClaimLimit || row.request_rate || row.requestRate || row.expires_at || row.expiresAt)">{{ t("poolSec.clients.metaDefault") }}</template>
              </small>
            </template>
          </el-table-column>

          <el-table-column width="102">
            <template #header>
              <SortableColumnHeader
                :label="t('poolSec.clients.colStatus', {}, '状态')"
                sort-key="enabled"
                :sort-by="sortBy"
                :sort-order="sortOrder"
                @sort-change="emit('sort-change', $event)"
              />
            </template>
            <template #default="{ row }">
              <el-tag :type="!row.enabled ? 'info' : getOverview(row).expired ? 'warning' : 'success'">
                {{
                  !row.enabled
                    ? t("poolSec.clients.statusDisabled", {}, "停用")
                    : getOverview(row).expired
                      ? t("poolSec.clients.statusExpired", {}, "已过期")
                      : t("poolSec.clients.statusEnabled", {}, "启用")
                }}
              </el-tag>
            </template>
          </el-table-column>

          <el-table-column min-width="155">
            <template #header>
              <SortableColumnHeader
                :label="t('poolSec.clients.colCreatedAt', {}, '创建时间')"
                sort-key="created_at"
                :sort-by="sortBy"
                :sort-order="sortOrder"
                @sort-change="emit('sort-change', $event)"
              />
            </template>
            <template #default="{ row }">
              <span class="pool-tabular">{{ formatPoolDate(row.created_at) }}</span>
            </template>
          </el-table-column>

          <el-table-column class-name="pool-col-actions" align="center" header-align="center" :label="t('poolSec.clients.colActions', {}, '操作')" width="118" :fixed="!isNarrowViewport && hasHorizontalOverflow ? 'right' : false">
            <template #default="{ row }">
              <el-dropdown trigger="click" :disabled="busy" @command="(command) => emit('client-action', command, row)">
                <el-button size="small" type="primary" plain :disabled="busy">{{ t("poolSec.clients.actionsBtn", {}, "操作") }}</el-button>
                <template #dropdown>
                  <el-dropdown-menu>
                    <el-dropdown-item command="key">{{ t("poolSec.clients.actionCopyKey", {}, "复制密钥") }}</el-dropdown-item>
                    <el-dropdown-item command="commercial">{{ t("poolSec.clients.actionCommercial", {}, "额度与推送") }}</el-dropdown-item>
                    <el-dropdown-item v-if="auth.canAccount(0, 'view')" command="deliveries">{{ t("poolSec.clients.actionDeliveries", {}, "推送记录") }}</el-dropdown-item>
                    <el-dropdown-item command="rule">{{ t("poolSec.clients.actionEditRule", {}, "过滤规则") }}</el-dropdown-item>
                    <el-dropdown-item command="rotate">{{ t("poolSec.clients.actionRotateKey", {}, "轮换密钥") }}</el-dropdown-item>
                    <el-dropdown-item command="toggle">{{ row.enabled ? t("poolSec.clients.statusDisabled", {}, "停用") : t("poolSec.clients.statusEnabled", {}, "启用") }}</el-dropdown-item>
                    <el-dropdown-item command="delete" divided class="pool-danger-item">{{ t("poolSec.clients.actionDelete", {}, "删除项目") }}</el-dropdown-item>
                  </el-dropdown-menu>
                </template>
              </el-dropdown>
            </template>
          </el-table-column>
        </el-table>
      </div>
    </div>

    <p class="pool-hint pool-hint--footer" role="note">
      {{ t("poolSec.clients.footerHintPrefix", {}, "项目专属取码链接（") }}<code>{{ t("poolSec.clients.footerHintCode", {}, "icp_") }}</code>{{ t("poolSec.clients.footerHintSuffix", {}, " 前缀令牌）访问") }}
    </p>
  </div>
</template>

<script setup>
import { computed, nextTick, watch } from "vue";
import * as i18nMod from "../../i18n/index.js";
import SortableColumnHeader from "../SortableColumnHeader.vue";
import { useAuth } from "../../stores/auth.js";
import { formatNumber } from "../../utils/format.js";
import { describeProjectRule } from "../../utils/projectPresets.js";
import {
  indexProjectOverviews,
  resolveClaimableTone,
  resolveClientOverview,
  summarizePoolProjects,
} from "../../utils/poolProjectOverview.js";
import { formatPoolDate } from "../../composables/pool/usePoolHelpers.js";
import { usePoolTableViewport } from "./usePoolTableViewport.js";

const { t } =
  typeof i18nMod !== "undefined" && typeof i18nMod.useI18n === "function"
    ? i18nMod.useI18n()
    : {
        t: (k, p = {}, fb = "") =>
          String(fb || k).replace(/\{(\w+)\}/g, (_, m) => (p && p[m] !== undefined ? p[m] : `{${m}}`)),
      };

const auth = useAuth();
const { tableScrollRef, isNarrowViewport, hasHorizontalOverflow, measureHorizontalOverflow } = usePoolTableViewport();

const props = defineProps({
  clients: { type: Array, default: () => [] },
  clientsLoaded: { type: Boolean, default: true },
  projectOverviews: { type: Array, default: () => [] },
  poolAvailable: { type: Number, default: null },
  usageDays: { type: Number, default: 7 },
  usageSummaryLoaded: { type: Boolean, default: false },
  projectName: { type: String, default: "" },
  projectMode: { type: String, default: "shared" },
  filterKeyword: { type: String, default: "" },
  sortBy: { type: String, default: "" },
  sortOrder: { type: String, default: "" },
  loading: { type: Boolean, default: false },
  clientsLoading: { type: Boolean, default: false },
  busy: { type: Boolean, default: false },
});

const canViewUsage = computed(
  () => auth.canAccount(0, "view") || auth.canAccount(0, "manage_keys"),
);

const isInitialLoading = computed(
  () =>
    !props.clientsLoaded ||
    ((props.loading || props.clientsLoading) && props.clients.length === 0),
);

const emit = defineEmits([
  "update:projectName",
  "update:projectMode",
  "update:filterKeyword",
  "sort-change",
  "create-client",
  "open-create-rule",
  "open-commercial",
  "open-webhook-deliveries",
  "open-project-leases",
  "open-project-shared",
  "open-edit-rule",
  "update-client",
  "client-action",
]);

const indexedOverviews = computed(() =>
  indexProjectOverviews({
    days: props.usageDays,
    pool_available: props.poolAvailable,
    projects: props.projectOverviews,
  }),
);

const projectSummary = computed(() =>
  summarizePoolProjects(
    props.clients,
    indexedOverviews.value.byClientId,
    indexedOverviews.value.poolAvailable,
  ),
);

function getOverview(row) {
  return resolveClientOverview(
    row,
    indexedOverviews.value.byClientId,
    indexedOverviews.value.poolAvailable,
  );
}

function formatClaimableReason(ov) {
  switch (ov?.claimableLimitReason) {
    case "disabled":
      return t("poolSec.clients.claimableReasonDisabled");
    case "expired":
      return t("poolSec.clients.claimableReasonExpired");
    case "pool_empty":
      return t("poolSec.clients.claimableReasonPoolEmpty");
    case "daily_limit":
      return t("poolSec.clients.claimableReasonDaily");
    case "active_limit":
      return t("poolSec.clients.claimableReasonActive");
    default:
      return "";
  }
}

function hasSecondaryOccupancy(ov) {
  return (
    ov.leasingNow > 0 ||
    ov.usedSuspended > 0 ||
    ov.sharedAliases > 0 ||
    ov.totalUsedAllTime > ov.usedActive
  );
}

function shouldShowWebhookMetric(row, ov) {
  return Boolean(
    row?.webhook_enabled ||
      row?.webhookEnabled ||
      ov?.webhookEnabled ||
      ov?.webhookDeliveredInWindow > 0 ||
      ov?.webhookFailedInWindow > 0,
  );
}

const normalizedFilter = computed(() =>
  String(props.filterKeyword ?? "").trim().toLowerCase(),
);

function isProjectChipSelected(item) {
  const kw = normalizedFilter.value;
  if (!kw) return false;
  return (
    kw === String(item?.clientId || "").toLowerCase() ||
    kw === String(item?.project || "").toLowerCase()
  );
}

function toggleProjectChipFilter(item) {
  if (isProjectChipSelected(item)) {
    emit("update:filterKeyword", "");
    return;
  }
  emit("update:filterKeyword", String(item?.project || item?.clientId || ""));
}

const filteredClients = computed(() => {
  const kw = normalizedFilter.value;
  if (!kw) return props.clients;
  return props.clients.filter((row) => {
    const idText = String(row?.id ?? row?.client_id ?? "").toLowerCase();
    const projectText = String(row?.project ?? row?.name ?? "").toLowerCase();
    return idText === kw || idText.includes(kw) || projectText.includes(kw);
  });
});

function resolveClientRowClass({ row }) {
  const kw = normalizedFilter.value;
  if (!kw) return "";
  const idText = String(row?.id ?? row?.client_id ?? "").toLowerCase();
  const projectText = String(row?.project ?? row?.name ?? "").toLowerCase();
  return idText === kw || projectText === kw ? "is-highlighted-client" : "";
}

function clearClientFilter() {
  emit("update:filterKeyword", "");
}

if (typeof watch === "function") {
  watch(
    () => [filteredClients.value.length, props.usageSummaryLoaded],
    () => (typeof nextTick === "function" ? void nextTick(() => measureHorizontalOverflow()) : measureHorizontalOverflow()),
  );
}
</script>

<style scoped>
.pool-tab-panel {
  width: 100%;
  max-width: 100%;
  min-width: 0;
  box-sizing: border-box;
}
.pool-toolbar {
  display: flex;
  align-items: center;
  gap: 10px;
  flex-wrap: wrap;
  padding: 10px 12px;
  border-radius: var(--lg-radius-md, 16px);
  margin: 12px 0;
}
.pool-toolbar .el-input {
  width: 230px;
}
.pool-filter-bar {
  display: flex;
  align-items: center;
  gap: 10px;
  flex-wrap: wrap;
  padding: 10px 12px;
  margin: 0 0 12px;
}
.pool-filter-bar .el-input {
  width: 280px;
  max-width: 100%;
}
.pool-filter-bar__sort {
  margin-left: auto;
}
.pool-filter-count {
  font-size: 12px;
  color: var(--text-secondary);
}
.pool-overview-panel {
  display: flex;
  flex-direction: column;
  gap: 8px;
  padding: 10px 12px;
  border-radius: var(--lg-radius-md, 16px);
  margin: 0 0 12px;
}
.pool-overview-kpis {
  display: flex;
  align-items: center;
  flex-wrap: wrap;
  gap: 8px;
}
.pool-overview-pill {
  display: inline-flex;
  align-items: baseline;
  gap: 6px;
  padding: 5px 10px;
  border-radius: 10px;
  font-size: 12px;
  line-height: 1.4;
}
.pool-overview-pill__label {
  color: var(--text-secondary);
}
.pool-overview-pill__value {
  font-size: 13px;
  font-weight: 700;
  color: var(--text);
}
.pool-overview-pill__value.is-success {
  color: var(--success, var(--el-color-success));
}
.pool-overview-pill__sub {
  font-size: 11px;
  color: var(--text-secondary);
}
.pool-overview-highlights {
  display: flex;
  align-items: center;
  flex-wrap: wrap;
  gap: 6px;
}
.pool-usage-scope {
  font-size: 12px;
  font-weight: 600;
  color: var(--text-muted, var(--text-secondary));
}
.pool-usage-chip {
  display: inline-flex;
  align-items: center;
  flex-wrap: wrap;
  gap: 4px;
  max-width: 100%;
  padding: 4px 10px;
  border-radius: 999px;
  color: var(--text-secondary);
  font-size: 12px;
  line-height: 1.4;
}
.pool-usage-chip--interactive {
  border: 1px solid var(--border);
  cursor: pointer;
  transition: border-color 140ms ease, color 140ms ease, background-color 140ms ease;
}
.pool-usage-chip--interactive:hover,
.pool-usage-chip--interactive.is-active {
  border-color: var(--primary, var(--el-color-primary));
  color: var(--text);
}
.pool-chip-accent {
  color: var(--success, var(--el-color-success));
  font-weight: 600;
}
.pool-client-title {
  display: flex;
  flex-direction: column;
  gap: 2px;
}
.pool-metric-cell {
  display: flex;
  flex-direction: column;
  gap: 3px;
  line-height: 1.4;
}
.pool-metric-primary {
  display: flex;
  align-items: center;
  flex-wrap: wrap;
  gap: 5px;
  font-size: 13px;
}
.pool-metric-item {
  display: inline-flex;
  align-items: center;
  gap: 4px;
}
.pool-metric-label {
  font-size: 12px;
  color: var(--text-secondary);
}
.pool-metric-sep {
  color: var(--text-muted, var(--text-secondary));
}
.pool-metric-primary strong.is-success {
  color: var(--success, var(--el-color-success));
}
.pool-metric-primary strong.is-warning {
  color: var(--warning, var(--el-color-warning));
}
.pool-metric-primary strong.is-danger {
  color: var(--danger, var(--el-color-danger));
}
.pool-metric-primary strong.is-muted,
.pool-metric-zero,
.pool-metric-muted {
  color: var(--text-secondary);
}
.pool-reason-pill {
  display: inline-block;
  padding: 0 5px;
  border-radius: 4px;
  font-size: 11px;
  line-height: 1.5;
  border: 1px solid var(--border);
  color: var(--text-secondary);
}
.pool-reason-pill.is-warning {
  color: var(--warning, var(--el-color-warning));
  border-color: color-mix(in srgb, var(--warning, #e6a23c) 40%, transparent);
}
.pool-reason-pill.is-danger {
  color: var(--danger, var(--el-color-danger));
  border-color: color-mix(in srgb, var(--danger, #f56c6c) 40%, transparent);
}
.pool-delta-pill {
  display: inline-block;
  padding: 0 5px;
  border-radius: 4px;
  font-size: 11px;
  line-height: 1.5;
  color: var(--success, var(--el-color-success));
  background: color-mix(in srgb, var(--success, #67c23a) 12%, transparent);
  font-weight: 600;
}
.pool-metric-link {
  border: 0;
  padding: 0;
  background: transparent;
  color: var(--primary, var(--el-color-primary));
  font: inherit;
  font-weight: 700;
  cursor: pointer;
  text-decoration: underline;
  text-underline-offset: 2px;
}
.pool-metric-link:hover {
  opacity: 0.85;
}
.pool-metric-sub {
  display: flex;
  align-items: center;
  flex-wrap: wrap;
  gap: 6px;
  font-size: 12px;
  color: var(--text-secondary);
}
.pool-metric-sublink {
  border: 0;
  padding: 0;
  background: transparent;
  color: var(--primary, var(--el-color-primary));
  font: inherit;
  cursor: pointer;
}
.pool-metric-sublink:hover {
  text-decoration: underline;
}
.pool-table :deep(.is-highlighted-client > td.el-table__cell) {
  background-color: var(--primary-soft);
}
.pool-hint {
  display: block;
  width: 100%;
  max-width: 100%;
  min-width: 0;
  box-sizing: border-box;
  line-height: 1.7;
  color: var(--text-secondary);
  margin: 10px 0 14px;
  white-space: normal;
  overflow-wrap: anywhere;
  word-break: break-word;
  overflow: visible;
  text-overflow: clip;
}
.pool-hint code {
  display: inline;
  padding: 1px 6px;
  border-radius: 4px;
  border: 1px solid var(--border);
  background: var(--surface-subtle);
  color: var(--text);
  font-size: 12px;
  white-space: normal;
  overflow-wrap: anywhere;
}
.pool-table-scroll {
  width: 100%;
  min-width: 0;
  max-width: 100%;
  overflow-x: auto;
  overscroll-behavior-x: contain;
}
.pool-table-scroll .pool-table {
  width: 100%;
}
@media (max-width: 900px) {
  .pool-filter-bar.list-sticky-toolbar,
  .pool-toolbar.list-sticky-toolbar,
  .pool-toolbar {
    position: relative !important;
    top: auto !important;
    z-index: 2;
  }
}
.pool-rule-summary {
  font-size: 13px;
  color: var(--text-secondary);
  white-space: normal;
  overflow-wrap: anywhere;
  line-height: 1.5;
}
.pool-policy-meta {
  display: block;
  white-space: normal;
  overflow-wrap: anywhere;
  line-height: 1.5;
}
.pool-danger-item { color: var(--el-color-danger); }
.pool-mode-select {
  width: 210px;
}
.pool-client-title__row {
  display: inline-flex;
  align-items: center;
  gap: 6px;
  flex-wrap: wrap;
}
.pool-tabular {
  font-variant-numeric: tabular-nums lining-nums;
}
</style>
