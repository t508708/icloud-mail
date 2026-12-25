<template>
  <el-dialog
    append-to-body
    v-model="ctx.dialogVisible.value"
    :title="dialogTitle"
    width="min(520px, calc(100vw - 28px))"
    :close-on-click-modal="false"
    :close-on-press-escape="false"
    :before-close="ctx.closeDialog"
    destroy-on-close
  >
    <RequestAlert
      v-if="ctx.dialogError.value"
      :error="ctx.dialogError.value"
      closable
      @close="ctx.dialogError.value = null"
    />

    <el-form
      v-if="ctx.dialogStep.value === 'login'"
      label-position="top"
      :disabled="ctx.dialogLoading.value"
      @submit.prevent="ctx.submitNativeLogin"
    >
      <el-alert
        v-if="ctx.dialogLoginMode.value === 'refresh_device_credentials'"
        type="info"
        :closable="false"
        show-icon
        :title="tt('沿用当前虚拟设备补全凭据（不新增设备）', 'Refresh existing virtual device credentials (no new device added)')"
        :description="tt('继续使用已绑定的虚拟设备身份更新令牌，不影响现有收信与家庭连接。', 'Reuses the bound virtual device profile to refresh tokens without disrupting mail or family sessions.')"
        style="margin-bottom: 12px"
      />
      <el-form-item :label="t('accountsSec.form.emailLabel')">
        <el-input :model-value="accountEmail || '-'" disabled />
      </el-form-item>
      <el-form-item v-if="ctx.nativeAuth.value?.hasSavedPassword">
        <el-checkbox v-model="ctx.useSavedPasswordOnNativeLogin.value">
          {{ tt("使用已加密保存的登录密码免输发起", "Use stored encrypted password") }}
        </el-checkbox>
      </el-form-item>
      <el-form-item v-if="!ctx.useSavedPasswordOnNativeLogin.value" :label="t('accountsSec.form.autoLoginPassLabel')">
        <el-input
          v-model="ctx.password.value"
          type="password"
          show-password
          autocomplete="current-password"
          :placeholder="t('accountsSec.form.onboardPassPlaceholder')"
        />
      </el-form-item>
      <el-form-item v-if="ctx.nativeAuth.value?.hasApsCredential">
        <el-checkbox v-model="ctx.useLocalCodeOnNativeLogin.value">
          {{ tt("优先使用本机虚拟受信任设备自动完成双重认证", "Auto-complete 2FA via local virtual trusted device") }}
        </el-checkbox>
      </el-form-item>
      <p class="field-help">
        {{ tt("通过账号专属代理建立原生设备会话，密码仅用于本次认证。", "Establishes a trusted device session via the account proxy; password is cleared immediately after sign-in.") }}
      </p>
    </el-form>

    <el-form
      v-else
      label-position="top"
      :disabled="ctx.dialogLoading.value"
      @submit.prevent="ctx.submitNativeVerification"
    >
      <el-alert
        v-if="ownerBanner"
        :title="ownerBanner.title"
        :description="ownerBanner.description"
        :type="ownerBanner.type"
        :closable="false"
        show-icon
        style="margin-bottom: 12px"
      />
      <p class="field-help">{{ verifyHint }}</p>
      <el-form-item :label="tt('验证码接收方式', 'Verification Method')">
        <el-select v-model="ctx.verificationMethod.value" style="width: 100%">
          <el-option
            v-if="!ctx.noTrustedDevices.value"
            :label="tt('受信任的 Apple 设备', 'Trusted Apple Device')"
            value="trusted_device"
          />
          <el-option
            v-if="ctx.trustedPhones.value.length > 0"
            :label="tt('受信任手机号短信', 'Trusted Phone (SMS)')"
            value="sms"
          />
        </el-select>
        <p v-if="smsUnavailableNote" class="field-help" style="margin: 6px 0 0">{{ smsUnavailableNote }}</p>
      </el-form-item>

      <el-form-item
        v-if="ctx.verificationMethod.value === 'trusted_device' && !ctx.noTrustedDevices.value"
        :label="tt('目标受信任设备', 'Trusted Devices')"
      >
        <div class="device-tags-row">
          <el-tag v-if="ctx.localCodeEligible.value" size="small" type="success" effect="light">
            {{ tt("本机虚拟设备（可直接填入 6 位码）", "Local Virtual Device (6-digit code ready)") }}
          </el-tag>
          <el-tag v-else-if="ctx.nativeAuth.value?.hasApsCredential" size="small" type="warning" effect="light">
            {{ tt("本机虚拟设备（尚未登记为受信任设备）", "Local Virtual Device (not yet trusted)") }}
          </el-tag>
          <el-tag
            v-for="(name, idx) in ctx.trustedDeviceNames.value"
            :key="`${name}-${idx}`"
            size="small"
            type="info"
            effect="plain"
          >
            {{ name }}
          </el-tag>
          <span v-if="!ctx.localCodeEligible.value && ctx.trustedDeviceNames.value.length === 0" class="field-help" style="margin: 0">
            {{
              ctx.trustedDeviceCount.value > 0
                ? tt("共 {n} 台受信任设备", "{n} trusted devices on account", { n: ctx.trustedDeviceCount.value })
                : tt("Apple 将向该账号受信任设备推送验证码", "Apple will broadcast the code to trusted devices on this account")
            }}
          </span>
        </div>
      </el-form-item>

      <el-form-item
        v-if="ctx.verificationMethod.value === 'sms' && ctx.trustedPhones.value.length > 0"
        :label="tt('受信任手机号', 'Trusted Phone Number')"
      >
        <el-select
          v-model="ctx.selectedPhoneId.value"
          style="width: 100%"
          :placeholder="tt('请选择接收短信的手机号', 'Select phone number')"
        >
          <el-option
            v-for="phone in ctx.trustedPhones.value"
            :key="phone.id"
            :label="phone.label || phone.number || `#${phone.id}`"
            :value="phone.id"
          />
        </el-select>
      </el-form-item>

      <div class="code-action-bar">
        <el-button
          :loading="ctx.codeRequestLoading.value"
          :disabled="ctx.dialogLoading.value || !ctx.challengeId.value || (ctx.verificationMethod.value === 'sms' && !ctx.selectedPhoneId.value)"
          @click="ctx.requestNativeVerificationCode"
        >
          {{ ctx.verificationMethod.value === "sms" ? tt("发送短信验证码", "Send SMS Code") : tt("请求设备验证码", "Request Device Code") }}
        </el-button>
        <el-button
          v-if="ctx.verificationMethod.value === 'trusted_device' && ctx.localCodeEligible.value"
          type="success"
          plain
          :loading="localCodeLoading"
          :disabled="ctx.dialogLoading.value || ctx.codeRequestLoading.value"
          @click="fillLocalCode"
        >
          {{ t("accountsSec.detail.authLocalCodeBtn") }}
        </el-button>
        <span v-if="ctx.requestAfter.value" class="field-help">
          {{ tt("可重发时间：{time}", "Retry after: {time}", { time: formatTime(ctx.requestAfter.value, { seconds: true }) }) }}
        </span>
      </div>

      <el-form-item :label="tt('6 位验证码', '6-Digit Verification Code')">
        <el-input
          v-model="ctx.verificationCode.value"
          maxlength="6"
          inputmode="numeric"
          autocomplete="one-time-code"
          placeholder="000000"
        />
      </el-form-item>
    </el-form>

    <template #footer>
      <div class="dialog-actions">
        <el-button :disabled="ctx.dialogLoading.value || ctx.codeRequestLoading.value" @click="ctx.cancelDialog">
          {{ t("common.cancel") }}
        </el-button>
        <el-button
          v-if="ctx.dialogStep.value === 'verification'"
          :disabled="ctx.dialogLoading.value || ctx.codeRequestLoading.value"
          @click="backToLogin"
        >
          {{ tt("返回上一步", "Back") }}
        </el-button>
        <el-button
          type="primary"
          :loading="ctx.dialogLoading.value"
          :disabled="ctx.codeRequestLoading.value"
          @click="ctx.dialogStep.value === 'verification' ? ctx.submitNativeVerification() : ctx.submitNativeLogin()"
        >
          {{ submitLabel }}
        </el-button>
      </div>
    </template>
  </el-dialog>
</template>

<script setup>
import { ElMessage } from "element-plus";
import { computed, ref } from "vue";
import { generateAccountDeviceCode } from "../../api/admin.js";
import { useI18n } from "../../i18n/index.js";
import { formatTime } from "../../utils/format.js";
import {
  resolveSmsUnavailableNote,
  resolveTwoFactorOwnerBanner,
  resolveTwoFactorVerifyHint,
} from "../../utils/twoFactorCopy.js";
import RequestAlert from "../RequestAlert.vue";

const props = defineProps({
  accountId: { type: [Number, String], required: true },
  accountEmail: { type: String, default: "" },
  csrfToken: { type: String, default: "" },
  ctx: { type: Object, required: true },
});

const { t, tt } = useI18n();
const localCodeLoading = ref(false);

const dialogTitle = computed(() => {
  if (props.ctx.dialogStep.value === "verification") return t("accountsSec.detail.authDialogVerifyTitle");
  if (props.ctx.dialogLoginMode.value === "refresh_device_credentials") {
    return tt("补全本机设备凭据（不新增设备）", "Refresh Device Credentials");
  }
  return t("accountsSec.family.nativeLoginBtn");
});

const submitLabel = computed(() => {
  if (props.ctx.dialogStep.value === "verification") return t("accountsSec.detail.authSubmitVerify");
  if (props.ctx.dialogLoginMode.value === "refresh_device_credentials") return tt("补全凭据并同步", "Refresh & Sync");
  return t("accountsSec.detail.authSubmitLogin");
});

const ownerBanner = computed(() =>
  resolveTwoFactorOwnerBanner({
    owner: props.ctx.verificationOwner.value,
    noTrustedDevices: props.ctx.noTrustedDevices.value,
    hasPhones: props.ctx.trustedPhones.value.length > 0,
    phoneDiscoveryDegraded: props.ctx.phoneDiscoveryDegraded.value,
    trustedDeviceNames: props.ctx.trustedDeviceNames.value,
    trustedDeviceCount: props.ctx.trustedDeviceCount.value,
  }),
);

const verifyHint = computed(() =>
  resolveTwoFactorVerifyHint({
    method: props.ctx.verificationMethod.value,
    hasPhones: props.ctx.trustedPhones.value.length > 0,
    phoneCount: props.ctx.trustedPhones.value.length,
    selectedPhoneId: props.ctx.selectedPhoneId.value,
    localCodeEligible: props.ctx.localCodeEligible.value,
    noTrustedDevices: props.ctx.noTrustedDevices.value,
    phoneDiscoveryDegraded: props.ctx.phoneDiscoveryDegraded.value,
  }),
);

const smsUnavailableNote = computed(() =>
  resolveSmsUnavailableNote({
    hasPhones: props.ctx.trustedPhones.value.length > 0,
    noTrustedDevices: props.ctx.noTrustedDevices.value,
    phoneDiscoveryDegraded: props.ctx.phoneDiscoveryDegraded.value,
  }),
);

function backToLogin() {
  if (props.ctx.dialogLoading.value || props.ctx.codeRequestLoading.value) return;
  props.ctx.clearAuthSecrets();
  props.ctx.dialogError.value = null;
  props.ctx.dialogStep.value = "login";
}

async function fillLocalCode() {
  if (localCodeLoading.value || props.ctx.dialogLoading.value) return;
  const targetAccountId = Number(props.accountId);
  if (!Number.isFinite(targetAccountId) || targetAccountId <= 0) return;
  localCodeLoading.value = true;
  props.ctx.dialogError.value = null;
  try {
    const res = await generateAccountDeviceCode(targetAccountId, props.csrfToken);
    if (Number(props.accountId) !== targetAccountId) return;
    if (res?.code) {
      props.ctx.verificationCode.value = res.code;
      ElMessage.success(tt("已填入本机 6 位验证码", "Filled local 6-digit code"));
    }
  } catch (err) {
    if (Number(props.accountId) === targetAccountId) {
      props.ctx.dialogError.value = err;
    }
  } finally {
    localCodeLoading.value = false;
  }
}
</script>

<style scoped>
.device-tags-row,
.code-action-bar {
  display: flex;
  flex-wrap: wrap;
  align-items: center;
  gap: 8px;
}
.code-action-bar {
  margin-bottom: 10px;
}
</style>
