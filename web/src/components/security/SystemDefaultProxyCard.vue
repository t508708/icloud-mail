<template>
  <section class="sdp-card lg-crystal-panel lg-conic-rim lg-surface" aria-labelledby="sdp-title">
    <div class="sdp-head">
      <div class="sdp-head__title-wrap">
        <h3 id="sdp-title" class="sdp-title">{{ t("securitySec.antiBan.defaultProxy.title") }}</h3>
        <el-tag :type="sourceTagType" size="small" disable-transitions>
          {{ sourceTagLabel }}
        </el-tag>
        <span v-if="state.revision > 0" class="sdp-meta lg-tabular">
          {{ t("securitySec.antiBan.defaultProxy.revisionMeta", { rev: state.revision, time: formatTime(state.updated_at) || "—" }) }}
        </span>
      </div>
      <el-button size="small" plain :loading="loading" @click="load">
        {{ t("securitySec.antiBan.defaultProxy.refreshBtn") }}
      </el-button>
    </div>

    <p class="field-help">{{ t("securitySec.antiBan.defaultProxy.subtitle") }}</p>
    <p v-if="!canManage" class="field-help">{{ t("securitySec.antiBan.defaultProxy.readonlyHint") }}</p>

    <RequestAlert v-if="error" :error="error" closable @close="error = null" />

    <div class="sdp-priority lg-crystal-subrow">
      <div class="sdp-priority__chain">
        <span class="sdp-priority__label">{{ t("securitySec.antiBan.defaultProxy.priorityLabel") }}</span>
        <span class="sdp-step">{{ t("securitySec.antiBan.defaultProxy.prioAccount") }}</span>
        <span class="sdp-arrow" aria-hidden="true">→</span>
        <span class="sdp-step" :class="{ 'is-active': state.effective_source === 'admin' }">
          {{ t("securitySec.antiBan.defaultProxy.prioAdmin") }}
        </span>
        <span class="sdp-arrow" aria-hidden="true">→</span>
        <span class="sdp-step" :class="{ 'is-active': state.effective_source === 'env' }">
          {{ t("securitySec.antiBan.defaultProxy.prioEnv") }}
        </span>
        <span class="sdp-arrow" aria-hidden="true">→</span>
        <span class="sdp-step" :class="{ 'is-active': state.effective_source === 'direct' }">
          {{ t("securitySec.antiBan.defaultProxy.prioDirect") }}
        </span>
      </div>
      <div class="sdp-summaries lg-tabular">
        <div class="sdp-summary-item">
          <small>{{ t("securitySec.antiBan.defaultProxy.effectiveSummary") }}</small>
          <strong>{{ state.effective_summary || t("securitySec.antiBan.defaultProxy.summaryNone") }}</strong>
        </div>
        <div class="sdp-summary-item">
          <small>{{ t("securitySec.antiBan.defaultProxy.envSummary") }}</small>
          <strong>{{ state.env_summary || t("securitySec.antiBan.defaultProxy.summaryNone") }}</strong>
        </div>
      </div>
    </div>

    <el-form label-position="top" :disabled="!canManage || saving || testing" class="sdp-form">
      <div class="sdp-switch-row lg-crystal-subrow sdp-span-full">
        <div>
          <strong>{{ t("securitySec.antiBan.defaultProxy.enabledLabel") }}</strong>
          <small class="field-help">{{ t("securitySec.antiBan.defaultProxy.enabledHint") }}</small>
        </div>
        <el-switch v-model="form.enabled" />
      </div>

      <el-form-item :label="t('securitySec.antiBan.defaultProxy.endpointLabel')" class="sdp-field">
        <el-input
          v-model="form.endpoint"
          type="password"
          show-password
          autocomplete="new-password"
          :placeholder="t('securitySec.antiBan.defaultProxy.endpointPlaceholder')"
        />
        <div v-if="state.configured" class="sdp-saved-hint">
          <span>{{ t("securitySec.antiBan.defaultProxy.endpointSavedHint", { masked: state.endpoint_masked || "***" }) }}</span>
          <el-tag v-if="state.endpoint_has_auth" size="small" type="info" disable-transitions>
            {{ t("securitySec.antiBan.defaultProxy.endpointAuthTag") }}
          </el-tag>
        </div>
      </el-form-item>

      <el-form-item :label="t('securitySec.antiBan.defaultProxy.upstreamLabel')" class="sdp-field">
        <el-input
          v-model="form.upstream"
          type="password"
          show-password
          autocomplete="new-password"
          :disabled="!canManage || saving || testing || form.clear_upstream"
          :placeholder="t('securitySec.antiBan.defaultProxy.upstreamPlaceholder')"
        />
        <div class="sdp-upstream-meta">
          <el-checkbox v-model="form.clear_upstream" @change="onClearUpstreamChange">
            {{ t("securitySec.antiBan.defaultProxy.clearUpstreamLabel") }}
          </el-checkbox>
          <span v-if="state.upstream_configured" class="sdp-saved-hint">
            <span>{{ t("securitySec.antiBan.defaultProxy.upstreamSavedHint", { masked: state.upstream_masked || "***" }) }}</span>
            <el-tag v-if="state.upstream_has_auth" size="small" type="info" disable-transitions>
              {{ t("securitySec.antiBan.defaultProxy.endpointAuthTag") }}
            </el-tag>
          </span>
        </div>
      </el-form-item>
    </el-form>

    <div class="sdp-actions">
      <el-button type="primary" :disabled="!canManage" :loading="saving" @click="handleSave">
        {{ t("securitySec.antiBan.defaultProxy.saveBtn") }}
      </el-button>
      <el-button plain :disabled="!canManage" :loading="testing" @click="handleTest">
        {{ t("securitySec.antiBan.defaultProxy.testBtn") }}
      </el-button>
      <el-button
        type="danger"
        plain
        class="sdp-clear-btn"
        :disabled="!canManage || saving || testing || (!state.configured && !state.enabled)"
        @click="handleClearAll"
      >
        {{ t("securitySec.antiBan.defaultProxy.clearAllBtn") }}
      </el-button>
    </div>

    <div v-if="probeResult" class="sdp-result lg-crystal-subrow lg-tabular">
      <div class="sdp-result__head">
        <strong>{{ t("securitySec.antiBan.defaultProxy.resultTitle") }}</strong>
        <span v-if="probeResult.tested_endpoint_masked" class="sdp-meta">{{ probeResult.tested_endpoint_masked }}</span>
      </div>
      <div class="sdp-result__grid">
        <div class="sdp-metric">
          <small>{{ t("securitySec.antiBan.defaultProxy.resultICloud") }}</small>
          <div class="sdp-metric__val">
            <el-tag :type="probeResult.ok ? 'success' : 'danger'" size="small" disable-transitions>
              {{ probeResult.ok ? t("securitySec.antiBan.defaultProxy.resultOk") : t("securitySec.antiBan.defaultProxy.resultFail") }}
            </el-tag>
            <span>HTTP {{ probeResult.status_code || "—" }} · {{ probeResult.duration_ms ?? "—" }} ms</span>
          </div>
        </div>
        <div class="sdp-metric">
          <small>{{ t("securitySec.antiBan.defaultProxy.resultGSA") }}</small>
          <div class="sdp-metric__val">
            <el-tag :type="probeResult.gsa_reachable ? 'success' : 'warning'" size="small" disable-transitions>
              {{ probeResult.gsa_reachable ? t("securitySec.antiBan.defaultProxy.resultOk") : t("securitySec.antiBan.defaultProxy.resultFail") }}
            </el-tag>
            <span v-if="probeResult.gsa_reachable">HTTP {{ probeResult.gsa_status_code || "—" }} · {{ probeResult.gsa_duration_ms ?? "—" }} ms</span>
            <span v-else>{{ probeResult.gsa_error || "—" }}</span>
          </div>
        </div>
        <template v-if="probeResult.egress_profile">
          <div class="sdp-metric">
            <small>{{ t("securitySec.antiBan.defaultProxy.resultExitIp") }}</small>
            <div class="sdp-metric__val">
              <strong>{{ probeResult.egress_profile.exit_ip || "—" }}</strong>
            </div>
          </div>
          <div class="sdp-metric">
            <small>{{ t("securitySec.antiBan.defaultProxy.resultLocation") }}</small>
            <div class="sdp-metric__val">
              <span>{{ formatLocation(probeResult.egress_profile) }}</span>
            </div>
          </div>
          <div class="sdp-metric">
            <small>{{ t("securitySec.antiBan.defaultProxy.resultAsn") }}</small>
            <div class="sdp-metric__val">
              <span>{{ [probeResult.egress_profile.asn, probeResult.egress_profile.as_org].filter(Boolean).join(" ") || "—" }}</span>
            </div>
          </div>
          <div class="sdp-metric">
            <small>{{ t("securitySec.antiBan.defaultProxy.resultIpType") }}</small>
            <div class="sdp-metric__val">
              <el-tag :type="ipTypeTag(probeResult.egress_profile.ip_type)" size="small" disable-transitions>
                {{ probeResult.egress_profile.ip_type || "unknown" }}
              </el-tag>
            </div>
          </div>
        </template>
      </div>
    </div>

    <div class="sdp-footnote">
      <span>{{ t("securitySec.antiBan.defaultProxy.runtimeHint") }}</span>
      <span v-if="state.anisette_env_only"> {{ t("securitySec.antiBan.defaultProxy.runtimeHintLegacyAnisette") }}</span>
    </div>
  </section>
</template>

<script setup>
import { ElMessage, ElMessageBox } from "element-plus";
import { computed, onMounted, reactive, ref } from "vue";

import { getSystemDefaultProxy, testSystemDefaultProxy, updateSystemDefaultProxy } from "../../api/admin.js";
import RequestAlert from "../RequestAlert.vue";
import { useI18n as _useI18n } from "../../i18n/index.js";
import { useAuth } from "../../stores/auth.js";
import { formatTime } from "../../utils/format.js";

const props = defineProps({
  canManage: {
    type: Boolean,
    default: false,
  },
});

const emit = defineEmits(["updated"]);

const _i18n = typeof _useI18n === "function" ? _useI18n() : null;
const t = _i18n ? _i18n.t : (k) => k;
const auth = useAuth();

const loading = ref(false);
const saving = ref(false);
const testing = ref(false);
const error = ref(null);
const probeResult = ref(null);

const state = reactive({
  enabled: false,
  configured: false,
  upstream_configured: false,
  endpoint_masked: "",
  endpoint_has_auth: false,
  upstream_masked: "",
  upstream_has_auth: false,
  effective_source: "direct",
  effective_summary: "",
  env_configured: false,
  env_summary: "",
  revision: 0,
  updated_by: "",
  updated_at: "",
  sidecar_synced: true,
  anisette_env_only: false,
});

const form = reactive({
  enabled: false,
  endpoint: "",
  upstream: "",
  clear_upstream: false,
});

const sourceTagType = computed(() => {
  if (state.effective_source === "admin") return "success";
  if (state.effective_source === "env") return "primary";
  return "info";
});

const sourceTagLabel = computed(() => {
  if (state.effective_source === "admin") return t("securitySec.antiBan.defaultProxy.sourceAdmin");
  if (state.effective_source === "env") return t("securitySec.antiBan.defaultProxy.sourceEnv");
  return t("securitySec.antiBan.defaultProxy.sourceDirect");
});

function applyServerState(data) {
  state.enabled = Boolean(data?.enabled);
  state.configured = Boolean(data?.configured);
  state.upstream_configured = Boolean(data?.upstream_configured);
  state.endpoint_masked = String(data?.endpoint_masked || "");
  state.endpoint_has_auth = Boolean(data?.endpoint_has_auth);
  state.upstream_masked = String(data?.upstream_masked || "");
  state.upstream_has_auth = Boolean(data?.upstream_has_auth);
  state.effective_source = String(data?.effective_source || "direct");
  state.effective_summary = String(data?.effective_summary || "");
  state.env_configured = Boolean(data?.env_configured);
  state.env_summary = String(data?.env_summary || "");
  state.revision = Number(data?.revision || 0);
  state.updated_by = String(data?.updated_by || "");
  state.updated_at = String(data?.updated_at || "");
  state.sidecar_synced = data?.sidecar_synced !== false;
  state.anisette_env_only = data?.anisette_env_only === true;
  form.enabled = state.enabled;
}

function onClearUpstreamChange(checked) {
  if (checked) {
    form.upstream = "";
  }
}

function formatLocation(profile) {
  const geo = [profile?.country_code, profile?.region_name, profile?.city].filter(Boolean).join(" / ");
  const tz = profile?.timezone || "";
  if (geo && tz) return `${geo} (${tz})`;
  return geo || tz || "—";
}

function ipTypeTag(ipType) {
  const value = String(ipType || "").toLowerCase();
  if (value === "residential" || value === "isp") return "success";
  if (value === "datacenter" || value === "hosting") return "danger";
  return "info";
}

async function load() {
  loading.value = true;
  error.value = null;
  try {
    const data = await getSystemDefaultProxy({ bypassCache: true });
    applyServerState(data);
  } catch (err) {
    error.value = err;
  } finally {
    loading.value = false;
  }
}

async function handleSave() {
  if (!props.canManage) return;
  if (form.clear_upstream && form.upstream.trim()) {
    ElMessage.warning(t("securitySec.antiBan.defaultProxy.upstreamConflictMsg"));
    return;
  }
  if (form.enabled && !form.endpoint.trim() && !state.configured) {
    ElMessage.warning(t("securitySec.antiBan.defaultProxy.endpointRequiredMsg"));
    return;
  }
  saving.value = true;
  error.value = null;
  try {
    const data = await updateSystemDefaultProxy(
      {
        enabled: form.enabled,
        endpoint: form.endpoint.trim(),
        upstream: form.clear_upstream ? "" : form.upstream.trim(),
        clear_upstream: form.clear_upstream,
      },
      auth.state.csrfToken,
    );
    applyServerState(data);
    form.endpoint = "";
    form.upstream = "";
    form.clear_upstream = false;
    ElMessage.success(t("securitySec.antiBan.defaultProxy.savedToast"));
    emit("updated", data);
  } catch (err) {
    error.value = err;
  } finally {
    saving.value = false;
  }
}

async function handleTest() {
  if (!props.canManage) return;
  if (form.clear_upstream && form.upstream.trim()) {
    ElMessage.warning(t("securitySec.antiBan.defaultProxy.upstreamConflictMsg"));
    return;
  }
  testing.value = true;
  error.value = null;
  try {
    const hasDraft = Boolean(form.endpoint.trim() || form.upstream.trim() || form.clear_upstream);
    const data = await testSystemDefaultProxy(
      {
        enabled: form.enabled,
        endpoint: form.endpoint.trim(),
        upstream: form.clear_upstream ? "" : form.upstream.trim(),
        clear_upstream: form.clear_upstream,
        use_current_effective: !hasDraft && !state.configured && Boolean(state.effective_summary),
      },
      auth.state.csrfToken,
    );
    probeResult.value = data;
    ElMessage.success(t("securitySec.antiBan.defaultProxy.testOkToast"));
  } catch (err) {
    error.value = err;
  } finally {
    testing.value = false;
  }
}

async function handleClearAll() {
  if (!props.canManage) return;
  try {
    await ElMessageBox.confirm(
      t("securitySec.antiBan.defaultProxy.clearConfirmMsg"),
      t("securitySec.antiBan.defaultProxy.clearConfirmTitle"),
      {
        type: "warning",
        confirmButtonText: t("securitySec.antiBan.defaultProxy.clearConfirmOk"),
        cancelButtonText: t("securitySec.antiBan.defaultProxy.clearConfirmCancel"),
      },
    );
  } catch {
    return;
  }
  saving.value = true;
  error.value = null;
  try {
    const data = await updateSystemDefaultProxy({ clear_all: true }, auth.state.csrfToken);
    applyServerState(data);
    form.endpoint = "";
    form.upstream = "";
    form.clear_upstream = false;
    probeResult.value = null;
    ElMessage.success(t("securitySec.antiBan.defaultProxy.clearedToast"));
    emit("updated", data);
  } catch (err) {
    error.value = err;
  } finally {
    saving.value = false;
  }
}

onMounted(load);
</script>

<style scoped>
.sdp-card {
  border-radius: 16px;
  padding: 16px 18px;
  display: flex;
  flex-direction: column;
  gap: 12px;
  border: 1px solid var(--lg-rim-mid-2, var(--glass-border));
  min-width: 0;
}
.sdp-head {
  display: flex;
  align-items: center;
  justify-content: space-between;
  flex-wrap: wrap;
  gap: 8px 12px;
}
.sdp-head__title-wrap {
  display: flex;
  align-items: center;
  flex-wrap: wrap;
  gap: 8px 10px;
  min-width: 0;
}
.sdp-title {
  margin: 0;
  font-size: 15px;
  font-weight: 700;
  color: var(--lg-text-strong, var(--text));
}
.sdp-meta {
  font-size: 12px;
  color: var(--lg-text-subtle, var(--text-secondary));
}
.sdp-priority {
  display: flex;
  flex-direction: column;
  gap: 10px;
  padding: 10px 12px;
  border-radius: 12px;
  border: 1px solid var(--lg-page-card-rim, var(--border));
}
.sdp-priority__chain {
  display: flex;
  align-items: center;
  flex-wrap: wrap;
  gap: 6px;
  font-size: 12.5px;
}
.sdp-priority__label {
  color: var(--lg-text-subtle, var(--text-secondary));
}
.sdp-step {
  padding: 2px 8px;
  border-radius: 999px;
  border: 1px solid var(--lg-page-card-rim, var(--border));
  color: var(--lg-text-body, var(--text-secondary));
  font-size: 12px;
}
.sdp-step.is-active {
  color: var(--primary, #0071e3);
  border-color: color-mix(in srgb, var(--primary, #0071e3) 48%, transparent);
  background: color-mix(in srgb, var(--primary, #0071e3) 12%, transparent);
  font-weight: 600;
}
:global(html:is(.dark, [data-theme="dark"]) .sdp-step.is-active) {
  color: #7cc0ff;
  border-color: rgba(124, 192, 255, 0.45);
  background: rgba(10, 132, 255, 0.22);
}
.sdp-arrow {
  color: var(--lg-text-subtle, var(--text-secondary));
}
.sdp-summaries {
  display: grid;
  grid-template-columns: repeat(2, minmax(0, 1fr));
  gap: 8px 12px;
}
.sdp-summary-item {
  display: flex;
  flex-direction: column;
  gap: 2px;
  min-width: 0;
}
.sdp-summary-item small {
  font-size: 11.5px;
  color: var(--lg-text-subtle, var(--text-secondary));
}
.sdp-summary-item strong {
  font-size: 12.5px;
  color: var(--lg-text-strong, var(--text));
  word-break: break-all;
}
.sdp-form {
  display: grid;
  grid-template-columns: repeat(2, minmax(0, 1fr));
  gap: 12px 14px;
}
.sdp-span-full {
  grid-column: 1 / -1;
}
.sdp-switch-row {
  display: flex;
  align-items: center;
  justify-content: space-between;
  flex-wrap: wrap;
  gap: 8px 12px;
  padding: 10px 12px;
  border-radius: 12px;
  border: 1px solid var(--lg-page-card-rim, var(--border));
}
.sdp-switch-row strong {
  display: block;
  font-size: 13px;
  color: var(--lg-text-strong, var(--text));
}
.sdp-field {
  margin-bottom: 0;
  min-width: 0;
}
.sdp-saved-hint {
  display: inline-flex;
  align-items: center;
  flex-wrap: wrap;
  gap: 6px;
  margin-top: 4px;
  font-size: 12px;
  color: var(--lg-text-subtle, var(--text-secondary));
  word-break: break-all;
}
.sdp-upstream-meta {
  display: flex;
  flex-direction: column;
  gap: 2px;
  margin-top: 4px;
}
.sdp-actions {
  display: flex;
  align-items: center;
  flex-wrap: wrap;
  gap: 8px 10px;
}
.sdp-result {
  display: flex;
  flex-direction: column;
  gap: 10px;
  padding: 10px 12px;
  border-radius: 12px;
  border: 1px solid var(--lg-page-card-rim, var(--border));
}
.sdp-result__head {
  display: flex;
  align-items: center;
  justify-content: space-between;
  flex-wrap: wrap;
  gap: 6px 10px;
  font-size: 12.5px;
  color: var(--lg-text-strong, var(--text));
}
.sdp-result__grid {
  display: grid;
  grid-template-columns: repeat(2, minmax(0, 1fr));
  gap: 8px 12px;
}
.sdp-metric {
  display: flex;
  flex-direction: column;
  gap: 4px;
  min-width: 0;
}
.sdp-metric small {
  font-size: 11.5px;
  color: var(--lg-text-subtle, var(--text-secondary));
}
.sdp-metric__val {
  display: flex;
  align-items: center;
  flex-wrap: wrap;
  gap: 6px;
  font-size: 12.5px;
  color: var(--lg-text-body, var(--text));
  word-break: break-all;
}
.sdp-footnote {
  font-size: 12px;
  line-height: 1.5;
  color: var(--lg-text-subtle, var(--text-secondary));
  padding-top: 4px;
  border-top: 1px solid var(--lg-page-card-rim, var(--border));
}
@media (max-width: 760px) {
  .sdp-form,
  .sdp-summaries,
  .sdp-result__grid {
    grid-template-columns: 1fr;
  }
}

@media (max-width: 640px) {
  .sdp-priority__chain {
    display: grid;
    grid-template-columns: repeat(2, minmax(0, 1fr));
    align-items: stretch;
    gap: 6px;
    counter-reset: sdp-prio;
  }
  .sdp-priority__label {
    grid-column: 1 / -1;
  }
  .sdp-arrow {
    display: none;
  }
  .sdp-step {
    counter-increment: sdp-prio;
    display: inline-flex;
    align-items: center;
    gap: 4px;
    min-width: 0;
    padding: 4px 8px;
  }
  .sdp-step::before {
    content: counter(sdp-prio) ".";
    font-weight: 700;
    opacity: 0.72;
    flex: 0 0 auto;
  }
}
</style>

<style>
.sdp-card .sdp-clear-btn.is-disabled,
.sdp-card .sdp-clear-btn.is-disabled:hover {
  color: #7f4448 !important;
  border-color: rgba(185, 28, 28, 0.28) !important;
  background: rgba(254, 226, 226, 0.34) !important;
  opacity: 0.82 !important;
}

html:is(.dark, [data-theme="dark"]) .sdp-card .sdp-clear-btn.is-disabled,
html:is(.dark, [data-theme="dark"]) .sdp-card .sdp-clear-btn.is-disabled:hover {
  color: #e2a4aa !important;
  border-color: rgba(255, 151, 157, 0.34) !important;
  background: rgba(127, 29, 29, 0.26) !important;
  opacity: 0.84 !important;
}
</style>
