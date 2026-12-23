<template>
  <div class="family-compact-table-wrap lg-tabular" :aria-busy="loading">
    <table class="family-compact-table">
      <thead>
        <tr>
          <th
            v-for="col in columns"
            :key="col.key"
            scope="col"
            :class="cellAlignClass(col)"
            :style="headerColStyle(col)"
          >
            <SortableColumnHeader
              v-if="col.sortableKey"
              :label="col.title ?? ''"
              :sort-key="col.sortableKey"
              :sort-by="sortBy"
              :sort-order="sortOrder"
              :align="col.align || 'left'"
              @sort-change="handleSortChange"
            />
            <span v-else class="family-compact-table__th-label">{{ col.title ?? "" }}</span>
          </th>
        </tr>
      </thead>
      <tbody>
        <tr
          v-for="(row, rowIndex) in data"
          :key="resolveRowKey(row, rowIndex)"
          class="family-compact-table__row"
          :class="{
            'family-compact-table__row--tree-child': row?._treeDepth === 1,
            'family-compact-table__row--disabled': row?.enabled === false,
          }"
          :data-row-kind="rowKindOf(row)"
          :data-tree-role="row?._treeRole || ''"
        >
          <td
            v-for="col in columns"
            :key="col.key"
            :class="[cellAlignClass(col), col.key === 'actions' ? 'family-compact-table__actions-cell' : '']"
          >
            <div class="family-compact-table__cell" :class="cellAlignClass(col)">
              <slot name="cell" :column="col" :row="row" :row-data="row" :row-index="rowIndex">
                {{ row?.[col.key] ?? "" }}
              </slot>
            </div>
          </td>
        </tr>
      </tbody>
    </table>

    <div
      v-if="loading"
      class="family-compact-table__loading"
      role="status"
      aria-live="polite"
    >
      <el-icon class="is-loading" :size="20">
        <Loading />
      </el-icon>
      <span>{{ t("poolSec.table.loading", {}, "加载中…") }}</span>
    </div>
  </div>
</template>

<script setup>
import { Loading } from "@element-plus/icons-vue";
import { useI18n } from "../../i18n/index.js";
import SortableColumnHeader from "../SortableColumnHeader.vue";
import { isFamilyInGroupRow, isPrimaryFamilyOverviewRow } from "./familyOverviewHelpers.js";

defineOptions({ name: "FamilyAdaptiveTable", inheritAttrs: false });

const _i18n = useI18n();
const t = _i18n.t;

const props = defineProps({
  columns: { type: Array, required: true },
  data: { type: Array, required: true },
  rowKey: { type: [String, Number, Symbol], default: "accountId" },
  loading: { type: Boolean, default: false },
  sortBy: { type: String, default: "" },
  sortOrder: { type: String, default: "" },
});

const emit = defineEmits(["sort-change"]);

function handleSortChange(payload) {
  emit("sort-change", payload);
}

function resolveRowKey(row, index) {
  const key = row?.[props.rowKey];
  return key !== undefined && key !== null ? key : index;
}

function rowKindOf(row) {
  if (isPrimaryFamilyOverviewRow(row)) return "primary";
  if (isFamilyInGroupRow(row)) return "member";
  return "standalone";
}

function cellAlignClass(col) {
  if (col?.align === "center") return "is-center";
  if (col?.align === "right") return "is-right";
  return "is-left";
}

function headerColStyle(col) {
  if (col?.key === "actions") return { minWidth: "152px" };
  const minW = Number(col?.minWidth) || 0;
  if (minW <= 0) return undefined;
  return { minWidth: `${Math.min(minW, 172)}px` };
}
</script>

<style scoped>
.family-compact-table-wrap {
  position: relative;
  width: 100%;
  height: auto;
  overflow-x: auto;
  overflow-y: visible;
  font-size: 13px;
  font-variant-numeric: tabular-nums lining-nums;
}

.family-compact-table {
  width: 100%;
  border-collapse: collapse;
  border-spacing: 0;
  table-layout: auto;
  background: transparent;
}

.family-compact-table thead tr {
  background: var(--lg-table-head-bg, var(--table-header));
  border-bottom: 1px solid var(--lg-row-border, var(--border));
}

.family-compact-table th {
  padding: 9px 10px;
  font-size: 12px;
  font-weight: 650;
  line-height: 1.35;
  color: var(--lg-text-strong, var(--text));
  text-align: left;
  white-space: nowrap;
  background: transparent;
}

.family-compact-table th :deep(button),
.family-compact-table th :deep(.sortable-header) {
  color: var(--lg-text-strong, var(--text));
}

.family-compact-table th.is-center {
  text-align: center;
}

.family-compact-table th.is-right {
  text-align: right;
}

.family-compact-table__th-label {
  display: inline-block;
}

.family-compact-table__row {
  background-color: var(--lg-table-row-bg, var(--lg-row-bg, transparent));
  border-bottom: 1px solid var(--lg-row-border, var(--border));
  transition: background-color 0.14s ease;
}

.family-compact-table__row:nth-child(even) {
  background-color: var(--lg-table-row-stripe-bg, var(--lg-table-row-bg, var(--lg-row-bg, transparent)));
}

.family-compact-table__row:hover {
  background-color: var(--lg-table-row-hover-bg, var(--lg-row-hover-bg, var(--row-hover)));
}

.family-compact-table__row--tree-child {
  background-color: color-mix(in srgb, var(--text) 2.5%, transparent);
}

.family-compact-table__row--disabled {
  opacity: 0.56;
}

.family-compact-table__row:last-child {
  border-bottom: none;
}

.family-compact-table td {
  padding: 9px 10px;
  vertical-align: middle;
  background: transparent;
}

.family-compact-table__actions-cell {
  white-space: nowrap;
  padding-right: 12px;
}

.family-compact-table__cell {
  display: flex;
  align-items: center;
  width: 100%;
  min-width: 0;
}

.family-compact-table__cell.is-center {
  justify-content: center;
}

.family-compact-table__cell.is-right {
  justify-content: flex-end;
}

.family-compact-table__loading {
  position: absolute;
  inset: 0;
  z-index: 3;
  display: flex;
  align-items: center;
  justify-content: center;
  flex-direction: column;
  gap: 6px;
  color: var(--lg-text-body, var(--text-secondary));
  font-size: 12px;
  background: var(--loading-mask);
}
</style>
