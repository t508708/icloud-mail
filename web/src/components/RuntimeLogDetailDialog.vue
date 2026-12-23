<template>
  <el-dialog
    :model-value="modelValue" class="runtime-log-detail lg-dialog-surface lg-tier-3" :title="dialogTitle"
    width="min(900px, calc(100vw - 28px))" append-to-body destroy-on-close
    @update:model-value="emit('update:modelValue', $event)"
  >
    <template v-if="log">
      <!-- <pre>{{ log.message || "-" }}</pre> <pre>{{ attributesText }}</pre> -->
      <div class="runtime-log-detail__toolbar">
        <span class="runtime-log-detail__feedback" role="status" aria-live="polite" aria-atomic="true">{{ copyFeedback }}</span>
        <el-tooltip v-if="hasFlow" :content="refreshTooltip" placement="top">
          <el-button :icon="Refresh" circle class="lg-motion-press" :loading="flowLoading" :aria-label="refreshTooltip" @click="emit('retry-flow')" />
        </el-tooltip>
        <el-tooltip :content="copyTooltip" placement="top">
          <el-button :icon="CopyDocument" circle class="lg-motion-press" :loading="copying" :disabled="hasFlow && flowLoading" :aria-label="copyTooltip" @click="copyLog" />
        </el-tooltip>
      </div>

      <dl class="runtime-log-detail__meta lg-crystal-subrow lg-tabular lg-tabular-nums">
        <div><dt>{{ t("recordsSec.colTime") }}</dt><dd>{{ formatTime(log.time, { seconds: true }) }}</dd></div>
        <div>
          <dt>{{ t("recordsSec.colLevel") }}</dt>
          <dd><el-tag :type="levelMeta.type" effect="plain" size="small" disable-transitions>{{ levelMeta.label }}</el-tag></dd>
        </div>
        <div><dt>{{ t("recordsSec.colSource") }}</dt><dd><code>{{ formatRuntimeLogSourceLabel(log.source) }}</code></dd></div>
        <div><dt>{{ t("recordsSec.colAccount") }}</dt><dd>{{ accountDisplayLabel }}</dd></div>
        <div v-if="!hasFlow && log.httpStatus !== null && log.httpStatus !== undefined">
          <dt>{{ tt("HTTP 状态", "HTTP Status") }}</dt><dd><code>{{ log.httpStatus }}</code></dd>
        </div>
        <div v-if="!hasFlow && log.elapsedMs !== null && log.elapsedMs !== undefined">
          <dt>{{ t("recordsSec.colElapsed") }}</dt><dd>{{ elapsedLabel(log.elapsedMs) }}</dd>
        </div>
        <div v-if="hasSyncFlow"><dt>{{ tt("触发方式", "Trigger") }}</dt><dd>{{ syncTriggerLabel }}</dd></div>
        <div v-if="!hasFlow && businessActionLabel" class="runtime-log-detail__meta-row-wide">
          <dt>{{ tt("业务动作", "Business Action") }}</dt><dd>{{ businessActionLabel }}</dd>
        </div>
        <div v-if="hasFlow" class="runtime-log-detail__meta-wide">
          <dt>{{ flowIdentifierLabel }}</dt><dd><code>{{ flowRunId }}</code></dd>
        </div>
        <div v-else class="runtime-log-detail__meta-wide">
          <dt>{{ t("recordsSec.detailRequestId") }}</dt><dd><code>{{ log.requestId || "-" }}</code></dd>
        </div>
      </dl>

      <section v-if="hasFlow" class="runtime-log-detail__section runtime-log-flow-section" aria-labelledby="runtime-log-flow-title">
        <div class="runtime-log-detail__section-heading">
          <h3 id="runtime-log-flow-title">{{ flowSectionTitle }}</h3>
          <span v-if="!flowLoading && orderedFlowLogs.length">{{ flowSummary }}</span>
        </div>

        <div v-if="flowLoading" class="runtime-log-flow__loading" role="status" aria-live="polite">
          <el-skeleton :rows="5" animated />
          <span class="sr-only">{{ flowLoadingText }}</span>
        </div>

        <template v-else>
          <div v-if="flowError" class="runtime-log-flow__load-error">
            <RequestAlert :error="flowError" />
            <p>{{ tt("当前仅显示单条记录，重新加载可查看完整流程。", "Showing single entry; reload to inspect the full timeline.") }}</p>
            <el-button class="lg-motion-press" :icon="Refresh" @click="emit('retry-flow')">
              {{ tt("重新加载完整流程", "Reload Full Timeline") }}
            </el-button>
          </div>

          <el-alert
            v-else-if="flowIsPartial" class="runtime-log-flow__partial" type="warning" :closable="false" show-icon
            :title="tt('只保留了部分最近记录，更早的可能已清除。', 'Only recent steps are available; older entries may be cleared.')"
          />
          <el-alert v-else-if="flowIsRunning" class="runtime-log-flow__partial" type="info" :title="flowRunningText" :closable="false" show-icon />

          <ol
            v-if="orderedFlowLogs.length" ref="flowListRef"
            class="runtime-log-flow lg-scroll-fade lg-tabular lg-tabular-nums" v-bind="flowScrollMaskAttrs"
          >
            <li
              v-for="entry in orderedFlowLogs" :key="entry.id ?? `${entry.time}-${entry.message}`"
              class="runtime-log-flow__item" data-optical-row="1"
              :class="{
                'runtime-log-flow__item--failed': isFailedFlowEntry(entry),
                'runtime-log-flow__item--completed': isCompletedFlowEntry(entry),
                'runtime-log-flow__item--deferred': isDeferredFlowEntry(entry),
              }"
            >
              <span class="runtime-log-flow__marker" aria-hidden="true"></span>
              <article class="runtime-log-flow__content">
                <header class="runtime-log-flow__header">
                  <time :datetime="entry.time || undefined">{{ formatTime(entry.time, { seconds: true }) }}</time>
                  <el-tag :type="runtimeLogLevelMeta(entry.level).type" effect="plain" size="small" disable-transitions>{{ flowStageLabel(entry) }}</el-tag>
                  <span v-if="flowPercent(entry) !== null" class="runtime-log-flow__metric">{{ Math.round(flowPercent(entry)) }}%</span>
                  <span v-if="entry.elapsedMs !== null && entry.elapsedMs !== undefined" class="runtime-log-flow__metric">
                    {{ tt(`已耗时 ${elapsedLabel(entry.elapsedMs)}`, `Elapsed ${elapsedLabel(entry.elapsedMs)}`) }}
                  </span>
                  <span v-if="batchElapsedMs(entry) !== null" class="runtime-log-flow__metric">
                    {{ tt(`批次耗时 ${elapsedLabel(batchElapsedMs(entry))}`, `Batch ${elapsedLabel(batchElapsedMs(entry))}`) }}
                  </span>
                  <span v-if="hasSyncFlow && entry.syncBatch !== null" class="runtime-log-flow__metric">
                    {{ tt(`第 ${entry.syncBatch} 批`, `Batch #${entry.syncBatch}`) }}
                  </span>
                  <span v-if="entry.failedStage" class="runtime-log-flow__failed-stage">
                    {{ tt(`失败于 ${stageLabel(entry.failedStage)}`, `Failed at ${stageLabel(entry.failedStage)}`) }}
                  </span>
                </header>

                <p class="runtime-log-flow__message">{{ formatEntryMessage(entry) }}</p>

                <div class="runtime-log-flow__source">
                  <span>{{ runtimeLogLevelMeta(entry.level).label }}</span>
                  <code>{{ formatRuntimeLogSourceLabel(entry.source) }}</code>
                  <code v-if="entry.requestId">{{ tt(`请求 ${entry.requestId}`, `Req ${entry.requestId}`) }}</code>
                </div>

                <dl v-if="hasDiagnosticDetails(entry)" class="runtime-log-flow__diagnostics lg-crystal-subrow">
                  <div v-if="entry.errorCode"><dt>{{ tt("诊断码", "Error Code") }}</dt><dd><code>{{ entry.errorCode }}</code></dd></div>
                  <div v-if="entry.errorClass"><dt>{{ tt("错误类别", "Error Class") }}</dt><dd>{{ errorClassLabel(entry.errorClass) }}</dd></div>
                  <div v-if="entry.causeCategory"><dt>{{ tt("原因分类", "Cause Category") }}</dt><dd>{{ causeCategoryLabel(entry.causeCategory) }}</dd></div>
                  <div v-if="entry.errorContext"><dt>{{ tt("失败原因", "Failure Reason") }}</dt><dd>{{ formatRuntimeLogErrorText(entry.errorContext) || formatStructuredValue(entry.errorContext) }}</dd></div>
                  <div v-if="entry.failedStage"><dt>{{ tt("失败步骤", "Failed Stage") }}</dt><dd>{{ stageLabel(entry.failedStage) }}</dd></div>
                  <div v-if="entry.failedOperation"><dt>{{ tt("失败操作", "Failed Op") }}</dt><dd>{{ operationCodeLabel(entry.failedOperation) }}</dd></div>
                  <div v-if="entry.operation"><dt>{{ tt("执行操作", "Operation") }}</dt><dd>{{ operationCodeLabel(entry.operation) }}</dd></div>
                  <div v-if="entry.httpStatus !== null && entry.httpStatus !== undefined"><dt>{{ tt("HTTP 状态", "HTTP Status") }}</dt><dd><code>{{ entry.httpStatus }}</code></dd></div>
                  <div v-if="(entry.retryable !== null && entry.retryable !== undefined) || (entry.upstreamRetryable !== null && entry.upstreamRetryable !== undefined)">
                    <dt>{{ tt("可重试", "Retryable") }}</dt><dd>{{ retryLabel(entry) }}</dd>
                  </div>
                  <div v-if="entry.elapsedMs !== null && entry.elapsedMs !== undefined"><dt>{{ tt("已耗时", "Elapsed") }}</dt><dd>{{ elapsedLabel(entry.elapsedMs) }}</dd></div>
                  <div v-if="entry.scheduleAction"><dt>{{ tt("计划动作", "Schedule Action") }}</dt><dd>{{ scheduleActionLabel(entry.scheduleAction) }}</dd></div>
                  <div v-if="entry.scheduledFor"><dt>{{ tt("计划时间", "Scheduled For") }}</dt><dd>{{ timestampLabel(entry.scheduledFor) }}</dd></div>
                  <div v-if="entry.attemptedAt"><dt>{{ tt("实际执行", "Attempted At") }}</dt><dd>{{ timestampLabel(entry.attemptedAt) }}</dd></div>
                  <div v-if="entry.nextRunAt"><dt>{{ tt("下次执行", "Next Run") }}</dt><dd>{{ timestampLabel(entry.nextRunAt) }}</dd></div>
                  <div v-if="entry.remoteSideEffectPossible !== null && entry.remoteSideEffectPossible !== undefined">
                    <dt>{{ tt("可能已在 Apple 生效", "May Have Changed on Apple") }}</dt><dd>{{ booleanLabel(entry.remoteSideEffectPossible) }}</dd>
                  </div>
                  <div v-if="entry.pendingConfirmation !== null && entry.pendingConfirmation !== undefined">
                    <dt>{{ tt("待确认", "Pending Confirm") }}</dt><dd>{{ booleanLabel(entry.pendingConfirmation) }}</dd>
                  </div>
                  <div v-if="entry.failureStateRecorded !== null && entry.failureStateRecorded !== undefined">
                    <dt>{{ tt("失败状态", "Failure Recorded") }}</dt><dd>{{ booleanLabel(entry.failureStateRecorded) }}</dd>
                  </div>
                  <div v-if="entry.autoCreationDisabled !== null && entry.autoCreationDisabled !== undefined">
                    <dt>{{ tt("自动创建", "Auto-Create") }}</dt>
                    <dd>{{ entry.autoCreationDisabled ? tt("已关闭", "Disabled") : tt("仍启用", "Enabled") }}</dd>
                  </div>
                  <div v-if="resultStateRecorded(entry) !== null">
                    <dt>{{ tt("状态已保存", "State Saved") }}</dt><dd>{{ booleanLabel(resultStateRecorded(entry)) }}</dd>
                  </div>
                  <div v-if="entry.confirmationAttempt !== null && entry.confirmationAttempt !== undefined">
                    <dt>{{ tt("确认次数", "Confirm Try") }}</dt><dd>{{ tt(`第 ${entry.confirmationAttempt} 次`, `#${entry.confirmationAttempt}`) }}</dd>
                  </div>
                  <div v-if="entry.serviceCodeFingerprint">
                    <dt>{{ tt("校验摘要", "Code Digest") }}</dt><dd><code>{{ entry.serviceCodeFingerprint }}</code></dd>
                  </div>
                </dl>

                <div v-if="entry.errorDetail || entry.failedOperation" class="runtime-log-flow__error-context">
                  <template v-if="entry.errorDetail">
                    <strong>{{ tt("错误详情", "Error Detail") }}</strong>
                    <div class="runtime-log-flow__error-box">{{ formatStructuredValue(entry.errorDetail) }}</div>
                  </template>
                  <template v-if="entry.errorContext && entry.errorContext !== entry.errorDetail">
                    <strong>{{ tt("失败原因", "Failure Reason") }}</strong>
                    <div class="runtime-log-flow__error-box">{{ formatRuntimeLogErrorText(entry.errorContext) || formatStructuredValue(entry.errorContext) }}</div>
                  </template>
                  <p v-if="entry.failedOperation">
                    {{ tt("操作位置：", "Failed Operation: ") }}<span>{{ operationCodeLabel(entry.failedOperation) }}</span>
                  </p>
                </div>

                <details v-if="flowContextPairs(entry).length" class="runtime-log-flow__context">
                  <summary>{{ tt("步骤上下文", "Step Context") }}</summary>
                  <dl class="runtime-log-detail__kv-grid runtime-log-detail__kv-grid--compact lg-crystal-subrow">
                    <div v-for="item in flowContextPairs(entry)" :key="item.key">
                      <dt>{{ item.label }}</dt>
                      <dd>{{ item.value }}</dd>
                    </div>
                  </dl>
                </details>
              </article>
            </li>
          </ol>

          <el-empty v-else :description="flowEmptyText" :image-size="72" />
        </template>
      </section>

      <template v-else>
        <section class="runtime-log-detail__section" aria-labelledby="runtime-log-message-title">
          <h3 id="runtime-log-message-title">{{ tt("事件摘要", "Event Summary") }}</h3>
          <div class="runtime-log-detail__message-box lg-crystal-subrow">{{ formatEntryMessage(log) }}</div>
        </section>
        <section v-if="isFailureDiagnosticLog(log) && diagnosticPairs(log).length" class="runtime-log-detail__section" aria-labelledby="runtime-log-diagnostics-title">
          <h3 id="runtime-log-diagnostics-title">{{ tt("失败诊断", "Failure Diagnostics") }}</h3>
          <dl class="runtime-log-detail__kv-grid lg-crystal-subrow">
            <div v-for="item in diagnosticPairs(log)" :key="item.key">
              <dt>{{ item.label }}</dt>
              <dd>{{ item.value }}</dd>
            </div>
          </dl>
        </section>
        <section v-if="attributePairs.length" class="runtime-log-detail__section" aria-labelledby="runtime-log-attributes-title">
          <h3 id="runtime-log-attributes-title">{{ t("recordsSec.detailAttributes") }}</h3>
          <dl class="runtime-log-detail__kv-grid lg-crystal-subrow">
            <div v-for="item in attributePairs" :key="item.key">
              <dt>{{ item.label }}</dt>
              <dd>{{ item.value }}</dd>
            </div>
          </dl>
        </section>
      </template>

      <details v-if="hasRawDiagnosticPayload" class="runtime-log-detail__raw-collapse lg-crystal-subrow">
        <summary>{{ tt("原始详情", "Raw Details") }}</summary>
        <div class="runtime-log-detail__raw-body">
          <div v-if="mappedOperationSummary" class="runtime-log-detail__raw-item">
            <span class="runtime-log-detail__raw-label">{{ tt("操作分类", "Operation") }}</span>
            <span>{{ mappedOperationSummary }}</span>
          </div>
          <div v-if="sanitizedRawMessage" class="runtime-log-detail__raw-item">
            <span class="runtime-log-detail__raw-label">{{ t("recordsSec.detailRawMessage") }}</span>
            <pre>{{ sanitizedRawMessage }}</pre>
          </div>
          <div v-if="sanitizedAttributesText" class="runtime-log-detail__raw-item">
            <span class="runtime-log-detail__raw-label">{{ t("recordsSec.detailAttributes") }}</span>
            <pre>{{ sanitizedAttributesText }}</pre>
          </div>
        </div>
      </details>
    </template>

    <template #footer>
      <el-button class="lg-motion-press" @click="emit('update:modelValue', false)">{{ t("recordsSec.closeBtn") }}</el-button>
    </template>
  </el-dialog>
</template>

<script setup>
import { CopyDocument, Refresh } from "@element-plus/icons-vue";
import { computed, nextTick, onBeforeUnmount, ref, watch } from "vue";

import RequestAlert from "./RequestAlert.vue";
import { useLiquidScrollMask } from "../composables/useLiquidMotion.js";
import { useI18n } from "../i18n/index.js";
import { formatAuditDetail, formatKeyringIdLabel } from "../utils/audit.js";
import { copyText } from "../utils/clipboard.js";
import { formatTime } from "../utils/format.js";
import {
  chronologicalRuntimeLogs, describeRuntimeApiAction, formatRuntimeLogErrorText, formatRuntimeLogListMessage,
  formatRuntimeLogSourceLabel, getRuntimeLogRawPath, normalizeRuntimeApiPath, runtimeLogAttributesText,
  runtimeLogAutoCreateStageLabel, runtimeLogFlowContextText, runtimeLogLevelMeta, runtimeLogOperationLabel,
  runtimeLogSyncStageLabel, runtimeLogSyncTriggerLabel, sanitizeRuntimeLogText,
} from "../utils/runtimeLogs.js";

const props = defineProps({
  modelValue: { type: Boolean, default: false },
  log: { type: Object, default: null },
  flowLogs: { type: Array, default: () => [] },
  flowLoading: { type: Boolean, default: false },
  flowError: { type: Object, default: null },
  accountLabel: { type: String, default: "" },
});
const emit = defineEmits(["update:modelValue", "retry-flow"]);

const { t, tt, isEnglish, isEnglishLocale } = useI18n();
const copying = ref(false);
const copyFeedback = ref("");
const flowListRef = ref(null);
const { scrollMaskAttrs: flowScrollMaskAttrs, updateMask: updateFlowScrollMask } = useLiquidScrollMask(flowListRef);
let feedbackTimer = null;

const hasAutoCreateFlow = computed(() => Boolean(props.log?.autoCreateRunId));
const hasSyncFlow = computed(() => Boolean(props.log?.syncRunId) && !hasAutoCreateFlow.value);
const hasFlow = computed(() => hasAutoCreateFlow.value || hasSyncFlow.value);
const businessActionLabel = computed(() => describeRuntimeApiAction(props.log));
const mappedOperationSummary = computed(() => {
  const action = String(businessActionLabel.value || "").trim();
  return action && action !== "-" && !action.startsWith("/") ? action : "";
});
const sanitizedRawMessage = computed(() => {
  const msg = sanitizeLogInlineTokens(props.log?.message || "");
  return msg && msg !== "-" ? msg : "";
});
const sanitizedAttributesText = computed(() =>
  attributePairs.value.map((item) => `${item.label}: ${item.value}`).join("\n"),
);
const hasRawDiagnosticPayload = computed(() => Boolean(mappedOperationSummary.value || sanitizedRawMessage.value || sanitizedAttributesText.value));
const dialogTitle = computed(() => hasAutoCreateFlow.value ? tt("自动创建流程详情", "Auto-Create Timeline Details") : hasSyncFlow.value ? tt("同步流程详情", "Sync Timeline Details") : t("recordsSec.detailDialogTitle"));
const flowRunId = computed(() => (hasAutoCreateFlow.value ? props.log?.autoCreateRunId : props.log?.syncRunId));
const flowIdentifierLabel = computed(() => hasAutoCreateFlow.value ? tt("创建编号", "Auto-Create Run ID") : tt("同步编号", "Sync Run ID"));
const flowSectionTitle = computed(() => hasAutoCreateFlow.value ? tt("自动创建流程", "Auto-Create Timeline") : tt("同步流程", "Sync Timeline"));
const refreshTooltip = computed(() => tt(hasAutoCreateFlow.value ? "刷新自动创建流程" : "刷新同步流程", hasAutoCreateFlow.value ? "Refresh auto-create timeline" : "Refresh sync timeline"));
const flowLoadingText = computed(() => hasAutoCreateFlow.value ? tt("正在加载完整自动创建流程", "Loading auto-create timeline") : tt("正在加载完整同步流程", "Loading sync timeline"));
const flowRunningText = computed(() => hasAutoCreateFlow.value ? tt("该次自动创建尚未结束，重新加载可查看后续步骤。", "This auto-create run is still in progress; reload for updates.") : tt("该次同步尚未结束，重新加载可查看后续步骤。", "This sync run is still in progress; reload for updates."));
const flowEmptyText = computed(() => hasAutoCreateFlow.value ? tt("该次自动创建暂无流程日志", "No timeline logs found for this auto-create run") : tt("该次同步暂无流程日志", "No timeline logs found for this sync run"));
const copyTooltip = computed(() => (hasFlow.value && props.flowLoading) ? tt("流程加载完成后可复制", "Wait for timeline to finish loading") : hasAutoCreateFlow.value ? tt("复制完整自动创建流程", "Copy full auto-create timeline") : hasSyncFlow.value ? tt("复制完整同步流程", "Copy full sync timeline") : tt("复制完整日志", "Copy full log"));

const levelMeta = computed(() => runtimeLogLevelMeta(props.log?.level));
const attributesText = computed(() => runtimeLogAttributesText(props.log?.attributes));
const accountDisplayLabel = computed(() => {
  if (props.accountLabel) return isEnglishLocale() ? props.accountLabel.replace(/^(?:主号|账号)\s*#/, "Account #") : props.accountLabel;
  return props.log?.accountId ? t("recordsSec.accountTag", { id: props.log.accountId }) : "-";
});
const orderedFlowLogs = computed(() => chronologicalRuntimeLogs([...props.flowLogs, ...(props.log ? [props.log] : [])]));
const syncTriggerLabel = computed(() => {
  const trigger = props.log?.syncTrigger || orderedFlowLogs.value.find((entry) => entry.syncTrigger)?.syncTrigger;
  return runtimeLogSyncTriggerLabel(trigger);
});
const flowDuration = computed(() => {
  if (orderedFlowLogs.value.length < 2) return "";
  const startedAt = Date.parse(orderedFlowLogs.value[0]?.time || "");
  const endedAt = Date.parse(orderedFlowLogs.value.at(-1)?.time || "");
  if (!Number.isFinite(startedAt) || !Number.isFinite(endedAt) || endedAt < startedAt) return "";
  return elapsedLabel(endedAt - startedAt);
});
const flowSummary = computed(() => {
  const countStr = tt(`${orderedFlowLogs.value.length} 条记录`, `${orderedFlowLogs.value.length} steps`);
  const modeStr = hasAutoCreateFlow.value ? tt("自动创建", "Auto-Create") : syncTriggerLabel.value;
  const parts = [countStr, modeStr];
  if (flowDuration.value && flowDuration.value !== "-") parts.push(tt(`耗时 ${flowDuration.value}`, `Duration ${flowDuration.value}`));
  return parts.join(" · ");
});

const flowIsPartial = computed(() => {
  if (props.flowError || !orderedFlowLogs.value.length) return false;
  const firstEntry = orderedFlowLogs.value[0];
  const firstEvent = flowEvent(firstEntry);
  const hasStart = ["started", "run_started", "run_queued"].includes(firstEvent);
  const isDeferredOnlyStart = firstEvent === "run_deferred" || flowStage(firstEntry) === "deferred";
  return !hasStart && !isDeferredOnlyStart;
});

const flowIsRunning = computed(() => {
  if (props.flowError || flowIsPartial.value || !orderedFlowLogs.value.length) return false;
  const lastEntry = orderedFlowLogs.value.at(-1);
  const lastEvent = flowEvent(lastEntry);
  const hasTerminal =
    ["completed", "run_completed", "run_completed_with_warning", "run_deferred", "failed", "run_failed", "cancelled", "run_cancelled"].includes(lastEvent) ||
    ["completed", "deferred", "failed", "cancelled"].includes(flowStage(lastEntry));
  return !hasTerminal;
});

function formatEntryMessage(entry) {
  if (!entry) return "-";
  const summary = formatRuntimeLogListMessage(entry);
  if (summary && summary !== "-") return sanitizeLogInlineTokens(summary);
  return sanitizeLogInlineTokens(entry?.message || "-");
}

const LOG_ATTR_LABELS = {
  request_id: ["请求编号", "Request ID"], account_id: ["主号编号", "Account ID"], alias_id: ["邮箱编号", "Alias ID"], alias_email: ["隐私邮箱", "Alias Email"], alias: ["隐私邮箱", "Alias Email"],
  account_email: ["账号邮箱", "Account Email"], apple_id: ["Apple 账号", "Apple ID"], email: ["邮箱地址", "Email"], client_id: ["客户端编号", "Client ID"], lease_id: ["占用编号", "Allocation ID"],
  challenge_id: ["验证编号", "Challenge ID"], job_id: ["任务编号", "Task ID"], task_id: ["任务编号", "Task ID"], batch_id: ["批次编号", "Batch ID"], run_id: ["执行编号", "Run ID"],
  sync_run_id: ["同步编号", "Sync Run ID"], sync_stage: ["同步阶段", "Sync Stage"], sync_event: ["同步事件", "Sync Event"], sync_trigger: ["触发方式", "Sync Trigger"], sync_percent: ["同步进度", "Sync Progress"],
  sync_batch: ["同步批次", "Sync Batch"], auto_create_run_id: ["创建编号", "Auto-Create Run ID"], auto_create_stage: ["创建阶段", "Auto-Create Stage"], auto_create_event: ["创建事件", "Auto-Create Event"], auto_create_percent: ["创建进度", "Auto-Create Progress"],
  http_status: ["HTTP 状态码", "HTTP Status"], status_code: ["响应状态码", "Status Code"], method: ["请求方法", "HTTP Method"], http_method: ["请求方法", "HTTP Method"], path: ["接口路径", "Endpoint Path"],
  raw_path: ["原始路径", "Raw Path"], route: ["路由规则", "Route"], uri: ["请求地址", "URI"], url: ["目标地址", "URL"], ip: ["来源地址", "Client IP"],
  client_ip: ["来源地址", "Client IP"], remote_ip: ["远端地址", "Remote IP"], remote_addr: ["远端地址", "Remote Address"], user_agent: ["客户端环境", "User Agent"], elapsed_ms: ["处理耗时", "Elapsed"],
  duration_ms: ["执行耗时", "Duration"], latency_ms: ["响应耗时", "Latency"], batch_elapsed_ms: ["批次耗时", "Batch Elapsed"], error: ["错误说明", "Error"], err: ["错误说明", "Error"],
  error_detail: ["错误详情", "Error Detail"], error_code: ["诊断码", "Error Code"], error_class: ["错误类别", "Error Class"], cause_category: ["原因分类", "Cause Category"], error_context: ["失败原因", "Failure Reason"],
  failed_stage: ["失败步骤", "Failed Stage"], failed_operation: ["失败操作", "Failed Operation"], operation: ["执行动作", "Operation"], action: ["执行动作", "Action"], retryable: ["支持重试", "Retryable"],
  upstream_retryable: ["上游可重试", "Upstream Retryable"], schedule_action: ["计划动作", "Schedule Action"], scheduled_for: ["计划时间", "Scheduled For"], attempted_at: ["实际执行", "Attempted At"], next_run_at: ["下次执行", "Next Run"],
  remote_side_effect_possible: ["可能已在 Apple 生效", "May Have Changed on Apple"], pending_confirmation: ["待确认", "Pending Confirm"], failure_state_recorded: ["失败已记录", "Failure Saved"], result_state_recorded: ["状态已保存", "State Saved"], auto_creation_disabled: ["自动创建计划", "Auto-Create Plan"],
  confirmation_attempt: ["确认次数", "Confirm Try"], service_code_fingerprint: ["校验摘要", "Code Digest"], username: ["操作账号", "Operator"], actor: ["操作人", "Actor"], operator: ["操作人", "Operator"],
  admin_id: ["管理员编号", "Admin ID"], user_id: ["用户编号", "User ID"], role: ["权限角色", "Role"], resource: ["资源对象", "Resource"], resource_type: ["资源类型", "Resource Type"],
  resource_id: ["目标编号", "Resource ID"], target_id: ["目标编号", "Target ID"], status: ["当前状态", "Status"], state: ["当前状态", "State"], result: ["处理结果", "Result"],
  reason: ["原因说明", "Reason"], detail: ["摘要说明", "Detail"], summary: ["摘要说明", "Summary"], count: ["记录数", "Count"], total: ["总计", "Total"],
  items_count: ["条目数", "Items"], created_count: ["新增数", "Created"], updated_count: ["更新数", "Updated"], deleted_count: ["删除数", "Deleted"], failed_count: ["失败数", "Failed"],
  limit: ["单页条数", "Page Limit"], page_size: ["每页条数", "Page Size"], offset: ["跳过条数", "Offset"], active_key_id: ["当前密钥", "Active Key"], target_key_id: ["目标密钥", "Target Key"],
  bound_key_id: ["绑定密钥", "Bound Key"], key_id: ["密钥名称", "Key Name"], kid: ["密钥名称", "Key Name"], source: ["日志来源", "Source"], component: ["所属组件", "Component"],
  module: ["所属模块", "Module"], category: ["日志分类", "Category"], trigger: ["触发方式", "Trigger"],
  age_seconds: ["已登录时长", "Session Age"], age_sec: ["已登录时长", "Session Age"], age_ms: ["已登录时长", "Session Age"], age: ["已用时长", "Age"],
  authenticated: ["认证状态", "Authentication Status"], is_authenticated: ["认证状态", "Authentication Status"], auth_state: ["认证状态", "Authentication State"], auth_status: ["认证状态", "Authentication Status"],
  expires: ["过期时间", "Expires At"], expires_at: ["过期时间", "Expires At"], expire_at: ["过期时间", "Expires At"], expiration: ["过期时间", "Expires At"], expires_in: ["剩余有效期", "Expires In"], expires_in_seconds: ["剩余有效期", "Expires In"],
  next_renew: ["下次续期时间", "Next Renewal"], next_renew_at: ["下次续期时间", "Next Renewal"], next_renewal: ["下次续期时间", "Next Renewal"], next_renewal_at: ["下次续期时间", "Next Renewal"],
  last_renew: ["上次续期时间", "Last Renewal"], last_renew_at: ["上次续期时间", "Last Renewal"], last_renewal: ["上次续期时间", "Last Renewal"], last_renewal_at: ["上次续期时间", "Last Renewal"],
  renewed_at: ["续期完成时间", "Renewed At"], renew_after: ["触发续期时间", "Renew After"], renew_interval: ["续期间隔", "Renewal Interval"], renew_interval_seconds: ["续期间隔", "Renewal Interval"],
  keepalive: ["保活状态", "Keepalive"], keepalive_state: ["保活状态", "Keepalive State"], keepalive_status: ["保活状态", "Keepalive Status"], keepalive_enabled: ["自动保活", "Keepalive Enabled"], keepalive_mode: ["保活模式", "Keepalive Mode"],
  session_state: ["会话状态", "Session State"], session_status: ["会话状态", "Session Status"], session_age: ["已登录时长", "Session Age"], session_id: ["会话编号", "Session ID"],
  channel: ["通道类型", "Channel"], purpose: ["会话用途", "Purpose"], provider: ["服务提供方", "Provider"], ttl: ["有效期限", "TTL"], ttl_seconds: ["剩余有效期", "Remaining TTL"],
  healthy: ["健康状态", "Healthy"], stale: ["是否过久", "Stale"], valid: ["是否有效", "Valid"], active: ["是否激活", "Active"], connected: ["连接状态", "Connected"],
  attempt: ["当前尝试次数", "Attempt"], attempts: ["尝试次数", "Attempts"], max_attempts: ["最大尝试次数", "Max Attempts"], retry_after: ["下次重试时间", "Retry After"],
  retry_after_seconds: ["重试等待时长", "Retry Wait"], cooldown_seconds: ["冷却等待时长", "Cooldown"], timeout_seconds: ["超时阈值", "Timeout"], timeout_ms: ["超时阈值", "Timeout"],
};
const ATTR_WORD_ZH = {
  id: "编号", ids: "编号组", ms: "耗时", sec: "秒", secs: "时长", second: "秒", seconds: "时长", minute: "分钟", minutes: "分钟", hour: "小时", hours: "小时",
  count: "数量", total: "总数", max: "上限", min: "下限", sync: "同步", mail: "邮件", message: "邮件", messages: "邮件",
  inbox: "收件箱", pool: "邮箱池", account: "主号", alias: "隐私邮箱", lease: "占用", client: "客户端", challenge: "验证", family: "家庭组", key: "密钥", crypto: "加密", token: "令牌",
  session: "会话", auth: "认证", authenticated: "认证状态", login: "登录", time: "时间", at: "时间", date: "日期", status: "状态", state: "状态", stage: "阶段", event: "事件", mode: "模式", type: "类型",
  code: "代码", name: "名称", label: "标签", error: "错误", reason: "原因", batch: "批次", queue: "队列", task: "任务", job: "任务", retry: "重试", attempt: "尝试", attempts: "尝试次数",
  age: "已用时长", expires: "过期时间", expire: "过期", expired: "已过期", expiration: "过期时间", next: "下次", last: "上次", prev: "前次", previous: "前次",
  renew: "续期", renewal: "续期", renewed: "已续期", refresh: "刷新", keepalive: "保活", alive: "在线", latency: "延迟", elapsed: "耗时", duration: "耗时", interval: "间隔",
  timeout: "超时", cooldown: "等待", ttl: "有效期", healthy: "健康", stale: "过久", valid: "有效", active: "激活", enabled: "启用", disabled: "停用", connected: "连接",
  channel: "通道", purpose: "用途", provider: "服务方", upstream: "上游", remote: "远端", local: "本地", request: "请求", response: "响应", http: "HTTP", ip: "地址",
  host: "主机", port: "端口", worker: "后台任务", shard: "批次", cursor: "位置", version: "版本", source: "来源", target: "目标", owner: "归属",
};
const HIDDEN_RAW_ATTR_RE = /^(?:password|passwd|secret|access_token|refresh_token|csrf_token|cookie|set_cookie|authorization|raw_sql|stack|stacktrace|raw_payload|cipher|ciphertext)$/i;
const RAW_PATH_ATTR_RE = /^(?:path|raw_path|route|uri|url|endpoint|target_path)$/i;
const SAFE_ACRONYM_ZH = new Set(["http", "https", "ip", "api", "otp", "sms", "aps", "imap", "smtp", "tls", "dns", "ttl"]);

function secondsDurationLabel(rawVal) {
  const sec = Number(rawVal);
  if (!Number.isFinite(sec) || sec < 0) return String(rawVal ?? "-");
  if (sec < 60) return tt(`${Math.round(sec)} 秒`, `${Math.round(sec)}s`);
  if (sec < 3600) {
    const min = Math.floor(sec / 60);
    const rem = Math.round(sec % 60);
    return rem ? tt(`${min} 分 ${rem} 秒`, `${min}m ${rem}s`) : tt(`${min} 分钟`, `${min}m`);
  }
  const hr = Math.floor(sec / 3600);
  const min = Math.round((sec % 3600) / 60);
  return min ? tt(`${hr} 小时 ${min} 分`, `${hr}h ${min}m`) : tt(`${hr} 小时`, `${hr}h`);
}

function formatBooleanByKey(normKey, boolVal) {
  if (normKey === "auto_creation_disabled") return boolVal ? tt("已关闭", "Disabled") : tt("仍启用", "Enabled");
  if (normKey === "authenticated" || normKey === "is_authenticated") return boolVal ? tt("已认证", "Authenticated") : tt("未认证", "Unauthenticated");
  if (normKey === "healthy") return boolVal ? tt("正常", "Healthy") : tt("异常", "Unhealthy");
  if (normKey === "connected") return boolVal ? tt("已连接", "Connected") : tt("未连接", "Disconnected");
  return booleanLabel(boolVal);
}

function humanizeAttrKey(rawKey) {
  const norm = diagnosticAttributeName(diagnosticAttributeLeaf(rawKey));
  const hit = LOG_ATTR_LABELS[norm];
  if (hit) return isEnglish.value ? hit[1] : hit[0];
  const parts = norm.split("_").filter(Boolean);
  if (!parts.length) return tt("附加项", "Field");
  if (isEnglish.value) {
    const upper = new Set(["id", "ip", "http", "https", "url", "uri", "api", "otp", "sms", "aps", "uid", "kid", "ttl"]);
    return parts.map((p) => (upper.has(p) ? p.toUpperCase() : p === "ms" ? "(ms)" : p.charAt(0).toUpperCase() + p.slice(1))).join(" ");
  }
  const mapped = parts.map((p) => ATTR_WORD_ZH[p] || (SAFE_ACRONYM_ZH.has(p) ? p.toUpperCase() : ""));
  if (mapped.every(Boolean)) {
    return mapped.reduce((acc, cur) => (!acc ? cur : /^[A-Z0-9]+$/.test(acc.slice(-1)) && /^[A-Z0-9]+$/.test(cur[0]) ? `${acc} ${cur}` : `${acc}${cur}`), "");
  }
  const knownZh = mapped.filter(Boolean).join("");
  return knownZh ? `${knownZh}参数` : "扩展诊断项";
}

const INLINE_ZH_KEY_FIXES = [
  [/\bAge Seconds\s*[:：]\s*(\d+(?:\.\d+)?)\b/gi, (_, n) => `已登录时长：${secondsDurationLabel(Number(n))}`],
  [/\bAge Seconds\b/gi, "已登录时长"],
  [/\bAuthenticated\s*[:：]\s*(true|false|yes|no|是|否)\b/gi, (_, v) => `认证状态：${/^(?:true|yes|是)$/i.test(v) ? "已认证" : "未认证"}`],
  [/\bAuthenticated\b/gi, "认证状态"],
  [/\bNext Renew(?:al)?(?:\s+At)?\b/gi, "下次续期时间"],
  [/\bLast Renew(?:al)?(?:\s+At)?\b/gi, "上次续期时间"],
  [/\bExpires(?:\s+At)?\b/gi, "过期时间"],
  [/\bAccount ID\b/gi, "主号编号"],
  [/\bKeepalive(?:\s+State|\s+Status)?\b/gi, "保活状态"],
  [/\bSession State\b/gi, "会话状态"],
  [/\bStatus Code\b/gi, "响应状态码"],
  [/\bLatency(?:\s*\(?ms\)?)?\b/gi, "响应耗时"],
  [/\bRequest ID\b/gi, "请求编号"],
];

function sanitizeLogInlineTokens(text) {
  let out = sanitizeRuntimeLogText(String(text ?? ""));
  if (!out) return "-";
  if (out === "已整理到操作摘要") return tt("已整理到操作摘要", "Summarized in operation details");
  if (out === "主轮换密钥（当前在用）") return tt("当前主密钥", "Active Primary Key");
  out = out.replace(/\bk(\d{4})q([1-4])\b/gi, (m) => formatKeyringIdLabel(m, isEnglishLocale()));
  out = out.replace(/\bclaim_[A-Za-z0-9_-]{8,}\b/g, (m) => tt(`领取编号 #${m.slice(-4)}`, `Claim #${m.slice(-4)}`));
  if (!/https?:\/\//i.test(out) && /\b[a-z][a-z0-9_.-]*\s*=\s*[^\s,;|]+/i.test(out)) {
    out = formatAuditDetail(out);
  }
  if (!isEnglishLocale()) {
    for (const [pattern, replacer] of INLINE_ZH_KEY_FIXES) {
      out = out.replace(pattern, replacer);
    }
  } else if (/[\u4e00-\u9fff]/.test(out)) {
    return "See details";
  }
  return out;
}

function isSecondsAttrKey(normKey) {
  return normKey === "age_seconds" || normKey === "age_sec" || normKey === "expires_in" || normKey.endsWith("_seconds") || normKey.endsWith("_sec");
}

function isTimestampAttrKey(normKey) {
  return normKey.endsWith("_at") || ["scheduled_for", "time", "expires", "expiration", "next_renew", "next_renewal", "last_renew", "last_renewal", "renew_after", "retry_after"].includes(normKey);
}

function formatFriendlyAttrValue(normKey, rawVal, depth = 0) {
  if (rawVal === null || rawVal === undefined || rawVal === "") return "-";
  if (typeof rawVal === "boolean") return formatBooleanByKey(normKey, rawVal);
  if (typeof rawVal === "number") {
    if (normKey.endsWith("_ms") || normKey === "elapsed" || normKey === "duration") return elapsedLabel(rawVal);
    if (isSecondsAttrKey(normKey)) return secondsDurationLabel(rawVal);
    return normKey.endsWith("_percent") || normKey === "percent" ? `${Math.round(rawVal)}%` : String(rawVal);
  }
  if (Array.isArray(rawVal)) {
    if (!rawVal.length) return tt("无", "None");
    if (depth > 1) return tt(`共 ${rawVal.length} 项`, `${rawVal.length} items`);
    const sep = isEnglishLocale() ? ", " : "、";
    return rawVal.slice(0, 6).map((v) => formatFriendlyAttrValue(normKey, v, depth + 1)).join(sep) + (rawVal.length > 6 ? tt(` 等 ${rawVal.length} 项`, ` (+${rawVal.length - 6})`) : "");
  }
  if (typeof rawVal === "object") {
    const entries = Object.entries(rawVal).filter(([k, v]) => !HIDDEN_RAW_ATTR_RE.test(diagnosticAttributeName(k)) && !RAW_PATH_ATTR_RE.test(diagnosticAttributeName(k)) && hasDiagnosticAttributeValue(v));
    if (!entries.length) return "-";
    if (depth > 1) return tt(`包含 ${entries.length} 项属性`, `${entries.length} properties`);
    return entries.slice(0, 8).map(([k, v]) => `${humanizeAttrKey(k)}: ${formatFriendlyAttrValue(diagnosticAttributeName(diagnosticAttributeLeaf(k)), v, depth + 1)}`).join(" · ");
  }
  const str = String(rawVal).trim();
  if (!str) return "-";
  const lowerStr = str.toLowerCase();
  if (lowerStr === "true" || lowerStr === "false") {
    const boolVal = lowerStr === "true";
    return formatBooleanByKey(normKey, boolVal);
  }
  if (isSecondsAttrKey(normKey) && /^\d+(?:\.\d+)?$/.test(str)) {
    return secondsDurationLabel(Number(str));
  }
  if ((normKey.endsWith("_ms") || normKey === "elapsed" || normKey === "duration") && /^\d+(?:\.\d+)?$/.test(str)) {
    return elapsedLabel(Number(str));
  }
  if (RAW_PATH_ATTR_RE.test(normKey)) {
    return describeRuntimeApiAction(normalizeRuntimeApiPath(str)) || normalizeRuntimeApiPath(str);
  }
  if (normKey.includes("key_id") || /^k\d{4}q[1-4]$/i.test(str)) {
    return formatKeyringIdLabel(str, isEnglish.value);
  }
  if (normKey === "operation" || normKey === "failed_operation" || normKey === "apple_operation" || normKey === "action") {
    return operationCodeLabel(str);
  }
  if (normKey === "error_class") return errorClassLabel(str);
  if (normKey === "cause_category") return causeCategoryLabel(str);
  if (normKey === "schedule_action") return scheduleActionLabel(str);
  if (normKey === "sync_trigger" || normKey === "trigger") return runtimeLogSyncTriggerLabel(str);
  if (normKey === "sync_stage" || normKey === "failed_stage") return stageLabel(str);
  if (normKey === "auto_create_stage") return runtimeLogAutoCreateStageLabel(str);
  if (isTimestampAttrKey(normKey) && /^\d{4}-\d{2}-\d{2}[T\s]/.test(str)) return timestampLabel(str);
  if ((str.startsWith("{") && str.endsWith("}")) || (str.startsWith("[") && str.endsWith("]"))) {
    try { return formatFriendlyAttrValue(normKey, JSON.parse(str), depth); } catch { /* plain text */ }
  }
  return /^[a-z][a-z0-9]*(?:_[a-z0-9]+)+$/.test(str) ? humanizeAttrKey(str) : sanitizeLogInlineTokens(str);
}

const formatStructuredValue = (rawVal) => formatFriendlyAttrValue("detail", rawVal, 0);

function parseInlineKvRecord(text) {
  const raw = String(text || "");
  const eqMatches = [...raw.matchAll(/([A-Za-z][A-Za-z0-9_.-]*(?:\s+[A-Za-z][A-Za-z0-9_.-]*)?)\s*=\s*("[^"]*"|'[^']*'|[^\s,;|]+)/g)];
  if (eqMatches.length) {
    const out = {};
    for (const [, rawK, rawV] of eqMatches) out[rawK.trim()] = rawV.replace(/^['"]|['"]$/g, "");
    return out;
  }
  const colonOut = {};
  let colonHits = 0;
  for (const line of raw.split(/\r?\n/)) {
    const m = line.match(/^\s*([A-Za-z][A-Za-z0-9_.-]*(?:\s+[A-Za-z][A-Za-z0-9_.-]*){0,3})\s*:\s*(.+?)\s*$/);
    if (!m || /^https?$/i.test(m[1])) continue;
    colonOut[m[1].trim()] = m[2].trim().replace(/^['"]|['"]$/g, "");
    colonHits += 1;
  }
  return colonHits > 0 ? colonOut : null;
}

function buildKeyValuePairsFromRecord(recordOrText) {
  let obj = recordOrText;
  if (typeof obj === "string") {
    const trimmed = obj.trim();
    if (!trimmed) return [];
    try {
      obj = JSON.parse(trimmed);
    } catch {
      const kvParsed = !/https?:\/\//i.test(trimmed) ? parseInlineKvRecord(trimmed) : null;
      if (!kvParsed) return [{ key: "summary", label: tt("说明", "Details"), value: sanitizeLogInlineTokens(trimmed) }];
      obj = kvParsed;
    }
  }
  if (!obj || typeof obj !== "object" || Array.isArray(obj)) return [];
  const pairs = [];
  const seen = new Set();
  for (const [rawKey, rawVal] of Object.entries(obj)) {
    if (!hasDiagnosticAttributeValue(rawVal)) continue;
    const norm = diagnosticAttributeName(diagnosticAttributeLeaf(rawKey));
    if (!norm || HIDDEN_RAW_ATTR_RE.test(norm) || RAW_PATH_ATTR_RE.test(norm)) continue;
    const label = humanizeAttrKey(rawKey);
    const value = formatFriendlyAttrValue(norm, rawVal);
    if (!value || value === "-" || seen.has(`${label}::${value}`)) continue;
    seen.add(`${label}::${value}`);
    pairs.push({ key: `${norm}-${pairs.length}`, rawKey, label, value });
  }
  return pairs;
}

const attributePairs = computed(() => {
  if (typeof isEnglish !== "undefined") void isEnglish.value;
  const rawAttrs = props.log?.attributes;
  const source = (rawAttrs && typeof rawAttrs === "object") || (typeof rawAttrs === "string" && rawAttrs.trim()) ? rawAttrs : attributesText.value;
  return buildKeyValuePairsFromRecord(source);
});
const flowContextPairs = (entry) => buildKeyValuePairsFromRecord(flowContextText(entry));
const diagnosticPairs = (entry) => diagnosticLines(entry).map((line, idx) => {
  const sep = line.indexOf(": ");
  return sep === -1
    ? { key: `diag-${idx}`, label: tt("诊断项", "Diagnostic"), value: sanitizeLogInlineTokens(line) }
    : { key: `diag-${idx}`, label: line.slice(0, sep), value: sanitizeLogInlineTokens(line.slice(sep + 2)) };
});

function flowStage(entry) { return hasAutoCreateFlow.value ? entry?.autoCreateStage : entry?.syncStage; }
function flowEvent(entry) { return hasAutoCreateFlow.value ? entry?.autoCreateEvent : entry?.syncEvent; }
function flowPercent(entry) {
  const value = hasAutoCreateFlow.value ? entry?.autoCreatePercent : entry?.syncPercent;
  return value === null || value === undefined ? null : Number(value);
}
function stageLabel(stage) { return hasAutoCreateFlow.value ? runtimeLogAutoCreateStageLabel(stage) : runtimeLogSyncStageLabel(stage); }
function flowStageLabel(entry) { return stageLabel(flowStage(entry)); }
function flowContextText(entry) { return runtimeLogFlowContextText(entry); }
function booleanLabel(value) {
  if (value === true) return tt("是", "Yes");
  if (value === false) return tt("否", "No");
  return "-";
}

function diagnosticAttributeName(value) {
  return String(value ?? "").trim().replace(/([A-Z]+)([A-Z][a-z])/g, "$1_$2").replace(/([a-z0-9])([A-Z])/g, "$1_$2").replace(/[\s-]+/g, "_").replace(/_+/g, "_").toLowerCase();
}

function diagnosticAttributeLeaf(value) {
  const text = String(value ?? "");
  let leafStart = 0;
  let escaped = false;
  for (let i = 0; i < text.length; i += 1) {
    const ch = text[i];
    if (escaped) { escaped = false; continue; }
    if (ch === "\\") { escaped = true; continue; }
    if (ch === ".") leafStart = i + 1;
  }
  return text.slice(leafStart).replaceAll("\\.", ".").replaceAll("\\\\", "\\");
}

function hasDiagnosticAttributeValue(value) {
  return !(value === undefined || value === null || (typeof value === "string" && value.trim() === ""));
}

function diagnosticAttribute(entry, ...names) {
  for (const name of names) {
    const direct = entry?.[name];
    if (hasDiagnosticAttributeValue(direct)) return direct;
  }
  const normalizedNames = new Set(names.map(diagnosticAttributeName));
  for (const attributes of [entry?.attributes, entry?.fields]) {
    if (!attributes || typeof attributes !== "object" || Array.isArray(attributes)) continue;
    for (const [key, value] of Object.entries(attributes)) {
      if (normalizedNames.has(diagnosticAttributeName(diagnosticAttributeLeaf(key))) && hasDiagnosticAttributeValue(value)) return value;
    }
  }
  return undefined;
}

function diagnosticBoolean(entry, ...names) {
  const value = diagnosticAttribute(entry, ...names);
  if (value === null || value === undefined || value === "") return null;
  if (typeof value === "boolean") return value;
  const normalized = String(value).trim().toLowerCase();
  if (["true", "1", "yes"].includes(normalized)) return true;
  if (["false", "0", "no"].includes(normalized)) return false;
  return null;
}

function resultStateRecorded(entry) { return diagnosticBoolean(entry, "resultStateRecorded", "result_state_recorded", "ResultStateRecorded"); }
function batchElapsedMs(entry) {
  const value = diagnosticAttribute(entry, "batchElapsedMs", "batch_elapsed_ms", "BatchElapsedMs");
  if (value === null || value === undefined || value === "" || typeof value === "boolean") return null;
  const ms = Number(value);
  return Number.isFinite(ms) && ms >= 0 ? Math.trunc(ms) : null;
}

function retryLabel(entry) {
  const upstream = entry?.upstreamRetryable;
  const retryable = entry?.retryable;
  if (upstream !== null && upstream !== undefined) {
    return tt(`${booleanLabel(retryable)}（Apple：${booleanLabel(upstream)}）`, `${booleanLabel(retryable)} (Apple: ${booleanLabel(upstream)})`);
  }
  return booleanLabel(retryable);
}

function elapsedLabel(value) {
  const ms = Number(value);
  if (!Number.isFinite(ms) || ms < 0) return "-";
  if (ms < 1000) return tt(`${Math.round(ms)} 毫秒`, `${Math.round(ms)} ms`);
  const sec = ms / 1000;
  if (sec < 60) {
    const s = sec.toFixed(sec < 10 ? 1 : 0);
    return tt(`${s} 秒`, `${s}s`);
  }
  const min = Math.floor(sec / 60);
  const rem = Math.round(sec % 60);
  return rem ? tt(`${min} 分 ${rem} 秒`, `${min}m ${rem}s`) : tt(`${min} 分钟`, `${min}m`);
}

function timestampLabel(value) {
  const formatted = formatTime(value, { seconds: true });
  return formatted === "-" ? String(value || "-") : formatted;
}

function scheduleActionLabel(value) {
  switch (String(value || "").toLowerCase()) {
    case "continue": return tt("继续按计划执行", "Continue on schedule");
    case "disabled": return tt("已关闭自动创建", "Auto-create disabled");
    case "none": return tt("没有后续计划", "No follow-up schedule");
    default: {
      const raw = String(value || "-");
      return isEnglishLocale() && /[\u4e00-\u9fff]/.test(raw) ? "See details" : raw;
    }
  }
}

const ERROR_CLASS_ZH = { account_state: "账号状态", apple_upstream: "Apple 服务", capacity: "容量限制", context: "任务信息", crypto: "加密密钥", internal: "系统内部", persistence: "数据保存", schedule: "定时计划", session: "登录状态" };
const ERROR_CLASS_EN = { account_state: "Account State", apple_upstream: "Apple Service", capacity: "Capacity Limit", context: "Task Info", crypto: "Encryption Key", internal: "Internal", persistence: "Data Save", schedule: "Schedule", session: "Sign-In Session" };
function errorClassLabel(value) {
  const key = String(value || "").toLowerCase();
  const mapped = isEnglishLocale() ? ERROR_CLASS_EN[key] : ERROR_CLASS_ZH[key];
  if (mapped) return mapped;
  const raw = String(value || "-");
  return isEnglishLocale() && /[\u4e00-\u9fff]/.test(raw) ? "Other Error" : raw;
}

const CAUSE_CATEGORY_ZH = { account_state: "账号状态异常", apple_upstream: "Apple 返回异常", capacity: "容量已满", context: "已取消或超时", crypto: "加密处理出错", internal: "系统内部出错", persistence: "保存数据出错", plan_conflict: "计划冲突", schedule: "定时计划", session: "登录状态失效" };
const CAUSE_CATEGORY_EN = { account_state: "Account State", apple_upstream: "Apple Error", capacity: "Capacity Limit", context: "Cancelled or Timed Out", crypto: "Key Error", internal: "Internal Error", persistence: "Save Failed", plan_conflict: "Schedule Conflict", schedule: "Schedule", session: "Session Expired" };
function causeCategoryLabel(value) {
  const key = String(value || "").toLowerCase();
  const mapped = isEnglishLocale() ? CAUSE_CATEGORY_EN[key] : CAUSE_CATEGORY_ZH[key];
  if (mapped) return mapped;
  const raw = String(value || "-");
  return isEnglishLocale() && /[\u4e00-\u9fff]/.test(raw) ? "Other Cause" : raw;
}

function operationCodeLabel(value) {
  return sanitizeLogInlineTokens(runtimeLogOperationLabel(value));
}

function diagnosticLines(entry) {
  if (!entry) return [];
  const lines = [];
  const push = (zhKey, enKey, val) => lines.push(`${tt(zhKey, enKey)}: ${val}`);
  if (entry.errorCode) push("诊断码", "Error Code", entry.errorCode);
  if (entry.errorClass) push("错误类别", "Error Class", errorClassLabel(entry.errorClass));
  if (entry.causeCategory) push("原因分类", "Cause Category", causeCategoryLabel(entry.causeCategory));
  if (entry.errorContext) push("失败原因", "Failure Reason", formatRuntimeLogErrorText(entry.errorContext) || sanitizeLogInlineTokens(entry.errorContext));
  if (entry.failedStage) push("失败步骤", "Failed Stage", stageLabel(entry.failedStage));
  if (entry.failedOperation) push("失败操作", "Failed Operation", operationCodeLabel(entry.failedOperation));
  if (entry.operation) push("Apple 操作", "Operation", operationCodeLabel(entry.operation));
  if (entry.httpStatus !== null && entry.httpStatus !== undefined) push("HTTP 状态", "HTTP Status", entry.httpStatus);
  if (entry.retryable !== null && entry.retryable !== undefined) push("可重试", "Retryable", retryLabel(entry));
  else if (entry.upstreamRetryable !== null && entry.upstreamRetryable !== undefined) push("Apple 可重试", "Upstream Retryable", booleanLabel(entry.upstreamRetryable));
  if (entry.elapsedMs !== null && entry.elapsedMs !== undefined) push("已耗时", "Elapsed", elapsedLabel(entry.elapsedMs));
  const batchElapsed = batchElapsedMs(entry);
  if (batchElapsed !== null) push("批次耗时", "Batch Elapsed", elapsedLabel(batchElapsed));
  if (entry.scheduleAction) push("计划动作", "Schedule Action", scheduleActionLabel(entry.scheduleAction));
  if (entry.scheduledFor) push("计划时间", "Scheduled For", timestampLabel(entry.scheduledFor));
  if (entry.attemptedAt) push("实际执行", "Attempted At", timestampLabel(entry.attemptedAt));
  if (entry.nextRunAt) push("下次执行", "Next Run", timestampLabel(entry.nextRunAt));
  if (entry.remoteSideEffectPossible !== null && entry.remoteSideEffectPossible !== undefined) push("可能已在 Apple 生效", "May Have Changed on Apple", booleanLabel(entry.remoteSideEffectPossible));
  if (entry.pendingConfirmation !== null && entry.pendingConfirmation !== undefined) push("待确认", "Pending Confirm", booleanLabel(entry.pendingConfirmation));
  if (entry.failureStateRecorded !== null && entry.failureStateRecorded !== undefined) push("失败已记录", "Failure Saved", booleanLabel(entry.failureStateRecorded));
  if (entry.autoCreationDisabled !== null && entry.autoCreationDisabled !== undefined) push("自动创建", "Auto-Create", entry.autoCreationDisabled ? tt("已关闭", "Disabled") : tt("仍启用", "Enabled"));
  const resultRecorded = resultStateRecorded(entry);
  if (resultRecorded !== null) push("状态已保存", "State Saved", booleanLabel(resultRecorded));
  if (entry.confirmationAttempt !== null && entry.confirmationAttempt !== undefined) push("确认次数", "Confirm Try", tt(`第 ${entry.confirmationAttempt} 次`, `#${entry.confirmationAttempt}`));
  if (entry.serviceCodeFingerprint) push("校验摘要", "Code Digest", entry.serviceCodeFingerprint);
  return lines;
}

function isFailureDiagnosticLog(entry) {
  if (!entry) return false;
  const lvl = String(entry.level || "").toLowerCase();
  if (lvl === "error" || lvl === "warn" || lvl === "warning" || lvl === "fatal") return true;
  if (Number(entry.httpStatus) >= 400) return true;
  return Boolean(
    entry.errorCode || entry.errorClass || entry.causeCategory || entry.errorContext ||
    entry.errorDetail || entry.failedStage || entry.failedOperation || entry.failureStateRecorded,
  );
}

function diagnosticText(entry) { return diagnosticLines(entry).join("\n"); }

function hasDiagnosticDetails(entry) {
  if (!entry) return false;
  return Boolean(
    entry.errorCode || entry.errorClass || entry.causeCategory || entry.errorContext ||
    entry.failedStage || entry.failedOperation || entry.operation ||
    (entry.httpStatus !== null && entry.httpStatus !== undefined) ||
    (entry.retryable !== null && entry.retryable !== undefined) ||
    (entry.upstreamRetryable !== null && entry.upstreamRetryable !== undefined) ||
    entry.scheduleAction || entry.scheduledFor || entry.attemptedAt || entry.nextRunAt ||
    batchElapsedMs(entry) !== null ||
    (entry.remoteSideEffectPossible !== null && entry.remoteSideEffectPossible !== undefined) ||
    (entry.pendingConfirmation !== null && entry.pendingConfirmation !== undefined) ||
    (entry.failureStateRecorded !== null && entry.failureStateRecorded !== undefined) ||
    (entry.autoCreationDisabled !== null && entry.autoCreationDisabled !== undefined) ||
    resultStateRecorded(entry) !== null ||
    (entry.confirmationAttempt !== null && entry.confirmationAttempt !== undefined) ||
    entry.serviceCodeFingerprint,
  );
}

function isFailedFlowEntry(entry) {
  return entry?.level === "error" || ["failed", "run_failed"].includes(flowEvent(entry)) || flowStage(entry) === "failed" || Boolean(entry?.errorDetail);
}
function isCompletedFlowEntry(entry) {
  return ["completed", "run_completed", "run_completed_with_warning"].includes(flowEvent(entry)) || flowStage(entry) === "completed";
}
function isDeferredFlowEntry(entry) {
  return flowEvent(entry) === "run_deferred" || flowStage(entry) === "deferred";
}

function flowLogText() {
  const lines = hasAutoCreateFlow.value
    ? [
        tt("自动创建流程", "Auto-Create Timeline"),
        `${tt("创建编号", "Auto-Create Run ID")}: ${flowRunId.value}`,
        `${t("recordsSec.colAccount")}: ${accountDisplayLabel.value}`,
        `${tt("流程记录", "Steps")}: ${orderedFlowLogs.value.length}`,
      ]
    : [
        `${tt("同步编号", "Sync Run ID")}: ${flowRunId.value}`,
        `${t("recordsSec.colAccount")}: ${accountDisplayLabel.value}`,
        `${tt("触发方式", "Trigger")}: ${syncTriggerLabel.value}`,
        `${tt("流程记录", "Steps")}: ${orderedFlowLogs.value.length}`,
      ];
  if (flowDuration.value) lines.push(`${t("recordsSec.colElapsed")}: ${flowDuration.value}`);

  for (const entry of orderedFlowLogs.value) {
    const stage = flowStageLabel(entry);
    const metrics = [];
    const percent = flowPercent(entry);
    if (percent !== null) metrics.push(`${Math.round(percent)}%`);
    if (hasSyncFlow.value && entry.syncBatch !== null) metrics.push(tt(`第 ${entry.syncBatch} 批`, `Batch #${entry.syncBatch}`));
    lines.push(
      "",
      `[${formatTime(entry.time, { seconds: true })}] ${stage}${metrics.length ? ` (${metrics.join(", ")})` : ""}`,
      `${t("recordsSec.colLevel")}: ${String(entry.level || "info").toUpperCase()}`,
      `${t("recordsSec.colSource")}: ${formatRuntimeLogSourceLabel(entry.source)}`,
      `${t("recordsSec.detailRawMessage")}: ${formatEntryMessage(entry)}`,
    );
    if (entry.requestId) lines.push(`${t("recordsSec.detailRequestId")}: ${entry.requestId}`);
    if (entry.failedStage) lines.push(`${tt("失败步骤", "Failed Stage")}: ${stageLabel(entry.failedStage)}`);
    if (entry.errorDetail) lines.push(`${t("recordsSec.detailErrorDetail")}: ${sanitizeLogInlineTokens(entry.errorDetail)}`);
    if (entry.failedOperation) lines.push(`${tt("操作位置", "Failed Operation")}: ${operationCodeLabel(entry.failedOperation)}`);
    const diagnostics = diagnosticLines(entry);
    if (diagnostics.length) lines.push(`${tt("失败诊断", "Diagnostics")}:`, ...diagnostics);
    const contextPairs = flowContextPairs(entry);
    if (contextPairs.length) lines.push(`${tt("步骤上下文", "Step Context")}:`, ...contextPairs.map((item) => `${item.label}: ${item.value}`));
  }
  return lines.join("\n");
}

const fullLogText = computed(() => {
  if (!props.log) return "";
  if (hasFlow.value) return flowLogText();
  const lines = [
    `${t("recordsSec.colTime")}: ${formatTime(props.log.time, { seconds: true })}`,
    `${t("recordsSec.colLevel")}: ${String(props.log.level || "info").toUpperCase()}`,
    `${t("recordsSec.colSource")}: ${formatRuntimeLogSourceLabel(props.log.source)}`,
  ];
  if (props.log.accountId) lines.push(`${t("recordsSec.colAccount")}: #${props.log.accountId}`);
  if (mappedOperationSummary.value) lines.push(`${tt("操作分类", "Operation")}: ${mappedOperationSummary.value}`);
  if (props.log.requestId) lines.push(`${t("recordsSec.detailRequestId")}: ${props.log.requestId}`);
  lines.push("", `${t("recordsSec.detailRawMessage")}:`, formatEntryMessage(props.log));
  const diagnostics = diagnosticText(props.log);
  if (diagnostics) lines.push("", `${tt("失败诊断", "Diagnostics")}:`, diagnostics);
  if (sanitizedAttributesText.value) lines.push("", `${t("recordsSec.detailAttributes")}:`, sanitizedAttributesText.value);
  return lines.join("\n");
});

async function copyLog() {
  if (copying.value || props.flowLoading || !fullLogText.value) return;
  copying.value = true;
  const copied = await copyText(fullLogText.value);
  copying.value = false;
  copyFeedback.value = copied
    ? hasAutoCreateFlow.value ? tt("已复制自动创建记录", "Auto-create timeline copied")
      : hasSyncFlow.value ? tt("已复制同步记录", "Sync timeline copied") : tt("已复制日志", "Log copied")
    : tt("复制失败，请手动复制", "Copy failed; please copy manually");
  window.clearTimeout(feedbackTimer);
  feedbackTimer = window.setTimeout(() => { copyFeedback.value = ""; }, 1800);
}

watch(() => [props.modelValue, props.log?.id], () => { copyFeedback.value = ""; });
watch(() => [props.modelValue, orderedFlowLogs.value.length, props.flowLoading], () => { void nextTick(updateFlowScrollMask); });
onBeforeUnmount(() => { window.clearTimeout(feedbackTimer); });
</script>

<style scoped>
.runtime-log-detail__toolbar { display: flex; min-height: 32px; align-items: center; justify-content: flex-end; gap: 8px; margin-bottom: 12px; }
.runtime-log-detail__feedback { min-width: 0; color: var(--text-secondary); font-size: 12px; overflow-wrap: anywhere; }
.runtime-log-detail__meta { display: grid; grid-template-columns: repeat(2, minmax(0, 1fr)); margin: 0 0 16px; border: 1px solid var(--lg-row-border, var(--border)); border-radius: var(--lg-inner-radius-3, 16px); overflow: hidden; font-variant-numeric: tabular-nums lining-nums; -webkit-backdrop-filter: none; backdrop-filter: none; }
.runtime-log-detail__meta > div { display: grid; min-width: 0; grid-template-columns: 110px minmax(0, 1fr); align-items: center; min-height: 42px; padding: 8px 12px; border-bottom: 1px solid var(--lg-row-border, var(--border)); }
.runtime-log-detail__meta > div:nth-child(odd):not(.runtime-log-detail__meta-wide):not(.runtime-log-detail__meta-row-wide) { border-right: 1px solid var(--lg-row-border, var(--border)); }
.runtime-log-detail__meta-row-wide { grid-column: 1 / -1; }
.runtime-log-detail__meta-wide { grid-column: 1 / -1; border-bottom: 0 !important; }
.runtime-log-detail__meta dt { color: var(--text-secondary); font-size: 12px; }
.runtime-log-detail__meta dd, .runtime-log-detail__meta code { min-width: 0; overflow-wrap: anywhere; }
.runtime-log-detail__section + .runtime-log-detail__section { margin-top: 16px; }
.runtime-log-detail__section-heading { display: flex; min-height: 28px; align-items: baseline; justify-content: space-between; flex-wrap: wrap; gap: 6px 16px; margin-bottom: 8px; }
.runtime-log-detail__section h3 { margin: 0 0 7px; font-size: 13px; font-weight: 700; }
.runtime-log-detail__section-heading h3 { margin: 0; }
.runtime-log-detail__section-heading > span { color: var(--text-secondary); font-size: 12px; }
.runtime-log-detail__section > pre, .runtime-log-flow pre, .runtime-log-detail__message-box, .runtime-log-flow__error-box { box-sizing: border-box; width: 100%; max-width: 100%; margin: 0; padding: 12px 14px; overflow: auto; color: var(--lg-text-strong, var(--text)); font-size: 13px; line-height: 1.6; font-variant-numeric: tabular-nums lining-nums; white-space: pre-wrap; overflow-wrap: anywhere; word-break: break-word; border: 1px solid var(--lg-row-border, var(--border)); border-radius: 12px; -webkit-backdrop-filter: none; backdrop-filter: none; }
.runtime-log-detail__kv-grid { display: grid; grid-template-columns: repeat(2, minmax(0, 1fr)); margin: 0; border: 1px solid var(--lg-row-border, var(--border)); border-radius: 12px; overflow: hidden; font-variant-numeric: tabular-nums lining-nums; -webkit-backdrop-filter: none; backdrop-filter: none; }
.runtime-log-detail__kv-grid > div { display: grid; min-width: 0; grid-template-columns: 118px minmax(0, 1fr); gap: 8px; align-items: baseline; padding: 8px 12px; border-bottom: 1px solid var(--lg-row-border, var(--border)); }
.runtime-log-detail__kv-grid > div:nth-child(odd) { border-right: 1px solid var(--lg-row-border, var(--border)); }
.runtime-log-detail__kv-grid dt { color: var(--lg-text-subtle, var(--text-secondary)); font-size: 12px; }
.runtime-log-detail__kv-grid dd { min-width: 0; margin: 0; color: var(--lg-text-strong, var(--text)); font-size: 12.5px; line-height: 1.5; overflow-wrap: anywhere; }
.runtime-log-detail__kv-grid--compact { margin-top: 8px; }
.runtime-log-flow__error-box { color: var(--lg-err-fg, var(--danger)); background: var(--lg-err-bg, var(--el-color-danger-light-9)); border-color: var(--lg-err-rim, var(--el-color-danger-light-7)); font-size: 12.5px; }
.runtime-log-detail__section > pre { max-height: min(42vh, 380px); }
.runtime-log-flow__loading { min-height: 200px; padding: 12px 4px; }
.runtime-log-flow__load-error { display: grid; justify-items: start; gap: 10px; margin-bottom: 14px; }
.runtime-log-flow__load-error p { margin: 0; color: var(--text-secondary); font-size: 12px; }
.runtime-log-flow__partial { margin-bottom: 14px; }
.runtime-log-flow { max-height: min(58vh, 620px); margin: 0; padding: 4px 2px 4px 20px; overflow: auto; list-style: none; font-variant-numeric: tabular-nums lining-nums; }
.runtime-log-flow__item { position: relative; min-width: 0; padding: 0 6px 20px 24px; border-left: 2px solid var(--lg-row-border, var(--border)); -webkit-backdrop-filter: none !important; backdrop-filter: none !important; }
.runtime-log-flow__item:last-child { padding-bottom: 2px; border-left-color: transparent; }
.runtime-log-flow__marker { position: absolute; top: 7px; left: -7px; box-sizing: border-box; width: 12px; height: 12px; background: var(--surface); border: 3px solid var(--primary); border-radius: 50%; }
.runtime-log-flow__item--failed .runtime-log-flow__marker { border-color: var(--danger); }
.runtime-log-flow__item--completed .runtime-log-flow__marker { border-color: var(--success); }
.runtime-log-flow__item--deferred .runtime-log-flow__marker { border-color: var(--warning); }
.runtime-log-flow__content { min-width: 0; }
.runtime-log-flow__header, .runtime-log-flow__source { display: flex; min-width: 0; align-items: center; flex-wrap: wrap; gap: 7px; }
.runtime-log-flow__header time { color: var(--lg-text-subtle, var(--text-secondary)); font-family: "SFMono-Regular", Consolas, "Liberation Mono", monospace; font-size: 12px; font-variant-numeric: tabular-nums lining-nums; }
.runtime-log-flow__metric { color: var(--lg-text-subtle, var(--text-secondary)); font-size: 12px; font-variant-numeric: tabular-nums lining-nums; }
.runtime-log-flow__failed-stage { color: var(--lg-err-fg, var(--danger)); font-size: 12px; font-weight: 700; }
.runtime-log-flow__message { margin: 7px 0 5px; line-height: 1.55; overflow-wrap: anywhere; }
.runtime-log-flow__source { color: var(--lg-text-subtle, var(--text-secondary)); font-size: 12px; }
.runtime-log-flow__source code { min-width: 0; overflow-wrap: anywhere; }
.runtime-log-flow__diagnostics { display: grid; grid-template-columns: repeat(2, minmax(0, 1fr)); gap: 0 12px; margin: 10px 0 0; padding: 8px 10px; border: 1px solid var(--lg-row-border, var(--border)); border-radius: 12px; font-variant-numeric: tabular-nums lining-nums; -webkit-backdrop-filter: none; backdrop-filter: none; }
.runtime-log-flow__diagnostics > div { display: grid; min-width: 0; grid-template-columns: max-content minmax(0, 1fr); gap: 8px; align-items: baseline; padding: 4px 0; }
.runtime-log-flow__diagnostics dt { color: var(--lg-text-subtle, var(--text-secondary)); font-size: 12px; white-space: nowrap; }
.runtime-log-flow__diagnostics dd { min-width: 0; margin: 0; overflow-wrap: anywhere; font-size: 12px; }
.runtime-log-flow__diagnostics code { overflow-wrap: anywhere; }
.runtime-log-flow__error-context { margin-top: 10px; }
.runtime-log-flow__error-context strong { display: block; margin-bottom: 5px; color: var(--danger); font-size: 12px; }
.runtime-log-flow__error-context p { margin: 7px 0 0; color: var(--text-secondary); font-size: 12px; }
.runtime-log-flow__error-context code { color: var(--danger); overflow-wrap: anywhere; }
.runtime-log-flow__error-context pre { color: var(--lg-err-fg, var(--danger)); background: var(--lg-err-bg, var(--el-color-danger-light-9)); border-color: var(--lg-err-rim, var(--el-color-danger-light-7)); }
.runtime-log-flow__context { margin-top: 9px; }
.runtime-log-flow__context summary { width: fit-content; color: var(--primary); font-size: 12px; cursor: pointer; }
.runtime-log-flow__context pre { max-height: 240px; margin-top: 7px; }
.runtime-log-detail__raw-collapse { margin-top: 16px; padding: 10px 14px; border: 1px solid var(--lg-row-border, var(--border)); border-radius: 12px; }
.runtime-log-detail__raw-collapse summary { width: fit-content; color: var(--text-secondary); font-size: 12.5px; font-weight: 600; cursor: pointer; user-select: none; }
.runtime-log-detail__raw-body { display: grid; gap: 10px; margin-top: 10px; }
.runtime-log-detail__raw-item { display: grid; gap: 4px; min-width: 0; }
.runtime-log-detail__raw-label { font-size: 11.5px; color: var(--text-secondary); font-weight: 600; }
.runtime-log-detail__raw-item code, .runtime-log-detail__raw-item pre { box-sizing: border-box; width: 100%; max-width: 100%; margin: 0; padding: 8px 10px; overflow: auto; max-height: 240px; font-family: ui-monospace, SFMono-Regular, Consolas, "Liberation Mono", monospace; font-size: 12px; line-height: 1.5; white-space: pre-wrap; overflow-wrap: anywhere; word-break: break-word; background: transparent; border: 1px solid var(--border); border-radius: 8px; }
@media (max-width: 600px) {
  .runtime-log-detail__meta { grid-template-columns: minmax(0, 1fr); }
  .runtime-log-detail__meta > div { grid-template-columns: 92px minmax(0, 1fr); border-right: 0 !important; border-bottom: 1px solid var(--border); }
  .runtime-log-detail__meta-wide, .runtime-log-detail__meta-row-wide { grid-column: auto; }
  .runtime-log-detail__meta-wide { border-bottom: 0 !important; }
  .runtime-log-detail__section > pre { max-height: 34vh; max-height: 34dvh; padding: 10px; font-size: 12px; }
  .runtime-log-flow { max-height: 52vh; max-height: 52dvh; padding-left: 9px; }
  .runtime-log-flow__item { padding-left: 18px; }
  .runtime-log-flow__header { align-items: flex-start; }
  .runtime-log-flow__header time { width: 100%; }
  .runtime-log-flow pre { padding: 10px; font-size: 12px; }
  .runtime-log-flow__diagnostics, .runtime-log-detail__kv-grid { grid-template-columns: minmax(0, 1fr); }
  .runtime-log-detail__kv-grid > div { grid-template-columns: 96px minmax(0, 1fr); border-right: 0 !important; }
}
</style>
