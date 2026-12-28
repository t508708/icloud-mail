<template>
  <el-alert
    v-if="visible"
    class="request-alert lg-alert-surface lg-motion-enter lg-motion-state lg-tabular"
    :class="`request-alert--${type}`"
    :type="type"
    :title="displayMessage"
    :closable="closable"
    show-icon
    :role="alertRole"
    :aria-live="alertRole === 'alert' ? 'assertive' : 'polite'"
    @close="$emit('close')"
  >
    <p v-if="diagnosticSummary" class="request-alert__id">
      {{ tt("详情：", "Details: ") }}<code class="lg-tabular">{{ diagnosticSummary }}</code>
    </p>
    <p v-if="requestId" class="request-alert__id">
      {{ tt("请求编号：", "Request ID: ") }}<code class="lg-tabular">{{ requestId }}</code>
    </p>
    <div v-if="showCommunityHelp" class="request-alert__help">
      <button type="button" class="request-alert__help-btn" @click="copyErrorDiagnostic">
        {{ t("community.alertCopyDiag") }}
      </button>
      <button type="button" class="request-alert__help-btn request-alert__help-btn--accent" @click="openErrorCommunity">
        {{ t("community.alertAskGroup") }}
      </button>
    </div>
    <div v-if="$slots.default" class="request-alert__actions">
      <slot />
    </div>
  </el-alert>
</template>

<script setup>
import { ElMessage } from "element-plus";
import { computed } from "vue";
import { useCommunityDialog } from "../composables/useCommunityDialog.js";
import { useI18n } from "../i18n/index.js";
import { copyText } from "../utils/clipboard.js";
import { buildRedactedDiagnosticText, redactEndpointUrl, redactSensitiveText } from "../utils/communityDiag.js";
import { resolveActionableApiErrorMessage } from "../utils/twoFactorCopy.js";

const props = defineProps({
  error: { type: Object, default: null },
  message: { type: String, default: "" },
  requestId: { type: String, default: "" },
  type: { type: String, default: "error" },
  closable: { type: Boolean, default: false },
});

defineEmits(["close"]);
const { locale, t, tt } = useI18n();
const { openCommunityDialog } = useCommunityDialog();

const displayMessage = computed(
  () =>
    props.message ||
    resolveActionableApiErrorMessage(props.error, t("errors.requestFailed")),
);
const requestId = computed(() => props.requestId || props.error?.requestId || "");
const diagnosticSummary = computed(() => {
  const d = props.error?.details;
  if (!d || typeof d !== "object") return "";
  const parts = [];
  if (d.precondition_check) parts.push(`precondition=${d.precondition_check}`);
  if (d.operation) parts.push(`op=${d.operation}`);
  if (d.stage) parts.push(`stage=${d.stage}`);
  if (d.endpoint) parts.push(`endpoint=${redactEndpointUrl(d.endpoint)}`);
  if (d.upstream_status) parts.push(`status=${d.upstream_status}`);
  if (d.apple_error_code) parts.push(`apple_code=${d.apple_error_code}`);
  else if (d.apple_status) parts.push(`apple_status=${d.apple_status}`);
  if (d.apple_message && d.apple_message !== displayMessage.value) {
    parts.push(`apple_msg=${redactSensitiveText(d.apple_message)}`);
  }
  if (d.summary && d.summary !== displayMessage.value) {
    parts.push(`reason=${redactSensitiveText(d.summary)}`);
  }
  if (d.originating_system) parts.push(`sys=${d.originating_system}`);
  if (d.transport) parts.push(`transport=${d.transport}`);
  if (d.route_summary) parts.push(`route=${redactSensitiveText(d.route_summary)}`);
  return parts.join(" · ");
});
const visible = computed(() => Boolean(props.message || props.error));
const alertRole = computed(() => props.type === "error" || props.type === "warning" ? "alert" : "status");
const showCommunityHelp = computed(
  () => (props.type === "error" || props.type === "warning") && Boolean(props.error || requestId.value),
);

function buildErrorDiag() {
  return buildRedactedDiagnosticText({
    routePath: typeof window !== "undefined" ? window.location.pathname : "",
    locale: locale.value,
    httpStatus: props.error?.status ? String(props.error.status) : "",
    requestId: requestId.value,
    diagnosticDetails: diagnosticSummary.value,
    summary: displayMessage.value,
    occurredAt: props.error?.occurredAt || "",
  });
}

async function copyErrorDiagnostic() {
  const ok = await copyText(buildErrorDiag());
  if (ok) ElMessage.success(t("community.diagCopied"));
  else ElMessage.warning(t("community.copyFailed"));
}

function openErrorCommunity() {
  openCommunityDialog({
    source: "request-alert",
    diagnosticText: buildErrorDiag(),
  });
}
</script>

<style scoped>
.request-alert {
  border-radius: 12px;
  border: 1px solid var(--lg-row-border);
}

.request-alert--error {
  border-color: var(--lg-err-rim);
  background-color: var(--lg-err-bg);
}

.request-alert--warning {
  border-color: var(--lg-warn-rim);
  background-color: var(--lg-warn-bg);
}

.request-alert--success {
  border-color: var(--lg-ok-rim);
  background-color: var(--lg-ok-bg);
}

.request-alert--info {
  border-color: var(--lg-info-rim);
  background-color: var(--lg-info-bg);
}

.request-alert__id {
  margin-top: 6px;
  font-size: 12px;
  line-height: 1.45;
  color: var(--lg-text-body, var(--text-secondary));
}

.request-alert__id code {
  padding: 1px 6px;
  border-radius: 6px;
  background: var(--lg-row-bg);
  border: 1px solid var(--lg-row-border);
  font-size: 12px;
}

.request-alert__actions {
  margin-top: 8px;
  display: flex;
  flex-wrap: wrap;
  align-items: center;
  gap: 8px;
}

.request-alert__help {
  margin-top: 8px;
  display: flex;
  flex-wrap: wrap;
  align-items: center;
  gap: 8px;
}

.request-alert__help-btn {
  display: inline-flex;
  align-items: center;
  min-height: 26px;
  padding: 0 10px;
  border-radius: 999px;
  border: 1px solid var(--lg-row-border, var(--border));
  background: var(--lg-row-bg, rgba(148, 163, 184, 0.12));
  color: var(--lg-text-strong, var(--text));
  font-size: 12px;
  font-weight: 600;
  cursor: pointer;
}

.request-alert__help-btn:hover {
  background: var(--lg-row-hover-bg, rgba(148, 163, 184, 0.2));
}

.request-alert__help-btn--accent {
  border-color: var(--lg-info-rim, rgba(2, 132, 199, 0.35));
  color: var(--primary, #007aff);
}
</style>
