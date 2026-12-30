<template>
  <div class="pool-tab-panel">
    <div class="pool-toolbar list-sticky-toolbar lg-crystal-bar lg-conic-rim">
      <el-select
        :model-value="leaseState"
        :placeholder="
          effectiveIncludeReleased
            ? t('poolSec.leases.filterStateAllPlaceholder', {}, '全部状态')
            : t('poolSec.leases.filterStatePlaceholder', {}, '全部有效状态')
        "
        clearable
        teleported
        popper-class="pool-lease-filter-popper"
        @update:model-value="onStateChange"
      >
        <el-option
          v-for="s in availableStateOptions"
          :key="s"
          :label="localLeaseStateName(s)"
          :value="s"
        />
      </el-select>
      <el-select
        :model-value="clientFilter"
        :placeholder="t('poolSec.leases.filterClientPlaceholder', {}, '全部项目')"
        clearable
        teleported
        popper-class="pool-lease-filter-popper"
        @update:model-value="onClientChange"
      >
        <el-option
          v-for="c in clients"
          :key="c.id"
          :label="c.project"
          :value="c.id"
        />
      </el-select>
      <label class="pool-include-switch">
        <el-switch
          :model-value="effectiveIncludeReleased"
          size="small"
          @update:model-value="onIncludeReleasedChange"
        />
        <span>{{ t("poolSec.leases.includeReleased", {}, "含历史已释放") }}</span>
      </label>
      <span v-if="leaseSummary" class="pool-lease-summary pool-tabular lg-crystal-subrow" role="status">
        {{
          t(
            "poolSec.leases.summaryActive",
            {
              active: formatCount(leaseSummary.activeOccupied),
              leasing: formatCount(leaseSummary.activeLeasing),
              used: formatCount(leaseSummary.consumedUsed),
            },
            `有效租约 ${formatCount(leaseSummary.activeOccupied)}`,
          )
        }}
        <template v-if="effectiveIncludeReleased">
          · {{ t("poolSec.leases.summaryReleased", { count: formatCount(leaseSummary.releasedOrExpired) }, `释放/到期 ${formatCount(leaseSummary.releasedOrExpired)}`) }}
          <template v-if="leaseSummary.retiredHistory > 0">
            · {{ t("poolSec.leases.summaryRetired", { count: formatCount(leaseSummary.retiredHistory) }, `退役 ${formatCount(leaseSummary.retiredHistory)}`) }}
          </template>
        </template>
        <template v-if="leaseSummary.consumedDeletedAlias > 0">
          · <span :title="t('poolSec.leases.summaryDeletedAliasHint')">{{ t("poolSec.leases.summaryDeletedAlias", { count: formatCount(leaseSummary.consumedDeletedAlias) }) }}</span>
        </template>
      </span>
      <div class="pool-sort-scope" role="status" :aria-label="t('poolSec.leases.sortScopeAria', {}, '租约排序状态')">
        <span class="pool-sort-scope__badge">{{ leaseSortScopeText }}</span>
        <button
          v-if="isDefaultLeaseSort"
          type="button"
          class="pool-sort-scope__btn lg-crystal-subrow"
          @click="applyQuickLeaseSort('created_at', 'asc')"
        >
          {{ t("poolSec.leases.quickOldestBtn", {}, "改看最早分配") }}
        </button>
        <button
          v-if="effectiveSortBy !== 'client_name'"
          type="button"
          class="pool-sort-scope__btn lg-crystal-subrow"
          @click="applyQuickLeaseSort('client_name', 'asc')"
        >
          {{ t("poolSec.leases.quickProjectBtn", {}, "按项目排序") }}
        </button>
        <button
          v-if="!isDefaultLeaseSort"
          type="button"
          class="pool-sort-scope__btn lg-crystal-subrow"
          @click="applyQuickLeaseSort('created_at', 'desc')"
        >
          {{ t("poolSec.leases.quickResetBtn", {}, "恢复默认倒序") }}
        </button>
      </div>
      <div class="list-sort-bar pool-toolbar__sort" role="group" :aria-label="t('poolSec.leases.sortGroupAria', {}, '租约附加排序')">
        <span class="list-sort-bar__label">{{ t("poolSec.leases.sortLabel", {}, "排序：") }}</span>
        <SortableColumnHeader
          :label="t('poolSec.leases.sortId', {}, 'ID')"
          sort-key="id"
          :sort-by="effectiveSortBy"
          :sort-order="effectiveSortOrder"
          pill
          @sort-change="emit('sort-change', $event)"
        />
        <SortableColumnHeader
          :label="t('poolSec.leases.sortExpiresAt', {}, '到期时间')"
          sort-key="expires_at"
          :sort-by="effectiveSortBy"
          :sort-order="effectiveSortOrder"
          pill
          @sort-change="emit('sort-change', $event)"
        />
      </div>
    </div>

    <div
      v-if="concentratedProjectHint"
      class="pool-concentration-bar pool-tabular lg-crystal-bar lg-conic-rim"
      role="status"
      :aria-label="t('poolSec.leases.concentratedAria', {}, '项目集中提示与快捷筛选')"
    >
      <span class="pool-concentration-bar__text">
        {{
          t(
            "poolSec.leases.concentratedText",
            { count: concentratedProjectHint.count, project: concentratedProjectHint.projectName },
            `当前页 ${concentratedProjectHint.count} 条均为 ${concentratedProjectHint.projectName}，快捷切换：`,
          )
        }}
      </span>
      <div class="pool-concentration-bar__chips">
        <button
          v-for="c in concentratedProjectHint.otherClients"
          :key="c.id"
          type="button"
          class="pool-project-chip lg-crystal-subrow"
          @click="onClientChange(c.id)"
        >
          {{ t("poolSec.leases.onlyProjectBtn", { project: c.project }, `仅看 ${c.project}`) }}
        </button>
        <button
          v-if="concentratedProjectHint.clientId != null"
          type="button"
          class="pool-project-chip pool-project-chip--subtle lg-crystal-subrow"
          @click="onClientChange(concentratedProjectHint.clientId)"
        >
          {{ t("poolSec.leases.lockProjectBtn", { project: concentratedProjectHint.projectName }, `锁定 ${concentratedProjectHint.projectName}`) }}
        </button>
      </div>
    </div>

    <div class="pool-table-viewport">
      <div ref="tableScrollRef" class="pool-table-scroll lg-crystal-panel lg-conic-rim" role="region" :aria-label="t('poolSec.leases.tableRegionAria', {}, '邮箱租约列表')" tabindex="0">
        <el-table
          :data="visibleLeases"
          v-loading="loading"
          class="pool-table"
          :empty-text="
            isInitialLoading
              ? t('poolSec.leases.loadingText', {}, '正在加载邮箱租约…')
              : effectiveIncludeReleased
                ? t('poolSec.leases.emptyAll', {}, '暂无匹配的邮箱租约记录。')
                : t('poolSec.leases.emptyActive', {}, '当前暂无有效邮箱租约。')
          "
        >
          <el-table-column prop="address" min-width="230">
            <template #header>
              <SortableColumnHeader
                :label="t('poolSec.leases.colAddress', {}, '隐私邮箱')"
                sort-key="address"
                :sort-by="effectiveSortBy"
                :sort-order="effectiveSortOrder"
                @sort-change="emit('sort-change', $event)"
              />
            </template>
          </el-table-column>
          <el-table-column prop="project" min-width="115">
            <template #header>
              <SortableColumnHeader
                :label="t('poolSec.leases.colProject', {}, '项目')"
                sort-key="client_name"
                :sort-by="effectiveSortBy"
                :sort-order="effectiveSortOrder"
                @sort-change="emit('sort-change', $event)"
              />
            </template>
            <template #default="{ row }">
              <div class="pool-lease-project-cell">
                <span>{{ resolveLeaseProjectName(row) }}</span>
                <el-tag
                  v-if="row.lease_mode === 'shared'"
                  size="small"
                  type="success"
                  effect="plain"
                >
                  {{ t("poolSec.clients.modeSharedTag", {}, "共用") }}
                </el-tag>
              </div>
            </template>
          </el-table-column>
          <el-table-column width="105">
            <template #header>
              <SortableColumnHeader
                :label="t('poolSec.leases.colState', {}, '状态')"
                sort-key="status"
                :sort-by="effectiveSortBy"
                :sort-order="effectiveSortOrder"
                @sort-change="emit('sort-change', $event)"
              />
            </template>
            <template #default="{ row }">
              <el-tag :type="isInitialLoading && !row?.state ? 'info' : stateType(row.state)" disable-transitions>
                {{ isInitialLoading && !row?.state ? t("poolSec.table.loading", {}, "加载中…") : localLeaseStateName(row.state) }}
              </el-tag>
            </template>
          </el-table-column>
          <el-table-column min-width="185">
            <template #header>
              <SortableColumnHeader
                :label="t('poolSec.leases.colTime', {}, '租用 / 到期时间')"
                sort-key="created_at"
                :sort-by="effectiveSortBy"
                :sort-order="effectiveSortOrder"
                @sort-change="emit('sort-change', $event)"
              />
            </template>
            <template #default="{ row }">
              <div class="pool-tabular">{{ formatPoolDate(row.created_at) }}</div>
              <small class="pool-subnote pool-tabular">
                {{
                  row.lease_mode === "shared" && row.state === "used"
                    ? t("poolSec.leases.sharedNeverExpiresNote", {}, "永不过期（共用持有）")
                    : row.state === "used"
                      ? t("poolSec.leases.committedNote", {}, "已确认使用")
                      : formatPoolDate(row.expires_at)
                }}
              </small>
            </template>
          </el-table-column>
          <el-table-column
            :label="t('poolSec.leases.colRequestId', {}, '请求单号')"
            min-width="155"
          >
            <template #default="{ row }">
              <span class="pool-tabular">{{ localFormatRequestId(row.request_id) }}</span>
            </template>
          </el-table-column>
          <el-table-column class-name="pool-col-actions" align="center" header-align="center" :label="t('poolSec.leases.colActions', {}, '操作')" min-width="215" :fixed="!isNarrowViewport && hasHorizontalOverflow ? 'right' : false">
            <template #default="{ row }">
              <div class="list-row-actions">
                <el-button
                  v-if="hasValidLeaseAlias(row)"
                  link
                  type="primary"
                  @click="emit('open-inbox', row.alias_id, row.address)"
                >
                  {{ t("poolSec.leases.mailBtn", {}, "邮件") }}
                </el-button>
                <el-tooltip
                  v-else
                  :content="resolveDisabledMailReason(row)"
                  placement="top"
                >
                  <span
                    class="pool-disabled-action-slot"
                    :title="resolveDisabledMailReason(row)"
                  >
                    <el-button link type="info" disabled>
                      {{ t("poolSec.leases.mailBtn", {}, "邮件") }}
                    </el-button>
                  </span>
                </el-tooltip>
                <el-button
                  v-if="row.state === 'leased'"
                  link
                  type="primary"
                  :disabled="busy"
                  @click="emit('act-lease', row, 'commit')"
                >
                  {{ t("poolSec.leases.commitBtn", {}, "确认使用") }}
                </el-button>
                <el-button
                  v-if="row.state === 'leased'"
                  link
                  type="danger"
                  :disabled="busy"
                  @click="emit('act-lease', row, 'release')"
                >
                  {{ t("poolSec.leases.releaseBtn", {}, "释放") }}
                </el-button>
                <template v-if="row.state === 'used'">
                  <el-button
                    v-if="row.lease_mode === 'shared' && hasValidLeaseAlias(row)"
                    link
                    type="danger"
                    :disabled="busy"
                    @click="emit('act-lease', row, 'release')"
                  >
                    {{ t("poolSec.shared.unbindBtn", {}, "退租") }}
                  </el-button>
                  <el-button
                    v-else-if="hasValidLeaseAlias(row)"
                    link
                    @click="emit('show-credentials', row.alias_id)"
                  >
                    {{ t("poolSec.leases.credentialsBtn", {}, "凭据") }}
                  </el-button>
                  <template v-else>
                    <el-tooltip
                      :content="t('poolSec.leases.disabledCredentialsOrphan', {}, '关联邮箱已删除，无法导出凭据')"
                      placement="top"
                    >
                      <span
                        class="pool-disabled-action-slot"
                        :title="t('poolSec.leases.disabledCredentialsOrphan', {}, '关联邮箱已删除，无法导出凭据')"
                      >
                        <el-button link type="info" disabled>
                          {{ t("poolSec.leases.credentialsBtn", {}, "凭据") }}
                        </el-button>
                      </span>
                    </el-tooltip>
                    <el-button
                      link
                      type="warning"
                      :disabled="busy"
                      @click="emit('act-lease', row, 'release')"
                    >
                      {{ t("poolSec.leases.retireOrphanBtn", {}, "退役归档") }}
                    </el-button>
                  </template>
                </template>
              </div>
            </template>
          </el-table-column>
        </el-table>
      </div>

      <ListPagination
        class="lg-crystal-bar lg-conic-rim"
        :page="leasePage"
        :page-size="leasePageSize"
        :page-sizes="[20, 50, 100]"
        :allow-all="false"
        :total="effectiveTotal"
        :loading="isInitialLoading || loading"
        :aria-label="t('poolSec.leases.paginationAria', {}, '邮箱租约分页')"
        @change="onPageChange"
        @size-change="emit('size-change', $event)"
      />
    </div>
  </div>
</template>

<script setup>
import { computed, nextTick, watch } from "vue";
import { toNonNegInt } from "../../utils/coerce.js";
import * as i18nMod from "../../i18n/index.js";
import * as fmtMod from "../../utils/format.js";
import ListPagination from "../ListPagination.vue";
import SortableColumnHeader from "../SortableColumnHeader.vue";
import { formatPoolDate, stateType } from "../../composables/pool/usePoolHelpers.js";
import { usePoolTableViewport } from "./usePoolTableViewport.js";

const { t } =
  typeof i18nMod !== "undefined" && typeof i18nMod.useI18n === "function"
    ? i18nMod.useI18n()
    : {
        t: (k, p = {}, fb = "") =>
          String(fb || k).replace(/\{(\w+)\}/g, (_, m) => (p && p[m] !== undefined ? p[m] : `{${m}}`)),
      };

const { tableScrollRef, isNarrowViewport, hasHorizontalOverflow, measureHorizontalOverflow } = usePoolTableViewport();

const props = defineProps({
  leases: { type: Object, required: true },
  clients: { type: Array, default: () => [] },
  loaded: { type: Boolean, default: true },
  loading: { type: Boolean, default: false },
  busy: { type: Boolean, default: false },
  leaseState: { type: String, default: "" },
  clientFilter: { type: [String, Number], default: "" },
  includeReleased: { type: Boolean, default: false },
  leasePage: { type: Number, default: 1 },
  leasePageSize: { type: Number, default: 50 },
  sortBy: { type: String, default: "created_at" },
  sortOrder: { type: String, default: "desc" },
});

const ARCHIVED_STATES = new Set(["released", "expired", "retired", "retiring"]);

const effectiveIncludeReleased = computed(
  () => Boolean(props.includeReleased) || ARCHIVED_STATES.has(String(props.leaseState || "").trim().toLowerCase()),
);

const availableStateOptions = computed(() =>
  effectiveIncludeReleased.value
    ? ["leased", "used", "released", "expired", "retired"]
    : ["leased", "used"],
);

function localLeaseStateName(state) {
  const key = String(state || "").trim().toLowerCase();
  const map = {
    leased: t("poolSec.leases.stateLeased", {}, "租用中"),
    used: t("poolSec.leases.stateUsed", {}, "已使用"),
    released: t("poolSec.leases.stateReleased", {}, "已释放"),
    expired: t("poolSec.leases.stateExpired", {}, "已过期"),
    retired: t("poolSec.leases.stateRetired", {}, "已退役"),
    retiring: t("poolSec.leases.stateRetiring", {}, "退役中"),
  };
  return map[key] || state || "—";
}

function localFormatRequestId(raw) {
  const v = String(raw || "").trim();
  if (!v) return "—";
  if (v === "auto" || v === "system") {
    return t("poolSec.leases.autoRequestId", {}, "自动分配");
  }
  const claimHex = v.match(/^claim_([0-9a-f]{16,})$/i);
  if (claimHex) {
    const hex = claimHex[1];
    const short = `${hex.slice(0, 6)}…${hex.slice(-4)}`;
    return t("poolSec.leases.autoClaimShort", { short }, `自动申领 #${short}`);
  }
  if (v.length > 28) {
    return `${v.slice(0, 14)}…${v.slice(-6)}`;
  }
  return v;
}

const effectiveSortBy = computed(() => String(props.sortBy || "").trim() || "created_at");
const effectiveSortOrder = computed(() =>
  String(props.sortOrder || "").trim().toLowerCase() === "asc" ? "asc" : "desc",
);
const isDefaultLeaseSort = computed(
  () => effectiveSortBy.value === "created_at" && effectiveSortOrder.value === "desc",
);

const leaseSortScopeText = computed(() => {
  if (isDefaultLeaseSort.value) {
    return t("poolSec.leases.sortDefaultDesc", {}, "默认按最新分配时间倒序");
  }
  if (effectiveSortBy.value === "created_at" && effectiveSortOrder.value === "asc") {
    return t("poolSec.leases.sortOldestAsc", {}, "当前按最早分配时间正序");
  }
  const fieldLabels = {
    created_at: t("poolSec.leases.fieldCreatedAt", {}, "最新分配时间"),
    expires_at: t("poolSec.leases.fieldExpiresAt", {}, "到期时间"),
    client_name: t("poolSec.leases.fieldClientName", {}, "项目名称"),
    address: t("poolSec.leases.fieldAddress", {}, "隐私邮箱"),
    status: t("poolSec.leases.fieldStatus", {}, "租约状态"),
    id: t("poolSec.leases.fieldId", {}, "记录 ID"),
  };
  const fieldLabel = fieldLabels[effectiveSortBy.value] || effectiveSortBy.value;
  const orderLabel =
    effectiveSortOrder.value === "asc"
      ? t("poolSec.leases.orderAsc", {}, "正序")
      : t("poolSec.leases.orderDesc", {}, "倒序");
  return t(
    "poolSec.leases.sortFieldOrder",
    { field: fieldLabel, order: orderLabel },
    `当前按${fieldLabel}${orderLabel}`,
  );
});

function resolveLeaseProjectName(row) {
  const direct = String(row?.project ?? row?.client_name ?? "").trim();
  if (direct) return direct;
  const clientId = row?.client_id ?? row?.clientId;
  if (clientId != null && clientId !== "") {
    const matched = props.clients.find(
      (c) => String(c?.id ?? c?.client_id ?? "") === String(clientId),
    );
    if (matched?.project || matched?.name) return String(matched.project || matched.name).trim();
  }
  return t("poolSec.leases.unlinkedProject", {}, "未关联项目");
}

function hasValidLeaseAlias(row) {
  const aliasId = row?.alias_id ?? row?.aliasId;
  return aliasId != null && String(aliasId).trim() !== "" && Number(aliasId) !== 0;
}

function isOrphanLeaseRow(row) {
  if (!String(row?.address ?? "").trim()) return true;
  if (row?.alias_id !== undefined || row?.aliasId !== undefined) {
    return !hasValidLeaseAlias(row);
  }
  return false;
}

const visibleLeases = computed(() => {
  const rawItems = Array.isArray(props.leases?.items) ? props.leases.items : [];
  if (effectiveIncludeReleased.value) return rawItems;
  return rawItems.filter((row) => {
    const st = String(row?.state || "").trim().toLowerCase();
    if (ARCHIVED_STATES.has(st)) return false;
    if (isOrphanLeaseRow(row)) return false;
    return true;
  });
});

function resolveDisabledMailReason(row) {
  if (row?.state === "released" || row?.state === "expired") {
    return t("poolSec.leases.disabledMailReleased", {}, "历史已释放或退役租约，无有效关联邮箱");
  }
  return t("poolSec.leases.disabledMailOrphan", {}, "关联邮箱已删除，无法查看邮件");
}

const concentratedProjectHint = computed(() => {
  if (String(props.clientFilter ?? "").trim() !== "") return null;
  if (!isDefaultLeaseSort.value || !Array.isArray(props.clients) || props.clients.length <= 1) {
    return null;
  }
  const rows = visibleLeases.value;
  if (rows.length < 2) return null;
  const unlinkedLabel = t("poolSec.leases.unlinkedProject", {}, "未关联项目");
  const firstName = resolveLeaseProjectName(rows[0]);
  if (!firstName || firstName === unlinkedLabel || firstName === "未关联项目") return null;
  const allSame = rows.every((row) => resolveLeaseProjectName(row) === firstName);
  if (!allSame) return null;
  const matchedCurrent = props.clients.find(
    (c) => String(c?.project ?? c?.name ?? "").trim().toLowerCase() === firstName.toLowerCase(),
  );
  const currentId = matchedCurrent?.id ?? rows[0]?.client_id ?? null;
  const otherClients = props.clients
    .filter((c) => c && String(c.project ?? "").trim().toLowerCase() !== firstName.toLowerCase())
    .slice(0, 6);
  if (otherClients.length === 0) return null;
  return {
    count: rows.length,
    projectName: firstName,
    clientId: currentId,
    otherClients,
  };
});

const isInitialLoading = computed(
  () =>
    !props.loaded ||
    (props.loading && (props.leases?.total ?? 0) <= 0 && !(props.leases?.items?.length > 0)),
);

function formatCount(value) {
  const n = toNonNegInt(value);
  return typeof fmtMod !== "undefined" && typeof fmtMod.formatNumber === "function"
    ? fmtMod.formatNumber(n)
    : n.toLocaleString("zh-CN");
}

const leaseSummary = computed(() => {
  const s = props.leases?.summary;
  if (!s || typeof s !== "object") return null;
  const activeLeasing = toNonNegInt(s.active_leasing ?? s.activeLeasing);
  const consumedUsed = toNonNegInt(s.consumed_used ?? s.consumedUsed);
  const activeOccupied = toNonNegInt(s.active_occupied ?? s.activeOccupied ?? activeLeasing + consumedUsed);
  const closedHistory = toNonNegInt(s.closed_history ?? s.closedHistory);
  const totalAll = toNonNegInt(s.total_all ?? s.totalAll ?? activeOccupied + closedHistory);
  const retiringCount = toNonNegInt(s.retiring_count ?? s.retiringCount);
  const retiredCount = toNonNegInt(s.retired_count ?? s.retiredCount);
  const hasPartitionFields =
    s.released_or_expired_count != null ||
    s.releasedOrExpiredCount != null ||
    s.retiring_count != null ||
    s.retiringCount != null ||
    s.retired_count != null ||
    s.retiredCount != null;
  const retiredHistory = hasPartitionFields
    ? retiringCount + retiredCount
    : toNonNegInt(
        s.retired_history ?? s.retiredHistory ?? Math.max(0, totalAll - activeOccupied - closedHistory),
      );
  const releasedOrExpired =
    s.released_or_expired_count != null || s.releasedOrExpiredCount != null
      ? toNonNegInt(s.released_or_expired_count ?? s.releasedOrExpiredCount)
      : Math.max(0, closedHistory - (hasPartitionFields ? retiredHistory : 0));
  const consumedDeletedAlias = toNonNegInt(
    s.consumed_deleted_alias_count ?? s.consumedDeletedAliasCount,
  );
  return {
    activeLeasing,
    consumedUsed,
    activeOccupied,
    closedHistory,
    releasedOrExpired,
    retiringCount,
    retiredCount,
    retiredHistory,
    consumedDeletedAlias,
    totalAll,
  };
});

const effectiveTotal = computed(() => {
  const rawTotal = toNonNegInt(props.leases?.total);
  if (effectiveIncludeReleased.value) return rawTotal;
  const rawItems = Array.isArray(props.leases?.items) ? props.leases.items : [];
  const hiddenOnPage = Math.max(0, rawItems.length - visibleLeases.value.length);
  if (hiddenOnPage === 0) return rawTotal;
  if (!props.leaseState && !String(props.clientFilter ?? "").trim() && leaseSummary.value) {
    return Math.max(visibleLeases.value.length, leaseSummary.value.activeOccupied);
  }
  return Math.max(visibleLeases.value.length, rawTotal - hiddenOnPage);
});

const emit = defineEmits([
  "update:leaseState",
  "update:clientFilter",
  "update:includeReleased",
  "update:leasePage",
  "size-change",
  "sort-change",
  "reload",
  "open-inbox",
  "act-lease",
  "show-credentials",
]);

function applyQuickLeaseSort(sort, order) {
  emit("sort-change", { sort, order, sortBy: sort, sortOrder: order });
}

function onIncludeReleasedChange(nextVal) {
  const enabled = Boolean(nextVal);
  emit("update:includeReleased", enabled);
  if (!enabled && ARCHIVED_STATES.has(String(props.leaseState || "").trim().toLowerCase())) {
    emit("update:leaseState", "");
  }
  emit("update:leasePage", 1);
  emit("reload");
}

function onStateChange(nextValue) {
  const normalized = nextValue || "";
  if (ARCHIVED_STATES.has(normalized.toLowerCase()) && !props.includeReleased) {
    emit("update:includeReleased", true);
  }
  emit("update:leaseState", normalized);
  emit("update:leasePage", 1);
  emit("reload");
}

function onClientChange(nextValue) {
  emit("update:clientFilter", nextValue ?? "");
  emit("update:leasePage", 1);
  emit("reload");
}

function onPageChange(nextPage) {
  emit("update:leasePage", nextPage);
  emit("reload");
}
if (typeof watch === "function") {
  watch(
    () => visibleLeases.value.length,
    () => (typeof nextTick === "function" ? void nextTick(() => measureHorizontalOverflow()) : measureHorizontalOverflow()),
  );
}
</script>

<style scoped>
.pool-tab-panel { width: 100%; max-width: 100%; min-width: 0; box-sizing: border-box; }
.pool-toolbar { position: sticky; top: var(--admin-topbar-sticky-offset, 66px); z-index: 32; isolation: isolate; pointer-events: auto; display: flex; align-items: center; gap: 10px; flex-wrap: wrap; padding: 10px 12px; margin: 12px 0; }
.pool-toolbar .el-select { position: relative; z-index: 2; pointer-events: auto; width: 185px; }
.pool-include-switch { display: inline-flex; align-items: center; gap: 6px; font-size: 12.5px; color: var(--text-secondary); cursor: pointer; user-select: none; white-space: nowrap; }
:global(.pool-lease-filter-popper.el-popper) { z-index: 3200 !important; pointer-events: auto; }
.pool-toolbar__sort { margin-left: auto; }
.pool-lease-summary { font-size: 12.5px; color: var(--text-primary); padding: 4px 10px; border-radius: 999px; }
.pool-sort-scope { display: inline-flex; align-items: center; flex-wrap: wrap; gap: 6px; }
.pool-sort-scope__badge { display: inline-flex; align-items: center; min-height: 24px; padding: 2px 10px; border-radius: 999px; border: 1px solid color-mix(in srgb, var(--primary) 30%, var(--border)); background: var(--primary-soft); color: var(--primary); font-size: 12px; font-weight: 600; }
.pool-sort-scope__btn { padding: 2px 9px; min-height: 24px; border-radius: 999px; color: var(--text-secondary); font-size: 12px; cursor: pointer; }
.pool-sort-scope__btn:hover { color: var(--primary); border-color: var(--primary); }
.pool-concentration-bar { position: relative; z-index: 1; display: flex; align-items: center; flex-wrap: wrap; gap: 6px 10px; padding: 8px 12px; margin: 0 0 12px; border-radius: var(--lg-radius-md, 16px); font-size: 12px; color: var(--text-secondary); }
.pool-concentration-bar__chips { display: inline-flex; align-items: center; flex-wrap: wrap; gap: 6px; }
.pool-project-chip { padding: 2px 10px; border-radius: 999px; border: 1px solid color-mix(in srgb, var(--primary) 28%, var(--border)); color: var(--primary); font-size: 12px; font-weight: 560; cursor: pointer; }
.pool-project-chip:hover { background: var(--primary-soft); }
.pool-project-chip--subtle { border-color: var(--border); color: var(--text-secondary); }
.pool-table-viewport { position: relative; z-index: 1; }
.pool-table-viewport :deep(.el-loading-mask) { z-index: 12; }
.pool-disabled-action-slot { display: inline-flex; align-items: center; cursor: not-allowed; }
.pool-table-scroll { min-width: 0; max-width: 100%; overflow-x: auto; overscroll-behavior-x: contain; }
.pool-table-scroll .pool-table { width: 100%; }
@media (max-width: 900px) {
  .pool-toolbar.list-sticky-toolbar,
  .pool-toolbar { position: relative !important; top: auto !important; z-index: 2; }
}
.pool-subnote { color: var(--text-secondary); }
.pool-lease-project-cell {
  display: inline-flex;
  align-items: center;
  gap: 6px;
  flex-wrap: wrap;
}
.pool-tabular { font-variant-numeric: tabular-nums lining-nums; }
</style>
