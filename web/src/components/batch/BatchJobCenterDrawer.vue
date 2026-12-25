<template>
  <el-drawer
    v-model="batch.state.drawerOpen"
    class="batch-center-drawer lg-drawer-surface lg-tier-3"
    direction="rtl"
    size="min(94vw, 660px)"
    :title="t('tasksSec.quickDrawerTitle')"
    append-to-body
  >
    <div class="batch-center page-stack">
      <div class="batch-center__bar">
        <div ref="modeTrackRef" class="lg-segmented" role="tablist" :aria-label="t('tasksSec.quickDrawerTitle')">
          <span class="lg-segmented__thumb" :style="thumbStyle" aria-hidden="true" />
          <button
            type="button"
            role="tab"
            class="lg-segmented__btn lg-tabular"
            :class="{ 'is-active': batch.state.activeTab === 'queue' }"
            :aria-selected="batch.state.activeTab === 'queue' ? 'true' : 'false'"
            :data-seg-active="batch.state.activeTab === 'queue' ? 'true' : 'false'"
            @click="batch.state.activeTab = 'queue'"
          >
            {{ t("tasksSec.tabQueueWithCount", { n: formatNumber(jobsTotal) }) }}
          </button>
          <button
            type="button"
            role="tab"
            class="lg-segmented__btn"
            :class="{ 'is-active': batch.state.activeTab === 'create' }"
            :aria-selected="batch.state.activeTab === 'create' ? 'true' : 'false'"
            :data-seg-active="batch.state.activeTab === 'create' ? 'true' : 'false'"
            @click="switchToCreate"
          >
            {{ t("tasksSec.tabCreate") }}
          </button>
        </div>
        <el-button
          v-if="batch.state.activeTab === 'queue'"
          size="small"
          :icon="Refresh"
          :loading="loading"
          :aria-label="t('tasksSec.refreshBtn')"
          @click="loadJobs()"
        >
          {{ t("tasksSec.refreshBtn") }}
        </el-button>
      </div>

      <RequestAlert v-if="errorMsg" :error="errorMsg" closable @close="errorMsg = null" />

      <Transition name="lg-swap" mode="out-in">
        <div v-if="batch.state.activeTab === 'queue'" key="queue" class="page-stack">
        <div class="batch-filter-pills" role="group" :aria-label="t('tasksSec.filterAria')">
          <button
            v-for="opt in statusFilters"
            :key="opt.value"
            type="button"
            class="batch-pill lg-tabular"
            :class="{ 'is-active': statusFilter === opt.value }"
            @click="applyStatusFilter(opt.value)"
          >
            {{ opt.label }}
          </button>
        </div>

        <div v-if="queueTimestampLabel" class="batch-queue-ts lg-tabular" role="status">
          {{ queueTimestampLabel }}
        </div>

        <div v-if="loading && !jobs.length" class="lg-crystal-subrow batch-box">
          <GlassSkeleton variant="table" :rows="4" :label="t('tasksSec.loadingQueueAria')" />
        </div>
        <div v-else-if="!jobs.length" class="lg-crystal-tray batch-box batch-empty">
          <div class="batch-empty__inner lg-crystal-subrow">
            <strong>{{ t("tasksSec.emptyQueueTitle") }}</strong>
            <p>{{ t("tasksSec.emptyQueueHint") }}</p>
            <small v-if="queueTimestampLabel" class="batch-empty__ts lg-tabular">{{ queueTimestampLabel }}</small>
            <el-button type="primary" size="small" @click="switchToCreate">{{ t("tasksSec.startFirstTaskBtn") }}</el-button>
          </div>
        </div>

        <div v-else class="lg-crystal-tray batch-box batch-stage-fill batch-job-stage">
          <div class="batch-job-list">
            <article
              v-for="(job, jobIdx) in jobs"
              :key="job.id"
              class="batch-job-card lg-crystal-subrow"
              :class="{ 'lg-completed-item': isCompletedStatus(job.status) }"
            >
              <header class="batch-job-card__head">
                <div class="batch-job-card__titles">
                  <strong class="batch-job-id-group">
                    <span class="lg-tabular">{{ formatFriendlyJobHeading(job, jobIdx) }}</span>
                    <button
                      type="button"
                      class="batch-id-copy"
                      :title="`${t('tasksSec.shortIdCopyTitle')} (${job.id})`"
                      :aria-label="t('tasksSec.shortIdCopyTitle')"
                      @click.stop="handleCopyJobId(job.id)"
                    >
                      <el-icon><CopyDocument /></el-icon>
                    </button>
                  </strong>
                  <CompletionBadge
                    v-if="isCompletedStatus(job.status)"
                    :timestamp="resolveJobFinishedAt(job)"
                    :fallback-zh="statusMeta(job.status).label"
                    :fallback-en="statusMeta(job.status).label"
                    :just-completed="drawerCompletionShimmer.isShining(`drawer-job:${job.id}`)"
                  />
                  <span v-else class="lg-badge" :class="statusMeta(job.status).badgeTone">{{ statusMeta(job.status).label }}</span>
                  <span v-if="job.dead_letter_items > 0" class="lg-badge lg-badge--err lg-tabular">
                    {{ t("tasksSec.deadLetterBadge", { n: formatNumber(job.dead_letter_items) }) }}
                  </span>
                </div>
                <small class="batch-job-timestamps lg-tabular">
                  <span>{{ tt("创建时间", "Created") }} {{ formatJobTs(resolveJobCreatedAt(job)) }}</span>
                  <span>· {{ tt("开始时间", "Started") }} {{ formatJobStartedLabel(job) }}</span>
                  <span v-if="isTerminalJob(job.status) || resolveJobFinishedAt(job)">· {{ tt("完成时间", "Finished") }} {{ formatJobTs(resolveJobFinishedAt(job)) }}</span>
                  <span v-else>· {{ tt("完成时间", "Finished") }} {{ isQueuedJob(job.status) ? tt("排队中", "Queued") : tt("进行中", "In progress") }}</span>
                </small>
              </header>

              <div class="batch-progress">
                <SegmentedBatchProgress
                  :completed="Number(job.completed_items ?? 0)"
                  :total="Math.max(1, Number(job.total_items ?? 0))"
                  :shard-size="Math.max(1, Number(job.shard_size ?? 10))"
                  :status="job.status"
                  :batch-label-formatter="(cur, total) => tt(`第 ${cur}/${total} 批`, `Batch ${cur}/${total}`)"
                />
                <span class="lg-tabular">
                  {{
                    t("tasksSec.progressSummary", {
                      done: formatNumber(job.completed_items ?? 0),
                      total: formatNumber(job.total_items ?? 0),
                      pct: Math.round(Number(job.progress_pct) || 0),
                      ok: formatNumber(job.succeeded_items ?? 0),
                      shard: formatNumber(job.shard_size ?? 10),
                    })
                  }}
                </span>
              </div>

              <p v-if="job.last_error" class="batch-job-card__err">{{ localizeDrawerText(job.last_error) }}</p>

              <footer class="batch-job-card__actions">
                <template v-if="canControlJob(job)">
                  <el-button
                    v-if="job.status === 'queued' || job.status === 'running'"
                    size="small"
                    :loading="actingId === job.id"
                    @click="runAction(job.id, 'pause')"
                  >
                    {{ t("tasksSec.pauseBtn") }}
                  </el-button>
                  <el-button
                    v-if="job.status === 'paused'"
                    size="small"
                    type="primary"
                    plain
                    :loading="actingId === job.id"
                    @click="runAction(job.id, 'resume')"
                  >
                    {{ t("tasksSec.resumeBtn") }}
                  </el-button>
                  <HoldConfirmButton
                    v-if="job.status === 'queued' || job.status === 'running' || job.status === 'paused'"
                    size="small"
                    :label="t('tasksSec.cancelBtn')"
                    :holding-label="tt('继续按住确认取消…', 'Hold to cancel…')"
                    :loading-label="tt('取消中…', 'Cancelling…')"
                    :loading="actingId === job.id"
                    @confirm="runAction(job.id, 'cancel')"
                  />
                  <el-button
                    v-if="job.dead_letter_items > 0 && job.status !== 'running' && job.status !== 'queued'"
                    size="small"
                    type="warning"
                    :loading="actingId === job.id"
                    @click="runAction(job.id, 'retry-dead-letter')"
                  >
                    {{ t("tasksSec.retryDeadLetterBtn", { n: formatNumber(job.dead_letter_items) }) }}
                  </el-button>
                </template>
                <el-button size="small" link type="primary" @click="toggleInspect(job.id)">
                  {{ expandedJobId === job.id ? t("tasksSec.collapseItemsBtn") : t("tasksSec.expandItemsBtn") }}
                </el-button>
              </footer>

              <div v-if="expandedJobId === job.id" class="batch-items-pane">
                <div class="batch-items-pane__head">
                  <span class="lg-tabular">{{ t("tasksSec.subitemsSummary", { total: formatNumber(itemsTotal), range: "", refreshing: "" }) }}</span>
                  <el-checkbox v-model="deadLetterOnly" size="small" @change="changeItemsFilter(job.id)">
                    {{ t("tasksSec.deadLetterOnlyLabel") }}
                  </el-checkbox>
                </div>
                <div v-if="itemsLoading" class="batch-items-empty">{{ t("tasksSec.loadingItems") }}</div>
                <div v-else-if="!jobItems.length" class="batch-items-empty">{{ t("tasksSec.emptyItems") }}</div>
                <div v-else class="batch-items-rows">
                  <div v-for="item in jobItems" :key="item.id" class="batch-item-row lg-crystal-subrow lg-tabular">
                    <div class="batch-item-row__main">
                      <strong>#{{ item.seq }} {{ item.target_label || t("tasksSec.targetFallback", { id: item.target_id || item.account_id }) }}</strong>
                      <div class="batch-item-row__right">
                        <template v-if="resolveItemAccountId(job, item)">
                          <el-button
                            link
                            type="primary"
                            size="small"
                            @click="
                              navigateFromItem({
                                name: 'account-detail',
                                params: { id: resolveItemAccountId(job, item) },
                                query: item.error_message || item.status === 'dead_letter' ? { action: 'connect_all' } : undefined,
                              })
                            "
                          >
                            {{ item.error_message || item.status === "dead_letter" ? t("tasksSec.fixConnLink") : t("tasksSec.accountDetailLink") }}
                          </el-button>
                          <el-button
                            v-if="job.kind === 'account_doctor' || item.error_message"
                            link
                            type="warning"
                            size="small"
                            @click="navigateFromItem({ name: 'devices', query: { account: String(resolveItemAccountId(job, item)), action: 'open_doctor' } })"
                          >
                            {{ t("tasksSec.deviceDiagLink") }}
                          </el-button>
                        </template>
                        <span class="batch-item-status" :data-status="item.status">{{ itemStatusLabel(item.status) }}</span>
                      </div>
                    </div>
                    <div class="batch-item-row__meta">
                      <span>{{ t("tasksSec.attemptsSummary", { cur: item.attempts ?? 0, max: item.max_attempts ?? 3 }) }}</span>
                      <span v-if="item.result_summary">{{ localizeDrawerText(item.result_summary) }}</span>
                      <span v-if="item.error_message" class="is-err">{{ localizeDrawerText(item.error_message) }}</span>
                    </div>
                    <details v-if="item.error_code" class="batch-item-diag">
                      <summary>{{ t("tasksSec.advDiagSummary") }}</summary>
                      <code>{{ t("tasksSec.rawErrCodeLabel", { code: item.error_code }) }}</code>
                    </details>
                  </div>
                </div>
                <div v-if="itemsTotal > ITEMS_LIMIT" class="batch-pager lg-tabular">
                  <span>{{ formatNumber(itemsOffset + 1) }}–{{ formatNumber(Math.min(itemsTotal, itemsOffset + ITEMS_LIMIT)) }} / {{ formatNumber(itemsTotal) }}</span>
                  <div>
                    <el-button size="small" :disabled="itemsOffset <= 0 || itemsLoading" @click="stepItemsPage(job.id, -ITEMS_LIMIT)">{{ t("tasksSec.prevPageBtn") }}</el-button>
                    <el-button size="small" :disabled="itemsOffset + ITEMS_LIMIT >= itemsTotal || itemsLoading" @click="stepItemsPage(job.id, ITEMS_LIMIT)">{{ t("tasksSec.nextPageBtn") }}</el-button>
                  </div>
                </div>
              </div>
            </article>
            <div v-if="jobsTotal > JOBS_LIMIT" class="batch-pager lg-tabular">
              <span>{{ formatNumber(jobsOffset + 1) }}–{{ formatNumber(Math.min(jobsTotal, jobsOffset + JOBS_LIMIT)) }} / {{ formatNumber(jobsTotal) }}</span>
              <div>
                <el-button size="small" :disabled="jobsOffset <= 0 || loading" @click="stepJobsPage(-JOBS_LIMIT)">{{ t("tasksSec.prevPageBtn") }}</el-button>
                <el-button size="small" :disabled="jobsOffset + JOBS_LIMIT >= jobsTotal || loading" @click="stepJobsPage(JOBS_LIMIT)">{{ t("tasksSec.nextPageBtn") }}</el-button>
              </div>
            </div>
          </div>
        </div>
        </div>

        <form v-else key="create" class="lg-crystal-subrow batch-box batch-form" @submit.prevent="submitCreate">
        <label class="batch-field">
          <span>{{ t("tasksSec.formKindLabel") }}</span>
          <el-select v-model="form.kind" style="width: 100%">
            <el-option :label="t('tasksSec.kindDoctor')" value="account_doctor" :disabled="!auth.canAnyAccount('view')" />
            <el-option :label="t('tasksSec.kindSync')" value="account_sync" :disabled="!auth.canAnyAccount('manage_account')" />
            <el-option :label="t('tasksSec.kindAliasCreate')" value="alias_create" :disabled="!auth.canAnyAccount('write_hme_family')" />
            <el-option :label="t('tasksSec.kindAliasDelete')" value="alias_delete" :disabled="!auth.canAnyAccount('write_hme_family')" />
          </el-select>
        </label>

        <label v-if="form.kind !== 'alias_delete'" class="batch-field">
          <span>{{ t("tasksSec.formTargetsCountLabel", { n: formatNumber(permittedAccounts.length) }) }}</span>
          <el-select
            v-model="form.accountIds"
            multiple
            collapse-tags
            collapse-tags-tooltip
            filterable
            :placeholder="t('tasksSec.formTargetsPlaceholder')"
            style="width: 100%"
          >
            <el-option
              v-for="acct in permittedAccounts"
              :key="acct.id"
              :label="`${acct.email || acct.emailSuffix} (#${acct.id})`"
              :value="acct.id"
            />
          </el-select>
        </label>
        <label v-else class="batch-field">
          <span>{{ t("tasksSec.formAliasIdsLabel") }}</span>
          <el-input v-model="form.aliasIdsRaw" type="textarea" :rows="2" :placeholder="t('tasksSec.formAliasIdsPlaceholder')" />
        </label>

        <div v-if="form.kind === 'alias_create'" class="batch-grid-2">
          <div class="batch-field">
            <span>{{ t("tasksSec.formCountPerAccount") }}</span>
            <ElasticSlider
              v-model="form.countPerAccount"
              :min="1"
              :max="20"
              :step="1"
              :ticks="[1, 5, 10, 20]"
              :label="t('tasksSec.formCountPerAccount')"
            />
          </div>
          <label class="batch-field">
            <span>{{ t("tasksSec.formLabelPrefix") }}</span>
            <el-input v-model="form.labelPrefix" maxlength="48" :placeholder="t('tasksSec.formLabelPrefixPlaceholder')" />
          </label>
        </div>

        <el-checkbox v-if="form.kind === 'account_doctor'" v-model="form.autoHeal" :disabled="!canAutoHealSelection">
          {{ t("tasksSec.formAutoHealCheckbox") }}
        </el-checkbox>

        <div class="batch-grid-2">
          <div class="batch-field">
            <span>{{ t("tasksSec.formShardLabel") }}</span>
            <ElasticSlider
              v-model="form.shardSize"
              :min="1"
              :max="50"
              :step="1"
              :ticks="[1, 10, 25, 50]"
              :label="t('tasksSec.formShardLabel')"
            />
          </div>
          <div class="batch-field">
            <span>{{ t("tasksSec.formMaxAttemptsLabel") }}</span>
            <ElasticSlider
              v-model="form.maxAttempts"
              :min="1"
              :max="5"
              :step="1"
              :ticks="[1, 2, 3, 5]"
              :label="t('tasksSec.formMaxAttemptsLabel')"
            />
          </div>
        </div>

        <div class="batch-form__actions">
          <el-button @click="batch.state.activeTab = 'queue'">{{ t("tasksSec.formBackQueueBtn") }}</el-button>
          <MorphSubmitProgressButton
            ref="submitBtnRef"
            :state="submitMorphState"
            :progress-pct="submitProgressPct"
            :idle-label="t('tasksSec.formSubmitBtn')"
            :progress-label="tt('提交中…', 'Submitting…')"
            :done-label="tt('已入队', 'Queued')"
            :disabled="!canSubmitDraft"
            @click="submitCreate"
          />
        </div>
      </form>
      </Transition>
    </div>
  </el-drawer>
</template>

<script setup>
import { CopyDocument, Refresh } from "@element-plus/icons-vue";
import { ElMessage } from "element-plus";
import { computed, onBeforeUnmount, reactive, ref, shallowRef, watch } from "vue";
import { useRouter } from "vue-router";
import { controlBatchJob, createBatchJob, getAllAccounts, getBatchJob, listBatchJobs } from "../../api/admin.js";
import { createHealthInspectionBatches } from "../../api/admin/accountHealth.js";
import { useLiquidSegmented } from "../../composables/useLiquidMotion.js";
import { useI18n } from "../../i18n/index.js";
import { useAuth } from "../../stores/auth.js";
import { clearIslandActivity, reportIslandActivity } from "../../stores/activityIsland.js";
import { setBatchCenterCounts, triggerBatchFlight, useBatchCenter } from "../../stores/batchCenter.js";
import { BATCH_KIND_META, BATCH_STATUS_META } from "../../utils/accountRoi.js";
import { createActionLock, createLatestRequestGate } from "../../utils/asyncState.js";
import { copyText } from "../../utils/clipboard.js";
import { isCompletedStatus, useCompletionShimmer } from "../../utils/completionState.js";
import { formatNumber, formatTime } from "../../utils/format.js";
import { createLiveRefresh } from "../../utils/liveRefresh.js";
import CompletionBadge from "../common/CompletionBadge.vue";
import ElasticSlider from "../common/ElasticSlider.vue";
import GlassSkeleton from "../common/GlassSkeleton.vue";
import HoldConfirmButton from "../common/HoldConfirmButton.vue";
import MorphSubmitProgressButton from "../common/MorphSubmitProgressButton.vue";
import SegmentedBatchProgress from "../common/SegmentedBatchProgress.vue";
import RequestAlert from "../RequestAlert.vue";

const JOBS_LIMIT = 50;
const ITEMS_LIMIT = 100;
const { t, tt, isEnglish } = useI18n();
const submitBtnRef = ref(null);

function resolveElementCenter(el) {
  const dom = el?.$el || el;
  if (!dom || typeof dom.getBoundingClientRect !== "function") return null;
  const rect = dom.getBoundingClientRect();
  if (rect.width <= 0 && rect.height <= 0) return null;
  return { x: rect.left + rect.width / 2, y: rect.top + rect.height / 2 };
}

const auth = useAuth();
const batch = useBatchCenter();
const router = useRouter();
const modeTrackRef = ref(null);
const activeTabRef = computed(() => batch.state.activeTab);
const { thumbStyle } = useLiquidSegmented(modeTrackRef, activeTabRef);

const statusFilters = computed(() => [
  { label: t("tasksSec.filterAll"), value: "" },
  { label: t("tasksSec.filterRunning"), value: "running" },
  { label: t("tasksSec.filterQueued"), value: "queued" },
  { label: t("tasksSec.filterPaused"), value: "paused" },
  { label: t("tasksSec.filterDeadLetter"), value: "dead_letter" },
  { label: t("tasksSec.filterPartial"), value: "partial_failed" },
  { label: t("tasksSec.filterCompleted"), value: "completed" },
]);

const jobs = shallowRef([]);
const drawerCompletionShimmer = useCompletionShimmer();
watch(
  jobs,
  (list) => {
    drawerCompletionShimmer.observe(
      (list || []).map((job) => ({ key: `drawer-job:${job.id}`, completed: isCompletedStatus(job?.status) })),
    );
  },
  { immediate: true },
);
const jobsOffset = ref(0);
const jobsTotal = ref(0);
const checkedAt = ref("");
const lastTaskAt = ref("");
const statusFilter = ref("");
const loading = ref(false);
const submitting = ref(false);
const submitDoneFlash = ref(false);
let submitDoneTimer = null;
const submitMorphState = computed(() => {
  if (submitting.value) return "progress";
  if (submitDoneFlash.value) return "done";
  return "idle";
});
const submitProgressPct = computed(() => (submitting.value ? 62 : submitDoneFlash.value ? 100 : 0));
const actingId = ref(null);
const errorMsg = ref(null);
const expandedJobId = ref(null);
const deadLetterOnly = ref(false);
const jobItems = shallowRef([]);
const itemsOffset = ref(0);
const itemsTotal = ref(0);
const itemsLoading = ref(false);
const accountOptions = shallowRef([]);
let accountOptionsRequest = null;
const form = reactive({ kind: "account_doctor", accountIds: [], aliasIdsRaw: "", countPerAccount: 2, labelPrefix: "", autoHeal: false, shardSize: 10, maxAttempts: 3 });
const draftIdempotency = reactive({ signature: "", key: "" });

const loadGate = createLatestRequestGate();
const itemsGate = createLatestRequestGate();
const actionLock = createActionLock();
let disposed = false;
const canReadJobs = computed(() => auth.isAuthenticated.value && auth.can("view"));

function pickJobTs(job, ...keys) {
  for (const k of keys) {
    const v = job?.[k];
    if (v !== undefined && v !== null && String(v).trim() !== "") return v;
  }
  return "";
}

function isQueuedJob(status) {
  const s = String(status || "").toLowerCase();
  return s === "queued" || s === "pending";
}

function isTerminalJob(status) {
  const s = String(status || "").toLowerCase();
  return ["completed", "succeeded", "failed", "cancelled", "canceled", "partial_failed", "dead_letter"].includes(s);
}

function pickDirectStartedAt(job) {
  return pickJobTs(job, "started_at", "startedAt");
}

function resolveJobCreatedAt(job) {
  return pickJobTs(job, "created_at", "createdAt", "updated_at", "updatedAt", "finished_at", "finishedAt", "completed_at", "completedAt");
}

function resolveJobStartedAt(job) {
  return pickDirectStartedAt(job);
}

function formatJobStartedLabel(job) {
  const started = resolveJobStartedAt(job);
  if (started) return formatTime(started, { seconds: true });
  return isTerminalJob(job?.status) ? tt("未启动", "Not started") : tt("待启动", "Pending");
}

function resolveJobFinishedAt(job) {
  const direct = pickJobTs(job, "finished_at", "finishedAt", "completed_at", "completedAt");
  if (direct) return direct;
  return isTerminalJob(job?.status) ? (pickJobTs(job, "updated_at", "updatedAt") || resolveJobStartedAt(job) || resolveJobCreatedAt(job)) : "";
}

function resolveJobUpdatedAt(job) {
  return pickJobTs(job, "updated_at", "updatedAt") || resolveJobFinishedAt(job) || resolveJobStartedAt(job) || resolveJobCreatedAt(job);
}

function formatJobTs(tsValue) {
  const candidate = tsValue || lastTaskAt.value || checkedAt.value;
  return candidate ? formatTime(candidate, { seconds: true }) : "-";
}

function extractClockHm(tsValue) {
  if (!tsValue) return "";
  const formatted = formatTime(tsValue, { seconds: false });
  const m = String(formatted || "").match(/\b(\d{2}:\d{2})\b/);
  return m ? m[1] : "";
}

function formatFriendlyJobHeading(job, idx = 0) {
  const label = kindMeta(job?.kind).label || tt("批量任务", "Batch Task");
  const cleanId = String(job?.id ?? "").trim().replace(/^#/, "");
  if (/^\d{1,5}$/.test(cleanId)) return `${label} · #${cleanId}`;
  const hm = extractClockHm(resolveJobCreatedAt(job) || resolveJobUpdatedAt(job));
  return hm ? `${label} · ${hm}` : `${label} · #${idx + 1}`;
}

async function handleCopyJobId(rawId) {
  const full = String(rawId ?? "").trim().replace(/^#/, "");
  if (!full) return;
  try {
    await copyText(full);
    ElMessage.success(t("tasksSec.copiedJobId"));
  } catch {
    // ignore
  }
}

function localizeDrawerText(text) {
  const raw = String(text ?? "").trim();
  if (!raw || !isEnglish.value || !/[\u4e00-\u9fff]/.test(raw)) return raw;
  return raw.replace(/已完成/g, "Completed").replace(/成功/g, "Succeeded").replace(/失败/g, "Failed").replace(/超时/g, "Timed out").replace(/主号/g, "Account");
}

const ITEM_STATUS_LABELS = Object.freeze(
  Object.defineProperties({}, {
    completed: { enumerable: true, get: () => tt("已完成", "Completed") },
    succeeded: { enumerable: true, get: () => tt("已完成", "Completed") },
    running: { enumerable: true, get: () => tt("运行中", "Running") },
    queued: { enumerable: true, get: () => tt("排队中", "Queued") },
    pending: { enumerable: true, get: () => tt("待运行", "Pending") },
    retry_wait: { enumerable: true, get: () => tt("等待重试", "Waiting to retry") },
    retrying: { enumerable: true, get: () => tt("重试中", "Retrying") },
    paused: { enumerable: true, get: () => tt("已暂停", "Paused") },
    dead_letter: { enumerable: true, get: () => tt("待重试", "Retry needed") },
    partial_failed: { enumerable: true, get: () => tt("部分失败", "Partial fail") },
    failed: { enumerable: true, get: () => tt("失败", "Failed") },
    cancelled: { enumerable: true, get: () => tt("已取消", "Cancelled") },
    skipped: { enumerable: true, get: () => tt("已跳过", "Skipped") },
    timeout: { enumerable: true, get: () => tt("已超时", "Timed out") },
  }),
);

const STATUS_I18N_KEYS = {
  completed: "tasksSec.statusCompleted",
  succeeded: "tasksSec.statusCompleted",
  running: "tasksSec.statusRunning",
  queued: "tasksSec.statusQueued",
  pending: "tasksSec.statusPending",
  retry_wait: "tasksSec.statusRetryWait",
  retrying: "tasksSec.statusRetrying",
  paused: "tasksSec.statusPaused",
  dead_letter: "tasksSec.statusDeadLetter",
  partial_failed: "tasksSec.statusPartial",
  failed: "tasksSec.statusFailed",
  cancelled: "tasksSec.statusCancelled",
  skipped: "tasksSec.statusSkipped",
  timeout: "tasksSec.statusTimeout",
};

const KIND_I18N_KEYS = {
  account_doctor: "tasksSec.kindDoctor",
  account_sync: "tasksSec.kindSync",
  mail_sync: "tasksSec.kindSync",
  alias_create: "tasksSec.kindAliasCreate",
  alias_delete: "tasksSec.kindAliasDelete",
  pool_enroll: "tasksSec.kindPoolEnroll",
  key_reencrypt: "tasksSec.kindKeyReencrypt",
};

function kindMeta(kind) {
  const base = BATCH_KIND_META[kind] || { badgeTone: "lg-badge--info" };
  const i18nKey = KIND_I18N_KEYS[kind];
  const label = i18nKey ? t(i18nKey) : (isEnglish.value ? String(kind || "").replaceAll("_", " ") || t("tasksSec.kindGeneric") : base.label || kind || t("tasksSec.kindGeneric"));
  return { ...base, label };
}

function statusMeta(status) {
  const key = String(status || "").toLowerCase();
  const base = BATCH_STATUS_META[status] || { badgeTone: "lg-badge--info" };
  const label = key === "waiting"
    ? tt("等待恢复（冷却中）", "Waiting (cooling down)")
    : STATUS_I18N_KEYS[key] ? t(STATUS_I18N_KEYS[key]) : t("tasksSec.statusUnknown");
  return { ...base, label };
}

const itemStatusLabel = (status) => {
  const key = String(status || "").toLowerCase();
  if (STATUS_I18N_KEYS[key]) return t(STATUS_I18N_KEYS[key]);
  return isEnglish.value ? statusMeta(status).label : ITEM_STATUS_LABELS[key] || statusMeta(status).label;
};

const permForKind = (kind, autoHeal = false) =>
  kind === "alias_create" || kind === "alias_delete" ? "write_hme_family" : kind === "account_sync" || (kind === "account_doctor" && autoHeal) ? "manage_account" : "view";

const requiredCreatePerm = computed(() => permForKind(form.kind, form.autoHeal));
const permittedAccounts = computed(() => accountOptions.value.filter((a) => auth.canAccount(a.id, requiredCreatePerm.value)));
const canAutoHealSelection = computed(() =>
  form.accountIds.length > 0 ? form.accountIds.every((id) => auth.canAccount(id, "manage_account")) : auth.canAnyAccount("manage_account"),
);
const canSubmitDraft = computed(() =>
  form.kind === "alias_delete"
    ? auth.canAnyAccount("write_hme_family") && Boolean(form.aliasIdsRaw.trim())
    : form.accountIds.length > 0 && form.accountIds.every((id) => auth.canAccount(id, requiredCreatePerm.value)),
);

function canControlJob(job) {
  if (typeof job?.can_control === "boolean") return job.can_control;
  return auth.canAnyAccount(permForKind(job?.kind, false));
}

function resolveItemAccountId(job, item) {
  const explicit = Number(item?.account_id);
  if (Number.isInteger(explicit) && explicit > 0 && auth.canAccount(explicit, "view")) return explicit;
  if (job?.kind !== "alias_delete") {
    const fallback = Number(item?.target_id);
    if (Number.isInteger(fallback) && fallback > 0 && auth.canAccount(fallback, "view")) return fallback;
  }
  return 0;
}

function navigateFromItem(to) {
  batch.state.drawerOpen = false;
  void router.push(to);
}

async function ensureAccountOptions() {
  if (disposed || !canReadJobs.value || accountOptions.value.length || accountOptionsRequest) return;
  const request = getAllAccounts();
  accountOptionsRequest = request;
  try {
    const accounts = await request;
    if (!disposed && request === accountOptionsRequest) accountOptions.value = accounts;
  } catch {
    if (!disposed && request === accountOptionsRequest) accountOptions.value = [];
  } finally {
    if (request === accountOptionsRequest) accountOptionsRequest = null;
  }
}
function switchToCreate() { batch.state.activeTab = "create"; void ensureAccountOptions(); }
function applyStatusFilter(val) { statusFilter.value = val; jobsOffset.value = 0; void loadJobs(); }
function stepJobsPage(delta) { jobsOffset.value = Math.max(0, jobsOffset.value + delta); void loadJobs(); }
function changeItemsFilter(jobId) { itemsOffset.value = 0; void loadJobItems(jobId); }
function stepItemsPage(jobId, delta) { itemsOffset.value = Math.max(0, itemsOffset.value + delta); void loadJobItems(jobId); }

const queueTimestampLabel = computed(() => {
  if (lastTaskAt.value) {
    return `${tt("最近任务：", "Last task: ")}${formatTime(lastTaskAt.value, { seconds: true })}`;
  }
  if (checkedAt.value) {
    return `${tt("状态刷新于 ", "Updated ")}${formatTime(checkedAt.value, { seconds: true })}`;
  }
  return "";
});

async function loadJobs() {
  if (disposed || !canReadJobs.value) return true;
  const reqKey = `jobs:${statusFilter.value}:${jobsOffset.value}`;
  const ticket = loadGate.begin(reqKey);
  loading.value = true;
  try {
    const res = await listBatchJobs({ status: statusFilter.value, limit: JOBS_LIMIT, offset: jobsOffset.value });
    if (!loadGate.isCurrent(ticket, reqKey)) return true;
    jobs.value = Array.isArray(res?.items) ? res.items : [];
    jobsTotal.value = Number(res?.pagination?.total ?? jobs.value.length) || 0;
    checkedAt.value = res?.checked_at || new Date().toISOString();
    const firstJobTs = jobs.value[0] ? (jobs.value[0]?.updated_at || jobs.value[0]?.finished_at || jobs.value[0]?.created_at || "") : "";
    lastTaskAt.value = res?.last_task_at || firstJobTs || "";
    const runningJob = jobs.value.find((j) => j?.status === "running" || j?.status === "queued");
    setBatchCenterCounts({ activeCount: res?.active_count ?? Number(Boolean(runningJob)), deadLetterCount: res?.dead_letter_count ?? 0 });
    if (runningJob) {
      reportIslandActivity({
        id: "batch-queue",
        kind: "batch",
        status: "running",
        label: tt(
          `批量任务 ${runningJob.completed_items ?? 0}/${runningJob.total_items ?? 0}`,
          `Batch ${runningJob.completed_items ?? 0}/${runningJob.total_items ?? 0}`,
        ),
        progressPct: Number(runningJob.progress_pct) || 0,
      });
    } else {
      clearIslandActivity("batch-queue");
    }
    if (!batch.state.drawerOpen) return true;
    if (batch.state.focusJobId) {
      const targetFocusId = Number(batch.state.focusJobId);
      batch.state.focusJobId = null;
      if (jobs.value.some((j) => Number(j?.id) === targetFocusId)) {
        expandedJobId.value = targetFocusId;
        itemsOffset.value = 0;
        void loadJobItems(expandedJobId.value);
      }
    } else if (expandedJobId.value && jobs.value.some((j) => Number(j?.id) === Number(expandedJobId.value))) {
      void loadJobItems(expandedJobId.value);
    }
    return true;
  } catch (err) {
    if (loadGate.isCurrent(ticket, reqKey) && err?.status !== 403) errorMsg.value = err;
    return err?.status === 403 || err?.name === "AbortError";
  } finally {
    if (loadGate.isCurrent(ticket, reqKey)) loading.value = false;
  }
}

async function loadJobItems(jobId) {
  if (!jobId) return;
  const reqKey = `${jobId}:${deadLetterOnly.value ? "dead" : "all"}:${itemsOffset.value}`;
  const ticket = itemsGate.begin(reqKey);
  itemsLoading.value = true;
  try {
    const res = await getBatchJob(jobId, { itemStatus: deadLetterOnly.value ? "dead_letter" : "", limit: ITEMS_LIMIT, offset: itemsOffset.value });
    if (!itemsGate.isCurrent(ticket, reqKey) || expandedJobId.value !== jobId) return;
    jobItems.value = Array.isArray(res?.items) ? res.items : [];
    itemsTotal.value = Number(res?.item_pagination?.total ?? jobItems.value.length) || 0;
  } catch (err) {
    if (itemsGate.isCurrent(ticket, reqKey)) errorMsg.value = err;
  } finally {
    if (itemsGate.isCurrent(ticket, reqKey)) itemsLoading.value = false;
  }
}

function toggleInspect(jobId) {
  if (expandedJobId.value === jobId) {
    itemsGate.invalidate();
    expandedJobId.value = null;
    jobItems.value = [];
    itemsTotal.value = 0;
    itemsOffset.value = 0;
    return;
  }
  expandedJobId.value = jobId;
  itemsOffset.value = 0;
  void loadJobItems(jobId);
}

async function runAction(jobId, action) {
  if (!actionLock.acquire()) return;
  actingId.value = jobId;
  errorMsg.value = null;
  try {
    await controlBatchJob(jobId, action, auth.state.csrfToken);
    ElMessage.success(t("tasksSec.toastActionApplied"));
    await loadJobs();
  } catch (err) {
    errorMsg.value = err;
  } finally {
    actingId.value = null;
    actionLock.release();
  }
}

async function submitCreate() {
  if (!canSubmitDraft.value || !actionLock.acquire()) return;
  submitting.value = true;
  errorMsg.value = null;
  try {
    const aliasIds = String(form.aliasIdsRaw || "").split(/[\s,;]+/).map(Number).filter((n) => Number.isInteger(n) && n > 0);
    const bodyCore = {
      kind: form.kind,
      shard_size: Number(form.shardSize) || 10,
      max_attempts: Number(form.maxAttempts) || 3,
      ...(form.kind === "alias_delete" ? { alias_ids: aliasIds } : { account_ids: form.accountIds.map(Number) }),
      ...(form.kind === "alias_create" ? { count_per_account: Number(form.countPerAccount) || 1, label_prefix: form.labelPrefix.trim() } : {}),
      ...(form.kind === "account_doctor" ? { auto_heal: Boolean(form.autoHeal && canAutoHealSelection.value) } : {}),
    };
    const sig = JSON.stringify(bodyCore);
    if (draftIdempotency.signature !== sig || !draftIdempotency.key) {
      draftIdempotency.signature = sig;
      draftIdempotency.key = `ui-${form.kind}-${Date.now()}-${Math.random().toString(36).slice(2, 8)}`;
    }
    const create = form.kind === "account_doctor" ? createHealthInspectionBatches : createBatchJob;
    const res = await create({ ...bodyCore, idempotency_key: draftIdempotency.key }, auth.state.csrfToken);
    draftIdempotency.signature = "";
    draftIdempotency.key = "";
    ElMessage.success(res?.reused ? t("tasksSec.toastReusedJob") : t("tasksSec.toastSubmittedJob"));
    const origin = resolveElementCenter(submitBtnRef.value);
    submitDoneFlash.value = true;
    if (submitDoneTimer) clearTimeout(submitDoneTimer);
    submitDoneTimer = setTimeout(() => {
      submitDoneFlash.value = false;
      submitDoneTimer = null;
    }, 900);
    triggerBatchFlight({
      x: origin?.x,
      y: origin?.y,
      kind: form.kind,
      count: form.kind === "alias_delete" ? Math.max(1, aliasIds.length) : Math.max(1, form.accountIds.length),
    });
    batch.state.activeTab = "queue";
    jobsOffset.value = 0;
    expandedJobId.value = res?.job?.id || null;
    await loadJobs();
  } catch (err) {
    errorMsg.value = err;
  } finally {
    submitting.value = false;
    actionLock.release();
  }
}

watch(canAutoHealSelection, (allowed) => { if (!allowed && form.autoHeal) form.autoHeal = false; });
watch(requiredCreatePerm, (perm) => {
  if (accountOptions.value.length > 0 && form.accountIds.length > 0) {
    form.accountIds = form.accountIds.filter((id) => auth.canAccount(id, perm));
  }
});

watch(() => batch.state.presetCounter, () => {
  const preset = batch.state.draftPreset;
  if (!preset) return;
  draftIdempotency.signature = "";
  draftIdempotency.key = "";
  form.kind = preset.kind || "account_doctor";
  form.accountIds = [...preset.accountIds];
  form.aliasIdsRaw = preset.aliasIds.join(", ");
  form.countPerAccount = preset.countPerAccount || 2;
  form.autoHeal = Boolean(preset.autoHeal);
  form.labelPrefix = preset.labelPrefix || "";
  void ensureAccountOptions();
});

watch([canReadJobs, () => batch.state.drawerOpen], ([allowed, open]) => {
  if (!allowed) {
    loadGate.invalidate();
    itemsGate.invalidate();
    loading.value = itemsLoading.value = false;
    jobs.value = [];
    jobItems.value = [];
    accountOptionsRequest = null;
    accountOptions.value = [];
    expandedJobId.value = null;
    setBatchCenterCounts();
    clearIslandActivity("batch-queue");
  } else if (open) {
    if (batch.state.activeTab === "create") void ensureAccountOptions();
    void loadJobs();
  }
}, { immediate: true });

// 轮询策略：使用 createLiveRefresh 统一管理退避与页面可见性；抽屉打开时 4s，后台有活跃任务时 15s。
const batchLiveRefresh = createLiveRefresh(
  () => {
    if (disposed || !canReadJobs.value) return true;
    if (loading.value || submitting.value || actingId.value) return true;
    return loadJobs();
  },
  {
    intervalMs: 4000,
    getIntervalMs: () => (batch.state.drawerOpen ? 4000 : 15000),
  },
);
watch(() => [
  canReadJobs.value && (batch.state.activeCount > 0 ||
    (batch.state.drawerOpen && batch.state.activeTab === "queue")),
  Boolean(batch.state.drawerOpen),
], ([poll], prev) => {
  if (!poll) {
    batchLiveRefresh.stop();
    return;
  }
  const wasPolling = Boolean(prev?.[0]);
  if (wasPolling) {
    batchLiveRefresh.stop();
  }
  void batchLiveRefresh.start({ immediate: false });
}, { immediate: true });
onBeforeUnmount(() => { disposed = true; batchLiveRefresh.stop(); if (submitDoneTimer) clearTimeout(submitDoneTimer); loadGate.deactivate(); itemsGate.deactivate(); });
</script>

<style scoped>
:global(.el-drawer.batch-center-drawer .el-drawer__body) { display: flex; flex-direction: column; }
:global(html .el-drawer.batch-center-drawer) {
  height: auto !important;
  min-height: 0 !important;
  max-height: calc(100dvh - 24px) !important;
  top: 12px !important;
  bottom: auto !important;
  overflow: hidden !important;
}
:global(html .el-drawer.batch-center-drawer .el-drawer__body) {
  flex: 0 1 auto;
  height: auto !important;
  min-height: 0 !important;
  max-height: calc(100dvh - 78px);
  overflow-y: auto;
  overflow-x: hidden;
  padding-bottom: 16px;
}
.batch-center { --batch-subrow-ref: var(--lg-page-card-bg); display: flex; flex-direction: column; gap: 12px; height: auto; min-height: 0; flex: 0 0 auto; }
.batch-center__bar { display: flex; align-items: center; justify-content: space-between; gap: 10px; flex-wrap: wrap; }
.batch-filter-pills { display: flex; flex-wrap: wrap; gap: 6px; }
.batch-queue-ts { font-size: 11.5px; color: var(--el-text-color-secondary); }
.batch-empty__ts { font-size: 11.5px; color: var(--el-text-color-secondary); }
.batch-pill { border: 1px solid var(--lg-chip-glass-rim, var(--lg-control-rim)); background: transparent; color: var(--lg-text-body, var(--el-text-color-regular)); border-radius: 999px; padding: 4px 11px; font-size: 12px; cursor: pointer; white-space: nowrap; }
.batch-pill.is-active { background: var(--primary-soft, var(--el-color-primary-light-9)); border-color: var(--primary, var(--el-color-primary)); color: var(--primary, var(--el-color-primary)); font-weight: 600; }
.batch-box { padding: 14px; border-radius: 16px; }
.batch-stage-fill { flex: 1 1 auto; display: flex; flex-direction: column; min-height: 0; }
.batch-center .batch-stage-fill { flex: 0 1 auto; height: auto; min-height: 0; }
.batch-empty { text-align: center; align-items: center; justify-content: center; padding: 14px 12px; height: auto; min-height: 0; }
.batch-empty__inner { max-width: 340px; padding: 14px 16px; border-radius: 14px; display: grid; gap: 6px; justify-items: center; margin: 0 auto; }
.batch-empty__inner strong { font-size: 13.5px; color: var(--lg-text-strong, var(--text)); }
.batch-empty__inner p { margin: 0; font-size: 12px; line-height: 1.5; color: var(--lg-text-muted, var(--text-secondary)); }
.batch-job-stage { justify-content: flex-start; padding: 0; }
.batch-job-list { display: grid; gap: 10px; align-content: start; max-height: min(58dvh, 480px); overflow-y: auto; }
.batch-job-card { border-radius: 14px; padding: 12px 14px; display: grid; gap: 8px; }
.batch-job-id-group { display: inline-flex; align-items: center; gap: 5px; }
.batch-id-copy { display: inline-flex; align-items: center; justify-content: center; padding: 2px 4px; border: 1px solid var(--lg-row-border); border-radius: 6px; background: transparent; color: var(--el-text-color-secondary); font-size: 11px; cursor: pointer; }
.batch-id-copy:hover { color: var(--el-color-primary); border-color: var(--el-color-primary); }
.batch-job-timestamps { display: inline-flex; flex-wrap: wrap; gap: 5px; font-size: 11.5px; color: var(--el-text-color-secondary); }
.batch-item-diag { margin-top: 2px; font-size: 11.5px; color: var(--text-muted); }
.batch-item-diag summary { cursor: pointer; user-select: none; color: var(--text-secondary); }
.batch-item-diag code { display: inline-block; margin-top: 3px; padding: 2px 6px; border-radius: 6px; background: var(--lg-chip-glass-bg); border: 1px solid var(--lg-chip-glass-rim); }
.batch-job-card__head { display: flex; justify-content: space-between; align-items: center; gap: 8px; flex-wrap: wrap; }
.batch-job-card__titles { display: flex; align-items: center; gap: 8px; flex-wrap: wrap; }
.batch-job-card__titles .lg-badge { white-space: nowrap; }
.batch-progress { display: grid; gap: 4px; font-size: 12px; color: var(--el-text-color-secondary); }
.batch-progress__bar { height: 6px; border-radius: 999px; background: var(--el-fill-color-light); overflow: hidden; }
.batch-progress__fill { height: 100%; background: var(--el-color-primary); transition: width 0.25s ease; }
.batch-job-card__err { margin: 0; font-size: 12px; color: var(--el-color-danger); }
.batch-job-card__actions { display: flex; flex-wrap: wrap; gap: 8px; align-items: center; }
.batch-items-pane { border-top: 1px dashed var(--el-border-color-lighter); padding-top: 8px; display: grid; gap: 6px; }
.batch-items-pane__head { display: flex; justify-content: space-between; align-items: center; font-size: 12px; }
.batch-items-rows { max-height: 210px; overflow-y: auto; display: grid; gap: 4px; }
.batch-item-row { padding: 6px 8px; border-radius: 8px; font-size: 12px; display: grid; gap: 2px; }
.batch-item-row__main { display: flex; justify-content: space-between; align-items: center; gap: 8px; flex-wrap: wrap; }
.batch-item-row__right { display: inline-flex; align-items: center; gap: 6px; flex-wrap: wrap; }
.batch-item-row__meta { display: flex; flex-wrap: wrap; gap: 8px; color: var(--el-text-color-secondary); }
.batch-item-row__meta .is-err { color: var(--el-color-danger); }
.batch-pager { display: flex; justify-content: space-between; align-items: center; font-size: 12px; color: var(--el-text-color-secondary); padding-top: 4px; }
.batch-form { display: grid; gap: 11px; flex: 0 0 auto; min-width: 0; max-width: 100%; }
.batch-field { display: grid; gap: 4px; font-size: 13px; font-weight: 500; min-width: 0; max-width: 100%; }
.batch-grid-2 { display: grid; grid-template-columns: repeat(auto-fit, minmax(min(170px, 100%), 1fr)); gap: 10px; min-width: 0; }
.batch-form__actions { display: flex; flex-wrap: wrap; justify-content: flex-end; align-items: center; gap: 8px; margin-top: 2px; min-width: 0; }
.batch-form__actions :deep(.el-button + .el-button) { margin-left: 0; }
@media (max-width: 640px) {
  .batch-center { gap: 10px; }
  .batch-box { padding: 11px 12px; border-radius: 14px; }
  .batch-form { gap: 9px; }
  .batch-form__actions { justify-content: flex-start; }
  .batch-empty { padding: 12px 10px; }
  .batch-empty__inner { padding: 12px; }
}
</style>
