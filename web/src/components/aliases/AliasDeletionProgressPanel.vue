<template>
  <section
    v-if="deletionProgressVisible"
    class="data-panel alias-deletion-progress lg-crystal-panel lg-conic-rim"
    aria-labelledby="alias-deletion-title"
  >
    <div class="alias-deletion-progress__header">
      <strong id="alias-deletion-title">{{ deletionVisibility.isEn?.() ? deletionVisibility.t("aliasesSec.deletion.title") : "Apple 批量删除" }}</strong>
      <el-tag :type="deletionJobType">{{ deletionStatusLabel }}</el-tag>
      <el-button
        :icon="Refresh"
        :loading="deletionState.checking"
        :disabled="deletingAliases || deletionState.submitting"
        @click="refreshDeletionJob"
      >{{ deletionVisibility.isEn?.() ? deletionVisibility.t("aliasesSec.deletion.refreshBtn") : "刷新任务状态" }}</el-button>
      <el-button
        v-if="isAliasDeletionJobTerminal(deletionJob)"
        text
        :disabled="deletionState.uncertain"
        :aria-label="deletionVisibility.isEn?.() ? deletionVisibility.t('aliasesSec.deletion.closeAria') : '关闭删除任务提示'"
        @click="deletionVisibility.dismiss()"
      >{{ deletionVisibility.isEn?.() ? deletionVisibility.t("aliasesSec.deletion.closeBtn") : "关闭" }}</el-button>
    </div>
    <template v-if="deletionJob">
      <p role="status" aria-live="polite" aria-atomic="true">
        <slot name="summary">
          <template v-if="deletionVisibility.isEn?.()">
            {{ deletionVisibility.t("aliasesSec.deletion.summaryLine", deletionJob) }}
            <span v-if="deletionJob.deferred > 0">{{ deletionVisibility.t("aliasesSec.deletion.deferredSuffix", { deferred: deletionJob.deferred }) }}</span>
          </template>
          <template v-else>
            已处理 {{ deletionJob.processed }} / {{ deletionJob.requested }}；
            成功删除 {{ deletionJob.deleted }}；失败/未执行 {{ deletionJob.failed }}
            <span v-if="deletionJob.deferred > 0">（其中未执行 {{ deletionJob.deferred }}）</span>
          </template>
        </slot>
      </p>
      <el-progress
        :percentage="deletionPercentage"
        :show-text="false"
        :aria-label="deletionVisibility.isEn?.() ? deletionVisibility.t('aliasesSec.deletion.progressAria') : 'Apple 批量删除进度'"
      />
      <p class="alias-deletion-progress__meta">
        <template v-if="deletionVisibility.isEn?.()">
          {{ deletionVisibility.t("aliasesSec.deletion.jobMeta", { time: formatTime(deletionJob.updatedAt) }) }}
        </template>
        <template v-else>
          任务：{{ deletionJob.jobId }} · 更新：{{ formatTime(deletionJob.updatedAt) }}
          <span v-if="deletionJob.requestId"> · 请求编号：{{ deletionJob.requestId }}</span>
        </template>
      </p>
      <p v-if="isAliasDeletionJobActive(deletionJob)" class="alias-deletion-progress__hint">
        {{ deletionVisibility.isEn?.() ? deletionVisibility.t("aliasesSec.deletion.activeHint") : "后台继续执行，刷新或离开页面不会中断。" }}
      </p>
      <div v-if="deletionWaits.length" class="alias-deletion-progress__waits" role="status" aria-live="polite">
        <strong>{{ deletionVisibility.isEn?.() ? deletionVisibility.t("aliasesSec.deletion.rateLimitTitle") : "以下账号触发 Apple 限速，稍后自动继续" }}</strong>
        <div v-for="(wait, index) in deletionWaits" :key="`${wait.accountId}:${wait.aliasId}:${wait.operation}:${index}`">
          <template v-if="deletionVisibility.isEn?.()">
            <span v-if="wait.accountId">{{ deletionVisibility.t("aliasesSec.deletion.accountIdLabel", { id: wait.accountId }) }}</span>
            <span v-if="wait.aliasId">{{ wait.accountId ? " · " : "" }}{{ deletionVisibility.t("aliasesSec.deletion.aliasIdLabel", { id: wait.aliasId }) }}</span>
            · {{ deletionVisibility.t({ validate: "aliasesSec.deletion.opValidate", list: "aliasesSec.deletion.opList", deactivate: "aliasesSec.deletion.opDeactivate", delete: "aliasesSec.deletion.opDelete" }[wait.operation] || "aliasesSec.deletion.opDelete") }}
            · {{ deletionVisibility.t("aliasesSec.deletion.retryEtaLabel", { time: formatTime(wait.retryAt, { seconds: true }) }) }}
            · {{ deletionVisibility.t("aliasesSec.deletion.retryCountLabel", { attempt: wait.attempt, max: wait.maxAttempts }) }}
          </template>
          <template v-else>
            <span v-if="wait.accountId">主号 ID {{ wait.accountId }}</span>
            <span v-if="wait.aliasId">{{ wait.accountId ? " · " : "" }}邮箱 ID {{ wait.aliasId }}</span>
            · {{ ALIAS_DELETION_OPERATION_LABELS[wait.operation] }}
            · 预计重试时间：{{ formatTime(wait.retryAt, { seconds: true }) }}
            · 第 {{ wait.attempt }} 次重试（最多 {{ wait.maxAttempts }} 次）
          </template>
        </div>
        <span class="alias-deletion-progress__hint">
          {{ deletionVisibility.isEn?.() ? deletionVisibility.t("aliasesSec.deletion.rateLimitHint") : "仅上述账号暂停等待，其他账号照常处理，到时自动继续。" }}
        </span>
      </div>
    </template>
    <p v-if="deletionState.recovering" role="status">
      {{ deletionVisibility.isEn?.() ? deletionVisibility.t("aliasesSec.deletion.recoveringHint") : "正在恢复上次删除任务，请稍候…" }}
    </p>
    <p v-if="!deletionJob && deletionState.operationId && !deletionVisibility.isEn?.()" class="alias-deletion-progress__meta">
      本次任务：{{ deletionState.operationId }}
    </p>
    <p v-if="deletionState.uncertain" class="alias-deletion-progress__hint" role="status">
      <template v-if="deletionVisibility.isEn?.()">
        {{ deletionState.unmatched ? deletionVisibility.t("aliasesSec.deletion.unmatchedLead") : deletionVisibility.t("aliasesSec.deletion.queryErrorLead") }}
        {{ deletionVisibility.t("aliasesSec.deletion.uncertainHint") }}
      </template>
      <template v-else>
        {{ deletionState.unmatched ? "未查到该删除任务。" : "查询任务状态失败。" }}
        结果待确认，系统不会重复提交删除。
        <span v-if="deletionState.error?.code">（{{ deletionState.error.code }}）</span>
        <span v-if="deletionState.error?.requestId">请求编号：{{ deletionState.error.requestId }}</span>
      </template>
    </p>
    <div v-if="deletionState.unmatched" class="alias-deletion-progress__hint">
      {{ deletionVisibility.isEn?.() ? deletionVisibility.t("aliasesSec.deletion.unmatchedActionHint") : "请先在账号详情刷新列表确认结果。" }}
      <el-button
        :disabled="deletionState.checking || deletingAliases"
        @click="acknowledgeDeletionState"
      >{{ deletionVisibility.isEn?.() ? deletionVisibility.t("aliasesSec.deletion.acknowledgeBtn") : "已刷新并确认" }}</el-button>
    </div>
    <p v-if="deletionJob?.status === 'interrupted'" class="alias-deletion-progress__hint" role="status">
      {{ deletionVisibility.isEn?.() ? deletionVisibility.t("aliasesSec.deletion.interruptedHint") : "任务已中断，请刷新账号列表确认后再继续。" }}
    </p>
    <div v-if="deletionRecentFailures.length" class="alias-deletion-progress__failures">
      <strong>{{ deletionVisibility.isEn?.() ? deletionVisibility.t("aliasesSec.deletion.recentFailuresTitle", { count: deletionRecentFailures.length }) : `近期未删除或待确认结果（最近 ${deletionRecentFailures.length} 项）` }}</strong>
      <div v-for="failure in deletionRecentFailures" :key="failure.id">
        <slot name="failure-line" :failure="failure">
          {{ failure.address || `ID ${failure.id}` }}：{{ formatAliasDeletionResultMessage(failure) }}
        </slot>
      </div>
    </div>
    <details v-if="deletionJob?.results.length" @toggle="handleToggleResults">
      <summary>{{ deletionVisibility.isEn?.() ? deletionVisibility.t("aliasesSec.deletion.resultsSummary", { count: deletionJob.results.length }) : `查看服务端已返回的逐项结果（${deletionJob.results.length} 项）` }}</summary>
      <ul v-if="deletionResultsExpanded" class="alias-deletion-progress__results">
        <li v-for="result in deletionJob.results" :key="result.id">
          <slot name="result-line" :result="result">
            {{ result.address || `ID ${result.id}` }}：
            {{ formatAliasDeletionResultMessage(result) }}
          </slot>
        </li>
      </ul>
    </details>
  </section>
</template>

<script setup>
import { Refresh } from "@element-plus/icons-vue";

import {
  ALIAS_DELETION_OPERATION_LABELS,
  formatAliasDeletionResultMessage,
  isAliasDeletionJobActive,
  isAliasDeletionJobTerminal,
} from "../../utils/aliasDeletionJob.js";
import { formatTime } from "../../utils/format.js";

defineProps({
  deletionProgressVisible: { type: Boolean, default: false },
  deletionState: { type: Object, default: () => ({}) },
  deletionJob: { type: Object, default: null },
  deletionPercentage: { type: Number, default: 0 },
  deletionRecentFailures: { type: Array, default: () => [] },
  deletionWaits: { type: Array, default: () => [] },
  deletionJobType: { type: String, default: "info" },
  deletionStatusLabel: { type: String, default: "" },
  deletionResultsExpanded: { type: Boolean, default: false },
  deletingAliases: { type: Boolean, default: false },
  deletionVisibility: {
    type: Object,
    default: () => ({ dismiss() {} }),
  },
});

const emit = defineEmits([
  "refresh-job",
  "acknowledge-state",
  "update:deletionResultsExpanded",
]);

function refreshDeletionJob() {
  emit("refresh-job");
}

function acknowledgeDeletionState() {
  emit("acknowledge-state");
}

function handleToggleResults(event) {
  emit("update:deletionResultsExpanded", Boolean(event?.target?.open));
}
</script>

<style scoped>
.alias-deletion-progress {
  display: grid;
  flex: 0 0 auto;
  min-width: 0;
  max-height: 40vh;
  gap: 10px;
  padding: 16px;
  overflow: auto;
  overflow-wrap: anywhere;
  font-variant-numeric: tabular-nums lining-nums;
}

.alias-deletion-progress__header {
  display: flex;
  flex-wrap: wrap;
  align-items: center;
  gap: 10px;
}

.alias-deletion-progress__meta,
.alias-deletion-progress__hint {
  color: var(--text-secondary);
  font-size: 12px;
  line-height: 1.6;
}

.alias-deletion-progress__failures,
.alias-deletion-progress__waits {
  display: grid;
  gap: 6px;
  font-size: 13px;
}

.alias-deletion-progress summary {
  cursor: pointer;
}

.alias-deletion-progress__results {
  max-height: 220px;
  padding-left: 20px;
  overflow: auto;
  font-size: 13px;
  line-height: 1.7;
}
</style>
