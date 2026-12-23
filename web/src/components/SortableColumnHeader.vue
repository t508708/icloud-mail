<template>
  <span
    class="sortable-column-header"
    :class="{
      'is-active': isActive,
      'is-pill': pill,
      'is-disabled': disabled,
      'is-center': align === 'center',
      'is-right': align === 'right',
    }"
    role="button"
    :tabindex="disabled ? -1 : 0"
    :title="sortTitle"
    :aria-sort="ariaSort"
    :aria-disabled="disabled ? 'true' : undefined"
    @click.stop="handleTrigger"
    @keydown.enter.prevent="handleTrigger"
    @keydown.space.prevent="handleTrigger"
  >
    <span class="sortable-column-header__label">{{ label }}</span>
    <span class="sortable-column-header__arrows" aria-hidden="true">
      <svg class="sortable-column-header__icon" viewBox="0 0 10 14" focusable="false">
        <path
          class="sortable-column-header__caret"
          :class="{ 'is-lit': isActive && normalizedOrder === 'asc' }"
          d="M5 1.5L8.6 5.5H1.4L5 1.5Z"
        />
        <path
          class="sortable-column-header__caret"
          :class="{ 'is-lit': isActive && normalizedOrder === 'desc' }"
          d="M5 12.5L1.4 8.5H8.6L5 12.5Z"
        />
      </svg>
    </span>
  </span>
</template>

<script setup>
import { computed } from "vue";
import * as i18nMod from "../i18n/index.js";
import { cycleSortState, normalizeSortOrder, resolveAriaSort } from "../utils/listSort.js";
import "../styles/list-standard.css";

const { t } =
  typeof i18nMod !== "undefined" && typeof i18nMod.useI18n === "function"
    ? i18nMod.useI18n()
    : { t: (_k, _p, fb) => fb || "" };

const props = defineProps({
  label: { type: String, required: true },
  sortKey: { type: String, required: true },
  sortBy: { type: String, default: "" },
  sortOrder: { type: String, default: "" },
  activeSort: { type: String, default: "" },
  activeOrder: { type: String, default: "" },
  align: { type: String, default: "left" },
  pill: { type: Boolean, default: false },
  disabled: { type: Boolean, default: false },
});

const emit = defineEmits(["sort-change"]);
const currentSortBy = computed(() => props.sortBy || props.activeSort || "");
const normalizedOrder = computed(() => normalizeSortOrder(props.sortOrder || props.activeOrder, ""));
const isActive = computed(
  () => Boolean(props.sortKey) && currentSortBy.value === props.sortKey && Boolean(normalizedOrder.value),
);
const ariaSort = computed(() => resolveAriaSort(currentSortBy.value, normalizedOrder.value, props.sortKey));
const sortTitle = computed(() => {
  if (props.disabled) return undefined;
  if (!isActive.value) return t("poolSec.table.sortDesc", {}, "点击排序");
  return normalizedOrder.value === "desc"
    ? t("poolSec.table.sortAsc", {}, "点击按升序排列")
    : t("poolSec.table.sortClear", {}, "点击取消排序");
});

function handleTrigger() {
  if (props.disabled || !props.sortKey) return;
  emit("sort-change", cycleSortState(currentSortBy.value, normalizedOrder.value, props.sortKey));
}
</script>

<style scoped>
.sortable-column-header {
  display: flex;
  align-items: center;
  gap: 4px;
  width: 100%;
  max-width: 100%;
  min-width: 0;
  min-height: 26px;
  cursor: pointer;
  user-select: none;
  border-radius: 6px;
  padding: 2px 4px;
  margin: -2px -4px;
  color: inherit;
  font: inherit;
  transition: color 0.15s ease, background-color 0.15s ease, border-color 0.15s ease;
}
.sortable-column-header.is-center { justify-content: center; }
.sortable-column-header.is-right { justify-content: flex-end; }
.sortable-column-header.is-pill {
  display: inline-flex;
  width: auto;
  min-height: 0;
  margin: 0;
  padding: 3px 8px;
  font-size: 12px;
  font-weight: 600;
  border-radius: 999px;
  border: 1px solid var(--border);
  background: var(--surface-muted, transparent);
  color: var(--text-secondary);
}
.sortable-column-header:hover:not(.is-disabled) {
  color: var(--text-primary);
  background: var(--row-hover, transparent);
}
.sortable-column-header.is-active { color: var(--accent, var(--el-color-primary)); }
.sortable-column-header.is-pill.is-active { border-color: var(--accent, var(--el-color-primary)); }
.sortable-column-header:focus-visible {
  outline: 2px solid var(--accent, var(--el-color-primary));
  outline-offset: 1px;
}
.sortable-column-header.is-disabled { cursor: not-allowed; opacity: 0.55; }
.sortable-column-header__label { overflow: hidden; text-overflow: ellipsis; white-space: nowrap; }
.sortable-column-header__arrows { display: inline-flex; align-items: center; flex-shrink: 0; }
.sortable-column-header__icon { width: 9px; height: 12px; }
.sortable-column-header__caret { fill: currentColor; opacity: 0.28; transition: opacity 0.15s ease; }
.sortable-column-header__caret.is-lit { opacity: 1; }
</style>
