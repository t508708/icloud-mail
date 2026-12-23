<template>
  <div class="aps-cert-device-stack">
    <section class="aps-cert-section lg-surface lg-surface--card lg-crystal-panel lg-conic-rim">
      <details class="aps-cert-fold" :open="defaultExpanded">
        <summary class="aps-cert-summary">
          <div class="aps-cert-summary__main">
            <span class="aps-cert-kicker">{{ tt("推送证书与凭据", "Push Certificate & Identity") }}</span>
            <div class="aps-cert-summary__title-row">
              <h4 class="aps-cert-summary__title">
                {{ status?.configured ? tt("推送证书已准备就绪", "Push Certificate Ready") : tt("一键准备或手动导入推送证书", "Auto-Provision or Import Push Certificate") }}
              </h4>
              <span class="aps-cert-pill" :class="certBadgeTone">{{ certBadgeText }}</span>
            </div>
            <p class="aps-cert-summary__desc">
              {{ status?.configured ? tt("有效期至 {date} · 展开可重签、导入或复制摘要", "Valid until {date} · Expand to re-provision, import, or copy summary", { date: certExpiryText }) : tt("开启实时接收前需先准备客户端推送证书。", "A client push certificate is required before enabling live prompts.") }}
            </p>
          </div>
          <span class="aps-cert-summary__chevron" aria-hidden="true">▾</span>
        </summary>

        <div class="aps-cert-body">
          <APSVirtualDeviceSelector
            ref="deviceSelectorRef"
            :account-id="accountId"
            :csrf-token="csrfToken"
            :status="status"
            :disabled="busy"
            @busy-change="selectorBusy = $event"
            @status-patched="emit('status-patched', $event)"
            @error="emit('error', $event)"
          />

          <div v-if="status?.configured" class="aps-cert-meta-grid">
            <div class="aps-cert-meta-item lg-crystal-subrow">
              <span class="aps-cert-meta-label">{{ tt("证书主题", "Certificate Subject") }}</span>
              <code class="aps-cert-meta-value">{{ status.certSubject || "Apple Push Client" }}</code>
            </div>
            <div class="aps-cert-meta-item lg-crystal-subrow">
              <span class="aps-cert-meta-label">{{ tt("证书有效期至", "Valid Until") }}</span>
              <strong class="aps-cert-meta-value">{{ certExpiryText }}</strong>
            </div>
            <div class="aps-cert-meta-item lg-crystal-subrow">
              <span class="aps-cert-meta-label">{{ tt("推送令牌摘要", "Push Token Digest") }}</span>
              <code class="aps-cert-meta-value">{{ status.pushTokenFingerprint || tt("待连接后下发", "Issued on connect") }}</code>
            </div>
          </div>

          <div class="aps-cert-actions">
            <el-button v-if="status?.sidecarConfigured" :type="status?.configured ? 'default' : 'primary'" :plain="Boolean(status?.configured)" size="small" :loading="provisionLoading" :disabled="busy" @click="runProvision">
              {{ status?.configured ? tt("重新准备推送证书", "Re-provision Push Certificate") : tt("一键准备推送证书", "Auto-Provision Push Certificate") }}
            </el-button>
            <el-button size="small" plain :disabled="busy" @click="openImportDialog">{{ tt("手动导入 PEM 证书", "Import PEM Certificate") }}</el-button>
            <el-button v-if="status?.configured" size="small" plain :disabled="busy" @click="exportCredentialSummary">{{ tt("复制凭证摘要", "Copy Summary") }}</el-button>
            <el-button v-if="status?.configured" size="small" type="danger" plain :loading="deleteLoading" :disabled="busy" @click="runDeleteCredential">{{ tt("清除已保存凭据", "Clear Saved Credentials") }}</el-button>
          </div>
        </div>
      </details>
    </section>

    <section class="aps-devices-card lg-surface lg-surface--card lg-crystal-panel lg-conic-rim">
      <div class="td-section-head">
        <div>
          <span class="aps-cert-kicker td-kicker">{{ tt("已关联设备", "Linked Devices") }}</span>
          <h4 class="aps-devices-title">
            {{ tt("我的 Apple 受信任设备", "Apple Trusted Devices") }}
            <span v-if="displayedDevices.length" class="aps-count-pill">{{ displayedDevices.length }}</span>
          </h4>
        </div>

        <div class="aps-cert-actions">
          <span v-if="devicesSyncedAt" class="aps-muted-note">{{ tt("上次同步 {time}", "Synced {time}", { time: formatTime(devicesSyncedAt, { seconds: true }) }) }}</span>
          <el-tag v-if="devicesLoaded" :type="currentDeviceVisible ? 'success' : 'warning'" size="small" effect="plain">
            {{ currentDeviceVisible ? tt("本机虚拟 Mac 已在列表中可见", "Virtual Mac visible in trusted list") : tt("本机尚未匹配到列表，可重新登记", "Virtual Mac not matched yet; re-register below") }}
          </el-tag>
          <el-button v-if="!nativeAuthenticated" size="small" type="primary" :disabled="busy" @click="emit('request-native-login')">
            {{ tt("原生设备登录以同步列表", "Sign In to Sync Devices") }}
          </el-button>
          <el-button v-else size="small" plain :icon="Refresh" :loading="devicesLoading" :disabled="busy || !nativeAuthenticated" @click="syncDevices()">
            {{ devicesLoaded ? tt("刷新设备列表", "Refresh Devices") : tt("同步全部设备", "Sync All Devices") }}
          </el-button>
        </div>
      </div>

      <div v-if="needsDeviceCredentialRefresh" class="aps-cred-refresh-callout" role="status">
        <div class="aps-cred-refresh-callout__copy">
          <strong>{{ tt("设备管理凭据待原地刷新（沿用当前虚拟 Mac，不新增设备）", "Refresh device credentials in place (reuses current virtual Mac)") }}</strong>
          <p>{{ tt("完成一次验证即可重新上报当前虚拟 Mac 并同步受信任列表，不影响现有家庭与推送会话。", "Verify once to re-register the current virtual Mac and sync devices without disrupting active sessions.") }}</p>
        </div>
        <el-button
          size="small"
          type="warning"
          :disabled="busy"
          @click="emit('request-native-login', { mode: 'refresh_device_credentials' })"
        >
          {{ tt("补全设备凭据并重推", "Refresh Device Credentials") }}
        </el-button>
      </div>

      <div class="aps-register-bar">
        <el-input v-model="deviceNameDraft" size="small" :placeholder="tt('登记到 Apple 受信任列表的设备名称（如 MacBook Pro）', 'Device name shown in Apple trusted list (e.g. MacBook Pro)')" maxlength="64" class="aps-register-bar__input" :disabled="registerLoading" />
        <el-button size="small" type="primary" plain :loading="registerLoading" :disabled="busy || !nativeAuthenticated || !status?.configured" @click="runRegisterDevice">
          {{ status?.deviceRegistered ? tt("更新登记名称", "Update Device Name") : tt("登记为受信任设备", "Register Trusted Device") }}
        </el-button>
        <span v-if="status?.lastRegisteredAt" class="aps-muted-note">{{ tt("最近登记 {time}", "Registered {time}", { time: formatTime(status.lastRegisteredAt, { seconds: true }) }) }}</span>
      </div>

      <el-skeleton v-if="devicesLoading && !displayedDevices.length" :rows="2" animated />

      <div v-if="sharedDevicesSummary.count > 0" class="aps-shared-device-note" role="note">
        <strong>{{ tt("跨号共用受信任设备提示：", "Shared Trusted Device Notice: ") }}</strong>
        <span>{{ tt("检测到 {devices} 同时绑定在 {n} 个账号下；如需独立隔离，建议各账号仅保留专属虚拟 Mac。", "Detected {devices} bound across {n} accounts; keep a dedicated virtual Mac per account for full isolation.", { devices: sharedDevicesSummary.sampleText, n: sharedDevicesSummary.maxSharedCount }) }}</span>
      </div>

      <div v-if="nativeAuthenticated && removableDevices.length > 0 && !(devicesLoading && !displayedDevices.length)" class="aps-devices-batch-bar lg-crystal-subrow" role="toolbar" :aria-label="tt('受信任设备批量操作', 'Trusted device batch actions')">
        <div class="aps-cert-actions">
          <el-button v-if="externalRemovableIds.length > 0" size="small" plain :disabled="busy" @click="selectAllExternalDevices">{{ tt("选择全部外部设备", "Select All External Devices") }}</el-button>
          <el-button v-if="selectedDeviceIds.length > 0" size="small" plain :disabled="busy" @click="clearDeviceSelection">{{ tt("清空选择", "Clear Selection") }}</el-button>
        </div>
        <el-button type="danger" plain size="small" :loading="removeDevicesLoading && !removingSingleId" :disabled="selectedDeviceIds.length === 0 || busy" @click="runRemoveTrustedDevices(selectedDeviceIds)">
          {{ tt("取消信任所选 ({count})", "Untrust Selected ({count})", { count: selectedDeviceIds.length }) }}
        </el-button>
      </div>

      <div v-if="!(devicesLoading && !displayedDevices.length) && displayedDevices.length > 0" class="aps-devices-grid">
        <article v-for="dev in displayedDevices" :key="dev.id || dev.name" class="aps-dev-tile lg-crystal-subrow" :class="{ 'is-self': dev.currentDevice, 'is-shared-peer': deviceShareInfo(dev).shared, 'is-selected': isRemovableDevice(dev) && selectedDeviceIds.includes(String(dev.id)) }">
          <el-checkbox v-if="isRemovableDevice(dev)" class="aps-dev-tile__check" :model-value="selectedDeviceIds.includes(String(dev.id))" :disabled="busy || !nativeAuthenticated" :aria-label="tt('选择设备 {name}', 'Select device {name}', { name: dev.name || dev.id })" @change="(val) => toggleDeviceSelection(String(dev.id), Boolean(val))" />
          <div class="aps-dev-tile__icon" aria-hidden="true">
            <svg v-if="deviceIconKind(dev) === 'phone'" viewBox="0 0 36 36" fill="none">
              <rect x="10" y="3" width="16" height="30" rx="3.5" stroke="currentColor" stroke-width="1.8" />
              <circle cx="18" cy="29.5" r="1.2" fill="currentColor" />
            </svg>
            <svg v-else-if="deviceIconKind(dev) === 'windows'" viewBox="0 0 36 36" fill="none">
              <path d="M6 7h11v10H6V7zm13 0h11v10H19V7zM6 19h11v10H6V19zm13 0h11v10H19V19z" fill="currentColor" opacity="0.78" />
            </svg>
            <svg v-else viewBox="0 0 36 36" fill="none">
              <rect x="6" y="7" width="24" height="17" rx="2.5" stroke="currentColor" stroke-width="1.8" />
              <path d="M3 27h30" stroke="currentColor" stroke-width="2" stroke-linecap="round" />
            </svg>
          </div>
          <div class="aps-dev-tile__info">
            <div class="aps-dev-tile__head">
              <strong class="aps-dev-tile__name">{{ dev.name || tt("Apple 设备", "Apple Device") }}</strong>
              <el-button v-if="isRemovableDevice(dev)" class="aps-dev-tile__remove" size="small" type="danger" plain :loading="removeDevicesLoading && removingSingleId === String(dev.id)" :disabled="busy || !nativeAuthenticated" @click="runRemoveTrustedDevices([String(dev.id)], String(dev.id))">{{ tt("取消信任", "Untrust") }}</el-button>
            </div>
            <span class="aps-dev-tile__model">{{ buildDeviceSubtitle(dev, formatModelName) }}</span>
            <div class="aps-chip-row">
              <span v-if="dev.currentDevice" class="aps-chip is-primary">{{ tt("本机登记", "This Server") }}</span>
              <span v-else-if="!dev.localFallback" class="aps-chip">{{ tt("外部设备", "External") }}</span>
              <span v-if="deviceShareInfo(dev).shared" class="aps-chip is-warning" :title="deviceShareInfo(dev).tooltip">{{ deviceShareInfo(dev).markerLabel }}</span>
              <span v-if="dev.isTrustedDevice" class="aps-chip is-success">{{ tt("受信任", "Trusted") }}</span>
              <span v-if="dev.supportsVerificationCodes" class="aps-chip">{{ tt("支持验证码", "2FA Codes") }}</span>
              <span v-if="dev.localFallback" class="aps-chip">{{ tt("本地记录", "Local Record") }}</span>
            </div>
          </div>
        </article>
      </div>

      <p v-if="!devicesLoaded && displayedDevices.length > 0" class="aps-muted-note">
        {{ !nativeAuthenticated ? tt("当前仅展示本机虚拟设备；完成原生设备登录后可读取全部设备。", "Showing local virtual device only; sign in to load all Apple trusted devices.") : tt("当前仅展示本机虚拟设备；点击右上角「同步全部设备」拉取完整列表。", "Showing local virtual device only; click Sync All Devices to load the full list.") }}
      </p>
      <p v-else-if="displayedDevices.length === 0" class="aps-muted-note">
        {{ !nativeAuthenticated ? tt("完成原生设备登录后可查看全部受信任设备。", "Sign in with a trusted device session to view linked devices.") : devicesLoaded ? tt("Apple 暂未返回受信任设备。", "No trusted devices returned by Apple.") : tt("点击右上角「同步全部设备」拉取受信任设备。", "Click Sync All Devices to load trusted devices.") }}
      </p>
    </section>

    <el-dialog append-to-body v-model="importDialogVisible" :title="tt('手动导入推送证书（PEM）', 'Import Push Certificate (PEM)')" width="min(560px, calc(100vw - 24px))" :close-on-click-modal="false" destroy-on-close @closed="clearImportForm">
      <RequestAlert v-if="localError || importError" :error="localError || importError" closable @close="handleClearError" />
      <el-form label-position="top" :disabled="importLoading">
        <el-form-item :label="tt('Apple 客户端推送证书（PEM）', 'Apple Client Push Certificate (PEM)')"><el-input v-model="certificatePem" type="textarea" :rows="5" placeholder="-----BEGIN CERTIFICATE-----" /></el-form-item>
        <el-form-item :label="tt('对应私钥（PEM，加密存储不回显）', 'Private Key (PEM, encrypted at rest)')"><el-input v-model="privateKeyPem" type="textarea" :rows="5" placeholder="-----BEGIN RSA PRIVATE KEY-----" /></el-form-item>
        <el-form-item :label="tt('32 字节推送令牌（可选，64 位十六进制）', '32-Byte Push Token (Optional, 64 hex chars)')"><el-input v-model="pushTokenHex" maxlength="64" :placeholder="tt('留空则连接后由 Apple 自动下发', 'Leave blank to obtain automatically on connect')" /></el-form-item>
      </el-form>
      <template #footer>
        <div class="aps-cert-dialog-actions">
          <el-button :disabled="importLoading" @click="importDialogVisible = false">{{ tt("取消", "Cancel") }}</el-button>
          <el-button type="primary" :loading="importLoading" @click="handleSubmitImport">{{ tt("校验并加密保存", "Validate & Save") }}</el-button>
        </div>
      </template>
    </el-dialog>
  </div>
</template>

<script setup>
import { Refresh } from "@element-plus/icons-vue";
import { ElMessage, ElMessageBox } from "element-plus";
import { computed, onBeforeUnmount, ref, watch } from "vue";
import * as i18nMod from "../../i18n/index.js";

import { deleteAccountAPS, listAccountTrustedDevices, provisionAccountAPS, registerAccountTrustedDevice, removeAccountTrustedDevices } from "../../api/admin.js";
import { copyText } from "../../utils/clipboard.js";
import { confirmationCancelled } from "../../utils/feedback.js";
import { formatTime } from "../../utils/format.js";
import RequestAlert from "../RequestAlert.vue";
import { buildDeviceSubtitle, getDeviceCrossAccountShare, recordObservedAccountDevices, subscribeObservedAccountDevices, summarizeCrossAccountSharedDevices } from "./apsDeviceHelpers.js";
import APSVirtualDeviceSelector from "./APSVirtualDeviceSelector.vue";

defineOptions({ name: "APSCertProvisionSection" });

const _i18n = typeof i18nMod !== "undefined" && typeof i18nMod.useI18n === "function" ? i18nMod.useI18n() : null;
const tt = (zh, en, params = {}) =>
  _i18n ? _i18n.tt(zh, en, params) : String(zh || "").replace(/\{(\w+)\}/g, (_, k) => params[k] ?? "");

const props = defineProps({
  accountId: { type: [Number, String], required: true },
  accountEmail: { type: String, default: "" },
  accountEnabled: { type: Boolean, default: true },
  nativeAuthenticated: { type: Boolean, default: false },
  deviceTokenMissing: { type: Boolean, default: false },
  csrfToken: { type: String, default: "" },
  status: { type: Object, default: null },
  deviceSpecText: { type: String, default: "" },
  actionBlocked: { type: Boolean, default: false },
  importLoading: { type: Boolean, default: false },
  importError: { type: Object, default: null },
  formatModelName: { type: Function, default: (v) => String(v || "") },
});

const emit = defineEmits(["busy-change", "credential-refresh-needed", "status-patched", "credential-deleted", "error", "import-submit", "clear-import-error", "request-native-login"]);

const provisionLoading = ref(false), selectorBusy = ref(false), deviceSelectorRef = ref(null);
const deleteLoading = ref(false), registerLoading = ref(false), devicesLoading = ref(false);
const removeDevicesLoading = ref(false), removingSingleId = ref(""), selectedDeviceIds = ref([]);
const credentialRefreshRequired = ref(false), deviceNameDraft = ref("MacBook Pro"), devicesLoaded = ref(false);
const accountDevices = ref([]), currentDeviceVisible = ref(false), devicesSyncedAt = ref(null), sharedRegistryTick = ref(0);
const unsubscribeSharedDevices = subscribeObservedAccountDevices(() => { sharedRegistryTick.value += 1; });
const importDialogVisible = ref(false), certificatePem = ref(""), privateKeyPem = ref(""), pushTokenHex = ref(""), localError = ref(null);

let alive = true;
const sectionBusy = computed(() => provisionLoading.value || selectorBusy.value || deleteLoading.value || registerLoading.value || devicesLoading.value || removeDevicesLoading.value);
const busy = computed(() => props.actionBlocked || sectionBusy.value);
const needsDeviceCredentialRefresh = computed(() =>
  Boolean(props.nativeAuthenticated && (props.deviceTokenMissing || credentialRefreshRequired.value)),
);
watch(sectionBusy, (v) => emit("busy-change", v), { flush: "sync" });
watch(() => credentialRefreshRequired.value, (v) => emit("credential-refresh-needed", v), { flush: "sync" });
watch(() => props.deviceTokenMissing, (missing) => {
  if (!missing) credentialRefreshRequired.value = false;
});

const defaultExpanded = computed(() => Boolean(props.status && !props.status.configured));
const certExpiryText = computed(() => {
  if (!props.status?.certNotAfter) return props.status?.configured ? tt("已就绪", "Ready") : tt("未签发", "Not issued");
  const formatted = formatTime(props.status.certNotAfter);
  return formatted && formatted !== "-" ? formatted.slice(0, 10) : tt("已就绪", "Ready");
});
const certBadgeTone = computed(() => (!props.status?.configured ? "is-muted" : props.status?.certExpired ? "is-danger" : "is-success"));
const certBadgeText = computed(() =>
  !props.status?.configured ? tt("未准备", "Not Ready") : props.status?.certExpired ? tt("已过期", "Expired") : tt("有效", "Valid"),
);

const displayedDevices = computed(() => {
  const sorted = [...accountDevices.value].sort((a, b) => Number(Boolean(b.currentDevice)) - Number(Boolean(a.currentDevice)));
  if (sorted.length > 0) return sorted;
  if (!props.status?.configured) return [];
  return [{
    id: "local-virtual-mac",
    name: props.status.deviceName || tt("虚拟 Mac", "Virtual Mac"),
    modelName: props.deviceSpecText || tt("虚拟 Mac 设备", "Virtual Mac Device"),
    currentDevice: true,
    isTrustedDevice: Boolean(props.status.deviceRegistered),
    supportsVerificationCodes: Boolean(props.status.sidecarConfigured),
    localFallback: true,
  }];
});

const isRemovableDevice = (dev) => Boolean(dev && !dev.localFallback && String(dev.id || "").trim());
const removableDevices = computed(() => displayedDevices.value.filter(isRemovableDevice));
const externalRemovableIds = computed(() => removableDevices.value.filter((d) => !d.currentDevice).map((d) => String(d.id)));
const toggleDeviceSelection = (deviceId, checked) => {
  const id = String(deviceId || "").trim();
  if (!id) return;
  const set = new Set(selectedDeviceIds.value);
  if (checked) set.add(id); else set.delete(id);
  selectedDeviceIds.value = [...set];
};
const selectAllExternalDevices = () => { selectedDeviceIds.value = [...externalRemovableIds.value]; };
const clearDeviceSelection = () => { selectedDeviceIds.value = []; };

function deviceShareInfo(dev) { void sharedRegistryTick.value; return getDeviceCrossAccountShare(props.accountId, dev); }
const sharedDevicesSummary = computed(() => { void sharedRegistryTick.value; return summarizeCrossAccountSharedDevices(props.accountId, displayedDevices.value); });

watch(
  () => props.status,
  (res) => {
    if (!res) return;
    if (res.deviceName && !registerLoading.value) deviceNameDraft.value = res.deviceName;
    if (Array.isArray(res.devices) && res.devices.length > 0) {
      accountDevices.value = res.devices;
      recordObservedAccountDevices(props.accountId, res.devices);
      currentDeviceVisible.value = Boolean(res.currentDeviceVisible);
      devicesSyncedAt.value = res.devicesSyncedAt || devicesSyncedAt.value;
      devicesLoaded.value = true;
    } else if (res.devicesSyncedAt && !devicesLoaded.value) {
      devicesSyncedAt.value = res.devicesSyncedAt;
      devicesLoaded.value = true;
    }
  },
  { immediate: true },
);

watch(
  () => props.accountId,
  () => {
    provisionLoading.value = false; deleteLoading.value = false; registerLoading.value = false; devicesLoading.value = false;
    removeDevicesLoading.value = false; removingSingleId.value = ""; selectedDeviceIds.value = [];
    credentialRefreshRequired.value = false; devicesLoaded.value = false; accountDevices.value = [];
    currentDeviceVisible.value = false; devicesSyncedAt.value = null; importDialogVisible.value = false;
    clearImportForm();
  },
);

function deviceIconKind(dev) {
  const text = `${dev?.modelName || ""} ${dev?.name || ""}`.toLowerCase();
  return text.includes("iphone") || text.includes("ipad") ? "phone" : text.includes("windows") ? "windows" : "mac";
}

async function runProvision() {
  const targetId = String(props.accountId ?? "");
  let payload = {};
  if (deviceSelectorRef.value?.prepareProvisionPayload) {
    const prepared = await deviceSelectorRef.value.prepareProvisionPayload();
    if (prepared === null || !alive || String(props.accountId ?? "") !== targetId) return;
    payload = prepared || {};
  }
  if (!alive || String(props.accountId ?? "") !== targetId) return;
  provisionLoading.value = true;
  try {
    const raw = await provisionAccountAPS(targetId, payload, props.csrfToken);
    if (!alive || String(props.accountId ?? "") !== targetId) return;
    deviceSelectorRef.value?.clearSavedPreviewState?.();
    ElMessage.success(tt("已自动准备推送证书与推送令牌", "Push certificate and token provisioned"));
    emit("status-patched", raw);
  } catch (err) {
    if (alive && String(props.accountId ?? "") === targetId) emit("error", err);
  } finally {
    if (alive && String(props.accountId ?? "") === targetId) provisionLoading.value = false;
  }
}

async function runDeleteCredential() {
  const targetId = String(props.accountId ?? "");
  try {
    await ElMessageBox.confirm(
      tt("清除后会暂停实时接收并删除已保存的推送证书与私钥，后续需重新准备或导入。", "Clearing stops live prompts and removes the saved push certificate and private key."),
      tt("清除已保存凭据", "Clear Saved Credentials"),
      { confirmButtonText: tt("确认清除", "Clear"), cancelButtonText: tt("取消", "Cancel"), type: "warning" },
    );
  } catch (err) {
    if (confirmationCancelled(err)) return;
    return;
  }
  if (!alive || String(props.accountId ?? "") !== targetId) return;
  deleteLoading.value = true;
  try {
    await deleteAccountAPS(props.accountId, props.csrfToken);
    if (!alive || String(props.accountId ?? "") !== targetId) return;
    ElMessage.success(tt("已清除推送凭据", "Push credentials cleared"));
    emit("credential-deleted");
  } catch (err) {
    if (alive && String(props.accountId ?? "") === targetId) emit("error", err);
  } finally {
    if (alive && String(props.accountId ?? "") === targetId) deleteLoading.value = false;
  }
}

async function syncDevices() {
  if (!props.nativeAuthenticated) return;
  const targetId = String(props.accountId ?? "");
  devicesLoading.value = true;
  try {
    const res = await listAccountTrustedDevices(props.accountId);
    if (!alive || String(props.accountId ?? "") !== targetId) return;
    accountDevices.value = res.devices || [];
    const validIds = new Set(accountDevices.value.filter(isRemovableDevice).map((d) => String(d.id)));
    selectedDeviceIds.value = selectedDeviceIds.value.filter((id) => validIds.has(id));
    recordObservedAccountDevices(props.accountId, accountDevices.value);
    currentDeviceVisible.value = Boolean(res.currentDeviceVisible);
    devicesSyncedAt.value = new Date().toISOString();
    devicesLoaded.value = true;
    credentialRefreshRequired.value = false;
  } catch (err) {
    if (alive && String(props.accountId ?? "") === targetId) {
      if (err?.code === "DEVICE_IDENTITY_REFRESH_REQUIRED") credentialRefreshRequired.value = true;
      emit("error", err);
    }
  } finally {
    if (alive && String(props.accountId ?? "") === targetId) devicesLoading.value = false;
  }
}

async function runRegisterDevice() {
  const targetId = String(props.accountId ?? "");
  const nextName = deviceNameDraft.value.trim() || "MacBook Pro";
  registerLoading.value = true;
  try {
    const res = await registerAccountTrustedDevice(props.accountId, { device_name: nextName }, props.csrfToken);
    if (!alive || String(props.accountId ?? "") !== targetId) return;
    if (Array.isArray(res.devices) && res.devices.length > 0) {
      accountDevices.value = res.devices;
      recordObservedAccountDevices(props.accountId, res.devices);
      currentDeviceVisible.value = Boolean(res.currentDeviceVisible);
    } else if (accountDevices.value.length > 0) {
      let matchedLocal = false;
      accountDevices.value = accountDevices.value.map((dev) => {
        if (dev?.currentDevice) {
          matchedLocal = true;
          return { ...dev, name: nextName };
        }
        return dev;
      });
      currentDeviceVisible.value = Boolean(res.currentDeviceVisible) || matchedLocal || currentDeviceVisible.value;
    } else {
      accountDevices.value = res.devices || [];
      currentDeviceVisible.value = Boolean(res.currentDeviceVisible);
    }
    devicesLoaded.value = true;
    credentialRefreshRequired.value = false;
    ElMessage.success(
      currentDeviceVisible.value
        ? tt("已登记为受信任设备并在列表中可见", "Registered and confirmed in trusted list")
        : tt("已上报设备登记信息", "Device registration submitted"),
    );
    emit("status-patched", null);
  } catch (err) {
    if (alive && String(props.accountId ?? "") === targetId) {
      if (err?.code === "DEVICE_IDENTITY_REFRESH_REQUIRED") credentialRefreshRequired.value = true;
      emit("error", err);
    }
  } finally {
    if (alive && String(props.accountId ?? "") === targetId) registerLoading.value = false;
  }
}

async function runRemoveTrustedDevices(rawIds, singleId = "") {
  const idSet = new Set((Array.isArray(rawIds) ? rawIds : []).map((id) => String(id || "").trim()).filter(Boolean));
  const targets = removableDevices.value.filter((d) => idSet.has(String(d.id)));
  if (!targets.length || !props.nativeAuthenticated) return;
  const targetId = String(props.accountId ?? "");
  const includesCurrent = targets.some((d) => Boolean(d.currentDevice));
  const namesList = targets.slice(0, 3).map((d) => d.name || d.modelName || d.id).join(tt("、", ", "));
  const summaryNames = targets.length > 3 ? `${namesList}${tt(" 等 {n} 台", " +{n} more", { n: targets.length - 3 })}` : namesList;
  const confirmMsg = includesCurrent
    ? tt("所选设备包含本机托管的虚拟 Mac（{names}），取消信任后本机离线 6 位验证码与实时接收将失效，需重新验证绑定。确定仍要取消信任吗？", "Selection includes this server's managed virtual Mac ({names}). Untrusting it disables offline 6-digit codes and live prompts until re-verified. Continue?", { names: summaryNames })
    : tt("将从 Apple 受信任设备列表中移除 {count} 台设备（{names}）。确定取消信任吗？", "Remove {count} device(s) ({names}) from Apple trusted devices. Continue?", { count: targets.length, names: summaryNames });
  try {
    await ElMessageBox.confirm(confirmMsg, tt("确认取消信任设备", "Confirm Untrust Devices"), { confirmButtonText: tt("确认取消信任", "Untrust"), cancelButtonText: tt("取消", "Cancel"), type: "warning" });
  } catch (err) {
    if (confirmationCancelled(err)) return;
    return;
  }
  if (!alive || String(props.accountId ?? "") !== targetId) return;
  removeDevicesLoading.value = true;
  removingSingleId.value = singleId;
  try {
    const res = await removeAccountTrustedDevices(props.accountId, { device_ids: targets.map((d) => String(d.id)), allow_remove_current: includesCurrent }, props.csrfToken);
    if (!alive || String(props.accountId ?? "") !== targetId) return;
    const removedSet = new Set((res.removedIds || []).map(String));
    accountDevices.value = Array.isArray(res.devices) ? res.devices : accountDevices.value.filter((d) => !removedSet.has(String(d.id)));
    recordObservedAccountDevices(props.accountId, accountDevices.value);
    currentDeviceVisible.value = Boolean(res.currentDeviceVisible);
    devicesSyncedAt.value = new Date().toISOString();
    devicesLoaded.value = true;
    const remainingIds = new Set(accountDevices.value.filter(isRemovableDevice).map((d) => String(d.id)));
    selectedDeviceIds.value = selectedDeviceIds.value.filter((id) => !removedSet.has(id) && remainingIds.has(id));
    if (res.failed?.length > 0) {
      const failText = res.failed.map((f) => f.message || f.code || f.deviceId).filter(Boolean).join(tt("；", "; "));
      ElMessage.warning(tt("已取消信任 {ok} 台，{fail} 台失败：{reason}", "Untrusted {ok} device(s), {fail} failed: {reason}", { ok: removedSet.size, fail: res.failed.length, reason: failText || tt("请稍后重试", "please retry") }));
    } else {
      ElMessage.success(tt("已取消信任 {count} 台设备", "Untrusted {count} device(s)", { count: removedSet.size || targets.length }));
    }
    if (includesCurrent || removedSet.size > 0) emit("status-patched", null);
  } catch (err) {
    if (alive && String(props.accountId ?? "") === targetId) {
      if (err?.code === "DEVICE_IDENTITY_REFRESH_REQUIRED") credentialRefreshRequired.value = true;
      emit("error", err);
    }
  } finally {
    if (alive && String(props.accountId ?? "") === targetId) { removeDevicesLoading.value = false; removingSingleId.value = ""; }
  }
}

function clearImportForm() {
  certificatePem.value = "";
  privateKeyPem.value = "";
  pushTokenHex.value = "";
  localError.value = null;
  emit("clear-import-error");
}

function handleClearError() {
  localError.value = null;
  emit("clear-import-error");
}

function openImportDialog() {
  clearImportForm();
  importDialogVisible.value = true;
}

function closeImportDialog() {
  importDialogVisible.value = false;
}

function handleSubmitImport() {
  localError.value = null;
  if (!certificatePem.value.trim() || !privateKeyPem.value.trim()) {
    localError.value = { message: tt("请同时填写推送证书与私钥（PEM 格式）", "Both push certificate and private key (PEM) are required") };
    return;
  }
  emit("import-submit", {
    certificate_pem: certificatePem.value.trim(),
    private_key_pem: privateKeyPem.value.trim(),
    push_token_hex: pushTokenHex.value.trim(),
  });
}

async function exportCredentialSummary() {
  if (!props.status?.configured) return;
  const payload = JSON.stringify(
    {
      account: props.accountEmail || undefined,
      deviceName: props.status.deviceName || "MacBook Pro",
      certSubject: props.status.certSubject || "",
      certNotAfter: props.status.certNotAfter || null,
      pushTokenFingerprint: props.status.pushTokenFingerprint || "",
    },
    null,
    2,
  );
  try {
    await copyText(payload);
    ElMessage.success(tt("已复制推送凭证摘要（私钥不导出）", "Copied credential summary (private key excluded)"));
  } catch {
    ElMessage.error(tt("复制失败，请检查剪贴板权限", "Copy failed; check clipboard permissions"));
  }
}

onBeforeUnmount(() => {
  alive = false;
  unsubscribeSharedDevices();
});

defineExpose({ openImportDialog, closeImportDialog, clearImportForm, runProvision, syncDevices, runRegisterDevice, runRemoveTrustedDevices, selectAllExternalDevices, clearDeviceSelection });
</script>

<style scoped>
.aps-cert-device-stack { display: flex; flex-direction: column; gap: 14px; min-width: 0; }
.aps-cert-section, .aps-devices-card { border-radius: 16px; min-width: 0; }
.aps-devices-card { padding: 18px; display: flex; flex-direction: column; gap: 12px; }
.aps-cert-summary { list-style: none; display: flex; align-items: center; justify-content: space-between; gap: 12px; padding: 16px 18px; cursor: pointer; user-select: none; }
.aps-cert-summary::-webkit-details-marker { display: none; }
.aps-cert-summary__main { min-width: 0; display: flex; flex-direction: column; gap: 4px; }
.aps-cert-kicker { font-size: 11px; font-weight: 700; letter-spacing: 0.04em; color: var(--lg-text-subtle, var(--muted)); }
.aps-cert-summary__title-row, .aps-cert-actions, .aps-chip-row, .aps-register-bar { display: flex; align-items: center; flex-wrap: wrap; gap: 8px; }
.aps-cert-summary__title, .aps-devices-title { margin: 0; font-size: 14.5px; font-weight: 700; color: var(--lg-text-strong, var(--ink)); display: inline-flex; align-items: center; gap: 8px; }
.aps-cert-summary__desc, .aps-muted-note { margin: 0; font-size: 12.5px; line-height: 1.5; color: var(--lg-text-subtle, var(--muted)); }
.aps-cert-summary__chevron { flex-shrink: 0; font-size: 14px; color: var(--lg-text-subtle, var(--muted)); transition: transform 0.18s ease; }
.aps-cert-fold[open] .aps-cert-summary__chevron { transform: rotate(180deg); }
.aps-cert-pill, .aps-count-pill, .aps-chip { display: inline-flex; align-items: center; padding: 2px 8px; border-radius: 999px; font-size: 11.5px; font-weight: 600; color: var(--lg-text-subtle, var(--muted)); background: var(--lg-fill-1, rgba(148, 163, 184, 0.14)); border: 1px solid var(--lg-row-divider, var(--line-soft)); }
.aps-cert-pill.is-success, .aps-chip.is-success { color: var(--el-color-success); background: color-mix(in srgb, var(--el-color-success) 12%, transparent); }
.aps-cert-pill.is-danger { color: var(--el-color-danger); background: color-mix(in srgb, var(--el-color-danger) 12%, transparent); }
.aps-chip.is-primary { color: var(--el-color-primary); background: color-mix(in srgb, var(--el-color-primary) 12%, transparent); }
.aps-chip.is-warning { color: var(--el-color-warning); background: color-mix(in srgb, var(--el-color-warning) 14%, transparent); border-color: color-mix(in srgb, var(--el-color-warning) 36%, transparent); }
.aps-shared-device-note { padding: 10px 12px; border-radius: 12px; font-size: 12px; line-height: 1.55; color: var(--lg-text-body, var(--ink)); border: 1px solid color-mix(in srgb, var(--el-color-warning) 34%, transparent); background: color-mix(in srgb, var(--el-color-warning) 10%, var(--lg-fill-1, transparent)); }
.aps-dev-tile.is-shared-peer { border-color: color-mix(in srgb, var(--el-color-warning) 34%, transparent); }
.aps-cert-body { padding: 0 18px 16px; border-top: 1px solid var(--lg-row-divider, var(--line-soft)); display: flex; flex-direction: column; gap: 12px; }
.aps-cert-meta-grid { margin-top: 12px; display: grid; grid-template-columns: repeat(3, minmax(0, 1fr)); gap: 10px; }
.aps-cert-meta-item { min-width: 0; padding: 10px 12px; border-radius: 10px; display: flex; flex-direction: column; gap: 4px; }
.aps-cert-meta-label { font-size: 11.5px; color: var(--lg-text-subtle, var(--muted)); }
.aps-cert-meta-value { font-size: 12.5px; color: var(--lg-text-strong, var(--ink)); overflow: hidden; text-overflow: ellipsis; white-space: nowrap; }
.td-section-head { display: flex; align-items: flex-start; justify-content: space-between; flex-wrap: wrap; gap: 8px; }
.td-section-head > div:first-child { display: flex; flex-direction: column; gap: 6px; min-width: 0; }
.aps-cred-refresh-callout { display: flex; align-items: center; justify-content: space-between; gap: 12px; flex-wrap: wrap; padding: 12px 14px; border-radius: 12px; border: 1px solid color-mix(in srgb, var(--el-color-warning) 36%, transparent); background: color-mix(in srgb, var(--el-color-warning) 10%, var(--lg-fill-1, transparent)); }
.aps-cred-refresh-callout__copy { flex: 1 1 260px; min-width: 0; display: flex; flex-direction: column; gap: 4px; }
.aps-cred-refresh-callout__copy strong { font-size: 13px; color: var(--lg-text-strong, var(--ink)); }
.aps-cred-refresh-callout__copy p { margin: 0; font-size: 12px; line-height: 1.5; color: var(--lg-text-body, var(--ink)); }
.aps-register-bar__input { flex: 1 1 220px; max-width: 340px; }
.aps-devices-batch-bar { display: flex; align-items: center; justify-content: space-between; flex-wrap: wrap; gap: 8px; padding: 8px 12px; border-radius: 12px; }
.aps-devices-grid { display: grid; grid-template-columns: repeat(auto-fill, minmax(240px, 1fr)); gap: 10px; }
.aps-dev-tile { display: flex; align-items: flex-start; gap: 10px; padding: 12px; border-radius: 12px; min-width: 0; }
.aps-dev-tile.is-self { border-color: color-mix(in srgb, var(--el-color-primary) 42%, transparent); }
.aps-dev-tile.is-selected { border-color: color-mix(in srgb, var(--el-color-danger) 46%, transparent); background: color-mix(in srgb, var(--el-color-danger) 6%, var(--lg-fill-1, transparent)); }
.aps-dev-tile__check { margin-top: 2px; flex-shrink: 0; }
.aps-dev-tile__icon { width: 32px; height: 32px; flex-shrink: 0; color: var(--lg-text-subtle, var(--muted)); }
.aps-dev-tile__info { flex: 1 1 auto; min-width: 0; display: flex; flex-direction: column; gap: 4px; }
.aps-dev-tile__head { display: flex; align-items: center; justify-content: space-between; gap: 6px; min-width: 0; }
.aps-dev-tile__remove { flex-shrink: 0; }
.aps-dev-tile__name { font-size: 13.5px; color: var(--lg-text-strong, var(--ink)); overflow: hidden; text-overflow: ellipsis; white-space: nowrap; }
.aps-dev-tile__model { font-size: 12px; color: var(--lg-text-subtle, var(--muted)); }
.aps-cert-dialog-actions { display: flex; justify-content: flex-end; flex-wrap: wrap; gap: 8px; }
@media (max-width: 768px) {
  .aps-cert-summary { padding: 16px; }
  .aps-cert-body { padding: 0 16px 16px; }
  .aps-devices-card { padding: 16px; }
  .aps-cert-meta-grid { grid-template-columns: minmax(0, 1fr); }
  .aps-register-bar__input { max-width: 100%; }
}
</style>
