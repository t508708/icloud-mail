<template>
  <div id="apple-connection-panel" class="apple-connection-panel lg-crystal-panel lg-conic-rim" :class="{ 'apple-connection-panel--locked': isAccountLocked }">
    <div v-if="isAccountLocked" class="apple-connection-panel__locked-banner" role="alert" data-testid="apple-connection-locked-banner">
      <div class="apple-connection-panel__locked-head">
        <span class="list-status-pill list-status-pill--locked">{{ tt("已封禁", "Locked") }}</span>
        <strong>{{ tt("Apple 账号已封禁或永久锁定（只读）", "Apple Account Permanently Locked (Read-Only)") }}</strong>
        <code v-if="lockReasonCode" class="apple-connection-panel__locked-code">{{ lockReasonCode }}</code>
      </div>
      <p class="apple-connection-panel__locked-desc">
        {{
          tt(
            "后台所有 Apple 连接、登录与网页保活通道已自动失效，不支持连接、重连、保活或 2FA 操作。",
            "All background Apple connection, sign-in, and keepalive channels have been invalidated. Connecting, reconnecting, keepalive, and 2FA actions are disabled.",
          )
        }}
      </p>
      <p v-if="lockReasonDetail" class="apple-connection-panel__locked-detail">{{ lockReasonDetail }}</p>
    </div>
    <template v-else>
    <div class="apple-connection-panel__summary">
      <el-tag :type="unifiedBadgeType" effect="plain">{{ unifiedStatusText }}</el-tag>
      <el-tag v-if="nativeAuthenticated" size="small" type="success" effect="plain">{{ tt("原生设备在线", "Native Device Online") }}</el-tag>
      <el-tag v-else-if="hmeConnection?.localDeviceReady" size="small" type="info" effect="plain">{{ tt("本机受信任设备就绪", "Local Trusted Device Ready") }}</el-tag>
      <el-tag v-if="keepaliveHydrating" size="small" type="info" effect="plain">{{ tt("保活状态核对中…", "Checking keepalive…") }}</el-tag>
      <el-tag v-else-if="keepaliveText && isWebmailReceiveMode" size="small" type="success" effect="plain">{{ keepaliveText }}</el-tag>
      <span v-if="!keepaliveHydrating && keepaliveNextText && isWebmailReceiveMode" class="apple-connection-panel__hint">{{ keepaliveNextText }}</span>
      <span v-if="unifiedSubHint" class="apple-connection-panel__hint">{{ unifiedSubHint }}</span>
    </div>
    <div class="apple-connection-panel__bar-actions">
      <el-button
        v-if="showAutoConnectButton"
        type="primary"
        size="small"
        :loading="autoConnecting || hmeConnection?.state === 'connecting'"
        :disabled="blocked"
        @click="triggerAutoConnect"
      >
        {{ autoConnectButtonLabel }}
      </el-button>
      <el-button class="apple-connection-panel__manage" size="small" :disabled="busy || loading" @click="openManager">{{ tt("管理 Apple 连接", "Manage Apple Connection") }}</el-button>
    </div>
    <el-dialog append-to-body v-model="visible" :title="tt('管理 Apple 连接', 'Manage Apple Connection')" width="min(520px, calc(100vw - 28px))" :close-on-click-modal="false" :before-close="closeManager" @opened="scrollToFocusedChannel">
      <RequestAlert v-if="error" :error="error" closable @close="error = null" />
      <template v-if="step === 'manage'">
        <section v-if="hmeConnection?.autoConnectCapable || hmeConnection?.localDeviceReady" class="apple-connection-panel__auto-card lg-crystal-subrow">
          <div class="apple-connection-panel__auto-head">
            <strong>{{ tt("本机受信任设备自动连接（推荐）", "Automatic Connection via Local Trusted Device") }}</strong>
            <el-tag size="small" :type="unifiedBadgeType" effect="plain">{{ unifiedShortState }}</el-tag>
          </div>
          <p class="field-help">
            {{ tt("使用本机受信任虚拟设备离线生成验证码并自动匹配服务区域，无需重复输入密码。", "Uses the local virtual trusted device to generate 2FA codes offline and match regional endpoints automatically.") }}
          </p>
          <p v-if="!isAccountDisabled && keepaliveText" class="field-help apple-connection-panel__keepalive">
            {{ keepaliveText }}<template v-if="keepaliveNextText"> · {{ keepaliveNextText }}</template>
          </p>
          <p v-if="!isAccountDisabled && hmeConnection?.requiredAction?.message" class="field-help apple-connection-panel__warn">
            {{ hmeConnection.requiredAction.message }}
          </p>
          <div class="apple-connection-panel__actions">
            <el-button
              v-if="!isAccountDisabled"
              type="primary"
              :loading="autoConnecting || hmeConnection?.state === 'connecting'"
              :disabled="blocked"
              @click="triggerAutoConnect"
            >
              {{ webAuthenticated && accountAuthenticated ? tt("重新检测并保持就绪", "Re-verify Connection") : tt("通过本机设备一键连接", "Connect via Local Device") }}
            </el-button>
          </div>
        </section>

        <details
          class="apple-connection-panel__advanced lg-crystal-subrow"
          :open="advancedExpanded || Boolean(focusedChannel) || isWebmailReceiveMode || webmailNeedsReconnect || !(hmeConnection?.autoConnectCapable || hmeConnection?.localDeviceReady)"
          @toggle="onAdvancedToggle"
        >
          <summary>{{ tt("旧版 Web 回退（网页登录与保活）", "Legacy Web Fallback (Web Sign-In & Keepalive)") }}</summary>
          <p v-if="isWebmailReceiveMode" class="field-help apple-connection-panel__warn">{{ tt("当前账号仍在使用旧版网页收件（webmail），已默认展开网页回退选项；建议优先切换为 Apple 原生设备收件。", "This account uses legacy webmail reception, so Web fallback controls are expanded by default. Native device reception is recommended.") }}</p>
          <p class="field-help">{{ tt("原生设备直连可覆盖常规同步与创建；以下网页登录与保活仅用于旧版回退或按需停用/改转发，不会自动启用已停用账号。", "Native device handles routine sync and creation. Web logins and keepalive below are legacy fallbacks and won't auto-enable disabled accounts.") }}</p>
          <div v-if="canManualKeepalive" class="apple-connection-panel__actions">
            <el-button
              size="small"
              :loading="keepaliveLoading"
              :disabled="blocked"
              @click="triggerKeepalive"
            >
              {{ tt("立即保活", "Keep Alive Now") }}
            </el-button>
          </div>
          <section
            id="apple-channel-account-web"
            class="apple-connection-panel__channel"
            :class="{ 'is-channel-focused': focusedChannel === 'account_web' || focusedChannel === 'channels' }"
          >
            <h3>{{ tt("创建与同步 · Apple 账号网页", "Create & Sync · Apple Account Web") }}</h3>
            <p class="field-help">{{ statusLabel }}<template v-if="session?.appleId"> · {{ session.appleId }}</template> {{ tt("（用于同步和创建隐私邮箱）", "(for alias sync & creation)") }}</p>
            <p v-if="session?.health === 'retry_wait'" class="field-help">{{ tt("续期暂未完成，稍后自动重试", "Renewal pending; retrying automatically") }}<template v-if="session.nextRetryAt">{{ tt("：", ": ") }}{{ connectionTime(session.nextRetryAt) }}</template></p>
            <p v-if="session?.lastRefreshedAt" class="field-help">{{ tt("最近续期：", "Last renewed: ") }}{{ connectionTime(session.lastRefreshedAt) }}<template v-if="sessionNextRefreshText"> · {{ tt("下次计划：", "Next: ") }}{{ sessionNextRefreshText }}</template></p>
            <div class="apple-connection-panel__actions">
              <el-button type="primary" plain :disabled="blocked" @click="openLogin">{{ accountAuthenticated ? tt("重新登录", "Sign In Again") : tt("手动登录", "Sign In") }}</el-button>
              <el-button v-if="accountAuthenticated" :disabled="blocked" @click="logoutAccount">{{ tt("退出登录", "Sign Out") }}</el-button>
            </div>
          </section>
          <section
            id="apple-channel-icloud-web"
            class="apple-connection-panel__channel"
            :class="{ 'is-channel-focused': focusedChannel === 'icloud_web' || focusedChannel === 'channels' }"
          >
            <h3>{{ tt("管理与转发 · iCloud 网页", "Manage & Forward · iCloud Web") }}</h3>
            <p class="field-help">{{ webAuthenticated ? tt("已连接，可停用、删除邮箱或改转发地址。", "Connected for disabling, deleting, and forwarding.") : tt("按需连接，仅在停用、删除或改转发地址时需要。", "On-demand; needed only for disabling, deleting, or forwarding.") }}</p>
            <div class="apple-connection-panel__actions">
              <el-button :disabled="blocked" @click="manageWeb('open-web-login')">{{ webAuthenticated ? tt("重新登录", "Sign In Again") : tt("手动登录", "Sign In") }}</el-button>
              <el-button v-if="webAuthenticated" :disabled="blocked" @click="manageWeb('disconnect-web')">{{ tt("退出登录", "Sign Out") }}</el-button>
            </div>
          </section>
        </details>
      </template>
      <el-form v-else-if="step === 'login'" label-position="top" :disabled="blocked" @submit.prevent="login">
        <el-form-item label="Apple ID"><el-input v-model="appleId" autocomplete="username" /></el-form-item>
        <el-form-item :label="tt('Apple 账户密码', 'Apple ID Password')"><el-input v-model="password" type="password" show-password autocomplete="current-password" /></el-form-item>
        <el-form-item :label="tt('账户区域', 'Service Region')">
          <el-select v-model="region">
            <el-option :label="tt('自动识别 / 全球（含中国大陆）', 'Auto-detect / Global (incl. Mainland China)')" value="global" />
            <el-option :label="tt('中国大陆', 'Mainland China')" value="cn" />
          </el-select>
        </el-form-item>
        <el-form-item v-if="hmeConnection?.localDeviceReady">
          <el-checkbox v-model="useLocalDeviceCode">{{ tt("使用本机受信任设备自动完成 6 位双重验证（推荐）", "Auto-complete 6-digit 2FA via local trusted device (Recommended)") }}</el-checkbox>
        </el-form-item>
        <p class="field-help">{{ tt("密码仅用于本次登录，完成后保存加密会话。", "Password is used only for this sign-in to establish an encrypted session.") }}</p>
      </el-form>
      <el-form v-else label-position="top" :disabled="blocked" @submit.prevent="verify">
        <p class="field-help">{{ verificationHint() }}</p>
        <AppleTwoFactorVerifyFields
          v-model:method="verificationMethod"
          v-model:phone-id="verificationPhoneId"
          v-model:code="code"
          :verification="verification"
          :loading="loading"
          :local-device-ready="Boolean(hmeConnection?.localDeviceReady)"
          :local-code-loading="localCodeLoading"
          :local-owner-title="tt('当前验证归属：本机受信任设备（优先离线 6 位码）', 'Verification target: Local trusted device (offline 6-digit code)')"
          :local-code-button-label="tt('填入本机 6 位码', 'Fill Local 6-Digit Code')"
          :cooldown-hint="tt('已收到验证码可直接填写；每次重发至少间隔 60 秒。', 'Enter the received code directly; wait at least 60s before resending.')"
          :code-label="tt('6 位验证码', '6-Digit Code')"
          code-placeholder=""
          @request-code="requestCode"
          @fill-local-code="fillLocalCode"
        />
      </el-form>
      <template #footer>
        <el-button :disabled="loading" @click="step === 'manage' ? closeManager(() => { visible = false; }) : backToManager()">{{ step === 'manage' ? tt('关闭', 'Close') : tt('返回连接管理', 'Back') }}</el-button>
        <el-button v-if="step !== 'manage'" type="primary" :disabled="busy" :loading="loading" @click="step === 'login' ? login() : verify()">{{ step === 'login' ? tt('登录并连接', 'Sign In & Connect') : tt('验证并连接', 'Verify & Connect') }}</el-button>
      </template>
    </el-dialog>
    </template>
  </div>
</template>

<script setup>
import { computed, onBeforeUnmount, ref, watch } from "vue";
import { getAppleAccountAuth, loginAppleAccountAuth, verifyAppleAccountAuth, deleteAppleAccountAuth, requestAppleAccountVerificationCode, generateAccountDeviceCode, keepaliveAccountWebSession } from "../api/admin.js";
import { ElMessage } from "element-plus";
import { emitApprovalChanged } from "../composables/useApprovalRealtimeSync.js";
import * as i18nMod from "../i18n/index.js";
import AppleTwoFactorVerifyFields from "./AppleTwoFactorVerifyFields.vue";
import RequestAlert from "./RequestAlert.vue";
import * as formatMod from "../utils/format.js";
import * as keepaliveScheduleMod from "../utils/keepaliveScheduleFormat.js";
import { normalizeAutoLoginRegion } from "../utils/autoLogin.js";

const _i18n = typeof i18nMod !== "undefined" && typeof i18nMod.useI18n === "function" ? i18nMod.useI18n() : null;
const currentLocale = () => (_i18n && _i18n.locale ? _i18n.locale.value : "zh-CN");
const tt = (zh, en, params = {}) => (_i18n ? _i18n.tt(zh, en, params) : String(zh || "").replace(/\{(\w+)\}/g, (_, k) => params[k] ?? ""));
const fmtTime = (v, opts) => (typeof formatMod !== "undefined" && typeof formatMod.formatTime === "function" ? formatMod.formatTime(v, opts) : (v ? String(v) : "-"));

const props = defineProps({ accountId: { type: [Number, String], required: true }, account: { type: Object, default: null }, accountLocked: { type: Boolean, default: undefined }, webSession: { type: Object, default: null }, appleIdHint: { type: String, default: "" }, webAuthenticated: Boolean, webmailAuthRequired: Boolean, hmeConnection: { type: Object, default: null }, autoConnecting: Boolean, csrfToken: { type: String, default: "" }, busy: Boolean, focusRequest: { type: Object, default: null } });
const emit = defineEmits(["busy", "session-change", "open-web-login", "disconnect-web", "auto-connect"]);
const visible = ref(false), loading = ref(false), localCodeLoading = ref(false), keepaliveLoading = ref(false), localKeepalive = ref(null), error = ref(null), session = ref(null), sessionLoaded = ref(false), step = ref("manage");
const focusedChannel = ref(""), advancedExpanded = ref(false);
const appleId = ref(""), password = ref(""), region = ref("global"), code = ref(""), challengeId = ref(""), useLocalDeviceCode = ref(true);
const verification = ref(null), verificationMethod = ref("device"), verificationPhoneId = ref(null);
const accountAuthenticated = computed(() => session.value?.status === "authenticated");
const isAccountLocked = computed(() => {
  if (props.accountLocked === true) return true;
  const acc = props.account;
  const conn = props.hmeConnection;
  const accRisk = String(acc?.riskState ?? acc?.risk_state ?? "").trim().toLowerCase();
  const accBucket = String(acc?.healthBucket ?? acc?.health_bucket ?? "").trim().toLowerCase();
  const connState = String(conn?.state ?? "").trim().toLowerCase();
  const reqCode = String(conn?.requiredAction?.code ?? "").trim().toLowerCase();
  return Boolean(
    acc?.accountLocked ||
    acc?.account_locked ||
    accRisk === "frozen_locked" ||
    accBucket === "locked" ||
    connState === "locked" ||
    reqCode === "account_locked" ||
    reqCode === "apple_account_locked",
  );
});
const lockReasonCode = computed(() =>
  String(
    props.account?.riskReasonCode ||
      props.account?.risk_reason_code ||
      props.hmeConnection?.requiredAction?.code ||
      "APPLE_ACCOUNT_LOCKED",
  ).trim(),
);
const lockReasonDetail = computed(() =>
  String(
    props.account?.riskReasonDetail ||
      props.account?.risk_reason_detail ||
      props.hmeConnection?.requiredAction?.message ||
      "",
  ).trim(),
);
const isAccountDisabled = computed(() => props.account?.enabled === false || props.account?.enabled === 0);
const isWebmailReceiveMode = computed(() => String(props.account?.receiveMode || props.account?.receive_mode || "").trim().toLowerCase() === "webmail");
const nativeAuthenticated = computed(() => !isAccountLocked.value && props.hmeConnection?.channels?.appleNative?.status === "authenticated");
const webmailNeedsReconnect = computed(() => !isAccountLocked.value && Boolean(props.webmailAuthRequired || props.hmeConnection?.requiredAction?.code === "webmail_auth_required"));
const statusLabel = computed(() => session.value?.health === "retry_wait" ? tt("等待续期重试", "Waiting to retry renewal") : ({ authenticated: tt("已登录", "Signed in"), expired: tt("需重新登录", "Sign-in required"), verification_required: tt("待验证", "Verification required") }[session.value?.status] || tt("未登录", "Not signed in")));

const canManualKeepalive = computed(() =>
  !isAccountLocked.value &&
  !isAccountDisabled.value &&
  Boolean(
    props.csrfToken &&
    (props.hmeConnection?.localDeviceReady || props.hmeConnection?.autoConnectCapable || nativeAuthenticated.value || Boolean(keepaliveText.value)),
  ),
);

function pickBestTimestamp(candidates, preferEarliest = false) {
  let bestRaw = "";
  let bestMs = preferEarliest ? Infinity : -Infinity;
  for (const item of candidates) {
    const raw = String(item ?? "").trim();
    if (!raw) continue;
    const ms = Date.parse(raw);
    if (Number.isFinite(ms) && ms > 0) {
      if (preferEarliest ? ms < bestMs : ms > bestMs) {
        bestMs = ms;
        bestRaw = raw;
      }
    } else if (!bestRaw) {
      bestRaw = raw;
    }
  }
  return bestRaw;
}

function resolveNextKeepaliveDisplay(source) {
  if (typeof keepaliveScheduleMod !== "undefined" && typeof keepaliveScheduleMod.resolveDisplayNextKeepalive === "function") {
    return keepaliveScheduleMod.resolveDisplayNextKeepalive(source);
  }
  const nextRaw = String(source?.nextAt ?? source?.nextRefreshAt ?? source?.next_keepalive_at ?? "").trim();
  const lastRaw = String(source?.lastAt ?? source?.lastRefreshedAt ?? source?.last_keepalive_at ?? "").trim();
  const nextMs = nextRaw ? Date.parse(nextRaw) : NaN;
  const lastMs = lastRaw ? Date.parse(lastRaw) : NaN;
  if (Number.isFinite(nextMs) && nextMs > Date.now() && (!Number.isFinite(lastMs) || nextMs > lastMs)) {
    const formatted = fmtTime(nextRaw, { seconds: true });
    if (formatted && formatted !== "-") return formatted;
  }
  const healthy = Boolean(source?.isHealthyActive ?? (source?.status === "authenticated" && source?.health !== "retry_wait"));
  return healthy ? tt("即将按周期续期", "Due on next cycle") : tt("待下次续期重算", "Pending recalculation");
}

const hasAuthoritativeKeepaliveSource = computed(() => {
  if (localKeepalive.value) return true;
  const acctKeepalive = props.account?.webKeepalive || props.account?.web_keepalive || null;
  if (
    acctKeepalive &&
    (acctKeepalive.lastAt ||
      acctKeepalive.last_keepalive_at ||
      acctKeepalive.nextAt ||
      acctKeepalive.next_keepalive_at ||
      acctKeepalive.enabled === true ||
      ["active", "enabled", "healthy", "ready", "ok", "scheduled", "running", "standby_ready"].includes(
        String(acctKeepalive.status || "").trim().toLowerCase(),
      ))
  ) {
    return true;
  }
  if (props.account?.lastWebKeepaliveAt || props.account?.nextWebKeepaliveAt) return true;
  if (props.hmeConnection || session.value) return true;
  return false;
});

const keepaliveHydrating = computed(() => !isAccountLocked.value && !isAccountDisabled.value && !sessionLoaded.value && !hasAuthoritativeKeepaliveSource.value);

const keepaliveMeta = computed(() => {
  if (isAccountLocked.value || isAccountDisabled.value || keepaliveHydrating.value) {
    return { enabled: false, isHealthyActive: false, lastAt: "", nextAt: "" };
  }
  const sources = [
    localKeepalive.value ? { webKeepalive: localKeepalive.value } : null,
    props.account,
    props.hmeConnection,
    session.value,
    props.webSession,
  ].filter(Boolean);
  if (typeof keepaliveScheduleMod !== "undefined" && typeof keepaliveScheduleMod.extractKeepaliveScheduleMeta === "function") {
    return keepaliveScheduleMod.extractKeepaliveScheduleMeta(sources);
  }
  let enabled = false;
  const primaryLast = [];
  const nextList = [];
  for (const src of sources) {
    const sub = src.webKeepalive || src.web_keepalive || src.web_session_keepalive || src.webSessionKeepalive || null;
    const rawStatus = String(sub?.status ?? sub?.web_keepalive_status ?? src.webKeepaliveStatus ?? src.web_keepalive_status ?? "").trim().toLowerCase();
    const rawEnabled = sub?.enabled ?? sub?.web_keepalive_enabled ?? src.webKeepaliveEnabled ?? src.web_keepalive_enabled;
    if (rawEnabled === true || ["active", "enabled", "healthy", "ready", "ok", "scheduled", "running", "standby_ready"].includes(rawStatus)) {
      enabled = true;
    }
    primaryLast.push(sub?.last_keepalive_at, sub?.lastKeepaliveAt, sub?.lastAt, src.lastWebKeepaliveAt, src.last_keepalive_at, src.lastRefreshedAt);
    nextList.push(sub?.next_keepalive_at, sub?.nextKeepaliveAt, sub?.nextAt, src.nextWebKeepaliveAt, src.next_keepalive_at, src.nextRefreshAt);
  }
  const lastAt = pickBestTimestamp(primaryLast, false);
  if (lastAt) enabled = true;
  const nextAt = pickBestTimestamp(nextList, false);
  return { enabled, isHealthyActive: enabled, lastAt, nextAt };
});

const keepaliveText = computed(() => {
  void currentLocale();
  const { enabled, lastAt } = keepaliveMeta.value;
  if (!enabled && !lastAt) return "";
  if (lastAt) {
    const formatted = fmtTime(lastAt, { seconds: true });
    if (formatted && formatted !== "-") {
      return tt("自动保活 · 上次续期 {time}", "Auto-keepalive · Renewed {time}", { time: formatted });
    }
  }
  return tt("网页会话自动保活中", "Web session auto-keepalive");
});

const keepaliveNextText = computed(() => {
  void currentLocale();
  const meta = keepaliveMeta.value;
  if (!meta.enabled && !meta.lastAt && !meta.nextAt) return "";
  const display = resolveNextKeepaliveDisplay(meta);
  return display ? tt("下次计划：{text}", "Next: {text}", { text: display }) : "";
});

const sessionNextRefreshText = computed(() => {
  void currentLocale();
  const cur = session.value;
  if (!cur || (!cur.nextRefreshAt && !cur.next_refresh_at && cur.status !== "authenticated")) return "";
  const meta = keepaliveMeta.value;
  const merged = {
    ...cur,
    enabled: cur.enabled ?? meta.enabled,
    isHealthyActive: cur.isHealthyActive ?? (meta.isHealthyActive || (cur.status === "authenticated" && cur.health !== "retry_wait")),
    lastAt: cur.lastRefreshedAt || cur.last_refreshed_at || meta.lastAt,
    nextAt: cur.nextRefreshAt || cur.next_refresh_at || meta.nextAt,
  };
  return resolveNextKeepaliveDisplay(merged);
});

const unifiedBadgeType = computed(() => {
  if (isAccountLocked.value) return "danger";
  if (isAccountDisabled.value) return "info";
  if (props.autoConnecting || props.hmeConnection?.state === "connecting") return "primary";
  if (webmailNeedsReconnect.value || session.value?.health === "retry_wait" || props.hmeConnection?.state === "retry_wait" || props.hmeConnection?.state === "action_required") return "warning";
  if (nativeAuthenticated.value || accountAuthenticated.value || props.webAuthenticated || props.hmeConnection?.operations?.create || props.hmeConnection?.operations?.sync) return "success";
  return "info";
});
const unifiedShortState = computed(() => {
  if (isAccountLocked.value) return tt("已封禁", "Locked");
  if (isAccountDisabled.value) return tt("已停用", "Disabled");
  if (props.autoConnecting || props.hmeConnection?.state === "connecting") return tt("正在自动连接", "Connecting…");
  if (webmailNeedsReconnect.value) return tt("网页收件待重连", "Webmail Reconnect Needed");
  if ((nativeAuthenticated.value || accountAuthenticated.value) && props.webAuthenticated) return tt("全部就绪", "All Connected");
  if (nativeAuthenticated.value) return tt("设备已就绪", "Device Ready");
  if (accountAuthenticated.value || props.webAuthenticated) return tt("已连接", "Connected");
  if (props.hmeConnection?.autoConnectCapable) return tt("可一键连接", "One-Click Ready");
  return statusLabel.value;
});
const unifiedStatusText = computed(() => {
  const prefix = tt("隐私邮箱：", "Hide My Email: ");
  if (isAccountLocked.value) return `${prefix}${tt("账号已封禁", "Account Locked")}`;
  if (isAccountDisabled.value) return `${prefix}${tt("账号已停用", "Account Disabled")}`;
  if (props.autoConnecting || props.hmeConnection?.state === "connecting") return `${prefix}${tt("正在自动连接…", "Connecting…")}`;
  if (webmailNeedsReconnect.value) return `${prefix}${tt("目录正常，网页收件需重连", "Directory OK · Webmail needs reconnect")}`;
  if (nativeAuthenticated.value && props.webAuthenticated) return `${prefix}${tt("设备与网页均已连接", "Device & Web Connected")}`;
  if (nativeAuthenticated.value) return `${prefix}${tt("设备已连接", "Device Connected")}`;
  if (accountAuthenticated.value && props.webAuthenticated) return `${prefix}${tt("全部已连接", "All Connected")}`;
  if (accountAuthenticated.value || props.hmeConnection?.operations?.create) return `${prefix}${tt("已连接（可同步和创建）", "Connected (Sync & Create)")}`;
  if (props.webAuthenticated) return `${prefix}${tt("已连接", "Connected")}`;
  if (session.value?.health === "retry_wait") return `${prefix}${statusLabel.value}`;
  if (props.hmeConnection?.autoConnectCapable) return `${prefix}${tt("支持一键连接", "Ready for One-Click Connect")}`;
  return `${prefix}${statusLabel.value}`;
});
const unifiedSubHint = computed(() => {
  if (isAccountDisabled.value) return "";
  if (webmailNeedsReconnect.value) {
    return tt("网页收件已过期，点击右侧可一键重连。", "Webmail expired; click right to reconnect.");
  }
  if (props.hmeConnection?.requiredAction?.code === "connect_hme") {
    return accountAuthenticated.value || props.hmeConnection?.operations?.create
      ? tt("同步与创建正常；点击右侧可补齐停用与转发管理。", "Sync & creation ready; click right for full management.")
      : tt("点击右侧即可通过虚拟设备自动连接。", "Click right to auto-connect via virtual device.");
  }
  if (props.hmeConnection?.requiredAction?.message) {
    const rawMsg = String(props.hmeConnection.requiredAction.message).trim();
    if (!/[\u4e00-\u9fff]/.test(rawMsg) || currentLocale() !== "en-US") return rawMsg;
    return tt(rawMsg, "Additional verification or sign-in is needed.");
  }
  if ((nativeAuthenticated.value || accountAuthenticated.value || props.hmeConnection?.operations?.create) && !props.webAuthenticated) {
    return tt("同步与创建正常；需要停用或改转发时再连网页即可。", "Sync & creation ready; connect web anytime if needed.");
  }
  return "";
});
const showAutoConnectButton = computed(
  () =>
    !isAccountLocked.value &&
    !isAccountDisabled.value &&
    Boolean(props.hmeConnection?.autoConnectCapable || props.hmeConnection?.localDeviceReady) &&
    (webmailNeedsReconnect.value || !props.webAuthenticated || (!nativeAuthenticated.value && !accountAuthenticated.value)),
);
const autoConnectButtonLabel = computed(() => {
  if (webmailNeedsReconnect.value) return tt("本机一键重连网页会话", "Reconnect Web Session");
  if (props.hmeConnection?.state === "action_required") {
    return accountAuthenticated.value || props.webAuthenticated || nativeAuthenticated.value ? tt("重新补齐连接", "Complete Connection") : tt("重新连接", "Reconnect");
  }
  return accountAuthenticated.value || props.webAuthenticated || nativeAuthenticated.value ? tt("一键补齐网页连接", "Connect Web Session") : tt("本机设备一键连接", "Connect via Local Device");
});
function triggerAutoConnect() {
  if (isAccountLocked.value || isAccountDisabled.value || blocked.value) return;
  emit("auto-connect", webmailNeedsReconnect.value ? "webmail" : "connect");
}
async function triggerKeepalive() {
  if (isAccountLocked.value || isAccountDisabled.value || blocked.value || keepaliveLoading.value || typeof keepaliveAccountWebSession !== "function") return;
  const targetAccountId = props.accountId;
  const current = guard();
  keepaliveLoading.value = true;
  error.value = null;
  try {
    const meta = await keepaliveAccountWebSession(targetAccountId, props.csrfToken);
    if (!current()) return;
    localKeepalive.value = meta;
    ElMessage.success(tt("网页会话已完成保活续期", "Web session keepalive renewed"));
    await load();
    if (current()) emitApprovalChanged({ source: "apple-connection-keepalive", accountId: targetAccountId });
  } catch (e) {
    if (current()) error.value = e;
  } finally {
    if (current()) keepaliveLoading.value = false;
  }
}
function connectionTime(value) { const formatted = fmtTime(value, { seconds: true }); return formatted === "-" ? tt("待确认", "Pending") : formatted; }
const blocked = computed(() => props.busy || loading.value);
let alive = true, generation = 0, sessionRequest = 0;
function guard() { const g = generation, id = props.accountId; return () => alive && g === generation && id === props.accountId; }
function publish() { emit("session-change", session.value); }
function clearSecrets() { password.value = ""; code.value = ""; challengeId.value = ""; verification.value = null; }
function applyVerification(info) {
  verification.value = info || null;
  if (info?.method === "sms" || info?.method === "device") {
    verificationMethod.value = info.method;
  } else if (info?.no_trusted_devices && info?.phones?.length) {
    verificationMethod.value = "sms";
  } else {
    verificationMethod.value = info?.phones?.length && !info?.local_code_eligible && !props.hmeConnection?.localDeviceReady ? "sms" : "device";
  }
  verificationPhoneId.value = info?.method === "sms" && info?.phone_id ? info.phone_id : (info?.phones?.[0]?.id ?? null);
}
function verificationHint() {
  const info = verification.value;
  if (!info) return tt("请在受信任设备上允许登录并填写 6 位验证码。", "Approve sign-in on your trusted device and enter the 6-digit code.");
  if (info.method === "sms" && info.sent) return tt("短信已发送，请填写对应手机号收到的 6 位验证码。", "SMS sent; enter the 6-digit code sent to your trusted phone.");
  if (info.method === "device" && info.sent) return tt("设备验证码已发送，请查看受信任的 Apple 设备。", "Code sent; check your trusted Apple device.");
  if (info.phones?.length) return tt("请选择设备或短信验证，收到验证码后直接填写。", "Choose device or SMS verification and enter the 6-digit code.");
  return tt("请填写当前受信任设备收到的 6 位验证码。", "Enter the 6-digit code shown on your trusted device.");
}
watch(loading, busy => emit("busy", busy), { flush: "sync" });

async function load() {
  const valid = guard(), request = ++sessionRequest;
  try {
    const result = await getAppleAccountAuth(props.accountId, undefined, { bypassCache: true });
    if (!valid() || request !== sessionRequest) return;
    session.value = result.appleSession; publish();
  } catch (e) { if (valid() && request === sessionRequest) error.value = e; }
  finally {
    if (valid() && request === sessionRequest) sessionLoaded.value = true;
  }
}
function onAdvancedToggle(event) {
  advancedExpanded.value = Boolean(event?.target?.open);
}
function openManager() {
  if (isAccountLocked.value || blocked.value) return;
  clearSecrets(); step.value = "manage"; visible.value = true;
  load();
}
function scrollToFocusedChannel() {
  if (!focusedChannel.value || typeof document === "undefined") return;
  const targetId = focusedChannel.value === "icloud_web" ? "apple-channel-icloud-web" : "apple-channel-account-web";
  document.getElementById(targetId)?.scrollIntoView?.({ behavior: "smooth", block: "center" });
}
function openForChannel(channelKey = "channels") {
  if (isAccountLocked.value || loading.value) return;
  focusedChannel.value = String(channelKey || "channels");
  advancedExpanded.value = true;
  clearSecrets();
  step.value = "manage";
  visible.value = true;
  load();
  if (typeof requestAnimationFrame === "function") requestAnimationFrame(scrollToFocusedChannel);
}
function closeManager(done) {
  if (loading.value) return;
  focusedChannel.value = "";
  clearSecrets(); step.value = "manage"; done();
}
function backToManager() {
  if (loading.value) return;
  clearSecrets(); error.value = null; step.value = "manage";
}
function openLogin() {
  if (isAccountLocked.value || blocked.value) return;
  ++sessionRequest; clearSecrets(); error.value = null;
  appleId.value = session.value?.appleId || props.appleIdHint;
  region.value = normalizeAutoLoginRegion(session.value?.region || props.account?.region || "global");
  step.value = "login";
}
function manageWeb(event) {
  if (isAccountLocked.value || blocked.value) return;
  clearSecrets(); visible.value = false; emit(event);
}
async function login() {
  if (isAccountLocked.value || blocked.value) return;
  if (!appleId.value.trim() || !password.value) { error.value = new Error(tt("请填写 Apple ID 和账户密码", "Enter Apple ID and password")); return; }
  const current = guard(); ++sessionRequest; loading.value = true; error.value = null;
  try {
    const result = await loginAppleAccountAuth(
      props.accountId,
      {
        apple_id: appleId.value.trim(),
        password: password.value,
        region: region.value,
        use_local_device_code: Boolean(props.hmeConnection?.localDeviceReady && useLocalDeviceCode.value),
      },
      props.csrfToken,
    );
    if (!current()) return;
    if (result.status === "verification_required") {
      if (!result.challengeId) throw new Error(tt("登录未返回验证标识，请重新登录。", "Missing verification challenge; please sign in again."));
      challengeId.value = result.challengeId; step.value = "verification";
      applyVerification(result.verification);
      session.value = result.appleSession; publish();
      if (props.hmeConnection?.localDeviceReady && useLocalDeviceCode.value && typeof generateAccountDeviceCode === "function") {
        try {
          const generatedRes = await generateAccountDeviceCode(props.accountId, props.csrfToken);
          if (!current()) return;
          const generated = String(generatedRes?.code || "").trim();
          if (/^\d{6}$/.test(generated)) {
            verificationMethod.value = "device";
            code.value = generated;
            const verified = await verifyAppleAccountAuth(props.accountId, {
              challenge_id: result.challengeId,
              code: generated,
              verification_method: "device",
            }, props.csrfToken);
            if (!current()) return;
            if (verified.status === "authenticated") {
              session.value = verified.appleSession; publish(); clearSecrets(); step.value = "manage";
              emitApprovalChanged({ source: "apple-connection-login", accountId: props.accountId });
              ElMessage.success(tt("已通过本机受信任设备自动验证并登录", "Automatically verified and signed in via local trusted device"));
              return;
            }
          }
        } catch (autoErr) {
          if (current()) error.value = autoErr;
        }
      }
      return;
    } else if (result.status === "authenticated") {
      step.value = "manage"; clearSecrets(); emitApprovalChanged({ source: "apple-connection-login", accountId: props.accountId }); ElMessage.success(tt("创建通道已登录", "Create channel signed in"));
    } else throw new Error(tt("登录状态未确认，请重新登录。", "Sign-in status unconfirmed; please retry."));
    session.value = result.appleSession; publish();
  } catch (e) { if (current()) error.value = e; }
  finally { if (current()) { password.value = ""; loading.value = false; } }
}
async function fillLocalCode() {
  if (blocked.value || localCodeLoading.value) return;
  const targetAccountId = props.accountId;
  const current = guard();
  localCodeLoading.value = true;
  error.value = null;
  try {
    const res = await generateAccountDeviceCode(targetAccountId, props.csrfToken);
    if (!current()) return;
    const generated = String(res?.code || "").trim();
    if (!/^\d{6}$/.test(generated)) throw new Error(tt("本机未返回有效 6 位验证码", "Local device did not return a valid 6-digit code"));
    verificationMethod.value = "device";
    code.value = generated;
    ElMessage.success(tt("已填入本机受信任设备 6 位验证码", "Filled 6-digit code from local trusted device"));
  } catch (e) {
    if (current()) error.value = e;
  } finally {
    if (current()) localCodeLoading.value = false;
  }
}
async function verify() {
  if (blocked.value) return;
  if (!/^\d{6}$/.test(code.value)) { error.value = new Error(tt("请填写六位数字验证码", "Enter a 6-digit verification code")); return; }
  const current = guard(); ++sessionRequest; loading.value = true; error.value = null;
  try {
    const payload = { challenge_id: challengeId.value, code: code.value };
    if (verification.value) {
      payload.verification_method = verificationMethod.value;
      if (verificationMethod.value === "sms") payload.phone_id = verificationPhoneId.value;
    }
    const result = await verifyAppleAccountAuth(props.accountId, payload, props.csrfToken);
    if (!current()) return;
    if (result.status !== "authenticated") throw new Error(tt("登录验证尚未完成，请重试。", "Verification incomplete; please retry."));
    session.value = result.appleSession; publish(); clearSecrets(); step.value = "manage";
    emitApprovalChanged({ source: "apple-connection-verify", accountId: props.accountId });
    ElMessage.success(tt("创建通道已登录", "Create channel signed in"));
  } catch (e) { if (current()) error.value = e; }
  finally { if (current()) { code.value = ""; loading.value = false; } }
}
async function requestCode() {
  if (blocked.value || !challengeId.value) return;
  const current = guard(); ++sessionRequest; loading.value = true; error.value = null; code.value = "";
  try {
    const result = await requestAppleAccountVerificationCode(props.accountId, {
      challenge_id: challengeId.value, method: verificationMethod.value,
      phone_id: verificationMethod.value === "sms" ? verificationPhoneId.value : 0,
    }, props.csrfToken);
    if (current()) applyVerification(result.verification);
  } catch (e) { if (current()) error.value = e; }
  finally { if (current()) loading.value = false; }
}
async function logoutAccount() {
  if (blocked.value) return;
  const current = guard(); ++sessionRequest; loading.value = true; error.value = null;
  try {
    await deleteAppleAccountAuth(props.accountId, props.csrfToken);
    if (current()) { session.value = null; clearSecrets(); publish(); emitApprovalChanged({ source: "apple-connection-logout", accountId: props.accountId }); ElMessage.success(tt("创建通道已退出，管理通道保持不变", "Signed out of create channel; manage channel unchanged")); }
  } catch (e) { if (current()) error.value = e; }
  finally { if (current()) loading.value = false; }
}
watch(isAccountLocked, (locked) => {
  if (locked) {
    visible.value = false;
    clearSecrets();
  }
});
watch(() => props.focusRequest?.seq, (seq) => {
  if (!seq || isAccountLocked.value) return;
  openForChannel(props.focusRequest?.channel || "channels");
});
watch(
  () => [props.hmeConnection?.state, props.hmeConnection?.channels?.appleAccount?.status],
  ([nextState, nextAccountStatus], [prevState, prevAccountStatus]) => {
    if (!props.accountId || loading.value) return;
    if (
      (nextState !== prevState && nextState === "ready") ||
      (nextAccountStatus !== prevAccountStatus && nextAccountStatus === "authenticated")
    ) {
      void load();
    }
  },
);
watch(() => props.accountId, () => {
  generation++; ++sessionRequest; clearSecrets(); visible.value = false;
  focusedChannel.value = ""; advancedExpanded.value = false;
  step.value = "manage"; loading.value = false; localCodeLoading.value = false; keepaliveLoading.value = false; localKeepalive.value = null; session.value = null; sessionLoaded.value = false; error.value = null;
  publish(); load();
}, { immediate: true });
onBeforeUnmount(() => { alive = false; generation++; clearSecrets(); emit("busy", false); });
</script>

<style scoped>
.apple-connection-panel { display: flex; flex-wrap: wrap; align-items: center; justify-content: space-between; gap: 10px 14px; min-width: 0; padding: 12px 16px; border-radius: 16px; }
.apple-connection-panel--locked { border-color: rgba(220, 38, 38, 0.52); }
.apple-connection-panel__locked-banner { width: 100%; display: flex; flex-direction: column; gap: 6px; padding: 10px 12px; border-radius: 12px; border: 1px solid rgba(220, 38, 38, 0.44); background: rgba(220, 38, 38, 0.09); color: #991b1b; }
.apple-connection-panel__locked-head { display: flex; align-items: center; flex-wrap: wrap; gap: 8px; font-size: 13px; }
.apple-connection-panel__locked-code { padding: 1px 6px; border-radius: 6px; font-size: 11px; font-weight: 600; background: rgba(185, 28, 28, 0.16); color: #991b1b; }
.apple-connection-panel__locked-desc, .apple-connection-panel__locked-detail { margin: 0; font-size: 12px; line-height: 1.45; }
.apple-connection-panel__locked-detail { opacity: 0.9; word-break: break-word; }
.apple-connection-panel__summary { display: flex; flex-wrap: wrap; align-items: center; gap: 8px 10px; min-width: 0; }
.apple-connection-panel__hint { font-size: 12px; color: var(--text-secondary); }
.apple-connection-panel__keepalive { color: var(--el-color-success-dark-2); font-weight: 500; }
.apple-connection-panel__bar-actions { display: flex; flex-wrap: wrap; align-items: center; gap: 8px; margin-left: auto; }
.apple-connection-panel__bar-actions :deep(.el-button + .el-button) { margin-left: 0; }
.apple-connection-panel__auto-card { padding: 16px; border-radius: 16px; margin-bottom: 14px; display: flex; flex-direction: column; gap: 8px; }
.apple-connection-panel__auto-head { display: flex; align-items: center; justify-content: space-between; gap: 8px; flex-wrap: wrap; }
.apple-connection-panel__warn { color: var(--el-color-warning-dark-2); }
.apple-connection-panel__advanced { border-radius: 16px; padding: 12px 16px; }
.apple-connection-panel__advanced summary { cursor: pointer; font-size: 13px; font-weight: 600; color: var(--text-secondary); }
.apple-connection-panel__channel { margin-top: 14px; padding: 12px 14px; border-radius: 12px; border: 1px solid transparent; transition: border-color 0.2s ease, box-shadow 0.2s ease, background-color 0.2s ease; }
.apple-connection-panel__channel.is-channel-focused { border-color: var(--primary); background: var(--primary-soft); box-shadow: 0 0 0 2px var(--primary-soft); }
.apple-connection-panel__channel h3 { color: var(--text); font-size: 14px; margin: 0 0 6px; }
.apple-connection-panel__actions { display: flex; flex-wrap: wrap; gap: 8px; margin-top: 8px; }
.apple-connection-panel__actions :deep(.el-button + .el-button) { margin-left: 0; }
.apple-connection-panel .field-help { overflow-wrap: anywhere; }
</style>

<style>
html:is(.dark, [data-theme="dark"]) .apple-connection-panel__locked-banner { border-color: rgba(248, 113, 113, 0.54); background: rgba(153, 27, 27, 0.34); color: #fecaca; }
html:is(.dark, [data-theme="dark"]) .apple-connection-panel__locked-code { background: rgba(248, 113, 113, 0.22); color: #fee2e2; }
</style>
