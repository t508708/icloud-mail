<template>
  <div
    class="lg-glass-skeleton"
    :class="`lg-glass-skeleton--${variant}`"
    role="status"
    aria-busy="true"
    :aria-label="resolvedLabel"
  >
    <template v-if="variant === 'kpi-grid'">
      <div class="lg-glass-skeleton__grid">
        <div v-for="n in count" :key="n" class="lg-glass-skeleton__card lg-glass-skeleton__kpi">
          <div class="lg-glass-skeleton__bar" style="width: 42%; height: 14px" />
          <div class="lg-glass-skeleton__bar" style="width: 64%; height: 30px" />
          <div class="lg-glass-skeleton__bar" style="width: 82%; height: 12px" />
        </div>
      </div>
    </template>
    <template v-else-if="variant === 'detail'">
      <div class="lg-glass-skeleton__card lg-glass-skeleton__header">
        <div class="lg-glass-skeleton__bar" style="width: 38%; height: 22px" />
        <div class="lg-glass-skeleton__bar" style="width: 66%; height: 14px" />
      </div>
      <div class="lg-glass-skeleton__card lg-glass-skeleton__panel">
        <div v-for="n in rows" :key="n" class="lg-glass-skeleton__bar" :style="{ width: n % 2 === 0 ? '74%' : '92%', height: '16px' }" />
      </div>
    </template>
    <template v-else>
      <div class="lg-glass-skeleton__card lg-glass-skeleton__table">
        <div class="lg-glass-skeleton__bar" style="width: 100%; height: 34px" />
        <div v-for="n in rows" :key="n" class="lg-glass-skeleton__row">
          <div class="lg-glass-skeleton__bar" style="width: 34%; height: 15px" />
          <div class="lg-glass-skeleton__bar" style="width: 24%; height: 15px" />
          <div class="lg-glass-skeleton__bar" style="width: 18%; height: 15px" />
        </div>
      </div>
    </template>
  </div>
</template>

<script setup>
import { computed } from "vue";
import { tt } from "../../i18n/index.js";

const props = defineProps({
  variant: {
    type: String,
    default: "table", // 'kpi-grid' | 'table' | 'detail'
  },
  rows: {
    type: Number,
    default: 5,
  },
  count: {
    type: Number,
    default: 3,
  },
  label: {
    type: String,
    default: "",
  },
});

const resolvedLabel = computed(() => props.label || tt("加载中…", "Loading…"));
</script>

<style scoped>
.lg-glass-skeleton__grid {
  display: grid;
  grid-template-columns: repeat(auto-fit, minmax(220px, 1fr));
  gap: 14px;
}

.lg-glass-skeleton__kpi,
.lg-glass-skeleton__header,
.lg-glass-skeleton__panel,
.lg-glass-skeleton__table {
  display: grid;
  gap: 12px;
  padding: 18px;
  border-radius: var(--lg-radius-lg, 16px);
}

.lg-glass-skeleton__row {
  display: flex;
  align-items: center;
  justify-content: space-between;
  gap: 12px;
  padding: 6px 0;
}
</style>
