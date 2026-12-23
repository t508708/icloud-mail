<template>
  <div class="apple-two-factor-verify-fields">
    <template v-if="verification && showOwnerAlerts">
      <el-alert
        v-if="ownerKind === 'local_virtual_device'"
        :title="resolvedLocalOwnerTitle"
        type="success"
        :closable="false"
        show-icon
        style="margin-bottom: 10px"
      />
      <el-alert
        v-else-if="noTrustedDevices"
        :title="noTrustedDevicesAlert.title"
        :description="noTrustedDevicesAlert.description"
        :type="noTrustedDevicesAlert.type"
        :closable="false"
        show-icon
        style="margin-bottom: 10px"
      />
      <el-alert
        v-else-if="ownerKind === 'external_device'"
        :title="externalOwnerTitle"
        type="warning"
        :closable="false"
        show-icon
        style="margin-bottom: 10px"
      />
      <el-alert
        v-if="deliveryWarning"
        :title="deliveryWarning"
        type="warning"
        :closable="false"
        show-icon
        style="margin-bottom: 10px"
      />
    </template>

    <template v-if="verification || alwaysShowMethodControls">
      <el-form-item :label="resolvedMethodLabel">
        <el-radio-group
          v-if="methodControl === 'radio'"
          :model-value="method"
          @update:model-value="handleMethodChange"
        >
          <el-radio-button v-if="!noTrustedDevices" :value="deviceMethodValue">
            {{ resolvedDeviceOptionLabel }}
          </el-radio-button>
          <el-radio-button v-if="phones.length > 0" value="sms">
            {{ resolvedSmsOptionLabel }}
          </el-radio-button>
          <el-radio-button v-if="allowCircle && !noTrustedDevices" value="circle">
            {{ resolvedCircleOptionLabel }}
          </el-radio-button>
        </el-radio-group>
        <el-select
          v-else
          :model-value="method"
          style="width: 100%"
          @update:model-value="handleMethodChange"
        >
          <el-option v-if="phones.length > 0" :label="resolvedSmsOptionLabel" value="sms" />
          <el-option v-if="!noTrustedDevices" :label="resolvedDeviceOptionLabel" :value="deviceMethodValue" />
        </el-select>
        <p
          v-if="smsUnavailableNote"
          class="field-help form-hint"
          style="margin: 6px 0 0"
        >
          {{ smsUnavailableNote }}
        </p>
      </el-form-item>

      <el-form-item v-if="method === deviceMethodValue && !noTrustedDevices" :label="tt('验证设备', 'Verification Device')">
        <div style="display: flex; flex-wrap: wrap; align-items: center; gap: 6px">
          <el-tag
            v-if="resolvedLocalCodeEligible"
            size="small"
            type="success"
            effect="light"
          >
            {{ tt("本机虚拟设备（已信任，可离线取码）", "Local virtual device (trusted · offline code)") }}
          </el-tag>
          <el-tag
            v-else-if="localDeviceReady"
            size="small"
            type="warning"
            effect="light"
          >
            {{ tt("本机虚拟设备（未信任）", "Local virtual device (not trusted)") }}
          </el-tag>
          <el-tag
            v-for="(devName, idx) in trustedDeviceNames"
            :key="`${devName}-${idx}`"
            size="small"
            type="info"
            effect="plain"
          >
            {{ devName }}
          </el-tag>
          <span
            v-if="!resolvedLocalCodeEligible && trustedDeviceNames.length === 0"
            class="field-help form-hint"
            style="margin: 0"
          >
            {{
              trustedDeviceCount > 0
                ? tt("共 {n} 台受信任设备", "{n} trusted device(s)", { n: trustedDeviceCount })
                : tt("验证码将发送到受信任设备", "Code will be sent to your trusted devices")
            }}
          </span>
        </div>
      </el-form-item>

      <el-form-item v-if="method === 'sms'" :label="resolvedPhoneLabel">
        <el-select
          :model-value="phoneId"
          style="width: 100%"
          :placeholder="tt('选择接收短信的手机号', 'Select phone number')"
          @update:model-value="$emit('update:phoneId', $event)"
        >
          <el-option
            v-for="phone in phones"
            :key="phone.id"
            :label="formatPhoneOptionLabel(phone)"
            :value="phone.id"
          />
        </el-select>
      </el-form-item>

      <div
        v-if="method !== 'circle'"
        style="display: flex; align-items: center; gap: 8px; flex-wrap: wrap; margin-bottom: 8px"
      >
        <el-button
          v-if="!(method === 'sms' && smsHidden)"
          :size="actionButtonSize || undefined"
          :loading="requestingCode || loading"
          :disabled="loading || (method === 'sms' && requirePhoneForRequest && !phoneId)"
          @click="$emit('request-code', method)"
        >
          {{ method === "sms" ? resolvedSmsRequestLabel : resolvedDeviceRequestLabel }}
        </el-button>
        <el-button
          v-if="canFillLocalCode && method === deviceMethodValue && resolvedLocalCodeEligible"
          :size="actionButtonSize || undefined"
          type="success"
          plain
          :loading="localCodeLoading"
          :disabled="loading"
          @click="$emit('fill-local-code')"
        >
          {{ resolvedLocalCodeButtonLabel }}
        </el-button>
        <span v-if="requestAfterText" class="field-help form-hint" style="margin: 0">
          {{ tt("可重发时间：{time}", "Resend at: {time}", { time: requestAfterText }) }}
        </span>
      </div>
      <p v-if="resolvedCooldownHint && method !== 'circle'" class="field-help form-hint">
        {{ resolvedCooldownHint }}
      </p>
    </template>

    <slot v-if="method === 'circle'" name="circle" />
    <el-form-item v-else :label="resolvedCodeLabel" :prop="codeProp || undefined" :required="codeRequired">
      <div style="display: flex; gap: 8px; width: 100%">
        <el-input
          :model-value="code"
          maxlength="6"
          inputmode="numeric"
          autocomplete="one-time-code"
          :placeholder="codePlaceholder"
          @update:model-value="$emit('update:code', $event)"
        />
        <el-button
          v-if="!verification && canFillLocalCode && localDeviceReady"
          type="primary"
          plain
          :loading="localCodeLoading"
          :disabled="loading"
          @click="$emit('fill-local-code')"
        >
          {{ resolvedLocalCodeButtonLabel }}
        </el-button>
      </div>
    </el-form-item>
  </div>
</template>

<script setup>
import { computed } from "vue";
import { isEnglish, tt } from "../i18n/index.js";

const props = defineProps({
  verification: { type: Object, default: null },
  method: { type: String, default: "device" },
  phoneId: { type: [Number, String], default: null },
  code: { type: String, default: "" },
  loading: { type: Boolean, default: false },
  requestingCode: { type: Boolean, default: false },
  localDeviceReady: { type: Boolean, default: false },
  localCodeLoading: { type: Boolean, default: false },
  canFillLocalCode: { type: Boolean, default: true },
  showOwnerAlerts: { type: Boolean, default: true },
  alwaysShowMethodControls: { type: Boolean, default: false },
  methodControl: { type: String, default: "select" },
  methodLabel: { type: String, default: "" },
  deviceMethodValue: { type: String, default: "device" },
  deviceOptionLabel: { type: String, default: "" },
  smsOptionLabel: { type: String, default: "" },
  allowCircle: { type: Boolean, default: false },
  circleOptionLabel: { type: String, default: "" },
  phoneLabel: { type: String, default: "" },
  requirePhoneForRequest: { type: Boolean, default: false },
  smsRequestLabel: { type: String, default: "" },
  deviceRequestLabel: { type: String, default: "" },
  localOwnerTitle: { type: String, default: "" },
  localCodeButtonLabel: { type: String, default: "" },
  actionButtonSize: { type: String, default: "" },
  requestAfter: { type: [String, Number], default: null },
  cooldownHint: { type: String, default: "" },
  codeLabel: { type: String, default: "" },
  codeProp: { type: String, default: "" },
  codeRequired: { type: Boolean, default: false },
  codePlaceholder: { type: String, default: "000000" },
});

const emit = defineEmits([
  "update:method",
  "update:phoneId",
  "update:code",
  "request-code",
  "fill-local-code",
]);

function translateProp(val, map, fallbackEn) {
  if (!isEnglish.value || !val) return val;
  if (map[val]) return map[val];
  return /[\u4e00-\u9fff]/.test(val) && fallbackEn ? fallbackEn : val;
}

const resolvedMethodLabel = computed(() =>
  props.methodLabel
    ? translateProp(props.methodLabel, { "验证码接收方式": "Verification Method", "验证方式": "Verification Method" }, "Verification Method")
    : tt("验证方式", "Verification Method"),
);
const resolvedDeviceOptionLabel = computed(() =>
  props.deviceOptionLabel
    ? translateProp(props.deviceOptionLabel, { "受信任的 Apple 设备": "Trusted Apple Device", "受信任 Apple 设备": "Trusted Apple Device" }, "Trusted Apple Device")
    : tt("受信任 Apple 设备", "Trusted Apple Device"),
);
const resolvedSmsOptionLabel = computed(() =>
  props.smsOptionLabel
    ? translateProp(props.smsOptionLabel, { "受信任手机号短信": "Phone SMS", "手机号短信": "Phone SMS" }, "Phone SMS")
    : tt("手机号短信", "Phone SMS"),
);
const resolvedCircleOptionLabel = computed(() =>
  props.circleOptionLabel
    ? translateProp(props.circleOptionLabel, { "跨设备配对": "Device Pairing", "设备配对": "Device Pairing" }, "Device Pairing")
    : tt("设备配对", "Device Pairing"),
);
const resolvedPhoneLabel = computed(() =>
  props.phoneLabel
    ? translateProp(props.phoneLabel, { "受信任手机号": "Trusted Phone", "选择受信任手机号": "Trusted Phone" }, "Trusted Phone")
    : tt("受信任手机号", "Trusted Phone"),
);
const resolvedSmsRequestLabel = computed(() =>
  props.smsRequestLabel
    ? translateProp(props.smsRequestLabel, { "发送短信验证码": "Send SMS Code", "发送短信码": "Send SMS Code" }, "Send SMS Code")
    : tt("发送短信码", "Send SMS Code"),
);
const resolvedDeviceRequestLabel = computed(() =>
  props.deviceRequestLabel
    ? translateProp(props.deviceRequestLabel, { "请求设备验证码": "Request Device Code", "请求设备码": "Request Device Code" }, "Request Device Code")
    : tt("请求设备码", "Request Device Code"),
);
const resolvedLocalOwnerTitle = computed(() =>
  props.localOwnerTitle
    ? translateProp(props.localOwnerTitle, {}, "Verification device: Local virtual device (6-digit code ready)")
    : tt("验证设备：本机虚拟设备（可用本机 6 位码）", "Verification device: Local virtual device (6-digit code ready)"),
);
const resolvedLocalCodeButtonLabel = computed(() =>
  props.localCodeButtonLabel
    ? translateProp(props.localCodeButtonLabel, { "填入本机 6 位码": "Fill Local 6-Digit Code" }, "Fill Local 6-Digit Code")
    : tt("填入本机 6 位码", "Fill Local 6-Digit Code"),
);
const resolvedCooldownHint = computed(() => translateProp(props.cooldownHint, {}, "Wait at least 60s before requesting another code."));
const resolvedCodeLabel = computed(() =>
  props.codeLabel
    ? translateProp(props.codeLabel, { "6 位验证码": "6-Digit Code", "验证码": "Verification Code" }, "6-Digit Code")
    : tt("6 位验证码", "6-Digit Code"),
);

const phones = computed(() => {
  const raw =
    props.verification?.phones ||
    props.verification?.trusted_phones ||
    props.verification?.trustedPhones ||
    [];
  return Array.isArray(raw) ? raw : [];
});

const noTrustedDevices = computed(() =>
  Boolean(props.verification?.no_trusted_devices ?? props.verification?.noTrustedDevices),
);

const trustedDeviceNames = computed(() => {
  const list =
    props.verification?.trusted_device_names ||
    props.verification?.trustedDeviceNames ||
    [];
  return Array.isArray(list) ? list : [];
});

const trustedDeviceCount = computed(() =>
  Number(props.verification?.trusted_device_count ?? props.verification?.trustedDeviceCount ?? 0),
);

const ownerKind = computed(
  () => props.verification?.verification_owner || props.verification?.verificationOwner || "",
);

const deliveryWarning = computed(
  () => props.verification?.delivery_warning || props.verification?.deliveryWarning || "",
);

const smsHidden = computed(() =>
  Boolean(props.verification?.sms_hidden ?? props.verification?.smsHidden),
);

const phoneDiscoveryDegraded = computed(() =>
  Boolean(
    props.verification?.phone_discovery_degraded ??
      props.verification?.phoneDiscoveryDegraded,
  ),
);

const noTrustedDevicesAlert = computed(() => {
  if (phones.value.length > 0) {
    return {
      type: "warning",
      title: tt("未找到受信任设备", "No trusted devices found"),
      description: tt("请通过下方手机号接收短信验证码。", "Get the 6-digit code via SMS below."),
    };
  }
  if (phoneDiscoveryDegraded.value) {
    return {
      type: "error",
      title: tt("未读到设备或手机号", "Devices & phone numbers unavailable"),
      description: tt("请重试登录，或到 appleid.apple.com 检查双重认证设置。", "Retry sign-in or check 2FA settings at appleid.apple.com."),
    };
  }
  return {
    type: "error",
    title: tt("没有可用的设备或手机号", "No trusted devices or phone numbers"),
    description: tt("请先到 appleid.apple.com 添加手机号或登录受信任设备。", "Add a trusted phone number or device at appleid.apple.com first."),
  };
});

const smsUnavailableNote = computed(() => {
  if (!props.verification || phones.value.length > 0) return "";
  if (smsHidden.value) {
    return tt("当前不支持短信验证，请使用受信任设备。", "SMS unavailable for this session; use a trusted device.");
  }
  if (phoneDiscoveryDegraded.value) {
    return tt("未读到手机号，当前仅支持设备验证码。", "Phone numbers unavailable; use a trusted device code.");
  }
  if (noTrustedDevices.value) {
    return tt("请先到 appleid.apple.com 添加手机号后再试。", "Add a trusted phone number at appleid.apple.com first.");
  }
  return tt("未绑定手机号，暂仅支持设备验证码。", "No phone bound; device verification only.");
});

function handleMethodChange(nextMethod) {
  emit("update:method", nextMethod);
  if (nextMethod === "sms" && !props.phoneId && phones.value.length === 1) {
    const singleId = phones.value[0]?.id;
    if (singleId) {
      emit("update:phoneId", singleId);
    }
  }
}

const resolvedLocalCodeEligible = computed(() => {
  const explicit =
    props.verification?.local_code_eligible ?? props.verification?.localCodeEligible;
  if (explicit !== undefined && explicit !== null) {
    return Boolean(explicit);
  }
  return Boolean(props.localDeviceReady);
});

const externalOwnerTitle = computed(() => {
  if (trustedDeviceNames.value.length > 0) {
    return isEnglish.value
      ? `Verification device: External devices (${trustedDeviceNames.value.join(", ")})`
      : `验证设备：外部设备（${trustedDeviceNames.value.join("、")}）`;
  }
  if (trustedDeviceCount.value > 0) {
    return tt(
      "验证设备：外部设备（{n} 台）",
      "Verification device: External devices ({n})",
      { n: trustedDeviceCount.value },
    );
  }
  return tt("验证设备：外部 Apple 设备", "Verification device: External Apple device");
});

const requestAfterText = computed(() => {
  const raw =
    props.requestAfter ||
    props.verification?.request_after ||
    props.verification?.requestAfter ||
    null;
  if (!raw) return "";
  const dt = new Date(raw);
  return Number.isNaN(dt.getTime()) ? "" : dt.toLocaleTimeString();
});

function formatPhoneOptionLabel(phone) {
  if (!phone) return "";
  const lastTwo = phone.last_two_digits || phone.lastTwoDigits;
  return (
    phone.label ||
    phone.obfuscated_number ||
    phone.numberWithDialCode ||
    (lastTwo
      ? tt("手机号（尾号 {n}）", "Phone (••{n})", { n: lastTwo })
      : tt("手机号 #{id}", "Phone #{id}", { id: phone.id }))
  );
}
</script>
