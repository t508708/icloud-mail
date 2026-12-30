<template>
  <div class="creation-job-panel lg-crystal-panel lg-conic-rim">
    <h2 id="batch-creation-title" class="creation-job-panel__title">{{ tt("批量创建隐私邮箱", "Batch Create Hide My Email") }}</h2>
    <span class="creation-job-panel__budget-short">{{ tt("手动创建：不使用本地额度 · 成功后立即继续", "Manual batch: bypasses local quota · proceeds immediately") }}</span>
    <div class="creation-job-panel__controls">
      <el-input-number v-model="count" :min="1" :max="100" :controls="false" :aria-label="tt('创建数量', 'Count to create')" :disabled="active || starting" />
      <el-select v-model="channel" class="creation-job-panel__channel" :aria-label="tt('创建通道', 'Creation channel')" :disabled="active || starting || probing">
        <el-option :label="tt('原生设备优先（自动）', 'Native Device First (Auto)')" value="auto" />
        <el-option :label="tt('Apple 原生设备通道（推荐）', 'Apple Native Device (Recommended)')" value="apple_native" />
        <el-option :label="tt('Apple Account 网页回退', 'Apple Account Web (Fallback)')" value="apple_account" />
        <el-option :label="tt('iCloud 网页旧回退', 'iCloud Web (Legacy Fallback)')" value="icloud_web" />
      </el-select>
      <el-button :loading="probing" :disabled="probing || starting || job?.status === 'running' || !ready || !accountEnabled || !webAuthenticated || connectionBusy" @click="probe">{{ tt("手动探测 1 个", "Probe 1 Now") }}</el-button>
      <el-button v-if="active" :loading="stopping" @click="stop">{{ tt("停止后续创建", "Stop Remaining") }}</el-button>
      <MorphSubmitProgressButton
        v-else
        :state="createMorphState"
        :progress-pct="createProgressPct"
        :idle-label="tt('开始批量创建', 'Start Batch')"
        :progress-label="tt('提交批量任务…', 'Starting batch…')"
        :done-label="tt('批量创建完成', 'Batch Done')"
        :disabled="probing || !ready || !accountEnabled || !webAuthenticated || connectionBusy"
        @click="start"
      />
      <el-button v-if="!ready" :loading="loading" @click="load">{{ tt("重新读取状态", "Reload Status") }}</el-button>
    </div>
    <div class="creation-job-panel__slider">
      <ElasticSlider
        v-model="count"
        :min="1"
        :max="100"
        :step="1"
        :ticks="[1, 5, 10, 20, 50, 100]"
        :unit="tt(' 个', '')"
        :label="tt('批量创建数量', 'Batch create count')"
        :disabled="active || starting"
      />
    </div>
    <span v-if="!webAuthenticated" class="creation-job-panel__connection-help">{{ tt("请先在上方点击“本机设备一键连接”或打开“管理 Apple 连接”建立会话。", "Click \"Connect via Local Device\" or \"Manage Apple Connection\" above first.") }}</span>
    <RequestAlert v-if="probeError" :error="probeError" :message="probeErrorMessage(probeError)" :type="probeErrorType(probeError)" closable @close="probeError = null" />
    <span v-if="job?.status === 'waiting'" class="creation-job-panel__cooldown-hint">{{ tt("冷却期间仍可点“手动探测 1 个”，不受本地额度限制。", "While cooling down you can still use “Probe 1 Now”; it bypasses local quota.") }}</span>
    <details class="creation-job-panel__budget-details">
      <summary>{{ tt("创建节奏与配额说明", "Rate & Quota Rules") }}</summary>
      <p>{{ tt("默认优先使用 Apple 原生设备通道，网页通道作为自动回退。手动批量创建和单次探测均不使用本地创建额度，成功后立即继续；自动计划默认稳态每主号每小时最多 30 次（26+4），新接入前 72 小时或近 24 小时触发限流/风控时自动回落至保守 23 次/小时（19+4），任务生命周期为 7 天。", "Prefers the Apple native device channel with web channels as fallback. Manual batch creation and single probes bypass local quota limits; scheduled auto-fill defaults to 30 attempts/hour (26+4) for mature healthy accounts and automatically falls back to 23/hour (19+4) during the first 72h or within 24h of throttling/risk signals, with a 7-day job lifecycle.") }}</p>
    </details>
    <RequestAlert v-if="error" :error="error" closable @close="error = null" />
    <div v-if="job && active" class="creation-job-panel__status" aria-live="polite">
      <SegmentedBatchProgress
        class="creation-job-panel__seg-progress"
        :completed="Number(job.completed) || 0"
        :total="Math.max(1, Number(job.target) || 1)"
        :shard-size="Math.max(1, Math.ceil((Number(job.target) || 1) / Math.min(10, Math.max(1, Number(job.target) || 1))))"
        :status="job.status"
        :batch-label-formatter="(cur, total) => tt(`第 ${cur}/${total} 批`, `Batch ${cur}/${total}`)"
      />
      <span>
        {{ statusLabel }}{{ tt("：", ": ") }}{{ job.completed }}/{{ job.target }}<template v-if="job.status === 'waiting' && job.next_run_at">{{ tt("，预计 ", " · Next ") }}{{ formatTime(job.next_run_at, { seconds: true }) }}<template v-if="waitCountdownText"> ({{ waitCountdownText }})</template></template><template v-if="jobTimeText"> · {{ t("accountsSec.detail.batchUpdatedAt", { time: jobTimeText }, `更新于 ${jobTimeText}`) }}</template>
      </span>
      <span v-if="job.last_error">{{ jobErrorMessage(job.last_error) }}</span>
    </div>
    <div v-if="job && !active && job.status !== 'completed'" class="creation-job-panel__status" aria-live="polite">
      <span>{{ statusLabel }}<template v-if="dedupedInactiveError">{{ dedupedInactiveError }}</template><template v-if="jobTimeText"> · {{ t("accountsSec.detail.batchStoppedAt", { time: jobTimeText }, `停止于 ${jobTimeText}`) }}</template></span>
    </div>
  </div>
</template>

<script setup>
import { computed, onBeforeUnmount, ref, watch } from "vue";
import { createAliasCreationJob, createAliasNow, getAliasCreationJob, stopAliasCreationJob } from "../api/admin.js";
import { ElMessage } from "element-plus";
import * as i18nMod from "../i18n/index.js";
import ElasticSlider from "./common/ElasticSlider.vue";
import MorphSubmitProgressButton from "./common/MorphSubmitProgressButton.vue";
import SegmentedBatchProgress from "./common/SegmentedBatchProgress.vue";
import RequestAlert from "./RequestAlert.vue";
import { clearIslandActivity, reportIslandActivity } from "../stores/activityIsland.js";
import { formatTime } from "../utils/format.js";
import { createLiveRefresh } from "../utils/liveRefresh.js";

const _i18n = typeof i18nMod !== "undefined" && typeof i18nMod.useI18n === "function" ? i18nMod.useI18n() : null;
const t = (key, params = {}, fallback = "") => (_i18n ? _i18n.t(key, params, fallback) : String(fallback || key).replace(/\{(\w+)\}/g, (_, k) => params[k] ?? ""));
const tt = (zh, en, params = {}) => (_i18n ? _i18n.tt(zh, en, params) : String(zh || "").replace(/\{(\w+)\}/g, (_, k) => params[k] ?? ""));

const props = defineProps({ accountId: { type: [Number, String], required: true }, accountEnabled: Boolean, webAuthenticated: Boolean, connectionBusy: Boolean, csrfToken: { type: String, default: "" } });
const emit = defineEmits(["busy", "operation-busy", "change"]);
const count = ref(5), job = ref(null);
const CHANNELS = ["auto", "apple_native", "apple_account", "icloud_web"];
const channel = ref("auto");
function selectedChannel() { return CHANNELS.includes(channel.value) ? channel.value : "auto"; }
// 等待态倒计时：仅在 waiting 且有 next_run_at 时每秒更新
const nowTick = ref(Date.now());
let countdownTimer = null;
const waitCountdownText = computed(() => {
  if (job.value?.status !== "waiting" || !job.value?.next_run_at) return "";
  const at = Date.parse(job.value.next_run_at);
  if (!Number.isFinite(at)) return "";
  const sec = Math.max(0, Math.ceil((at - nowTick.value) / 1000));
  if (sec <= 0) return tt("即将继续", "resuming soon");
  const h = Math.floor(sec / 3600), m = Math.floor((sec % 3600) / 60), s = sec % 60;
  const text = h > 0 ? `${h}h ${m}m` : m > 0 ? `${m}m ${s}s` : `${s}s`;
  return tt(`剩余 ${text}`, `${text} left`);
});
watch(() => job.value?.status === "waiting" && Boolean(job.value?.next_run_at), (waiting) => {
  if (countdownTimer) { clearInterval(countdownTimer); countdownTimer = null; }
  if (!waiting) return;
  nowTick.value = Date.now();
  countdownTimer = setInterval(() => { if (!document.hidden) nowTick.value = Date.now(); }, 1000);
}, { immediate: true });
const starting = ref(false), stopping = ref(false), loading = ref(false), ready = ref(false), error = ref(null);
const probing = ref(false), probeError = ref(null);
let alive = true, generation = 0, jobRequest = 0;
const jobStatusPollIntervalMs = 10_000;
const active = computed(() => ["running", "waiting"].includes(job.value?.status));
const createProgressPct = computed(() => {
  if (starting.value) return 28;
  const target = Number(job.value?.target) || 0;
  const completed = Number(job.value?.completed) || 0;
  if (target > 0) return Math.max(6, Math.min(100, Math.round((completed / target) * 100)));
  return 0;
});
const createMorphState = computed(() => {
  if (starting.value) return "progress";
  if (job.value?.status === "completed") return "done";
  return "idle";
});
const islandActivityId = computed(() => `alias-create:${props.accountId}`);

const statusLabel = computed(() => {
  if (job.value?.status === "waiting") {
    if (isLocalBudgetWait(job.value?.last_error)) return tt("等待本地主号共享预算恢复", "Waiting for local creation budget");
    if (isAppleRateLimited(job.value?.last_error)) return tt("Apple 限流暂停中（默认 1 小时；更长 Retry-After 以 Apple 为准）", "Paused for Apple rate limit (1h default or Apple Retry-After)");
    return tt("等待任务继续", "Waiting to resume");
  }
  const map = {
    running: tt("创建中", "Creating"),
    completed: tt("已完成", "Completed"),
    stopped: tt("本轮已停止", "Stopped for this round"),
    failed: tt("本轮已停止", "Stopped for this round"),
    interrupted: tt("已中断", "Interrupted"),
  };
  return map[job.value?.status] || tt("任务", "Job");
});

const jobTimeText = computed(() => {
  const raw =
    job.value?.stopped_at ||
    job.value?.stoppedAt ||
    job.value?.finished_at ||
    job.value?.finishedAt ||
    job.value?.updated_at ||
    job.value?.updatedAt;
  if (!raw) return "";
  const formatted = formatTime(raw, { seconds: true });
  return formatted === "-" ? "" : formatted;
});

function jobErrorMessage(value) {
  if (isLocalBudgetWait(value)) return tt("本地主号创建预算已用尽，本地等待不表示 Apple 返回了限流。", "Local creation budget reached; waiting locally (not an Apple rate limit).");
  if (isAppleRateLimited(value)) return tt("Apple 返回限流；该通道默认暂停 1 小时（更长 Retry-After 以 Apple 为准）。", "Rate-limited by Apple; channel paused for 1 hour (or Apple Retry-After).");
  return String(value || "");
}

const STOP_PREFIX_RE = /^(?:本轮已停止|已停止|已中断|Stopped for this round|This round stopped|Round stopped|Stopped|Interrupted)[：:，,、;；。.\s-]*/i;
const STOP_SUFFIX_RE = /[，,、;；。.\s-]*(?:本轮已停止|已停止|已中断|Stopped for this round|This round stopped|Round stopped|Stopped|Interrupted)[。.!！]*$/i;

const dedupedInactiveError = computed(() => {
  let cleaned = String(jobErrorMessage(job.value?.last_error) || "").trim();
  if (!cleaned) return "";
  const label = String(statusLabel.value || "").trim();
  if (label) {
    const escaped = label.replace(/[.*+?^${}()|[\]\\]/g, "\\$&");
    const labelLeadRe = new RegExp(`^${escaped}[：:，,、;；。.\\s-]*`, "i");
    const labelTailRe = new RegExp(`[，,、;；。.\\s-]*${escaped}[。.!！]*$`, "i");
    while (labelLeadRe.test(cleaned)) cleaned = cleaned.replace(labelLeadRe, "").trim();
    while (labelTailRe.test(cleaned)) cleaned = cleaned.replace(labelTailRe, "").trim();
  }
  while (STOP_PREFIX_RE.test(cleaned)) cleaned = cleaned.replace(STOP_PREFIX_RE, "").trim();
  while (STOP_SUFFIX_RE.test(cleaned)) cleaned = cleaned.replace(STOP_SUFFIX_RE, "").trim();
  cleaned = cleaned.replace(/[，,、;；]\s*(?:本轮已停止|Stopped for this round|This round stopped|Round stopped)(?=[，,、;；。.!！\s]|$)/gi, "").trim();
  cleaned = cleaned.replace(/(本轮已停止|Stopped for this round)(?:[：:，,、;；。.\s-]+\1)+/gi, "$1").trim();
  if (!cleaned) return "";
  return `${tt("：", ": ")}${cleaned}`;
});

function probeErrorMessage(err) {
  const message = String(err?.message || err || "");
  if (err?.code === "APPLE_CREATION_BUDGET_WAIT") return tt("本地创建额度/冷却中，这不是 Apple 限流；稍后会自动继续，手动探测不受此限制。", "Local creation quota/cooldown, not an Apple rate limit. It resumes automatically; manual probes are exempt.");
  if (err?.code === "APPLE_RATE_LIMITED") return tt("Apple 上游返回 429 限流；后台冷却保持不变，请稍后再试。", "Apple upstream returned 429 (rate limited); background cooldown unchanged, retry later.");
  return message;
}
function probeErrorType(err) {
  if (err?.code === "APPLE_CREATION_BUDGET_WAIT") return "info";
  if (err?.code === "APPLE_RATE_LIMITED") return "warning";
  return "error";
}
function isLocalBudgetWait(value) {
  const message = String(value || "");
  return message.toUpperCase().includes("APPLE_CREATION_BUDGET_WAIT") || message.includes("本地主号创建预算已用尽");
}
function isAppleRateLimited(value) {
  const message = String(value || "");
  return message.toUpperCase().includes("APPLE_RATE_LIMITED") || message.includes("Apple 请求被限流") || message.includes("Apple 请求过于频繁") || message.includes("Apple 返回了限流");
}
watch(() => active.value || starting.value || probing.value, busy => emit("busy", busy));
watch(() => job.value?.status === "running" || starting.value || probing.value, busy => emit("operation-busy", busy));
watch(() => `${job.value?.id}:${job.value?.completed}:${job.value?.status}`, () => {
  if (!active.value) stopping.value = false;
  if (job.value) {
    emit("change", job.value);
    const st = String(job.value.status || "").toLowerCase();
    if (st === "running" || st === "waiting") {
      reportIslandActivity({
        id: islandActivityId.value,
        kind: "batch",
        status: "running",
        label: tt(`批量创建 ${job.value.completed ?? 0}/${job.value.target ?? 0}`, `Creating ${job.value.completed ?? 0}/${job.value.target ?? 0}`),
        progressPct: createProgressPct.value,
      });
    } else if (st === "completed") {
      reportIslandActivity({
        id: islandActivityId.value,
        kind: "batch",
        status: "done",
        label: tt("批量创建已完成", "Batch creation done"),
        progressPct: 100,
      });
    } else {
      clearIslandActivity(islandActivityId.value);
    }
  }
});
function guard() { const g = generation, id = props.accountId; return () => alive && g === generation && id === props.accountId; }
const liveRefresh = createLiveRefresh(() => poll({ rethrowError: true }), {
  intervalMs: jobStatusPollIntervalMs,
});
function syncPolling() {
  if (alive && !starting.value && (active.value || stopping.value || !ready.value)) {
    liveRefresh.start({ immediate: false });
  } else {
    liveRefresh.stop();
  }
}
async function poll({ rethrowError = false } = {}) {
  if (!alive || starting.value || (!active.value && !stopping.value && ready.value)) {
    syncPolling();
    return true;
  }
  const valid = guard(), request = ++jobRequest;
  const current = () => valid() && request === jobRequest;
  try {
    const next = await getAliasCreationJob(props.accountId);
    if (!current()) return true;
    job.value = next;
    ready.value = true;
    error.value = null;
    if (!active.value) stopping.value = false;
    return true;
  } catch (e) {
    if (!current()) return true;
    error.value = e;
    ready.value = false;
    if (rethrowError) throw e;
    return false;
  } finally {
    if (current()) syncPolling();
  }
}
async function load() {
  const current = guard(), request = ++jobRequest;
  loading.value = true;
  try {
    const next = await getAliasCreationJob(props.accountId);
    if (!current()) return;
    if (request === jobRequest) {
      job.value = next;
      ready.value = true;
      error.value = null;
      if (!active.value) stopping.value = false;
    }
  } catch (e) { if (current()) error.value = e; }
  finally { if (current()) { loading.value = false; syncPolling(); } }
}
async function start() {
  if (starting.value || probing.value || active.value || !ready.value || !props.accountEnabled || !props.webAuthenticated || props.connectionBusy) return;
  const n = Number(count.value);
  if (!Number.isInteger(n) || n < 1 || n > 100) { error.value = new Error(tt("数量应为 1-100 的整数", "Count must be an integer between 1 and 100")); return; }
  const current = guard(); ++jobRequest; liveRefresh.stop(); starting.value = true; error.value = null;
  try {
    const next = await createAliasCreationJob(props.accountId, { count: n, channel: selectedChannel() }, props.csrfToken);
    if (current()) {
      job.value = next;
      starting.value = false;
    }
  } catch (e) {
    if (current()) {
      error.value = e;
      starting.value = false;
      await poll();
    }
  } finally {
    if (current()) {
      starting.value = false;
      syncPolling();
    }
  }
}
async function probe() {
  if (probing.value || starting.value || !ready.value || job.value?.status === "running" || !props.accountEnabled || !props.webAuthenticated || props.connectionBusy) return;
  const current = guard(); probing.value = true; probeError.value = null;
  try {
    await createAliasNow(props.accountId, props.csrfToken, selectedChannel());
    if (!current()) return; emit("change", { account_id: props.accountId }); ElMessage.success(typeof tt === "function" ? tt("手动探测成功，邮箱已加入列表", "Manual probe succeeded; alias added") : "手动探测成功，邮箱已加入列表");
  } catch (e) {
    if (current()) {
      probeError.value = e;
      if (e?.code === "APPLE_ALIAS_CONFIRMATION_PENDING" || e?.code === "ALIAS_CREATED_DETAILS_PENDING") emit("change", { account_id: props.accountId });
    }
  }
  finally { if (current()) probing.value = false; }
}
async function stop() {
  if (!active.value || stopping.value) return;
  const current = guard(); ++jobRequest; liveRefresh.stop(); stopping.value = true; error.value = null;
  try {
    const next = await stopAliasCreationJob(props.accountId, props.csrfToken);
    if (current()) {
      job.value = next;
      if (!active.value) stopping.value = false;
    }
  } catch (e) {
    if (current()) {
      error.value = e;
      stopping.value = false;
    }
  }
  if (current()) syncPolling();
}
watch(() => props.accountId, () => {
  generation++; liveRefresh.stop(); job.value = null; ready.value = false;
  starting.value = false; stopping.value = false;
  probing.value = false; probeError.value = null;
  error.value = null; load();
}, { immediate: true });
watch(() => props.webAuthenticated, () => load());
onBeforeUnmount(() => { if (countdownTimer) { clearInterval(countdownTimer); countdownTimer = null; } alive = false; generation++; liveRefresh.stop(); clearIslandActivity(islandActivityId.value); emit("busy", false); emit("operation-busy", false); });
</script>

<style scoped>
.creation-job-panel { display: flex; flex-wrap: wrap; gap: 8px 12px; align-items: center; min-width: 0; padding: 14px 16px; border-radius: 16px; }
.creation-job-panel p { margin: 0; }
.creation-job-panel__controls { display: flex; flex-wrap: wrap; gap: 8px; align-items: center; }
.creation-job-panel__title { margin: 0; color: var(--text); font-size: 18px; line-height: 1.3; white-space: nowrap; order: 1; }
.creation-job-panel__budget-short { order: 1; color: var(--text-secondary); font-size: 12px; white-space: nowrap; }
.creation-job-panel__controls { order: 2; margin-left: auto; }
.creation-job-panel__slider { order: 3; flex: 1 1 100%; max-width: 420px; padding-top: 2px; }
.creation-job-panel__connection-help { order: 4; color: var(--text-secondary); font-size: 13px; }
.creation-job-panel__budget-details { order: 5; color: var(--text-secondary); font-size: 13px; line-height: 1.5; }
.creation-job-panel__budget-details summary { cursor: pointer; }
.creation-job-panel__budget-details p { max-width: 720px; padding-top: 6px; }
.creation-job-panel__status { order: 6; }
.creation-job-panel__seg-progress { flex: 1 1 100%; }
.creation-job-panel > .el-alert { order: 7; }
.creation-job-panel__controls :deep(.el-input-number) { width: 104px; }
.creation-job-panel__channel { width: 168px; }
.creation-job-panel__cooldown-hint { order: 6; flex-basis: 100%; color: var(--text-secondary); font-size: 12px; }
.creation-job-panel__status { display: flex; flex-basis: 100%; flex-wrap: wrap; gap: 8px; overflow-wrap: anywhere; color: var(--text-secondary); }
@media (max-width: 720px) { .creation-job-panel__controls { margin-left: 0; } }
</style>
