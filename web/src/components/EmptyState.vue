<template>
  <div class="empty-state lg-empty-glass lg-crystal-card lg-conic-rim lg-motion-enter lg-tabular" role="status">
    <span class="empty-state__halo" aria-hidden="true">
      <el-icon :size="24" aria-hidden="true"><MessageBox /></el-icon>
    </span>
    <component :is="level" class="empty-state__title">{{ title }}</component>
    <p v-if="description">{{ description }}</p>
    <div v-if="$slots.default" class="empty-state__action"><slot /></div>
  </div>
</template>

<script setup>
import { MessageBox } from "@element-plus/icons-vue";

defineProps({
  title: { type: String, required: true },
  description: { type: String, default: "" },
  level: { type: String, default: "h2" },
});
</script>

<style scoped>
.empty-state {
  padding: 24px 20px;
  border-radius: 16px;
  color: var(--lg-text-body, var(--text-secondary));
}

.empty-state__halo {
  display: inline-grid;
  place-items: center;
  width: 48px;
  height: 48px;
  border-radius: 12px;
  background: var(--lg-info-bg);
  border: 1px solid var(--lg-info-rim);
  color: var(--lg-info-fg);
  box-shadow: var(--lg-spec-top-2);
}

.empty-state__title {
  margin-top: 12px;
  color: var(--lg-text-strong, var(--text));
  font-size: 15px;
  font-weight: 660;
}

.empty-state p {
  color: var(--lg-text-body, var(--text-secondary));
  font-size: 13px;
  line-height: 1.5;
}
</style>
