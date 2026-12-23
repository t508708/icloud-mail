<template>
  <el-dialog
    append-to-body
    v-model="visibleModel"
    :title="dialogTitle"
    width="min(520px, calc(100vw - 28px))"
    :close-on-click-modal="false"
    destroy-on-close
    @closed="emit('closed')"
  >
    <RequestAlert v-if="loginError" :error="loginError" closable @close="emit('clear-error')" />

    <el-form
      v-if="loginStep === 'login'"
      label-position="top"
      :disabled="loginLoading"
      @submit.prevent="emit('submit-login')"
    >
      <el-alert
        v-if="isRefreshCredentialsMode"
        type="info"
        :closable="false"
        show-icon
        :title="tt('沿用当前虚拟 Mac 原地补全凭据（不新增设备）', 'Refresh credentials in place on current virtual Mac')"
        :description="tt('复用当前已绑定的虚拟 Mac 身份与推送证书补齐设备令牌，原有家庭会话与实时接收连接保持不变。', 'Reuses the bound virtual Mac identity and push certificate without adding extra devices.')"
        class="td-dialog-banner"
      />
      <p class="td-dialog-hint">
        <template v-if="isRefreshCredentialsMode">
          {{ tt("为账号 {account} 原地刷新设备凭据并同步受信任设备登记。", "Refresh device credentials and re-register trusted device for {account}.", { account: accountIdentifier }) }}
        </template>
        <template v-else>
          {{ tt("为账号 {account} 登录原生设备会话，用于同步受信任设备与家庭状态（密码仅本次验证使用）。", "Sign in to native device session for {account} to sync trusted devices and family status.", { account: accountIdentifier }) }}
        </template>
      </p>
      <el-form-item v-if="hasSavedPassword">
        <el-checkbox v-model="savedPasswordToggleModel">
          {{ tt("使用已保存的自动登录密码发起", "Use saved auto-login password") }}
        </el-checkbox>
      </el-form-item>
      <el-form-item v-if="!savedPasswordToggleModel" :label="tt('Apple 账户密码', 'Apple Account Password')" required>
        <el-input
          v-model="passwordModel"
          type="password"
          show-password
          autocomplete="current-password"
          :placeholder="tt('请输入 Apple 账户密码', 'Enter Apple Account password')"
        />
      </el-form-item>
      <el-form-item v-if="hasApsCredential">
        <el-checkbox v-model="localCodeToggleModel">
          {{ tt("优先使用本机受信任虚拟设备静默完成双重认证", "Prefer local virtual trusted device for silent 2FA") }}
        </el-checkbox>
      </el-form-item>
    </el-form>

    <el-form
      v-else
      label-position="top"
      :disabled="loginLoading"
      @submit.prevent="emit('submit-verify')"
    >
      <el-alert
        v-if="verificationOwnerBanner"
        :title="verificationOwnerBanner.title"
        :description="verificationOwnerBanner.description"
        :type="verificationOwnerBanner.type"
        :closable="false"
        show-icon
        class="td-dialog-banner"
      />
      <p v-if="verifyHint" class="td-dialog-hint">{{ verifyHint }}</p>
      <el-form-item :label="tt('验证方式', 'Verification Method')">
        <el-radio-group v-model="verifyMethodModel">
          <el-radio-button v-if="!noTrustedDevices" value="trusted_device">
            {{ localCodeEligible ? tt("本机 / 受信任设备", "Local / Trusted Device") : tt("受信任的 Apple 设备", "Trusted Apple Device") }}
          </el-radio-button>
          <el-radio-button v-if="trustedPhones.length > 0" value="sms">
            {{ tt("短信验证码", "SMS Code") }}
          </el-radio-button>
        </el-radio-group>
        <p v-if="resolvedSmsUnavailableNote" class="td-dialog-hint" style="margin: 6px 0 0">
          {{ resolvedSmsUnavailableNote }}
        </p>
      </el-form-item>
      <el-form-item v-if="verifyMethod === 'trusted_device' && !noTrustedDevices" :label="tt('目标受信任设备', 'Trusted Devices')">
        <div class="td-dialog-device-box">
          <el-tag v-if="localCodeEligible" size="small" type="success" effect="light">
            {{ tt("本机虚拟设备（可离线生成 6 位码）", "Local Virtual Device (offline 6-digit code ready)") }}
          </el-tag>
          <el-tag v-else-if="hasApsCredential" size="small" type="warning" effect="light">
            {{ tt("本机虚拟设备（尚未登记为受信任设备）", "Local Virtual Device (not yet registered)") }}
          </el-tag>
          <el-tag
            v-for="(name, idx) in trustedDeviceNames"
            :key="`${name}-${idx}`"
            size="small"
            type="info"
            effect="plain"
          >
            {{ name }}
          </el-tag>
          <span
            v-if="!localCodeEligible && trustedDeviceNames.length === 0"
            class="td-dialog-hint td-dialog-hint--inline td-tabular-nums"
          >
            {{
              trustedDeviceCount > 0
                ? tt("共 {count} 台受信任设备", "{count} trusted devices on account", { count: trustedDeviceCount })
                : tt("验证码将推送至该账号名下全部受信任设备", "Verification code is pushed to all trusted devices on this account")
            }}
          </span>
        </div>
      </el-form-item>
      <el-form-item v-if="verifyMethod === 'sms' && trustedPhones.length > 0" :label="tt('接收短信的受信任手机号', 'Trusted Phone Number')">
        <el-select v-model="selectedPhoneModel" class="td-dialog-select" :placeholder="tt('请选择接收短信的手机号', 'Select phone number')">
          <el-option
            v-for="p in trustedPhones"
            :key="p.id"
            :label="p.label || p.number || tt('手机号 #{id}', 'Phone #{id}', { id: p.id })"
            :value="p.id"
          />
        </el-select>
      </el-form-item>
      <div class="td-dialog-code-tools">
        <el-button
          v-if="verifyMethod === 'trusted_device' && localCodeEligible"
          size="small"
          type="success"
          plain
          :loading="localCodeLoading"
          :disabled="loginLoading || codeReqLoading"
          @click="emit('fill-local-code')"
        >
          {{ tt("填入本机 6 位码", "Fill Local 6-Digit Code") }}
        </el-button>
        <el-button
          size="small"
          plain
          :loading="codeReqLoading"
          :disabled="loginLoading || !challengeId || (verifyMethod === 'sms' && !selectedPhoneId)"
          @click="emit('request-remote-code')"
        >
          {{ verifyMethod === "sms" ? tt("发送短信验证码", "Send SMS Code") : tt("向受信任设备发送验证码", "Send Code to Trusted Devices") }}
        </el-button>
        <span v-if="requestAfter" class="td-dialog-hint td-dialog-hint--inline td-tabular-nums">
          {{ tt("下次可重发：{time}", "Resend available at {time}", { time: formatTime(requestAfter, { seconds: true }) }) }}
        </span>
      </div>
      <el-form-item :label="tt('6 位验证码', '6-Digit Verification Code')" required>
        <el-input
          v-model="verifyCodeModel"
          class="td-tabular-nums"
          maxlength="6"
          inputmode="numeric"
          autocomplete="one-time-code"
          placeholder="000000"
        />
      </el-form-item>
    </el-form>

    <template #footer>
      <div class="dialog-actions">
        <el-button :disabled="loginLoading || codeReqLoading" @click="visibleModel = false">
          {{ tt("取消", "Cancel") }}
        </el-button>
        <el-button
          v-if="loginStep === 'verify'"
          :disabled="loginLoading || codeReqLoading"
          @click="emit('return-login')"
        >
          {{ tt("重新输入密码", "Back to Password") }}
        </el-button>
        <el-button
          type="primary"
          :loading="loginLoading"
          :disabled="codeReqLoading"
          @click="loginStep === 'verify' ? emit('submit-verify') : emit('submit-login')"
        >
          {{
            loginStep === "verify"
              ? tt("提交验证", "Verify")
              : isRefreshCredentialsMode
                ? tt("补全凭据并重推", "Refresh & Re-register")
                : tt("继续登录", "Continue")
          }}
        </el-button>
      </div>
    </template>
  </el-dialog>
</template>

<script setup>
import { computed } from "vue";
import * as i18nMod from "../../i18n/index.js";
import { formatTime } from "../../utils/format.js";
import { resolveSmsUnavailableNote } from "../../utils/twoFactorCopy.js";
import RequestAlert from "../RequestAlert.vue";

const _i18n = typeof i18nMod !== "undefined" && typeof i18nMod.useI18n === "function" ? i18nMod.useI18n() : null;
const tt = (zh, en, params = {}) =>
  _i18n ? _i18n.tt(zh, en, params) : String(zh || "").replace(/\{(\w+)\}/g, (_, k) => params[k] ?? "");

const props = defineProps({
  modelValue: { type: Boolean, default: false },
  accountIdentifier: { type: String, default: "" },
  hasApsCredential: { type: Boolean, default: false },
  hasSavedPassword: { type: Boolean, default: false },
  loginMode: { type: String, default: "login" },
  loginStep: { type: String, default: "login" },
  loginLoading: { type: Boolean, default: false },
  localCodeLoading: { type: Boolean, default: false },
  codeReqLoading: { type: Boolean, default: false },
  loginError: { type: Object, default: null },
  loginPassword: { type: String, default: "" },
  useSavedPasswordOnLogin: { type: Boolean, default: false },
  useLocalCodeOnLogin: { type: Boolean, default: true },
  challengeId: { type: String, default: "" },
  verifyMethod: { type: String, default: "trusted_device" },
  verificationOwnerBanner: { type: Object, default: null },
  verifyHint: { type: String, default: "" },
  localCodeEligible: { type: Boolean, default: false },
  noTrustedDevices: { type: Boolean, default: false },
  phoneDiscoveryDegraded: { type: Boolean, default: false },
  smsUnavailableNote: { type: String, default: "" },
  trustedDeviceNames: { type: Array, default: () => [] },
  trustedDeviceCount: { type: Number, default: 0 },
  trustedPhones: { type: Array, default: () => [] },
  selectedPhoneId: { type: [Number, String], default: null },
  requestAfter: { type: [String, Number], default: null },
  verifyCode: { type: String, default: "" },
});

const emit = defineEmits([
  "update:modelValue",
  "update:loginPassword",
  "update:useSavedPasswordOnLogin",
  "update:useLocalCodeOnLogin",
  "update:verifyMethod",
  "update:selectedPhoneId",
  "update:verifyCode",
  "clear-error",
  "closed",
  "return-login",
  "submit-login",
  "submit-verify",
  "fill-local-code",
  "request-remote-code",
]);

const isRefreshCredentialsMode = computed(() => props.loginMode === "refresh_device_credentials");

const dialogTitle = computed(() => {
  if (props.loginStep === "verify") return tt("双重认证验证码", "Two-Factor Verification");
  return isRefreshCredentialsMode.value
    ? tt("补全本机设备凭据（不新增设备）", "Refresh Local Device Credentials")
    : tt("登录原生设备会话", "Native Device Sign-In");
});

const visibleModel = computed({
  get: () => props.modelValue,
  set: (value) => emit("update:modelValue", value),
});

const passwordModel = computed({
  get: () => props.loginPassword,
  set: (value) => emit("update:loginPassword", value),
});

const savedPasswordToggleModel = computed({
  get: () => props.useSavedPasswordOnLogin,
  set: (value) => emit("update:useSavedPasswordOnLogin", value),
});

const localCodeToggleModel = computed({
  get: () => props.useLocalCodeOnLogin,
  set: (value) => emit("update:useLocalCodeOnLogin", value),
});

const verifyMethodModel = computed({
  get: () => props.verifyMethod,
  set: (value) => {
    emit("update:verifyMethod", value);
    if (value === "sms" && !props.selectedPhoneId && props.trustedPhones.length === 1) {
      const singleId = props.trustedPhones[0]?.id;
      if (singleId) emit("update:selectedPhoneId", singleId);
    }
  },
});

const resolvedSmsUnavailableNote = computed(() => {
  if (props.smsUnavailableNote) return props.smsUnavailableNote;
  return resolveSmsUnavailableNote({
    hasPhones: props.trustedPhones.length > 0,
    noTrustedDevices: props.noTrustedDevices,
    phoneDiscoveryDegraded: props.phoneDiscoveryDegraded,
  });
});

const selectedPhoneModel = computed({
  get: () => props.selectedPhoneId,
  set: (value) => emit("update:selectedPhoneId", value),
});

const verifyCodeModel = computed({
  get: () => props.verifyCode,
  set: (value) => emit("update:verifyCode", value),
});
</script>

<style scoped>
.td-tabular-nums { font-variant-numeric: tabular-nums; }
.td-dialog-banner { margin-bottom: 12px; }
.td-dialog-select { width: 100%; }
.td-dialog-hint { margin: 0 0 12px; font-size: 13px; line-height: 1.5; color: var(--el-text-color-secondary); }
.td-dialog-hint--inline { margin: 0; }
.td-dialog-device-box { display: flex; flex-wrap: wrap; align-items: center; gap: 6px; }
.td-dialog-code-tools { display: flex; align-items: center; gap: 8px; flex-wrap: wrap; margin-bottom: 12px; }
</style>
