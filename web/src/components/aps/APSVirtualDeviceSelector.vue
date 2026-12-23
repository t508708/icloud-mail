<template>
  <div class="aps-vd-box lg-crystal-subrow">
    <div class="aps-vd-head">
      <div class="aps-vd-head__title-wrap">
        <span class="aps-vd-kicker">{{ tt("虚拟设备身份与机型库", "Virtual Device Identity & Presets") }}</span>
        <div class="aps-vd-title-row">
          <strong class="aps-vd-title">{{ previewSummaryTitle }}</strong>
          <span v-if="pendingPreview" class="aps-vd-pill is-primary">{{ tt("随机预览（待保存）", "Preview (Unsaved)") }}</span>
          <span v-else-if="status?.hasNativeDevice" class="aps-vd-pill">{{ tt("当前绑定身份", "Bound Identity") }}</span>
          <span v-else class="aps-vd-pill is-muted">{{ tt("待签发时自动生成", "Auto-generated on provision") }}</span>
          <span class="aps-vd-pill" :class="activeVerified ? 'is-success' : 'is-warn'">
            {{ activeVerified ? tt("已验证可用", "Verified") : tt("暂不支持签发", "Unsupported") }}
          </span>
        </div>
      </div>

      <div v-if="isReplaceLocked" class="aps-vd-head__actions">
        <el-button
          size="small"
          type="warning"
          plain
          :disabled="disabled"
          @click="promptUnlockReplace"
        >
          {{ tt("更换 / 重新生成设备…", "Replace / Regenerate…") }}
        </el-button>
      </div>
    </div>

    <div class="aps-vd-preview-grid">
      <div class="aps-vd-meta lg-crystal-subrow">
        <span class="aps-vd-meta__label">{{ tt("显示设备名称", "Display Name") }}</span>
        <strong class="aps-vd-meta__val">{{ activeDeviceName || tt("待随机分配唯一名称", "Auto-assigned unique name") }}</strong>
      </div>
      <div class="aps-vd-meta lg-crystal-subrow">
        <span class="aps-vd-meta__label">{{ tt("硬件型号 / 系统版本", "Hardware Model / OS") }}</span>
        <code class="aps-vd-meta__val">{{ activeHardwareSpec }}</code>
      </div>
      <div class="aps-vd-meta lg-crystal-subrow">
        <span class="aps-vd-meta__label">{{ tt("序列号尾号 / 身份指纹", "Serial Tail / Fingerprint") }}</span>
        <code class="aps-vd-meta__val">{{ activeIdentityFingerprint }}</code>
      </div>
    </div>

    <div v-if="isReplaceLocked" class="aps-vd-lock-banner">
      <span>{{ lockBannerText }}</span>
    </div>

    <div v-else class="aps-vd-controls">
      <div v-if="requiresReplaceConfirm" class="aps-vd-warn-banner">
        <strong>{{ tt("更换提示：", "Replacement Notice: ") }}</strong>{{ tt("保存新设备身份后，现有推送证书与受信任登记将立即失效，需重新准备证书并重新登记。", "Saving a new device identity invalidates the current push certificate and trusted registration; re-provision and re-register afterward.") }}
      </div>

      <div class="aps-vd-form-grid">
        <div class="aps-vd-field">
          <label class="aps-vd-label">{{ tt("虚拟设备机型预设（{verified}/{total} 款可签发）", "Device Preset ({verified}/{total} verified)", { verified: verifiedPresets.length, total: presets.length }) }}</label>
          <el-select
            v-model="selectedPresetId"
            size="small"
            style="width: 100%"
            :disabled="disabled || busy"
            @change="handlePresetChange"
          >
            <el-option-group :label="tt('已验证 Mac 机型（支持签发推送证书与原生登录）', 'Verified Mac Models (Push cert & device sign-in supported)')">
              <el-option
                v-for="item in verifiedPresets"
                :key="item.presetId"
                :label="formatPresetOption(item)"
                :value="item.presetId"
              />
            </el-option-group>
            <el-option-group
              v-if="unverifiedPresets.length > 0"
              :label="tt('评估机型目录（暂不支持签发，不可选）', 'Evaluation Catalog (Unsupported for provisioning)')"
            >
              <el-option
                v-for="item in unverifiedPresets"
                :key="item.presetId"
                :label="formatPresetOption(item)"
                :value="item.presetId"
                disabled
              />
            </el-option-group>
          </el-select>
        </div>

        <div class="aps-vd-field">
          <label class="aps-vd-label">{{ tt("虚拟设备显示名称（建议各账号唯一）", "Display Name (Unique per account)") }}</label>
          <el-input
            v-model="deviceNameInput"
            size="small"
            maxlength="64"
            :placeholder="tt('例如：MacBook Pro · 7K3M', 'e.g. MacBook Pro · 7K3M')"
            :disabled="disabled || busy"
          />
        </div>
      </div>

      <p v-if="unverifiedEvaluationNote" class="aps-vd-eval-note">
        <strong>{{ tt("机型兼容说明：", "Compatibility Note: ") }}</strong>{{ unverifiedEvaluationNote }}
      </p>

      <div class="aps-vd-actions">
        <el-button
          size="small"
          type="primary"
          plain
          :loading="previewLoading && previewMode === 'any'"
          :disabled="disabled || busy"
          @click="rollRandomPreview(false)"
        >
          {{ pendingPreview ? tt("重新随机生成", "Re-roll Random Device") : tt("随机生成新设备", "Generate Random Device") }}
        </el-button>
        <el-button
          size="small"
          plain
          :loading="previewLoading && previewMode === 'preset'"
          :disabled="disabled || busy || !selectedPresetId"
          @click="rollRandomPreview(true)"
        >
          {{ tt("按所选机型重掷序列号", "Re-roll Serial for Model") }}
        </el-button>
        <el-button
          size="small"
          :type="hasPendingChanges ? 'primary' : 'default'"
          :plain="!hasPendingChanges"
          :loading="saveLoading"
          :disabled="disabled || busy || !selectedPresetId"
          @click="saveSelectedIdentity"
        >
          {{ requiresReplaceConfirm ? tt("确认更换设备身份", "Confirm Identity Replacement") : tt("保存设备身份", "Save Device Identity") }}
        </el-button>
        <el-button
          v-if="pendingPreview || replaceUnlocked"
          size="small"
          text
          :disabled="disabled || busy"
          @click="cancelPendingChanges"
        >
          {{ tt("取消", "Cancel") }}
        </el-button>
      </div>
    </div>
  </div>
</template>

<script setup>
import { ElMessage, ElMessageBox } from "element-plus";
import { computed, onBeforeUnmount, onMounted, ref, watch } from "vue";
import * as i18nMod from "../../i18n/index.js";

import {
  getAppleDevicePresets,
  previewAccountAPSDevice,
  updateAccountAPSDeviceIdentity,
} from "../../api/admin.js";
import { normalizeAppleOsDisplay } from "../../utils/deviceDoctorSemantics.js";
import { confirmationCancelled } from "../../utils/feedback.js";

defineOptions({ name: "APSVirtualDeviceSelector" });

const _i18n = typeof i18nMod !== "undefined" && typeof i18nMod.useI18n === "function" ? i18nMod.useI18n() : null;
const tt = (zh, en, params = {}) =>
  _i18n ? _i18n.tt(zh, en, params) : String(zh || "").replace(/\{(\w+)\}/g, (_, k) => params[k] ?? "");
const isEn = () => Boolean(_i18n?.isEnglish?.value);

const props = defineProps({
  accountId: { type: [Number, String], required: true },
  csrfToken: { type: String, default: "" },
  status: { type: Object, default: null },
  disabled: { type: Boolean, default: false },
});

const emit = defineEmits(["busy-change", "status-patched", "error"]);

const presets = ref([]);
const defaultPresetId = ref("mbp_m4_2024");
const selectedPresetId = ref("");
const deviceNameInput = ref("");
const pendingPreview = ref(null);
const previewLoading = ref(false);
const previewMode = ref("any");
const saveLoading = ref(false);
const replaceUnlocked = ref(false);

let alive = true;
const busy = computed(() => previewLoading.value || saveLoading.value);
watch(busy, (val) => emit("busy-change", val), { flush: "sync" });

const verifiedPresets = computed(() =>
  presets.value.filter((item) => item.apsVerified !== false && item.gsaInitVerified !== false),
);
const unverifiedPresets = computed(() =>
  presets.value.filter((item) => item.apsVerified === false || item.gsaInitVerified === false),
);

const unverifiedEvaluationNote = computed(() => {
  if (unverifiedPresets.value.length === 0) return "";
  const firstNote = String(unverifiedPresets.value.find((item) => item.verificationNote)?.verificationNote || "").trim();
  if (firstNote && !/sidecar|gsa|anisette/i.test(firstNote) && !(isEn() && /[\u4e00-\u9fff]/.test(firstNote))) {
    return firstNote;
  }
  return tt(
    "iPhone / iPad 机型暂不支持在服务端虚拟环境中签发推送证书，当前仅开放已验证的 Mac 机型。",
    "iPhone and iPad presets cannot issue server-side push certificates yet; only verified Mac presets are selectable.",
  );
});

const requiresReplaceConfirm = computed(() =>
  Boolean(props.status?.replaceRequiresConfirm ?? (props.status?.configured || props.status?.deviceRegistered)),
);

const isReplaceLocked = computed(() => requiresReplaceConfirm.value && !replaceUnlocked.value);

const lockBannerText = computed(() => {
  if (props.status?.configured && props.status?.deviceRegistered) {
    return tt(
      "当前账号已签发推送证书并登记为受信任设备，身份已锁定保护；如需更换请点击右上角按钮。",
      "Push certificate and trusted registration are active, so this device identity is locked. Click Replace / Regenerate above to change it.",
    );
  }
  if (props.status?.configured) {
    return tt(
      "当前账号已签发推送证书，设备身份已锁定保护；如需更换请点击右上角按钮。",
      "A push certificate is active, so this device identity is locked. Click Replace / Regenerate above to change it.",
    );
  }
  return tt(
    "当前账号已登记受信任设备，设备身份已锁定保护；如需更换请点击右上角按钮。",
    "Trusted device registration is active, so this device identity is locked. Click Replace / Regenerate above to change it.",
  );
});

const selectedPresetObj = computed(
  () => presets.value.find((item) => item.presetId === selectedPresetId.value) || null,
);

const activeVerified = computed(() => {
  if (pendingPreview.value) return Boolean(pendingPreview.value.verified);
  if (selectedPresetObj.value && !isReplaceLocked.value) {
    return Boolean(selectedPresetObj.value.apsVerified !== false && selectedPresetObj.value.gsaInitVerified !== false);
  }
  return Boolean((props.status?.apsVerified ?? true) && (props.status?.gsaInitVerified ?? true));
});

const previewSummaryTitle = computed(() => {
  if (pendingPreview.value?.displayName) return pendingPreview.value.displayName;
  if (!isReplaceLocked.value && selectedPresetObj.value?.displayLabel) return selectedPresetObj.value.displayLabel;
  return props.status?.deviceDisplayName || selectedPresetObj.value?.displayLabel || tt("虚拟 Mac 受信任设备", "Virtual Mac Trusted Device");
});

const activeDeviceName = computed(() => {
  if (!isReplaceLocked.value && deviceNameInput.value.trim()) return deviceNameInput.value.trim();
  if (pendingPreview.value?.deviceName) return pendingPreview.value.deviceName;
  return props.status?.deviceName || "";
});

function formatPlatformOs(platform, osVer, osDisplay = "") {
  const prefix = platform === "ios" ? "iOS" : platform === "ipados" ? "iPadOS" : "macOS";
  const raw = osVer ? (/^(macOS|iOS|iPadOS)/i.test(String(osVer)) ? String(osVer) : `${prefix} ${osVer}`) : prefix;
  return normalizeAppleOsDisplay(raw, osDisplay);
}

const activeHardwareSpec = computed(() => {
  if (pendingPreview.value) {
    const p = pendingPreview.value;
    const os = formatPlatformOs(p.platform, p.osVersion, p.osDisplay);
    return `${p.modelIdentifier || "-"} · ${os}${p.osBuild ? ` (${p.osBuild})` : ""}`;
  }
  if (!isReplaceLocked.value && selectedPresetObj.value) {
    const s = selectedPresetObj.value;
    const os = formatPlatformOs(s.platform, s.osVersion, s.osDisplay);
    return `${s.modelIdentifier || "-"} · ${os}${s.osBuild ? ` (${s.osBuild})` : ""}`;
  }
  if (props.status?.deviceModel || props.status?.deviceOsVersion) {
    const os = formatPlatformOs("macos", props.status?.deviceOsVersion || "15", props.status?.osDisplay);
    const build = props.status?.deviceOsBuild ? ` (${props.status.deviceOsBuild})` : "";
    return `${props.status.deviceModel || "Mac"} · ${os}${build}`;
  }
  return tt("待生成（签发或预览时分配）", "Pending generation");
});

const activeIdentityFingerprint = computed(() => {
  if (pendingPreview.value) {
    const tail = pendingPreview.value.serialSuffix
      ? tt("序列号尾号 {tail}", "SN ···{tail}", { tail: pendingPreview.value.serialSuffix })
      : tt("全新序列号", "New Serial");
    const hash = pendingPreview.value.deviceIdHash ? ` · ID ${pendingPreview.value.deviceIdHash.slice(0, 10)}…` : "";
    return `${tail}${hash}`;
  }
  const parts = [];
  if (props.status?.deviceSerialSuffix) {
    parts.push(tt("序列号尾号 {tail}", "SN ···{tail}", { tail: props.status.deviceSerialSuffix }));
  }
  if (props.status?.deviceIdHash) {
    parts.push(`ID ${String(props.status.deviceIdHash).slice(0, 10)}…`);
  }
  return parts.length > 0 ? parts.join(" · ") : tt("尚未绑定固定序列号（各账号独立生成）", "Unbound (generated uniquely per account)");
});

const hasPendingChanges = computed(() => {
  if (pendingPreview.value) return true;
  const currentPreset = props.status?.devicePresetId || "";
  const currentName = props.status?.deviceName || "";
  if (selectedPresetId.value && selectedPresetId.value !== currentPreset) return true;
  if (deviceNameInput.value.trim() && deviceNameInput.value.trim() !== currentName) return true;
  return false;
});

function formatPresetOption(item) {
  const os = formatPlatformOs(item.platform, item.osVersion, item.osDisplay);
  const verified = item.apsVerified !== false && item.gsaInitVerified !== false;
  const stateLabel = verified ? tt("已验证", "Verified") : tt("暂不支持", "Unsupported");
  return `${item.displayLabel} · ${item.modelIdentifier} · ${os} (${item.osBuild}) [${stateLabel}]`;
}

function syncFromStatus(status) {
  if (!status || pendingPreview.value) return;
  if (status.devicePresetId) selectedPresetId.value = status.devicePresetId;
  else if (!selectedPresetId.value && defaultPresetId.value) selectedPresetId.value = defaultPresetId.value;
  if (status.deviceName) deviceNameInput.value = status.deviceName;
}

watch(() => props.status, (next) => syncFromStatus(next), { immediate: true });

watch(
  () => props.accountId,
  () => {
    pendingPreview.value = null;
    replaceUnlocked.value = false;
    deviceNameInput.value = props.status?.deviceName || "";
    selectedPresetId.value = props.status?.devicePresetId || defaultPresetId.value;
  },
);

onMounted(async () => {
  try {
    const res = await getAppleDevicePresets();
    if (!alive) return;
    presets.value = Array.isArray(res.items) ? res.items : [];
    if (res.defaultPresetId) defaultPresetId.value = res.defaultPresetId;
    if (!selectedPresetId.value) {
      selectedPresetId.value = props.status?.devicePresetId || verifiedPresets.value[0]?.presetId || res.defaultPresetId;
    }
  } catch {
    // Fallback handled gracefully by status fields
  }
});

onBeforeUnmount(() => {
  alive = false;
});

function handlePresetChange(nextPresetId) {
  if (pendingPreview.value && pendingPreview.value.presetId !== nextPresetId) pendingPreview.value = null;
  const matched = presets.value.find((item) => item.presetId === nextPresetId);
  if (matched && !deviceNameInput.value.trim()) {
    deviceNameInput.value = matched.suggestedNames?.[0] || matched.displayLabel || "MacBook Pro";
  }
}

async function askReplaceConfirmation(actionTitle = tt("确认更换虚拟设备身份", "Confirm Device Replacement")) {
  try {
    await ElMessageBox.confirm(
      tt(
        "更换或重新生成虚拟设备身份后，现有的推送证书与受信任设备登记将立即失效，后续需重新准备推送证书并重新登记受信任设备。确认继续？",
        "Replacing or regenerating the virtual device identity invalidates the current push certificate and trusted device registration. Continue?",
      ),
      actionTitle,
      { confirmButtonText: tt("确认更换", "Replace"), cancelButtonText: tt("取消", "Cancel"), type: "warning" },
    );
    return true;
  } catch (err) {
    if (confirmationCancelled(err)) return false;
    return false;
  }
}

async function promptUnlockReplace() {
  const targetId = String(props.accountId ?? "");
  const confirmed = await askReplaceConfirmation(tt("解锁并更换虚拟设备身份", "Unlock & Replace Device Identity"));
  if (!confirmed || !alive || String(props.accountId ?? "") !== targetId) return;
  replaceUnlocked.value = true;
  await rollRandomPreview(false);
}

function cancelPendingChanges() {
  pendingPreview.value = null;
  replaceUnlocked.value = false;
  selectedPresetId.value = props.status?.devicePresetId || defaultPresetId.value;
  deviceNameInput.value = props.status?.deviceName || "";
}

async function rollRandomPreview(lockCurrentPreset = false) {
  const targetId = String(props.accountId ?? "");
  previewLoading.value = true;
  previewMode.value = lockCurrentPreset ? "preset" : "any";
  try {
    const payload = lockCurrentPreset && selectedPresetId.value ? { preset_id: selectedPresetId.value } : {};
    const preview = await previewAccountAPSDevice(props.accountId, payload, props.csrfToken);
    if (!alive || String(props.accountId ?? "") !== targetId) return;
    pendingPreview.value = preview;
    if (preview.presetId) selectedPresetId.value = preview.presetId;
    if (preview.deviceName) deviceNameInput.value = preview.deviceName;
  } catch (err) {
    if (alive && String(props.accountId ?? "") === targetId) emit("error", err);
  } finally {
    if (alive && String(props.accountId ?? "") === targetId) previewLoading.value = false;
  }
}

function buildIdentityPayload({ confirmReplace = false } = {}) {
  const body = {};
  const presetId = pendingPreview.value?.presetId || selectedPresetId.value;
  if (presetId) body.preset_id = presetId;
  const trimmedName = deviceNameInput.value.trim();
  if (trimmedName) body.device_name = trimmedName;
  else if (pendingPreview.value?.deviceName) body.device_name = pendingPreview.value.deviceName;
  if (pendingPreview.value?.serialNumber) body.serial_number = pendingPreview.value.serialNumber;
  if (pendingPreview.value?.identifierB64) body.identifier_b64 = pendingPreview.value.identifierB64;
  else if (requiresReplaceConfirm.value && replaceUnlocked.value) body.regenerate_identity = true;
  if (confirmReplace) body.confirm_replace = true;
  return body;
}

async function saveSelectedIdentity() {
  const targetId = String(props.accountId ?? "");
  let confirmReplace = false;
  if (requiresReplaceConfirm.value) {
    if (!replaceUnlocked.value) {
      const ok = await askReplaceConfirmation();
      if (!ok || !alive || String(props.accountId ?? "") !== targetId) return;
      replaceUnlocked.value = true;
    }
    confirmReplace = true;
  }
  if (!alive || String(props.accountId ?? "") !== targetId) return;
  saveLoading.value = true;
  try {
    const payload = buildIdentityPayload({ confirmReplace });
    const updated = await updateAccountAPSDeviceIdentity(targetId, payload, props.csrfToken);
    if (!alive || String(props.accountId ?? "") !== targetId) return;
    pendingPreview.value = null;
    replaceUnlocked.value = false;
    ElMessage.success(
      confirmReplace
        ? tt("已更换虚拟设备身份，请重新准备推送证书", "Virtual device replaced; please re-provision push certificate")
        : tt("虚拟设备身份已保存", "Virtual device identity saved"),
    );
    emit("status-patched", updated);
  } catch (err) {
    if (alive && String(props.accountId ?? "") === targetId) emit("error", err);
  } finally {
    if (alive && String(props.accountId ?? "") === targetId) saveLoading.value = false;
  }
}

async function prepareProvisionPayload() {
  const targetId = String(props.accountId ?? "");
  if (isReplaceLocked.value) return {};
  if (!hasPendingChanges.value && props.status?.hasNativeDevice) return {};
  let confirmReplace = false;
  if (requiresReplaceConfirm.value && hasPendingChanges.value) {
    if (!replaceUnlocked.value) {
      const ok = await askReplaceConfirmation(tt("确认更换设备并重新准备证书", "Confirm Replace & Re-provision"));
      if (!ok || !alive || String(props.accountId ?? "") !== targetId) return null;
      replaceUnlocked.value = true;
    }
    confirmReplace = true;
  }
  if (!alive || String(props.accountId ?? "") !== targetId) return null;
  return buildIdentityPayload({ confirmReplace });
}

function clearSavedPreviewState() {
  pendingPreview.value = null;
  replaceUnlocked.value = false;
}

defineExpose({ prepareProvisionPayload, clearSavedPreviewState, rollRandomPreview });
</script>

<style scoped>
.aps-vd-box {
  margin-top: 12px;
  padding: 14px 16px;
  border-radius: 16px;
  display: flex;
  flex-direction: column;
  gap: 10px;
}
.aps-vd-head { display: flex; align-items: flex-start; justify-content: space-between; flex-wrap: wrap; gap: 8px; }
.aps-vd-head__title-wrap { display: flex; flex-direction: column; gap: 4px; min-width: 0; }
.aps-vd-kicker { font-size: 11px; font-weight: 700; letter-spacing: 0.04em; color: var(--lg-text-subtle, var(--muted)); }
.aps-vd-title-row { display: flex; align-items: center; flex-wrap: wrap; gap: 6px; }
.aps-vd-title { font-size: 13.5px; color: var(--lg-text-strong, var(--ink)); }
.aps-vd-pill {
  display: inline-flex;
  align-items: center;
  padding: 2px 8px;
  border-radius: 999px;
  font-size: 11px;
  font-weight: 600;
  color: var(--lg-text-subtle, var(--muted));
  background: var(--lg-fill-2, rgba(148, 163, 184, 0.14));
  border: 1px solid var(--lg-row-divider, var(--line-soft));
}
.aps-vd-pill.is-primary { color: var(--el-color-primary); background: color-mix(in srgb, var(--el-color-primary) 12%, transparent); }
.aps-vd-pill.is-success { color: var(--el-color-success); background: color-mix(in srgb, var(--el-color-success) 12%, transparent); }
.aps-vd-pill.is-warn { color: var(--el-color-warning); background: color-mix(in srgb, var(--el-color-warning) 14%, transparent); }
.aps-vd-preview-grid { display: grid; grid-template-columns: repeat(3, minmax(0, 1fr)); gap: 8px; }
.aps-vd-meta {
  min-width: 0;
  padding: 8px 10px;
  border-radius: 10px;
  display: flex;
  flex-direction: column;
  gap: 3px;
}
.aps-vd-meta__label, .aps-vd-label { font-size: 11.5px; color: var(--lg-text-subtle, var(--muted)); }
.aps-vd-meta__val { font-size: 12.5px; color: var(--lg-text-strong, var(--ink)); overflow: hidden; text-overflow: ellipsis; white-space: nowrap; }
.aps-vd-lock-banner, .aps-vd-warn-banner {
  padding: 8px 10px;
  border-radius: 10px;
  font-size: 12px;
  line-height: 1.5;
  color: var(--lg-text-subtle, var(--muted));
  border: 1px dashed var(--lg-row-divider, var(--line-soft));
}
.aps-vd-warn-banner {
  color: var(--el-color-warning);
  border-color: color-mix(in srgb, var(--el-color-warning) 45%, transparent);
  background: color-mix(in srgb, var(--el-color-warning) 8%, transparent);
}
.aps-vd-controls { display: flex; flex-direction: column; gap: 10px; }
.aps-vd-form-grid { display: grid; grid-template-columns: minmax(0, 1.4fr) minmax(0, 1fr); gap: 10px; }
.aps-vd-field { min-width: 0; display: flex; flex-direction: column; gap: 5px; }
.aps-vd-eval-note { margin: 0; font-size: 11.5px; line-height: 1.5; color: var(--lg-text-subtle, var(--muted)); }
.aps-vd-actions { display: flex; align-items: center; flex-wrap: wrap; gap: 8px; }
@media (max-width: 768px) {
  .aps-vd-preview-grid, .aps-vd-form-grid { grid-template-columns: minmax(0, 1fr); }
}
</style>
