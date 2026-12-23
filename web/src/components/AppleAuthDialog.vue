<template>
  <el-dialog
    append-to-body
    :model-value="modelValue"
    class="apple-auth-dialog"
    :title="step === 'verification' ? resolvedVerificationTitle : resolvedLoginTitle"
    width="min(520px, calc(100vw - 28px))"
    :close-on-click-modal="false"
    :close-on-press-escape="false"
    :before-close="beforeClose"
    destroy-on-close
    @update:model-value="$emit('update:modelValue', $event)"
  >
    <RequestAlert
      v-if="error"
      :error="error"
      closable
      @close="$emit('clear-error')"
    />

    <el-form
      v-if="step === 'login'"
      ref="loginFormRef"
      class="dialog-form"
      :model="loginForm"
      :rules="loginRules"
      label-position="top"
      :disabled="loading"
      @submit.prevent="$emit('submit-login')"
    >
      <el-form-item label="Apple ID" prop="appleId">
        <el-input
          v-model="loginForm.appleId"
          autocomplete="username"
          placeholder="name@icloud.com"
        />
      </el-form-item>
      <el-form-item :label="tt('Apple 账户密码', 'Apple ID Password')" prop="password">
        <el-input
          v-model="loginForm.password"
          type="password"
          show-password
          autocomplete="current-password"
        />
      </el-form-item>
      <el-form-item :label="tt('Apple 服务区域', 'Service Region')" prop="region">
        <el-select v-model="loginForm.region" style="width: 100%">
          <el-option :label="tt('自动识别 / 全球（含中国大陆）', 'Auto-detect / Global (incl. Mainland China)')" value="global" />
          <el-option :label="tt('固定中国大陆（云上贵州）', 'Mainland China (GCBD)')" value="cn" />
        </el-select>
      </el-form-item>
      <el-form-item v-if="localDeviceReady">
        <el-checkbox v-model="loginForm.useLocalDeviceCode">
          {{ tt("优先使用本机受信任设备自动获取 6 位验证码", "Prefer automatic 6-digit 2FA via local trusted device") }}
        </el-checkbox>
      </el-form-item>
    </el-form>

    <el-form
      v-else
      ref="verificationFormRef"
      class="dialog-form"
      :model="verificationForm"
      :rules="verificationRules"
      label-position="top"
      :disabled="loading"
      @submit.prevent="$emit('submit-verification')"
    >
      <p v-if="resolvedVerificationHint" class="dialog-form__lead">
        {{ resolvedVerificationHint }}
      </p>
      <AppleTwoFactorVerifyFields
        :verification="webVerification"
        :method="codeMethod"
        :phone-id="codePhoneId"
        :code="verificationForm.code"
        :loading="loading"
        :local-device-ready="localDeviceReady"
        :local-code-loading="localCodeFilling"
        :local-owner-title="tt('当前验证归属：本机受信任设备（免外部弹窗）', 'Verification target: Local trusted device (no external prompt)')"
        :local-code-button-label="tt('填入本机 6 位码', 'Fill Local 6-Digit Code')"
        :cooldown-hint="tt('每次发送后至少间隔 60 秒。', 'Wait at least 60s before requesting another code.')"
        :code-label="tt('6 位验证码', '6-Digit Code')"
        code-prop="code"
        code-placeholder="000000"
        @update:method="$emit('update:codeMethod', $event)"
        @update:phone-id="$emit('update:codePhoneId', $event)"
        @update:code="verificationForm.code = $event"
        @request-code="$emit('request-code')"
        @fill-local-code="$emit('fill-local-code')"
      />
    </el-form>

    <template #footer>
      <div class="dialog-actions">
        <el-button :disabled="loading" @click="$emit('cancel')">
          {{ tt("取消", "Cancel") }}
        </el-button>
        <el-button
          v-if="step === 'verification'"
          :disabled="loading"
          @click="$emit('back-to-login')"
        >
          {{ tt("返回登录", "Back") }}
        </el-button>
        <el-button
          type="primary"
          :loading="loading"
          @click="step === 'verification' ? $emit('submit-verification') : $emit('submit-login')"
        >
          {{ step === "verification" ? resolvedVerificationActionLabel : tt("继续", "Continue") }}
        </el-button>
      </div>
    </template>
  </el-dialog>
</template>

<script setup>
import { computed, ref } from "vue";
import * as i18nMod from "../i18n/index.js";
import AppleTwoFactorVerifyFields from "./AppleTwoFactorVerifyFields.vue";
import RequestAlert from "./RequestAlert.vue";

const _i18n = typeof i18nMod !== "undefined" && typeof i18nMod.useI18n === "function" ? i18nMod.useI18n() : null;
const isEn = () => Boolean(_i18n && _i18n.isEn?.value);
const tt = (zh, en, params = {}) => (_i18n ? _i18n.tt(zh, en, params) : String(zh || "").replace(/\{(\w+)\}/g, (_, k) => params[k] ?? ""));

const props = defineProps({
  modelValue: { type: Boolean, default: false },
  step: { type: String, default: "login" },
  loginTitle: { type: String, default: "" },
  verificationTitle: { type: String, default: "" },
  error: { type: [Object, Error, String], default: null },
  loading: { type: Boolean, default: false },
  localCodeFilling: { type: Boolean, default: false },
  localDeviceReady: { type: Boolean, default: false },
  loginForm: { type: Object, required: true },
  loginRules: { type: Object, default: () => ({}) },
  verificationForm: { type: Object, required: true },
  verificationRules: { type: Object, default: () => ({}) },
  verificationHint: { type: String, default: "" },
  verificationActionLabel: { type: String, default: "" },
  webVerification: { type: Object, default: null },
  codeMethod: { type: String, default: "device" },
  codePhoneId: { type: [Number, String], default: null },
  beforeClose: { type: Function, default: undefined },
});

defineEmits([
  "update:modelValue",
  "update:codeMethod",
  "update:codePhoneId",
  "clear-error",
  "submit-login",
  "submit-verification",
  "request-code",
  "fill-local-code",
  "cancel",
  "back-to-login",
]);

const resolvedLoginTitle = computed(() => {
  if (!props.loginTitle) return tt("手动登录 iCloud 网页会话", "Sign In to iCloud Web Session");
  return isEn() && /[\u4e00-\u9fff]/.test(props.loginTitle) ? "Sign In to iCloud Web Session" : props.loginTitle;
});
const resolvedVerificationTitle = computed(() => {
  if (!props.verificationTitle) return tt("验证 iCloud 网页会话", "Verify iCloud Web Session");
  return isEn() && /[\u4e00-\u9fff]/.test(props.verificationTitle) ? "Verify iCloud Web Session" : props.verificationTitle;
});
const resolvedVerificationActionLabel = computed(() => {
  if (!props.verificationActionLabel) return tt("完成验证", "Verify & Connect");
  return isEn() && /[\u4e00-\u9fff]/.test(props.verificationActionLabel) ? "Verify & Connect" : props.verificationActionLabel;
});
const resolvedVerificationHint = computed(() =>
  isEn() && /[\u4e00-\u9fff]/.test(props.verificationHint)
    ? "Enter the 6-digit verification code from your trusted device or SMS."
    : props.verificationHint,
);

const loginFormRef = ref(null);
const verificationFormRef = ref(null);

defineExpose({
  validateLogin: () => loginFormRef.value?.validate?.(),
  validateVerification: () => verificationFormRef.value?.validate?.(),
  clearValidateLogin: () => loginFormRef.value?.clearValidate?.(),
  clearValidateVerification: () => verificationFormRef.value?.clearValidateVerification?.(),
});
</script>
