<template>
  <el-dialog
    v-model="dialogOpen"
    :title="t('systemVersion.title')"
    class="lg-dialog-surface lg-tier-3"
    width="min(720px, calc(100vw - 24px))"
    top="6vh"
    append-to-body
    destroy-on-close
  >
    <SystemUpdatePanel embedded />
  </el-dialog>
</template>

<script setup>
import { useSystemVersion } from "../../composables/useSystemVersion.js";
import { useI18n } from "../../i18n/index.js";
import SystemUpdatePanel from "./SystemUpdatePanel.vue";

const { t } = useI18n();
const { dialogOpen } = useSystemVersion();
</script>
