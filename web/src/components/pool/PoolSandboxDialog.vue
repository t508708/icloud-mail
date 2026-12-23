<template>
  <el-dialog
    append-to-body
    :model-value="modelValue"
    :title="t('poolSec.sandboxDialog.title')"
    width="min(840px, calc(100vw - 28px))"
    destroy-on-close
    class="pool-sandbox-dialog lg-dialog-surface lg-tier-3"
    @update:model-value="emit('update:modelValue', $event)"
  >
    <div class="sandbox-dialog__body lg-motion-enter lg-tabular lg-tabular-nums">
      <div class="sandbox-banner lg-crystal-subrow">
        <div class="sandbox-banner__text">
          <strong>{{ t("poolSec.sandboxDialog.bannerTitle") }}</strong>
          <p>
            {{ t("poolSec.sandboxDialog.bannerDescPrefix") }}<code>POST /api/v1/pool/sandbox/simulate</code>{{ t("poolSec.sandboxDialog.bannerDescMid") }}<code>pool_</code>{{ t("poolSec.sandboxDialog.bannerDescSuffix") }}
          </p>
        </div>
        <el-button
          v-if="hasUsableRecentKey"
          size="small"
          type="primary"
          plain
          class="lg-motion-press"
          @click="fillRecentKey"
        >
          {{ t("poolSec.sandboxDialog.fillRecentBtn") }}
        </el-button>
      </div>

      <RequestAlert
        v-if="error"
        :error="error"
        closable
        @close="error = null"
      />

      <el-form label-position="top" :disabled="running" @submit.prevent="handleRun">
        <el-form-item :label="t('poolSec.sandboxDialog.apiKeyLabel')" required>
          <el-input
            v-model="apiKey"
            type="password"
            show-password
            clearable
            autocomplete="off"
            :placeholder="t('poolSec.sandboxDialog.apiKeyPlaceholder')"
          />
        </el-form-item>

        <el-form-item :label="t('poolSec.sandboxDialog.modeLabel')">
          <el-radio-group v-model="scenario">
            <el-radio-button value="lease">
              {{ t("poolSec.sandboxDialog.modeLeaseBtn") }}
            </el-radio-button>
            <el-radio-button value="webhook">
              {{ t("poolSec.sandboxDialog.modeWebhookBtn") }}
            </el-radio-button>
          </el-radio-group>
        </el-form-item>
      </el-form>

      <p class="sandbox-mode-hint">
        <template v-if="scenario === 'lease'">
          <strong>{{ t("poolSec.sandboxDialog.leaseHintTitle") }}</strong>{{ t("poolSec.sandboxDialog.leaseHintPrefix") }}<code>{"mode":"lease"}</code>{{ t("poolSec.sandboxDialog.leaseHintMid1") }}<code>sbx_</code>{{ t("poolSec.sandboxDialog.leaseHintMid2") }}<code>849201</code>{{ t("poolSec.sandboxDialog.leaseHintSuffix") }}
        </template>
        <template v-else>
          <strong>{{ t("poolSec.sandboxDialog.webhookHintTitle") }}</strong>{{ t("poolSec.sandboxDialog.webhookHintPrefix") }}<code>{"mode":"webhook"}</code>{{ t("poolSec.sandboxDialog.webhookHintMid1") }}<code>202 Accepted</code>{{ t("poolSec.sandboxDialog.webhookHintMid2") }}<code>v1=</code>{{ t("poolSec.sandboxDialog.webhookHintMid3") }}<code>mail.otp.extracted</code>{{ t("poolSec.sandboxDialog.webhookHintSuffix") }}
        </template>
      </p>

      <div class="sandbox-panes">
        <section class="sandbox-pane" :aria-label="t('poolSec.sandboxDialog.reqPaneAria')">
          <header class="sandbox-pane__header">
            <strong>{{ t("poolSec.sandboxDialog.reqPaneTitle") }}</strong>
            <el-button link type="primary" size="small" @click="copySnippet(requestPreviewJson, t('poolSec.sandboxDialog.labelReqJson'))">
              {{ t("poolSec.sandboxDialog.copyJsonBtn") }}
            </el-button>
          </header>
          <pre class="sandbox-code">POST /api/v1/pool/sandbox/simulate
Authorization: {{ maskedAuthHeader }}
Content-Type: application/json

{{ requestPreviewJson }}</pre>
        </section>

        <section class="sandbox-pane" :aria-label="t('poolSec.sandboxDialog.resPaneAria')">
          <header class="sandbox-pane__header">
            <strong>
              {{ t("poolSec.sandboxDialog.resPaneTitle") }}
              <template v-if="result"> · HTTP {{ result.status }}</template>
            </strong>
            <div class="sandbox-pane__actions">
              <el-button
                v-if="simulatedAddress"
                link
                type="primary"
                size="small"
                @click="copySnippet(simulatedAddress, t('poolSec.sandboxDialog.labelSimAddr'))"
              >
                {{ t("poolSec.sandboxDialog.copyAddrBtn", { address: simulatedAddress }) }}
              </el-button>
              <el-button
                v-if="responsePreviewJson"
                link
                type="primary"
                size="small"
                @click="copySnippet(responsePreviewJson, t('poolSec.sandboxDialog.labelResJson'))"
              >
                {{ t("poolSec.sandboxDialog.copyResBtn") }}
              </el-button>
            </div>
          </header>
          <pre class="sandbox-code">{{
            responsePreviewJson || t("poolSec.sandboxDialog.emptyResPlaceholder")
          }}</pre>
        </section>
      </div>

      <section class="sandbox-sig-box" :aria-label="t('poolSec.sandboxDialog.sigBoxAria')">
        <div class="sandbox-sig-box__title">
          <strong>{{ t("poolSec.sandboxDialog.sigBoxTitle") }}</strong>
          <span class="sandbox-sig-box__hint">{{ t("poolSec.sandboxDialog.sigBoxHint") }}</span>
        </div>
        <pre class="sandbox-sig-formula">X-ICloudMail-Signature: v1=&lt;HEX(HMAC_SHA256(webhook_secret, X-ICloudMail-Timestamp + "." + raw_body))&gt;</pre>
        <div class="sandbox-sig-headers">
          <div v-for="entry in signatureEntries" :key="entry.key" class="sandbox-sig-item">
            <code>{{ entry.key }}</code>
            <span :class="{ 'is-echoed': entry.isEchoed }">{{ entry.display }}</span>
          </div>
        </div>
        <p class="sandbox-sig-note">
          {{ t("poolSec.sandboxDialog.sigNotePrefix") }}<code>v1=&lt;hex&gt;</code>{{ t("poolSec.sandboxDialog.sigNoteMid") }}<code>X-ICloudMail-Timestamp</code>{{ t("poolSec.sandboxDialog.sigNoteSuffix") }}
        </p>
      </section>
    </div>

    <template #footer>
      <el-button class="lg-motion-press" :disabled="running" @click="emit('update:modelValue', false)">
        {{ t("poolSec.sandboxDialog.closeBtn") }}
      </el-button>
      <el-button
        type="primary"
        class="lg-motion-press"
        :loading="running"
        @click="handleRun"
      >
        {{ t("poolSec.sandboxDialog.runBtn") }}
      </el-button>
    </template>
  </el-dialog>
</template>

<script setup>
import { computed, onBeforeUnmount, watch } from "vue";
import { ElMessage } from "element-plus";
import RequestAlert from "../RequestAlert.vue";
import { sanitizePoolApiKey } from "../../api/admin/webhookDeliveries.js";
import { usePoolSandboxController } from "../../composables/pool/usePoolWebhookAndSandbox.js";
import { copyText } from "../../utils/clipboard.js";
import { useI18n } from "../../i18n/index.js";

const props = defineProps({
  modelValue: { type: Boolean, default: false },
  recentApiKey: { type: String, default: "" },
});

const emit = defineEmits(["update:modelValue", "simulated"]);
const { t } = useI18n();

const {
  apiKey,
  scenario,
  running,
  error,
  result,
  maskedAuthHeader,
  requestPreviewJson,
  responsePreviewJson,
  applyRecentKey,
  runSimulation,
  resetSandboxSession,
  dispose,
} = usePoolSandboxController({ initialApiKey: props.recentApiKey });

const cleanRecentKey = computed(() => {
  const cleaned = sanitizePoolApiKey(props.recentApiKey);
  return cleaned.startsWith("pool_") ? cleaned : "";
});

const hasUsableRecentKey = computed(
  () => Boolean(cleanRecentKey.value && cleanRecentKey.value !== sanitizePoolApiKey(apiKey.value)),
);

const simulatedAddress = computed(() => {
  const data = result.value?.data;
  if (!data || typeof data !== "object") return "";
  return String(data.address || data.lease?.address || data.email || "").trim();
});

const canonicalWebhookHeaders = computed(() => [
  {
    key: "X-ICloudMail-Signature",
    spec: t("poolSec.sandboxDialog.specSig"),
  },
  {
    key: "X-ICloudMail-Timestamp",
    spec: t("poolSec.sandboxDialog.specTs"),
  },
  {
    key: "X-ICloudMail-Event",
    spec: "mail.otp.extracted | mail.received | webhook.ping",
  },
  {
    key: "X-ICloudMail-Delivery-ID",
    spec: t("poolSec.sandboxDialog.specDeliveryId"),
  },
]);

const signatureEntries = computed(() => {
  const headers = result.value?.signatureHeaders || {};
  const isWebhookSim = result.value?.data?.mode === "webhook";
  return canonicalWebhookHeaders.value.map((item) => {
    const echoed = String(headers[item.key] || "").trim();
    const inferred =
      !echoed && isWebhookSim && item.key === "X-ICloudMail-Event"
        ? "mail.otp.extracted"
        : "";
    const actual = echoed || inferred;
    return {
      key: item.key,
      display: actual || item.spec,
      isEchoed: Boolean(actual),
    };
  });
});

function fillRecentKey() {
  if (applyRecentKey(cleanRecentKey.value)) {
    ElMessage.success(t("poolSec.sandboxDialog.filledKeyMsg"));
  }
}

async function handleRun() {
  const res = await runSimulation();
  if (res) {
    ElMessage.success(
      scenario.value === "lease"
        ? t("poolSec.sandboxDialog.simLeaseOkMsg")
        : t("poolSec.sandboxDialog.simWebhookOkMsg"),
    );
    emit("simulated", res);
  }
}

async function copySnippet(text, label) {
  const ok = await copyText(String(text ?? ""));
  if (ok) {
    ElMessage.success(t("poolSec.sandboxDialog.copiedLabelMsg", { label }));
  } else {
    ElMessage.error(t("poolSec.sandboxDialog.copyFailMsg"));
  }
}

watch(
  () => [props.modelValue, props.recentApiKey],
  ([open, candidate]) => {
    if (!open) {
      resetSandboxSession();
      return;
    }
    applyRecentKey(candidate, { onlyIfEmpty: true });
  },
  { immediate: true },
);

onBeforeUnmount(() => {
  dispose();
});
</script>

<style scoped>
.sandbox-dialog__body {
  display: flex;
  flex-direction: column;
  gap: 14px;
  font-variant-numeric: tabular-nums lining-nums;
}
.sandbox-banner {
  display: flex;
  align-items: center;
  justify-content: space-between;
  gap: 12px;
  flex-wrap: wrap;
  padding: 12px 14px;
  border-radius: 14px;
}
.sandbox-banner__text strong {
  font-size: 13px;
  color: var(--text);
}
.sandbox-banner__text p {
  margin: 4px 0 0;
  font-size: 12px;
  line-height: 1.6;
  color: var(--text-secondary);
}
.sandbox-mode-hint {
  margin: 0;
  padding: 10px 12px;
  border-radius: 10px;
  border: 1px solid var(--border);
  background: var(--surface-subtle);
  font-size: 12px;
  line-height: 1.6;
  color: var(--text-secondary);
}
.sandbox-panes {
  display: grid;
  grid-template-columns: repeat(2, minmax(0, 1fr));
  gap: 12px;
}
.sandbox-pane {
  display: flex;
  flex-direction: column;
  gap: 8px;
  min-width: 0;
  padding: 12px;
  border-radius: 12px;
  border: 1px solid var(--border);
  background: var(--surface-subtle);
}
.sandbox-pane__header {
  display: flex;
  align-items: center;
  justify-content: space-between;
  gap: 8px;
  flex-wrap: wrap;
  font-size: 12px;
  color: var(--text);
}
.sandbox-pane__actions {
  display: flex;
  align-items: center;
  gap: 8px;
}
.sandbox-code {
  margin: 0;
  padding: 10px;
  min-height: 128px;
  max-height: 220px;
  overflow: auto;
  border-radius: 8px;
  border: 1px solid var(--border);
  background: var(--lg-text-carrier-sub-bg, var(--surface-subtle));
  color: var(--text);
  font-size: 12px;
  line-height: 1.55;
  white-space: pre-wrap;
  overflow-wrap: anywhere;
}
.sandbox-sig-box {
  padding: 12px 14px;
  border-radius: 12px;
  border: 1px solid var(--border);
  background: var(--primary-soft);
}
.sandbox-sig-box__title {
  display: flex;
  align-items: center;
  justify-content: space-between;
  gap: 8px;
  flex-wrap: wrap;
  font-size: 12px;
  color: var(--text);
}
.sandbox-sig-box__hint {
  color: var(--text-secondary);
}
.sandbox-sig-formula {
  margin: 8px 0;
  padding: 8px 10px;
  border-radius: 8px;
  background: var(--lg-text-carrier-sub-bg, var(--surface-subtle));
  border: 1px solid var(--border);
  font-size: 12px;
  overflow-x: auto;
}
.sandbox-sig-headers {
  display: grid;
  grid-template-columns: repeat(auto-fit, minmax(220px, 1fr));
  gap: 6px 12px;
  margin-top: 8px;
  font-size: 12px;
}
.sandbox-sig-item {
  display: flex;
  flex-direction: column;
  gap: 2px;
  min-width: 0;
}
.sandbox-sig-item span {
  color: var(--text-secondary);
  overflow-wrap: anywhere;
}
.sandbox-sig-item span.is-echoed {
  color: var(--text);
  font-weight: 500;
}
.sandbox-sig-note {
  margin: 8px 0 0;
  font-size: 12px;
  line-height: 1.6;
  color: var(--text-secondary);
}
@media (max-width: 720px) {
  .sandbox-panes {
    grid-template-columns: 1fr;
  }
}
</style>
