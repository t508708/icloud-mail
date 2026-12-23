<template>
  <nav
    v-if="total > 0 || loading"
    class="list-pagination lg-crystal-subrow"
    :class="{
      'is-initial-loading': loading && total <= 0,
      'is-refreshing': loading && total > 0,
    }"
    :aria-label="resolvedAriaLabel"
    :aria-busy="loading ? 'true' : undefined"
    aria-live="polite"
  >
    <span
      class="list-pagination__summary"
      :class="{ 'list-pagination__summary--skeleton': loading && total <= 0 }"
    >
      <template v-if="loading && total <= 0">{{ t("common.loading") }}</template>
      <template v-else>
        {{ tt(`共 ${total}${capped ? "+" : ""} 条`, `${total}${capped ? "+" : ""} total`) }}<small v-if="loading" class="list-pagination__refresh-note"> · {{ tt("刷新中…", "Refreshing…") }}</small>
      </template>
    </span>
    <template v-if="total > (visiblePageSizeOptions[0]?.value || 20) || page > 1 || (pageSize > 0 && total > pageSize)">
      <el-select
        class="list-pagination__size"
        :model-value="pageSize"
        :disabled="loading"
        :aria-label="t('pagination.pageSizeAria')"
        @change="handleSizeChange"
      >
        <el-option
          v-for="option in visiblePageSizeOptions"
          :key="option.value"
          :label="option.label"
          :value="option.value"
        />
      </el-select>
      <el-pagination
        v-if="pageSize > 0"
        background
        layout="prev, pager, next"
        :pager-count="5"
        :current-page="page"
        :page-size="pageSize"
        :total="total"
        :disabled="loading"
        @current-change="emit('change', $event)"
      />
    </template>
  </nav>
</template>

<script setup>
import { computed } from "vue";
import { useI18n } from "../i18n/index.js";

const props = defineProps({
  page: { type: Number, required: true },
  pageSize: { type: Number, default: 20 },
  pageSizes: { type: Array, default: null },
  total: { type: Number, required: true },
  loading: { type: Boolean, default: false },
  ariaLabel: { type: String, default: "" },
  allowAll: { type: Boolean, default: true },
  capped: { type: Boolean, default: false },
});

const { t, tt } = useI18n();

const resolvedAriaLabel = computed(() => props.ariaLabel || tt("列表分页", "Pagination"));

const pageSizeOptions = computed(() => [
  { label: t("pagination.perPage", { size: 20 }), value: 20 },
  { label: t("pagination.perPage", { size: 50 }), value: 50 },
  { label: t("pagination.perPage", { size: 100 }), value: 100 },
  { label: t("pagination.perPage", { size: 500 }), value: 500 },
  { label: t("pagination.perPage", { size: 1000 }), value: 1000 },
  { label: tt("全部显示", "Show all"), value: 0 },
]);

const visiblePageSizeOptions = computed(() => {
  const base = props.allowAll
    ? pageSizeOptions.value
    : pageSizeOptions.value.filter((option) => option.value > 0);
  if (Array.isArray(props.pageSizes) && props.pageSizes.length > 0) {
    const allowed = new Set(props.pageSizes.map((item) => Number(item)));
    const filtered = base.filter((option) => allowed.has(option.value));
    if (filtered.length > 0) return filtered;
  }
  return base;
});

const emit = defineEmits(["change", "size-change"]);

function handleSizeChange(value) {
  const nextPageSize = Number(value);
  if (visiblePageSizeOptions.value.some((option) => option.value === nextPageSize)) {
    emit("size-change", nextPageSize);
  }
}
</script>

<style scoped>
.list-pagination__summary {
  display: inline-flex;
  align-items: center;
  min-width: 72px;
  font-variant-numeric: tabular-nums;
}

.list-pagination__summary--skeleton {
  padding: 4px 12px;
  border-radius: 8px;
  background: var(--fill-subtle, rgba(148, 163, 184, 0.14));
  color: var(--text-secondary, rgba(100, 116, 139, 0.92));
  animation: list-pagination-pulse 1.6s ease-in-out infinite;
}

.list-pagination.is-refreshing .list-pagination__summary {
  opacity: 0.78;
  transition: opacity 0.18s ease;
}

.list-pagination__refresh-note {
  font-size: 12px;
  color: var(--text-tertiary, rgba(100, 116, 139, 0.85));
}

@keyframes list-pagination-pulse {
  0%,
  100% {
    opacity: 0.92;
  }
  50% {
    opacity: 0.52;
  }
}

@media (prefers-reduced-motion: reduce) {
  .list-pagination__summary--skeleton {
    animation: none;
  }
}
</style>
