<template>
  <button
    v-if="visible"
    class="version-badge lg-conic-rim lg-tabular"
    type="button"
    aria-haspopup="dialog"
    :aria-label="label"
    :title="label"
    @click="openDialog"
  >
    <span>{{ version?.current_version || t("systemVersion.badge") }}</span>
    <i v-if="version?.has_update" aria-hidden="true" />
  </button>
</template>

<script setup>
import { computed } from "vue";
import { useSystemVersion } from "../../composables/useSystemVersion.js";
import { useI18n } from "../../i18n/index.js";

const { t } = useI18n();
const { visible, version, openDialog } = useSystemVersion();
const label = computed(() => [
  t("systemVersion.shortTitle"), version.value?.current_version,
  version.value?.has_update && t("systemVersion.available", { version: version.value.latest_version }),
].filter(Boolean).join(" · "));
</script>

<style scoped>
.version-badge {
  display: inline-flex; align-items: center; gap: 7px; max-width: 128px;
  min-height: 30px; padding: 5px 11px; border-radius: 999px; cursor: pointer;
  color: var(--el-color-primary); font: 650 12px/1.25 var(--el-font-family, system-ui);
  background: linear-gradient(155deg, var(--el-fill-color-blank), var(--primary-soft));
  border: 1px solid var(--lg-rim-mid-2, var(--el-border-color));
  box-shadow: inset 0 1px 1px #ffffff45, 0 3px 10px #175aba0d;
}
.version-badge:hover, .version-badge:focus-visible { border-color: currentColor; }
.version-badge span { white-space: nowrap; overflow: hidden; text-overflow: ellipsis; }
.version-badge i {
  position: relative;
  flex: none; width: 8px; height: 8px; border-radius: 50%; background: #f59e0b;
  box-shadow: 0 0 0 3px #f59e0b35;
}
.version-badge i::after {
  content: ""; position: absolute; inset: -3px; border-radius: inherit;
  border: 2px solid #f59e0b99; opacity: 0; pointer-events: none;
}
@media (prefers-reduced-motion: no-preference) {
  .version-badge i::after { animation: version-pulse 1.8s ease-out infinite; }
}
@keyframes version-pulse {
  from { transform: scale(0.6); opacity: 1; }
  to { transform: scale(1.6); opacity: 0; }
}
</style>
