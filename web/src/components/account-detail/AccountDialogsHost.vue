<template>
  <AppleAuthDialog
    ref="innerAuthDialogRef"
    v-model="appleAuthVisible"
    :step="appleAuthStep"
    :error="appleAuthError"
    :loading="appleAuthLoading"
    :local-code-filling="appleLocalCodeFilling"
    :local-device-ready="localDeviceReady"
    :login-form="appleLoginForm"
    :login-rules="appleLoginRules"
    :verification-form="appleVerificationForm"
    :verification-rules="appleVerificationRules"
    :verification-hint="verificationHint"
    :verification-action-label="resolvedActionLabel"
    :web-verification="appleWebVerification"
    v-model:code-method="appleCodeMethod"
    v-model:code-phone-id="appleCodePhoneId"
    :before-close="beforeClose"
    @clear-error="emit('clear-auth-error')"
    @submit-login="emit('submit-login')"
    @submit-verification="emit('submit-verification')"
    @request-code="emit('request-code')"
    @fill-local-code="emit('fill-local-code')"
    @cancel="emit('cancel-auth')"
    @back-to-login="emit('back-to-login')"
  />

  <MailboxInboxDrawer
    v-model="inboxOpen"
    :alias-id="inboxAliasId"
    :address="inboxAddress"
  />
</template>

<script setup>
import { computed, ref } from "vue";
import * as i18nMod from "../../i18n/index.js";
import AppleAuthDialog from "../AppleAuthDialog.vue";
import MailboxInboxDrawer from "../MailboxInboxDrawer.vue";

const _i18n = typeof i18nMod !== "undefined" && typeof i18nMod.useI18n === "function" ? i18nMod.useI18n() : null;
const isEn = () => Boolean(_i18n && _i18n.isEn?.value);
const tt = (zh, en) => (_i18n ? _i18n.tt(zh, en) : zh);

const appleAuthVisible = defineModel("appleAuthVisible", { type: Boolean, default: false });
const appleCodeMethod = defineModel("appleCodeMethod", { type: String, default: "device" });
const appleCodePhoneId = defineModel("appleCodePhoneId", { default: null });
const inboxOpen = defineModel("inboxOpen", { type: Boolean, default: false });

const props = defineProps({
  appleAuthStep: { type: String, default: "login" },
  appleAuthError: { default: null },
  appleAuthLoading: { type: Boolean, default: false },
  appleLocalCodeFilling: { type: Boolean, default: false },
  localDeviceReady: { type: Boolean, default: false },
  appleLoginForm: { type: Object, required: true },
  appleLoginRules: { type: Object, required: true },
  appleVerificationForm: { type: Object, required: true },
  appleVerificationRules: { type: Object, required: true },
  verificationHint: { type: String, default: "" },
  verificationActionLabel: { type: String, default: "" },
  appleWebVerification: { type: Object, default: null },
  beforeClose: { type: Function, required: true },
  inboxAliasId: { default: null },
  inboxAddress: { type: String, default: "" },
});

const emit = defineEmits([
  "clear-auth-error",
  "submit-login",
  "submit-verification",
  "request-code",
  "fill-local-code",
  "cancel-auth",
  "back-to-login",
]);

const resolvedActionLabel = computed(() => {
  if (!props.verificationActionLabel) return tt("验证", "Verify");
  return isEn() && /[\u4e00-\u9fff]/.test(props.verificationActionLabel)
    ? tt("验证并连接", "Verify & Connect")
    : props.verificationActionLabel;
});

const innerAuthDialogRef = ref(null);

defineExpose({
  validateLogin: () => innerAuthDialogRef.value?.validateLogin?.(),
  validateVerification: () => innerAuthDialogRef.value?.validateVerification?.(),
  clearValidateLogin: () => innerAuthDialogRef.value?.clearValidateLogin?.(),
  clearValidateVerification: () => innerAuthDialogRef.value?.clearValidateVerification?.(),
});
</script>
