<template>
  <div class="device-onboard-form">
    <RequestAlert v-if="error" :error="error" closable @close="error = null" />

    <el-steps :active="activeStep" finish-status="success" simple class="device-onboard-form__steps">
      <el-step :title="tt('填写账号', 'Credentials')" />
      <el-step :title="tt('安全验证', '2FA Verify')" />
      <el-step :title="tt('完成接入', 'Ready')" />
    </el-steps>

    <el-form
      v-if="stage === 'credentials'"
      label-position="top"
      :disabled="submitting"
      class="device-onboard-form__body"
      @submit.prevent="startOnboard"
    >
      <p class="field-help">
        {{ tt("模拟现代 Mac 受信任设备直连 Apple 服务，免填 IMAP 与 App 专用密码；中断后输入原账号即可续接。", "Connects directly as a trusted Mac without IMAP or App-Specific Passwords; re-enter credentials to resume interrupted setup.") }}
      </p>

      <div class="form-grid">
        <el-form-item class="form-span" :label="t('accountsSec.form.onboardRoleLabel', {}, '账号角色')">
          <el-segmented
            v-model="accountRole"
            :options="[
              { label: tt('iCloud 主号（独立订阅 / 家庭共享）', 'iCloud Primary (Standalone / Family Organizer)'), value: 'primary' },
              { label: tt('iCloud 子号（加入家庭共享）', 'iCloud Member (Join Family Sharing)'), value: 'member' },
            ]"
            block
          />
          <p class="field-help">
            {{
              accountRole === "member"
                ? tt("子号接入后可一键加入主号家庭并切换共享存储或个人免费 5 GB。", "Members can join an organizer family pool or switch to personal free 5 GB.")
                : tt("主号可管理 5 GB / 50 GB 套餐、开启家庭共享池并拉入子号。", "Primary accounts can manage 5 GB / 50 GB plans and share storage with members.")
            }}
          </p>
        </el-form-item>

        <el-form-item :label="tt('Apple ID 账号', 'Apple ID Email')" required>
          <el-input
            v-model="appleLoginId"
            type="email"
            :placeholder="t('accountsSec.form.onboardEmailPlaceholder', {}, 'name@icloud.com 或其他 Apple ID 邮箱')"
            autocomplete="username"
          />
        </el-form-item>

        <el-form-item :label="tt('Apple 账户密码', 'Apple Account Password')" required>
          <el-input
            v-model="password"
            type="password"
            show-password
            :placeholder="enableAutoLogin ? tt('加密托管用于自动续签保活', 'Encrypted for automatic session renewal') : tt('仅本次登录使用，不保存', 'Used once for sign-in, not stored')"
            autocomplete="current-password"
          />
        </el-form-item>

        <el-form-item class="form-span" :label="t('accountsSec.form.nameLabel', {}, '备注名称（可选）')">
          <el-input
            v-model="name"
            maxlength="80"
            show-word-limit
            :placeholder="t('accountsSec.form.namePlaceholder', {}, '可选，例如：美区主号-01')"
          />
        </el-form-item>

        <div class="form-span switch-field switch-field--compact lg-crystal-subrow">
          <div>
            <strong>{{ tt("自动续签保活", "Auto-Keepalive") }}</strong>
            <p>{{ tt("登录完成后由本机受信任设备自动无感续期会话与收件凭据（推荐）", "Automatically renews sessions via the local trusted device (recommended)") }}</p>
          </div>
          <el-switch v-model="enableAutoLogin" inline-prompt :active-text="tt('开启', 'On')" :inactive-text="tt('关闭', 'Off')" />
        </div>

        <div class="form-span auto-device-banner lg-crystal-subrow">
          <div class="auto-device-banner__head">
            <div class="auto-device-banner__title-wrap">
              <strong>{{ t('accountsSec.form.onboardAutoDeviceLabel') }}</strong>
              <span v-if="devicePresetMode === 'auto'" class="lg-badge lg-badge--ok">
                {{ randomPreviewLoading ? tt("预抽中…", "Rolling…") : (randomPreview?.displayName || currentPreset?.displayLabel || tt("自动均衡", "Auto")) }}
              </span>
              <span v-else class="lg-badge lg-badge--info">
                {{ currentPreset?.displayLabel || devicePresetId }}
              </span>
            </div>
            <div class="auto-device-banner__actions">
              <el-button
                v-if="devicePresetMode === 'auto'"
                size="small"
                plain
                :loading="randomPreviewLoading"
                @click="fetchRandomPreview()"
              >
                {{ t('accountsSec.form.onboardAutoDeviceChange') }}
              </el-button>
              <el-switch
                :model-value="devicePresetMode === 'auto'"
                inline-prompt
                :active-text="tt('自动', 'Auto')"
                :inactive-text="tt('手动', 'Manual')"
                @change="toggleAutoDeviceMode"
              />
            </div>
          </div>
          <p v-if="devicePresetMode === 'auto' && randomPreviewLoading && !randomPreview" class="field-help auto-device-banner__hint">
            {{ t('accountsSec.form.onboardPreviewLoading') }}
          </p>
          <p v-else-if="devicePresetMode === 'auto' && randomPreviewError" class="field-help auto-device-banner__hint">
            {{ t('accountsSec.form.onboardPreviewFailed') }}
          </p>
          <div v-else-if="devicePresetMode === 'auto' && randomPreview" class="auto-device-preview lg-tabular">
            <div class="auto-device-preview__item">
              <small>{{ t('accountsSec.form.onboardPreviewOs') }}</small>
              <span>macOS {{ randomPreview.osVersion }} ({{ randomPreview.osBuild }})</span>
            </div>
            <div class="auto-device-preview__item">
              <small>{{ t('accountsSec.form.onboardPreviewName') }}</small>
              <span>{{ deviceName || randomPreview.deviceName }}</span>
            </div>
          </div>
          <p v-if="devicePresetMode === 'auto' && randomPreview" class="field-help auto-device-banner__hint">
            {{ tt("序列号与 MAC 地址会在创建时由后端自动生成并固化；这里仅预览机型、系统和设备名。", "The server generates and pins the serial and MAC when the device is created; this preview shows only the model, OS, and device name.") }}
          </p>
          <p v-if="devicePresetMode !== 'auto' || (!randomPreviewLoading && !randomPreviewError && !randomPreview)" class="field-help auto-device-banner__hint">
            {{ t('accountsSec.form.onboardManualDeviceHint') }}
          </p>
        </div>

        <details class="form-span onboard-advanced lg-crystal-subrow" :open="proxyEnabled || devicePresetMode === 'manual'">
          <summary class="onboard-advanced__summary">
            {{ tt("高级选项：虚拟 Mac 机型、区域与独立代理", "Advanced: Virtual Mac Model, Region & Proxy") }}
            <span class="onboard-advanced__badge">
              {{ devicePresetMode === 'auto' ? `${tt("自动", "Auto")} · ${randomPreview?.displayName || currentPreset?.displayLabel || "Intel Mac"}` : (currentPreset?.displayLabel || devicePresetId) }} · {{ region === "cn" ? tt("中国大陆", "Mainland China") : tt("自动区域", "Auto Region") }}{{ proxyEnabled ? tt(" · 已启代理", " · Proxy On") : "" }}
            </span>
          </summary>

          <div class="form-grid onboard-advanced__grid">
            <el-form-item :label="t('accountsSec.form.onboardPresetLabel', {}, '虚拟设备机型与系统版本')">
              <div style="display: flex; gap: 8px; width: 100%">
                <el-select v-model="selectedPresetOption" style="flex: 1; min-width: 0" @change="onSelectPresetOption">
                  <el-option
                    :label="t('accountsSec.form.onboardAutoDeviceOpt')"
                    :value="AUTO_DEVICE_PRESET_VALUE"
                  />
                  <el-option
                    v-for="preset in verifiedDevicePresets"
                    :key="preset.presetId"
                    :label="formatOnboardPresetLabel(preset)"
                    :value="preset.presetId"
                  />
                  <el-option
                    v-for="preset in unverifiedDevicePresets"
                    :key="preset.presetId"
                    :label="formatOnboardPresetLabel(preset)"
                    :value="preset.presetId"
                    disabled
                  />
                </el-select>
                <el-button plain :loading="randomPreviewLoading" @click="rollRandomOnboardDevice">
                  {{ t('accountsSec.form.onboardAutoDeviceChange') }}
                </el-button>
              </div>
              <p class="field-help form-hint" style="margin: 4px 0 0">
                {{ devicePresetMode === 'auto' ? t('accountsSec.form.onboardAutoDeviceHint') : t('accountsSec.form.onboardManualDeviceHint') }}
              </p>
            </el-form-item>

            <el-form-item :label="tt('显示在 Apple 账户中的设备名', 'Device Name in Apple Account')">
              <el-select
                v-model="deviceName"
                filterable
                allow-create
                default-first-option
                style="width: 100%"
                :placeholder="tt('选择或输入自定义设备名', 'Select or enter custom device name')"
                @change="userTouchedDeviceName = true"
              >
                <el-option v-for="item in suggestedDeviceNames" :key="item" :label="item" :value="item" />
              </el-select>
            </el-form-item>

            <el-form-item class="form-span" :label="tt('账户区域', 'Account Region')">
              <el-select v-model="region" style="width: 100%">
                <el-option :label="tt('全球 / 自动识别（含云上贵州自动跳转）', 'Global / Auto-detect (auto-routes Mainland China)')" value="global" />
                <el-option :label="tt('固定中国大陆（icloud.com.cn）', 'Mainland China (icloud.com.cn)')" value="cn" />
              </el-select>
            </el-form-item>

            <section class="form-span proxy-card proxy-card--compact lg-crystal-subrow">
              <div class="switch-field switch-field--compact lg-crystal-subrow">
                <div>
                  <strong>{{ t("accountsSec.form.proxyTitle", {}, "独立出口代理（可选）") }}</strong>
                  <p>{{ tt("为该账号单独指定 socks5 / http 出口代理", "Assign a dedicated socks5 / http proxy to this account") }}</p>
                </div>
                <el-switch v-model="proxyEnabled" inline-prompt :active-text="tt('开启', 'On')" :inactive-text="tt('关闭', 'Off')" />
              </div>
              <div v-if="proxyEnabled" class="proxy-fields" style="margin-top: 10px">
                <el-form-item :label="t('accountsSec.form.proxyUrlLabel', {}, '代理地址')" required>
                  <el-input v-model="proxyEndpoint" placeholder="socks5://user:pass@host:1080" autocomplete="off" />
                </el-form-item>
                <el-form-item :label="tt('前置代理（可选）', 'Upstream Proxy (Optional)')">
                  <el-input v-model="proxyUpstream" :placeholder="tt('可选，留空直连', 'Optional; leave blank for direct')" autocomplete="off" />
                </el-form-item>
              </div>
            </section>
          </div>
        </details>
      </div>

      <div class="form-actions">
        <el-button :disabled="submitting" @click="$emit('cancel')">{{ tt("取消", "Cancel") }}</el-button>
        <el-button type="primary" native-type="submit" :loading="submitting">
          {{ t("accountsSec.form.onboardSubmit", {}, "一键接入并登录") }}
        </el-button>
      </div>
    </el-form>

    <div v-else-if="stage === 'verify'" class="device-onboard-form__body">
      <el-alert
        type="info"
        :closable="false"
        show-icon
        :title="tt('账号 {email} 已就绪，请完成一次安全验证以绑定虚拟 Mac 受信任设备。', 'Account {email} is ready; complete 2FA once to bind the virtual trusted Mac.', { email: createdAccount?.email || appleLoginId })"
      />

      <div v-if="steps.length" class="device-onboard-form__pipeline">
        <el-tag
          v-for="(item, idx) in steps"
          :key="idx"
          :type="item.status === 'completed' || item.status === 'done' ? 'success' : item.status === 'failed' ? 'danger' : item.status === 'action_required' ? 'warning' : 'info'"
          size="small"
          effect="plain"
        >
          {{ onboardStepLabel(item.id || item.label || item.step) }}: {{ onboardStepStatusLabel(item.status) }}
        </el-tag>
      </div>

      <el-alert
        v-if="onboardOwnerBanner"
        :type="onboardOwnerBanner.type"
        :closable="false"
        show-icon
        :title="onboardOwnerBanner.title"
        :description="onboardOwnerBanner.description"
        style="margin-top: 8px"
      />

      <el-form label-position="top" :disabled="submitting" style="margin-top: 8px" @submit.prevent="submitVerify">
        <AppleTwoFactorVerifyFields
          v-model:method="verifyMethod"
          v-model:phone-id="selectedPhoneId"
          v-model:code="verifyCode"
          :verification="verification"
          :always-show-method-controls="true"
          :show-owner-alerts="false"
          method-control="radio"
          :method-label="tt('验证方式', 'Verification Method')"
          device-method-value="trusted_device"
          :device-option-label="tt('受信任设备 6 位码', 'Trusted Device 6-Digit Code')"
          :sms-option-label="tt('受信任手机号短信', 'Trusted Phone SMS')"
          :allow-circle="true"
          :circle-option-label="tt('跨设备配对', 'Cross-Device Pairing')"
          :phone-label="tt('选择受信任手机号', 'Trusted Phone Number')"
          :require-phone-for-request="true"
          :device-request-label="tt('重新推送设备验证码', 'Resend Device Code')"
          action-button-size="small"
          :loading="submitting"
          :requesting-code="requestingCode"
          :local-code-loading="localCodeFilling"
          :request-after="requestAfter"
          :local-code-button-label="tt('填入本机 6 位码', 'Fill Local 6-Digit Code')"
          :code-label="tt('6 位数字验证码', '6-Digit Verification Code')"
          :code-required="true"
          :code-placeholder="tt('请输入 6 位验证码', 'Enter 6-digit code')"
          @request-code="requestCode"
          @fill-local-code="fillOnboardLocalCode"
        >
          <template #circle>
            <p class="field-help">{{ tt("发起配对后，在已登录该账号的其他 Apple 设备上允许并输入 6 位配对码。", "Start pairing, then approve and enter the 6-digit pairing code on another signed-in Apple device.") }}</p>
            <div style="margin: 8px 0 10px; display: flex; align-items: center; gap: 8px; flex-wrap: wrap">
              <el-button size="small" :loading="circleStarting" @click="startCircle">{{ tt("发起配对请求", "Start Pairing") }}</el-button>
              <el-tag v-if="circleId" type="success" size="small" effect="plain">{{ tt("配对会话已建立", "Pairing Session Ready") }}</el-tag>
              <el-tag v-if="circleWaitingApproval" type="warning" size="small" effect="plain">{{ tt("等待对端设备确认…", "Waiting for peer device…") }}</el-tag>
            </div>
            <el-form-item :label="tt('6 位配对码', '6-Digit Pairing Code')">
              <el-input v-model="pairingCode" maxlength="6" inputmode="numeric" placeholder="000000" />
            </el-form-item>
          </template>
        </AppleTwoFactorVerifyFields>

        <div class="form-actions">
          <el-button :disabled="submitting" @click="goDetail">{{ tt("稍后在详情页完成", "Finish Later in Details") }}</el-button>
          <el-button type="primary" :loading="submitting" @click="verifyMethod === 'circle' ? submitCircle() : submitVerify()">
            {{ verifyMethod === "circle" ? tt("提交配对码", "Submit Pairing Code") : tt("完成验证并上线", "Verify & Activate") }}
          </el-button>
        </div>
      </el-form>
    </div>

    <div v-else class="device-onboard-form__body">
      <el-alert
        v-if="mailboxBootstrapWarning"
        type="warning"
        :closable="false"
        show-icon
        class="device-onboard-form__bootstrap-warning"
        :title="tt('原生设备认证已成功保存，无需重新登录', 'Native device authentication saved — no re-login needed')"
        :description="mailboxBootstrapWarningDescription"
      />
      <el-result
        icon="success"
        :title="tt('账号已接入并完成设备绑定', 'Account Connected & Device Bound')"
        :sub-title="tt('{email} 已上线，可直接管理隐私邮箱、5GB/50GB 套餐或家庭共享。', '{email} is online and ready for Hide My Email, iCloud+ plans, or Family Sharing.', { email: createdAccount?.email || appleLoginId })"
      >
        <template #extra>
          <el-button type="primary" @click="goDetail">{{ tt("进入账号详情", "Open Account Details") }}</el-button>
        </template>
      </el-result>
    </div>
  </div>
</template>

<script setup>
import { computed, onBeforeUnmount, onMounted, ref } from "vue";
import { useRouter } from "vue-router";
import { ElMessage } from "element-plus";
import AppleTwoFactorVerifyFields from "./AppleTwoFactorVerifyFields.vue";
import RequestAlert from "./RequestAlert.vue";
import {
  AUTO_DEVICE_PRESET_VALUE,
  formatOnboardPresetLabel,
  getFallbackDevicePresets,
  onboardStepLabel,
  onboardStepStatusLabel,
  pickRandomOnboardDevice,
  sanitizeSuggestedDeviceNames,
} from "./devices/deviceOnboardHelpers.js";
import * as i18nMod from "../i18n/index.js";
import { normalizeNativeAuthError, resolveTwoFactorOwnerBanner } from "../utils/twoFactorCopy.js";
import {
  generateAccountDeviceCode,
  getAccountCircleLoginStatus,
  getAppleDevicePresets,
  onboardAppleDeviceAccount,
  previewRandomAppleDevice,
  requestAuthChallengeCode,
  startAccountCircleLogin,
  submitAccountCirclePairing,
  verifyAppleDeviceOnboard,
} from "../api/admin.js";

const _i18n = typeof i18nMod !== "undefined" && typeof i18nMod.useI18n === "function" ? i18nMod.useI18n() : null;
const t = (key, params = {}, fallback = "") => (_i18n ? _i18n.t(key, params, fallback) : fallback || key);
const tt = (zh, en, params = {}) => (_i18n ? _i18n.tt(zh, en, params) : zh);

const props = defineProps({
  csrfToken: { type: String, default: "" },
  initialRole: { type: String, default: "primary" },
});
const emit = defineEmits(["cancel", "completed"]);

const router = useRouter();
const stage = ref("credentials");
const submitting = ref(false);
const requestingCode = ref(false);
const localCodeFilling = ref(false);
const circleStarting = ref(false);
const circleWaitingApproval = ref(false);
const error = ref(null);

const devicePresets = ref(getFallbackDevicePresets());
const devicePresetMode = ref("auto");
const devicePresetId = ref(AUTO_DEVICE_PRESET_VALUE);
const randomPreview = ref(null);
const randomPreviewLoading = ref(false);
const randomPreviewError = ref(false);
const userTouchedDeviceName = ref(false);
const accountRole = ref(props.initialRole === "member" ? "member" : "primary");
const appleLoginId = ref("");
const password = ref("");
const name = ref("");
const deviceName = ref("");
const region = ref("global");
const enableAutoLogin = ref(true);
const proxyEnabled = ref(false);
const proxyEndpoint = ref("");
const proxyUpstream = ref("");

let unmounted = false;
let circlePollTimer = null;
let previewReqSeq = 0;

function stopCirclePoll() {
  if (circlePollTimer) {
    clearTimeout(circlePollTimer);
    circlePollTimer = null;
  }
}

const verifiedDevicePresets = computed(() =>
  devicePresets.value.filter((p) => p.apsVerified !== false && p.gsaInitVerified !== false),
);
const unverifiedDevicePresets = computed(() =>
  devicePresets.value.filter((p) => p.apsVerified === false || p.gsaInitVerified === false),
);
const selectedPresetOption = computed({
  get: () => (devicePresetMode.value === "auto" ? AUTO_DEVICE_PRESET_VALUE : devicePresetId.value),
  set: (val) => {
    if (val === AUTO_DEVICE_PRESET_VALUE || !val) {
      devicePresetMode.value = "auto";
      devicePresetId.value = AUTO_DEVICE_PRESET_VALUE;
    } else {
      devicePresetMode.value = "manual";
      devicePresetId.value = String(val);
    }
  },
});

const currentPreset = computed(() => {
  if (devicePresetMode.value === "auto" && randomPreview.value?.presetId) {
    return devicePresets.value.find((p) => p.presetId === randomPreview.value.presetId) || {
      presetId: randomPreview.value.presetId,
      displayLabel: randomPreview.value.displayName,
      suggestedNames: [randomPreview.value.deviceName].filter(Boolean),
    };
  }
  return devicePresets.value.find((p) => p.presetId === devicePresetId.value) || devicePresets.value[0];
});
const suggestedDeviceNames = computed(() => {
  const base = sanitizeSuggestedDeviceNames(currentPreset.value?.suggestedNames);
  const previewName = String(randomPreview.value?.deviceName || "").trim();
  if (previewName && !base.includes(previewName)) return [previewName, ...base];
  return base;
});

function handlePresetChange() {
  if (userTouchedDeviceName.value) return;
  const allPresetDefaults = new Set(devicePresets.value.flatMap((p) => sanitizeSuggestedDeviceNames(p.suggestedNames)));
  if (!deviceName.value.trim() || allPresetDefaults.has(deviceName.value.trim())) {
    deviceName.value = suggestedDeviceNames.value[0] || "MacBook Pro";
  }
}

async function fetchRandomPreview({ presetId = AUTO_DEVICE_PRESET_VALUE, keepCustomName = false } = {}) {
  const seq = ++previewReqSeq;
  randomPreviewLoading.value = true;
  randomPreviewError.value = false;
  try {
    const res = await previewRandomAppleDevice({ region: region.value, presetId });
    if (unmounted || seq !== previewReqSeq) return;
    randomPreview.value = res;
    if (!keepCustomName || !userTouchedDeviceName.value) {
      userTouchedDeviceName.value = false;
      if (res.deviceName) deviceName.value = res.deviceName;
    }
  } catch {
    if (unmounted || seq !== previewReqSeq) return;
    randomPreviewError.value = true;
    if (!randomPreview.value) {
      const picked = pickRandomOnboardDevice(devicePresets.value);
      if (picked && !deviceName.value.trim()) {
        deviceName.value = picked.deviceName;
      }
    }
  } finally {
    if (!unmounted && seq === previewReqSeq) randomPreviewLoading.value = false;
  }
}

function toggleAutoDeviceMode(enabled) {
  if (enabled) {
    devicePresetMode.value = "auto";
    devicePresetId.value = AUTO_DEVICE_PRESET_VALUE;
    userTouchedDeviceName.value = false;
    void fetchRandomPreview();
  } else {
    devicePresetMode.value = "manual";
    const fallbackId = randomPreview.value?.presetId || verifiedDevicePresets.value[0]?.presetId || devicePresets.value[0]?.presetId || "";
    devicePresetId.value = fallbackId;
    handlePresetChange();
  }
}

function onSelectPresetOption(value) {
  if (value === AUTO_DEVICE_PRESET_VALUE || !value) {
    devicePresetMode.value = "auto";
    devicePresetId.value = AUTO_DEVICE_PRESET_VALUE;
    userTouchedDeviceName.value = false;
    void fetchRandomPreview();
    return;
  }
  devicePresetMode.value = "manual";
  devicePresetId.value = String(value);
  userTouchedDeviceName.value = false;
  handlePresetChange();
}

function rollRandomOnboardDevice() {
  devicePresetMode.value = "auto";
  devicePresetId.value = AUTO_DEVICE_PRESET_VALUE;
  userTouchedDeviceName.value = false;
  void fetchRandomPreview();
}

onMounted(async () => {
  const presetsTask = getAppleDevicePresets()
    .then((res) => {
      if (unmounted) return;
      if (Array.isArray(res.items) && res.items.length) {
        devicePresets.value = res.items;
      }
    })
    .catch(() => {
      // Keep verified Intel Mac fallback presets offline.
    });
  await Promise.allSettled([presetsTask, fetchRandomPreview()]);
});

const createdAccount = ref(null);
const challengeId = ref("");
const verification = ref(null);
const steps = ref([]);
const verifyMethod = ref("trusted_device");
const selectedPhoneId = ref(0);
const verifyCode = ref("");
const circleId = ref("");
const pairingCode = ref("");
const requestAfter = ref(null);
const mailboxBootstrapWarning = ref("");

function extractOnboardMailboxWarning(res) {
  return String(
    res?.mailboxBootstrapWarning ||
      res?.mailbox_bootstrap_warning ||
      res?.verification?.mailboxBootstrapWarning ||
      res?.verification?.mailbox_bootstrap_warning ||
      "",
  ).trim();
}

const mailboxBootstrapWarningDescription = computed(() => {
  const warning = mailboxBootstrapWarning.value;
  if (!warning) return "";
  const normalized = warning.replace(/[。！!]+$/, "");
  const hasGuidance =
    warning.includes("无需重") ||
    warning.includes("不需要重") ||
    warning.includes("邮箱开通");
  if (hasGuidance) {
    return tt(
      warning,
      `First @icloud.com mailbox activation was deferred (${normalized}). You can complete it with one click later on the Mail Setup page without signing in again.`,
    );
  }
  return tt(
    `${normalized}。首个 @icloud.com 邮箱可稍后在账号详情的邮箱开通页一键完成，不需要重新登录。`,
    `First @icloud.com mailbox activation was deferred (${normalized}). You can complete it with one click later on the Mail Setup page without signing in again.`,
  );
});

onBeforeUnmount(() => {
  unmounted = true;
  stopCirclePoll();
  password.value = "";
  verifyCode.value = "";
  pairingCode.value = "";
});

const activeStep = computed(() => (stage.value === "credentials" ? 0 : stage.value === "verify" ? 1 : 3));
const trustedPhones = computed(() => {
  const list = verification.value?.trusted_phones || verification.value?.trustedPhones || verification.value?.phones || [];
  return Array.isArray(list) ? list : [];
});
const noTrustedDevices = computed(() => Boolean(verification.value?.no_trusted_devices ?? verification.value?.noTrustedDevices));
const phoneDiscoveryDegraded = computed(() => Boolean(verification.value?.phone_discovery_degraded ?? verification.value?.phoneDiscoveryDegraded));
const trustedDeviceNames = computed(() => {
  const list = verification.value?.trusted_device_names || verification.value?.trustedDeviceNames || [];
  return Array.isArray(list) ? list : [];
});
const trustedDeviceCount = computed(() => Number(verification.value?.trusted_device_count ?? verification.value?.trustedDeviceCount ?? 0));
const verificationOwner = computed(() => verification.value?.verification_owner || verification.value?.verificationOwner || "");
const onboardOwnerBanner = computed(() =>
  resolveTwoFactorOwnerBanner({
    owner: verificationOwner.value,
    noTrustedDevices: noTrustedDevices.value,
    hasPhones: trustedPhones.value.length > 0,
    phoneDiscoveryDegraded: phoneDiscoveryDegraded.value,
    trustedDeviceNames: trustedDeviceNames.value,
    trustedDeviceCount: trustedDeviceCount.value,
    contextAction: tt("完成绑定", "complete binding"),
    externalLeadText: tt("首次绑定尚未登记本机虚拟设备。", "First-time binding has not registered this virtual device yet."),
    treatDeviceInfoAsExternal: true,
  }),
);

function syncVerificationMeta(nextVerification) {
  requestAfter.value = nextVerification?.request_after || nextVerification?.requestAfter || null;
  const preferredMethod = nextVerification?.method || nextVerification?.verification_method || "";
  verifyMethod.value = preferredMethod === "sms" || (noTrustedDevices.value && trustedPhones.value.length > 0) ? "sms" : "trusted_device";
  selectedPhoneId.value = nextVerification?.selected_phone_id || nextVerification?.selectedPhoneId || trustedPhones.value[0]?.id || 0;
}

async function startOnboard() {
  if (unmounted || submitting.value) return;
  error.value = null;
  mailboxBootstrapWarning.value = "";
  if (!appleLoginId.value.trim() || !password.value) {
    error.value = new Error(tt("请填写 Apple ID 账号和密码", "Enter your Apple ID and password"));
    return;
  }
  if (proxyEnabled.value && !proxyEndpoint.value.trim()) {
    error.value = new Error(tt("启用代理时请填写代理地址", "Enter a proxy URL when proxy is enabled"));
    return;
  }
  submitting.value = true;
  try {
    const resolvedPresetId = devicePresetMode.value === "auto"
      ? (randomPreview.value?.presetId || AUTO_DEVICE_PRESET_VALUE)
      : devicePresetId.value;
    const resolvedDeviceName = deviceName.value.trim() || randomPreview.value?.deviceName || suggestedDeviceNames.value[0] || "";
    const payload = {
      apple_login_id: appleLoginId.value.trim(),
      password: password.value,
      name: name.value.trim(),
      device_preset_id: resolvedPresetId,
      device_name: resolvedDeviceName,
      region: region.value,
      enable_auto_login: enableAutoLogin.value,
      account_role: accountRole.value,
    };
    if (proxyEnabled.value) {
      payload.proxy = { enabled: true, endpoint: proxyEndpoint.value.trim(), upstream: proxyUpstream.value.trim() };
    }
    const res = await onboardAppleDeviceAccount(payload, props.csrfToken);
    if (unmounted) return;
    password.value = "";
    createdAccount.value = res.account;
    steps.value = res.steps || [];
    if ((res.status === "two_factor_required" || res.status === "verification_required") && res.challengeId) {
      challengeId.value = res.challengeId;
      verification.value = res.verification;
      syncVerificationMeta(res.verification);
      stage.value = "verify";
    } else {
      mailboxBootstrapWarning.value = extractOnboardMailboxWarning(res);
      stage.value = "done";
      ElMessage.success(t("accountsSec.form.onboardDoneToast", {}, "Apple 账号接入成功"));
      emit("completed", res.account);
    }
  } catch (e) {
    if (unmounted) return;
    error.value = normalizeNativeAuthError(e, {
      action: "login",
      method: verifyMethod.value,
      localCodeEligible: Boolean(verification.value?.local_code_eligible ?? verification.value?.localCodeEligible),
      hasPhones: trustedPhones.value.length > 0,
    });
  } finally {
    if (!unmounted) {
      password.value = "";
      submitting.value = false;
    }
  }
}

async function requestCode(method) {
  if (unmounted || requestingCode.value || submitting.value || !createdAccount.value?.id || !challengeId.value) return;
  const challenge = challengeId.value;
  const current = () => !unmounted && stage.value === "verify" && challengeId.value === challenge;
  error.value = null;
  requestingCode.value = true;
  try {
    const res = await requestAuthChallengeCode(
      challengeId.value,
      { method, phone_id: method === "sms" ? selectedPhoneId.value : 0 },
      props.csrfToken,
    );
    if (!current()) return;
    if (res?.requestAfter) requestAfter.value = res.requestAfter;
    verification.value = {
      ...(verification.value || {}),
      verification_owner: res?.verificationOwner || verification.value?.verification_owner,
      local_code_eligible: res?.localCodeEligible ?? verification.value?.local_code_eligible,
      trusted_device_count: res?.trustedDeviceCount ?? verification.value?.trusted_device_count,
      trusted_device_names: res?.trustedDeviceNames?.length ? res.trustedDeviceNames : (verification.value?.trusted_device_names || []),
      no_trusted_devices: res?.noTrustedDevices ?? verification.value?.no_trusted_devices,
      trusted_phones: res?.trustedPhones?.length ? res.trustedPhones : (verification.value?.trusted_phones || []),
      selected_phone_id: res?.selectedPhoneId ?? verification.value?.selected_phone_id,
      method: res?.method || method,
      request_after: res?.requestAfter || verification.value?.request_after,
    };
    if (res?.selectedPhoneId) selectedPhoneId.value = res.selectedPhoneId;
    ElMessage.success(method === "sms" ? tt("已发送短信验证码", "SMS code sent") : tt("已向受信任设备重新推送验证码", "Verification code resent to trusted devices"));
  } catch (e) {
    if (!current()) return;
    error.value = normalizeNativeAuthError(e, {
      action: "request_code",
      method: method || verifyMethod.value,
      localCodeEligible: Boolean(verification.value?.local_code_eligible ?? verification.value?.localCodeEligible),
      hasPhones: trustedPhones.value.length > 0,
    });
  } finally {
    if (!unmounted) requestingCode.value = false;
  }
}

async function fillOnboardLocalCode() {
  if (!createdAccount.value?.id || submitting.value || localCodeFilling.value) return;
  error.value = null;
  localCodeFilling.value = true;
  try {
    const res = await generateAccountDeviceCode(createdAccount.value.id, props.csrfToken);
    if (unmounted) return;
    const generated = String(res?.code || "").trim();
    if (!/^\d{6}$/.test(generated)) throw new Error(tt("本机未返回有效 6 位验证码", "Local device did not return a valid 6-digit code"));
    verifyMethod.value = "trusted_device";
    verifyCode.value = generated;
    ElMessage.success(tt("已填入本机 6 位验证码", "Filled local 6-digit verification code"));
  } catch (e) {
    if (!unmounted) error.value = e;
  } finally {
    if (!unmounted) localCodeFilling.value = false;
  }
}

async function submitVerify() {
  if (unmounted || submitting.value || requestingCode.value) return;
  const challenge = challengeId.value;
  if (!/^\d{6}$/.test(verifyCode.value.trim())) {
    error.value = new Error(tt("请输入 6 位数字验证码", "Enter a 6-digit verification code"));
    return;
  }
  error.value = null;
  submitting.value = true;
  try {
    const res = await verifyAppleDeviceOnboard(
      createdAccount.value.id,
      {
        challenge_id: challengeId.value,
        code: verifyCode.value.trim(),
        method: verifyMethod.value,
        phone_id: verifyMethod.value === "sms" ? selectedPhoneId.value : undefined,
      },
      props.csrfToken,
    );
    if (unmounted || stage.value !== "verify" || challengeId.value !== challenge) return;
    if (
      res?.status === "verification_required" ||
      res?.status === "two_factor_required" ||
      (res?.challengeId && res?.status !== "authenticated" && res?.status !== "ready")
    ) {
      challengeId.value = res.challengeId || challengeId.value;
      if (res.verification) {
        verification.value = res.verification;
        syncVerificationMeta(res.verification);
      }
      verifyCode.value = "";
      ElMessage.info(tt("已完成设备信任，请继续输入用于自动签署 Apple 隐私协议与条款的 6 位验证码", "Device trust established; enter the new 6-digit code to complete Apple privacy & terms repair"));
      return;
    }
    mailboxBootstrapWarning.value = extractOnboardMailboxWarning(res);
    verifyCode.value = "";
    stage.value = "done";
    ElMessage.success(tt("验证通过，设备已绑定上线", "Verified and trusted device activated"));
    emit("completed", createdAccount.value);
  } catch (e) {
    if (unmounted || stage.value !== "verify" || challengeId.value !== challenge) return;
    error.value = normalizeNativeAuthError(e, {
      action: "verify",
      method: verifyMethod.value,
      localCodeEligible: Boolean(verification.value?.local_code_eligible ?? verification.value?.localCodeEligible),
      hasPhones: trustedPhones.value.length > 0,
    });
  } finally {
    if (!unmounted) submitting.value = false;
  }
}

async function startCircle() {
  if (!createdAccount.value?.id || !challengeId.value) return;
  stopCirclePoll();
  circleWaitingApproval.value = false;
  error.value = null;
  circleStarting.value = true;
  try {
    const res = await startAccountCircleLogin(createdAccount.value.id, { challenge_id: challengeId.value }, props.csrfToken);
    if (unmounted) return;
    circleId.value = res.circleId;
    ElMessage.success(tt("已发起配对请求，请在其他受信任设备上允许并输入 6 位配对码", "Pairing started; approve and enter the 6-digit code on another trusted device"));
  } catch (e) {
    if (!unmounted) error.value = e;
  } finally {
    if (!unmounted) circleStarting.value = false;
  }
}

function resolveCirclePollRetryDelayMs(pollErr, failureCount) {
  const explicitMs = Number(pollErr?.retryAfterMs || pollErr?.details?.retry_after_ms || 0);
  const explicitSeconds = Number(
    pollErr?.retryAfterSeconds ||
      pollErr?.details?.retry_after_seconds ||
      pollErr?.details?.retryAfterSeconds ||
      0,
  );
  const retryAfterMs =
    Number.isFinite(explicitMs) && explicitMs > 0
      ? explicitMs
      : Number.isFinite(explicitSeconds) && explicitSeconds > 0
        ? explicitSeconds * 1000
        : 0;
  const backoffMs = Math.min(30_000, 2000 * 2 ** Math.min(4, Math.max(1, failureCount)));
  return Math.max(retryAfterMs, backoffMs);
}

function pollCircleCompletion(accountId, targetCircleId, remaining = 20, failureCount = 0, delayMs = 2000) {
  stopCirclePoll();
  if (unmounted || !targetCircleId || targetCircleId !== circleId.value || stage.value !== "verify") {
    circleWaitingApproval.value = false;
    return;
  }
  if (remaining <= 0) {
    circleWaitingApproval.value = false;
    error.value = new Error(tt("跨设备配对等待超时，请重试或改用 6 位验证码", "Pairing timed out; retry or use a 6-digit code"));
    return;
  }
  circlePollTimer = setTimeout(async () => {
    if (unmounted || targetCircleId !== circleId.value || stage.value !== "verify") return;
    let nextFailureCount = 0;
    let nextDelayMs = 2000;
    try {
      const circleRes = await getAccountCircleLoginStatus(accountId, targetCircleId);
      if (unmounted || targetCircleId !== circleId.value || stage.value !== "verify") return;
      const st = String(circleRes?.status || "");
      if (st === "authenticated" || st === "completed") {
        circleWaitingApproval.value = false;
        mailboxBootstrapWarning.value = extractOnboardMailboxWarning(circleRes);
        pairingCode.value = "";
        stage.value = "done";
        ElMessage.success(tt("跨设备配对与设备绑定已完成", "Cross-device pairing completed"));
        emit("completed", createdAccount.value);
        return;
      }
      if (st === "failed" || st === "expired" || st === "denied") {
        circleWaitingApproval.value = false;
        error.value = new Error(st === "expired" ? tt("配对会话已过期，请重新发起配对", "Pairing session expired; start pairing again") : tt("跨设备配对未通过，请重试或改用验证码", "Pairing failed; retry or use a 6-digit code"));
        return;
      }
    } catch (pollErr) {
      if (unmounted || targetCircleId !== circleId.value || stage.value !== "verify") return;
      const httpStatus = Number(pollErr?.status || 0);
      if (httpStatus === 401 || httpStatus === 403 || httpStatus === 404 || httpStatus === 410 || httpStatus === 422) {
        circleWaitingApproval.value = false;
        if (httpStatus === 404 || httpStatus === 410) {
          error.value = new Error(tt("配对会话已失效，请重新发起配对", "Pairing session expired; start pairing again"));
        } else {
          error.value = pollErr;
        }
        return;
      }
      nextFailureCount = failureCount + 1;
      if (httpStatus === 429 || httpStatus === 502 || httpStatus === 503) {
        nextDelayMs = resolveCirclePollRetryDelayMs(pollErr, nextFailureCount);
      } else {
        nextDelayMs = Math.min(30_000, 2000 * 2 ** Math.min(4, nextFailureCount));
      }
    }
    pollCircleCompletion(accountId, targetCircleId, remaining - 1, nextFailureCount, nextDelayMs);
  }, Math.max(2000, Math.round(Number(delayMs) || 2000)));
}

async function submitCircle() {
  if (!circleId.value || !/^\d{6}$/.test(pairingCode.value.trim())) {
    error.value = new Error(tt("请先发起配对并输入 6 位配对码", "Start pairing and enter a 6-digit pairing code"));
    return;
  }
  error.value = null;
  submitting.value = true;
  const activeCircleId = circleId.value;
  try {
    const res = await submitAccountCirclePairing(
      createdAccount.value.id,
      { challenge_id: challengeId.value, circle_id: activeCircleId, pairing_code: pairingCode.value.trim() },
      props.csrfToken,
    );
    if (unmounted || activeCircleId !== circleId.value || stage.value !== "verify") return;
    const status = String(res?.status || "");
    if (status === "waiting_code_delivery" || status === "pending") {
      circleWaitingApproval.value = true;
      ElMessage.info(tt("配对码已提交，等待受信任设备确认…", "Pairing code submitted; waiting for peer device approval…"));
      pollCircleCompletion(createdAccount.value.id, activeCircleId, 20);
      return;
    }
    if (status === "failed" || status === "expired" || status === "denied") {
      stopCirclePoll();
      circleWaitingApproval.value = false;
      error.value = new Error(tt("跨设备配对未通过，请重试或改用验证码", "Pairing failed; retry or use a 6-digit code"));
      return;
    }
    stopCirclePoll();
    circleWaitingApproval.value = false;
    mailboxBootstrapWarning.value = extractOnboardMailboxWarning(res);
    pairingCode.value = "";
    stage.value = "done";
    ElMessage.success(tt("跨设备配对与设备绑定已完成", "Cross-device pairing completed"));
    emit("completed", createdAccount.value);
  } catch (e) {
    if (!unmounted && activeCircleId === circleId.value) error.value = e;
  } finally {
    if (!unmounted) submitting.value = false;
  }
}

function goDetail() {
  stopCirclePoll();
  if (createdAccount.value?.id) {
    router.push({ name: "account-detail", params: { id: createdAccount.value.id } });
  } else {
    router.push({ name: "accounts" });
  }
}
</script>

<style scoped>
.device-onboard-form__steps { margin-bottom: 12px; padding: 8px 14px; border-radius: 12px; }
.device-onboard-form__body { display: flex; flex-direction: column; gap: 10px; }
.device-onboard-form__bootstrap-warning { max-width: 100%; box-sizing: border-box; overflow-wrap: anywhere; }
.device-onboard-form__pipeline { display: flex; flex-wrap: wrap; gap: 6px; margin-top: 4px; }
.switch-field--compact { padding: 12px 16px; border-radius: 12px; }
.auto-device-banner {
  border-radius: 14px;
  padding: 12px 14px;
  display: flex;
  flex-direction: column;
  gap: 8px;
}
.auto-device-banner__head {
  display: flex;
  align-items: center;
  justify-content: space-between;
  flex-wrap: wrap;
  gap: 8px 12px;
}
.auto-device-banner__title-wrap {
  display: flex;
  align-items: center;
  flex-wrap: wrap;
  gap: 8px;
  font-size: 13px;
  color: var(--lg-text-strong, var(--text));
}
.auto-device-banner__actions {
  display: flex;
  align-items: center;
  gap: 8px;
}
.auto-device-banner__hint { margin: 0; }
.auto-device-preview {
  display: grid;
  grid-template-columns: repeat(auto-fit, minmax(150px, 1fr));
  gap: 8px;
  padding-top: 6px;
  border-top: 1px solid var(--lg-page-card-rim, var(--border));
}
.auto-device-preview__item {
  display: flex;
  flex-direction: column;
  gap: 2px;
  min-width: 0;
}
.auto-device-preview__item small {
  font-size: 11px;
  color: var(--lg-text-subtle, var(--text-secondary));
}
.auto-device-preview__item span,
.auto-device-preview__item code {
  font-size: 12.5px;
  font-weight: 600;
  color: var(--lg-text-strong, var(--text));
  overflow-wrap: anywhere;
}
.onboard-advanced {
  border-radius: 16px;
  padding: 14px 16px;
}
.onboard-advanced__summary {
  display: flex; align-items: center; justify-content: space-between; flex-wrap: wrap;
  gap: 8px; cursor: pointer; font-size: 13px; font-weight: 600; color: var(--text); list-style: none;
}
.onboard-advanced__summary::-webkit-details-marker { display: none; }
.onboard-advanced__badge { font-size: 12px; font-weight: 500; color: var(--text-secondary); }
.onboard-advanced__grid { margin-top: 12px; padding-top: 12px; border-top: 1px solid var(--border); }
.proxy-card--compact { padding: 14px 16px; border-radius: 16px; }
.proxy-fields { display: grid; grid-template-columns: repeat(2, minmax(0, 1fr)); gap: 12px; }
@media (max-width: 720px) { .proxy-fields { grid-template-columns: minmax(0, 1fr); } }
</style>
