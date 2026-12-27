<template>
  <template v-if="overview">
    <section v-if="unresolvedAttempts.length > 0" class="icloud-plus-panel__section icloud-plus-panel__section--warn lg-crystal-subrow">
      <h4>{{ tt("待核实订阅操作", "Pending Subscription Verification") }}</h4>
      <div class="icloud-plus-panel__attempts">
        <div v-for="item in unresolvedAttempts" :key="item.idempotencyKey" class="icloud-plus-panel__attempt-row lg-crystal-subrow">
          <span><strong>{{ attemptTitle(item) }}</strong><template v-if="item.currency && item.priceMinor"> · {{ item.currency }} {{ (item.priceMinor / 100).toFixed(2) }}</template></span>
          <el-tag :type="attemptTagType(item.state)" size="small" effect="plain">{{ attemptStateLabel(item.state) }}</el-tag>
          <el-button v-if="item.state === 'unknown'" size="small" type="warning" plain :disabled="blocked" @click="openResolveDialog(item)">{{ reviewLabel }}</el-button>
        </div>
      </div>
    </section>

    <details class="settings-disclosure">
      <summary>{{ tt("交易记录与商店会话详情", "Transaction History & Store Session") }}</summary>
      <dl class="detail-grid" style="margin-bottom: 10px">
        <div><dt>{{ t("accountsSec.icloudPlus.regionLabel") }}</dt><dd>{{ resolveFriendlyStoreRegion(overview) || overview.storeSession?.storeFront || "-" }}</dd></div>
        <div><dt>{{ tt("结算币种", "Currency") }}</dt><dd>{{ overview.storefrontCurrency || overview.storeSession?.currency || overview.plans?.currency || "-" }}</dd></div>
        <div><dt>{{ tt("Apple 账户余额", "Apple Account balance") }}</dt><dd class="store-balance">{{ balancePresentation.detailLabel }}</dd></div>
        <div><dt>{{ tt("余额更新时间", "Balance updated at") }}</dt><dd class="store-balance">{{ balancePresentation.observedAt ? formatTime(balancePresentation.observedAt, { seconds: true }) : "-" }}</dd></div>
      </dl>
      <div v-if="overview.storeSession.status === 'authenticated'" style="margin-bottom: 10px">
        <el-button size="small" plain :loading="logoutLoading" :disabled="blocked" @click="confirmLogoutStore()">{{ tt("清除本地商店会话", "Clear Local Store Session") }}</el-button>
      </div>
      <div v-if="overview.recentAttempts.length > 0" class="icloud-plus-panel__attempts">
        <div v-for="item in overview.recentAttempts" :key="item.idempotencyKey" class="icloud-plus-panel__attempt-row lg-crystal-subrow">
          <span><strong>{{ attemptTitle(item) }}</strong><template v-if="item.currency && item.priceMinor"> ({{ item.currency }} {{ (item.priceMinor / 100).toFixed(2) }})</template></span>
          <el-tag :type="attemptTagType(item.state)" size="small" effect="plain">{{ attemptStateLabel(item.state) }}</el-tag>
          <span class="field-help">{{ formatTime(item.updatedAt || item.createdAt, { seconds: true }) }}</span>
          <span v-if="item.errorMessage" class="field-help">{{ item.errorMessage }}</span>
          <el-button v-if="item.state === 'unknown'" size="small" type="warning" plain :disabled="blocked" @click="openResolveDialog(item)">{{ reviewLabel }}</el-button>
        </div>
      </div>
    </details>
  </template>
  <ICloudPlusDialogs :account-email="accountEmail" :ctx="dialogsCtx" />
  <el-dialog
    v-model="giftDialogVisible" append-to-body destroy-on-close
    :title="tt('站内兑换 Apple 礼品卡', 'Redeem Apple Gift Card')"
    width="min(480px, calc(100vw - 28px))"
    :show-close="!giftLoading" :close-on-click-modal="false" :close-on-press-escape="!giftLoading"
    @closed="clearGiftCardDialogSecrets"
  >
    <RequestAlert v-if="giftError" :error="giftError" closable @close="giftError = null" />
    <el-form v-if="giftStep === 'prepare'" label-position="top" :disabled="giftLoading" @submit.prevent="submitGiftCardPrepare">
      <p class="field-help">{{ tt("步骤 1/2：校验卡密格式并读取当前账户实时余额快照，尚不会触发核销。", "Step 1/2: Validate the gift card format and inspect the live account balance without redeeming yet.") }}</p>
      <el-form-item :label="tt('目标账号', 'Target Account')">
        <el-input :model-value="accountEmail || String(accountId)" disabled />
      </el-form-item>
      <el-form-item :label="tt('16 位礼品卡卡密（X 开头）', '16-Character Gift Card Code (Starts with X)')" required>
        <el-input v-model="giftCode" maxlength="32" autocomplete="off" spellcheck="false" :placeholder="tt('例如：XABC 1234 5678 DEF0', 'e.g. XABC 1234 5678 DEF0')" />
      </el-form-item>
    </el-form>
    <div v-else class="gift-card-confirm">
      <el-alert type="warning" :closable="false" show-icon :title="tt('单次不可逆提交：若结果未确认或需二次确认，请先核实 Apple 余额，切勿重复兑换。', 'Single non-retried submission: if unconfirmed or confirmation is required, check Apple balance first and never retry.')" />
      <dl class="detail-grid" style="margin: 10px 0">
        <div><dt>{{ tt("目标账号", "Account") }}</dt><dd>{{ giftPrepared?.accountEmail || accountEmail || "-" }}</dd></div>
        <div><dt>{{ tt("卡密尾号", "Card Hint") }}</dt><dd><strong>{{ giftPrepared?.codeHint || "-" }}</strong></dd></div>
        <div><dt>{{ tt("当前余额快照", "Current Balance") }}</dt><dd>{{ giftPrepared?.balanceDisplay || tt("未显示", "Not shown") }}</dd></div>
        <div><dt>{{ tt("预检有效期", "Expires At") }}</dt><dd>{{ giftPrepared?.expiresAt ? formatTime(giftPrepared.expiresAt, { seconds: true }) : "-" }}</dd></div>
      </dl>
      <el-checkbox v-model="giftConfirmChecked" :disabled="giftLoading">
        {{ tt("我已核对目标账号与卡密尾号，确认仅发起一次兑换请求", "I verified the account and card hint, and confirm a single redemption attempt") }}
      </el-checkbox>
    </div>
    <template #footer>
      <el-button :disabled="giftLoading" @click="giftDialogVisible = false">{{ t("common.cancel") }}</el-button>
      <el-button v-if="giftStep === 'confirm'" :disabled="giftLoading" @click="giftStep = 'prepare'; giftConfirmChecked = false; giftError = null">{{ tt("返回修改", "Back") }}</el-button>
      <el-button v-if="giftStep === 'prepare'" type="primary" :loading="giftLoading" @click="submitGiftCardPrepare">{{ tt("预检余额与表单", "Prepare & Check") }}</el-button>
      <el-button v-else type="primary" :loading="giftLoading" :disabled="!giftConfirmChecked || !giftPrepared?.submitUrl" @click="submitGiftCardRedeem">{{ tt("确认单次兑换", "Redeem Once") }}</el-button>
    </template>
  </el-dialog>
</template>

<script setup>
import { computed, onBeforeUnmount, ref } from "vue";
import { ElMessage, ElMessageBox } from "element-plus";
import {
  generateAccountDeviceCode, loginAccountStoreSession, logoutAccountStoreSession,
  prepareAccountGiftCardRedeem, redeemAccountGiftCard,
  requestAccountStoreSessionCode, resolveAccountICloudPlusPurchase, verifyAccountStoreSession,
} from "../../api/admin.js";
import { useI18n } from "../../i18n/index.js";
import { confirmationCancelled } from "../../utils/feedback.js";
import { normalizeNativeAuthError } from "../../utils/twoFactorCopy.js";
import { formatTime } from "../../utils/format.js";
import { attemptActionLabel, attemptStateLabel, attemptTagType, isZeroStoreBalance, resolveFriendlyStoreRegion, resolveStoreBalancePresentation } from "./icloudPlusHelpers.js";
import ICloudPlusDialogs from "./ICloudPlusDialogs.vue";
import RequestAlert from "../RequestAlert.vue";

const props = defineProps({
  accountId: { type: [Number, String], required: true },
  accountEmail: { type: String, default: "" },
  csrfToken: { type: String, default: "" },
  blocked: Boolean,
  overview: Object,
  unresolvedAttempts: Array,
  reviewLabel: String,
  tiers: Array,
  fillLocalCodeLabel: String,
});
const emit = defineEmits(["changed", "error"]);
const { t, tt } = useI18n();
const balancePresentation = computed(() => resolveStoreBalancePresentation(props.overview));
function showStoreSuccess(res, message) {
  const balance = (res?.balanceDisplay || res?.storeSession?.balanceDisplay || "").trim();
  if (!balance) {
    ElMessage.success(message);
    return;
  }
  if (isZeroStoreBalance(balance)) {
    ElMessage.success(tt("{message} · 余额 {balance}（无余额）", "{message} · Balance {balance} (Zero balance)", { message, balance }));
    return;
  }
  ElMessage.success(tt("{message} · 余额 {balance}", "{message} · Balance {balance}", { message, balance }));
}
function attemptTitle(item) {
  if (item.action !== "subscribe") return attemptActionLabel(item.action);
  const tier = props.tiers.find(t => t.id === item.offerName);
  return tier ? "iCloud+ " + tier.label : "iCloud+";
}
let alive = true;
onBeforeUnmount(() => { alive = false; });

const quickStoreLoading = ref(false), logoutLoading = ref(false);
const storeDialogVisible = ref(false), storeDialogStep = ref("login"), storeDialogLoading = ref(false), storeDialogError = ref(null);
const storePassword = ref(""), useLocalCodeOnManual = ref(true), storeChallengeId = ref(""), storeVerifyCode = ref("");
const storeVerifyMethod = ref("trusted_device"), storeVerificationOwner = ref(""), storeLocalCodeEligible = ref(false), storeTrustedDeviceCount = ref(0);
const storeTrustedDeviceNames = ref([]), storeNoTrustedDevices = ref(false), storeTrustedPhones = ref([]), storeSelectedPhoneId = ref(null);
const storeRequestAfter = ref(null), storeCodeReqLoading = ref(false), localCodeLoading = ref(false), resolveDialogVisible = ref(false);
const resolveLoading = ref(false), resolveError = ref(null), resolveTargetKey = ref(""), resolveState = ref("failed");
const resolveNote = ref("");
const giftDialogVisible = ref(false), giftStep = ref("prepare"), giftLoading = ref(false), giftError = ref(null);
const giftCode = ref(""), giftIdempotencyKey = ref(""), giftPrepared = ref(null), giftConfirmChecked = ref(false);
const busy = computed(() => quickStoreLoading.value || logoutLoading.value || storeDialogLoading.value ||
  storeCodeReqLoading.value || localCodeLoading.value || resolveLoading.value || giftLoading.value);

function clearStoreDialogSecrets() {
  storePassword.value = ""; storeVerifyCode.value = ""; storeChallengeId.value = "";
  storeVerifyMethod.value = "trusted_device"; storeVerificationOwner.value = ""; storeLocalCodeEligible.value = false;
  storeTrustedDeviceCount.value = 0; storeTrustedDeviceNames.value = []; storeNoTrustedDevices.value = false;
  storeTrustedPhones.value = []; storeSelectedPhoneId.value = null; storeRequestAfter.value = null;
  storeCodeReqLoading.value = false; storeDialogError.value = null; storeDialogStep.value = "login";
}
function applyStoreVerificationMeta(res) {
  if (!res) return;
  if (res.challengeId) storeChallengeId.value = res.challengeId;
  if (Array.isArray(res.trustedPhones)) storeTrustedPhones.value = res.trustedPhones;
  storeVerificationOwner.value = res.verificationOwner || ""; storeLocalCodeEligible.value = Boolean(res.localCodeEligible); storeTrustedDeviceCount.value = Number(res.trustedDeviceCount || 0);
  storeTrustedDeviceNames.value = Array.isArray(res.trustedDeviceNames) ? res.trustedDeviceNames : []; storeNoTrustedDevices.value = Boolean(res.noTrustedDevices); storeRequestAfter.value = res.requestAfter || null;
  if (res.method === "sms" || (storeNoTrustedDevices.value && storeTrustedPhones.value.length > 0)) storeVerifyMethod.value = "sms";
  else if (res.method === "trusted_device" || !storeNoTrustedDevices.value) storeVerifyMethod.value = "trusted_device";
  if (res.selectedPhoneId) storeSelectedPhoneId.value = res.selectedPhoneId;
  else if (storeTrustedPhones.value.length === 1) storeSelectedPhoneId.value = storeTrustedPhones.value[0]?.id ?? null;
  else if (!storeTrustedPhones.value.some((p) => p.id === storeSelectedPhoneId.value)) storeSelectedPhoneId.value = null;
}
function openStoreLoginDialog() { clearStoreDialogSecrets(); useLocalCodeOnManual.value = true; storeDialogVisible.value = true; }
function shouldFallbackToManualPassword(err) {
  const code = String(err?.code || "").toUpperCase();
  const status = Number(err?.status || 0);
  if (status === 422 && code === "INVALID_VERIFICATION_CODE") return true;
  if (status === 400 || status === 409) { return code === "STORE_CREDENTIALS_REQUIRED" || code.includes("AUTO_LOGIN") || code.includes("SAVED_CREDENTIALS") || code.includes("PASSWORD") || code === "INVALID_REQUEST" || code === "VALIDATION_FAILED"; }
  return false;
}
async function quickStoreLogin() {
  if (quickStoreLoading.value || props.blocked) return;
  quickStoreLoading.value = true; emit("error", null);
  try {
    const res = await loginAccountStoreSession(props.accountId, { use_saved_credentials: true, use_local_device_code: true }, props.csrfToken);
    if (!alive) return;
    if (res.status === "two_factor_required") {
      clearStoreDialogSecrets();
      applyStoreVerificationMeta(res);
      storeDialogStep.value = "verify";
      storeDialogVisible.value = true;
      return;
    }
    showStoreSuccess(res, tt("商店会话已连接", "Store session connected"));
    emit("changed", true);
  } catch (err) {
    if (!alive) return;
    const normalized = normalizeNativeAuthError(err, { action: "login", method: storeVerifyMethod.value, localCodeEligible: storeLocalCodeEligible.value, hasPhones: storeTrustedPhones.value.length > 0 });
    if (shouldFallbackToManualPassword(err)) {
      clearStoreDialogSecrets();
      useLocalCodeOnManual.value = true;
      storeDialogError.value = normalized;
      storeDialogVisible.value = true;
      return;
    }
    emit("error", normalized);
  } finally {
    if (alive) quickStoreLoading.value = false;
  }
}
async function submitStoreLogin() {
  if (storeDialogLoading.value) return;
  if (!storePassword.value) {
    storeDialogError.value = new Error(tt("请输入 Apple ID 登录密码", "Enter Apple ID password"));
    return;
  }
  storeDialogLoading.value = true; storeDialogError.value = null;
  const pwd = storePassword.value;
  const preferLocalCode = Boolean(useLocalCodeOnManual.value);
  storePassword.value = "";
  try {
    const res = await loginAccountStoreSession(props.accountId, { password: pwd, use_local_device_code: preferLocalCode }, props.csrfToken);
    if (!alive) return;
    if (res.status === "two_factor_required") {
      applyStoreVerificationMeta(res);
      storeDialogStep.value = "verify";
      return;
    }
    storeDialogVisible.value = false;
    showStoreSuccess(res, tt("商店会话已连接", "Store session connected"));
    emit("changed", true);
  } catch (err) {
    if (alive) storeDialogError.value = normalizeNativeAuthError(err, { action: "login", method: storeVerifyMethod.value, localCodeEligible: storeLocalCodeEligible.value, hasPhones: storeTrustedPhones.value.length > 0 });
  } finally {
    storePassword.value = "";
    if (alive) storeDialogLoading.value = false;
  }
}
async function fillStoreLocalCode() {
  if (localCodeLoading.value || storeDialogLoading.value) return;
  localCodeLoading.value = true; storeDialogError.value = null;
  try {
    const res = await generateAccountDeviceCode(props.accountId, props.csrfToken);
    if (!alive) return;
    if (res?.code) {
      storeVerifyMethod.value = "trusted_device";
      storeVerifyCode.value = res.code;
      ElMessage.success(props.fillLocalCodeLabel);
    }
  } catch (err) {
    if (alive) storeDialogError.value = err;
  } finally {
    if (alive) localCodeLoading.value = false;
  }
}
async function requestStoreVerificationCode() {
  if (storeCodeReqLoading.value || storeDialogLoading.value || !storeChallengeId.value) return;
  if (storeVerifyMethod.value === "sms" && !storeSelectedPhoneId.value) {
    storeDialogError.value = new Error(tt("请选择受信任手机号", "Select a trusted phone number"));
    return;
  }
  storeCodeReqLoading.value = true; storeDialogError.value = null;
  try {
    const res = await requestAccountStoreSessionCode(props.accountId, { challenge_id: storeChallengeId.value, method: storeVerifyMethod.value, phone_id: storeVerifyMethod.value === "sms" ? storeSelectedPhoneId.value : 0 }, props.csrfToken);
    if (!alive) return;
    applyStoreVerificationMeta(res);
    ElMessage.success(tt("已请求发送验证码", "Verification code requested"));
  } catch (err) {
    if (alive) storeDialogError.value = normalizeNativeAuthError(err, { action: "request_code", method: storeVerifyMethod.value, localCodeEligible: storeLocalCodeEligible.value, hasPhones: storeTrustedPhones.value.length > 0 });
  } finally {
    if (alive) storeCodeReqLoading.value = false;
  }
}
async function submitStoreVerify() {
  if (storeDialogLoading.value) return;
  const code = storeVerifyCode.value.trim();
  if (!/^\d{6}$/.test(code)) {
    storeDialogError.value = new Error(tt("请输入 6 位数字验证码", "Enter a 6-digit verification code"));
    return;
  }
  storeDialogLoading.value = true; storeDialogError.value = null; storeVerifyCode.value = "";
  try {
    const res = await verifyAccountStoreSession(props.accountId, { challenge_id: storeChallengeId.value, code, method: storeVerifyMethod.value, ...(storeVerifyMethod.value === "sms" && storeSelectedPhoneId.value ? { phone_id: storeSelectedPhoneId.value } : {}) }, props.csrfToken);
    if (!alive) return;
    storeDialogVisible.value = false;
    showStoreSuccess(res, tt("验证通过", "Verified"));
    emit("changed", true);
  } catch (err) {
    if (alive) storeDialogError.value = normalizeNativeAuthError(err, { action: "verify", method: storeVerifyMethod.value, localCodeEligible: storeLocalCodeEligible.value, hasPhones: storeTrustedPhones.value.length > 0 });
  } finally {
    if (alive) storeDialogLoading.value = false;
  }
}
function openResolveDialog(item) {
  resolveTargetKey.value = item.idempotencyKey; resolveState.value = "failed"; resolveNote.value = "";
  resolveError.value = null; resolveDialogVisible.value = true;
}
async function submitResolvePurchase() {
  if (props.blocked || resolveLoading.value || !resolveTargetKey.value) return;
  if (!resolveNote.value.trim()) {
    resolveError.value = new Error(tt("请填写核验备注", "Enter a resolution note"));
    return;
  }
  resolveLoading.value = true; resolveError.value = null;
  try {
    await resolveAccountICloudPlusPurchase(props.accountId, resolveTargetKey.value, { state: resolveState.value, resolution_note: resolveNote.value.trim() }, props.csrfToken);
    if (!alive) return;
    resolveDialogVisible.value = false;
    ElMessage.success(tt("已完成核验处置", "Resolution saved"));
    emit("changed", false);
  } catch (err) {
    if (alive) resolveError.value = err;
  } finally {
    if (alive) resolveLoading.value = false;
  }
}
async function confirmLogoutStore() {
  try {
    await ElMessageBox.confirm(tt("仅清除本地商店会话缓存，不影响已生效套餐。", "Clears local store session cache without affecting active plans."), tt("清除本地商店会话", "Clear Local Store Session"), { type: "warning" });
  } catch (err) {
    if (confirmationCancelled(err)) return;
    throw err;
  }
  if (!alive || props.blocked) return;
  logoutLoading.value = true; emit("error", null);
  try {
    await logoutAccountStoreSession(props.accountId, props.csrfToken);
    if (!alive) return;
    ElMessage.success(tt("已清除商店会话", "Store session cleared"));
    emit("changed", false);
  } catch (err) {
    if (alive) emit("error", err);
  } finally {
    if (alive) logoutLoading.value = false;
  }
}
function normalizeGiftCardCode(raw) {
  const normalized = String(raw || "").replace(/\s+/g, "").toUpperCase();
  return /^X[A-Z0-9]{15}$/.test(normalized) ? normalized : "";
}
function nextGiftCardKey() {
  const rand = typeof crypto !== "undefined" && typeof crypto.randomUUID === "function"
    ? crypto.randomUUID() : `${Date.now()}-${Math.random().toString(16).slice(2, 10)}`;
  return `gc-${props.accountId}-${rand}`;
}
function clearGiftCardDialogSecrets() {
  giftCode.value = ""; giftIdempotencyKey.value = ""; giftPrepared.value = null;
  giftConfirmChecked.value = false; giftError.value = null; giftStep.value = "prepare";
}
function openGiftCardDialog() {
  clearGiftCardDialogSecrets();
  giftDialogVisible.value = true;
}
async function submitGiftCardPrepare() {
  if (giftLoading.value || props.blocked) return;
  const normalized = normalizeGiftCardCode(giftCode.value);
  if (!normalized) {
    giftError.value = new Error(tt("请输入有效的 16 位 X 开头礼品卡卡密", "Enter a valid 16-character gift card code starting with X"));
    return;
  }
  const key = nextGiftCardKey();
  giftLoading.value = true; giftError.value = null;
  try {
    const res = await prepareAccountGiftCardRedeem(props.accountId, { idempotency_key: key, code: normalized }, props.csrfToken);
    if (!alive) return;
    giftIdempotencyKey.value = res.idempotencyKey || key;
    giftPrepared.value = res;
    giftConfirmChecked.value = false;
    giftStep.value = "confirm";
    if (res?.balanceDisplay?.trim()) emit("changed", false);
  } catch (err) {
    if (alive) giftError.value = err;
  } finally {
    if (alive) giftLoading.value = false;
  }
}
async function submitGiftCardRedeem() {
  if (giftLoading.value || props.blocked || !giftConfirmChecked.value || !giftPrepared.value?.submitUrl) return;
  const normalized = normalizeGiftCardCode(giftCode.value);
  const key = giftIdempotencyKey.value;
  const submitUrl = giftPrepared.value.submitUrl;
  giftCode.value = "";
  if (!normalized || !key) {
    giftError.value = new Error(tt("预检信息不完整，请重新预检", "Preparation expired or incomplete; please prepare again"));
    giftStep.value = "prepare";
    return;
  }
  giftLoading.value = true; giftError.value = null;
  try {
    const res = await redeemAccountGiftCard(props.accountId, { idempotency_key: key, code: normalized, submit_url: submitUrl, confirm_redeem: true }, props.csrfToken);
    if (!alive) return;
    giftDialogVisible.value = false;
    if (res.state === "completed") {
      const detail = res.balanceDisplay || res.creditDisplay || "";
      ElMessage.success(detail ? tt("礼品卡已入账：{detail}", "Gift card redeemed: {detail}", { detail }) : tt("礼品卡已入账", "Gift card redeemed"));
      emit("changed", true);
    } else if (res.state === "confirmation_required" || res.state === "unknown") {
      ElMessage.warning(tt("兑换结果未确认或需 Apple 确认，请先查看账户余额，切勿重复兑换。", "Redemption unconfirmed or requires Apple confirmation. Check balance first and do not retry."));
      emit("changed", true);
    } else {
      ElMessage.error(tt("礼品卡未被受理，请检查卡密状态。", "Gift card was rejected."));
      emit("changed", false);
    }
  } catch (err) {
    if (alive) giftError.value = err;
  } finally {
    giftCode.value = "";
    if (alive) giftLoading.value = false;
  }
}
const dialogsCtx = {
  storeDialogVisible, storeDialogStep, storeDialogLoading, storeDialogError, storePassword,
  useLocalCodeOnManual, storeChallengeId, storeVerifyCode, storeVerifyMethod, storeVerificationOwner,
  storeLocalCodeEligible, storeTrustedDeviceCount, storeTrustedDeviceNames, storeNoTrustedDevices,
  storeTrustedPhones, storeSelectedPhoneId, storeRequestAfter, storeCodeReqLoading, localCodeLoading,
  // The shared dialogs component also mounts its legacy, unused purchase dialog.
  subscribeDialogVisible: ref(false), subscribeLoading: ref(false), subscribeError: ref(null),
  selectedPlan: ref(null), confirmRecurring: ref(false),
  clearStoreDialogSecrets, submitStoreLogin, submitStoreVerify, fillStoreLocalCode, requestStoreVerificationCode,
  resolveDialogVisible, resolveLoading, resolveError, resolveState, resolveNote, submitResolvePurchase,
};

defineExpose({
  busy, quickStoreLoading, quickStoreLogin, openStoreLoginDialog, openGiftCardDialog,
  shouldFallbackToManualPassword,
});
</script>
<style scoped>
.store-balance { font-variant-numeric: tabular-nums; overflow-wrap: anywhere; }
.icloud-plus-panel__card, .icloud-plus-panel__section { border-radius: 16px; padding: 16px; display: grid; gap: 10px; }
.icloud-plus-panel__section--warn { border-color: var(--el-color-warning-light-5); background: var(--el-color-warning-light-9); }
.icloud-plus-panel__attempts { display: grid; gap: 6px; }
.icloud-plus-panel__attempt-row { display: flex; flex-wrap: wrap; align-items: center; justify-content: space-between; gap: 8px 12px; padding: 10px 12px; border-radius: 12px; }
</style>
