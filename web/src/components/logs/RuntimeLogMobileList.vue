<template>
  <div class="mobile-record-list" :class="'lg-crystal-tray'" :aria-busy="loading">
    <article v-for="log in logs" :key="log.id" class="mobile-record lg-crystal-card lg-conic-rim">
      <header class="mobile-record__header">
        <div class="primary-stack">
          <strong class="runtime-log-source">{{ formatRuntimeLogSourceLabel(log.source) }}</strong>
          <small class="runtime-log-tabular">{{ formatTime(log.time, { seconds: true }) }}</small>
        </div>
        <el-tag
          class="runtime-log-level"
          :type="runtimeLogLevelMeta(log.level).type"
          effect="plain"
          size="small"
        >
          {{ runtimeLogLevelMeta(log.level).label }}
        </el-tag>
      </header>
      <p class="runtime-log-mobile-message">{{ formatRuntimeLogListMessage(log) }}</p>
      <dl class="mobile-kv-list lg-crystal-subrow">
        <div>
          <dt>{{ t("recordsSec.colAccount") }}</dt>
          <dd>{{ accountLabel(log.accountId) }}</dd>
        </div>
        <div>
          <dt>{{ t("recordsSec.colRequestId") }}</dt>
          <dd><code class="runtime-log-request-id">{{ log.requestId || "-" }}</code></dd>
        </div>
      </dl>
      <footer class="mobile-record__actions">
        <el-button :icon="View" @click="emit('select', log)">
          {{ t("recordsSec.viewDetailBtn") }}
        </el-button>
      </footer>
    </article>
  </div>
</template>

<script setup>
import { View } from "@element-plus/icons-vue";

import { useI18n } from "../../i18n/index.js";
import { formatTime } from "../../utils/format.js";
import {
  formatRuntimeLogListMessage,
  formatRuntimeLogSourceLabel,
  runtimeLogLevelMeta,
} from "../../utils/runtimeLogs.js";

const { t } = useI18n();

defineProps({
  logs: { type: Array, default: () => [] },
  loading: { type: Boolean, default: false },
  accountLabel: { type: Function, required: true },
});

const emit = defineEmits(["select"]);
</script>

<style scoped>
.runtime-log-tabular {
  font-variant-numeric: tabular-nums;
}

.runtime-log-level {
  min-width: 48px;
  justify-content: center;
  white-space: nowrap;
}

.runtime-log-source,
.runtime-log-request-id {
  overflow-wrap: anywhere;
}

.runtime-log-mobile-message {
  margin: 0;
  padding: 12px 14px;
  color: var(--text);
  line-height: 1.55;
  overflow-wrap: anywhere;
  border-top: 1px solid var(--border);
  border-bottom: 1px solid var(--border);
}
</style>
