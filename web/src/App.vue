<template>
  <el-config-provider :locale="epLocale">
    <div class="lg-sidebar-ambient" aria-hidden="true" />
    <PrismSplashOverlay />
    <router-view />
  </el-config-provider>
</template>

<script setup>
import enLocale from "element-plus/es/locale/lang/en";
import zhCn from "element-plus/es/locale/lang/zh-cn";
import { computed } from "vue";
import PrismSplashOverlay from "./components/common/PrismSplashOverlay.vue";
import { isEnglish } from "./i18n/index.js";

const epLocale = computed(() => (isEnglish.value ? enLocale : zhCn));
</script>
