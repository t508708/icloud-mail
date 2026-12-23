<template>
  <el-drawer
    :model-value="modelValue"
    size="min(680px, 95vw)"
    destroy-on-close
    append-to-body
    class="mail-journey-drawer lg-drawer-surface lg-tier-3 lg-crystal-panel"
    :aria-label="drawerTitle"
    @update:model-value="handleDrawerModelUpdate"
  >
    <template #header>
      <div class="journey-drawer__header">
        <span class="journey-drawer__title">{{ drawerTitle }}</span>
        <span
          v-if="journey?.trace_id"
          class="lg-badge lg-badge--info journey-drawer__pill lg-tabular-nums"
        >
          {{ journey.trace_id }}
        </span>
      </div>
    </template>

    <div class="journey-drawer__body lg-motion-enter lg-tabular lg-tabular-nums">
      <section class="journey-card journey-lookup-card lg-crystal-subrow" :aria-label="t('inboxSec.journey.lookupSectionAria', {}, '追踪标识检索')">
        <div class="journey-lookup-row">
          <el-input
            v-model="traceDraft"
            clearable
            class="journey-lookup-input"
            :placeholder="t('inboxSec.journey.inputPlaceholder', {}, '输入 mjt_... 追踪标识')"
            :aria-label="t('inboxSec.journey.inputAria', {}, 'Trace ID 输入框')"
            @input="validationError = ''"
            @keyup.enter="submitTraceSearch"
          />
          <el-button
            type="primary"
            class="lg-motion-press"
            :loading="loading"
            @click="submitTraceSearch"
          >
            {{ t("inboxSec.journey.searchBtn", {}, "查询") }}
          </el-button>
          <el-button
            v-if="hasActiveLookup"
            plain
            class="lg-motion-press"
            :disabled="loading"
            @click="reloadCurrent"
          >
            {{ t("inboxSec.journey.refreshBtn", {}, "刷新") }}
          </el-button>
        </div>

        <p v-if="validationError" class="journey-validation-msg" role="alert">
          {{ validationError }}
        </p>

        <div
          v-if="selectableMessages.length > 0"
          class="journey-recent-strip"
          :aria-label="t('inboxSec.journey.recentStripAria', {}, '当前列表邮件快捷追踪')"
        >
          <span class="journey-recent-strip__label">{{ t("inboxSec.journey.recentStripLabel", {}, "当前邮件：") }}</span>
          <div class="journey-recent-strip__list">
            <button
              v-for="msg in selectableMessages"
              :key="msg.id"
              type="button"
              class="journey-msg-chip lg-crystal-pill lg-motion-press lg-tabular-nums"
              :class="{ 'is-active': Number(journey?.message_id) === Number(msg.id) }"
              data-optical-row="1"
              @click="selectMessageItem(msg)"
            >
              <span class="journey-msg-chip__id">#{{ msg.id }}</span>
              <span class="journey-msg-chip__subj">{{ msg.subject || t("inboxSec.journey.noSubject", {}, "（无主题）") }}</span>
            </button>
          </div>
        </div>
      </section>

      <RequestAlert
        v-if="loadError"
        :error="loadError"
        closable
        @close="loadError = null"
      />

      <el-skeleton v-if="loading && !journey" :rows="6" animated />

      <template v-else-if="journey">
        <section class="journey-card journey-summary-card lg-crystal-subrow" :aria-label="t('inboxSec.journey.summarySectionAria', {}, '邮件旅程概览')">
          <div class="journey-summary-top">
            <div class="journey-trace-box">
              <span class="journey-meta-label">{{ t("inboxSec.journey.traceIdLabel", {}, "Trace ID") }}</span>
              <div class="journey-trace-line">
                <code class="journey-trace-code lg-tabular-nums">{{ journey.trace_id || "—" }}</code>
                <el-button
                  size="small"
                  plain
                  :class="pressClasses"
                  :disabled="!journey.trace_id"
                  :aria-label="t('inboxSec.journey.copyTraceAria', {}, '复制 Trace ID')"
                  @click="handleCopyTraceId"
                >
                  {{ t("inboxSec.journey.copyTraceBtn", {}, "复制") }}
                </el-button>
              </div>
            </div>

            <div class="journey-kpi-cluster lg-tabular-nums">
              <div class="journey-e2e-metric">
                <span class="journey-meta-label">{{ t("inboxSec.journey.e2eLatencyLabel", {}, "端到端耗时") }}</span>
                <strong class="journey-e2e-value lg-tabular-nums">
                  {{ totalE2eDisplay }}
                </strong>
              </div>
              <span
                class="lg-badge lg-motion-state journey-otp-badge"
                :class="journey.otp_matched ? 'lg-badge--ok' : 'lg-badge--info'"
              >
                {{ journey.otp_matched ? t("inboxSec.journey.otpMatchedYes", {}, "OTP 已提取") : t("inboxSec.journey.otpMatchedNo", {}, "未命中 OTP") }}
              </span>
            </div>
          </div>

          <dl class="journey-meta-grid lg-tabular-nums">
            <div>
              <dt>{{ t("inboxSec.journey.subjectLabel", {}, "主题") }}</dt>
              <dd>{{ journey.subject || t("inboxSec.journey.noSubject", {}, "（无主题）") }}</dd>
            </div>
            <div>
              <dt>{{ t("inboxSec.journey.fromLabel", {}, "发件人") }}</dt>
              <dd>{{ safeDecodeAddr(journey.from_addr) || "—" }}</dd>
            </div>
            <div>
              <dt>{{ t("inboxSec.journey.archiveIdLabel", {}, "归档 ID") }}</dt>
              <dd>{{ journey.message_id ? `#${journey.message_id}` : "—" }}</dd>
            </div>
            <div>
              <dt>{{ t("inboxSec.journey.ownerLabel", {}, "归属主号 / 邮箱") }}</dt>
              <dd>
                <button
                  v-if="journey.account_id"
                  type="button"
                  class="journey-link-btn lg-tabular-nums"
                  @click="$emit('open-account', journey.account_id)"
                >
                  {{ t("inboxSec.journey.accountLink", { id: journey.account_id }, `主号 #${journey.account_id}`) }}
                </button>
                <span v-else>{{ t("inboxSec.journey.accountEmpty", {}, "主号 —") }}</span>
                <span>{{ t("inboxSec.journey.aliasSuffix", { alias: journey.alias_id ? `#${journey.alias_id}` : "—" }, ` · 邮箱 ${journey.alias_id ? `#${journey.alias_id}` : "—"}`) }}</span>
              </dd>
            </div>
          </dl>
        </section>

        <section class="journey-card journey-timeline-card lg-crystal-subrow" :aria-label="t('inboxSec.journey.timelineSectionAria', {}, '6 阶段全链路时间轴')">
          <div class="journey-timeline-head">
            <strong>{{ t("inboxSec.journey.timelineTitle", {}, "6 阶段投递时间轴") }}</strong>
            <span class="journey-timeline-summary lg-tabular-nums">
              {{ t("inboxSec.journey.timelineSummary", { recorded: formatNum(recordedStageCount), total: formatNum(timelineRows.length) }, `已记录 ${recordedStageCount} / ${timelineRows.length}`) }}
            </span>
          </div>

          <ol class="journey-timeline">
            <li
              v-for="step in timelineRows"
              :key="step.stage"
              class="journey-stage-row lg-crystal-subrow lg-motion-state"
              :class="[`is-${step.tone}`, { 'is-unrecorded': !step.recorded }]"
              data-optical-row="1"
              :data-stage="step.stage"
            >
              <div class="journey-stage-row__rail">
                <span class="journey-stage-row__index lg-tabular-nums">{{ step.order }}</span>
              </div>

              <div class="journey-stage-row__content">
                <div class="journey-stage-row__top">
                  <div class="journey-stage-row__title-group">
                    <strong class="journey-stage-row__label">{{ step.label }}</strong>
                    <code class="journey-stage-row__code">{{ step.stage }}</code>
                    <span v-if="step.optional" class="journey-stage-row__opt">{{ t("inboxSec.journey.optionalBadge", {}, "可选") }}</span>
                  </div>

                  <div class="journey-stage-row__metrics lg-tabular-nums">
                    <span class="journey-stage-row__delta" :title="t('inboxSec.journey.deltaTitle', {}, '阶段耗时增量')">
                      {{ step.deltaLabel }}
                    </span>
                    <span
                      class="lg-badge journey-stage-row__status"
                      :class="step.badgeClass || 'journey-badge--muted'"
                    >
                      {{ step.statusLabel }}
                    </span>
                  </div>
                </div>

                <p class="journey-stage-row__detail">{{ step.detail }}</p>

                <div class="journey-stage-row__foot lg-tabular-nums">
                  <span>{{ t("inboxSec.journey.timePrefix", { time: formatStageOccurredAt(step.occurred_at) }, `时间：${formatStageOccurredAt(step.occurred_at)}`) }}</span>
                  <span
                    v-if="step.stage === 'webhook_dispatched' && step.http_status"
                    class="journey-stage-row__meta-pill"
                  >
                    HTTP {{ step.http_status }}
                  </span>
                  <span
                    v-if="step.stage === 'webhook_dispatched' && step.attempts"
                    class="journey-stage-row__meta-pill"
                  >
                    {{ t("inboxSec.journey.deliveriesCount", { count: formatNum(step.attempts) }, `投递 ${step.attempts} 次`) }}
                  </span>
                  <span v-else-if="step.eventCount > 1">{{ t("inboxSec.journey.eventsCount", { count: formatNum(step.eventCount) }, `累计 ${step.eventCount} 次`) }}</span>
                </div>
              </div>
            </li>
          </ol>
        </section>
      </template>

      <EmptyState
        v-else-if="!loading && !loadError"
        level="h3"
        :title="t('inboxSec.journey.emptyTitle', {}, '输入 Trace ID 或点选邮件查看链路')"
        :description="t('inboxSec.journey.emptyDesc', {}, '检索单封邮件从入站感知、归档解析、OTP 提取到客户端读取与 Webhook 分发的 6 阶段证据。')"
      />
    </div>
  </el-drawer>
</template>

<script setup>
import { computed, onBeforeUnmount, ref, watch } from "vue";

import EmptyState from "../EmptyState.vue";
import RequestAlert from "../RequestAlert.vue";
import {
  buildMailJourneyTimeline,
  formatJourneyTotalMs,
  getMailJourneyByTraceId,
  getMailMessageJourney,
  isValidMailJourneyTraceId,
} from "../../api/admin/mailJourney.js";
import { useLiquidPress } from "../../composables/useLiquidMotion.js";
import * as i18nMod from "../../i18n/index.js";
import { createLatestRequestGate } from "../../utils/asyncState.js";
import { copyText } from "../../utils/clipboard.js";
import { showRequestError, successMessage } from "../../utils/feedback.js";
import * as fmtMod from "../../utils/format.js";
import { formatTime } from "../../utils/format.js";
import { decodeAtEncodedAddress } from "../../utils/inbox.js";

const i18n = typeof i18nMod !== "undefined" && typeof i18nMod.useI18n === "function" ? i18nMod.useI18n() : null;
const t = (key, params = {}, fallback = "") => (i18n ? i18n.t(key, params, fallback) : fallback || key);
const formatNum = (val) => (typeof fmtMod !== "undefined" && typeof fmtMod.formatNumber === "function" ? fmtMod.formatNumber(val) : String(val ?? 0));
const safeDecodeAddr = (raw) => (typeof decodeAtEncodedAddress === "function" ? decodeAtEncodedAddress(raw) : String(raw ?? ""));

const props = defineProps({
  modelValue: { type: Boolean, default: false },
  traceId: { type: String, default: "" },
  messageId: { type: [Number, String], default: null },
  recentMessages: { type: Array, default: () => [] },
});

const emit = defineEmits(["update:modelValue", "trace-change", "open-account"]);

const { pressClasses, triggerPress } = useLiquidPress();

const traceDraft = ref("");
const validationError = ref("");
const loading = ref(false);
const loadError = ref(null);
const journey = ref(null);
const activeLookup = ref({ mode: "", value: "" });

const requestGate = createLatestRequestGate();
let activeAbortController = null;
let alive = true;

const drawerTitle = computed(() => {
  if (journey.value?.message_id) {
    return t("inboxSec.journey.titleWithId", { id: journey.value.message_id }, `邮件链路追踪 · #${journey.value.message_id}`);
  }
  return t("inboxSec.journey.drawerTitle", {}, "邮件全链路追踪");
});

const selectableMessages = computed(() => {
  if (!Array.isArray(props.recentMessages)) return [];
  return props.recentMessages
    .filter((item) => item && Number.isInteger(Number(item.id)) && Number(item.id) > 0)
    .slice(0, 6);
});

const timelineRows = computed(() => {
  if (i18n?.locale?.value) { /* track locale reactivity */ }
  return buildMailJourneyTimeline(journey.value);
});

const totalE2eDisplay = computed(() => {
  if (i18n?.locale?.value) { /* track locale reactivity */ }
  return formatJourneyTotalMs(journey.value?.total_e2e_ms);
});

const recordedStageCount = computed(
  () => timelineRows.value.filter((row) => row.recorded).length,
);

const hasActiveLookup = computed(() => Boolean(activeLookup.value.mode && activeLookup.value.value));

function formatStageOccurredAt(isoString) {
  const raw = String(isoString || "").trim();
  if (!raw) return "—";
  const date = new Date(raw);
  if (Number.isNaN(date.getTime())) return raw;
  const base = formatTime(date, { seconds: true });
  const ms = String(date.getMilliseconds()).padStart(3, "0");
  return `${base}.${ms}`;
}

function abortActiveRequest() {
  if (activeAbortController) {
    activeAbortController.abort();
    activeAbortController = null;
  }
}

function resetDrawerState() {
  abortActiveRequest();
  requestGate.invalidate();
  loading.value = false;
  loadError.value = null;
  validationError.value = "";
  journey.value = null;
  activeLookup.value = { mode: "", value: "" };
}

function handleDrawerModelUpdate(nextOpen) {
  if (!alive) return;
  emit("update:modelValue", nextOpen);
}

async function runJourneyLookup({ mode, value, syncUrl = false } = {}) {
  if (!alive) return null;
  const normalized = String(value ?? "").trim();
  if (!normalized) return null;

  if (mode === "trace" && !isValidMailJourneyTraceId(normalized)) {
    validationError.value = t("inboxSec.journey.errInvalidTrace", {}, "请输入以 mjt_ 开头的有效 Trace ID。");
    return null;
  }

  validationError.value = "";
  abortActiveRequest();
  const controller = new AbortController();
  activeAbortController = controller;
  const lookupKey = `${mode}:${normalized}`;
  const ticket = requestGate.begin(lookupKey);
  activeLookup.value = { mode, value: normalized };
  loading.value = true;
  loadError.value = null;

  try {
    const result =
      mode === "message"
        ? await getMailMessageJourney(normalized, { signal: controller.signal })
        : await getMailJourneyByTraceId(normalized, { signal: controller.signal });
    if (!alive || !requestGate.isCurrent(ticket)) {
      return null;
    }
    journey.value = result;
    if (result?.trace_id) {
      traceDraft.value = result.trace_id;
      if (syncUrl) {
        emit("trace-change", result.trace_id);
      }
    }
    return result;
  } catch (error) {
    if (
      !alive ||
      error?.name === "AbortError" ||
      controller.signal.aborted ||
      !requestGate.isCurrent(ticket)
    ) {
      return null;
    }
    loadError.value = error;
    return null;
  } finally {
    if (alive && requestGate.isCurrent(ticket)) {
      if (activeAbortController === controller) {
        activeAbortController = null;
      }
      loading.value = false;
    }
  }
}

function loadByTraceId(traceId, { syncUrl = false } = {}) {
  const normalized = String(traceId ?? "").trim();
  traceDraft.value = normalized;
  return runJourneyLookup({ mode: "trace", value: normalized, syncUrl });
}

function loadByMessageId(messageId, { syncUrl = false } = {}) {
  const normalized = String(messageId ?? "").trim();
  return runJourneyLookup({ mode: "message", value: normalized, syncUrl });
}

function submitTraceSearch() {
  const normalized = String(traceDraft.value ?? "").trim();
  if (!normalized) {
    validationError.value = t("inboxSec.journey.errEmptyTrace", {}, "请输入 mjt_ 开头的 Trace ID 后再查询。");
    return Promise.resolve(null);
  }
  return loadByTraceId(normalized, { syncUrl: true });
}

function reloadCurrent() {
  if (!hasActiveLookup.value) return Promise.resolve(null);
  return runJourneyLookup({
    mode: activeLookup.value.mode,
    value: activeLookup.value.value,
    syncUrl: false,
  });
}

function selectMessageItem(msg) {
  if (!msg?.id) return Promise.resolve(null);
  return loadByMessageId(msg.id, { syncUrl: true });
}

async function handleCopyTraceId() {
  const target = journey.value?.trace_id;
  if (!target || !alive) return false;
  triggerPress();
  const copied = await copyText(target);
  if (!alive) return false;
  if (copied) {
    successMessage(t("inboxSec.journey.traceCopied", {}, "已复制 Trace ID"));
  } else {
    showRequestError(new Error(t("inboxSec.journey.copyFailed", {}, "复制失败，请手动复制 Trace ID。")));
  }
  return copied;
}

watch(
  () => [props.modelValue, props.traceId, props.messageId],
  ([open, nextTraceId, nextMessageId]) => {
    if (!open) {
      resetDrawerState();
      return;
    }
    const normalizedTrace = String(nextTraceId ?? "").trim();
    if (normalizedTrace) {
      traceDraft.value = normalizedTrace;
      const alreadyLoaded =
        !loadError.value &&
        (journey.value?.trace_id === normalizedTrace ||
          (loading.value &&
            activeLookup.value.mode === "trace" &&
            activeLookup.value.value === normalizedTrace));
      if (!alreadyLoaded) {
        void loadByTraceId(normalizedTrace, { syncUrl: false });
      }
      return;
    }
    const numericMsgId = Number(nextMessageId);
    if (Number.isInteger(numericMsgId) && numericMsgId > 0) {
      const msgKey = String(numericMsgId);
      const alreadyLoadedMsg =
        !loadError.value &&
        (Number(journey.value?.message_id) === numericMsgId ||
          (loading.value &&
            activeLookup.value.mode === "message" &&
            activeLookup.value.value === msgKey));
      if (!alreadyLoadedMsg) {
        void loadByMessageId(msgKey, { syncUrl: false });
      }
    }
  },
  { immediate: true },
);

onBeforeUnmount(() => {
  alive = false;
  abortActiveRequest();
  requestGate.deactivate();
});
</script>

<style scoped>
.journey-drawer__header {
  display: flex; align-items: center; justify-content: space-between; gap: 10px; min-width: 0;
}
.journey-drawer__title {
  font-size: 16px; line-height: 22px; font-weight: 650; letter-spacing: -0.015em;
  color: var(--lg-text-strong, var(--text)); overflow: hidden; text-overflow: ellipsis; white-space: nowrap;
}
.journey-drawer__pill { flex-shrink: 0; max-width: 240px; overflow: hidden; text-overflow: ellipsis; }
.journey-drawer__body {
  position: relative; z-index: 4; isolation: isolate;
  display: flex; flex-direction: column; gap: 14px;
  font-variant-numeric: tabular-nums lining-nums;
  -webkit-backdrop-filter: none; backdrop-filter: none;
}
.journey-card {
  border: 1px solid var(--lg-row-border, var(--border));
  border-radius: var(--lg-inner-radius-3, 16px);
  padding: 14px;
  display: flex; flex-direction: column; gap: 12px;
  -webkit-backdrop-filter: none !important; backdrop-filter: none !important;
}
.journey-lookup-row { display: flex; align-items: center; gap: 8px; }
.journey-lookup-input { flex: 1 1 auto; min-width: 0; }
.journey-validation-msg { margin: 0; font-size: 12px; color: var(--lg-err-fg, var(--danger)); }
.journey-recent-strip { display: flex; align-items: center; flex-wrap: wrap; gap: 6px 8px; }
.journey-recent-strip__label { font-size: 12px; color: var(--lg-text-subtle, var(--text-muted)); font-weight: 560; }
.journey-recent-strip__list { display: flex; align-items: center; flex-wrap: wrap; gap: 6px; }
.journey-msg-chip {
  display: inline-flex; align-items: center; gap: 5px; max-width: 220px; padding: 4px 10px;
  border-radius: var(--lg-radius-pill, 999px); border: 1px solid var(--border);
  color: var(--text-secondary); font-size: 12px; cursor: pointer;
  -webkit-backdrop-filter: none !important; backdrop-filter: none !important;
}
.journey-msg-chip:hover { color: var(--text); border-color: var(--border-strong); background: var(--row-hover); }
.journey-msg-chip.is-active {
  color: var(--primary); background: var(--primary-soft); border-color: var(--primary); font-weight: 600;
}
.journey-msg-chip__id { font-weight: 650; flex-shrink: 0; }
.journey-msg-chip__subj { overflow: hidden; text-overflow: ellipsis; white-space: nowrap; }
.journey-summary-top {
  display: flex; align-items: flex-start; justify-content: space-between; gap: 12px; flex-wrap: wrap;
}
.journey-trace-box { display: flex; flex-direction: column; gap: 4px; min-width: 0; }
.journey-meta-label { font-size: 12px; color: var(--lg-text-subtle, var(--text-muted)); }
.journey-trace-line { display: flex; align-items: center; flex-wrap: wrap; gap: 8px; }
.journey-trace-code {
  padding: 3px 8px; border-radius: var(--lg-radius-xs, 10px);
  background: var(--surface-subtle); border: 1px solid var(--lg-row-border, var(--border));
  color: var(--lg-text-strong, var(--text)); font-size: 13px; word-break: break-all;
}
.journey-kpi-cluster { display: flex; align-items: center; gap: 12px; flex-wrap: wrap; }
.journey-e2e-metric { display: flex; flex-direction: column; align-items: flex-end; gap: 2px; }
.journey-e2e-value {
  font-size: 18px; line-height: 1.15; font-weight: 720; color: var(--lg-text-strong, var(--text));
}
.journey-meta-grid {
  display: grid; grid-template-columns: repeat(auto-fit, minmax(210px, 1fr));
  gap: 10px; margin: 0; padding-top: 8px; border-top: 1px solid var(--lg-row-border, var(--border));
}
.journey-meta-grid dt { font-size: 12px; color: var(--lg-text-subtle, var(--text-muted)); margin-bottom: 2px; }
.journey-meta-grid dd { margin: 0; font-size: 13px; color: var(--lg-text-strong, var(--text)); word-break: break-word; }
.journey-link-btn {
  padding: 0; border: 0; background: transparent; color: var(--primary);
  font-size: 13px; font-weight: 600; cursor: pointer; text-decoration: underline;
}
.journey-timeline-head { display: flex; align-items: center; justify-content: space-between; gap: 8px; font-size: 14px; }
.journey-timeline-summary { font-size: 12px; color: var(--lg-text-subtle, var(--text-muted)); }
.journey-timeline { list-style: none; margin: 0; padding: 0; display: flex; flex-direction: column; gap: 8px; }
.journey-stage-row {
  display: flex; align-items: stretch; gap: 10px; padding: 10px 12px;
  border-radius: 12px; border: 1px solid var(--lg-row-border, var(--border));
  border-left: 3px solid var(--border-strong);
  -webkit-backdrop-filter: none !important; backdrop-filter: none !important;
}
.journey-stage-row.is-ok { border-left-color: var(--lg-ok-fg, var(--success)); }
.journey-stage-row.is-warn { border-left-color: var(--lg-warn-fg, var(--warning)); }
.journey-stage-row.is-danger { border-left-color: var(--lg-err-fg, var(--danger)); }
.journey-stage-row.is-info { border-left-color: var(--lg-info-fg, var(--primary)); }
.journey-stage-row.is-unrecorded { opacity: 0.82; }
.journey-stage-row__rail { display: flex; align-items: flex-start; padding-top: 1px; }
.journey-stage-row__index {
  display: inline-grid; place-items: center; min-width: 22px; height: 22px; padding: 0 6px;
  border-radius: var(--lg-radius-pill, 999px); background: var(--lg-info-bg, var(--primary-soft));
  color: var(--lg-info-fg, var(--primary)); font-size: 12px; font-weight: 700;
}
.journey-stage-row__content { flex: 1 1 auto; min-width: 0; display: flex; flex-direction: column; gap: 4px; }
.journey-stage-row__top { display: flex; align-items: center; justify-content: space-between; gap: 8px; flex-wrap: wrap; }
.journey-stage-row__title-group { display: flex; align-items: center; gap: 6px; flex-wrap: wrap; }
.journey-stage-row__label { font-size: 13px; color: var(--lg-text-strong, var(--text)); }
.journey-stage-row__code {
  font-size: 11px; padding: 1px 6px; border-radius: 6px;
  background: var(--lg-text-carrier-sub-bg, var(--surface-subtle)); color: var(--lg-text-subtle, var(--text-muted)); border: 1px solid var(--border);
}
.journey-stage-row__opt {
  font-size: 11px; padding: 1px 6px; border-radius: var(--lg-radius-pill, 999px);
  background: var(--lg-text-carrier-sub-bg, var(--surface-subtle)); color: var(--text-muted); border: 1px solid var(--border);
}
.journey-stage-row__metrics { display: inline-flex; align-items: center; gap: 8px; }
.journey-stage-row__delta { font-size: 12px; font-weight: 600; color: var(--lg-text-body, var(--text-secondary)); }
.journey-badge--muted {
  color: var(--text-muted); background: var(--lg-text-carrier-sub-bg, var(--surface-subtle)); border-color: var(--border);
}
.journey-stage-row__detail { margin: 0; font-size: 13px; line-height: 1.45; color: var(--lg-text-body, var(--text-secondary)); }
.journey-stage-row__foot { display: flex; align-items: center; gap: 12px; flex-wrap: wrap; font-size: 12px; color: var(--lg-text-subtle, var(--text-muted)); }
.journey-stage-row__meta-pill {
  padding: 1px 7px; border-radius: var(--lg-radius-pill, 999px);
  background: var(--lg-text-carrier-sub-bg, var(--surface-subtle)); border: 1px solid var(--border);
  color: var(--lg-text-body, var(--text-secondary)); font-size: 11px; font-weight: 600;
}
@media (max-width: 640px) {
  .journey-lookup-row { flex-direction: column; align-items: stretch; }
  .journey-e2e-metric { align-items: flex-start; }
}
:global(html body .el-drawer.mail-journey-drawer::before) { z-index: 1 !important; pointer-events: none !important; }
:global(html body .el-drawer.mail-journey-drawer .el-drawer__header) {
  position: relative; z-index: 4; isolation: isolate; margin-bottom: 0;
  background: transparent !important; border-bottom: 1px solid var(--border);
}
:global(html body .el-drawer.mail-journey-drawer .el-drawer__body) {
  position: relative; z-index: 4; isolation: isolate; background: transparent !important;
}
</style>
