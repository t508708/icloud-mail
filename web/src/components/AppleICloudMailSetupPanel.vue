<template>
  <section class="icloud-setup lg-crystal-panel lg-conic-rim" aria-labelledby="icloud-mail-setup-heading">
    <header class="icloud-setup__header">
      <div class="icloud-setup__title-wrap">
        <h3 id="icloud-mail-setup-heading" class="icloud-setup__title">
          {{ tt("Apple iCloud 原生邮箱与隐藏邮箱转发设置", "Apple iCloud Mail & Hide My Email Forwarding Setup") }}
        </h3>
        <p class="icloud-setup__subtitle">
          {{ tt("支持非 @icloud.com 登录账号一键激活 iCloud、同意条款、创建官方 @icloud.com 邮箱，并在家庭共享订阅启用后随时切换隐藏邮箱（HME）原生转发目标。", "Activate iCloud, accept terms, create an official @icloud.com mailbox, and switch native Hide My Email forwarding targets.") }}
        </p>
      </div>
      <div class="icloud-setup__header-actions">
        <el-button size="small" plain :icon="Refresh" :loading="loading || refreshing" :disabled="isBusy || refreshingHme"
          data-testid="icloud-setup-refresh-btn" @click="loadSetup(true)">{{ tt("刷新状态", "Refresh") }}</el-button>
      </div>
    </header>
    <RequestAlert v-if="panelError" :error="panelError" closable @close="panelError = null" />
    <!-- 状态概览条 -->
    <div class="icloud-setup__overview lg-crystal-subrow" data-testid="icloud-setup-overview">
      <div class="icloud-setup__metric">
        <span class="icloud-setup__metric-label">{{ tt("原登录邮箱", "Original Login ID") }}</span>
        <strong class="icloud-setup__metric-value lg-tabular">{{ displayAccountEmail }}</strong>
      </div>
      <div class="icloud-setup__metric">
        <span class="icloud-setup__metric-label">{{ tt("服务分区", "Region") }}</span>
        <div class="icloud-setup__metric-tags"><el-tag size="small" effect="plain" :type="isChinaRegion ? 'warning' : 'info'" disable-transitions>{{ regionLabel }}</el-tag></div>
      </div>
      <div class="icloud-setup__metric">
        <span class="icloud-setup__metric-label">{{ tt("iCloud 激活与隐私条款", "iCloud & Privacy Terms") }}</span>
        <div class="icloud-setup__metric-tags"><el-tag size="small" effect="plain" :type="termsStatusTagType" disable-transitions>{{ termsStatusLabel }}</el-tag></div>
      </div>
      <div class="icloud-setup__metric">
        <span class="icloud-setup__metric-label">{{ tt("@icloud.com 原生邮箱", "Native @icloud.com Mailbox") }}</span>
        <div class="icloud-setup__metric-tags">
          <template v-if="hasICloudMailbox && resolvedICloudEmail">
            <span class="icloud-setup__mailbox-highlight lg-tabular" data-testid="icloud-created-email">{{ resolvedICloudEmail }}</span>
            <el-button size="small" link type="primary" :icon="CopyDocument" data-testid="copy-icloud-email-btn" @click="handleCopyICloudEmail">{{ tt("复制", "Copy") }}</el-button>
          </template>
          <el-tag v-else-if="mailPending" size="small" type="warning">{{ tt("创建待确认", "Awaiting confirmation") }}</el-tag>
          <el-tag v-else size="small" effect="plain">{{ hasICloudMailbox ? tt("已创建", "Ready") : tt("待创建 @icloud.com 邮箱", "Pending @icloud.com Mailbox") }}</el-tag>
        </div>
      </div>
    </div>

    <!-- 步骤一：激活启用 iCloud & 同意条款/隐私协议 & 获取推荐邮箱 -->
    <div v-if="showActivationStep" class="icloud-setup__card lg-crystal-subrow" data-testid="icloud-step-activate">
      <div class="icloud-setup__card-head">
        <div>
          <span class="icloud-setup__step-badge">{{ tt("步骤 1", "Step 1") }}</span>
          <strong class="icloud-setup__card-title">{{ tt("激活 iCloud、同意隐私协议并拉取推荐邮箱", "Activate iCloud, Accept Terms & Fetch Suggestions") }}</strong>
        </div>
      </div>
      <div class="icloud-setup__activate-controls">
        <div class="icloud-setup__checkbox-row">
          <el-checkbox v-model="useSavedCredentials" :disabled="activating || verifying">{{ tt("使用已保存凭据", "Use saved credentials") }}</el-checkbox>
          <el-checkbox v-model="useLocalDeviceCode" :disabled="activating || verifying">{{ tt("本机受信设备自动接码", "Auto-verify with local trusted device") }}</el-checkbox>
          <el-button link size="small" type="primary" :disabled="activating || verifying" @click="showTempPassword = !showTempPassword">
            {{ showTempPassword || !useSavedCredentials ? tt("收起临时密码", "Hide temporary password") : tt("输入临时密码", "Enter temporary password") }}
          </el-button>
        </div>
        <div v-if="showTempPassword || !useSavedCredentials" class="icloud-setup__password-row">
          <el-input
            v-model="tempPassword" type="password" show-password autocomplete="off" :disabled="activating || verifying"
            :placeholder="tt('输入该 Apple ID 登录密码（留空则使用已保存凭据）', 'Enter Apple ID password (leave blank to use stored credentials)')"
          />
        </div>
        <div class="icloud-setup__action-row">
          <el-button
            type="primary" :loading="activating" :disabled="verifying || (!useSavedCredentials && !tempPassword.trim())"
            data-testid="activate-icloud-btn" @click="handleActivate"
          >{{ tt("激活 iCloud 并获取推荐邮箱", "Activate iCloud & Fetch Suggestions") }}</el-button>
        </div>
      </div>
      <!-- 内联 2FA 验证框 -->
      <div v-if="twoFactorRequired" class="icloud-setup__2fa lg-crystal-subrow" data-testid="icloud-activate-2fa-box">
        <div class="icloud-setup__2fa-head">
          <strong>{{ tt("需要完成 Apple 双重认证（2FA）", "Apple Two-Factor Authentication Required") }}</strong>
          <span class="field-help">{{ tt("验证通过后将自动同意 iCloud 服务条款/隐私协议并拉取官方推荐邮箱。", "Once verified, iCloud terms will be accepted automatically and mailbox suggestions will load.") }}</span>
        </div>

        <div class="icloud-setup__2fa-row">
          <el-radio-group v-model="verifyMethod" size="small" :disabled="verifying || requestingCode">
            <el-radio-button value="trusted_device">{{ tt("受信任设备", "Trusted Device") }}</el-radio-button>
            <el-radio-button v-if="verifyPhones.length > 0 || verifyMethod === 'sms'" value="sms">{{ tt("短信手机号", "SMS Phone") }}</el-radio-button>
          </el-radio-group>

          <el-select
            v-if="verifyMethod === 'sms' && verifyPhones.length > 0" v-model="verifyPhoneId" size="small"
            class="icloud-setup__phone-select" :disabled="verifying || requestingCode" :placeholder="tt('选择接收短信的手机号', 'Select trusted phone')"
          >
            <el-option v-for="phone in verifyPhones" :key="phone.id" :label="phone.label || phone.number || `#${phone.id}`" :value="phone.id" />
          </el-select>

          <el-button
            v-if="verifyMethod === 'trusted_device' && verifyLocalCodeEligible" size="small" type="success" plain
            :loading="fillingLocalCode" :disabled="verifying || requestingCode" @click="handleFillLocalCode"
          >
            {{ tt("填入本机 6 位码", "Fill Local 6-Digit Code") }}
          </el-button>

          <el-button
            size="small" plain :loading="requestingCode"
            :disabled="verifying || (verifyMethod === 'sms' && verifyPhones.length > 0 && !verifyPhoneId)"
            data-testid="icloud-2fa-resend-btn" @click="handleResendCode"
          >
            {{ verifyMethod === "sms" ? tt("发送短信验证码", "Send SMS Code") : tt("重发验证码", "Resend Code") }}
          </el-button>
        </div>

        <div class="icloud-setup__2fa-submit">
          <el-input
            v-model="verifyCode" maxlength="6" inputmode="numeric" autocomplete="one-time-code" placeholder="000000"
            class="icloud-setup__code-input" :disabled="verifying" data-testid="icloud-2fa-code-input" @keyup.enter="handleVerifyActivation"
          />
          <el-button
            type="primary" :loading="verifying" :disabled="!/^\d{6}$/.test(verifyCode.trim())"
            data-testid="icloud-2fa-verify-btn" @click="handleVerifyActivation"
          >
            {{ tt("提交验证并激活", "Verify & Activate") }}
          </el-button>
        </div>
      </div>
    </div>

    <div v-if="mailPending" class="icloud-setup__card lg-crystal-subrow" role="status" data-testid="icloud-mail-pending">
      <strong v-if="setup.candidateEmail" class="icloud-setup__metric-value">{{ setup.candidateEmail }}</strong>
      <span>{{ tt("邮箱创建结果待确认。请点击「刷新状态」查看结果，无需重复提交。", "Mailbox creation is awaiting confirmation. Click Refresh to check the result. Do not resubmit.") }}</span>
    </div>
    <div v-else-if="setupLoaded && !hasICloudMailbox" class="icloud-setup__card lg-crystal-subrow" data-testid="icloud-step-create">
      <div>
        <span class="icloud-setup__step-badge">{{ tt("步骤 2", "Step 2") }}</span>
        <strong class="icloud-setup__card-title">{{ tt("选择推荐或自定义创建 @icloud.com 原生邮箱", "Choose a Suggested or Custom @icloud.com Mailbox") }}</strong>
      </div>
      <div v-if="suggestions.length > 0" class="icloud-setup__suggestions-block">
        <span class="icloud-setup__block-label">{{ tt("Apple 官方推荐邮箱（点击选中）：", "Official Apple Suggestions (click to select):") }}</span>
        <div class="icloud-setup__pill-list" role="radiogroup" :aria-label="tt('官方推荐邮箱', 'Suggested @icloud.com emails')">
          <button
            v-for="item in suggestions" :key="`${item.patternId}-${item.email}`" type="button" role="radio"
            class="icloud-setup__pill lg-tabular" :class="{ 'is-selected': selectionMode === 'suggestion' && selectedSuggestionEmail === item.email }"
            :aria-checked="selectionMode === 'suggestion' && selectedSuggestionEmail === item.email ? 'true' : 'false'"
            data-testid="icloud-suggestion-pill" @click="selectSuggestion(item)"
          >
            <span class="icloud-setup__pill-dot" aria-hidden="true" />
            <span>{{ item.email }}</span>
          </button>
        </div>
      </div>

      <!-- 自定义邮箱输入 + 实时可用性检测 -->
      <div class="icloud-setup__custom-block">
        <span class="icloud-setup__block-label">{{ tt("或输入自定义 @icloud.com 邮箱前缀 / 完整地址：", "Or enter a custom @icloud.com prefix / full address:") }}</span>
        <div class="icloud-setup__custom-row">
          <el-input
            v-model="customEmailInput" class="icloud-setup__custom-input" :disabled="creatingMailbox"
            :placeholder="tt('例如 myname 或 myname@icloud.com', 'e.g. myname or myname@icloud.com')"
            data-testid="icloud-custom-email-input" @input="onCustomEmailInput" @keyup.enter="handleCheckAvailability"
          >
            <template v-if="!customInputHasDomain" #append>@icloud.com</template>
          </el-input>
          <el-button plain :loading="checkingAvailability" :disabled="!customEmailInput.trim() || creatingMailbox"
            data-testid="check-availability-btn" @click="handleCheckAvailability">
            {{ tt("检查是否可用", "Check Availability") }}
          </el-button>
        </div>

        <div v-if="customEmailPreview && selectionMode === 'custom'" class="icloud-setup__preview-row">
          <span class="field-help">{{ tt("目标地址预览：", "Target preview: ") }}<code class="lg-tabular">{{ customEmailPreview }}</code></span>
        </div>

        <div v-if="availabilityResult" class="icloud-setup__availability"
          :class="addressAvailable ? 'is-ok' : 'is-unavailable'" data-testid="availability-result-badge">
          <template v-if="addressAvailable">
            <strong>{{ tt("✓ 该 @icloud.com 邮箱可用", "✓ This @icloud.com address is available") }}</strong>
            <span v-if="availabilityResult.email" class="lg-tabular">（{{ availabilityResult.email }}）</span>
          </template>
          <strong v-else>{{ availabilityUnavailableText }}</strong>
        </div>
      </div>

      <!-- 联动切换隐藏邮箱转发目标 -->
      <div v-if="canConfigureHmeOnCreate" class="icloud-setup__create-options">
        <el-checkbox v-model="setAsHmeForwardTo" :disabled="creatingMailbox" data-testid="create-set-hme-checkbox">
          {{ tt("创建后同时将隐藏邮箱转发目标切换为此 @icloud.com 邮箱", "Also switch Hide My Email forwarding target to this @icloud.com mailbox after creation") }}
        </el-checkbox>
      </div>

      <div class="icloud-setup__action-row">
        <el-button type="primary" :loading="creatingMailbox" :disabled="!resolvedCreateEmail || checkingAvailability"
          data-testid="create-icloud-mail-btn" @click="handleCreateMailbox">
          {{ tt("确认创建 @icloud.com 邮箱", "Create @icloud.com Mailbox") }}
          <span v-if="resolvedCreateEmail"> ({{ resolvedCreateEmail }})</span>
        </el-button>
      </div>
    </div>

    <div v-if="showHmeForwardingCard" class="icloud-setup__card lg-crystal-subrow" data-testid="hme-native-forwarding-card">
      <button type="button" class="icloud-setup__hme-toggle" data-testid="hme-forwarding-toggle"
        :aria-expanded="hmeExpanded" @click="hmeExpanded = !hmeExpanded">
        <span class="icloud-setup__card-title">{{ tt("隐藏邮箱（HME）原生转发目标切换", "Hide My Email Native Forwarding Target") }}</span>
        <span class="icloud-setup__step-badge">{{ hmeExpanded ? tt("收起", "Collapse") : tt("展开", "Expand") }}</span>
      </button>
      <el-alert v-if="hmeSyncBannerText" :title="hmeSyncBannerText" type="warning"
        show-icon :closable="false" data-testid="hme-forward-sync-warning" />
      <template v-if="hmeExpanded">
        <div class="icloud-setup__hme-current">
          <span class="field-help">{{ tt("当前生效转发目标：", "Active forwarding target: ") }}</span>
          <strong class="lg-tabular" data-testid="hme-current-forward-to">{{ currentHmeForwardTo || tt("未设置", "Not Set") }}</strong>
          <el-tag v-if="currentHmeTargetKind" size="small" :type="hmeKindTagType(currentHmeTargetKind)" effect="plain" disable-transitions>
            {{ formatHmeKindLabel(currentHmeTargetKind) }}
          </el-tag>
          <el-button size="small" plain :icon="Refresh" :loading="refreshingHme" :disabled="isBusy"
            data-testid="refresh-hme-targets-btn" @click="handleRefreshHmeForwarding">
            {{ tt("刷新候选邮箱", "Refresh Candidates") }}
          </el-button>
        </div>

        <div v-if="hmeTargets.length > 0" class="icloud-setup__hme-selector">
          <div class="icloud-setup__hme-radios" role="radiogroup" :aria-label="tt('可选隐藏邮箱转发目标', 'Available HME forwarding targets')">
            <button
              v-for="target in hmeTargets" :key="target.email" type="button" role="radio"
              class="icloud-setup__hme-option lg-tabular"
              :class="{ 'is-selected': selectedHmeTarget === target.email, 'is-disabled': !isSelfHmeTarget(target) }"
              :disabled="!isSelfHmeTarget(target) || isBusy || refreshingHme"
              :aria-checked="selectedHmeTarget === target.email ? 'true' : 'false'"
              data-testid="hme-target-option" @click="selectHmeTarget(target)"
            >
              <span class="icloud-setup__pill-dot" aria-hidden="true" />
              <span class="icloud-setup__hme-email">{{ target.email }}</span>
              <el-tag size="small" :type="hmeKindTagType(target.kind)" effect="plain" disable-transitions>
                {{ formatHmeKindLabel(target.kind) }}
              </el-tag>
              <el-tag v-if="currentHmeForwardTo && target.email.toLowerCase() === currentHmeForwardTo.toLowerCase()"
                size="small" type="success" effect="light" disable-transitions>
                {{ tt("当前生效", "Active") }}
              </el-tag>
            </button>
          </div>
          <p v-if="hasExternalHmeTargets" class="field-help" style="margin: 0" data-testid="hme-external-route-hint">
            {{ tt("外部转发邮箱仅在此展示，如需切换至外部收件箱请使用下方「邮件转发配置」中的独立可达路由流程。", "External forwarding addresses are read-only here; manage them via the independent reachable-route flow in Mail Forwarding below.") }}
          </p>

          <div class="icloud-setup__action-row">
            <el-button type="primary" size="small" :loading="updatingHme" :disabled="!canApplyHmeTarget"
              data-testid="apply-hme-forward-btn" @click="handleApplyHmeForwarding">
              {{ tt("应用切换", "Apply Target") }}
            </el-button>
          </div>
        </div>
        <p v-else class="field-help" style="margin: 0">
          {{ tt("暂未读取到可选转发目标，点击「刷新候选邮箱」从 Apple 实时同步。", "No candidate targets loaded yet; click 'Refresh Candidates' to sync from Apple.") }}
        </p>
      </template>
    </div>
  </section>
</template>

<script setup>
import { CopyDocument, Refresh } from "@element-plus/icons-vue";
import { ElMessage } from "element-plus";
import { computed, onBeforeUnmount, ref, watch } from "vue";
import {
  activateICloudMailSetup, checkICloudMailAvailability, createICloudMailAddress,
  generateAccountDeviceCode, getAccountHMEForwarding, getICloudMailSetup,
  normalizeICloudAddressDraft, updateAccountHMEForwarding, verifyICloudMailActivation,
} from "../api/admin.js";
import { useI18n } from "../i18n/index.js";
import { copyText } from "../utils/clipboard.js";
import { normalizeNativeAuthError } from "../utils/twoFactorCopy.js";
import RequestAlert from "./RequestAlert.vue";

const props = defineProps({
  accountId: { type: [Number, String], required: true },
  accountEmail: { type: String, default: "" },
  csrfToken: { type: String, default: "" },
});

const emit = defineEmits(["updated", "busy"]);
const { tt } = useI18n();
const loading = ref(false), refreshing = ref(false), setupLoaded = ref(false);
const panelError = ref(null), setup = ref(null);
const activating = ref(false), useSavedCredentials = ref(true), useLocalDeviceCode = ref(true);
const showTempPassword = ref(false), tempPassword = ref("");
const twoFactorRequired = ref(false), verifyMethod = ref("trusted_device"), verifyPhoneId = ref(null);
const verifyPhones = ref([]), verifyLocalCodeEligible = ref(false), verifyCode = ref("");
const verifying = ref(false), requestingCode = ref(false), fillingLocalCode = ref(false);
const selectionMode = ref("suggestion"), selectedSuggestionEmail = ref(""), selectedPatternId = ref("");
const customEmailInput = ref(""), checkingAvailability = ref(false), availabilityResult = ref(null);
const setAsHmeForwardTo = ref(true), creatingMailbox = ref(false);
const hmeExpanded = ref(false);
let autoRefreshedHme = false, pendingHmeRefresh = false;
const hmeState = ref(null), selectedHmeTarget = ref(""), refreshingHme = ref(false), updatingHme = ref(false);
let loadController = null, loadSeq = 0, unmounted = false;

const isBusy = computed(() =>
  loading.value || refreshing.value || activating.value || verifying.value || creatingMailbox.value || updatingHme.value,
);
watch(isBusy, (val) => emit("busy", val));

const displayAccountEmail = computed(() => setup.value?.accountEmail || props.accountEmail || "-");
const isChinaRegion = computed(() => {
  const reg = String(setup.value?.region || "").trim().toLowerCase();
  return reg === "cn" || reg === "china" || reg === "guizhou" || reg === "gcbd";
});
const regionLabel = computed(() => isChinaRegion.value ? tt("云上贵州国区", "China Mainland (GCBD)") : tt("全球区", "Global"));
const mailPending = computed(() => ["submitted", "unconfirmed"].includes(setup.value?.mailCreationState));
const hasICloudMailbox = computed(() => setup.value?.mailCreationState
  ? setup.value.mailCreationState === "ready" : Boolean(setup.value?.hasICloudMailbox));
const resolvedICloudEmail = computed(() =>
  String(setup.value?.icloudEmail || hmeState.value?.icloudEmail || setup.value?.createdEmail || "").trim(),
);

const termsStatusTagType = computed(() => {
  if (!setup.value) return "info";
  return setup.value.icloudActivated && setup.value.termsAccepted && !setup.value.termsUpdateNeeded ? "success" : "warning";
});
const termsStatusLabel = computed(() => {
  if (!setup.value) return tt("读取中…", "Loading…");
  if (setup.value.termsUpdateNeeded) return tt("需同意更新条款", "Terms Update Needed");
  if (setup.value.icloudActivated && setup.value.termsAccepted) return tt("已同意", "Accepted");
  return tt("待激活同意", "Pending Activation & Terms");
});

const suggestions = computed(() => (Array.isArray(setup.value?.suggestions) ? setup.value.suggestions : []));
const showActivationStep = computed(() => {
  if (!setup.value || mailPending.value) return false;
  return twoFactorRequired.value || termsStatusTagType.value !== "success" || (!hasICloudMailbox.value && !suggestions.value.length);
});

const customInputHasDomain = computed(() => customEmailInput.value.includes("@"));
const customEmailPreview = computed(() => normalizeICloudAddressDraft(customEmailInput.value));
const addressAvailable = computed(() => availabilityResult.value?.available && availabilityResult.value.validFormat !== false);
const availabilityUnavailableText = computed(() => {
  if (!availabilityResult.value) return "";
  if (availabilityResult.value.reason) return availabilityResult.value.reason;
  if (availabilityResult.value.validFormat === false) {
    return tt("邮箱格式不符合 Apple @icloud.com 规范", "Invalid @icloud.com address format");
  }
  return tt("该 @icloud.com 邮箱不可用或已被占用", "This @icloud.com address is unavailable");
});

const canConfigureHmeOnCreate = computed(() => Boolean(setup.value?.familySharedStorageActive || setup.value?.hmeAvailable));
const resolvedCreateEmail = computed(() => {
  if (!setupLoaded.value || mailPending.value || hasICloudMailbox.value || isBusy.value) return "";
  if (selectionMode.value === "suggestion" && selectedSuggestionEmail.value) return selectedSuggestionEmail.value;
  if (selectionMode.value === "custom" && customEmailInput.value.trim()) {
    if (availabilityResult.value && availabilityResult.value.available === false) return "";
    return availabilityResult.value?.email || customEmailPreview.value;
  }
  return selectedSuggestionEmail.value || "";
});
const resolvedCreatePatternId = computed(() => (selectionMode.value === "suggestion" ? selectedPatternId.value : ""));

const hmeTargets = computed(() => hmeState.value?.targets ?? setup.value?.hmeTargets ?? []);
const hmeTargetsComplete = computed(() => hmeState.value?.hmeTargetsComplete ?? setup.value?.hmeTargetsComplete);
const hmeStatus = computed(() => hmeState.value?.hmeForwardStatus ??
  (setup.value?.hmeForwardStatus || (setup.value?.hmeForwardSyncPending ? "pending" : "")));
const pendingDesiredHmeEmail = computed(() => {
  if (!["pending_first_alias", "pending"].includes(hmeStatus.value)) return "";
  return (hmeState.value?.hmeForwardTarget || setup.value?.hmeForwardTarget || setup.value?.createdEmail || resolvedICloudEmail.value).trim().toLowerCase();
});
const currentHmeForwardTo = computed(() =>
  hmeState.value?.selectedForwardTo ?? (setup.value?.hmeSelectedForwardTo || hmeTargets.value.find((item) => item.selected)?.email ||
    (hmeStatus.value === "confirmed" ? setup.value.hmeForwardTarget : "") || ""),
);
const currentHmeTargetKind = computed(() => {
  if (!currentHmeForwardTo.value) return "";
  return hmeTargets.value.find((item) => item.email.toLowerCase() === currentHmeForwardTo.value.toLowerCase())?.kind || "";
});
const showHmeForwardingCard = computed(() => setupLoaded.value);
function isSelfHmeTarget(target) {
  return Boolean(target?.email?.trim()) && ["original_email", "icloud_email"].includes(target.kind);
}
function selectHmeTarget(target) {
  if (!target?.email || !isSelfHmeTarget(target)) return;
  selectedHmeTarget.value = target.email;
}
function selfTarget(email) {
  return hmeTargets.value.find((item) => item.email.toLowerCase() === email.toLowerCase() && isSelfHmeTarget(item));
}
function restoreHmeSelection() {
  const desired = pendingDesiredHmeEmail.value;
  const match = selfTarget(desired || currentHmeForwardTo.value);
  selectedHmeTarget.value = match?.email || (desired ? "" : hmeTargets.value.find(isSelfHmeTarget)?.email || "");
}
const pendingDesiredTargetMissing = computed(() => Boolean(pendingDesiredHmeEmail.value && !selfTarget(pendingDesiredHmeEmail.value)));
const hmeSyncBannerText = computed(() => {
  const notes = hmeState.value ? [] : [setup.value?.hmeForwardSyncWarning];
  if (hmeStatus.value === "pending_first_alias") {
    notes.push(tt("请先创建首个隐藏邮箱别名，再刷新状态。", "Create your first Hide My Email alias, then refresh."));
  } else if (pendingDesiredTargetMissing.value) {
    notes.push(tt("请刷新候选邮箱，等待目标地址出现。", "Refresh candidates until the target appears."));
  }
  if (pendingDesiredHmeEmail.value) notes.push(tt("待转发至 {email}", "Pending forwarding to {email}", { email: pendingDesiredHmeEmail.value }));
  else if (hmeStatus.value === "pending") notes.push(tt("转发待确认，请刷新状态。", "Forwarding pending. Please refresh."));
  return notes.filter(Boolean).join(" ");
});
const hasExternalHmeTargets = computed(() => hmeTargets.value.some((item) => !isSelfHmeTarget(item)));
const canApplyHmeTarget = computed(() => {
  const target = selectedHmeTarget.value.trim();
  if (isBusy.value || refreshingHme.value || !target || !selfTarget(target)) return false;
  return target.toLowerCase() !== currentHmeForwardTo.value.toLowerCase() ||
    ["pending", "pending_first_alias"].includes(hmeStatus.value);
});

function formatHmeKindLabel(kind) {
  if (kind === "original_email") return tt("原邮箱", "Original Email");
  if (kind === "icloud_email") return tt("新注册/原生 iCloud 邮箱", "Native iCloud Email");
  if (kind === "alias_email") return tt("别名邮箱", "Alias Email");
  return tt("外部转发路由", "External Route");
}
function hmeKindTagType(kind) {
  if (kind === "icloud_email") return "success";
  if (kind === "original_email") return "primary";
  return "info";
}

function syncFromSetupPayload(nextSetup) {
  if (!nextSetup) return;
  setup.value = nextSetup;
  setupLoaded.value = true;
  hmeState.value = null;

  if (nextSetup.savedCredentialsReady === false && !tempPassword.value) {
    useSavedCredentials.value = false;
    showTempPassword.value = true;
  } else if (nextSetup.savedCredentialsReady) {
    useSavedCredentials.value = true;
  }
  if (typeof nextSetup.localCodeEligible === "boolean") {
    useLocalDeviceCode.value = nextSetup.localCodeEligible;
  }

  const nextSuggestions = Array.isArray(nextSetup.suggestions) ? nextSetup.suggestions : [];
  if (nextSuggestions.length > 0 && !customEmailInput.value.trim()) {
    const chosen = nextSuggestions.find((item) => item.email === selectedSuggestionEmail.value) || nextSuggestions[0];
    selectedSuggestionEmail.value = chosen.email;
    selectedPatternId.value = chosen.patternId || "";
    selectionMode.value = "suggestion";
  } else if (nextSuggestions.length === 0 && !selectedSuggestionEmail.value) {
    selectionMode.value = "custom";
  }

  restoreHmeSelection();
}

function syncTwoFactorChallenge(res) {
  twoFactorRequired.value = true;
  const phones = Array.isArray(res?.phones) && res.phones.length > 0
    ? res.phones
    : Array.isArray(res?.trustedPhones) ? res.trustedPhones : [];
  verifyPhones.value = phones;
  verifyLocalCodeEligible.value = Boolean(res?.localCodeEligible);
  verifyMethod.value = res?.method === "sms" && phones.length > 0 ? "sms" : "trusted_device";
  const preferredPhoneId = Number(res?.phoneId || res?.selectedPhoneId || 0);
  verifyPhoneId.value = preferredPhoneId > 0 ? preferredPhoneId : phones.length > 0 ? phones[0].id : null;
}

function mailUnconfirmed(err) {
  return (err?.status === 502 && err.code === "ICLOUD_MAIL_WRITE_UNCONFIRMED") ||
    (err?.status === 409 && err.code === "ICLOUD_MAIL_UNCONFIRMED");
}
async function loadSetup(forceRefresh = false) {
  if (!props.accountId) return;
  if (loadController) loadController.abort();
  const controller = new AbortController();
  loadController = controller;
  const seq = ++loadSeq;
  refreshingHme.value = false;
  const targetId = props.accountId;

  if (forceRefresh) refreshing.value = true;
  else loading.value = true;
  panelError.value = null;

  try {
    const res = await getICloudMailSetup(targetId, { refresh: Boolean(forceRefresh), signal: controller.signal });
    if (unmounted || seq !== loadSeq || String(props.accountId) !== String(targetId)) return;
    // A lagging mailbox read must not unlock another write or discard fresh forwarding data.
    if (mailPending.value && !res.hasICloudMailbox && res.mailCreationState !== "ready") {
      if (!res.mailCreationState || res.mailCreationState === "missing") res.mailCreationState = setup.value.mailCreationState;
      res.candidateEmail ||= setup.value.candidateEmail;
    }
    syncFromSetupPayload(res);
  } catch (err) {
    if (err?.name === "AbortError" || unmounted || seq !== loadSeq || props.accountId !== targetId) return;
    if (mailUnconfirmed(err)) markMailPending(err);
    else panelError.value = err;
  } finally {
    if (!unmounted && seq === loadSeq) {
      loading.value = false;
      refreshing.value = false;
    }
  }
}

async function handleCopyICloudEmail() {
  if (!resolvedICloudEmail.value) return;
  if (await copyText(resolvedICloudEmail.value)) {
    ElMessage.success(tt("已复制 @icloud.com 邮箱地址", "Copied @icloud.com address"));
  }
}

async function handleActivate() {
  if (isBusy.value || mailPending.value || !props.accountId) return;
  const pwd = tempPassword.value.trim();
  activating.value = true;
  panelError.value = null;
  try {
    const res = await activateICloudMailSetup(
      props.accountId,
      {
        ...(pwd ? { password: pwd } : {}),
        use_saved_credentials: Boolean(useSavedCredentials.value && !pwd),
        use_local_device_code: Boolean(useLocalDeviceCode.value),
      },
      { csrfToken: props.csrfToken },
    );
    tempPassword.value = "";
    if (res.status === "two_factor_required" || res.status === "verification_required") {
      syncTwoFactorChallenge(res);
      return;
    }
    twoFactorRequired.value = false;
    verifyCode.value = "";
    syncFromSetupPayload(res);
    ElMessage.success(
      res.hasICloudMailbox
        ? tt("iCloud 已激活，检测到已有 @icloud.com 邮箱", "iCloud activated; existing @icloud.com mailbox detected")
        : tt("iCloud 已激活并同意条款，请选择或创建 @icloud.com 邮箱", "iCloud activated and terms accepted; choose your @icloud.com address"),
    );
    emit("updated", res);
  } catch (err) {
    panelError.value = normalizeNativeAuthError(err, {
      action: "login", method: verifyMethod.value, localCodeEligible: useLocalDeviceCode.value, hasPhones: verifyPhones.value.length > 0,
    });
  } finally {
    activating.value = false;
  }
}

async function handleFillLocalCode() {
  if (fillingLocalCode.value || !props.accountId) return;
  fillingLocalCode.value = true;
  panelError.value = null;
  try {
    const res = await generateAccountDeviceCode(props.accountId, props.csrfToken);
    const code = String(res?.code || "").trim();
    if (/^\d{6}$/.test(code)) {
      verifyMethod.value = "trusted_device";
      verifyCode.value = code;
      ElMessage.success(tt("已填入本机 6 位验证码", "Filled 6-digit code from local device"));
    }
  } catch (err) {
    panelError.value = err;
  } finally {
    fillingLocalCode.value = false;
  }
}

async function handleResendCode() {
  if (requestingCode.value || !props.accountId) return;
  requestingCode.value = true;
  panelError.value = null;
  try {
    const res = await verifyICloudMailActivation(
      props.accountId,
      {
        action: "request_code",
        method: verifyMethod.value,
        ...(verifyMethod.value === "sms" && verifyPhoneId.value ? { phone_id: verifyPhoneId.value } : {}),
      },
      { csrfToken: props.csrfToken },
    );
    if (res?.phones?.length > 0) verifyPhones.value = res.phones;
    ElMessage.success(tt("验证码已重新发送", "Verification code sent"));
  } catch (err) {
    panelError.value = normalizeNativeAuthError(err, {
      action: "request_code", method: verifyMethod.value, localCodeEligible: verifyLocalCodeEligible.value, hasPhones: verifyPhones.value.length > 0,
    });
  } finally {
    requestingCode.value = false;
  }
}

async function handleVerifyActivation() {
  const code = verifyCode.value.trim();
  if (verifying.value || !/^\d{6}$/.test(code) || !props.accountId) return;
  verifying.value = true;
  panelError.value = null;
  try {
    const res = await verifyICloudMailActivation(
      props.accountId,
      {
        action: "verify", code, method: verifyMethod.value,
        ...(verifyMethod.value === "sms" && verifyPhoneId.value ? { phone_id: verifyPhoneId.value } : {}),
      },
      { csrfToken: props.csrfToken },
    );
    twoFactorRequired.value = false;
    verifyCode.value = "";
    syncFromSetupPayload(res);
    ElMessage.success(tt("双重认证通过，已同意条款并获取推荐邮箱", "Verified! Terms accepted and mailbox suggestions loaded"));
    emit("updated", res);
  } catch (err) {
    panelError.value = normalizeNativeAuthError(err, {
      action: "verify", method: verifyMethod.value, localCodeEligible: verifyLocalCodeEligible.value, hasPhones: verifyPhones.value.length > 0,
    });
  } finally {
    verifying.value = false;
  }
}

function selectSuggestion(item) {
  if (!item?.email) return;
  selectionMode.value = "suggestion";
  selectedSuggestionEmail.value = item.email;
  selectedPatternId.value = item.patternId || "";
}

function onCustomEmailInput() {
  availabilityResult.value = null;
  if (customEmailInput.value.trim()) selectionMode.value = "custom";
  else if (selectedSuggestionEmail.value) selectionMode.value = "suggestion";
}

async function handleCheckAvailability() {
  const draft = customEmailInput.value.trim();
  if (!draft || checkingAvailability.value || !props.accountId) return;
  checkingAvailability.value = true;
  panelError.value = null;
  selectionMode.value = "custom";
  try {
    availabilityResult.value = await checkICloudMailAvailability(props.accountId, draft, { csrfToken: props.csrfToken });
  } catch (err) {
    panelError.value = err;
  } finally {
    checkingAvailability.value = false;
  }
}

function markMailPending(err, email = "") {
  const candidateEmail = err.data?.candidate_email || err.details?.candidate_email || setup.value?.candidateEmail || email;
  setup.value = { ...setup.value, mailCreationState: "unconfirmed", candidateEmail };
}
async function handleCreateMailbox() {
  const accountId = props.accountId;
  const email = resolvedCreateEmail.value;
  if (!email || checkingAvailability.value || !accountId) return;
  creatingMailbox.value = true;
  panelError.value = null;
  try {
    const payload = {
      email,
      ...(resolvedCreatePatternId.value ? { pattern_id: resolvedCreatePatternId.value } : {}),
      ...(canConfigureHmeOnCreate.value ? { set_as_hme_forward_to: Boolean(setAsHmeForwardTo.value) } : {}),
    };
    const res = await createICloudMailAddress(accountId, payload, { csrfToken: props.csrfToken });
    if (unmounted || props.accountId !== accountId) return;
    availabilityResult.value = null;
    customEmailInput.value = "";
    syncFromSetupPayload(res);
    const createdAddr = res.icloudEmail || res.createdEmail || email;
    if (res.hmeForwardSyncWarning) {
      ElMessage.warning(res.hmeForwardSyncWarning);
    } else {
      ElMessage.success(tt("已成功创建 @icloud.com 原生邮箱：{email}", "Created @icloud.com mailbox: {email}", { email: createdAddr }));
    }
    emit("updated", res);
  } catch (err) {
    if (unmounted || props.accountId !== accountId) return;
    if (mailUnconfirmed(err)) {
      markMailPending(err, err.status === 502 ? email : "");
      await loadSetup(true);
    } else panelError.value = err;
  } finally {
    creatingMailbox.value = false;
  }
}

async function handleRefreshHmeForwarding({ silent = false } = {}) {
  const accountId = props.accountId;
  if (!accountId || unmounted) return;
  if (refreshingHme.value || isBusy.value) {
    if (silent) pendingHmeRefresh = true;
    return;
  }
  const seq = loadSeq;
  const current = () => !unmounted && props.accountId === accountId && loadSeq === seq;
  refreshingHme.value = true;
  if (!silent) panelError.value = null;
  try {
    const res = await getAccountHMEForwarding(accountId, { refresh: true, signal: loadController?.signal });
    if (!current()) return;
    hmeState.value = res;
    restoreHmeSelection();
  } catch (err) {
    if (current() && err?.name !== "AbortError") panelError.value = err;
  } finally {
    if (current()) refreshingHme.value = false;
  }
}

watch([hmeExpanded, isBusy, refreshingHme], ([open, busy, refreshing]) => {
  if (busy || refreshing || !setupLoaded.value) return;
  const needsRefresh = !hmeTargetsComplete.value || !hmeTargets.value.length || !currentHmeForwardTo.value;
  if (!pendingHmeRefresh && (!open || autoRefreshedHme || !needsRefresh)) return;
  autoRefreshedHme = true;
  pendingHmeRefresh = false;
  void handleRefreshHmeForwarding({ silent: true });
});

async function handleApplyHmeForwarding() {
  const accountId = props.accountId;
  const target = selectedHmeTarget.value.trim();
  if (!canApplyHmeTarget.value || !accountId) return;
  updatingHme.value = true;
  panelError.value = null;
  try {
    const res = await updateAccountHMEForwarding(accountId, target, { csrfToken: props.csrfToken });
    if (unmounted || props.accountId !== accountId) return;
    hmeState.value = res;
    const applied = res.selectedForwardTo;
    const resolvedPending = applied?.toLowerCase() === target.toLowerCase();
    if (!resolvedPending) return await loadSetup(true);
    setup.value = {
      ...setup.value, hmeForwardStatus: "confirmed", hmeForwardTarget: applied,
      hmeForwardSyncPending: false, hme_forward_sync_pending: false, hmeForwardSyncWarning: "", hme_forward_sync_warning: "",
      hmeSelectedForwardTo: applied, hme_selected_forward_to: applied, hmeTargets: res.targets, hme_targets: res.targets,
      hmeTargetsComplete: res.hmeTargetsComplete,
    };
    restoreHmeSelection();
    ElMessage.success(tt("已将隐藏邮箱转发目标切换至 {email}", "Switched Hide My Email forwarding to {email}", { email: applied }));
    emit("updated", setup.value || res);
  } catch (err) {
    if (unmounted || props.accountId !== accountId) return;
    if (err?.status === 409 && err.code === "HME_FIRST_ALIAS_REQUIRED") await loadSetup(true);
    else panelError.value = err;
  } finally {
    updatingHme.value = false;
  }
}

watch(() => props.accountId, (nextId) => {
  hmeExpanded.value = false;
  autoRefreshedHme = false;
  pendingHmeRefresh = false;
  refreshingHme.value = false;
  setup.value = null; setupLoaded.value = false; hmeState.value = null; panelError.value = null;
  twoFactorRequired.value = false; verifyCode.value = ""; tempPassword.value = ""; availabilityResult.value = null;
  customEmailInput.value = ""; selectedSuggestionEmail.value = ""; selectedPatternId.value = ""; selectedHmeTarget.value = "";
  if (nextId) void loadSetup(false);
}, { immediate: true });
onBeforeUnmount(() => { unmounted = true; if (loadController) loadController.abort(); });

defineExpose({
  reload: () => loadSetup(true),
  refreshHmeState: () => handleRefreshHmeForwarding({ silent: true }),
});
</script>

<style scoped>
.icloud-setup { border-radius: 18px; padding: 16px 18px; display: flex; flex-direction: column; gap: 12px; min-width: 0; }
.icloud-setup__header { display: flex; align-items: flex-start; justify-content: space-between; flex-wrap: wrap; gap: 10px 16px; }
.icloud-setup__title-wrap { min-width: 0; flex: 1 1 280px; }
.icloud-setup__title { margin: 0; font-size: 15px; font-weight: 700; color: var(--lg-text-strong, var(--text)); }
.icloud-setup__subtitle { margin: 4px 0 0; font-size: 12.5px; line-height: 1.45; color: var(--text-secondary); }
.icloud-setup__header-actions { display: flex; align-items: center; gap: 8px; flex-shrink: 0; }
.icloud-setup__overview { display: grid; grid-template-columns: repeat(auto-fit, minmax(190px, 1fr)); gap: 10px 16px; padding: 12px 14px; border-radius: 14px; }
.icloud-setup__metric { display: flex; flex-direction: column; gap: 4px; min-width: 0; }
.icloud-setup__metric-label { font-size: 11.5px; color: var(--text-secondary); }
.icloud-setup__metric-value { font-size: 13px; font-weight: 600; color: var(--text); overflow-wrap: anywhere; }
.icloud-setup__metric-tags { display: flex; flex-wrap: wrap; align-items: center; gap: 6px; }
.icloud-setup__mailbox-highlight { display: inline-flex; align-items: center; padding: 2px 9px; border-radius: 999px; font-size: 12.5px; font-weight: 700; color: var(--el-color-success-dark-2); background: var(--el-color-success-light-9); border: 1px solid var(--el-color-success-light-5); overflow-wrap: anywhere; }
.icloud-setup__card { border-radius: 14px; padding: 13px 15px; display: flex; flex-direction: column; gap: 10px; }
.icloud-setup__card-head { display: flex; align-items: center; justify-content: space-between; flex-wrap: wrap; gap: 8px; }
.icloud-setup__step-badge { display: inline-flex; align-items: center; padding: 2px 8px; margin-right: 8px; border-radius: 999px; font-size: 11px; font-weight: 700; color: var(--primary); background: var(--primary-soft); }
.icloud-setup__card-title { font-size: 13.5px; font-weight: 650; color: var(--text); }
.icloud-setup__activate-controls { display: flex; flex-direction: column; gap: 10px; }
.icloud-setup__checkbox-row, .icloud-setup__action-row, .icloud-setup__2fa-row, .icloud-setup__2fa-submit, .icloud-setup__custom-row, .icloud-setup__hme-current { display: flex; flex-wrap: wrap; align-items: center; gap: 8px 14px; }
.icloud-setup__password-row { max-width: 440px; }
.icloud-setup__2fa { border-radius: 12px; padding: 12px 14px; display: flex; flex-direction: column; gap: 10px; }
.icloud-setup__2fa-head { display: flex; flex-direction: column; gap: 2px; font-size: 13px; }
.icloud-setup__phone-select { min-width: 190px; }
.icloud-setup__code-input { width: 150px; }
.icloud-setup__suggestions-block, .icloud-setup__custom-block, .icloud-setup__hme-selector { display: flex; flex-direction: column; gap: 8px; }
.icloud-setup__block-label { font-size: 12.5px; font-weight: 560; color: var(--text-secondary); }
.icloud-setup__pill-list, .icloud-setup__hme-radios { display: flex; flex-wrap: wrap; gap: 8px; }
.icloud-setup__pill, .icloud-setup__hme-option { display: inline-flex; align-items: center; gap: 7px; padding: 6px 12px; border-radius: 999px; font-family: inherit; font-size: 13px; font-weight: 560; cursor: pointer; color: var(--text); background: var(--lg-row-bg, var(--surface-subtle)); border: 1px solid var(--lg-row-border, var(--border)); transition: border-color 0.15s ease, background-color 0.15s ease; }
.icloud-setup__pill:hover, .icloud-setup__hme-option:hover { border-color: var(--primary); }
.icloud-setup__pill.is-selected, .icloud-setup__hme-option.is-selected { color: var(--primary); border-color: var(--primary); background: var(--primary-soft); }
.icloud-setup__hme-option.is-disabled { opacity: 0.58; cursor: not-allowed; }
.icloud-setup__pill-dot { width: 7px; height: 7px; border-radius: 50%; background: var(--text-muted, var(--border)); }
.icloud-setup__pill.is-selected .icloud-setup__pill-dot, .icloud-setup__hme-option.is-selected .icloud-setup__pill-dot { background: var(--primary); }
.icloud-setup__custom-input { flex: 1 1 260px; max-width: 420px; }
.icloud-setup__availability { display: inline-flex; flex-wrap: wrap; align-items: center; gap: 4px; width: fit-content; padding: 5px 11px; border-radius: 10px; font-size: 12.5px; }
.icloud-setup__availability.is-ok { color: var(--el-color-success-dark-2); background: var(--el-color-success-light-9); border: 1px solid var(--el-color-success-light-5); }
.icloud-setup__availability.is-unavailable { color: var(--el-color-danger-dark-2); background: var(--el-color-danger-light-9); border: 1px solid var(--el-color-danger-light-5); }
.icloud-setup__hme-email { overflow-wrap: anywhere; }
.icloud-setup__hme-toggle { display: flex; align-items: center; justify-content: space-between; gap: 8px; min-height: 36px; border: 0; background: transparent; padding: 0; text-align: start; font: inherit; cursor: pointer; }
.icloud-setup__hme-toggle .icloud-setup__step-badge { flex-shrink: 0; margin: 0; }
</style>
