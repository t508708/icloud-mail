<template>
  <section
    v-if="visible"
    class="data-panel alias-deletion-progress lg-crystal-panel lg-conic-rim"
    :class="{ 'lg-completed-item': job?.status === 'completed' }"
    :aria-label="t('aliasesSec.deletion.sectionAria')"
  >
    <div class="alias-deletion-progress__header">
      <strong>{{ t("aliasesSec.deletion.title") }}</strong>
      <CompletionBadge
        v-if="job?.status === 'completed'"
        :timestamp="job.finishedAt || job.finished_at || job.completedAt || job.completed_at || job.updatedAt || job.updated_at"
        :fallback-zh="statusLabel"
        :fallback-en="statusLabel"
        :just-completed="deletionShimmer.isShining(job.jobId || 'current')"
      />
      <el-tag v-else :type="statusType">{{ statusLabel }}</el-tag>
      <el-button
        :loading="state.checking"
        :disabled="state.submitting"
        @click="$emit('refresh')"
      >{{ t("aliasesSec.deletion.refreshBtn") }}</el-button>
      <el-button
        v-if="job?.status === 'completed' || job?.status === 'interrupted'"
        text
        :disabled="state.uncertain"
        :aria-label="t('aliasesSec.deletion.closeAria')"
        @click="visibility.dismiss()"
      >{{ t("aliasesSec.deletion.closeBtn") }}</el-button>
    </div>
    <template v-if="job">
      <p role="status" aria-live="polite" aria-atomic="true">
        {{ t("aliasesSec.deletion.summaryLine", job) }}
        <span v-if="job.deferred">{{ t("aliasesSec.deletion.deferredSuffix", { deferred: job.deferred }) }}</span>
      </p>
      <el-progress :percentage="percentage" :show-text="false" :aria-label="t('aliasesSec.deletion.progressAria')" />
      <p v-if="isAliasDeletionJobActive(job)">{{ t("aliasesSec.deletion.activeHint") }}</p>
      <div v-if="waits.length" class="alias-deletion-progress__waits lg-crystal-subrow" role="status">
        <strong>{{ t("aliasesSec.deletion.rateLimitTitle") }}</strong>
        <p v-for="wait in waits" :key="`${wait.accountId}:${wait.aliasId}:${wait.operation}`">
          {{ t("aliasesSec.deletion.accountIdLabel", { id: wait.accountId }) }} · {{ formatOperationLabel(wait.operation) }}
          · {{ t("aliasesSec.deletion.retryEtaLabel", { time: formatTime(wait.retryAt, { seconds: true }) }) }}
          · {{ t("aliasesSec.deletion.retryCountLabel", { attempt: wait.attempt, max: wait.maxAttempts }) }}
        </p>
      </div>
    </template>
    <p v-if="state.recovering" role="status">{{ t("aliasesSec.deletion.recoveringHint") }}</p>
    <p v-if="state.uncertain" role="status">
      {{ t("aliasesSec.deletion.uncertainHint") }}
      <span v-if="state.error?.message">{{ state.error.message }}</span>
    </p>
    <p v-if="job?.status === 'interrupted'">
      {{ t("aliasesSec.deletion.interruptedHint") }}
    </p>
    <div v-if="state.unmatched">
      <p>{{ t("aliasesSec.deletion.unmatchedLead") }} {{ t("aliasesSec.deletion.unmatchedActionHint") }}</p>
      <el-button :disabled="state.checking" @click="$emit('acknowledge')">{{ t("aliasesSec.deletion.acknowledgeBtn") }}</el-button>
    </div>
    <div v-if="recentFailures.length" class="alias-deletion-progress__failures lg-crystal-subrow">
      <strong>{{ t("aliasesSec.deletion.recentFailuresTitle", { count: recentFailures.length }) }}</strong>
      <p v-for="result in recentFailures" :key="result.id">
        {{ result.address || `ID ${result.id}` }}{{ isEnglish ? ": " : "：" }}{{ localizeResult(formatAliasDeletionResultMessage(result)) }}
      </p>
    </div>
    <details v-if="job?.results?.length" @toggle="resultsExpanded = $event.target.open">
      <summary>{{ t("aliasesSec.deletion.resultsSummary", { count: job.results.length }) }}</summary>
      <ul v-if="resultsExpanded" class="alias-deletion-progress__results">
        <li v-for="result in job.results" :key="result.id">
          {{ result.address || `ID ${result.id}` }}{{ isEnglish ? ": " : "：" }}{{ localizeResult(formatAliasDeletionResultMessage(result)) }}
        </li>
      </ul>
    </details>
  </section>
</template>

<script setup>
import { computed, onBeforeUnmount, ref, watch } from "vue";
import * as i18nMod from "../i18n/index.js";
import {
  ALIAS_DELETION_OPERATION_LABELS,
  formatAliasDeletionResultMessage,
  isAliasDeletionJobActive,
} from "../utils/aliasDeletionJob.js";
import { createAliasDeletionVisibility } from "../utils/aliasDeletionVisibility.js";
import { useCompletionShimmer } from "../utils/completionState.js";
import { formatTime } from "../utils/format.js";
import CompletionBadge from "./common/CompletionBadge.vue";

const { t, isEnglish } =
  typeof i18nMod !== "undefined" && typeof i18nMod.useI18n === "function"
    ? i18nMod.useI18n()
    : {
        t: (k, p = {}, fb = "") =>
          String(fb || k).replace(/\{(\w+)\}/g, (_, m) => (p && p[m] !== undefined ? p[m] : `{${m}}`)),
        isEnglish: { value: false },
      };

const props = defineProps({ state: { type: Object, required: true } });
defineEmits(["refresh", "acknowledge"]);
const resultsExpanded = ref(false);
const visible = ref(false);
const visibility = createAliasDeletionVisibility({
  onChange: (value) => { visible.value = value; },
});
const job = computed(() => props.state.job);
const deletionShimmer = useCompletionShimmer();
watch(
  job,
  (next) => {
    if (!next) return;
    deletionShimmer.observe([{ key: next.jobId || "current", completed: next.status === "completed" }]);
  },
  { immediate: true },
);
const percentage = computed(() => job.value?.requested
  ? Math.min(100, Math.max(0, job.value.processed / job.value.requested * 100)) : 0);
const waits = computed(() => job.value?.status === "running" ? job.value.waits || [] : []);
const recentFailures = computed(() => (job.value?.results || []).filter((result) => !result.deleted).slice(-5));
const statusType = computed(() => props.state.uncertain || waits.value.length || job.value?.failed || job.value?.status === "interrupted"
  ? "warning" : job.value?.status === "completed" ? "success" : "info");
const statusLabel = computed(() => {
  if (props.state.submitting) return t("aliasesSec.deletion.statusSubmitting");
  if (props.state.uncertain) return t("aliasesSec.deletion.statusUncertain");
  if (props.state.recovering) return t("aliasesSec.deletion.statusRecovering");
  if (waits.value.length) return t("aliasesSec.deletion.statusRateLimited");
  const keyMap = {
    queued: "aliasesSec.deletion.statusQueued",
    running: "aliasesSec.deletion.statusRunning",
    completed: "aliasesSec.deletion.statusCompleted",
    interrupted: "aliasesSec.deletion.statusInterrupted",
  };
  return t(keyMap[job.value?.status] || "aliasesSec.deletion.statusChecking");
});

function formatOperationLabel(op) {
  const keyMap = {
    validate: "aliasesSec.deletion.opValidate",
    list: "aliasesSec.deletion.opList",
    deactivate: "aliasesSec.deletion.opDeactivate",
    delete: "aliasesSec.deletion.opDelete",
  };
  if (keyMap[op]) return t(keyMap[op]);
  return isEnglish.value ? String(op || "") : (ALIAS_DELETION_OPERATION_LABELS[op] || op);
}

function localizeResult(raw) {
  if (!isEnglish.value || !raw) return raw;
  if (raw === "已删除") return t("aliasesSec.deletion.msgDeleted");
  return String(raw)
    .replace(/未执行：主号持续限流，尚未向 Apple 发送请求/g, t("aliasesSec.deletion.msgDeferred"))
    .replace(/删除结果待确认/g, t("aliasesSec.deletion.msgUncertain"))
    .replace(/本地记录已保留/g, t("aliasesSec.deletion.msgLocalRetained"))
    .replace(/Apple \/ 本地状态待核对/g, t("aliasesSec.deletion.msgVerifyBoth"))
    .replace(/；/g, "; ");
}

watch(() => job.value?.jobId, () => {
  resultsExpanded.value = false;
});
watch(() => props.state, (state) => visibility.update(state), { immediate: true, deep: true });
onBeforeUnmount(() => visibility.stop());
</script>

<style scoped>
.alias-deletion-progress { display: grid; gap: 12px; padding: 16px; overflow-wrap: anywhere; }
.alias-deletion-progress__header { display: flex; flex-wrap: wrap; align-items: center; gap: 10px; }
.alias-deletion-progress p { margin: 0; line-height: 1.7; }
.alias-deletion-progress__waits,
.alias-deletion-progress__failures { display: grid; gap: 6px; color: var(--text-secondary); }
.alias-deletion-progress__results { max-height: 280px; overflow: auto; padding-left: 20px; }
.alias-deletion-progress summary { cursor: pointer; }
</style>
