<template>
  <section class="status-strip lg-crystal-bar lg-conic-rim" v-if="readiness || loading || error">
    <div class="status-strip__row">
      <div class="status-strip__left">
        <span class="status-strip__badge" :class="`is-${lifecycleTone}`">
          <i class="status-strip__dot" aria-hidden="true" />
          {{ headlineBadge }}
        </span>
        <span class="status-strip__note">{{ headlineSummary }}</span>
      </div>

      <div v-if="readiness" class="status-strip__steps" :aria-label="tt('核心能力就绪状态', 'Core capability readiness')">
        <button
          v-for="pill in stepPills"
          :key="pill.key"
          type="button"
          class="status-strip__pill status-strip__pill--btn"
          :class="`is-${pill.tone}`"
          :title="`${pill.hint}${tt('（点击定位）', ' (click to view)')}`"
          @click="handlePillClick(pill)"
        >
          <i class="status-strip__pill-dot" aria-hidden="true" />
          {{ pill.label }}
        </button>
      </div>

      <div class="status-strip__actions">
        <el-button
          v-if="primaryRepair"
          size="small"
          type="primary"
          :loading="isConnectingRepair"
          :disabled="isConnectingRepair"
          @click="handlePrimaryRepairClick"
        >
          {{ isConnectingRepair ? tt("正在自动连接…", "Connecting…") : primaryActionLabel }}
        </el-button>
        <el-button
          v-if="hasICloudMailSetupRequired && !isPrimaryICloudMailSetup"
          size="small"
          type="warning"
          plain
          data-testid="readiness-goto-icloud-mail-setup"
          @click="emitICloudMailSetupFocus"
        >
          {{ tt("设置 @icloud.com 邮箱", "Set Up @icloud.com") }}
        </el-button>
        <el-button
          v-if="readiness && !isDisabled"
          size="small"
          type="primary"
          plain
          :loading="connectingAll"
          :disabled="connectingAll || loading"
          @click="$emit('connect-all', readiness)"
        >
          {{ connectingAll ? tt("正在连通通道…", "Connecting…") : tt("一键连通全部通道", "Connect All Channels") }}
        </el-button>
        <el-button
          v-if="readiness"
          size="small"
          plain
          @click="doctorOpen = true"
        >
          {{ tt("设备诊断", "Diagnostics") }}
        </el-button>
        <el-button
          v-if="capabilityMatrix.length"
          size="small"
          plain
          @click="detailsExpanded = !detailsExpanded"
        >
          {{ detailsExpanded ? tt("收起通道", "Hide Channels") : tt("全部通道", "All Channels") }}
        </el-button>
        <el-button
          size="small"
          plain
          @click="$emit('open-codes')"
        >
          {{ tt("动态验证码 ↗", "2FA Codes ↗") }}
        </el-button>
        <el-button size="small" plain :loading="loading" @click="refreshReadiness">
          {{ tt("刷新", "Refresh") }}
        </el-button>
      </div>
    </div>

    <div v-if="detailsExpanded && capabilityMatrix.length" class="status-strip__matrix">
      <div
        v-for="item in capabilityMatrix"
        :key="item.key"
        class="status-strip__matrix-item lg-crystal-subrow"
        :class="`is-${item.tone}`"
      >
        <div class="status-strip__matrix-head">
          <i class="status-strip__pill-dot" aria-hidden="true" />
          <strong>{{ item.label }}</strong>
          <span class="status-strip__matrix-state">{{ item.stateText }}</span>
        </div>
        <p v-if="item.hint" class="status-strip__matrix-hint">{{ item.hint }}</p>
        <div class="status-strip__matrix-actions">
          <el-button link size="small" type="primary" @click="emit('repair-action', item.focusAction)">
            {{ item.focusLabel }}
          </el-button>
          <el-button
            v-if="item.repairAction"
            link
            size="small"
            type="warning"
            @click="emit('repair-action', item.repairAction)"
          >
            {{ item.repairLabel }}
          </el-button>
        </div>
      </div>
    </div>

    <RequestAlert v-if="error && !isDisabled" :error="error" closable @close="error = null">
      <el-button
        v-if="isICloudMailSetupCode(error?.code)"
        size="small"
        type="primary"
        plain
        data-testid="readiness-error-goto-icloud-mail-setup"
        @click="emitICloudMailSetupFocus"
      >
        {{ tt("前往激活并设置 @icloud.com 邮箱", "Activate & Set Up @icloud.com Mailbox") }}
      </el-button>
    </RequestAlert>

    <DeviceFidelityDrawer
      v-model="doctorOpen"
      :account-id="accountId"
      :csrf-token="csrfToken"
      @goal-triggered="refreshReadiness"
      @repair-action="handleDrawerRepair"
    />
  </section>
</template>

<script setup>
import { computed, onBeforeUnmount, ref, watch } from "vue";
import { getAccountReadiness } from "../api/admin.js";
import { invalidateApiCache } from "../api/client.js";
import { emitApprovalChanged } from "../composables/useApprovalRealtimeSync.js";
import * as i18nMod from "../i18n/index.js";
import DeviceFidelityDrawer from "./DeviceFidelityDrawer.vue";
import RequestAlert from "./RequestAlert.vue";

const _i18n = typeof i18nMod !== "undefined" && typeof i18nMod.useI18n === "function" ? i18nMod.useI18n() : null;
const isEn = () => Boolean(_i18n && _i18n.isEn?.value);
const tt = (zh, en, params = {}) => (_i18n ? _i18n.tt(zh, en, params) : String(zh || "").replace(/\{(\w+)\}/g, (_, k) => params[k] ?? ""));

const props = defineProps({
  accountId: { type: [Number, String], required: true },
  accountEnabled: { type: Boolean, default: undefined },
  accountRole: { type: String, default: "" },
  connecting: { type: Boolean, default: false },
  connectingAll: { type: Boolean, default: false },
  csrfToken: { type: String, default: "" },
});
const emit = defineEmits(["repair-action", "open-codes", "connect-all"]);

const loading = ref(false);
const error = ref(null);
const readiness = ref(null);
const detailsExpanded = ref(false);
const doctorOpen = ref(false);
let loadSeq = 0;
let unmounted = false;

const isDisabled = computed(
  () =>
    props.accountEnabled === false ||
    readiness.value?.enabled === false ||
    readiness.value?.enabled === 0 ||
    readiness.value?.lifecycleState === "suspended",
);
const isDisabledNativeOnline = computed(() => {
  const caps = readiness.value?.capabilities || {};
  const nativeStatus = String(caps.gsa_native?.status || caps.apple_native_auth?.status || "").trim().toLowerCase();
  return ["ready", "authenticated", "healthy"].includes(nativeStatus);
});
const effectiveRole = computed(() =>
  String(props.accountRole || readiness.value?.accountRole || readiness.value?.account_role || "").trim().toLowerCase(),
);
const isMemberAccount = computed(() => effectiveRole.value === "member");
const ON_DEMAND_BUSINESS_CAPS = new Set(["store", "icloud_plus"]);
// Store / iCloud+ are on-demand: "expired" auto-renews when used and must not light yellow/red.
const HARD_BUSINESS_ERROR_STATUSES = new Set(["action_required", "error", "revoked", "failed"]);

onBeforeUnmount(() => {
  unmounted = true;
  loadSeq += 1;
});

function isICloudMailSetupCode(code) {
  return String(code ?? "").trim().toUpperCase() === "ICLOUD_MAIL_SETUP_REQUIRED";
}

function isICloudMailSetupStep(step) {
  if (!step || typeof step !== "object") return false;
  return (
    isICloudMailSetupCode(step.lastErrorCode) ||
    isICloudMailSetupCode(step.code) ||
    isICloudMailSetupCode(step.id) ||
    ["focus_icloud_mail_setup", "setup_icloud_mail", "icloud_mail_setup"].includes(
      String(step.actionKey || "").trim(),
    ) ||
    step.capability === "icloud_mail_setup"
  );
}

function emitICloudMailSetupFocus() {
  emit("repair-action", {
    actionKey: "focus_icloud_mail_setup",
    capability: "icloud_mail_setup",
    lastErrorCode: "ICLOUD_MAIL_SETUP_REQUIRED",
  });
}

const actionableRepairs = computed(() => {
  if (isDisabled.value) return [];
  return (readiness.value?.repairPlan || []).filter((step) => {
    if (!step || (step.severity !== "error" && step.severity !== "warning")) return false;
    const capKey = String(step.capability || "").trim().toLowerCase();
    if (isMemberAccount.value && ON_DEMAND_BUSINESS_CAPS.has(capKey)) return false;
    if (ON_DEMAND_BUSINESS_CAPS.has(capKey)) {
      const stepStatus = String(step.status || "").trim().toLowerCase();
      if (stepStatus === "expired") return false;
      return step.severity === "error" || HARD_BUSINESS_ERROR_STATUSES.has(stepStatus);
    }
    return true;
  });
});

const primaryRepair = computed(() => {
  const list = actionableRepairs.value;
  if (!list.length) return null;
  return (
    list.find((s) => isICloudMailSetupStep(s)) ||
    list.find((s) => s.capability === "gsa_native") ||
    list.find((s) => s.capability === "device_aps") ||
    list[0]
  );
});

const isPrimaryICloudMailSetup = computed(() => isICloudMailSetupStep(primaryRepair.value));

const hasICloudMailSetupRequired = computed(() => {
  if (isDisabled.value) return false;
  if (isICloudMailSetupCode(error.value?.code)) return true;
  const reqCode = readiness.value?.hmeConnection?.requiredAction?.code;
  if (isICloudMailSetupCode(reqCode) || String(reqCode || "").trim().toLowerCase() === "icloud_mail_setup_required") {
    return true;
  }
  if ((readiness.value?.repairPlan || []).some((step) => isICloudMailSetupStep(step))) {
    return true;
  }
  return Object.values(readiness.value?.capabilities || {}).some((cap) =>
    isICloudMailSetupCode(cap?.lastErrorCode),
  );
});

function handlePrimaryRepairClick() {
  if (!primaryRepair.value) return;
  if (isICloudMailSetupStep(primaryRepair.value)) {
    emitICloudMailSetupFocus();
    return;
  }
  emit("repair-action", primaryRepair.value);
}

const isConnectingRepair = computed(
  () =>
    Boolean(props.connecting || readiness.value?.hmeConnection?.state === "connecting") &&
    (!primaryRepair.value || primaryRepair.value.actionKey === "connect_hme"),
);

function capTone(status) {
  if (status === "ready" || status === "authenticated" || status === "healthy") return "ok";
  if (status === "revoked" || status === "failed" || status === "error") return "danger";
  if (status === "refreshing" || status === "backoff" || status === "connecting") return "info";
  if (status === "action_required" || status === "expired" || status === "degraded") return "warn";
  return "idle";
}

function capStateLabel(status) {
  const map = {
    ready: tt("已就绪", "Ready"),
    authenticated: tt("已连接", "Connected"),
    healthy: tt("正常", "Healthy"),
    refreshing: tt("刷新中", "Refreshing"),
    backoff: tt("重试等待", "Retrying"),
    connecting: tt("连接中", "Connecting"),
    action_required: tt("待处理", "Action Needed"),
    expired: tt("已过期", "Expired"),
    degraded: tt("降级", "Degraded"),
    revoked: tt("已失效", "Expired"),
    not_configured: tt("未配置", "Not Configured"),
    login_required: tt("待登录", "Sign-In Needed"),
    not_applicable: tt("不适用", "N/A"),
  };
  return map[status] || status || tt("未配置", "Not Configured");
}

function sanitizeBackendHint(raw) {
  const text = String(raw || "").trim();
  if (!text) return "";
  if (isEn() && /[\u4e00-\u9fff]/.test(text)) {
    return "";
  }
  return text;
}

const capabilityMatrix = computed(() => {
  const caps = readiness.value?.capabilities || {};
  const defs = [
    ["device_aps", tt("虚拟设备与推送", "Virtual Device & Push"), { actionKey: "focus_section", section: "aps" }, tt("设备面板", "Device")],
    ["gsa_native", tt("设备登录", "Device Login"), { actionKey: "focus_section", section: "aps" }, tt("登录状态", "Session")],
    ["mail_receiver", tt("邮件收信", "Mail Reception"), { actionKey: "configure_receive_mode", capability: "mail_receiver" }, tt("收件设置", "Mail")],
    ["icloud_web", tt("网页收信", "iCloud Webmail"), { actionKey: "focus_channel", capability: "icloud_web" }, tt("网页登录", "Webmail")],
    ["account_web", tt("隐私邮箱目录", "Alias Directory"), { actionKey: "focus_channel", capability: "account_web" }, tt("目录连接", "Directory")],
    ["store", tt("商店连接", "Store Connection"), { actionKey: "focus_section", section: "icloud-plus" }, tt("iCloud+ 套餐", "iCloud+")],
    ["icloud_plus", tt("iCloud+ 空间", "iCloud+ Storage"), { actionKey: "focus_section", section: "icloud-plus" }, tt("iCloud+ 套餐", "iCloud+")],
    ["family", tt("家庭共享", "Family Sharing"), { actionKey: "focus_section", section: "family" }, tt("家庭共享", "Family")],
  ];
  return defs
    .filter(([key]) => !(isMemberAccount.value && ON_DEMAND_BUSINESS_CAPS.has(key)))
    .map(([key, label, focusAction, focusLabel]) => {
      if (isDisabled.value && (!isDisabledNativeOnline.value || (key !== "device_aps" && key !== "gsa_native"))) {
        const isNativeRow = key === "gsa_native";
        return {
          key,
          label,
          tone: "idle",
          stateText: isNativeRow ? tt("未登录", "Not Signed In") : tt("已停用", "Disabled"),
          hint: "",
          focusAction,
          focusLabel,
          repairAction: isNativeRow ? { actionKey: "login_native", capability: "gsa_native" } : null,
          repairLabel: isNativeRow ? tt("手动登录", "Sign In") : "",
        };
      }
      const cap = caps[key] || {};
      const status = String(cap.status || "").trim().toLowerCase();
      if (isDisabled.value && key === "device_aps") {
        // Disabled account: a kept-online device is shown neutral; never an alert light or repair button.
        return {
          key,
          label,
          tone: capTone(status) === "ok" ? "ok" : "idle",
          stateText: capTone(status) === "ok" ? capStateLabel(status) : tt("已停用", "Disabled"),
          hint: "",
          focusAction,
          focusLabel,
          repairAction: null,
          repairLabel: "",
        };
      }
      if (ON_DEMAND_BUSINESS_CAPS.has(key) && !["ready", "authenticated", "healthy", ...HARD_BUSINESS_ERROR_STATUSES].includes(status)) {
        return {
          key,
          label,
          tone: "idle",
          stateText: tt("按需待命", "On Demand"),
          hint: "",
          focusAction,
          focusLabel,
          repairAction: null,
          repairLabel: "",
        };
      }
      const tone = capTone(status);
      let repairAction = null;
      let repairLabel = "";
      if (isICloudMailSetupCode(cap.lastErrorCode)) {
        repairAction = {
          actionKey: "focus_icloud_mail_setup",
          capability: "icloud_mail_setup",
          lastErrorCode: "ICLOUD_MAIL_SETUP_REQUIRED",
        };
        repairLabel = tt("设置 @icloud.com 邮箱", "Set Up @icloud.com");
      } else if (tone === "danger" || tone === "warn") {
        if (key === "gsa_native") {
          repairAction = { actionKey: "login_native", capability: "gsa_native" };
          repairLabel = tt("立即登录", "Sign In");
        } else if (key === "device_aps") {
          repairAction = { actionKey: "focus_section", section: "aps" };
          repairLabel = tt("恢复推送", "Reconnect Push");
        } else if (key === "mail_receiver") {
          repairAction = { actionKey: "configure_receive_mode", capability: "mail_receiver" };
          repairLabel = tt("修复收件", "Fix Mail");
        } else if (key === "icloud_web" || key === "account_web") {
          repairAction = { actionKey: "login_icloud_web", capability: key };
          repairLabel = tt("重连会话", "Reconnect");
        } else if (key === "store" || key === "icloud_plus") {
          repairAction = { actionKey: "login_store", capability: key };
          repairLabel = tt("按需连接", "Connect");
        } else if (key === "family") {
          repairAction = { actionKey: "login_native", capability: "family" };
          repairLabel = tt("刷新家庭", "Verify Family");
        }
      }
      return {
        key,
        label,
        tone,
        stateText: capStateLabel(status),
        hint: sanitizeBackendHint(cap.lastErrorMessage || cap.reason),
        focusAction,
        focusLabel,
        repairAction,
        repairLabel,
      };
    });
});

function handlePillClick(pill) {
  if (!pill) return;
  if (pill.key === "device") {
    emit("repair-action", { actionKey: "focus_section", section: "aps" });
  } else if (pill.key === "login") {
    emit(
      "repair-action",
      pill.tone === "ok"
        ? { actionKey: "focus_section", section: "aps" }
        : { actionKey: "login_native", capability: "gsa_native" },
    );
  } else if (pill.key === "mail") {
    const mailCap = readiness.value?.capabilities?.mail_receiver;
    if (isICloudMailSetupCode(mailCap?.lastErrorCode)) {
      emitICloudMailSetupFocus();
      return;
    }
    emit("repair-action", { actionKey: "configure_receive_mode", capability: "mail_receiver" });
  } else if (pill.key === "hme") {
    const hmeReqCode = readiness.value?.hmeConnection?.requiredAction?.code;
    if (
      isICloudMailSetupCode(hmeReqCode) ||
      String(hmeReqCode || "").trim().toLowerCase() === "icloud_mail_setup_required" ||
      isICloudMailSetupCode(readiness.value?.capabilities?.hme?.lastErrorCode)
    ) {
      emitICloudMailSetupFocus();
      return;
    }
    emit(
      "repair-action",
      pill.tone === "ok"
        ? { actionKey: "focus_section", section: "mail" }
        : { actionKey: "connect_hme", capability: "hme" },
    );
  }
}

function handleDrawerRepair(payload) {
  const act = typeof payload === "string" ? payload : payload?.action;
  if (!act) return;
  doctorOpen.value = false;
  if (act === "refresh_device_credentials") {
    emit("repair-action", { actionKey: "refresh_device_credentials" });
  } else if (act === "open_native_login") {
    emit("repair-action", { actionKey: "login_native", capability: "gsa_native" });
  } else if (act === "edit_account") {
    emit("repair-action", { actionKey: "edit_account" });
  } else if (act === "connect_all") {
    emit("connect-all", readiness.value);
  } else {
    emit("repair-action", { actionKey: "focus_section", section: "aps" });
  }
}

const stepPills = computed(() => {
  const caps = readiness.value?.capabilities || {};
  const devStatus = caps.device_aps?.status || "";
  const nativeStatus = caps.gsa_native?.status || caps.apple_native_auth?.status || "";
  if (isDisabled.value) {
    if (isDisabledNativeOnline.value) {
      return [
        {
          key: "device",
          label: devStatus === "ready" ? tt("设备在线", "Device Online") : tt("推送待连", "Push Offline"),
          tone: devStatus && capTone(devStatus) === "ok" ? "ok" : "idle",
          hint: tt("已登录的虚拟设备保持在线，可继续接码", "Signed-in virtual device stays online for 2FA"),
        },
        { key: "login", label: tt("设备已登录", "Device Signed In"), tone: "ok", hint: tt("虚拟设备已保持登录", "Virtual device signed in") },
        { key: "mail", label: tt("收件已停", "Mail Paused"), tone: "idle", hint: tt("账号已停用", "Account disabled") },
        { key: "hme", label: tt("邮箱已停", "Aliases Paused"), tone: "idle", hint: tt("账号已停用", "Account disabled") },
      ];
    }
    return [
      { key: "device", label: tt("设备已停", "Device Paused"), tone: "idle", hint: tt("未登录设备，停用时已停止连接", "Not signed in; paused while disabled") },
      { key: "login", label: tt("设备未登录", "Not Signed In"), tone: "idle", hint: tt("需要时可手动登录设备", "Manual sign-in available") },
      { key: "mail", label: tt("收件已停", "Mail Paused"), tone: "idle", hint: tt("账号已停用", "Account disabled") },
      { key: "hme", label: tt("邮箱已停", "Aliases Paused"), tone: "idle", hint: tt("账号已停用", "Account disabled") },
    ];
  }
  const hmeOps = readiness.value?.hmeConnection?.operations || {};
  const mailStatus = caps.mail_receiver?.status || "";
  const hmeReady = Boolean(hmeOps.create || hmeOps.sync || caps.hme?.status === "ready" || caps.hme_alias?.status === "ready");

  return [
    {
      key: "device",
      label: devStatus === "ready" ? tt("设备在线", "Device Online") : devStatus ? tt("推送待连", "Push Offline") : tt("设备待绑", "No Device"),
      tone: devStatus ? capTone(devStatus) : "idle",
      hint: tt("虚拟设备与自动验证状态", "Virtual device & auto-approval status"),
    },
    {
      key: "login",
      label: tt("设备登录", "Device Login"),
      tone: nativeStatus ? capTone(nativeStatus) : "idle",
      hint: tt("虚拟设备登录与自动保活", "Device sign-in & auto-keepalive"),
    },
    {
      key: "mail",
      label: tt("收件直连", "Mail Sync"),
      tone: mailStatus ? capTone(mailStatus) : "idle",
      hint: tt("邮件与验证码按需读取状态", "On-demand mail & OTP pickup status"),
    },
    {
      key: "hme",
      label: tt("隐私邮箱", "Hide My Email"),
      tone: hmeReady ? "ok" : isConnectingRepair.value ? "info" : "warn",
      hint: tt("隐私邮箱创建与目录同步（需 iCloud+ 权益）", "Alias creation & directory sync (requires iCloud+)"),
    },
  ];
});

const lifecycleTone = computed(() => {
  if (isDisabled.value) return "muted";
  if (error.value && !readiness.value) return "warning";
  if (isConnectingRepair.value) return "info";
  const s = readiness.value?.lifecycleState || "";
  if (s === "operational") return "success";
  if (
    s === "action_required" &&
    actionableRepairs.value.length === 1 &&
    primaryRepair.value?.actionKey === "connect_hme" &&
    readiness.value?.hmeConnection?.operations?.create
  ) {
    return "success";
  }
  if (s === "action_required") return "warning";
  if (["recovering", "provisioning", "authenticating", "awaiting_2fa", "activating"].includes(s)) {
    return "info";
  }
  return "muted";
});

const headlineBadge = computed(() => {
  if (isDisabled.value) return tt("已停用", "Disabled");
  if (error.value && !readiness.value) return tt("读取失败", "Load Failed");
  if (isConnectingRepair.value) return tt("连接中", "Connecting");
  const s = readiness.value?.lifecycleState || "";
  if (s === "operational") return tt("托管正常", "Operational");
  if (s === "activating" || s === "recovering") return tt("恢复中", "Recovering");
  if (primaryRepair.value?.capability === "gsa_native") return tt("需验证登录", "Re-auth Needed");
  if (primaryRepair.value?.capability === "device_aps") return tt("推送待连接", "Push Disconnected");
  if (
    s === "action_required" &&
    actionableRepairs.value.length === 1 &&
    primaryRepair.value?.actionKey === "connect_hme" &&
    readiness.value?.hmeConnection?.operations?.create
  ) {
    return tt("已就绪", "Ready");
  }
  if (s === "action_required") return tt("待处理", "Action Needed");
  return tt("读取中", "Loading");
});

const headlineSummary = computed(() => {
  if (isDisabled.value) {
    return isDisabledNativeOnline.value
      ? tt("账号已停用，网页保活与邮箱业务已暂停；已登录成功的原生设备与登录验证保持在线。", "Account disabled; web keepalive and mail paused; signed-in trusted device and 2FA remain online.")
      : tt("账号已停用（原生设备未登录成功，不保持后台连接）；如需手机登录验证可手动登录原生设备。", "Account disabled (trusted device not signed in, background connection paused).");
  }
  if (error.value && !readiness.value) return tt("未能读取通道状态，请刷新重试。", "Failed to load channel status; click Refresh.");
  if (!readiness.value) return tt("正在读取通道状态…", "Loading channel status…");
  if (isConnectingRepair.value) return tt("正在通过本机受信任设备自动建立连接…", "Connecting via local trusted device…");
  const s = readiness.value.lifecycleState;
  if (s === "operational") return tt("设备、收件与隐私邮箱均在线，自动保活运行中。", "Device, mail, and Hide My Email are online with auto-keepalive.");
  if (s === "suspended") return tt("账号已停用，仅保留本地历史数据。", "Account disabled; local history retained.");
  if (primaryRepair.value?.capability === "gsa_native") return tt("原生设备会话需验证，点击右侧重新登录。", "Trusted device session requires re-authentication.");
  if (primaryRepair.value?.capability === "device_aps") return tt("设备推送未连接，点击右侧一键恢复。", "Device push offline; click right to reconnect.");
  if (primaryRepair.value?.actionKey === "connect_hme" && readiness.value?.hmeConnection?.operations?.create) {
    return tt("创建与同步已在线；按需可补齐网页管理连接。", "Creation & sync online; connect web management if needed.");
  }
  if (primaryRepair.value) {
    const backendText = sanitizeBackendHint(primaryRepair.value.description || primaryRepair.value.title);
    return backendText || tt("存在待恢复通道，点击右侧按钮处理。", "One or more channels need attention.");
  }
  return tt("正在同步状态…", "Syncing status…");
});

const primaryActionLabel = computed(() => {
  if (isICloudMailSetupStep(primaryRepair.value)) {
    return tt("设置 @icloud.com 邮箱", "Set Up @icloud.com");
  }
  const cap = primaryRepair.value?.capability;
  const act = primaryRepair.value?.actionKey;
  if (act === "connect_hme") {
    return readiness.value?.hmeConnection?.operations?.create
      ? tt("补齐管理连接", "Connect Management")
      : tt("本机设备一键连接", "Connect via Local Device");
  }
  if (cap === "gsa_native" || cap === "family") return tt("立即登录验证", "Sign In Now");
  if (cap === "device_aps") return tt("恢复推送连接", "Reconnect Push");
  if (cap === "store" || cap === "icloud_plus") return tt("连接订阅服务", "Connect Store");
  if (cap === "icloud_web" || cap === "hme") return tt("连接隐私邮箱", "Connect Aliases");
  const backendTitle = sanitizeBackendHint(primaryRepair.value?.title);
  return backendTitle || tt("立即处理", "Resolve Now");
});

async function load(prefetched = null) {
  if (!props.accountId) return;
  const seq = ++loadSeq;
  if (
    prefetched &&
    typeof prefetched === "object" &&
    prefetched.capabilities &&
    (prefetched.accountId == null || String(prefetched.accountId) === String(props.accountId))
  ) {
    loading.value = false;
    error.value = null;
    readiness.value = prefetched;
    return;
  }
  loading.value = true;
  error.value = null;
  try {
    const res = await getAccountReadiness(props.accountId, { bypassCache: true });
    if (!unmounted && seq === loadSeq) readiness.value = res;
  } catch (e) {
    if (!unmounted && seq === loadSeq) error.value = e;
  } finally {
    if (!unmounted && seq === loadSeq) loading.value = false;
  }
}

async function refreshReadiness() {
  invalidateApiCache({ path: "/accounts" });
  await load();
  emitApprovalChanged({ source: "account-readiness", accountId: props.accountId });
}

watch(() => [props.accountId, props.accountEnabled], () => { load(); }, { immediate: true });
defineExpose({
  reload: load,
  openDoctor: () => { doctorOpen.value = true; },
});
</script>

<style scoped>
.status-strip {
  border-radius: 16px;
  padding: 14px 16px;
  display: flex;
  flex-direction: column;
  gap: 8px;
}
.status-strip__row { display: flex; justify-content: space-between; align-items: center; gap: 8px 12px; flex-wrap: wrap; }
.status-strip__left { display: flex; align-items: center; gap: 8px; flex-wrap: wrap; min-width: 0; flex: 1 1 240px; }
.status-strip__badge { display: inline-flex; align-items: center; gap: 5px; padding: 3px 9px; border-radius: 999px; font-size: 12px; font-weight: 700; flex-shrink: 0; background: var(--el-fill-color); color: var(--el-text-color-regular); }
.status-strip__badge.is-success { background: var(--el-color-success-light-9); color: var(--el-color-success-dark-2); }
.status-strip__badge.is-warning { background: var(--el-color-warning-light-9); color: var(--el-color-warning-dark-2); }
.status-strip__badge.is-info { background: var(--el-color-primary-light-9); color: var(--el-color-primary); }
.status-strip__dot { width: 6px; height: 6px; border-radius: 50%; background: currentColor; }
.status-strip__note { font-size: 12px; color: var(--text-secondary); }
.status-strip__steps { display: inline-flex; align-items: center; flex-wrap: wrap; gap: 6px; }
.status-strip__pill { display: inline-flex; align-items: center; gap: 5px; padding: 2px 8px; border-radius: 999px; font-size: 11.5px; font-weight: 560; border: 1px solid var(--border); background: var(--surface-subtle); color: var(--text-secondary); }
.status-strip__pill--btn { cursor: pointer; font-family: inherit; transition: transform 0.12s ease, border-color 0.15s ease; }
.status-strip__pill--btn:hover { border-color: var(--el-color-primary-light-5); }
.status-strip__matrix-actions { display: flex; align-items: center; gap: 8px; flex-wrap: wrap; margin-top: 2px; }
.status-strip__pill-dot { width: 6px; height: 6px; border-radius: 50%; background: var(--text-muted); }
.status-strip__pill.is-ok { color: var(--el-color-success-dark-2); border-color: var(--el-color-success-light-5); background: var(--el-color-success-light-9); }
.status-strip__pill.is-ok .status-strip__pill-dot { background: var(--el-color-success); }
.status-strip__pill.is-warn { color: var(--el-color-warning-dark-2); border-color: var(--el-color-warning-light-5); background: var(--el-color-warning-light-9); }
.status-strip__pill.is-warn .status-strip__pill-dot { background: var(--el-color-warning); }
.status-strip__pill.is-danger { color: var(--el-color-danger-dark-2); border-color: var(--el-color-danger-light-5); background: var(--el-color-danger-light-9); }
.status-strip__pill.is-danger .status-strip__pill-dot { background: var(--el-color-danger); }
.status-strip__pill.is-info { color: var(--el-color-primary-dark-2); border-color: var(--el-color-primary-light-5); background: var(--el-color-primary-light-9); }
.status-strip__pill.is-info .status-strip__pill-dot { background: var(--el-color-primary); }
.status-strip__matrix { display: grid; grid-template-columns: repeat(auto-fit, minmax(210px, 1fr)); gap: 8px; padding-top: 8px; border-top: 1px dashed var(--border); }
.status-strip__matrix-item { border-radius: 10px; padding: 10px 12px; display: flex; flex-direction: column; gap: 4px; }
.status-strip__matrix-item.is-ok { border-color: var(--el-color-success-light-5); background: var(--el-color-success-light-9); }
.status-strip__matrix-item.is-ok .status-strip__pill-dot { background: var(--el-color-success); }
.status-strip__matrix-item.is-warn { border-color: var(--el-color-warning-light-5); background: var(--el-color-warning-light-9); }
.status-strip__matrix-item.is-warn .status-strip__pill-dot { background: var(--el-color-warning); }
.status-strip__matrix-item.is-danger { border-color: var(--el-color-danger-light-5); background: var(--el-color-danger-light-9); }
.status-strip__matrix-item.is-danger .status-strip__pill-dot { background: var(--el-color-danger); }
.status-strip__matrix-item.is-info { border-color: var(--el-color-primary-light-5); background: var(--el-color-primary-light-9); }
.status-strip__matrix-item.is-info .status-strip__pill-dot { background: var(--el-color-primary); }
.status-strip__matrix-head { display: flex; align-items: center; gap: 6px; font-size: 12px; }
.status-strip__matrix-state { margin-left: auto; font-size: 11px; color: var(--text-secondary); }
.status-strip__matrix-hint { margin: 0; font-size: 11.5px; line-height: 1.4; color: var(--text-secondary); }
.status-strip__actions { display: flex; align-items: center; gap: 6px; flex-wrap: wrap; }
</style>
