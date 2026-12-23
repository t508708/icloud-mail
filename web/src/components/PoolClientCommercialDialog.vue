<template>
  <el-dialog
    append-to-body
    :model-value="modelValue"
    :title="t('poolSec.commercialDialog.title', { project: client?.project || t('poolSec.commercialDialog.titleFallback') })"
    width="min(660px, calc(100vw - 28px))"
    class="pool-commercial-dialog lg-dialog-surface lg-tier-3 lg-crystal-panel"
    destroy-on-close
    @update:model-value="$emit('update:modelValue', $event)"
  >
    <RequestAlert v-if="error" :error="error" closable @close="error = null" />

    <el-tabs v-model="activeTab" class="pool-commercial-tabs lg-motion-enter lg-tabular lg-tabular-nums">
      <el-tab-pane :label="t('poolSec.commercialDialog.tabQuota')" name="quota">
        <el-form label-position="top" :disabled="saving">
          <div class="commercial-grid">
            <el-form-item :label="t('poolSec.commercialDialog.requestRateLabel')">
              <el-input-number v-model="form.requestRate" :min="0" :max="60000" :controls="false" style="width: 100%" />
            </el-form-item>
            <el-form-item :label="t('poolSec.commercialDialog.dailyClaimLabel')">
              <el-input-number v-model="form.dailyClaimLimit" :min="0" :max="1000000" :controls="false" style="width: 100%" />
            </el-form-item>
            <el-form-item :label="t('poolSec.commercialDialog.activeLeaseLabel')">
              <el-input-number v-model="form.activeLeaseLimit" :min="0" :max="1000000" :controls="false" style="width: 100%" />
            </el-form-item>
            <el-form-item :label="t('poolSec.commercialDialog.dailyDeliveryLabel')">
              <el-input-number v-model="form.dailyDeliveryLimit" :min="0" :max="1000000" :controls="false" style="width: 100%" />
            </el-form-item>
          </div>
          <el-form-item :label="t('poolSec.commercialDialog.expiresAtLabel')">
            <el-date-picker
              v-model="form.expiresAt"
              type="datetime"
              :placeholder="t('poolSec.commercialDialog.expiresPlaceholder')"
              clearable
              style="width: 100%"
            />
          </el-form-item>
          <p class="field-help">
            {{ t("poolSec.commercialDialog.quotaHelp") }}
          </p>
        </el-form>
      </el-tab-pane>

      <el-tab-pane :label="t('poolSec.commercialDialog.tabWebhook')" name="webhook">
        <el-form label-position="top" :disabled="saving">
          <div style="display: flex; justify-content: space-between; align-items: center; margin-bottom: 12px; gap: 8px; flex-wrap: wrap">
            <div>
              <strong>{{ t("poolSec.commercialDialog.enableWebhookTitle") }}</strong>
              <p class="field-help" style="margin: 2px 0 0">{{ t("poolSec.commercialDialog.enableWebhookHelp") }}</p>
            </div>
            <el-switch
              v-model="form.webhookEnabled"
              inline-prompt
              :active-text="t('poolSec.commercialDialog.switchOn')"
              :inactive-text="t('poolSec.commercialDialog.switchOff')"
            />
          </div>

          <el-form-item :label="t('poolSec.commercialDialog.webhookUrlLabel')" :required="form.webhookEnabled">
            <el-input
              v-model="form.webhookUrl"
              :placeholder="t('poolSec.commercialDialog.webhookUrlPlaceholder')"
              autocomplete="off"
            />
            <p class="field-help">{{ t("poolSec.commercialDialog.webhookUrlHelp") }}</p>
          </el-form-item>

          <el-form-item
            :label="
              webhookSecretConfigured
                ? t('poolSec.commercialDialog.secretConfiguredLabel')
                : t('poolSec.commercialDialog.secretLabel')
            "
          >
            <el-input
              v-model="form.webhookSecret"
              type="password"
              show-password
              :placeholder="
                webhookSecretConfigured
                  ? t('poolSec.commercialDialog.secretConfiguredPlaceholder')
                  : t('poolSec.commercialDialog.secretPlaceholder')
              "
              autocomplete="new-password"
            />
          </el-form-item>

          <div class="webhook-formula-box lg-crystal-subrow">
            <strong>{{ t("poolSec.commercialDialog.formulaTitle") }}</strong>
            <pre>X-ICloudMail-Signature = "v1=" + HEX(HMAC_SHA256(secret, timestamp + "." + raw_body))</pre>
            <small class="field-help">
              • {{ t("poolSec.commercialDialog.formulaHelpPrefix") }}<code>X-ICloudMail-Timestamp</code>{{ t("poolSec.commercialDialog.formulaHelpMid1") }}<code>mail.otp.extracted</code> / <code>mail.received</code> / <code>webhook.ping</code>{{ t("poolSec.commercialDialog.formulaHelpMid2") }}<code>X-ICloudMail-Delivery-ID</code> (<code>X-ICloudMail-Event-ID</code>){{ t("poolSec.commercialDialog.formulaHelpSuffix") }}
            </small>
          </div>

          <div style="margin-top: 12px; display: flex; justify-content: space-between; align-items: center; gap: 8px; flex-wrap: wrap">
            <div style="display: flex; gap: 8px; flex-wrap: wrap">
              <el-button
                size="small"
                type="primary"
                plain
                class="lg-motion-press"
                :disabled="!client?.id || !form.webhookUrl.trim()"
                :loading="testingWebhook"
                @click="handleTestWebhook"
              >
                {{ t("poolSec.commercialDialog.testWebhookBtn") }}
              </el-button>
              <el-button size="small" plain class="lg-motion-press" :loading="loadingDeliveries" @click="loadDeliveries">
                {{ t("poolSec.commercialDialog.refreshDeliveriesBtn") }}
              </el-button>
            </div>
          </div>

          <el-table
            v-if="deliveries.length > 0"
            :data="deliveries"
            size="small"
            border
            class="pool-webhook-table lg-tabular lg-tabular-nums"
            row-class-name="lg-table-row-solid"
            style="width: 100%; margin-top: 10px"
          >
            <el-table-column prop="eventType" :label="t('poolSec.commercialDialog.colEvent')" width="130" />
            <el-table-column :label="t('poolSec.commercialDialog.colStatus')" width="105">
              <template #default="{ row }">
                <el-tag
                  :type="row.status === 'delivered' ? 'success' : row.status === 'failed' ? 'danger' : row.status === 'canceled' ? 'info' : 'warning'"
                  size="small"
                >
                  {{
                    row.status === "delivered"
                      ? t("poolSec.commercialDialog.statusDelivered")
                      : row.status === "failed"
                        ? t("poolSec.commercialDialog.statusFailed")
                        : row.status === "canceled"
                          ? t("poolSec.commercialDialog.statusCanceled")
                          : t("poolSec.commercialDialog.statusRetrying")
                  }}
                </el-tag>
              </template>
            </el-table-column>
            <el-table-column :label="t('poolSec.commercialDialog.colHttpAttempts')" width="105">
              <template #default="{ row }">{{ row.httpStatus || "-" }} / {{ row.attempts }}</template>
            </el-table-column>
            <el-table-column :label="t('poolSec.commercialDialog.colTimeError')" min-width="180">
              <template #default="{ row }">
                <div>{{ formatTime(row.deliveredAt || row.createdAt, { seconds: true }) }}</div>
                <small v-if="row.lastError" class="field-help">{{ row.lastError }}</small>
              </template>
            </el-table-column>
          </el-table>
        </el-form>
      </el-tab-pane>
    </el-tabs>

    <template #footer>
      <el-button class="lg-motion-press" :disabled="saving" @click="$emit('update:modelValue', false)">
        {{ t("poolSec.commercialDialog.cancel") }}
      </el-button>
      <el-button type="primary" class="lg-motion-press" :loading="saving" @click="savePolicy">
        {{ t("poolSec.commercialDialog.save") }}
      </el-button>
    </template>
  </el-dialog>
</template>

<script setup>
import { reactive, ref, watch } from "vue";
import { ElMessage } from "element-plus";
import RequestAlert from "./RequestAlert.vue";
import { formatTime } from "../utils/format.js";
import { useI18n } from "../i18n/index.js";
import {
  listPoolClientWebhookDeliveries,
  normalizePoolClientCommercial,
  testPoolClientWebhook,
  updatePoolClientPolicy,
} from "../api/admin.js";

const props = defineProps({
  modelValue: { type: Boolean, default: false },
  client: { type: Object, default: null },
  csrfToken: { type: String, default: "" },
});

const emit = defineEmits(["update:modelValue", "saved"]);
const { t } = useI18n();

const activeTab = ref("quota");
const saving = ref(false);
const testingWebhook = ref(false);
const loadingDeliveries = ref(false);
const error = ref(null);
const deliveries = ref([]);
const webhookSecretConfigured = ref(false);
let dialogSessionSeq = 0;
let deliveryReqSeq = 0;

const form = reactive({
  requestRate: 0,
  dailyClaimLimit: 0,
  activeLeaseLimit: 0,
  dailyDeliveryLimit: 0,
  expiresAt: null,
  webhookEnabled: false,
  webhookUrl: "",
  webhookSecret: "",
});

function parseExpiresDate(rawVal) {
  if (!rawVal) return null;
  const parsed = rawVal instanceof Date ? rawVal : new Date(rawVal);
  return Number.isNaN(parsed.getTime()) ? null : parsed;
}

function formatExpiresISO(val) {
  if (!val) return null;
  const parsed = val instanceof Date ? val : new Date(val);
  if (Number.isNaN(parsed.getTime())) return null;
  return parsed.toISOString();
}

function syncFromClient(raw) {
  const c = normalizePoolClientCommercial(raw || {});
  form.requestRate = c.requestRate;
  form.dailyClaimLimit = c.dailyClaimLimit;
  form.activeLeaseLimit = c.activeLeaseLimit;
  form.dailyDeliveryLimit = c.dailyDeliveryLimit;
  form.expiresAt = parseExpiresDate(c.expiresAt);
  form.webhookEnabled = c.webhookEnabled;
  form.webhookUrl = c.webhookUrl;
  form.webhookSecret = "";
  webhookSecretConfigured.value = c.webhookSecretConfigured;
  deliveries.value = [];
  error.value = null;
}

function isCurrentDialogSession(seq, targetId) {
  return seq === dialogSessionSeq && props.modelValue && props.client?.id === targetId;
}

async function loadDeliveries() {
  const targetId = props.client?.id;
  if (!targetId) return;
  const sessionSeq = dialogSessionSeq;
  const seq = ++deliveryReqSeq;
  loadingDeliveries.value = true;
  try {
    const items = await listPoolClientWebhookDeliveries(targetId, { limit: 10 });
    if (seq === deliveryReqSeq && isCurrentDialogSession(sessionSeq, targetId)) {
      deliveries.value = items;
    }
  } catch {
    if (seq === deliveryReqSeq && isCurrentDialogSession(sessionSeq, targetId)) {
      deliveries.value = [];
    }
  } finally {
    if (seq === deliveryReqSeq && isCurrentDialogSession(sessionSeq, targetId)) {
      loadingDeliveries.value = false;
    }
  }
}

async function savePolicy() {
  const targetId = props.client?.id;
  if (!targetId || saving.value) return;
  if (form.webhookEnabled && !form.webhookUrl.trim()) {
    error.value = new Error(t("poolSec.commercialDialog.urlRequiredErr"));
    activeTab.value = "webhook";
    return;
  }
  const sessionSeq = dialogSessionSeq;
  saving.value = true;
  error.value = null;
  try {
    const payload = {
      request_rate: Number(form.requestRate) || 0,
      daily_claim_limit: Number(form.dailyClaimLimit) || 0,
      active_lease_limit: Number(form.activeLeaseLimit) || 0,
      daily_delivery_limit: Number(form.dailyDeliveryLimit) || 0,
      expires_at: formatExpiresISO(form.expiresAt),
      webhook_enabled: Boolean(form.webhookEnabled),
      webhook_url: form.webhookUrl.trim(),
    };
    if (form.webhookSecret.trim()) {
      payload.webhook_secret = form.webhookSecret.trim();
    }
    const updated = await updatePoolClientPolicy(targetId, payload, props.csrfToken);
    emit("saved", updated);
    if (isCurrentDialogSession(sessionSeq, targetId)) {
      form.webhookSecret = "";
      ElMessage.success(t("poolSec.commercialDialog.savedMsg"));
      emit("update:modelValue", false);
    }
  } catch (e) {
    if (isCurrentDialogSession(sessionSeq, targetId)) {
      error.value = e;
    }
  } finally {
    if (isCurrentDialogSession(sessionSeq, targetId)) {
      saving.value = false;
    }
  }
}

async function handleTestWebhook() {
  const targetId = props.client?.id;
  if (!targetId || testingWebhook.value) return;
  const sessionSeq = dialogSessionSeq;
  testingWebhook.value = true;
  error.value = null;
  try {
    await testPoolClientWebhook(targetId, props.csrfToken);
    if (isCurrentDialogSession(sessionSeq, targetId)) {
      ElMessage.success(t("poolSec.commercialDialog.testQueuedMsg"));
      await loadDeliveries();
    }
  } catch (e) {
    if (isCurrentDialogSession(sessionSeq, targetId)) {
      error.value = e;
    }
  } finally {
    if (isCurrentDialogSession(sessionSeq, targetId)) {
      testingWebhook.value = false;
    }
  }
}

watch(
  () => [props.modelValue, props.client?.id],
  ([open]) => {
    dialogSessionSeq++;
    deliveryReqSeq++;
    saving.value = false;
    testingWebhook.value = false;
    loadingDeliveries.value = false;
    if (open && props.client) {
      syncFromClient(props.client);
      if (props.client.webhook_url || props.client.webhookUrl) {
        void loadDeliveries();
      }
    }
  },
  { immediate: true },
);
</script>

<style scoped>
.pool-commercial-tabs,
.pool-webhook-table {
  font-variant-numeric: tabular-nums lining-nums;
}
.commercial-grid {
  display: grid;
  grid-template-columns: repeat(auto-fit, minmax(220px, 1fr));
  gap: 12px;
  font-variant-numeric: tabular-nums lining-nums;
}
.webhook-formula-box {
  border: 1px dashed var(--lg-row-border, var(--el-border-color));
  border-radius: var(--lg-inner-radius-3, 16px);
  padding: 12px 14px;
  font-size: 12px;
  line-height: 18px;
  -webkit-backdrop-filter: none;
  backdrop-filter: none;
}
.webhook-formula-box pre {
  margin: 6px 0;
  font-size: 12px;
  line-height: 18px;
  font-family: ui-monospace, SFMono-Regular, Menlo, monospace;
  overflow-x: auto;
}
:deep(.pool-webhook-table .el-table__row),
:deep(.pool-webhook-table .el-table__cell) {
  -webkit-backdrop-filter: none !important;
  backdrop-filter: none !important;
}
</style>
