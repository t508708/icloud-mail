<template>
  <div class="pool-tab-panel">
    <div class="pool-toolbar list-sticky-toolbar lg-crystal-bar lg-conic-rim">
      <el-select
        class="pool-state-select"
        :model-value="memberState"
        :placeholder="tt('全部状态', 'All States')"
        clearable
        :teleported="true"
        popper-class="pool-lease-filter-popper"
        @update:model-value="onStateChange"
      >
        <el-option
          v-for="s in ['available', 'leased', 'used', 'paused']"
          :key="s"
          :label="filterOptionStateName(s)"
          :value="s"
        />
      </el-select>
      <el-input
        :model-value="search"
        :placeholder="tt('搜索隐私邮箱…', 'Search alias…')"
        clearable
        @update:model-value="emit('update:search', $event)"
        @keyup.enter="triggerSearch"
      />
      <el-button @click="triggerSearch">{{ tt("搜索", "Search") }}</el-button>
      <el-button type="primary" @click="emit('open-enroll')">{{ tt("加入邮箱", "Enroll") }}</el-button>
      <div class="list-sort-bar pool-toolbar__sort" role="group" :aria-label="tt('库存排序', 'Sort inventory')">
        <span class="list-sort-bar__label">{{ tt("排序：", "Sort:") }}</span>
        <SortableColumnHeader
          :label="tt('ID', 'ID')"
          sort-key="id"
          :sort-by="sortBy"
          :sort-order="sortOrder"
          pill
          @sort-change="emit('sort-change', $event)"
        />
        <SortableColumnHeader
          :label="tt('主号', 'Account')"
          sort-key="account_email"
          :sort-by="sortBy"
          :sort-order="sortOrder"
          pill
          @sort-change="emit('sort-change', $event)"
        />
        <SortableColumnHeader
          :label="tt('派号状态', 'Pool Active')"
          sort-key="enabled"
          :sort-by="sortBy"
          :sort-order="sortOrder"
          pill
          @sort-change="emit('sort-change', $event)"
        />
      </div>
    </div>

    <div class="pool-scope-row">
      <p class="pool-scope-note field-help">
        <template v-if="hasMemberFilter && resolvedEnrolledTotal !== null">
          {{
            t(
              "poolSec.members.scopeFiltered",
              {
                matched: formatMemberCount(members.total),
                enrolled: formatMemberCount(resolvedEnrolledTotal),
              },
              `当前匹配 ${formatMemberCount(members.total)} 个 / 已入池共 ${formatMemberCount(resolvedEnrolledTotal)} 个`,
            )
          }}
        </template>
        <template v-else-if="hasMemberFilter">
          {{
            t(
              "poolSec.members.scopeFilteredNoTotal",
              {
                matched: formatMemberCount(members.total),
              },
              `当前匹配 ${formatMemberCount(members.total)} 个`,
            )
          }}
        </template>
        <template v-else>
          {{
            t(
              "poolSec.members.scopeAll",
              {
                total: formatMemberCount(members.total),
              },
              `已入池共 ${formatMemberCount(members.total)} 个`,
            )
          }}
        </template>
        <template v-if="scopeBreakdown.hasSplitFields">
          <template v-if="scopeBreakdown.unpooledEligibleCount > 0">
            · {{
              t("poolSec.members.scopeUnpooledEligible", {
                count: formatMemberCount(scopeBreakdown.unpooledEligibleCount),
              })
            }}
          </template>
          <template v-if="scopeBreakdown.suspendedCount > 0">
            · {{
              t("poolSec.members.scopeSuspended", {
                count: formatMemberCount(scopeBreakdown.suspendedCount),
              })
            }}
          </template>
          <template v-if="scopeBreakdown.disabledAliasCount > 0">
            · {{
              t(
                scopeBreakdown.disabledAliasCount === 1
                  ? "poolSec.members.scopeDisabledAliasOne"
                  : "poolSec.members.scopeDisabledAliases",
                {
                  count: formatMemberCount(scopeBreakdown.disabledAliasCount),
                },
              )
            }}
          </template>
        </template>
        <template v-else-if="scopeBreakdown.excludedInactiveCount > 0">
          · {{
            t("poolSec.members.scopeInactiveFallback", {
              count: formatMemberCount(scopeBreakdown.excludedInactiveCount),
            })
          }}
        </template>
      </p>
      <span
        v-if="allMembersUngrouped"
        class="pool-group-scope-chip lg-crystal-subrow"
        :title="tt('当前池内邮箱均使用默认共享池，未单独划分业务分组', 'All pool mailboxes share the default pool without custom groups')"
      >
        {{ tt("分组：全部（未设分组）", "Groups: All (Ungrouped)") }}
      </span>
    </div>

    <div class="pool-table-viewport">
      <p v-if="hasHorizontalOverflow && members.items && members.items.length > 0" class="pool-swipe-hint">{{ tt("↔ 左右滑动可查看全部列", "↔ Swipe horizontally for all columns") }}</p>
      <div v-if="isInitialLoading && (!members.items || members.items.length === 0)" class="pool-table-scroll lg-crystal-panel lg-conic-rim">
        <GlassSkeleton variant="table" :rows="6" :label="t('poolSec.members.loadingText', {}, '正在加载邮箱库存…')" />
      </div>
      <div v-else ref="tableScrollRef" class="pool-table-scroll lg-crystal-panel lg-conic-rim" role="region" :aria-label="t('poolSec.members.tableRegionAria', {}, '邮箱库存列表')" tabindex="0">
        <el-table
          :data="members.items"
          v-loading="loading"
          class="pool-table"
          :empty-text="
            isInitialLoading
              ? t('poolSec.members.loadingText', {}, '正在加载邮箱库存…')
              : t('poolSec.members.emptyText', {}, '暂无池内库存，请先添加主账号并加入隐私邮箱。')
          "
        >
          <el-table-column
            prop="address"
            :width="isNarrowViewport ? 136 : undefined"
            :min-width="isNarrowViewport ? 136 : 245"
            :fixed="isNarrowViewport ? 'left' : false"
          >
            <template #header>
              <SortableColumnHeader
                :label="t('poolSec.members.colAddress', {}, '隐私邮箱')"
                sort-key="address"
                :sort-by="sortBy"
                :sort-order="sortOrder"
                @sort-change="emit('sort-change', $event)"
              />
            </template>
            <template #default="{ row }">
              <div class="pool-address-cell">
                <span class="pool-address-cell__text" :title="row.address">{{ row.address }}</span>
                <CopyFeedbackButton
                  v-if="!isNarrowViewport"
                  :text="row.address"
                  :label="tt('复制', 'Copy')"
                  :copied-label="tt('已复制', 'Copied')"
                  :aria-label="`${tt('复制', 'Copy')} ${row.address}`"
                />
              </div>
            </template>
          </el-table-column>
          <el-table-column prop="group_name" :label="t('poolSec.members.colGroup', {}, '库存分组')" :width="isNarrowViewport ? 90 : undefined" :min-width="isNarrowViewport ? 90 : 120">
            <template #default="{ row }">
              <span v-if="resolveMemberGroupName(row)" class="pool-group-badge">
                {{ resolveMemberGroupName(row) }}
              </span>
              <span
                v-else
                class="pool-group-badge pool-group-badge--empty"
                :title="tt('未指定业务分组，归入默认共享池', 'No custom group assigned; uses default shared pool')"
              >
                {{ tt("未设分组", "Ungrouped") }}
              </span>
            </template>
          </el-table-column>
          <el-table-column :min-width="isNarrowViewport ? 114 : 196">
            <template #header>
              <SortableColumnHeader
                :label="tt('池分配状态', 'Pool Status')"
                sort-key="lease_state"
                :sort-by="sortBy"
                :sort-order="sortOrder"
                @sort-change="emit('sort-change', $event)"
              />
            </template>
            <template #default="{ row }">
              <div class="list-badge-group">
                <el-tag
                  :type="resolveMemberStateTagType(row)"
                  :title="resolveMemberStateHint(row)"
                  disable-transitions
                >
                  {{ resolveMemberStateLabel(row) }}
                </el-tag>
                <small v-if="resolveMemberSubnote(row)" class="pool-subnote">{{ resolveMemberSubnote(row) }}</small>
              </div>
            </template>
          </el-table-column>
          <el-table-column min-width="175">
            <template #header>
              <SortableColumnHeader
                :label="t('poolSec.members.colUpdatedAt', {}, '更新时间')"
                sort-key="updated_at"
                :sort-by="sortBy"
                :sort-order="sortOrder"
                @sort-change="emit('sort-change', $event)"
              />
            </template>
            <template #default="{ row }">
              <span class="pool-tabular">{{ formatPoolDate(row.updated_at) }}</span>
            </template>
          </el-table-column>
          <el-table-column class-name="pool-col-actions" align="center" header-align="center" :label="t('poolSec.members.colActions', {}, '操作')" width="128" :fixed="!isNarrowViewport && hasHorizontalOverflow ? 'right' : false">
            <template #default="{ row }">
              <el-dropdown trigger="click" :disabled="busy" @command="(command) => emit('member-action', command, row)">
                <el-button size="small" type="primary" plain :disabled="busy">{{ tt("操作", "Actions") }}</el-button>
                <template #dropdown>
                  <el-dropdown-menu>
                    <el-dropdown-item command="mail">{{ t("poolSec.members.mailBtn", {}, "邮件") }}</el-dropdown-item>
                    <el-dropdown-item command="credentials">{{ t("poolSec.members.credentialsBtn", {}, "凭据") }}</el-dropdown-item>
                    <el-dropdown-item v-if="row.state === 'available' || row.state === 'paused'" command="toggle">
                      {{ row.state === "paused" ? t("poolSec.members.resumeBtn", {}, "恢复") : t("poolSec.members.pauseBtn", {}, "暂停") }}
                    </el-dropdown-item>
                  </el-dropdown-menu>
                </template>
              </el-dropdown>
            </template>
          </el-table-column>
        </el-table>
      </div>

      <ListPagination
        class="lg-crystal-bar lg-conic-rim"
        :page="memberPage"
        :page-size="memberPageSize"
        :page-sizes="[20, 50, 100]"
        :allow-all="false"
        :total="members.total || 0"
        :loading="isInitialLoading || loading"
        :aria-label="t('poolSec.members.paginationAria', {}, '邮箱库存分页')"
        @change="onPageChange"
        @size-change="emit('size-change', $event)"
      />
    </div>
  </div>
</template>

<script setup>
import { computed, nextTick, watch } from "vue";
import * as i18nMod from "../../i18n/index.js";
import * as fmtMod from "../../utils/format.js";
import ListPagination from "../ListPagination.vue";
import SortableColumnHeader from "../SortableColumnHeader.vue";
import CopyFeedbackButton from "../common/CopyFeedbackButton.vue";
import GlassSkeleton from "../common/GlassSkeleton.vue";
import { formatPoolDate, stateType } from "../../composables/pool/usePoolHelpers.js";
import { resolvePoolMembersScopeBreakdown } from "../../utils/poolProjectOverview.js";
import { usePoolTableViewport } from "./usePoolTableViewport.js";

const _i18n =
  typeof i18nMod !== "undefined" && typeof i18nMod.useI18n === "function"
    ? i18nMod.useI18n()
    : null;
const t = _i18n
  ? _i18n.t
  : (k, p = {}, fb = "") =>
      String(fb || k).replace(/\{(\w+)\}/g, (_, m) => (p && p[m] !== undefined ? p[m] : `{${m}}`));
const tt =
  _i18n && typeof _i18n.tt === "function"
    ? _i18n.tt
    : (zh, en) => (_i18n?.isEnglish?.value ? en : zh);

const { tableScrollRef, isNarrowViewport, hasHorizontalOverflow, measureHorizontalOverflow } = usePoolTableViewport();

const props = defineProps({
  members: { type: Object, required: true },
  enrolledTotal: { type: Number, default: null },
  loaded: { type: Boolean, default: true },
  loading: { type: Boolean, default: false },
  busy: { type: Boolean, default: false },
  memberState: { type: String, default: "" },
  search: { type: String, default: "" },
  memberPage: { type: Number, default: 1 },
  memberPageSize: { type: Number, default: 50 },
  sortBy: { type: String, default: "" },
  sortOrder: { type: String, default: "" },
});

function filterOptionStateName(state) {
  const key = String(state || "").trim().toLowerCase();
  const map = {
    available: tt("可分配", "Available"),
    leased: tt("租用中", "Leased"),
    used: tt("已领用", "Claimed"),
    paused: tt("池内停派", "Pool Paused"),
  };
  return map[key] || state || "—";
}

function resolveAliasEnabledFlag(row) {
  const raw = row?.alias_enabled ?? row?.aliasEnabled;
  return typeof raw === "boolean" ? raw : null;
}

function resolveMemberStateLabel(row) {
  const key = String(row?.state || "").trim().toLowerCase();
  const aliasEnabled = resolveAliasEnabledFlag(row);
  if (key === "used") {
    return aliasEnabled === false
      ? tt("已领用（别名已停用）", "Claimed (Alias Disabled)")
      : tt("已领用", "Claimed");
  }
  const zhLabel = String(row?.pool_status_label ?? row?.poolStatusLabel ?? "").trim();
  const enLabel = String(row?.pool_status_label_en ?? row?.poolStatusLabelEn ?? "").trim();
  if (zhLabel || enLabel) {
    return tt(zhLabel || enLabel, enLabel || zhLabel);
  }
  const poolAssignable = row?.pool_assignable ?? row?.poolAssignable;
  if (key === "paused" || key === "disabled" || (poolAssignable === false && key === "available")) {
    if (aliasEnabled === false) {
      return tt("别名已停用", "Alias Disabled");
    }
    return tt("池内停派（别名启用）", "Pool Paused (Alias Active)");
  }
  const map = {
    available: tt("可分配", "Available"),
    leased: tt("租用中", "Leased"),
    cooling: tt("冷却中", "Cooling"),
    retired: tt("已退役", "Retired"),
  };
  return map[key] || row?.state || "—";
}

function resolveMemberStateTagType(row) {
  const aliasEnabled = resolveAliasEnabledFlag(row);
  const key = String(row?.state || "").trim().toLowerCase();
  if (aliasEnabled === false) return "info";
  if (key === "paused" || key === "disabled" || row?.pool_assignable === false) {
    if (key === "leased" || key === "used") return stateType(row?.state);
    return "warning";
  }
  return stateType(row?.state);
}

function resolveMemberStateHint(row) {
  const aliasEnabled = resolveAliasEnabledFlag(row);
  const key = String(row?.state || "").trim().toLowerCase();
  if (aliasEnabled === false) {
    return tt("该 Apple 别名本身处于停用状态，池内不参与派号", "Apple alias is disabled and excluded from pool assignment");
  }
  if (row?.enabled === false) {
    return tt("所属主账号已停用，池内暂不参与派号", "Parent account is disabled; excluded from pool assignment");
  }
  if (key === "leased") {
    return tt("当前处于租用锁定中，不可重复分配", "Currently leased and locked from reassignment");
  }
  if (key === "used") {
    return tt("该隐私邮箱已被业务占用消费，不再参与新分配", "Claimed and consumed; excluded from new pool assignments");
  }
  if (key === "paused" || key === "disabled" || (row?.pool_assignable === false && key === "available")) {
    return tt("仅在邮箱池暂停新分配，Apple 别名本身仍正常启用收信", "Paused for new pool assignments only; Apple alias remains active for mail");
  }
  return tt("邮箱池分配状态", "Mailbox pool assignment status");
}

function resolveMemberSubnote(row) {
  const hasExplicitLabel = Boolean(
    String(row?.pool_status_label ?? row?.poolStatusLabel ?? row?.pool_status_label_en ?? "").trim(),
  );
  const aliasEnabled = resolveAliasEnabledFlag(row);
  const key = String(row?.state || "").trim().toLowerCase();
  if (key === "used") {
    return "";
  }
  if (aliasEnabled === false) {
    return hasExplicitLabel ? "" : tt("Apple 别名已停用", "Apple alias disabled");
  }
  if (row?.account_enabled === false || row?.accountEnabled === false) {
    return tt("所属主号已停用", "Parent account disabled");
  }
  if (!row?.enabled && key !== "paused" && key !== "disabled" && !hasExplicitLabel) {
    return aliasEnabled === true
      ? tt("暂停派号 · 别名仍启用", "Pool paused · Alias active")
      : tt("池内未启用派号", "Not assignable in pool");
  }
  return "";
}

const hasMemberFilter = computed(
  () => Boolean(props.memberState || String(props.search || "").trim()),
);
const scopeBreakdown = computed(() => resolvePoolMembersScopeBreakdown(props.members));
const resolvedEnrolledTotal = computed(() => {
  if (props.enrolledTotal !== null && Number.isFinite(Number(props.enrolledTotal))) {
    return Math.max(0, Math.trunc(Number(props.enrolledTotal)));
  }
  return hasMemberFilter.value ? null : Math.max(0, Math.trunc(Number(props.members?.total) || 0));
});

function formatMemberCount(val) {
  const n = Math.max(0, Math.trunc(Number(val) || 0));
  return typeof fmtMod !== "undefined" && typeof fmtMod.formatNumber === "function"
    ? fmtMod.formatNumber(n)
    : n.toLocaleString("zh-CN");
}

const isInitialLoading = computed(
  () =>
    !props.loaded ||
    (props.loading && (props.members?.total ?? 0) <= 0 && !(props.members?.items?.length > 0)),
);

const emit = defineEmits([
  "update:memberState",
  "update:search",
  "update:memberPage",
  "size-change",
  "sort-change",
  "reload",
  "open-enroll",
  "open-inbox",
  "show-credentials",
  "toggle-member",
  "member-action",
]);

const allMembersUngrouped = computed(
  () =>
    Array.isArray(props.members?.items) &&
    props.members.items.length > 0 &&
    props.members.items.every((row) => !resolveMemberGroupName(row)),
);

if (typeof watch === "function") {
  watch(
    () => props.members?.items?.length,
    () => {
      if (typeof nextTick === "function") void nextTick(() => measureHorizontalOverflow());
      else measureHorizontalOverflow();
    },
  );
}
function resolveMemberGroupName(row) {
  const raw = String(row?.group_name ?? row?.groupName ?? "").trim();
  if (!raw || raw.toLowerCase() === "default") return "";
  return raw;
}

function onStateChange(nextValue) {
  emit("update:memberState", nextValue || "");
  emit("update:memberPage", 1);
  emit("reload");
}

function triggerSearch() {
  emit("update:memberPage", 1);
  emit("reload");
}

function onPageChange(nextPage) {
  emit("update:memberPage", nextPage);
  emit("reload");
}
</script>

<style scoped>
.pool-scope-row {
  display: flex;
  align-items: center;
  flex-wrap: wrap;
  gap: 6px 10px;
  margin: 0 2px 10px;
}
.pool-scope-note {
  margin: 0;
  font-size: 12.5px;
}
.pool-group-scope-chip {
  display: inline-flex;
  align-items: center;
  padding: 1px 9px;
  border-radius: 999px;
  color: var(--text-muted, var(--text-secondary));
  font-size: 11.5px;
  line-height: 18px;
}
.pool-tab-panel {
  width: 100%;
  max-width: 100%;
  min-width: 0;
  box-sizing: border-box;
}
.pool-toolbar {
  position: relative;
  z-index: 32;
  isolation: isolate;
  display: flex;
  align-items: center;
  gap: 10px;
  flex-wrap: wrap;
  padding: 10px 12px;
  margin: 12px 0;
  pointer-events: auto;
}
.pool-toolbar::before,
.pool-toolbar::after {
  pointer-events: none !important;
}
.pool-toolbar > *,
.pool-state-select,
.pool-toolbar :deep(.el-select__wrapper),
.pool-toolbar :deep(.el-input__wrapper) {
  position: relative;
  z-index: 4;
  pointer-events: auto !important;
}
.pool-toolbar .el-select,
.pool-toolbar .el-input {
  width: 210px;
}
.pool-toolbar__sort {
  margin-left: auto;
}
.pool-table-viewport {
  display: flex;
  flex-direction: column;
  gap: 14px;
  padding-bottom: 16px;
}
.pool-table-viewport :deep(.list-pagination) {
  position: static !important;
  bottom: auto !important;
  margin-top: 12px !important;
}
.pool-swipe-hint {
  margin: 0 2px -6px;
  font-size: 12px;
  color: var(--text-muted, var(--text-secondary));
}
.pool-table-scroll {
  min-width: 0;
  max-width: 100%;
  overflow-x: auto;
  overscroll-behavior-x: contain;
}
.pool-table-scroll .pool-table {
  width: 100%;
}
.pool-address-cell { display: flex; align-items: center; justify-content: space-between; gap: 8px; width: 100%; min-width: 0; }
.pool-address-cell__text { flex: 1 1 auto; min-width: 0; overflow: hidden; text-overflow: ellipsis; white-space: nowrap; }
.pool-address-cell :deep(.lg-copy-btn) { flex-shrink: 0; }
.pool-table-scroll :deep(.el-table:is(.is-scrolling-right, .is-scrolling-middle) th.el-table-fixed-column--left),
.pool-table-scroll :deep(.el-table:is(.is-scrolling-right, .is-scrolling-middle) td.el-table-fixed-column--left),
.pool-table-scroll :deep(.el-table:is(.is-scrolling-left, .is-scrolling-middle) th.el-table-fixed-column--right),
.pool-table-scroll :deep(.el-table:is(.is-scrolling-left, .is-scrolling-middle) td.el-table-fixed-column--right) {
  background: var(--lg-table-sticky-occlude-bg, var(--lg-table-fixed-glass-bg));
}
.pool-table-scroll :deep(.el-table:is(.is-scrolling-right, .is-scrolling-middle) .el-table__body tr:hover > td.el-table-fixed-column--left),
.pool-table-scroll :deep(.el-table:is(.is-scrolling-left, .is-scrolling-middle) .el-table__body tr:hover > td.el-table-fixed-column--right) {
  background: var(--lg-table-sticky-occlude-hover-bg, var(--lg-table-fixed-glass-hover-bg));
}
.pool-table-scroll :deep(.el-table:is(.is-scrolling-right, .is-scrolling-middle) .el-table-fixed-column--left.is-last-column) {
  border-right: 1px solid var(--border);
}
.pool-table-scroll :deep(.el-table-fixed-column--left .cell) {
  overflow-wrap: anywhere;
  word-break: break-word;
}
.pool-group-badge {
  display: inline-flex;
  align-items: center;
  max-width: 100%;
  min-height: 22px;
  padding: 1px 9px;
  border-radius: 999px;
  border: 1px solid color-mix(in srgb, var(--primary) 26%, var(--border));
  background: var(--primary-soft);
  color: var(--primary);
  font-size: 12px;
  font-weight: 560;
  line-height: 18px;
  white-space: normal;
  overflow-wrap: anywhere;
}
@media (max-width: 900px) {
  .pool-toolbar.list-sticky-toolbar,
  .pool-toolbar {
    position: relative !important;
    top: auto !important;
    z-index: 2;
  }
  .pool-table-viewport {
    padding-bottom: 56px;
  }
  .pool-table-scroll :deep(.el-table .cell) {
    padding-left: 8px;
    padding-right: 8px;
  }
  .pool-group-badge {
    padding: 1px 6px;
    font-size: 11px;
    white-space: nowrap;
  }
}
.pool-group-badge--empty {
  border-color: var(--border);
  background: transparent;
  color: var(--text-muted);
  font-weight: 450;
}
.pool-subnote {
  color: var(--text-secondary);
}
.pool-tabular {
  font-variant-numeric: tabular-nums lining-nums;
}
</style>
