<template>
  <span v-if="hasLog" class="sync-error-log-dialog">
    <el-button
      class="sync-error-log-dialog__trigger"
      link
      type="danger"
      @click="dialogVisible = true"
    >
      {{ tt("点击查看错误日志", "View Error Log") }}
    </el-button>

    <el-dialog
      v-model="dialogVisible"
      class="sync-error-log-dialog__window lg-dialog-surface lg-tier-3"
      :title="dialogTitle"
      width="min(720px, calc(100vw - 28px))"
      append-to-body
      destroy-on-close
    >
      <div class="sync-error-log-dialog__toolbar">
        <span class="sync-error-log-dialog__feedback" role="status">
          {{ copyFeedback }}
        </span>
        <el-tooltip :content="tt('复制错误日志', 'Copy Error Log')" placement="top">
          <el-button
            :icon="CopyDocument"
            circle
            class="lg-motion-press"
            :loading="copying"
            :aria-label="tt('复制错误日志', 'Copy Error Log')"
            @click="copyLog"
          />
        </el-tooltip>
      </div>

      <p v-if="readableErrorSummary" class="sync-error-log-dialog__summary">
        {{ readableErrorSummary }}
      </p>

      <details class="sync-error-log-dialog__raw-collapse lg-crystal-subrow">
        <summary>{{ tt("高级诊断原文", "Raw Diagnostic Payload") }}</summary>
        <pre class="sync-error-log-dialog__content">{{ logText }}</pre>
      </details>

      <template #footer>
        <div class="dialog-actions dialog-actions--spread">
          <el-button class="lg-motion-press" :icon="Tickets" @click="openAllLogs">
            {{ tt("查看全部日志", "View All Logs") }}
          </el-button>
          <el-button class="lg-motion-press" @click="dialogVisible = false">
            {{ t("recordsSec.closeBtn") }}
          </el-button>
        </div>
      </template>
    </el-dialog>
  </span>
</template>

<script setup>
import { CopyDocument, Tickets } from "@element-plus/icons-vue";
import { computed, onBeforeUnmount, ref } from "vue";
import { useRouter } from "vue-router";

import { useI18n } from "../i18n/index.js";
import { formatAuditDetail } from "../utils/audit.js";
import { copyText } from "../utils/clipboard.js";
import { formatRuntimeLogErrorText, sanitizeRuntimeLogText } from "../utils/runtimeLogs.js";

const props = defineProps({
  log: { type: String, default: "" },
  title: { type: String, default: "" },
  accountId: { type: [Number, String], default: null },
});

const { t, tt, isEnglish } = useI18n();
const router = useRouter();

const dialogVisible = ref(false);
const copying = ref(false);
const copyFeedback = ref("");
let feedbackTimer = null;

const dialogTitle = computed(() => {
  if (!props.title || props.title === "同步错误日志") {
    return t("recordsSec.syncErrorDialogTitle");
  }
  if (isEnglish.value && /[\u4e00-\u9fff]/.test(props.title)) {
    return t("recordsSec.syncErrorDialogTitle");
  }
  return props.title;
});

const logText = computed(() => sanitizeRuntimeLogText(String(props.log ?? "")));
const hasLog = computed(() => Boolean(logText.value.trim()));
const readableErrorSummary = computed(() => {
  const mapped = formatRuntimeLogErrorText(logText.value);
  if (!mapped) return "";
  const cleaned = mapped
    .replace(/"true"/gi, () => tt("是", "Yes"))
    .replace(/"false"/gi, () => tt("否", "No"));
  if (!/https?:\/\//i.test(cleaned) && /\b[a-z][a-z0-9_.-]*\s*=\s*[^\s,;|]+/i.test(cleaned)) {
    return formatAuditDetail(cleaned);
  }
  return cleaned;
});

const accountFilter = computed(() => {
  const value = String(props.accountId ?? "").trim();
  return /^\d+$/.test(value) && Number(value) > 0 ? value : "";
});

function openAllLogs() {
  dialogVisible.value = false;
  const query = accountFilter.value ? { account_id: accountFilter.value } : {};
  void router.push({ name: "logs", query });
}

async function copyLog() {
  if (copying.value || !hasLog.value) return;
  copying.value = true;
  const copied = await copyText(logText.value);
  copying.value = false;

  copyFeedback.value = copied
    ? tt("错误日志已复制", "Error log copied")
    : tt("错误日志复制失败，请手动复制", "Copy failed; please copy manually");

  window.clearTimeout(feedbackTimer);
  feedbackTimer = window.setTimeout(() => {
    copyFeedback.value = "";
  }, 1800);
}

onBeforeUnmount(() => {
  window.clearTimeout(feedbackTimer);
});
</script>

<style scoped>
.sync-error-log-dialog {
  display: inline-flex;
  align-items: center;
  min-width: 0;
}

.sync-error-log-dialog__trigger {
  height: auto;
  padding: 0;
  font-size: inherit;
  vertical-align: baseline;
}

.sync-error-log-dialog__toolbar {
  display: flex;
  align-items: center;
  justify-content: flex-end;
  min-width: 0;
  min-height: 32px;
  margin-bottom: 10px;
  gap: 8px;
}

.sync-error-log-dialog__feedback {
  min-width: 0;
  color: var(--text-secondary);
  font-size: 12px;
  overflow-wrap: anywhere;
}

.sync-error-log-dialog__summary {
  margin: 0 0 10px;
  padding: 8px 12px;
  font-size: 12.5px;
  color: var(--lg-err-fg, var(--danger));
  background: var(--lg-err-bg, var(--el-color-danger-light-9));
  border: 1px solid var(--lg-err-rim, var(--el-color-danger-light-7));
  border-radius: 10px;
}

.sync-error-log-dialog__raw-collapse {
  margin-top: 6px;
}

.sync-error-log-dialog__raw-collapse summary {
  width: fit-content;
  margin-bottom: 8px;
  color: var(--text-secondary);
  font-size: 12.5px;
  font-weight: 600;
  cursor: pointer;
  user-select: none;
}

.sync-error-log-dialog__content {
  box-sizing: border-box;
  width: 100%;
  max-width: 100%;
  max-height: min(58vh, 520px);
  margin: 0;
  padding: 14px;
  overflow: auto;
  color: var(--lg-text-strong, var(--text));
  font-family: ui-monospace, SFMono-Regular, Consolas, "Liberation Mono", monospace;
  font-size: 12px;
  line-height: 1.6;
  font-variant-numeric: tabular-nums lining-nums;
  white-space: pre-wrap;
  overflow-wrap: anywhere;
  word-break: break-word;
  background: transparent;
  border: 1px solid var(--lg-row-border, var(--border));
  border-radius: var(--lg-radius-sm, 14px);
  -webkit-backdrop-filter: none;
  backdrop-filter: none;
}

@media (max-width: 600px) {
  .sync-error-log-dialog__raw-collapse {
  margin-top: 6px;
}

.sync-error-log-dialog__raw-collapse summary {
  width: fit-content;
  margin-bottom: 8px;
  color: var(--text-secondary);
  font-size: 12.5px;
  font-weight: 600;
  cursor: pointer;
  user-select: none;
}

.sync-error-log-dialog__content {
    max-height: 55vh;
    max-height: 55dvh;
    padding: 10px;
    font-size: 12px;
  }
}
</style>
