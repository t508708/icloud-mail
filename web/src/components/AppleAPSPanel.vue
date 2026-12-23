<template>
  <div class="td-studio">
    <RequestAlert v-if="panelError" :error="panelError" closable @close="panelError = null" />
    <div v-if="isSessionOrDeviceRefreshErr(panelError)" class="td-error-recovery-bar" role="status">
      <span class="td-error-recovery-bar__text">{{ describeSessionOrDeviceRecovery(panelError) }}</span>
      <el-button size="small" type="warning" :disabled="actionBlocked" @click="triggerErrorRecoveryLogin">{{ tt("重新原生登录", "Re-sign In") }}</el-button>
    </div>
    <el-alert v-if="status && !status.sidecarConfigured" type="info" :closable="false" show-icon :title="tt('当前未启用虚拟设备协同服务，离线 6 位码不可用；仍可在下方手动导入 PEM 证书。', 'Virtual device service is not active; offline 6-digit codes are unavailable, though manual PEM import remains supported below.')" />

    <div class="td-hero-grid">
      <article class="td-card td-device-card lg-surface lg-surface--card lg-crystal-panel lg-conic-rim">
        <div class="td-card__head">
          <div class="td-card__eyebrow-group">
            <span class="td-kicker">{{ tt("虚拟 Mac 受信任通道", "Virtual Mac Trusted Channel") }}</span>
            <span class="td-legacy-note">{{ tt("（原：推送监听）", "(Legacy: Push Listener)") }}</span>
            <span v-if="deviceSpecText" class="td-spec-pill">{{ deviceSpecText }}</span>
          </div>
          <span class="td-status-pill" :class="`is-${statusVisualTone}`"><i class="td-status-pill__dot" aria-hidden="true" />{{ stateLabel }}</span>
        </div>

        <div class="td-device-card__body">
          <div class="td-device-card__copy">
            <h3 class="td-device-card__title">{{ tt("Apple 登录弹窗实时接收", "Live Apple Sign-In Prompts") }}</h3>
            <p class="td-device-card__desc">{{ deviceHeadline }} · {{ deviceSubtitle }}</p>
            <div class="td-chip-row">
              <span v-if="accountEmail" class="td-chip">{{ accountEmail }}</span>
              <span v-if="status?.deviceRegistered" class="td-chip is-success">{{ tt("已登记：{name}", "Registered: {name}", { name: status.deviceName || "MacBook Pro" }) }}</span>
              <span v-else-if="status?.configured" class="td-chip is-warning">{{ tt("尚未登记到受信任列表", "Not yet in trusted list") }}</span>
            </div>
          </div>
          <div class="td-mac-art" :class="{ 'is-online': isOnline }" aria-hidden="true">
            <svg viewBox="0 0 88 64" fill="none">
              <rect x="10" y="6" width="68" height="44" rx="6" class="td-mac-art__frame" />
              <rect x="14" y="10" width="60" height="36" rx="3" class="td-mac-art__screen" />
              <circle cx="44" cy="28" r="9" class="td-mac-art__glow" />
              <path d="M40.5 28.2l2.4 2.4 4.8-5.2" stroke="currentColor" stroke-width="2" stroke-linecap="round" stroke-linejoin="round" />
              <path d="M4 52h80l-3 5H7l-3-5z" class="td-mac-art__base" />
              <rect x="36" y="52" width="16" height="2.2" rx="1.1" class="td-mac-art__notch" />
            </svg>
          </div>
        </div>

        <p class="td-plain-guide lg-crystal-subrow">
          <strong>{{ tt("作用说明", "What it does") }}</strong>{{ tt("：让服务器像你的苹果电脑一样直接收到 Apple 登录确认弹窗和验证码。", ": Receive Apple sign-in prompts and verification codes directly on the server like a trusted Mac. ") }}<strong>{{ tt("何时开启", "When to enable") }}</strong>{{ tt("：需要后台无人值守自动续期登录时建议开启；", ": Recommended for unattended background session renewal; ") }}<strong>{{ tt("不开启的区别", "If disabled") }}</strong>{{ tt("：平时收发邮件和分配隐藏邮箱不受影响，仅在账号需要重新验证时需你手动在手机上点「允许」并填写验证码。", ": Mail and alias creation continue unaffected; you only approve and enter a code manually on re-verification.") }}
        </p>

        <div class="td-metrics-row">
          <div class="td-metric lg-crystal-subrow">
            <span class="td-metric__dot" :class="{ 'is-on': !nativeAuthLoading && nativeAuthenticated }" />
            <div>
              <span class="td-metric__label">{{ tt("Apple 登录状态", "Apple Session") }}</span>
              <strong class="td-metric__value">{{ nativeAuthLoading ? tt("加载中…", "Loading…") : (nativeAuthenticated ? tt("已在线", "Online") : tt("未登录", "Not signed in")) }}</strong>
            </div>
          </div>
          <div class="td-metric lg-crystal-subrow">
            <span class="td-metric__dot" :class="{ 'is-on': isConnected, 'is-warn': isConnecting }" />
            <div><span class="td-metric__label">{{ tt("实时接收状态", "Live Receiver") }}</span><strong class="td-metric__value">{{ stateLabel }}</strong></div>
          </div>
          <div class="td-metric lg-crystal-subrow">
            <span class="td-metric__dot" :class="{ 'is-on': Boolean(status?.configured && !status?.certExpired) }" />
            <div><span class="td-metric__label">{{ tt("推送证书有效至", "Cert Valid Until") }}</span><strong class="td-metric__value">{{ certExpiryShort }}</strong></div>
          </div>
        </div>

        <p v-if="status?.lastErrorMessage && !isConnected" class="td-inline-warn">{{ localizeErrorMessage(status.lastErrorMessage) }}</p>

        <div class="td-actions-bar">
          <el-button v-if="isConnected" plain :loading="disconnectLoading" :disabled="actionBlocked" @click="handleDisconnect">{{ tt("暂停实时接收", "Pause Live Prompts") }}</el-button>
          <el-button v-else-if="isConnecting" type="primary" plain :loading="true" :disabled="true">{{ tt("正在建立连接…", "Connecting…") }}</el-button>
          <el-button v-else type="primary" :disabled="actionBlocked || !effectiveCanEnablePush" @click="handleConnect">{{ tt("开启实时接收", "Enable Live Prompts") }}</el-button>
          <el-button v-if="status?.sidecarConfigured && !status?.configured" type="primary" plain :disabled="actionBlocked" @click="certSectionRef?.runProvision?.()">{{ tt("一键准备推送证书", "Auto-Provision Push Cert") }}</el-button>
          <el-button v-if="!nativeAuthLoading && !nativeAuthenticated" plain :disabled="actionBlocked" @click="emit('request-native-login')">{{ tt("原生设备登录", "Device Sign-In") }}</el-button>
          <el-button v-else-if="nativeAuthenticated && (deviceTokenMissing || childNeedsCredentialRefresh)" type="warning" plain :disabled="actionBlocked" @click="emit('request-native-login', { mode: 'refresh_device_credentials' })">{{ tt("补全设备凭据并重推", "Refresh Device Credentials") }}</el-button>
          <el-button plain :icon="Refresh" :loading="loading" :disabled="actionBlocked" @click="loadStatus()">{{ tt("刷新", "Refresh") }}</el-button>
        </div>

        <div v-if="effectiveDisabledReason && !isConnected && !isConnecting" class="td-precheck-reason" :class="{ 'is-handover': handoverPolling }" role="status">
          <span class="td-precheck-reason__dot" aria-hidden="true" />
          <span>{{ effectiveDisabledReason }}</span>
        </div>
      </article>

      <article class="td-card td-code-card lg-surface lg-surface--card lg-crystal-panel lg-conic-rim">
        <div class="td-card__head">
          <div>
            <span class="td-kicker">{{ tt("身份验证", "2FA Verification") }}</span>
            <h3 class="td-code-card__title">{{ tt("本机 6 位动态验证码", "Local 6-Digit Verification Code") }}</h3>
          </div>
          <span class="td-shield-badge" :class="{ 'is-ready': canGenerateCode }">{{ canGenerateCode ? tt("可离线产码", "Offline Ready") : tt("待就绪", "Not Ready") }}</span>
        </div>

        <p class="td-code-card__subtitle">{{ tt("由绑定的虚拟 Mac 离线实时生成，用于登录确认与自动保活。", "Generated offline by your bound virtual Mac for sign-in confirmation and keepalive.") }}</p>

        <div
          class="td-code-stage lg-crystal-subrow"
          :class="{ 'is-shown': Boolean(generatedCode) }"
          role="button"
          tabindex="0"
          :title="generatedCode ? tt('点击复制验证码', 'Click to copy code') : tt('点击下方按钮生成验证码', 'Click button below to generate code')"
          @click="generatedCode ? copyCodeText(generatedCode, tt('已复制 6 位验证码', 'Copied 6-digit code')) : null"
          @keydown.enter.prevent="generatedCode ? copyCodeText(generatedCode, tt('已复制 6 位验证码', 'Copied 6-digit code')) : null"
        >
          <span v-if="generatedCode" class="td-code-stage__digits">{{ formatSixDigits(generatedCode) }}</span>
          <span v-else class="td-code-stage__placeholder">•••&nbsp;&nbsp;•••</span>
          <div v-if="generatedCode" class="td-code-stage__progress-track">
            <div class="td-code-stage__progress-bar" :style="{ width: `${codeProgressPercent}%` }" />
          </div>
          <span class="td-code-stage__hint">
            <template v-if="generatedCode">{{ tt("约 {sec} 秒后自动隐藏 · 点击复制", "Hides in ~{sec}s · Click to copy", { sec: codeRemainingSec }) }}</template>
            <template v-else-if="canGenerateCode">{{ tt("点击下方按钮生成 6 位受信任设备验证码", "Click below to generate a 6-digit device code") }}</template>
            <template v-else>{{ tt("需先完成推送证书准备与设备接入", "Provision push certificate and bind device first") }}</template>
          </span>
        </div>

        <div class="td-code-card__actions">
          <el-button type="primary" class="td-code-card__primary" :loading="codeLoading" :disabled="actionBlocked || !canGenerateCode" @click="handleGenerateCode">
            {{ generatedCode ? tt("刷新验证码", "Refresh Code") : tt("显示 6 位验证码 →", "Show 6-Digit Code →") }}
          </el-button>
          <el-button plain :disabled="!generatedCode" @click="copyCodeText(generatedCode, tt('已复制 6 位验证码', 'Copied 6-digit code'))">{{ tt("复制", "Copy") }}</el-button>
          <el-button v-if="generatedCode" text @click="clearGeneratedCode">{{ tt("隐藏", "Hide") }}</el-button>
        </div>
        <div class="td-code-card__foot">{{ tt("仅手动或审批后即时显示，不落盘、不写入日志。", "Shown on demand only; never persisted to disk or logs.") }}</div>
      </article>
    </div>

    <div v-if="approvedPairingCode" class="td-pairing-banner lg-surface lg-surface--card lg-crystal-panel lg-conic-rim" role="status">
      <div>
        <span class="td-kicker">{{ tt("新设备配对码", "Device Pairing Code") }}</span>
        <div class="td-pairing-banner__code">{{ formatSixDigits(approvedPairingCode) }}</div>
        <p class="td-device-card__desc">{{ tt("请在 2 分钟内输入至发起配对的 Apple 设备。", "Enter on the requesting Apple device within 2 minutes.") }}</p>
      </div>
      <div class="td-actions-bar">
        <el-button type="primary" size="small" @click="copyCodeText(approvedPairingCode, tt('已复制配对码', 'Copied pairing code'))">{{ tt("复制配对码", "Copy Code") }}</el-button>
        <el-button size="small" plain @click="approvedPairingCode = ''">{{ tt("隐藏", "Hide") }}</el-button>
      </div>
    </div>

    <APSSignInApprovalsSection v-if="actionablePendingEvents.length > 0" :pending-events="actionablePendingEvents" :all-events="status?.pendingEvents || []" :responding-txn="respondingTxn" :action-blocked="actionBlocked" :native-authenticated="nativeAuthenticated" data-approve-label="允许并显示验证码" :approve-label="tt('允许并显示验证码', 'Allow & Show Code')" @respond-sign-in="respondSignIn" @approve-circle="handleApproveCircle" />

    <APSCertProvisionSection
      ref="certSectionRef" :account-id="accountId" :account-email="accountEmail" :account-enabled="accountEnabled"
      :native-authenticated="nativeAuthenticated" :device-token-missing="deviceTokenMissing" :csrf-token="csrfToken"
      :status="status" :device-spec-text="deviceSpecText" :action-blocked="actionBlocked" :import-loading="importLoading"
      :import-error="importError" :format-model-name="formatDeviceModelName"
      @busy-change="childSectionBusy = $event" @credential-refresh-needed="childNeedsCredentialRefresh = $event"
      @status-patched="handleChildStatusPatched" @credential-deleted="handleChildCredentialDeleted"
      @error="panelError = $event" @import-submit="submitImport" @clear-import-error="importError = null"
      @request-native-login="emit('request-native-login', $event)"
    />
  </div>
</template>

<script setup>
import { Refresh } from "@element-plus/icons-vue";
import { ElMessage } from "element-plus";
import { computed, onActivated, onBeforeUnmount, onDeactivated, onMounted, ref, watch } from "vue";
import * as i18nMod from "../i18n/index.js";
import { approveAccountCirclePairing, generateAccountDeviceCode, importAccountAPSCredential, respondAccountAPSSignIn } from "../api/admin.js";
import { connectAccountAPSChannel, disconnectAccountAPSChannel, fetchAccountAPSStatus, isAPSHandoverConflict, normalizeAPSPrecheckStatus, resolveAPSDisabledReason } from "../api/admin/apsStatus.js";
import { emitApprovalChanged } from "../composables/useApprovalRealtimeSync.js";
import { copyText } from "../utils/clipboard.js";
import { humanizeDoctorText, normalizeAppleOsDisplay } from "../utils/deviceDoctorSemantics.js";
import { formatTime } from "../utils/format.js";
import { createLiveRefresh } from "../utils/liveRefresh.js";
import RequestAlert from "./RequestAlert.vue";
import { describeSessionOrDeviceRecovery, isSessionOrDeviceRefreshErr, resolveRecoveryLoginOptions } from "./aps/apsDeviceHelpers.js";
import APSCertProvisionSection from "./aps/APSCertProvisionSection.vue";
import APSSignInApprovalsSection from "./aps/APSSignInApprovalsSection.vue";

defineOptions({ name: "AppleAPSPanel" });

const _i18n = typeof i18nMod !== "undefined" && typeof i18nMod.useI18n === "function" ? i18nMod.useI18n() : null;
const tt = (zh, en, params = {}) =>
  _i18n ? _i18n.tt(zh, en, params) : String(zh || "").replace(/\{(\w+)\}/g, (_, k) => params[k] ?? "");
const isEn = () => Boolean(_i18n?.isEnglish?.value);

const props = defineProps({
  accountId: { type: [Number, String], required: true },
  accountEmail: { type: String, default: "" },
  accountEnabled: { type: Boolean, default: true },
  nativeAuthenticated: { type: Boolean, default: false },
  nativeAuthLoading: { type: Boolean, default: false },
  deviceTokenMissing: { type: Boolean, default: false },
  csrfToken: { type: String, default: "" },
  busy: { type: Boolean, default: false },
  panelVisible: { type: Boolean, default: true },
});
const emit = defineEmits(["busy", "updated", "request-native-login"]);

const certSectionRef = ref(null);
const loading = ref(false);
const statusLoadedOnce = ref(false);
const connectLoading = ref(false);
const disconnectLoading = ref(false);
const importLoading = ref(false);
const importError = ref(null);
const codeLoading = ref(false);
const childSectionBusy = ref(false);
const childNeedsCredentialRefresh = ref(false);
const respondingTxn = ref("");
const panelError = ref(null);
const status = ref(null);
const handoverNotice = ref("");
const handoverPolling = ref(false);
const generatedCode = ref("");
const codeTotalSec = ref(60);
const codeRemainingSec = ref(0);
const approvedPairingCode = ref("");

let codeExpiresAtMs = 0;
let codeTimer = null;
let handoverRetryTimer = null;
let handoverEpoch = 0;
let panelActive = true;
let alive = true;
let seq = 0;
let mutationSeq = 0;

function localizePrecheckReason(rawReason, code = "") {
  if (!rawReason) return "";
  if (!isEn()) return rawReason;
  const c = String(code || "").toUpperCase();
  if (c === "AWAITING_HANDOVER" || c === "APPLE_RUNTIME_NOT_OWNER" || c === "RUNTIME_HANDOVER_IN_PROGRESS" || /交接/.test(rawReason)) {
    return "Instance connection handover in progress (recovers automatically in a few seconds).";
  }
  if (/停用/.test(rawReason)) return "This account is disabled; enable it before starting live prompts.";
  if (/过期/.test(rawReason)) return "Push certificate expired; re-provision or import a new certificate below.";
  if (/一键准备推送证书|尚未准备/.test(rawReason)) return "Prepare or import a push certificate first before enabling live prompts.";
  return humanizeDoctorText(rawReason);
}

function localizeErrorMessage(raw) {
  if (!raw) return "";
  return isEn() ? humanizeDoctorText(raw) : raw;
}

function capturePanelGuard() {
  return { accountId: String(props.accountId ?? ""), generation: status.value?.deviceGeneration ?? null, opSeq: ++mutationSeq };
}

function isSameAccountGuard(guard) {
  return alive && String(props.accountId ?? "") === guard.accountId;
}

function isGuardCurrent(guard, { checkGeneration = false, requireLatestOp = false } = {}) {
  if (!isSameAccountGuard(guard)) return false;
  if (requireLatestOp && guard.opSeq !== mutationSeq) return false;
  if (checkGeneration && guard.generation !== null && status.value?.deviceGeneration != null && status.value.deviceGeneration !== guard.generation) {
    return false;
  }
  return true;
}

const internalBusy = computed(() =>
  loading.value || connectLoading.value || disconnectLoading.value || importLoading.value || codeLoading.value || childSectionBusy.value || Boolean(respondingTxn.value),
);
const actionBlocked = computed(() => props.busy || internalBusy.value);
const isConnected = computed(() => status.value?.connectionState === "connected");
const isConnecting = computed(() => connectLoading.value || status.value?.connectionState === "connecting");
function triggerErrorRecoveryLogin() {
  const opts = resolveRecoveryLoginOptions(panelError.value);
  panelError.value = null;
  emit("request-native-login", opts);
}
const isOnline = computed(() => isConnected.value && props.nativeAuthenticated);
const canGenerateCode = computed(() => Boolean(status.value?.sidecarConfigured && status.value?.configured));
const effectiveCanEnablePush = computed(() =>
  Boolean(status.value && !isConnected.value && !isConnecting.value && !handoverPolling.value && status.value.canEnablePush),
);
const effectiveDisabledReason = computed(() => {
  if (handoverNotice.value) return localizePrecheckReason(handoverNotice.value, "AWAITING_HANDOVER");
  if (!status.value || isConnected.value || isConnecting.value || effectiveCanEnablePush.value) return "";
  const raw = resolveAPSDisabledReason(status.value, { accountEnabled: props.accountEnabled });
  return localizePrecheckReason(raw, status.value?.disabledReasonCode);
});
const isInitialStatusLoading = computed(() => loading.value && !statusLoadedOnce.value);
const stateLabel = computed(() => {
  if (isInitialStatusLoading.value && !status.value) return tt("加载中…", "Loading…");
  const s = status.value?.connectionState || "disconnected";
  const map = {
    connected: tt("实时接收中", "Live"),
    connecting: tt("正在建立连接", "Connecting"),
    error: tt("连接异常", "Error"),
    disconnected: tt("未开启", "Paused"),
  };
  return map[s] || s;
});
const statusVisualTone = computed(() => {
  if (isInitialStatusLoading.value && !status.value) return "muted";
  const s = status.value?.connectionState || "disconnected";
  return s === "connected" ? "success" : s === "connecting" ? "warning" : s === "error" ? "danger" : "muted";
});
const deviceSpecText = computed(() => {
  if (!status.value) return "";
  const model = formatDeviceModelName(status.value.deviceDisplayName || status.value.deviceModel || "");
  const osRaw = status.value.deviceOsVersion
    ? (/^(macOS|iOS|iPadOS)/i.test(String(status.value.deviceOsVersion)) ? status.value.deviceOsVersion : `macOS ${status.value.deviceOsVersion}`)
    : "";
  const os = normalizeAppleOsDisplay(osRaw, status.value.osDisplay || "");
  return [model, os].filter(Boolean).join(" · ");
});
const deviceHeadline = computed(() => {
  if (!status.value) return tt("正在读取设备状态…", "Loading device status…");
  if (isConnected.value) return status.value.deviceName || tt("虚拟 Mac 实时接收已开启", "Virtual Mac live prompts active");
  if (isConnecting.value) return tt("正在建立实时接收通道", "Connecting live prompt channel");
  return status.value.configured
    ? (status.value.deviceName || tt("虚拟 Mac 已就绪", "Virtual Mac ready"))
    : tt("尚未准备推送证书", "Push certificate not configured");
});
const deviceSubtitle = computed(() => {
  if (!status.value) return tt("正在同步设备身份与检查结果", "Syncing device identity and prechecks");
  if (isConnected.value) return tt("可直接收到 Apple 登录确认弹窗与验证码", "Receiving Apple sign-in prompts and codes directly");
  if (isConnecting.value) return tt("后台正在建立 Apple 推送连接", "Connecting to Apple push service");
  return status.value.configured
    ? tt("点击下方「开启实时接收」即可保持在线值守", "Click Enable Live Prompts below for unattended keepalive")
    : tt("先准备推送证书后即可开启实时接收", "Prepare push certificate first to enable live prompts");
});
const certExpiryShort = computed(() => {
  if (isInitialStatusLoading.value && !status.value) return tt("加载中…", "Loading…");
  if (!status.value?.certNotAfter) return status.value?.configured ? tt("已就绪", "Ready") : tt("未准备", "Not configured");
  const formatted = formatTime(status.value.certNotAfter);
  return formatted && formatted !== "-" ? formatted.slice(0, 10) : tt("已就绪", "Ready");
});
const codeProgressPercent = computed(() =>
  !codeTotalSec.value || !codeRemainingSec.value ? 0 : Math.max(0, Math.min(100, Math.round((codeRemainingSec.value / codeTotalSec.value) * 100))),
);
const actionablePendingEvents = computed(() =>
  (status.value?.pendingEvents || []).filter((ev) => ev && !ev.respondedAction && ev.txnid && (ev.command === 100 || (ev.command === 700 && ev.circleStep === 1))),
);
function formatSixDigits(val) {
  const c = String(val || "").replace(/\s+/g, "");
  return c.length === 6 ? `${c.slice(0, 3)} ${c.slice(3)}` : c;
}
function formatDeviceModelName(value) {
  const unit = isEn() ? "-inch" : " 英寸";
  return String(value || "").replace(/(\d+(?:\.\d+)?)\s*[″"]/g, `$1${unit}`).trim();
}
watch(internalBusy, (v) => emit("busy", v), { flush: "sync" });
function pauseHandoverPolling() {
  handoverEpoch += 1;
  if (handoverRetryTimer !== null) clearTimeout(handoverRetryTimer);
  handoverRetryTimer = null;
}
function stopHandoverPolling() {
  pauseHandoverPolling();
  handoverPolling.value = false; handoverNotice.value = "";
}
function scheduleHandoverTick() {
  if (!alive || !panelActive || !props.panelVisible || !handoverPolling.value || handoverRetryTimer !== null) return;
  const epoch = handoverEpoch;
  handoverRetryTimer = setTimeout(async () => {
    if (epoch !== handoverEpoch) return;
    handoverRetryTimer = null;
    await loadStatus(true);
    if (epoch === handoverEpoch) scheduleHandoverTick();
  }, 3000);
}
function startHandoverPolling(reasonText) {
  handoverNotice.value = reasonText || tt("当前服务正在完成实例连接交接（约数秒后自动恢复），暂不可点击。", "Instance connection handover in progress (recovers in a few seconds).");
  handoverPolling.value = true;
  scheduleHandoverTick();
}
function clearGeneratedCode() {
  generatedCode.value = ""; codeRemainingSec.value = 0; codeExpiresAtMs = 0;
  if (codeTimer) { clearInterval(codeTimer); codeTimer = null; }
}
function syncCodeCountdown() {
  if (!codeExpiresAtMs) return;
  const remaining = Math.max(0, Math.ceil((codeExpiresAtMs - Date.now()) / 1000));
  codeRemainingSec.value = remaining;
  if (remaining <= 0) clearGeneratedCode();
}
function handleCodeVisibilityChange() {
  if (typeof document !== "undefined" && !document.hidden && codeExpiresAtMs > 0) syncCodeCountdown();
}
function startCodeCountdown(seconds) {
  if (!panelActive || !alive) return clearGeneratedCode();
  if (codeTimer) clearInterval(codeTimer);
  const total = Math.max(1, Number(seconds) || 60);
  codeExpiresAtMs = Date.now() + total * 1000;
  codeTotalSec.value = total;
  codeRemainingSec.value = Math.max(0, Math.ceil((codeExpiresAtMs - Date.now()) / 1000));
  codeTimer = setInterval(syncCodeCountdown, 1000);
}
async function copyCodeText(val, okMsg) {
  if (!val) return;
  try { await copyText(val); ElMessage.success(okMsg); }
  catch { ElMessage.error(tt("复制失败，请手动选中复制", "Copy failed; please copy manually")); }
}

async function loadStatus(silent = false, { rethrowOnSilentError = false } = {}) {
  if (!alive || !panelActive || (silent && (!props.panelVisible || internalBusy.value))) return true;
  const targetAccountId = String(props.accountId ?? "");
  const currentSeq = ++seq;
  if (!silent) {
    loading.value = true;
    panelError.value = null;
  }
  try {
    const res = await fetchAccountAPSStatus(props.accountId, { accountEnabled: props.accountEnabled });
    if (!alive || !panelActive || currentSeq !== seq || String(props.accountId ?? "") !== targetAccountId) return true;
    status.value = res;
    statusLoadedOnce.value = true;
    if (res.canEnablePush || res.connectionState === "connected") {
      stopHandoverPolling();
    } else if (
      (res.disabledReasonCode === "AWAITING_HANDOVER" ||
        res.disabledReasonCode === "APPLE_RUNTIME_NOT_OWNER" ||
        res.disabledReasonCode === "RUNTIME_HANDOVER_IN_PROGRESS") &&
      !handoverPolling.value
    ) {
      startHandoverPolling(res.disabledReason);
    }
    return true;
  } catch (err) {
    if (alive && currentSeq === seq && String(props.accountId ?? "") === targetAccountId) {
      if (!silent) panelError.value = err;
      else if (rethrowOnSilentError) throw err;
      statusLoadedOnce.value = true;
    }
    return false;
  } finally {
    if (alive && currentSeq === seq && String(props.accountId ?? "") === targetAccountId && !silent) loading.value = false;
  }
}

async function handleChildStatusPatched(raw) {
  if (raw) status.value = normalizeAPSPrecheckStatus(raw, { accountEnabled: props.accountEnabled });
  else await loadStatus(true);
  emit("updated");
}
async function handleChildCredentialDeleted() {
  clearGeneratedCode();
  approvedPairingCode.value = "";
  await loadStatus();
  emit("updated");
  emitApprovalChanged({ source: "apple-aps-credential-deleted", accountId: props.accountId });
}

async function submitImport(payload) {
  importError.value = null;
  const guard = capturePanelGuard();
  importLoading.value = true;
  try {
    const raw = await importAccountAPSCredential(props.accountId, payload, props.csrfToken);
    if (!isGuardCurrent(guard)) return;
    status.value = normalizeAPSPrecheckStatus(raw, { accountEnabled: props.accountEnabled });
    certSectionRef.value?.closeImportDialog?.();
    ElMessage.success(tt("推送证书已加密保存", "Push certificate encrypted and saved"));
    emit("updated");
    emitApprovalChanged({ source: "apple-aps", accountId: props.accountId });
  } catch (err) {
    if (isGuardCurrent(guard)) importError.value = err;
  } finally {
    if (isSameAccountGuard(guard)) importLoading.value = false;
  }
}

async function handleConnect() {
  if (!effectiveCanEnablePush.value) return;
  const guard = capturePanelGuard();
  connectLoading.value = true;
  panelError.value = null;
  try {
    const nextStatus = await connectAccountAPSChannel(props.accountId, props.csrfToken, { accountEnabled: props.accountEnabled });
    if (!isGuardCurrent(guard, { checkGeneration: true })) return;
    stopHandoverPolling();
    status.value = nextStatus;
    ElMessage.success(tt("已开启 Apple 登录弹窗实时接收", "Live Apple sign-in prompts enabled"));
    emit("updated");
    emitApprovalChanged({ source: "apple-aps", accountId: props.accountId });
  } catch (err) {
    if (!isGuardCurrent(guard, { checkGeneration: true })) return;
    if (isAPSHandoverConflict(err)) {
      startHandoverPolling(err?.details?.disabled_reason || tt("当前服务正在完成实例连接交接（约数秒后自动恢复），暂不可点击。", "Instance connection handover in progress (recovers in a few seconds)."));
      return;
    }
    panelError.value = err;
  } finally {
    if (isSameAccountGuard(guard)) connectLoading.value = false;
  }
}

async function handleDisconnect() {
  const guard = capturePanelGuard();
  disconnectLoading.value = true;
  panelError.value = null;
  try {
    const nextStatus = await disconnectAccountAPSChannel(props.accountId, props.csrfToken, { accountEnabled: props.accountEnabled });
    if (!isGuardCurrent(guard, { checkGeneration: true })) return;
    status.value = nextStatus;
    ElMessage.success(tt("已暂停实时接收", "Live prompts paused"));
    emit("updated");
    emitApprovalChanged({ source: "apple-aps", accountId: props.accountId });
  } catch (err) {
    if (isGuardCurrent(guard, { checkGeneration: true })) panelError.value = err;
  } finally {
    if (isSameAccountGuard(guard)) disconnectLoading.value = false;
  }
}

async function handleGenerateCode() {
  const guard = capturePanelGuard();
  codeLoading.value = true;
  panelError.value = null;
  try {
    const res = await generateAccountDeviceCode(props.accountId, props.csrfToken);
    if (!isGuardCurrent(guard, { checkGeneration: true })) return;
    generatedCode.value = res.code;
    startCodeCountdown(res.expiresIn || 60);
  } catch (err) {
    if (isGuardCurrent(guard, { checkGeneration: true })) panelError.value = err;
  } finally {
    if (isSameAccountGuard(guard)) codeLoading.value = false;
  }
}

async function respondSignIn(txnid, action, autoCode = false) {
  const guard = capturePanelGuard();
  respondingTxn.value = txnid;
  panelError.value = null;
  try {
    const raw = await respondAccountAPSSignIn(props.accountId, { txnid, action }, props.csrfToken);
    if (!isGuardCurrent(guard, { checkGeneration: true })) return;
    const directCode = String(raw?.verification_code || raw?.verificationCode || "").trim();
    if (action === "approve" && /^\d{6}$/.test(directCode)) {
      generatedCode.value = directCode;
      startCodeCountdown(raw?.expires_in || raw?.expiresIn || 60);
    }
    await loadStatus(true);
    if (!isGuardCurrent(guard)) return;
    if (action === "approve" && !generatedCode.value && (autoCode || canGenerateCode.value)) {
      await handleGenerateCode();
    }
    ElMessage.success(
      action === "approve"
        ? (generatedCode.value ? tt("已允许登录并生成本机 6 位验证码", "Sign-in approved and 6-digit code generated") : tt("已允许该登录请求", "Sign-in request approved"))
        : tt("已拒绝该登录请求", "Sign-in request denied"),
    );
    emit("updated");
    emitApprovalChanged({ source: "apple-aps", accountId: props.accountId });
  } catch (err) {
    if (isGuardCurrent(guard, { checkGeneration: true })) panelError.value = err;
  } finally {
    if (isSameAccountGuard(guard) && respondingTxn.value === txnid) respondingTxn.value = "";
  }
}

async function handleApproveCircle(txnid) {
  const guard = capturePanelGuard();
  respondingTxn.value = txnid;
  panelError.value = null;
  try {
    const res = await approveAccountCirclePairing(props.accountId, { txnid }, props.csrfToken);
    if (!isGuardCurrent(guard, { checkGeneration: true })) return;
    approvedPairingCode.value = res.pairingCode || "";
    await loadStatus(true);
    if (!isGuardCurrent(guard)) return;
    ElMessage.success(tt("已批准设备配对并生成配对码", "Device pairing approved and pairing code generated"));
    emit("updated");
    emitApprovalChanged({ source: "apple-aps", accountId: props.accountId });
  } catch (err) {
    if (isGuardCurrent(guard, { checkGeneration: true })) panelError.value = err;
  } finally {
    if (isSameAccountGuard(guard) && respondingTxn.value === txnid) respondingTxn.value = "";
  }
}

watch(() => props.accountId, async () => {
  seq += 1; mutationSeq += 1; stopHandoverPolling();
  [loading, connectLoading, disconnectLoading, importLoading, codeLoading, childSectionBusy, childNeedsCredentialRefresh].forEach((r) => { r.value = false; });
  respondingTxn.value = ""; panelError.value = null; importError.value = null; status.value = null;
  clearGeneratedCode(); approvedPairingCode.value = "";
  await loadStatus();
}, { immediate: true });

const apsLiveRefresh = createLiveRefresh(() => loadStatus(true, { rethrowOnSilentError: true }), { intervalMs: 8_000 });

watch(() => props.panelVisible, (visible) => {
  if (!alive || !panelActive) return;
  if (visible) {
    apsLiveRefresh.start({ immediate: status.value !== null });
    if (handoverPolling.value) scheduleHandoverTick();
  } else {
    apsLiveRefresh.stop();
    pauseHandoverPolling();
  }
});

onMounted(() => {
  if (typeof document !== "undefined") document.addEventListener("visibilitychange", handleCodeVisibilityChange);
  if (props.panelVisible) apsLiveRefresh.start({ immediate: false });
});

onActivated(() => {
  if (!alive || panelActive) return;
  panelActive = true;
  if (typeof document !== "undefined") document.addEventListener("visibilitychange", handleCodeVisibilityChange);
  if (!status.value) void loadStatus();
  if (props.panelVisible) apsLiveRefresh.start({ immediate: status.value !== null });
  scheduleHandoverTick();
});

onDeactivated(() => {
  panelActive = false;
  seq += 1;
  loading.value = false;
  if (typeof document !== "undefined") document.removeEventListener("visibilitychange", handleCodeVisibilityChange);
  apsLiveRefresh.stop();
  pauseHandoverPolling();
  clearGeneratedCode();
});

onBeforeUnmount(() => {
  alive = false;
  if (typeof document !== "undefined") document.removeEventListener("visibilitychange", handleCodeVisibilityChange);
  stopHandoverPolling();
  clearGeneratedCode();
  approvedPairingCode.value = "";
  apsLiveRefresh.stop();
});

defineExpose({
  reload: loadStatus,
  generateCode: handleGenerateCode,
  syncDevices: () => certSectionRef.value?.syncDevices?.(),
  registerDevice: () => certSectionRef.value?.runRegisterDevice?.(),
});
</script>

<style scoped>
.td-studio { display: flex; flex-direction: column; gap: 14px; min-width: 0; }
.td-hero-grid { display: grid; grid-template-columns: minmax(0, 1.32fr) minmax(0, 1fr); gap: 14px; align-items: stretch; }
.td-card { padding: 18px; border-radius: 16px; display: flex; flex-direction: column; gap: 12px; min-width: 0; }
.td-card__head { display: flex; align-items: flex-start; justify-content: space-between; flex-wrap: wrap; gap: 8px; }
.td-card__eyebrow-group, .td-chip-row, .td-actions-bar, .td-code-card__actions { display: flex; align-items: center; flex-wrap: wrap; gap: 8px; }
.td-kicker { font-size: 11px; font-weight: 700; letter-spacing: 0.04em; color: var(--lg-text-subtle, var(--muted)); }
.td-legacy-note, .td-spec-pill, .td-chip { display: inline-flex; align-items: center; padding: 2px 8px; border-radius: 999px; font-size: 11.5px; font-weight: 600; color: var(--lg-text-subtle, var(--muted)); background: var(--lg-fill-1, rgba(148, 163, 184, 0.14)); border: 1px solid var(--lg-row-divider, var(--line-soft)); }
.td-chip.is-success { color: var(--el-color-success); background: color-mix(in srgb, var(--el-color-success) 12%, transparent); }
.td-chip.is-warning { color: var(--el-color-warning); background: color-mix(in srgb, var(--el-color-warning) 12%, transparent); }
.td-status-pill, .td-shield-badge { display: inline-flex; align-items: center; gap: 6px; padding: 3px 10px; border-radius: 999px; font-size: 12px; font-weight: 600; background: var(--lg-fill-1, rgba(148, 163, 184, 0.14)); color: var(--lg-text-subtle, var(--muted)); }
.td-status-pill__dot, .td-metric__dot, .td-precheck-reason__dot { width: 7px; height: 7px; border-radius: 50%; background: currentColor; flex-shrink: 0; }
.td-status-pill.is-success, .td-shield-badge.is-ready { color: var(--el-color-success); background: color-mix(in srgb, var(--el-color-success) 14%, transparent); }
.td-status-pill.is-warning { color: var(--el-color-warning); background: color-mix(in srgb, var(--el-color-warning) 14%, transparent); }
.td-status-pill.is-danger { color: var(--el-color-danger); background: color-mix(in srgb, var(--el-color-danger) 14%, transparent); }
.td-device-card__body { display: flex; align-items: center; justify-content: space-between; gap: 14px; }
.td-device-card__copy { min-width: 0; display: flex; flex-direction: column; gap: 6px; }
.td-device-card__title, .td-code-card__title { margin: 2px 0 0; font-size: 17px; font-weight: 700; color: var(--lg-text-strong, var(--ink)); }
.td-device-card__desc, .td-code-card__subtitle { margin: 0; font-size: 12.5px; line-height: 1.5; color: var(--lg-text-subtle, var(--muted)); }
.td-plain-guide { margin: 0; padding: 10px 12px; border-radius: 12px; font-size: 12.5px; line-height: 1.58; color: var(--lg-text-body, var(--ink)); }
.td-plain-guide strong { color: var(--lg-text-strong, var(--ink)); }
.td-mac-art { width: 74px; height: 54px; flex-shrink: 0; color: var(--lg-text-subtle, var(--muted)); }
.td-mac-art.is-online { color: var(--el-color-success); }
.td-mac-art__frame, .td-mac-art__base { stroke: currentColor; stroke-width: 1.7; }
.td-mac-art__screen { fill: color-mix(in srgb, currentColor 10%, transparent); }
.td-mac-art__glow { fill: color-mix(in srgb, currentColor 18%, transparent); }
.td-mac-art__notch { fill: currentColor; }
.td-metrics-row { display: grid; grid-template-columns: repeat(3, minmax(0, 1fr)); gap: 8px; }
.td-metric { display: flex; align-items: center; gap: 8px; padding: 8px 10px; border-radius: 10px; min-width: 0; }
.td-metric__dot { color: var(--lg-text-subtle, var(--muted)); }
.td-metric__dot.is-on { color: var(--el-color-success); }
.td-metric__dot.is-warn { color: var(--el-color-warning); }
.td-metric__label { display: block; font-size: 11px; color: var(--lg-text-subtle, var(--muted)); }
.td-metric__value { display: block; font-size: 12.5px; color: var(--lg-text-strong, var(--ink)); white-space: nowrap; overflow: hidden; text-overflow: ellipsis; }
.td-inline-warn { margin: 0; padding: 8px 10px; border-radius: 10px; font-size: 12px; color: var(--el-color-warning); background: color-mix(in srgb, var(--el-color-warning) 12%, transparent); word-break: break-word; }
.td-precheck-reason { display: flex; align-items: flex-start; gap: 8px; padding: 9px 12px; border-radius: 10px; border: 1px solid color-mix(in srgb, var(--el-color-primary) 26%, var(--lg-row-divider, var(--line-soft))); background: color-mix(in srgb, var(--el-color-primary) 8%, var(--lg-fill-1, transparent)); font-size: 12.5px; line-height: 1.5; color: var(--lg-text-body, var(--ink)); }
.td-precheck-reason.is-handover { border-color: color-mix(in srgb, var(--el-color-warning) 36%, transparent); background: color-mix(in srgb, var(--el-color-warning) 10%, var(--lg-fill-1, transparent)); }
.td-precheck-reason__dot { margin-top: 6px; color: var(--el-color-primary); }
.td-precheck-reason.is-handover .td-precheck-reason__dot { color: var(--el-color-warning); }
.td-code-stage { padding: 16px; border-radius: 12px; border: 1px dashed var(--lg-border-2, var(--line-soft)); text-align: center; display: flex; flex-direction: column; align-items: center; gap: 8px; cursor: pointer; }
.td-code-stage__digits, .td-code-stage__placeholder, .td-pairing-banner__code { font-family: var(--font-mono, ui-monospace, monospace); font-size: 26px; font-weight: 800; letter-spacing: 0.12em; color: var(--lg-text-strong, var(--ink)); }
.td-code-stage__placeholder { opacity: 0.42; }
.td-code-stage__progress-track { width: 100%; max-width: 220px; height: 4px; border-radius: 999px; background: var(--lg-row-divider, var(--line-soft)); overflow: hidden; }
.td-code-stage__progress-bar { height: 100%; background: var(--el-color-primary); transition: width 0.3s linear; }
.td-code-stage__hint, .td-code-card__foot { font-size: 11.5px; color: var(--lg-text-subtle, var(--muted)); }
.td-pairing-banner { padding: 16px 18px; border-radius: 16px; display: flex; align-items: center; justify-content: space-between; flex-wrap: wrap; gap: 12px; }
.td-error-recovery-bar { display: flex; align-items: center; justify-content: space-between; gap: 12px; flex-wrap: wrap; padding: 12px 16px; border-radius: 16px; border: 1px solid color-mix(in srgb, var(--el-color-warning) 36%, transparent); background: color-mix(in srgb, var(--el-color-warning) 10%, var(--lg-fill-1, transparent)); }
.td-error-recovery-bar__text { font-size: 12.5px; line-height: 1.5; color: var(--lg-text-body, var(--ink)); }
@media (max-width: 960px) { .td-hero-grid { grid-template-columns: minmax(0, 1fr); } }
@media (max-width: 640px) {
  .td-card { padding: 16px; }
  .td-mac-art { display: none; }
  .td-metrics-row { grid-template-columns: minmax(0, 1fr); }
}
</style>
