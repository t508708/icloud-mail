<template>
  <!-- 1. 订阅商店会话登录与 2FA 弹窗 -->
  <el-dialog
    append-to-body
    v-model="ctx.storeDialogVisible.value"
    :title="ctx.storeDialogStep.value === 'verify' ? t('accountsSec.detail.authDialogVerifyTitle') : t('accountsSec.icloudPlus.storeLoginBtn')"
    width="min(480px, calc(100vw - 28px))"
    :close-on-click-modal="false"
    :close-on-press-escape="false"
    destroy-on-close
    @closed="ctx.clearStoreDialogSecrets"
  >
    <RequestAlert
      v-if="ctx.storeDialogError.value"
      :error="ctx.storeDialogError.value"
      closable
      @close="ctx.storeDialogError.value = null"
    />

    <el-form
      v-if="ctx.storeDialogStep.value === 'login'"
      label-position="top"
      :disabled="ctx.storeDialogLoading.value"
      @submit.prevent="ctx.submitStoreLogin"
    >
      <el-form-item :label="t('accountsSec.form.emailLabel')">
        <el-input :model-value="accountEmail || '-'" disabled />
      </el-form-item>
      <el-form-item :label="t('accountsSec.form.autoLoginPassLabel')">
        <el-input
          v-model="ctx.storePassword.value"
          type="password"
          show-password
          autocomplete="current-password"
          :placeholder="tt('输入密码以读取报价或变更套餐', 'Enter password to load pricing or change plan')"
        />
      </el-form-item>
      <el-checkbox v-model="ctx.useLocalCodeOnManual.value">
        {{ tt("优先使用本机受信任设备自动完成双重认证", "Auto-complete 2FA via local trusted device") }}
      </el-checkbox>
    </el-form>

    <el-form
      v-else
      label-position="top"
      :disabled="ctx.storeDialogLoading.value"
      @submit.prevent="ctx.submitStoreVerify"
    >
      <el-alert
        v-if="storeOwnerBanner"
        :title="storeOwnerBanner.title"
        :description="storeOwnerBanner.description"
        :type="storeOwnerBanner.type"
        :closable="false"
        show-icon
        style="margin-bottom: 10px"
      />
      <el-form-item :label="tt('验证方式', 'Verification Method')">
        <el-radio-group v-model="ctx.storeVerifyMethod.value">
          <el-radio-button v-if="!ctx.storeNoTrustedDevices.value" value="trusted_device">
            {{ ctx.storeLocalCodeEligible.value ? tt("本机受信任设备", "Local Trusted Device") : tt("受信任设备", "Trusted Device") }}
          </el-radio-button>
          <el-radio-button v-if="ctx.storeTrustedPhones.value.length > 0" value="sms">
            {{ tt("短信验证码", "SMS") }}
          </el-radio-button>
        </el-radio-group>
      </el-form-item>

      <el-form-item
        v-if="ctx.storeVerifyMethod.value === 'trusted_device' && !ctx.storeNoTrustedDevices.value"
        :label="tt('目标受信任设备', 'Trusted Devices')"
      >
        <div class="store-inline-row" style="margin-bottom: 0">
          <el-tag v-if="ctx.storeLocalCodeEligible.value" size="small" type="success" effect="light">
            {{ tt("本机虚拟设备可直取 6 位码", "Local virtual device ready") }}
          </el-tag>
          <el-tag
            v-for="(devName, idx) in ctx.storeTrustedDeviceNames.value"
            :key="`${devName}-${idx}`"
            size="small"
            type="info"
            effect="plain"
          >
            {{ devName }}
          </el-tag>
          <span v-if="!ctx.storeLocalCodeEligible.value && ctx.storeTrustedDeviceNames.value.length === 0" class="field-help" style="margin: 0">
            {{
              ctx.storeTrustedDeviceCount.value > 0
                ? tt("共 {n} 台受信任设备", "{n} trusted devices", { n: ctx.storeTrustedDeviceCount.value })
                : tt("验证码将推送至该账号受信任设备", "Code will be sent to trusted devices")
            }}
          </span>
        </div>
      </el-form-item>

      <el-form-item
        v-if="ctx.storeVerifyMethod.value === 'sms' && ctx.storeTrustedPhones.value.length > 0"
        :label="tt('受信任手机号', 'Trusted Phone')"
      >
        <el-select v-model="ctx.storeSelectedPhoneId.value" style="width: 100%" :placeholder="tt('选择接收短信的手机号', 'Select phone number')">
          <el-option
            v-for="phone in ctx.storeTrustedPhones.value"
            :key="phone.id"
            :label="phone.label || phone.number || `#${phone.id}`"
            :value="phone.id"
          />
        </el-select>
      </el-form-item>

      <div class="store-inline-row">
        <el-button
          v-if="ctx.storeVerifyMethod.value === 'trusted_device' && ctx.storeLocalCodeEligible.value"
          size="small"
          type="success"
          plain
          :loading="ctx.localCodeLoading.value"
          :disabled="ctx.storeDialogLoading.value || ctx.storeCodeReqLoading.value"
          @click="ctx.fillStoreLocalCode"
        >
          {{ t("accountsSec.icloudPlus.fillLocalCodeBtn") }}
        </el-button>
        <el-button
          size="small"
          plain
          :loading="ctx.storeCodeReqLoading.value"
          :disabled="ctx.storeDialogLoading.value || !ctx.storeChallengeId.value || (ctx.storeVerifyMethod.value === 'sms' && !ctx.storeSelectedPhoneId.value)"
          @click="ctx.requestStoreVerificationCode"
        >
          {{ ctx.storeVerifyMethod.value === "sms" ? tt("发送短信码", "Send SMS") : tt("请求设备码", "Request Device Code") }}
        </el-button>
        <span v-if="ctx.storeRequestAfter.value" class="field-help" style="margin: 0">
          {{ tt("可重发：{time}", "Retry after: {time}", { time: formatTime(ctx.storeRequestAfter.value, { seconds: true }) }) }}
        </span>
      </div>

      <el-form-item :label="tt('6 位验证码', '6-Digit Code')">
        <el-input
          v-model="ctx.storeVerifyCode.value"
          maxlength="6"
          inputmode="numeric"
          autocomplete="one-time-code"
          placeholder="000000"
        />
      </el-form-item>
    </el-form>

    <template #footer>
      <div class="dialog-actions">
        <el-button :disabled="ctx.storeDialogLoading.value || ctx.storeCodeReqLoading.value" @click="ctx.storeDialogVisible.value = false">
          {{ t("common.cancel") }}
        </el-button>
        <el-button
          v-if="ctx.storeDialogStep.value === 'verify'"
          :disabled="ctx.storeDialogLoading.value || ctx.storeCodeReqLoading.value"
          @click="ctx.storeDialogStep.value = 'login'; ctx.storeDialogError.value = null"
        >
          {{ tt("返回输入密码", "Back") }}
        </el-button>
        <el-button
          type="primary"
          :loading="ctx.storeDialogLoading.value"
          :disabled="ctx.storeCodeReqLoading.value"
          @click="ctx.storeDialogStep.value === 'verify' ? ctx.submitStoreVerify() : ctx.submitStoreLogin()"
        >
          {{ ctx.storeDialogStep.value === "verify" ? t("accountsSec.detail.authSubmitVerify") : t("accountsSec.detail.authSubmitLogin") }}
        </el-button>
      </div>
    </template>
  </el-dialog>

  <!-- 2. 50 GB 订阅开通二次确认弹窗 -->
  <el-dialog
    append-to-body
    v-model="ctx.subscribeDialogVisible.value"
    :title="tt('确认开通 iCloud+ 50 GB', 'Confirm iCloud+ 50 GB Subscription')"
    width="min(480px, calc(100vw - 28px))"
    :close-on-click-modal="false"
    destroy-on-close
  >
    <RequestAlert
      v-if="ctx.subscribeError.value"
      :error="ctx.subscribeError.value"
      closable
      @close="ctx.subscribeError.value = null"
    />
    <template v-if="ctx.selectedPlan.value">
      <el-alert
        type="warning"
        :closable="false"
        show-icon
        :title="tt('将从该账号的 Apple 账户余额或默认付款方式扣除首月费用并开启按月订阅。', 'Charges the first month from the Apple account balance or default payment method.')"
      />
      <dl class="subscribe-kv" style="margin-top: 12px">
        <div>
          <dt>{{ tt("开通账号", "Account") }}</dt>
          <dd>{{ accountEmail || "-" }}</dd>
        </div>
        <div>
          <dt>{{ t("accountsSec.icloudPlus.planLabel") }}</dt>
          <dd><strong>{{ t("accountsSec.icloudPlus.plus50Name") }}</strong></dd>
        </div>
        <div>
          <dt>{{ tt("月度价格", "Monthly Price") }}</dt>
          <dd><strong>{{ ctx.selectedPlan.value.priceDisplay || formatPlanPrice(ctx.selectedPlan.value) }} / {{ tt("月", "mo") }}</strong></dd>
        </div>
        <div>
          <dt>{{ tt("续费规则", "Renewal") }}</dt>
          <dd>{{ tt("按月自动续费，可随时切回免费 5 GB", "Auto-renews monthly; cancel anytime") }}</dd>
        </div>
      </dl>
      <div style="margin-top: 14px">
        <el-checkbox v-model="ctx.confirmRecurring.value" :disabled="ctx.subscribeLoading.value">
          {{ tt("已确认价格与按月续费规则，同意开启 iCloud+ 50 GB", "I confirm the monthly price and recurring subscription terms") }}
        </el-checkbox>
      </div>
    </template>
    <template #footer>
      <div class="dialog-actions">
        <el-button :disabled="ctx.subscribeLoading.value" @click="ctx.subscribeDialogVisible.value = false">
          {{ t("common.cancel") }}
        </el-button>
        <el-button
          type="primary"
          :loading="ctx.subscribeLoading.value"
          :disabled="!ctx.confirmRecurring.value || !ctx.selectedPlan.value"
          @click="ctx.submitSubscribe"
        >
          {{ tt("确认开通 50 GB", "Confirm 50 GB") }}
        </el-button>
      </div>
    </template>
  </el-dialog>

  <!-- 3. 人工核验处置弹窗 -->
  <el-dialog
    append-to-body
    v-model="ctx.resolveDialogVisible.value"
    :title="t('accountsSec.icloudPlus.manualReviewBtn')"
    width="min(440px, calc(100vw - 28px))"
    :close-on-click-modal="false"
    destroy-on-close
  >
    <RequestAlert v-if="ctx.resolveError.value" :error="ctx.resolveError.value" closable @close="ctx.resolveError.value = null" />
    <p class="field-help" style="margin-bottom: 12px">
      {{ tt("请核实 Apple 实际扣款与容量状态后结案，避免重复扣费。", "Verify actual Apple billing and storage quota before resolving.") }}
    </p>
    <el-form label-position="top">
      <el-form-item :label="tt('核验结果', 'Verification Outcome')" required>
        <el-radio-group v-model="ctx.resolveState.value">
          <el-radio-button value="completed">{{ tt("已成功生效", "Completed") }}</el-radio-button>
          <el-radio-button value="failed">{{ tt("未扣款 / 已失败", "Not Charged / Failed") }}</el-radio-button>
        </el-radio-group>
      </el-form-item>
      <el-form-item :label="tt('核验备注', 'Resolution Note')" required>
        <el-input v-model="ctx.resolveNote.value" maxlength="200" :placeholder="tt('例如：已核实余额未扣除', 'e.g. Confirmed no charge on balance')" />
      </el-form-item>
    </el-form>
    <template #footer>
      <el-button :disabled="ctx.resolveLoading.value" @click="ctx.resolveDialogVisible.value = false">
        {{ t("common.cancel") }}
      </el-button>
      <el-button type="primary" :loading="ctx.resolveLoading.value" @click="ctx.submitResolvePurchase">
        {{ tt("提交核验结论", "Submit Resolution") }}
      </el-button>
    </template>
  </el-dialog>
</template>

<script setup>
import { computed } from "vue";
import { useI18n } from "../../i18n/index.js";
import { formatTime } from "../../utils/format.js";
import { resolveTwoFactorOwnerBanner } from "../../utils/twoFactorCopy.js";
import RequestAlert from "../RequestAlert.vue";
import { formatPlanPrice } from "./icloudPlusHelpers.js";

const props = defineProps({
  accountEmail: { type: String, default: "" },
  ctx: { type: Object, required: true },
});

const { t, tt } = useI18n();

const storeOwnerBanner = computed(() =>
  resolveTwoFactorOwnerBanner({
    owner: props.ctx.storeVerificationOwner.value,
    noTrustedDevices: props.ctx.storeNoTrustedDevices.value,
    hasPhones: props.ctx.storeTrustedPhones.value.length > 0,
    trustedDeviceNames: props.ctx.storeTrustedDeviceNames.value,
    trustedDeviceCount: props.ctx.storeTrustedDeviceCount.value,
  }),
);
</script>

<style scoped>
.store-inline-row {
  display: flex;
  flex-wrap: wrap;
  align-items: center;
  gap: 8px;
  margin-bottom: 10px;
}
.subscribe-kv {
  margin: 0;
  display: grid;
  grid-template-columns: repeat(2, minmax(0, 1fr));
  gap: 8px 14px;
}
.subscribe-kv dt {
  font-size: 11.5px;
  color: var(--text-muted);
}
.subscribe-kv dd {
  margin: 2px 0 0;
  font-size: 13px;
}
</style>
