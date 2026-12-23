<template>
  <main class="not-found-page">
    <div class="not-found-ambient" aria-hidden="true" />
    <div class="not-found-appearance">
      <LocaleSwitch />
      <ThemeControl />
    </div>
    <AppBrand :title="t('common.appName')" :subtitle="t('common.appTagline')" />
    <section class="not-found-panel lg-surface lg-tier-3 lg-crystal-panel lg-conic-rim" aria-labelledby="not-found-title">
      <el-icon :size="34" aria-hidden="true"><Warning /></el-icon>
      <h1 id="not-found-title">{{ t("notFound.title") }}</h1>
      <p>{{ t("notFound.description") }}</p>
      <el-button type="primary" :icon="Back" @click="returnHome">
        {{ t("notFound.backCockpit") }}
      </el-button>
    </section>
  </main>
</template>

<script setup>
import { Back, Warning } from "@element-plus/icons-vue";
import { useRouter } from "vue-router";

import AppBrand from "../components/AppBrand.vue";
import LocaleSwitch from "../components/LocaleSwitch.vue";
import ThemeControl from "../components/ThemeControl.vue";
import { useI18n } from "../i18n/index.js";

defineOptions({ name: "NotFoundView" });

const router = useRouter();
const { t } = useI18n();

function returnHome() {
  router.replace({ name: "cockpit" });
}
</script>

<style scoped>
.not-found-page {
  position: relative;
  width: 100%;
  max-width: 100%;
  box-sizing: border-box;
}

.not-found-ambient {
  position: fixed;
  inset: -80px;
  z-index: -1;
  pointer-events: none;
  background-color: var(--lg-canvas-bg);
  background-image: var(--lg-cockpit-aurora), var(--lg-canvas-ambient);
}
@media screen and (max-width: 1100px) { .not-found-ambient { display: none !important; background: none !important; } }

.not-found-appearance {
  position: absolute;
  right: 24px;
  top: 24px;
  display: inline-flex;
  align-items: center;
  gap: 8px;
}

.not-found-panel {
  width: min(100%, 460px);
  min-width: 0;
  padding: 24px;
  border-radius: 20px;
  border: 1px solid var(--lg-rim-mid-3, var(--glass-border));
}

@media (max-width: 480px) {
  .not-found-page {
    padding: 52px 14px 20px;
  }

  .not-found-appearance {
    right: 12px;
    top: 12px;
  }

  .not-found-panel {
    padding: 20px 18px;
    border-radius: 20px;
  }
}
</style>
