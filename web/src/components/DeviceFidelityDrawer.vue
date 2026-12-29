<template>
  <el-drawer
    :model-value="modelValue"
    :title="t('accountsSec.devices.drawerTitle', {}, '托管设备与六层可信度证据诊断')"
    size="min(860px, 94vw)"
    class="device-fidelity-drawer lg-drawer-surface lg-tier-3 lg-crystal-panel"
    destroy-on-close
    append-to-body
    @update:model-value="$emit('update:modelValue', $event)"
  >
    <div class="doctor-drawer lg-motion-enter lg-tabular lg-tabular-nums">
      <div class="doctor-drawer__toolbar">
        <span class="field-help">
          {{ t("accountsSec.devices.drawerSubtitle", {}, "逐层核验本账号绑定的虚拟设备身份、路由画像与各业务通道可用状态。") }}
        </span>
        <div class="doctor-drawer__toolbar-actions">
          <el-button size="small" plain @click="goToTrustedDevices()">{{ tt("受信设备台 ↗", "Trusted Devices ↗") }}</el-button>
          <el-button size="small" plain @click="goToAccountDetail()">{{ tt("主号详情 ↗", "Account Details ↗") }}</el-button>
          <el-button size="small" plain @click="goToApprovals()">{{ tt("待办验证 ↗", "Verifications ↗") }}</el-button>
          <el-button size="small" plain class="lg-motion-press" :loading="loading" @click="loadDoctor">{{ tt("刷新诊断", "Refresh") }}</el-button>
        </div>
      </div>

      <RequestAlert v-if="error" :error="error" closable @close="error = null" />
      <el-skeleton v-if="loading && !doctor" :rows="6" animated />

      <template v-else-if="doctor">
        <section class="doctor-card lg-crystal-subrow">
          <div class="doctor-card__head">
            <div>
              <strong>{{ doctor.device.modelLabel || doctor.device.deviceName || tt("托管虚拟 Mac 设备", "Managed Virtual Mac") }}</strong>
              <span v-if="normalizedDoctorOs" class="field-help" style="margin-left: 8px">
                {{ normalizedDoctorOs }}{{ doctor.device.osBuild ? ` (${doctor.device.osBuild})` : "" }}
              </span>
            </div>
            <div class="doctor-card__badges">
              <el-tag v-if="doctor.device.generationNo > 0" size="small" type="primary" effect="plain">
                {{ tt("第 {gen} 代 · v{ver}", "Gen {gen} · v{ver}", { gen: doctor.device.generationNo, ver: doctor.device.identityVersion }) }}
              </el-tag>
              <el-tag :type="doctor.device.identityFrozen ? 'success' : 'info'" size="small" effect="plain">
                {{ doctor.device.identityFrozen ? tt("身份已锁定保护", "Identity Locked") : tt("待首次绑定", "Pending Bind") }}
              </el-tag>
              <el-tag :type="doctor.route.personaConsistent ? 'success' : 'warning'" size="small" effect="plain">
                {{ doctor.route.personaConsistent ? tt("跨通道画像一致", "Profile Aligned") : tt("存在画像差异", "Profile Drift") }}
              </el-tag>
            </div>
          </div>

          <dl class="doctor-kv-grid">
            <div>
              <dt>{{ tt("设备名称 / 脱敏序列号", "Device Name / Serial") }}</dt>
              <dd>{{ doctor.device.deviceName || "-" }} · <code>{{ doctor.device.maskedSerial || tt("已脱敏", "Masked") }}</code></dd>
            </div>
            <div>
              <dt>{{ tt("服务区域与分区", "Service Region & Partition") }}</dt>
              <dd>
                {{ doctor.route.accountRegion || tt("自动", "Auto") }}
                <template v-if="doctor.route.servicePartition"> · {{ tt("分区 {p}", "Partition {p}", { p: doctor.route.servicePartition }) }}</template>
              </dd>
            </div>
            <div>
              <dt>{{ tt("语言 / 时区", "Locale / Timezone") }}</dt>
              <dd>{{ doctor.route.language || "-" }} · {{ doctor.route.timezone || "-" }}</dd>
            </div>
            <div>
              <dt>{{ tt("网络出口", "Network Egress") }}</dt>
              <dd>
                <el-tag :type="doctor.route.proxyIsolated ? 'success' : 'info'" size="small" effect="plain">
                  {{ doctor.route.proxyIsolated ? tt("独立代理 ({egress})", "Dedicated Proxy ({egress})", { egress: humanizeEgressKey(doctor.route.egressKey) }) : tt("默认直连出口", "Default Host Egress") }}
                </el-tag>
              </dd>
            </div>
          </dl>

          <div v-if="doctor.route.conflicts.length > 0" class="doctor-conflict-box">
            <el-alert
              type="warning"
              :closable="false"
              show-icon
              :title="routeConflictSummary"
            />
            <div class="doctor-layer__actions">
              <el-button size="small" type="warning" plain @click="goToAccountEdit()">
                {{ tt("前往账号设置对齐代理与区域 ↗", "Align Proxy & Region in Settings ↗") }}
              </el-button>
            </div>
          </div>

          <div v-if="doctor.advisories && doctor.advisories.length > 0" class="doctor-conflict-box">
            <el-alert
              v-for="(item, idx) in doctor.advisories"
              :key="'adv-' + idx"
              type="info"
              :closable="false"
              show-icon
              :title="item"
            />
          </div>
        </section>

        <section class="doctor-card lg-crystal-subrow">
          <div class="doctor-card__head">
            <strong>{{ tt("快捷准备与恢复", "Quick Prepare & Recovery") }}</strong>
            <span class="field-help">{{ tt("按业务目标编排恢复，不触发任何自动扣费。", "Runs targeted recovery without billing actions.") }}</span>
          </div>
          <div class="doctor-goal-grid">
            <el-button
              v-for="goal in displayGoals"
              :key="goal.key"
              size="small"
              class="lg-motion-press"
              :type="goal.primary ? 'primary' : 'default'"
              plain
              :loading="runningGoalKey === goal.key"
              :disabled="Boolean(runningGoalKey)"
              @click="runGoal(goal.key)"
            >
              {{ goal.label }}
            </el-button>
          </div>
        </section>

        <section class="doctor-card lg-crystal-subrow">
          <div class="doctor-card__head">
            <strong>{{ tt("六层设备与服务核验", "6-Layer Device & Channel Verification") }}</strong>
            <span v-if="doctor.checkedAt" class="field-help">
              {{ tt("诊断于 {time}", "Checked {time}", { time: formatTime(doctor.checkedAt, { seconds: true }) }) }}
            </span>
          </div>

          <div class="doctor-layer-list">
            <article
              v-for="(layer, index) in doctor.layers"
              :key="layer.key || index"
              class="doctor-layer lg-crystal-subrow lg-motion-state"
              data-optical-row="1"
              :class="`is-${layerTone(layer.status)}`"
            >
              <div class="doctor-layer__top">
                <div class="doctor-layer__title">
                  <span class="doctor-layer__index">L{{ index + 1 }}</span>
                  <strong>{{ localizeLayerTitle(layer, index) }}</strong>
                </div>
                <el-tag :type="layerTagType(layer.status)" size="small">
                  {{ layerStatusText(layer.status) }}
                </el-tag>
              </div>
              <p class="doctor-layer__evidence">{{ humanizeDoctorText(layer.evidence) }}</p>
              <div v-if="layer.observedAt" class="doctor-layer__meta">
                <span>{{ tt("最近实证：{time}", "Last verified: {time}", { time: formatTime(layer.observedAt, { seconds: true }) }) }}</span>
              </div>
              <p v-if="layer.failureReason" class="doctor-layer__failure">
                {{ tt("异常原因：{reason}", "Issue: {reason}", { reason: humanizeDoctorText(layer.failureReason) }) }}
              </p>
              <div v-if="resolveLayerActions(layer, index).length > 0" class="doctor-layer__actions">
                <el-button
                  v-for="act in resolveLayerActions(layer, index)"
                  :key="act.label"
                  size="small"
                  :type="act.type || 'primary'"
                  plain
                  @click="act.run()"
                >
                  {{ act.label }}
                </el-button>
              </div>
            </article>
          </div>
        </section>

        <section class="doctor-card doctor-summary-note lg-crystal-subrow">
          <strong>{{ tt("判定说明", "Verification Rules") }}</strong>
          <p class="field-help" style="margin: 0">
            {{ tt("L1–L3 核验虚拟设备身份与受信任列表匹配；L4 核验本机 6 位码与弹窗确认；L5–L6 核验各业务通道就绪态并区分凭据过期与网络抖动。", "L1–L3 verify virtual device identity and trusted list match; L4 verifies local 6-digit codes and prompt approvals; L5–L6 check channel readiness and separate auth expiry from transient network errors.") }}
          </p>
        </section>

        <details class="doctor-explainer doctor-advanced-collapse lg-crystal-subrow" data-testid="doctor-advanced-diagnostics">
          <summary>{{ tt("高级诊断（原始状态码与判定表达式）", "Advanced Diagnostics (Raw Status & Formula)") }}</summary>
          <div class="doctor-explainer__body">
            <pre class="doctor-formula">Operational(a) ⇔ Verified(L₁ ∧ L₂ ∧ L₃) ∧ Ready(L₄) ∧ Ready(L₅[target]) ∧ Healthy(L₆)</pre>
            <ul class="doctor-raw-sources">
              <li v-for="(layer, index) in doctor.layers" :key="`diag-${layer.key || index}`">
                <strong>L{{ index + 1 }} {{ localizeLayerTitle(layer, index) }}</strong>
                <span v-if="layer.key"> ({{ tt("键", "Key") }}: <code>{{ layer.key }}</code> · {{ tt("状态", "State") }}: <code>{{ layer.status || "-" }}</code>)</span>
                <template v-if="layer.source"> · {{ tt("来源", "Source") }}: <code>{{ layer.source }}</code></template>
                <div v-if="layer.evidence" class="doctor-raw-line">{{ tt("证据", "Evidence") }}: {{ humanizeDoctorText(layer.evidence) }}</div>
                <div v-if="layer.failureReason" class="doctor-raw-line">{{ tt("错误", "Error") }}: <code>{{ layer.failureReason }}</code></div>
              </li>
            </ul>
          </div>
        </details>
      </template>
    </div>
  </el-drawer>
</template>

<script setup>
import { computed, getCurrentInstance, ref, watch } from "vue";
import { useRoute, useRouter } from "vue-router";
import { ElMessage } from "element-plus";
import * as i18nMod from "../i18n/index.js";
import RequestAlert from "./RequestAlert.vue";
import { formatTime } from "../utils/format.js";
import {
  formatDoctorLayerStatus,
  humanizeDoctorText,
  humanizeEgressKey,
  normalizeAppleOsDisplay,
} from "../utils/deviceDoctorSemantics.js";
import { getAccountDeviceDoctor, triggerAccountGoalAction } from "../api/admin.js";

const _i18n = typeof i18nMod !== "undefined" && typeof i18nMod.useI18n === "function" ? i18nMod.useI18n() : null;
const t = (key, params = {}, fallback = "") =>
  _i18n ? _i18n.t(key, params, fallback) : String(fallback || key).replace(/\{(\w+)\}/g, (_, k) => params[k] ?? "");
const tt = (zh, en, params = {}) =>
  _i18n ? _i18n.tt(zh, en, params) : String(zh || "").replace(/\{(\w+)\}/g, (_, k) => params[k] ?? "");
const isEn = () => Boolean(_i18n?.isEnglish?.value);

const props = defineProps({
  modelValue: { type: Boolean, default: false },
  accountId: { type: [Number, String], required: true },
  csrfToken: { type: String, default: "" },
});

const emit = defineEmits(["update:modelValue", "goal-triggered", "repair-action"]);

const instance = getCurrentInstance();
let router = null;
let route = null;
try {
  router = useRouter();
  route = useRoute();
} catch {
  router = null;
  route = null;
}

const LAYER_TITLE_BY_KEY = {
  identity_stability: ["虚拟设备持久身份", "Persistent Virtual Device Identity"],
  registration: ["受信任设备登记", "Trusted Device Registration"],
  device_match: ["远端设备列表核对", "Remote Trusted List Match"],
  trusted_2fa: ["本机 6 位码与弹窗确认", "Local 6-Digit Code & Prompt Approval"],
  service_readiness: ["核心业务通道就绪", "Core Service Channel Readiness"],
  recovery_resilience: ["会话保活与恢复能力", "Session Keepalive & Recovery"],
};

const GOAL_LABEL_BY_KEY = {
  prepare_hme: ["准备创建邮箱", "Prepare Alias Creation"],
  restore_mail: ["恢复邮件接收", "Restore Mail Reception"],
  prepare_family: ["准备家庭共享", "Prepare Family Sharing"],
  connect_store: ["连接订阅查询", "Connect Subscription Query"],
};

function localizeLayerTitle(layer, index) {
  const key = String(layer?.key || "").toLowerCase();
  const pair = LAYER_TITLE_BY_KEY[key];
  if (pair) return tt(pair[0], pair[1]);
  const raw = String(layer?.label || "").trim();
  if (!raw) return `L${index + 1}`;
  return humanizeDoctorText(raw);
}

const normalizedDoctorOs = computed(() => {
  const dev = doctor.value?.device;
  if (!dev?.osVersion && !dev?.osDisplay) return "";
  const raw = dev.osVersion ? (/^(macOS|iOS|iPadOS)/i.test(String(dev.osVersion)) ? dev.osVersion : `macOS ${dev.osVersion}`) : "";
  return normalizeAppleOsDisplay(raw, dev.osDisplay || "");
});

const routeConflictSummary = computed(() => {
  const conflicts = doctor.value?.route?.conflicts || [];
  const sep = isEn() ? "; " : "；";
  const details = conflicts.map((item) => humanizeDoctorText(item)).join(sep);
  return tt("检测到 {n} 项路由或画像差异：{details}", "{n} route/profile notice(s): {details}", {
    n: conflicts.length,
    details,
  });
});

function hasRepairListener() {
  const vnodeProps = instance?.vnode?.props || {};
  return Boolean(vnodeProps.onRepairAction || vnodeProps["onRepair-action"]);
}

function closeDrawer() {
  emit("update:modelValue", false);
}

function pushRoute(target) {
  closeDrawer();
  if (router?.push) void router.push(target);
}

function goToTrustedDevices(action = "") {
  if (hasRepairListener() && route?.name === "trusted-devices" && action) {
    emit("repair-action", { action });
    return;
  }
  const query = { account: String(props.accountId) };
  if (action) query.action = action;
  pushRoute({ name: "trusted-devices", query });
}

function goToAccountDetail(query = {}) {
  pushRoute({ name: "account-detail", params: { id: props.accountId }, query });
}

function goToAccountEdit(focus = "proxy") {
  if (hasRepairListener() && route?.name === "account-detail" && !focus) {
    emit("repair-action", { action: "edit_account" });
    return;
  }
  pushRoute({ name: "account-edit", params: { id: props.accountId }, query: focus ? { focus } : undefined });
}

function goToApprovals() {
  pushRoute({ name: "approvals", query: { account_id: String(props.accountId) } });
}

function dispatchRepairOrRoute(action) {
  if (hasRepairListener()) {
    emit("repair-action", { action });
    return;
  }
  goToTrustedDevices(action);
}

function resolveLayerActions(layer, index) {
  if (!layer) return [];
  const key = String(layer.key || "").toLowerCase();
  const tone = layerTone(layer.status);
  const missingDevToken = doctor.value?.device?.hasDeviceToken === false;
  if (tone === "ok" && !(missingDevToken && (key === "registration" || key === "device_match"))) {
    return [];
  }
  const actions = [];
  if (key === "identity_stability" || index === 0) {
    actions.push({
      label: tt("前往准备推送证书 ↗", "Provision Push Certificate ↗"),
      type: "primary",
      run: () => goToTrustedDevices(),
    });
  } else if (key === "registration" || key === "device_match" || index === 1 || index === 2) {
    if (missingDevToken) {
      actions.push({
        label: tt("补全设备凭据并重推", "Refresh Device Credentials"),
        type: "warning",
        run: () => dispatchRepairOrRoute("refresh_device_credentials"),
      });
    } else {
      actions.push({
        label: key === "device_match" ? tt("重新登记并同步列表", "Re-register & Sync List") : tt("登记为受信任设备", "Register Trusted Device"),
        type: "primary",
        run: () => dispatchRepairOrRoute("register_device"),
      });
      actions.push({
        label: tt("原生设备登录", "Trusted Device Sign-In"),
        type: "default",
        run: () => dispatchRepairOrRoute("open_native_login"),
      });
    }
  } else if (key === "trusted_2fa" || index === 3) {
    actions.push({
      label: tt("生成本机 6 位码", "Generate Local 6-Digit Code"),
      type: "primary",
      run: () => dispatchRepairOrRoute("generate_code"),
    });
    actions.push({
      label: tt("前往待办验证 ↗", "Verifications ↗"),
      type: "default",
      run: () => goToApprovals(),
    });
  } else if (key === "service_readiness" || index === 4) {
    actions.push({
      label: tt("一键连通全部通道", "Connect All Channels"),
      type: "primary",
      run: () => {
        if (hasRepairListener() && route?.name === "account-detail") {
          emit("repair-action", { action: "connect_all" });
        } else {
          goToAccountDetail({ action: "connect_all" });
        }
      },
    });
  } else if (key === "recovery_resilience" || index === 5) {
    actions.push({
      label: tt("恢复原生凭据", "Restore Device Credentials"),
      type: "warning",
      run: () => dispatchRepairOrRoute(missingDevToken ? "refresh_device_credentials" : "open_native_login"),
    });
  }
  return actions;
}

const loading = ref(false);
const doctorLoadedOnce = ref(false);
const error = ref(null);
const doctor = ref(null);
const runningGoalKey = ref("");
let drawerSessionSeq = 0;
let doctorReqSeq = 0;

const displayGoals = computed(() => {
  if (doctor.value?.goals?.length) {
    return doctor.value.goals.map((g, idx) => {
      const pair = GOAL_LABEL_BY_KEY[g.key];
      return {
        key: g.key,
        label: pair ? tt(pair[0], pair[1]) : humanizeDoctorText(g.label || g.key),
        primary: idx === 0,
      };
    });
  }
  return Object.entries(GOAL_LABEL_BY_KEY).map(([key, pair], idx) => ({
    key,
    label: tt(pair[0], pair[1]),
    primary: idx === 0,
  }));
});

function isLayerInitialLoading(status) {
  const s = String(status || "").trim().toLowerCase();
  return (loading.value && !doctorLoadedOnce.value) || s === "loading" || s === "initializing";
}

function layerTone(status) {
  if (isLayerInitialLoading(status)) return "idle";
  const s = String(status || "").toLowerCase();
  if (["verified", "ready", "pass", "healthy", "authenticated", "ok"].includes(s)) return "ok";
  if (["failed", "error", "revoked", "conflict"].includes(s)) return "danger";
  if (["action_required", "degraded", "warning", "expired"].includes(s)) return "warn";
  return "idle";
}

function layerTagType(status) {
  if (isLayerInitialLoading(status)) return "info";
  const tone = layerTone(status);
  return tone === "ok" ? "success" : tone === "danger" ? "danger" : tone === "warn" ? "warning" : "info";
}

function layerStatusText(status) {
  return formatDoctorLayerStatus(status, isLayerInitialLoading(status));
}

function isCurrentDrawerSession(seq, targetAccountId) {
  return seq === drawerSessionSeq && props.modelValue && props.accountId === targetAccountId;
}

async function loadDoctor() {
  const targetAccountId = props.accountId;
  if (!targetAccountId) return;
  const sessionSeq = drawerSessionSeq;
  const seq = ++doctorReqSeq;
  loading.value = true;
  error.value = null;
  try {
    const res = await getAccountDeviceDoctor(targetAccountId);
    if (seq === doctorReqSeq && isCurrentDrawerSession(sessionSeq, targetAccountId)) {
      doctor.value = res;
      doctorLoadedOnce.value = true;
    }
  } catch (e) {
    if (seq === doctorReqSeq && isCurrentDrawerSession(sessionSeq, targetAccountId)) {
      error.value = e;
      doctorLoadedOnce.value = true;
    }
  } finally {
    if (seq === doctorReqSeq && isCurrentDrawerSession(sessionSeq, targetAccountId)) {
      loading.value = false;
    }
  }
}

async function runGoal(goalKey) {
  const targetAccountId = props.accountId;
  if (!targetAccountId || !goalKey || runningGoalKey.value) return;
  const sessionSeq = drawerSessionSeq;
  runningGoalKey.value = goalKey;
  error.value = null;
  try {
    const res = await triggerAccountGoalAction(targetAccountId, goalKey, {}, props.csrfToken);
    emit("goal-triggered", { goalKey, result: res });
    if (isCurrentDrawerSession(sessionSeq, targetAccountId)) {
      const msg = humanizeDoctorText(res?.message || "");
      if (res?.status === "failed") {
        ElMessage.error(msg || tt("目标恢复未成功", "Recovery goal failed"));
      } else if (res?.status === "action_required" || res?.challenge_id) {
        ElMessage.warning(msg || tt("需要完成一次人工验证", "Manual verification required"));
      } else if (res?.status === "queued" || res?.status === "running") {
        ElMessage.info(msg || tt("恢复任务已加入后台队列", "Recovery task queued"));
      } else {
        ElMessage.success(msg || tt("目标检查与恢复已完成", "Goal check and recovery completed"));
      }
      await loadDoctor();
    }
  } catch (e) {
    if (isCurrentDrawerSession(sessionSeq, targetAccountId)) error.value = e;
  } finally {
    if (isCurrentDrawerSession(sessionSeq, targetAccountId)) runningGoalKey.value = "";
  }
}

watch(
  () => [props.modelValue, props.accountId],
  ([open]) => {
    drawerSessionSeq++;
    doctorReqSeq++;
    runningGoalKey.value = "";
    loading.value = false;
    doctorLoadedOnce.value = false;
    if (open && props.accountId) {
      doctor.value = null;
      void loadDoctor();
    }
  },
  { immediate: true },
);
</script>

<style scoped>
:global(.el-drawer.device-fidelity-drawer) {
  position: absolute;
  right: 0;
  max-width: min(860px, 94vw);
  box-sizing: border-box;
  overflow-x: hidden;
}
:global(.el-drawer.device-fidelity-drawer .el-drawer__header),
:global(.el-drawer.device-fidelity-drawer .el-drawer__body) {
  min-width: 0;
  max-width: 100%;
  box-sizing: border-box;
  overflow-x: hidden;
}
:global(.el-drawer.device-fidelity-drawer .el-drawer__header) {
  flex-wrap: wrap;
  gap: 8px;
}
.doctor-drawer {
  display: flex;
  flex-direction: column;
  gap: 14px;
  min-width: 0;
  max-width: 100%;
  box-sizing: border-box;
  overflow-x: hidden;
  font-variant-numeric: tabular-nums lining-nums;
  -webkit-backdrop-filter: none;
  backdrop-filter: none;
}
.doctor-drawer :deep(.el-button + .el-button) { margin-left: 0; }
.doctor-drawer__toolbar {
  display: flex;
  justify-content: space-between;
  align-items: flex-start;
  gap: 10px;
  flex-wrap: wrap;
  min-width: 0;
  max-width: 100%;
  box-sizing: border-box;
}
.doctor-drawer__toolbar > .field-help { flex: 1 1 280px; min-width: 0; max-width: 100%; }
.doctor-drawer__toolbar-actions,
.doctor-layer__actions {
  display: flex;
  align-items: center;
  gap: 6px;
  flex-wrap: wrap;
  min-width: 0;
  max-width: 100%;
  box-sizing: border-box;
}
.doctor-layer__actions { margin-top: 4px; }
.doctor-conflict-box {
  display: flex;
  flex-direction: column;
  gap: 6px;
  min-width: 0;
  max-width: 100%;
  box-sizing: border-box;
}
.doctor-card {
  border: 1px solid var(--lg-row-border, var(--el-border-color-lighter));
  border-radius: 16px;
  padding: 16px;
  display: flex;
  flex-direction: column;
  gap: 10px;
  min-width: 0;
  max-width: 100%;
  box-sizing: border-box;
  -webkit-backdrop-filter: none;
  backdrop-filter: none;
}
.doctor-card__head {
  display: flex;
  justify-content: space-between;
  align-items: center;
  gap: 8px;
  flex-wrap: wrap;
  min-width: 0;
  max-width: 100%;
  box-sizing: border-box;
}
.doctor-card__badges {
  display: flex;
  gap: 6px;
  flex-wrap: wrap;
  min-width: 0;
  max-width: 100%;
  box-sizing: border-box;
  font-variant-numeric: tabular-nums lining-nums;
}
.doctor-kv-grid {
  display: grid;
  grid-template-columns: repeat(auto-fit, minmax(200px, 1fr));
  gap: 10px;
  margin: 0;
  min-width: 0;
  max-width: 100%;
  box-sizing: border-box;
  font-variant-numeric: tabular-nums lining-nums;
}
.doctor-kv-grid > div { min-width: 0; max-width: 100%; box-sizing: border-box; }
.doctor-kv-grid dt { font-size: 12px; color: var(--lg-text-subtle, var(--el-text-color-secondary)); margin-bottom: 3px; }
.doctor-kv-grid dd { margin: 0; font-size: 13px; color: var(--lg-text-strong, var(--text)); word-break: break-word; }
.doctor-goal-grid {
  display: flex;
  gap: 8px;
  flex-wrap: wrap;
  min-width: 0;
  max-width: 100%;
  box-sizing: border-box;
}
.doctor-goal-grid :deep(.el-button),
.doctor-drawer__toolbar-actions :deep(.el-button),
.doctor-layer__actions :deep(.el-button) {
  max-width: 100%;
  height: auto;
  min-height: 28px;
  white-space: normal;
  line-height: 1.35;
  box-sizing: border-box;
}
.doctor-layer-list { display: flex; flex-direction: column; gap: 8px; min-width: 0; max-width: 100%; box-sizing: border-box; }
.doctor-layer {
  border: 1px solid var(--lg-row-border, var(--el-border-color-extra-light));
  border-left: 3px solid var(--el-border-color);
  border-radius: 12px;
  padding: 10px 12px;
  display: flex;
  flex-direction: column;
  gap: 4px;
  min-width: 0;
  max-width: 100%;
  box-sizing: border-box;
  -webkit-backdrop-filter: none !important;
  backdrop-filter: none !important;
}
.doctor-layer.is-ok { border-left-color: var(--lg-ok-fg, var(--el-color-success)); }
.doctor-layer.is-warn { border-left-color: var(--lg-warn-fg, var(--el-color-warning)); }
.doctor-layer.is-danger { border-left-color: var(--lg-err-fg, var(--el-color-danger)); }
.doctor-layer__top {
  display: flex;
  justify-content: space-between;
  align-items: center;
  gap: 8px;
  flex-wrap: wrap;
  min-width: 0;
  max-width: 100%;
  box-sizing: border-box;
}
.doctor-layer__title { display: flex; align-items: center; gap: 6px; flex-wrap: wrap; min-width: 0; max-width: 100%; }
.doctor-layer__index {
  font-size: 12px;
  line-height: 16px;
  font-weight: 700;
  padding: 2px 7px;
  border-radius: 999px;
  background: var(--lg-info-bg, var(--el-fill-color-light));
  color: var(--lg-info-fg, var(--text));
  font-variant-numeric: tabular-nums lining-nums;
}
.doctor-layer__evidence { margin: 0; font-size: 13px; line-height: 19px; color: var(--lg-text-body, var(--el-text-color-regular)); overflow-wrap: anywhere; }
.doctor-layer__meta {
  display: flex;
  gap: 12px;
  flex-wrap: wrap;
  min-width: 0;
  max-width: 100%;
  font-size: 12px;
  color: var(--lg-text-subtle, var(--el-text-color-secondary));
  font-variant-numeric: tabular-nums lining-nums;
}
.doctor-layer__failure { margin: 2px 0 0; font-size: 12px; color: var(--lg-err-fg, var(--el-color-danger)); overflow-wrap: anywhere; }
.doctor-explainer {
  border: 1px dashed var(--lg-row-border, var(--el-border-color));
  border-radius: 16px;
  padding: 12px 16px;
  font-size: 12px;
  min-width: 0;
  max-width: 100%;
  box-sizing: border-box;
  -webkit-backdrop-filter: none;
  backdrop-filter: none;
}
.doctor-explainer summary { cursor: pointer; font-weight: 600; color: var(--lg-text-strong, var(--text)); }
.doctor-explainer__body { margin-top: 8px; min-width: 0; max-width: 100%; color: var(--lg-text-body, var(--el-text-color-regular)); }
.doctor-formula {
  margin: 0 0 8px;
  padding: 8px 10px;
  border-radius: 10px;
  background: var(--surface-subtle);
  border: 1px solid var(--lg-row-border);
  min-width: 0;
  max-width: 100%;
  box-sizing: border-box;
  white-space: pre-wrap;
  overflow-wrap: anywhere;
  overflow-x: auto;
  font-size: 12px;
  line-height: 18px;
  font-family: ui-monospace, SFMono-Regular, Menlo, monospace;
}
.doctor-explainer__body ul { margin: 0; padding-left: 18px; display: flex; flex-direction: column; gap: 6px; }
.doctor-raw-line { margin-top: 2px; color: var(--lg-text-subtle, var(--el-text-color-secondary)); overflow-wrap: anywhere; }
:global(html body .el-drawer.device-fidelity-drawer::before) { z-index: 1 !important; pointer-events: none !important; }
:global(html body .el-drawer.device-fidelity-drawer .el-drawer__header) {
  position: relative; z-index: 4; isolation: isolate; margin-bottom: 0;
  background: transparent !important; border-bottom: 1px solid var(--border);
}
:global(html body .el-drawer.device-fidelity-drawer .el-drawer__body) {
  position: relative; z-index: 4; isolation: isolate; background: transparent !important;
}
</style>
