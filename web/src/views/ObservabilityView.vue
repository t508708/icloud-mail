<template>
  <section class="page-stack observability-view" aria-labelledby="observability-page-title">
    <div class="observability-ambient" aria-hidden="true" />
    <SectionHeader id="observability-page-title" class="lg-crystal-bar lg-conic-rim" :title="t('obsSec.title')" :description="t('obsSec.subtitle')">
      <template #actions>
        <el-button v-if="versionVisible" plain @click="openDialog">
          {{ t("systemVersion.shortTitle") }}
        </el-button>
        <el-button :icon="Refresh" type="primary" plain :loading="loading" :title="loading ? tt('正在采集观测状态…', 'Collecting diagnostics…') : tt('重新采集观测指标', 'Refresh diagnostics')" @click="loadAll({ reloadSubPanels: true })">
          {{ loading ? tt("刷新中…", "Refreshing…") : tt("刷新诊断", "Refresh") }}
        </el-button>
      </template>
    </SectionHeader>

    <RequestAlert v-if="error" :error="error" closable @close="error = null" />
    <el-alert v-if="staleSectionsSummary" :title="staleSectionsSummary" type="warning" show-icon :closable="false" />

    <div class="observability-view__kpis lg-crystal-tray lg-tabular">
      <div class="observability-view__kpi lg-crystal-card lg-conic-rim lg-surface">
        <span class="field-help">{{ tt("系统自检状态", "Self-Check Status") }}</span>
        <el-tag class="obs-status-tag" :type="selfCheckDisplayTag" size="large" disable-transitions>{{ selfCheckDisplayLabel }}</el-tag>
      </div>
      <div class="observability-view__kpi lg-crystal-card lg-conic-rim lg-surface">
        <span class="field-help">{{ tt("推送在线 / 临期", "APS Online / Expiring") }}</span>
        <strong>{{ formatMetricsPair(metrics?.aps?.connected, metrics?.aps?.expiring_soon) }}</strong>
        <el-button v-if="(Number(metrics?.aps?.expiring_soon) || 0) > 0" link type="warning" size="small" @click="router.push({ name: 'devices', query: { filter: 'expiring' } })">{{ tt("临期设备 ↗", "Expiring Devices ↗") }}</el-button>
        <el-button v-else-if="canGlobalView" link type="primary" size="small" @click="router.push({ name: 'devices' })">{{ tt("受信设备台 ↗", "Trusted Devices ↗") }}</el-button>
      </div>
      <div class="observability-view__kpi lg-crystal-card lg-conic-rim lg-surface">
        <span class="field-help">{{ tt("健康节点 / 节点数", "Healthy / Total Nodes") }}</span>
        <strong>{{ canGlobalView ? `${healthySidecarCount} / ${sidecarNodes.length}` : noGlobalViewText }}</strong>
      </div>
      <div class="observability-view__kpi lg-crystal-card lg-conic-rim lg-surface">
        <span class="field-help">{{ tt("出口熔断 / 待核订单", "Open Breakers / Pending") }}</span>
        <strong>{{ formatMetricsPair(metrics?.egress_open_circuits, metrics?.purchases_unknown) }}</strong>
        <el-button v-if="(Number(metrics?.egress_open_circuits) || 0) > 0" link type="danger" size="small" @click="handleTabChange('egress'); activeTab = 'egress'">{{ tt("定位熔断出口 ↗", "Inspect Breakers ↗") }}</el-button>
      </div>
    </div>

    <div class="observability-shortcuts lg-crystal-tray" :aria-label="tt('关联工作台快捷入口', 'Related workspace shortcuts')">
      <div class="observability-shortcut lg-crystal-card lg-conic-rim">
        <div>
          <strong>{{ tt("待归属邮件", "Unattributed Mail") }}</strong>
          <p v-if="canGlobalView" class="field-help">{{ tt("待分拣：", "Pending: ") }}<b class="lg-tabular">{{ formatMetricsSingle(metrics?.unattributed_pending) }}</b></p>
          <p v-else class="field-help obs-permission-note">{{ tt("无全局查看权限，可前往收件台查看授权邮件。", "Scoped view only; open Inbox for authorized mail.") }}</p>
        </div>
        <el-button size="small" plain @click="router.push({ name: 'inbox', query: { tab: 'unattributed' } })">{{ tt("收件工作台 ↗", "Open Inbox ↗") }}</el-button>
      </div>
      <div class="observability-shortcut lg-crystal-card lg-conic-rim">
        <div>
          <strong>{{ tt("信封密钥环", "Envelope Keyring") }}</strong>
          <p v-if="canManageKeys" class="field-help">{{ tt("活跃密钥：", "Active key: ") }}<code class="key-id-token">{{ formatKeyringIdLabel(keyRotation?.active_key_id) }}</code> · {{ keyRotation?.v2_write_enabled ? tt("信封加密已启用", "Envelope encryption active") : tt("兼容加密模式", "Compatibility encryption mode") }}</p>
          <p v-else class="field-help obs-permission-note">{{ tt("当前角色无此项密钥管理权限。", "Visible to key-management roles only.") }}</p>
        </div>
        <el-button size="small" plain :disabled="!canManageKeys" @click="router.push({ name: 'security', query: { tab: 'keyring' } })">{{ tt("密钥环设置 ↗", "Keyring ↗") }}</el-button>
      </div>
      <div class="observability-shortcut lg-crystal-card lg-conic-rim">
        <div>
          <strong>{{ tt("待办验证队列", "Verification Queue") }}</strong>
          <p v-if="canGlobalView" class="field-help">{{ tt("待处理：", "Pending: ") }}<b class="lg-tabular">{{ formatMetricsSingle(totalPendingChallenges) }}</b></p>
          <p v-else class="field-help obs-permission-note">{{ tt("前往待办验证处理已授权主号请求。", "Open Verifications for authorized accounts.") }}</p>
        </div>
        <el-button size="small" plain @click="router.push({ name: 'approvals' })">{{ tt("待办验证 ↗", "Verifications ↗") }}</el-button>
      </div>
    </div>

    <SlaSelfHealPanel v-if="canViewSla" ref="slaPanelRef" />
    <section v-else class="ops-card obs-restricted-card lg-crystal-panel lg-conic-rim lg-surface" role="status">
      <h3>{{ t("obsSec.slaTitle") }}</h3>
      <p class="obs-permission-note">{{ tt("当前角色无查看权限，已跳过 SLA 与自愈遥测采集。", "Insufficient permissions to view SLA and self-healing telemetry.") }}</p>
    </section>

    <el-tabs v-model="activeTab" @tab-change="handleTabChange">
      <el-tab-pane :label="tt('服务自检与节点', 'Self-Check & Nodes')" name="infra">
        <section v-if="!canGlobalView" class="ops-card obs-restricted-card lg-crystal-panel lg-conic-rim lg-surface" role="status">
          <h3>{{ tt("服务自检与节点", "Self-Check & Nodes") }}</h3>
          <p class="obs-permission-note">{{ tt("当前角色无此项全局查看权限，已跳过基础设施与节点池采集。", "Global view permission required for infrastructure and node checks.") }}</p>
        </section>
        <div v-else class="page-stack lg-crystal-tray">
          <section class="ops-card lg-crystal-panel lg-conic-rim lg-surface">
            <div class="obs-card-head">
              <h3>{{ tt("基础设施健康检查", "Infrastructure Health Checks") }}</h3>
              <p v-if="isNarrowObsViewport && localChecks.length > 0" class="obs-swipe-hint">{{ tt("↔ 左右滑动可查看全部列", "↔ Swipe horizontally for all columns") }}</p>
            </div>
            <div class="obs-table-scroll">
              <el-table :data="localChecks" size="small" border style="width: 100%">
                <el-table-column :label="tt('检查项', 'Component')" :width="isNarrowObsViewport ? 138 : undefined" :min-width="isNarrowObsViewport ? 132 : 168" :fixed="isNarrowObsViewport ? 'left' : false"><template #default="{ row }"><span class="obs-col-name">{{ checkNameLabel(row.name, row) }}</span></template></el-table-column>
                <el-table-column :label="tt('状态', 'Status')" width="114"><template #default="{ row }"><el-tag class="obs-status-tag" :type="healthTag(resolveEffectiveCheckStatus(row))" size="small" disable-transitions>{{ healthLabel(resolveEffectiveCheckStatus(row)) }}</el-tag></template></el-table-column>
                <el-table-column :label="tt('诊断摘要', 'Summary')" min-width="268">
                  <template #default="{ row }">
                    <div class="obs-check-detail">
                      <span v-if="formatObsAccountLabel(row)" class="obs-check-account"><strong>{{ formatObsAccountLabel(row) }}</strong><small v-if="resolveObsAccountEmail(row) && Number(row.account_id) > 0" class="obs-check-account__id">#{{ row.account_id }}</small></span>
                      <span>{{ formatObsCheckDetail(row) }}</span>
                    </div>
                  </template>
                </el-table-column>
                <el-table-column :label="tt('操作', 'Action')" min-width="165" align="right">
                  <template #default="{ row }">
                    <el-button v-if="resolveCheckAction(row)" class="obs-action-link" link :type="isCheckAbnormal(resolveEffectiveCheckStatus(row)) ? 'warning' : 'primary'" size="small" @click="router.push(resolveCheckAction(row).to)">{{ localizeActionLabel(resolveCheckAction(row).label) }}</el-button>
                    <span v-else class="obs-permission-note">-</span>
                  </template>
                </el-table-column>
              </el-table>
            </div>
          </section>

          <section v-if="appleRecentChecks.length > 0" class="ops-card lg-crystal-panel lg-conic-rim lg-surface">
            <div class="obs-card-head">
              <h3>{{ tt("Apple 协议能力状态", "Apple Protocol Capabilities") }}</h3>
              <p v-if="isNarrowObsViewport && appleRecentChecks.length > 0" class="obs-swipe-hint">{{ tt("↔ 左右滑动可查看全部列", "↔ Swipe horizontally for all columns") }}</p>
            </div>
            <div class="obs-table-scroll">
              <el-table :data="appleRecentChecks" size="small" border style="width: 100%">
                <el-table-column :label="tt('能力项', 'Capability')" :width="isNarrowObsViewport ? 140 : undefined" :min-width="isNarrowObsViewport ? 134 : 172" :fixed="isNarrowObsViewport ? 'left' : false"><template #default="{ row }"><span class="obs-col-name">{{ checkNameLabel(row.name, row) }}</span></template></el-table-column>
                <el-table-column :label="tt('状态', 'Status')" width="114"><template #default="{ row }"><el-tag class="obs-status-tag" :type="healthTag(resolveEffectiveCheckStatus(row))" size="small" disable-transitions>{{ healthLabel(resolveEffectiveCheckStatus(row)) }}</el-tag></template></el-table-column>
                <el-table-column :label="tt('状态摘要', 'Summary')" min-width="276">
                  <template #default="{ row }">
                    <div class="obs-check-detail">
                      <span v-if="formatObsAccountLabel(row)" class="obs-check-account"><strong>{{ formatObsAccountLabel(row) }}</strong><small v-if="resolveObsAccountEmail(row) && Number(row.account_id) > 0" class="obs-check-account__id">#{{ row.account_id }}</small></span>
                      <span>{{ formatObsCheckDetail(row) }}</span>
                    </div>
                  </template>
                </el-table-column>
                <el-table-column :label="tt('操作', 'Action')" min-width="175" align="right">
                  <template #default="{ row }">
                    <el-button v-if="resolveCheckAction(row)" class="obs-action-link" link :type="isCheckAbnormal(resolveEffectiveCheckStatus(row)) ? 'warning' : 'primary'" size="small" @click="router.push(resolveCheckAction(row).to)">{{ localizeActionLabel(resolveCheckAction(row).label) }}</el-button>
                    <span v-else class="obs-permission-note">-</span>
                  </template>
                </el-table-column>
              </el-table>
            </div>
          </section>

          <section class="ops-card lg-crystal-panel lg-conic-rim lg-surface">
            <div class="obs-card-head">
              <h3>{{ tt("虚拟设备执行节点池", "Virtual Device Sidecar Nodes") }}</h3>
              <p v-if="isNarrowObsViewport && sidecarNodes.length > 0" class="obs-swipe-hint">{{ tt("↔ 左右滑动可查看全部列", "↔ Swipe horizontally for all columns") }}</p>
            </div>
            <div class="obs-table-scroll">
              <el-table :data="sidecarNodes" size="small" border style="width: 100%">
                <el-table-column :label="tt('节点', 'Node')" :width="isNarrowObsViewport ? 132 : undefined" :min-width="isNarrowObsViewport ? 126 : 164" :fixed="isNarrowObsViewport ? 'left' : false"><template #default="{ row }"><span class="obs-col-name">{{ formatSidecarNodeLabel(row.node) }}</span></template></el-table-column>
                <el-table-column :label="tt('状态', 'Health')" width="96"><template #default="{ row }"><el-tag class="obs-status-tag" :type="row.healthy ? 'success' : 'danger'" size="small" disable-transitions>{{ row.healthy ? tt("正常", "Healthy") : tt("异常", "Error") }}</el-tag></template></el-table-column>
                <el-table-column :label="tt('活跃 / 上限', 'Active / Max')" min-width="152"><template #default="{ row }">{{ row.adi_workers_active ?? 0 }} / {{ row.adi_workers_max ?? 0 }}</template></el-table-column>
                <el-table-column :label="tt('内存占用', 'Memory')" min-width="115"><template #default="{ row }">{{ formatBytes(row.adi_workers_rss_bytes || 0) }}</template></el-table-column>
                <el-table-column :label="tt('启动 / 回收 / 超时', 'Starts / Evicts / Timeouts')" min-width="175"><template #default="{ row }">{{ row.starts_total ?? 0 }} / {{ row.evictions_total ?? 0 }} / {{ row.timeouts_total ?? 0 }}</template></el-table-column>
              </el-table>
            </div>
            <details class="advanced-collapse lg-crystal-subrow">
              <summary>{{ tt("高级诊断（节点原始键与字段）", "Advanced Diagnostics (Raw Keys & Fields)") }}</summary>
              <p class="field-help" style="margin: 6px 0 0">{{ tt("节点键：", "Node keys: ") }}<code v-if="sidecarNodes.length">{{ sidecarNodes.map((n) => n.node).join(", ") }}</code><code v-else>-</code> · <code>device-sidecar</code> · <code>adi_workers_active / adi_workers_max</code> · <code>adi_workers_rss_bytes</code></p>
            </details>
          </section>
        </div>
      </el-tab-pane>

      <el-tab-pane :label="egressTabLabel" name="egress">
        <EgressBreakerTablePanel
          :items="egressList"
          :frozen-accounts="frozenAccounts"
          :restricted="!canGlobalView"
          :can-manage-account="canManageAccount"
          :resetting-key="resettingKey"
          :resetting-all="resettingAll"
          :unfreezing-id="unfreezingAccountId"
          @inspect-accounts="handleInspectEgressAccounts"
          @reset-breaker="handleResetBreaker"
          @reset-all="handleResetAllBreakers"
          @unfreeze-account="handleUnfreezeAccount"
        />
      </el-tab-pane>
      <el-tab-pane v-if="canViewPacing" :label="t('obsSec.tabPacing')" name="pacing"><AdaptivePacingPanel ref="pacingPanelRef" /></el-tab-pane>
      <el-tab-pane v-if="canGlobalView" :label="t('obsSec.tabGovernance')" name="governance"><ResourceGovernancePanel ref="governancePanelRef" /></el-tab-pane>
    </el-tabs>
  </section>
</template>

<script setup>
import { Refresh } from "@element-plus/icons-vue";
import { ElMessage } from "element-plus";
import { computed, onActivated, onBeforeUnmount, onDeactivated, onMounted, reactive, ref, shallowRef, watch } from "vue";
import { onSwrRevalidate } from "../api/client.js";
import { useRoute, useRouter } from "vue-router";

import {
  getAntiBanOverview,
  getKeyRotationStatus,
  getSystemMetrics,
  getSystemSelfCheck,
  listEgressHealth,
  resetEgressHealth,
  unfreezeAccountRisk,
} from "../api/admin.js";
import RequestAlert from "../components/RequestAlert.vue";
import ResourceGovernancePanel from "../components/ResourceGovernancePanel.vue";
import SectionHeader from "../components/SectionHeader.vue";
import AdaptivePacingPanel from "../components/observability/AdaptivePacingPanel.vue";
import EgressBreakerTablePanel from "../components/observability/EgressBreakerTablePanel.vue";
import SlaSelfHealPanel from "../components/observability/SlaSelfHealPanel.vue";
import { useSystemVersion } from "../composables/useSystemVersion.js";
import { useI18n as _useI18n } from "../i18n/index.js";
import { useAuth } from "../stores/auth.js";
import { createLatestRequestGate } from "../utils/asyncState.js";
import { useApprovalViewAutoRefresh } from "../composables/useApprovalRealtimeSync.js";
import { isBusinessOrDisabledStandbySelfCheck } from "../composables/useLiquidMotion.js";
import { resolveObservabilityCheckAction } from "../utils/capabilityNavigation.js";

globalThis.defineOptions ??= () => {};
defineOptions({ name: "ObservabilityView" });

const _i18n = typeof _useI18n === "function" ? _useI18n() : null;
const t = _i18n ? _i18n.t : (k) => k;
const tt = _i18n ? _i18n.tt : (zh) => zh;
const isEnglish = _i18n ? _i18n.isEnglish : { value: false };

const auth = useAuth();
const { visible: versionVisible, openDialog } = useSystemVersion();
const route = useRoute();
const router = useRouter();

function hasGlobalObsPermission(authStore, permission) {
  if (!authStore || typeof authStore.can !== "function") return false;
  if (!authStore.can(permission)) return false;
  if (typeof authStore.canAccount === "function") return Boolean(authStore.canAccount(0, permission));
  return true;
}

const canGlobalView = computed(() => hasGlobalObsPermission(auth, "view"));
const canViewPacing = computed(() =>
  typeof auth?.canAnyAccount === "function" ? Boolean(auth.canAnyAccount("view")) : hasGlobalObsPermission(auth, "view"),
);
const canManageKeys = computed(() => hasGlobalObsPermission(auth, "manage_keys"));
const canManageAccount = computed(() => hasGlobalObsPermission(auth, "manage_account"));
const canViewSla = computed(() => {
  if (!auth || typeof auth.can !== "function") return false;
  return Boolean(auth.can("view") || auth.canAnyAccount?.("view"));
});
const noGlobalViewText = computed(() => tt("无全局查看权限", "Scoped Only"));

function resolveObsTab(rawTab) {
  if (rawTab === "egress") return "egress";
  if (rawTab === "pacing" && canViewPacing.value) return "pacing";
  if (rawTab === "governance" && canGlobalView.value) return "governance";
  return "infra";
}

const activeTab = ref(resolveObsTab(route.query?.tab));
const slaPanelRef = ref(null), pacingPanelRef = ref(null), governancePanelRef = ref(null);
const loading = ref(false), error = ref(null), metrics = shallowRef(null), selfCheck = shallowRef(null);
const egressList = shallowRef([]), frozenAccounts = shallowRef([]), keyRotation = shallowRef(null), loadGate = createLatestRequestGate();
const resettingKey = ref(""), resettingAll = ref(false), unfreezingAccountId = ref(0);
const egressTabLabel = computed(() => {
  const base = tt("出口熔断", "Egress Breakers");
  const openCount = egressList.value.filter((item) => item?.state && item.state !== "closed").length;
  const total = openCount + frozenAccounts.value.length;
  return total > 0 ? `${base} (${total})` : base;
});
let isAlive = true, loadAbortCtrl = null;
function isAbortError(err) { return err?.name === "AbortError" || err?.code === "ERR_CANCELED"; }

const sectionState = reactive(Object.fromEntries(
  ["metrics", "selfCheck", "egress", "keyRotation"].map((key) =>
    [key, { key, loaded: false, stale: false, restricted: false, error: null }]),
));

function sectionLabel(key) {
  return {
    metrics: tt("核心指标", "Metrics"), selfCheck: tt("基础自检", "Self-Check"),
    egress: tt("出口熔断", "Egress Breakers"), keyRotation: tt("密钥环快照", "Keyring Snapshot"),
  }[key] || key;
}

function handleTabChange(nextTab) {
  const normalized = resolveObsTab(nextTab), query = { ...route.query };
  if (normalized === "infra") delete query.tab; else query.tab = normalized;
  void router.replace({ name: "observability", query });
}

function handleInspectEgressAccounts(row) {
  void router.push({ name: "accounts", query: row?.state && row.state !== "closed" ? { health: "throttled" } : undefined });
}

function mergeEgressSnapshots(primary, extra) {
  const out = [];
  const seen = new Set();
  for (const list of [primary, extra]) {
    if (!Array.isArray(list)) continue;
    for (const item of list) {
      if (!item || typeof item !== "object") continue;
      const key = String(item.fingerprint || item.egress_key || "").trim();
      if (key && seen.has(key)) continue;
      if (key) seen.add(key);
      out.push(item);
    }
  }
  return out;
}

async function handleResetBreaker(row) {
  const key = String(row?.fingerprint || row?.egress_key || "").trim();
  if (!key || resettingKey.value) return;
  resettingKey.value = key;
  try {
    const res = await resetEgressHealth({ fingerprint: String(row?.fingerprint || key), all: false }, auth.state.csrfToken);
    ElMessage.success(t("obsSec.egressResetSuccess", { n: Number(res?.reset_count ?? 1) }));
    await loadAll({ reloadSubPanels: false });
  } catch (e) {
    error.value = e;
  } finally {
    resettingKey.value = "";
  }
}

async function handleResetAllBreakers() {
  if (resettingAll.value) return;
  resettingAll.value = true;
  try {
    const res = await resetEgressHealth({ all: true }, auth.state.csrfToken);
    ElMessage.success(t("obsSec.egressResetSuccess", { n: Number(res?.reset_count ?? 0) }));
    await loadAll({ reloadSubPanels: false });
  } catch (e) {
    error.value = e;
  } finally {
    resettingAll.value = false;
  }
}

async function handleUnfreezeAccount(row) {
  const accountId = Number(row?.account_id || 0);
  if (!accountId || unfreezingAccountId.value) return;
  unfreezingAccountId.value = accountId;
  try {
    await unfreezeAccountRisk(accountId, auth.state.csrfToken);
    ElMessage.success(t("obsSec.frozenUnfreezeSuccess", { account: row?.email || `#${accountId}` }));
    await loadAll({ reloadSubPanels: false });
  } catch (e) {
    error.value = e;
  } finally {
    unfreezingAccountId.value = 0;
  }
}

watch(() => route.query?.tab, (nextTab) => { activeTab.value = resolveObsTab(nextTab); });

const staleSectionsSummary = computed(() => {
  const staleLabels = Object.values(sectionState).filter((entry) => entry.stale).map((entry) => sectionLabel(entry.key));
  if (staleLabels.length === 0) return "";
  return isEnglish.value
    ? `Failed to refresh (${staleLabels.join(", ")}); showing last successful snapshot.`
    : `部分最新数据读取失败（${staleLabels.join("、")}），当前保留上次快照。`;
});

const selfCheckEffectiveOverall = computed(() => {
  const rawOverall = String(selfCheck.value?.overall_status || "healthy").trim().toLowerCase();
  if (["unhealthy", "error", "fail"].includes(rawOverall)) return rawOverall;
  const posture = String(selfCheck.value?.posture_level || "").trim().toLowerCase();
  const slaWarn = Boolean(selfCheck.value?.sla_warning) || String(selfCheck.value?.sla_24h?.status || "").trim().toLowerCase() === "warning";
  if (posture === "degraded" || slaWarn) return "degraded";
  const businessOrDisabledOnlyStandby = isBusinessOrDisabledStandbySelfCheck(selfCheck.value);
  const effectiveBase =
    rawOverall === "standby_warning" && businessOrDisabledOnlyStandby ? "healthy" : rawOverall;
  if ((posture === "standby_warning" || Number(selfCheck.value?.standby_degraded_count || 0) > 0) && !businessOrDisabledOnlyStandby) {
    return "warning";
  }
  const allRows = [...localChecks.value, ...appleRecentChecks.value].filter(
    (row) => row?.enabled !== false && row?.enabled !== 0 && row?.account_enabled !== false && row?.account_enabled !== 0,
  );
  const hasDegradedRow = allRows.some((row) => ["degraded", "warning", "standby_degraded", "stale"].includes(resolveEffectiveCheckStatus(row)));
  if (hasDegradedRow && (effectiveBase === "healthy" || effectiveBase === "ok")) return "warning";
  return effectiveBase;
});

const selfCheckDisplayTag = computed(() => {
  if (sectionState.selfCheck.restricted || !canGlobalView.value) return "info";
  if (!sectionState.selfCheck.loaded) return sectionState.selfCheck.error ? "danger" : "info";
  return healthTag(selfCheckEffectiveOverall.value);
});

const selfCheckDisplayLabel = computed(() => {
  if (sectionState.selfCheck.restricted || !canGlobalView.value) return noGlobalViewText.value;
  if (!sectionState.selfCheck.loaded) return sectionState.selfCheck.error ? tt("读取失败", "Load Failed") : tt("采集中…", "Checking…");
  const eff = selfCheckEffectiveOverall.value;
  const slaWarn = Boolean(selfCheck.value?.sla_warning) || String(selfCheck.value?.sla_24h?.status || "").trim().toLowerCase() === "warning";
  const base = slaWarn && selfCheck.value?.overall_status === "healthy"
    ? tt("核心在线 · 24h SLA 预警", "Core Online · 24h SLA Alert")
    : eff === "degraded" && selfCheck.value?.overall_status === "healthy"
      ? tt("局部降级 · 待核验", "Partially Degraded")
      : eff === "warning" && selfCheck.value?.overall_status === "healthy"
        ? tt("核心正常 · 部分通道待核验", "Core Healthy · Channels Pending")
        : healthLabel(eff);
  return sectionState.selfCheck.stale ? `${base} (${tt("旧快照", "Stale")})` : base;
});

function formatMetricsSingle(value) {
  if (sectionState.metrics.restricted || !canGlobalView.value) return noGlobalViewText.value;
  if (!sectionState.metrics.loaded) return sectionState.metrics.error ? tt("读取失败", "Failed") : "--";
  if (value === null || value === undefined || value === "") return "—";
  return `${Number(value)}${sectionState.metrics.stale ? " *" : ""}`;
}

function formatMetricsPair(left, right) {
  if (sectionState.metrics.restricted || !canGlobalView.value) return noGlobalViewText.value;
  if (!sectionState.metrics.loaded) return sectionState.metrics.error ? tt("读取失败", "Failed") : "-- / --";
  return `${Number(left ?? 0)} / ${Number(right ?? 0)}${sectionState.metrics.stale ? " *" : ""}`;
}

const totalPendingChallenges = computed(() => {
  const map = metrics.value?.challenges_pending;
  if (typeof map === "number") return map;
  if (!map || typeof map !== "object") return 0;
  return Object.values(map).reduce((sum, v) => sum + (Number(v) || 0), 0);
});

function normalizeCheckItems(list) {
  if (Array.isArray(list)) return list;
  if (list && typeof list === "object") {
    return Object.entries(list).map(([name, val]) => ({
      ...(val && typeof val === "object" ? val : {}),
      name,
      status: val && typeof val === "object" ? val.status || "healthy" : String(val ?? ""),
      detail: val && typeof val === "object" ? val.detail || val.message || "" : "",
    }));
  }
  return [];
}

const localChecks = computed(() => normalizeCheckItems(selfCheck.value?.local_infrastructure));
const appleRecentChecks = computed(() => normalizeCheckItems(selfCheck.value?.apple_recent));

function resolveObsAccountEmail(row) {
  const candidate = String(row?.account_email || row?.email || "").trim();
  if (!candidate || candidate === "-" || /^(?:(?:主号|账号|Account)\s*)?#\d+$/i.test(candidate)) return "";
  return candidate;
}

function formatObsAccountLabel(row) {
  const email = resolveObsAccountEmail(row);
  if (email) return email;
  const id = Number(row?.account_id);
  return Number.isInteger(id) && id > 0 ? tt(`账号 #${id}`, `Account #${id}`) : "";
}

function formatKeyringIdLabel(rawId) {
  const clean = String(rawId ?? "").trim();
  if (!clean || clean === "-") return "-";
  const m = clean.match(/^k(\d{4})q([1-4])$/i);
  if (m) return tt(`${m[1]} Q${m[2]} 主密钥`, `${m[1]} Q${m[2]} Primary Key`);
  const lower = clean.toLowerCase();
  if (lower === "primary") return tt("初代主密钥", "Initial Primary Key");
  if (lower === "configured_key") return tt("已配置主密钥", "Configured Primary Key");
  const rev = clean.match(/^v(\d+)$/i);
  if (rev) return tt(`信封密钥版本 ${rev[1]}`, `Envelope Key Rev ${rev[1]}`);
  return clean;
}

const CAPABILITY_ROLE_SUMMARIES = {
  device_aps: ["受信设备注册与推送心跳", "Trusted device registration & APS heartbeat"],
  gsa_native: ["Apple 原生认证与令牌续签", "Apple native auth & token renewal"],
  apple_native_auth: ["Apple 原生认证与令牌续签", "Apple native auth & token renewal"],
  family: ["家庭共享席位与容量核验", "Family Sharing seat & quota verification"],
  family_sharing: ["家庭共享席位与容量核验", "Family Sharing seat & quota verification"],
  store: ["App Store 订阅与交易核验", "App Store subscription & transaction checks"],
  apple_store_session: ["App Store 订阅与交易核验", "App Store subscription & transaction checks"],
  icloud_plus: ["iCloud+ 地址池与配额快照", "iCloud+ alias pool & storage snapshot"],
  hme_alias: ["隐私邮箱创建与目录同步", "Hide My Email creation & sync channel"],
  mail_receiver: ["邮件直连同步与归档投递", "Direct mail sync & archive pipeline"],
  account_web: ["账号网页会话（按需唤醒）", "Account web session (on-demand)"],
  apple_account_web: ["账号网页会话（按需唤醒）", "Account web session (on-demand)"],
  icloud_web: ["iCloud 网页会话（按需唤醒）", "iCloud web session (on-demand)"],
  icloud_web_hme: ["iCloud 网页会话（按需唤醒）", "iCloud web session (on-demand)"],
};

function formatObsTimestampShort(iso) {
  const str = String(iso || "").trim();
  if (!str || str.startsWith("0001-") || str.startsWith("1970-")) return "";
  const dt = new Date(str);
  if (Number.isNaN(dt.getTime()) || dt.getUTCFullYear() <= 1970) return "";
  const pad = (v) => String(v).padStart(2, "0");
  return `${dt.getFullYear()}-${pad(dt.getMonth() + 1)}-${pad(dt.getDate())} ${pad(dt.getHours())}:${pad(dt.getMinutes())}`;
}

function resolveObsRoleBuckets(key, standbyRole, row = null) {
  const pick = (v) => (v && typeof v === "object" && !Array.isArray(v) ? v : null);
  const byRole = standbyRole
    ? pick(selfCheck.value?.standby_capabilities?.[key]) || pick(metrics.value?.standby_capabilities?.[key])
    : pick(selfCheck.value?.required_capabilities?.[key]) || pick(metrics.value?.required_capabilities?.[key]);
  return pick(row?.counts) || pick(row?.buckets) || byRole;
}

function buildDifferentiatedCapabilityDetail(capName, row = null) {
  const rawName = String(capName || "").trim(), key = rawName.toLowerCase().endsWith("_standby") ? rawName.slice(0, -8) : rawName;
  const standbyRole = row ? isObsRowStandby(row) : ["account_web", "apple_account_web", "icloud_web", "icloud_web_hme"].includes(key);
  const requiredRowHealthy = !standbyRole && ["healthy", "ok", "pass"].includes(String(row?.status || "").trim().toLowerCase());
  const pair = CAPABILITY_ROLE_SUMMARIES[key];
  let roleDesc = pair ? tt(pair[0], pair[1]) : "";
  if (!standbyRole && ["account_web", "apple_account_web"].includes(key)) roleDesc = tt("账号网页会话（核心登录）", "Core account web session");
  if (!standbyRole && ["icloud_web", "icloud_web_hme"].includes(key)) roleDesc = tt("iCloud 网页会话（核心收件）", "Core iCloud web session");
  const recent = (selfCheck.value?.apple_capabilities_recent || metrics.value?.capability_recent || {})?.[key];
  const roleBuckets = resolveObsRoleBuckets(key, standbyRole, row), buckets = roleBuckets || metrics.value?.capabilities?.[key];
  const isFullPoolOnly = !roleBuckets && Boolean(buckets), parts = roleDesc ? [roleDesc] : [];
  if (buckets && typeof buckets === "object") {
    const ready = Number(buckets.ready || 0) + Number(buckets.standby_ready || 0);
    const actionReq = Number(buckets.action_required || 0) + Number(buckets.revoked || 0) + Number(buckets.error || 0);
    const recovering = Number(buckets.refreshing || 0) + Number(buckets.backoff || 0);
    const dormant = Number(buckets.standby || 0), unconfigured = Number(buckets.not_configured || 0), activeTotal = ready + actionReq + recovering;
    if (isFullPoolOnly) {
      const poolTotal = activeTotal + dormant + unconfigured, nonReady = actionReq + recovering;
      if (requiredRowHealthy) {
        const extra = [];
        if (nonReady > 0) extra.push(tt(`旁路或停用未就绪 ${nonReady}`, `standby/disabled ${nonReady}`));
        if (dormant > 0) extra.push(tt(`冷备休眠 ${dormant}`, `dormant ${dormant}`));
        if (unconfigured > 0) extra.push(tt(`未配置 ${unconfigured}`, `unconfigured ${unconfigured}`));
        parts.push(tt("必需角色已就绪", "Required role ready"));
        if (poolTotal > 0) parts.push(extra.length ? tt(`全池统计：就绪 ${ready} / ${poolTotal}（${extra.join("、")}）`, `Pool: ${ready}/${poolTotal} ready (${extra.join(", ")})`) : tt(`全池统计：就绪 ${ready} / ${poolTotal} 会话`, `Pool: ${ready}/${poolTotal} sessions ready`));
      } else if (poolTotal > 0) {
        parts.push(tt(`全池统计：就绪 ${ready} / ${poolTotal} 会话`, `Pool: ${ready}/${poolTotal} sessions ready`));
        if (actionReq > 0) parts.push(tt(`全池未就绪 ${actionReq}`, `action required ${actionReq}`));
        if (recovering > 0) parts.push(tt(`全池恢复/退避 ${recovering}`, `recovering ${recovering}`));
        if (dormant > 0) parts.push(tt(`全池冷备休眠 ${dormant}`, `dormant ${dormant}`));
        if (unconfigured > 0) parts.push(tt(`全池未配置 ${unconfigured}`, `unconfigured ${unconfigured}`));
      } else if (recent && Number(recent.total || 0) > 0) parts.push(tt(`全池统计：就绪 ${Number(recent.ready || 0)} / ${Number(recent.total || 0)} 会话`, `Pool: ${Number(recent.ready || 0)}/${Number(recent.total || 0)} sessions ready`));
      else parts.push(tt("当前按需待命（尚无活跃持久会话）", "On-demand standby (no persistent sessions)"));
    } else if (activeTotal > 0) {
      parts.push(tt(`就绪 ${ready} / ${activeTotal} 账号`, `${ready}/${activeTotal} accounts ready`));
      if (actionReq > 0 && !requiredRowHealthy) parts.push(tt(`待介入 ${actionReq}`, `${actionReq} action required`));
      if (recovering > 0 && !requiredRowHealthy) parts.push(tt(`恢复/退避中 ${recovering}`, `${recovering} recovering`));
      if (standbyRole && dormant > 0) parts.push(tt(`冷备休眠 ${dormant}`, `${dormant} dormant`));
    } else if (standbyRole && dormant > 0) parts.push(tt(`冷备休眠 ${dormant} 账号`, `${dormant} accounts dormant`));
    else if (recent && Number(recent.total || 0) > 0) parts.push(tt(`全池统计：就绪 ${Number(recent.ready || 0)} / ${Number(recent.total || 0)} 会话`, `Pool: ${Number(recent.ready || 0)}/${Number(recent.total || 0)} sessions ready`));
    else if (unconfigured > 0) parts.push(tt(`按需待命（${unconfigured} 账号未启用持久会话）`, `On-demand (${unconfigured} unconfigured)`));
    else parts.push(tt("当前按需待命（尚无活跃持久会话）", "On-demand standby (no persistent sessions)"));
  } else if (recent && Number(recent.total || 0) > 0) parts.push(tt(`全池统计：就绪 ${Number(recent.ready || 0)} / ${Number(recent.total || 0)} 会话`, `Pool: ${Number(recent.ready || 0)}/${Number(recent.total || 0)} sessions ready`));
  const lastOk = formatObsTimestampShort(recent?.last_success_at);
  if (lastOk) parts.push(tt(`最近成功 ${lastOk}`, `Last OK ${lastOk}`));
  return parts.join(" · ");
}

function humanizeInfraTokens(text) {
  const s = String(text || "");
  if (isEnglish.value) {
    return s.replace(/\bsqlite\s+schema\s+(\d+)\b/gi, "SQLite DB (schema v$1)")
      .replace(/\bpostgres(?:ql)?\s+schema\s+(\d+)\b/gi, "PostgreSQL DB (schema v$1)")
      .replace(/运行模式[:：]?\s*embedded\b/gi, "Mode: embedded").replace(/运行模式[:：]?\s*local\b/gi, "Mode: local process")
      .replace(/运行模式[:：]?\s*remote\b/gi, "Mode: remote sidecar").replace(/按当前收件配置读取已保存能力状态/g, "Evaluated from saved capability state")
      .replace(/主数据库连通正常/g, "Primary database connected").replace(/正常/g, "Healthy").replace(/待处理/g, "Pending").replace(/无积压/g, "No backlog");
  }
  return s.replace(/\bsqlite\s+schema\s+(\d+)\b/gi, "SQLite 数据库（结构版本 v$1）")
    .replace(/\bpostgres(?:ql)?\s+schema\s+(\d+)\b/gi, "PostgreSQL 数据库（结构版本 v$1）")
    .replace(/运行模式\s+embedded\b/gi, "运行模式：内置同进程托管").replace(/运行模式\s+local\b/gi, "运行模式：本地独立进程")
    .replace(/运行模式\s+remote\b/gi, "运行模式：远端节点托管").replace(/\bdevice-sidecar\b/gi, "设备协处理节点").replace(/\bembedded\b/gi, "内置本地节点");
}

function formatSidecarNodeLabel(node) {
  const raw = String(node || "").trim(), lower = raw.toLowerCase();
  if (!raw) return "-";
  const map = { embedded: tt("内置节点", "Embedded"), default: tt("默认节点", "Default"), local: tt("本地节点", "Local"), "device-sidecar": tt("独立协处理", "Device Sidecar") };
  return map[lower] || (lower.startsWith("sidecar:") ? `${tt("协处理", "Sidecar")} (${formatSidecarNodeLabel(raw.slice(8))})` : raw);
}

function formatObsCheckDetail(row) {
  const raw = String(row?.detail || "").trim(), email = resolveObsAccountEmail(row), id = Number(row?.account_id);
  if (!raw) return "-";
  if ((raw === "按当前收件配置读取已保存能力状态" || raw === "Evaluated from saved capability state") && row?.name) {
    const rich = buildDifferentiatedCapabilityDetail(row.name, row);
    if (rich) return rich;
  }
  const acctPrefix = isEnglish.value ? "Account" : "账号";
  const formatted = email && Number.isInteger(id) && id > 0
    ? raw.replace(new RegExp(`(?:(?:主号|账号|Account)\\s*)?#${id}\\b`, "gi"), email)
    : raw.replace(/(^|[\s(（:：,，])#(\d+)\b/g, `$1${acctPrefix} #$2`);
  return humanizeInfraTokens(formatted);
}

function localizeActionLabel(label) {
  const s = String(label || "");
  if (!isEnglish.value || !/[\u4e00-\u9fff]/.test(s)) return s;
  const pairs = [["设备", "Trusted Devices ↗"], ["密钥", "Keyring ↗"], ["验证", "Verifications ↗"], ["池", "Mailbox Pool ↗"], ["任务", "Batch Tasks ↗"], ["批量", "Batch Tasks ↗"], ["家庭", "Family Sharing ↗"], ["隐私邮箱", "Aliases ↗"], ["别名", "Aliases ↗"], ["收件", "Inbox ↗"], ["日志", "Runtime Logs ↗"]];
  return pairs.find(([k]) => s.includes(k))?.[1] || "Manage Accounts ↗";
}

const sidecarNodes = computed(() => {
  const nodes = metrics.value?.sidecar_nodes;
  if (Array.isArray(nodes)) return nodes;
  return nodes && typeof nodes === "object" ? Object.entries(nodes).map(([node, val]) => ({ node, ...(val || {}) })) : [];
});
const healthySidecarCount = computed(() => sidecarNodes.value.filter((item) => item?.healthy).length);

const OBS_APPLE_CAPABILITY_KEYS = new Set(Object.keys(CAPABILITY_ROLE_SUMMARIES));

function isObsRowStandby(row) {
  if (typeof row?.standby === "boolean") return row.standby;
  const rawName = String(row?.name || "").trim().toLowerCase(), st = String(row?.status || "").trim().toLowerCase();
  if (rawName === "standby" || rawName.endsWith("_standby") || st === "standby" || st.startsWith("standby_")) return true;
  if (st === "idle") return OBS_APPLE_CAPABILITY_KEYS.has(rawName);
  if (["healthy", "ok", "pass", "degraded", "warning", "unhealthy", "error", "fail"].includes(st)) return false;
  return ["account_web", "apple_account_web", "icloud_web", "icloud_web_hme"].includes(rawName);
}

function checkNameLabel(name, row = null) {
  const raw = String(name || "");
  if (raw.startsWith("sidecar:")) return `${tt("设备组件", "Device Sidecar")} (${formatSidecarNodeLabel(raw.slice(8))})`;
  const labels = {
    pool_refresh: tt("邮箱池刷新任务", "Pool Refresh Job"), pool_retirement: tt("邮箱池回收任务", "Pool Retirement Job"),
    standby: tt("旁路冷备通道", "Standby Channels"), keyring: tt("加密密钥环", "Envelope Keyring"),
    internal_tokens: tt("内部通信鉴权", "Internal Auth Tokens"), database: tt("主数据库", "Primary Database"),
    sla: tt("24 小时可用率", "24h Availability SLA"), runtime: tt("账号托管运行时", "Account Runtime"),
    runtime_storage: tt("运行时任务存储", "Runtime Task Store"), runtime_rpc: tt("远端运行时接口", "Remote Runtime RPC"),
    account_leases: tt("账号工作租约", "Account Worker Leases"), account_requirements: tt("账号能力需求配置", "Capability Requirements"),
    required_capabilities: tt("收件所需核心能力", "Required Mail Capabilities"), challenges: tt("待办验证队列", "Verification Queue"),
    scheduler: tt("后台续签调度器", "Keepalive Scheduler"), sidecar: tt("设备安全组件", "Device Sidecar"),
    apple_capabilities: tt("Apple 协议能力汇总", "Apple Capabilities"), device_aps: tt("受信设备与推送通道", "Trusted Device & APS"),
    gsa_native: tt("Apple 原生登录会话", "Apple Native Auth"), apple_native_auth: tt("Apple 原生登录会话", "Apple Native Auth"),
    store: tt("App Store 订阅会话", "App Store Session"), apple_store_session: tt("App Store 订阅会话", "App Store Session"),
    family: tt("家庭共享状态", "Family Sharing"), family_sharing: tt("家庭共享状态", "Family Sharing"),
    icloud_plus: tt("iCloud+ 存储与套餐", "iCloud+ Plan & Quota"), hme_alias: tt("隐私邮箱管理能力", "Hide My Email Channel"),
    mail_receiver: tt("邮件接收直连", "Direct Mail Transport"), account_web: tt("账号网页会话", "Account Web Session"),
    apple_account_web: tt("账号网页会话", "Account Web Session"), icloud_web: tt("iCloud 网页会话", "iCloud Web Session"),
    icloud_web_hme: tt("iCloud 网页会话", "iCloud Web Session"), other: tt("其他扩展能力", "Other Capabilities"),
  };
  if (raw.endsWith("_standby")) return `${labels[raw.slice(0, -8)] || raw.slice(0, -8)} (${tt("冷备旁路", "Standby")})`;
  if (row && !isObsRowStandby(row)) {
    if (raw === "account_web" || raw === "apple_account_web") return tt("账号网页会话", "Account Web Session");
    if (raw === "icloud_web" || raw === "icloud_web_hme") return tt("iCloud 网页会话", "iCloud Web Session");
  }
  return labels[raw] || raw;
}

function isCheckAbnormal(status) {
  return ["degraded", "warning", "standby_degraded", "stale", "unhealthy", "error", "fail"].includes(String(status || ""));
}

const KNOWN_OBS_STATUSES = new Set([
  "healthy", "ok", "pass", "idle", "stale", "unhealthy", "error", "fail",
  "degraded", "warning", "standby", "standby_degraded", "standby_ready", "standby_unconfigured",
  "on_demand", "disabled",
]);

function resolveEffectiveCheckStatus(row) {
  if (row?.enabled === false || row?.enabled === 0 || row?.account_enabled === false || row?.account_enabled === 0) {
    return "disabled";
  }
  const raw = String(row?.status || "").trim().toLowerCase(), isStandby = isObsRowStandby(row);
  const rawName = String(row?.name || "").trim(), key = rawName.toLowerCase().endsWith("_standby") ? rawName.slice(0, -8) : rawName;
  const isBusinessOnDemand = ["store", "apple_store_session", "icloud_plus", "hme_alias"].includes(key.toLowerCase());
  const recent = (selfCheck.value?.apple_capabilities_recent || metrics.value?.capability_recent || {})?.[key];
  const buckets = metrics.value?.capabilities?.[key];
  if (isBusinessOnDemand) {
    const hardBucketFault =
      buckets &&
      typeof buckets === "object" &&
      Number(buckets.action_required || 0) + Number(buckets.revoked || 0) + Number(buckets.error || 0) > 0;
    if (["unhealthy", "error", "fail", "action_required", "revoked"].includes(raw) || hardBucketFault) {
      return raw && ["unhealthy", "error", "fail"].includes(raw) ? raw : "error";
    }
    const readyBucket = buckets && typeof buckets === "object" ? Number(buckets.ready || 0) + Number(buckets.standby_ready || 0) : 0;
    if (["healthy", "ok", "pass", "ready", "standby_ready"].includes(raw) || readyBucket > 0) {
      return "healthy";
    }
    return "on_demand";
  }
  if (KNOWN_OBS_STATUSES.has(raw)) return raw === "idle" && isStandby ? "standby_unconfigured" : raw;
  if (buckets && typeof buckets === "object") {
    const ready = Number(buckets.ready || 0), broken = Number(buckets.action_required || 0) + Number(buckets.revoked || 0) + Number(buckets.backoff || 0);
    if (isStandby) return broken > 0 && ready === 0 ? "standby_degraded" : ready > 0 ? "standby_ready" : "standby_unconfigured";
    if (broken > 0 && ready === 0) return "warning";
  }
  const ts = recent?.last_success_at ? Date.parse(String(recent.last_success_at)) : NaN;
  if (Number.isFinite(ts) && ts > 0 && Date.now() - ts > 72 * 3600 * 1000) return isStandby ? "standby_degraded" : "warning";
  return raw || (isStandby ? "standby_unconfigured" : "healthy");
}

function resolveCheckAction(row) {
  const status = resolveEffectiveCheckStatus(row), rawName = String(row?.name || "").trim();
  const isStandbySuffix = rawName.toLowerCase().endsWith("_standby"), baseKey = isStandbySuffix ? rawName.slice(0, -8) : rawName;
  const standby = isObsRowStandby(row), roleBuckets = resolveObsRoleBuckets(baseKey, standby, row);
  return resolveObservabilityCheckAction(rawName, isCheckAbnormal(status), {
    canManageKeys: canManageKeys.value, standby, status, roleBuckets, buckets: isStandbySuffix ? null : metrics.value?.capabilities?.[baseKey] || null,
  });
}

function healthTag(s) {
  if (s === "healthy" || s === "ok" || s === "pass" || s === "standby_ready") return "success";
  if (s === "degraded" || s === "warning" || s === "standby_degraded" || s === "stale") return "warning";
  if (s === "unhealthy" || s === "error" || s === "fail") return "danger";
  return "info";
}

function healthLabel(s) {
  const labels = {
    healthy: tt("健康", "Healthy"), ok: tt("正常", "OK"), pass: tt("通过", "Passed"),
    standby: tt("冷备休眠", "Standby"), standby_ready: tt("冷备就绪", "Standby Ready"),
    standby_degraded: tt("冷备失活", "Standby Degraded"), standby_unconfigured: tt("冷备未启用", "Unconfigured"),
    on_demand: tt("按需待命", "On Demand"), disabled: tt("已停用", "Disabled"),
    stale: tt("陈旧待核验", "Stale"), idle: tt("待运行", "Idle"),
    degraded: tt("降级", "Degraded"), warning: tt("待核验", "Needs Check"),
    unhealthy: tt("异常", "Unhealthy"), error: tt("异常", "Error"), fail: tt("失败", "Failed"),
  };
  return labels[s] || s || "-";
}

function formatBytes(n) {
  const val = Number(n) || 0;
  for (const [u, p, d] of [["TB", 4, 2], ["GB", 3, 2], ["MB", 2, 1], ["KB", 1, 1]]) {
    if (val >= 1024 ** p) return `${(val / 1024 ** p).toFixed(d)} ${u}`;
  }
  return `${val} B`;
}
function markSectionRestricted(stateEntry, resetValue) {
  resetValue?.(); Object.assign(stateEntry, { restricted: true, loaded: false, stale: false, error: null }); return null;
}

function applySettledSection(stateEntry, settledResult, onFulfilled) {
  stateEntry.restricted = false;
  if (settledResult.status === "fulfilled") {
    onFulfilled(settledResult.value);
    Object.assign(stateEntry, { loaded: true, stale: false, error: null });
    return null;
  }
  if (isAbortError(settledResult.reason)) return null;
  const label = sectionLabel(stateEntry.key);
  const err = settledResult.reason || new Error(tt(`${label}读取失败`, `Failed to load ${label}`));
  stateEntry.error = err;
  stateEntry.stale = stateEntry.loaded;
  return { label, error: err };
}

async function loadAll({ reloadSubPanels = true } = {}) {
  const allowGlobalView = canGlobalView.value, allowManageKeys = canManageKeys.value;
  loadAbortCtrl?.abort();
  loadAbortCtrl = null;
  if (reloadSubPanels) {
    if (canViewSla.value) void slaPanelRef.value?.reload?.();
    if (canViewPacing.value) void pacingPanelRef.value?.reload?.();
    if (allowGlobalView) void governancePanelRef.value?.reload?.();
  }
  const ticket = loadGate.begin("observability-load");
  error.value = null;
  if (!allowGlobalView && !allowManageKeys) {
    markSectionRestricted(sectionState.metrics, () => { metrics.value = null; });
    markSectionRestricted(sectionState.selfCheck, () => { selfCheck.value = null; });
    markSectionRestricted(sectionState.egress, () => { egressList.value = []; frozenAccounts.value = []; });
    markSectionRestricted(sectionState.keyRotation, () => { keyRotation.value = null; });
    loading.value = false;
    return;
  }
  const ctrl = new AbortController();
  loadAbortCtrl = ctrl;
  loading.value = true;
  try {
    const [mRes, scRes, egRes, abRes, krRes] = await Promise.allSettled([
      allowGlobalView ? getSystemMetrics({ signal: ctrl.signal, bypassCache: true }) : Promise.resolve(null),
      allowGlobalView ? getSystemSelfCheck({ signal: ctrl.signal, bypassCache: true }) : Promise.resolve(null),
      allowGlobalView ? listEgressHealth({ signal: ctrl.signal, bypassCache: true }) : Promise.resolve(null),
      allowGlobalView ? getAntiBanOverview({ signal: ctrl.signal, bypassCache: true }) : Promise.resolve(null),
      allowManageKeys ? getKeyRotationStatus({ signal: ctrl.signal, bypassCache: true }) : Promise.resolve(null),
    ]);
    if (!isAlive || ctrl.signal.aborted || !loadGate.isCurrent(ticket)) return;
    const antiBanData = abRes.status === "fulfilled" && abRes.value ? abRes.value : null;
    if (allowGlobalView && antiBanData) {
      frozenAccounts.value = Array.isArray(antiBanData.frozen_accounts) ? antiBanData.frozen_accounts : [];
    } else if (!allowGlobalView) {
      frozenAccounts.value = [];
    }
    const failures = [
      allowGlobalView ? applySettledSection(sectionState.metrics, mRes, (val) => { metrics.value = val || {}; }) : markSectionRestricted(sectionState.metrics, () => { metrics.value = null; }),
      allowGlobalView ? applySettledSection(sectionState.selfCheck, scRes, (val) => { selfCheck.value = val || {}; }) : markSectionRestricted(sectionState.selfCheck, () => { selfCheck.value = null; }),
      allowGlobalView ? applySettledSection(sectionState.egress, egRes, (val) => {
        egressList.value = mergeEgressSnapshots(val, antiBanData?.active_breakers || antiBanData?.egress_breakers);
      }) : markSectionRestricted(sectionState.egress, () => { egressList.value = []; }),
      allowManageKeys ? applySettledSection(sectionState.keyRotation, krRes, (val) => { keyRotation.value = val || {}; }) : markSectionRestricted(sectionState.keyRotation, () => { keyRotation.value = null; }),
    ].filter(Boolean);
    if (failures.length > 0) {
      const firstErr = failures[0].error, names = failures.map((i) => i.label).join(isEnglish.value ? ", " : "、");
      error.value = {
        code: firstErr?.code || "PARTIAL_LOAD_FAILED", requestId: firstErr?.requestId || "",
        message: isEnglish.value ? `Diagnostic load error (${names}): ${firstErr?.message || "Please retry"}` : `观测状态读取异常（${names}）：${firstErr?.message || "请稍后刷新重试"}`,
      };
    }
  } catch (e) {
    if (isAlive && !ctrl.signal.aborted && !isAbortError(e) && loadGate.isCurrent(ticket)) error.value = e;
  } finally {
    if (loadAbortCtrl === ctrl) loadAbortCtrl = null;
    if (isAlive && loadGate.isCurrent(ticket)) loading.value = false;
  }
}

const isNarrowObsViewport = ref(typeof window !== "undefined" ? Number(window.innerWidth || 1280) <= 900 : false);
function syncObsViewport() { if (typeof window !== "undefined") isNarrowObsViewport.value = Number(window.innerWidth || 1280) <= 900; }
let obsActive = true, obsResizeBound = false;
useApprovalViewAutoRefresh(() => { if (obsActive) return loadAll({ reloadSubPanels: true }); });
let stopSwrRevalidate = null;
function handleSwrRevalidate(payload) {
  if (obsActive && /\/(?:system|observability|challenges)(?:\/|\?|$)/i.test(String(payload?.path || ""))) {
    void loadAll({ reloadSubPanels: false });
  }
}
const bindObsResize = () => { if (obsResizeBound || typeof window === "undefined") return; window.addEventListener("resize", syncObsViewport, { passive: true }); obsResizeBound = true; };
const unbindObsResize = () => { if (!obsResizeBound || typeof window === "undefined") return; window.removeEventListener("resize", syncObsViewport); obsResizeBound = false; };
onMounted(() => { syncObsViewport(); bindObsResize(); stopSwrRevalidate = onSwrRevalidate(handleSwrRevalidate); void loadAll({ reloadSubPanels: false }); });
onActivated(() => {
  if (obsActive) return;
  obsActive = true;
  syncObsViewport();
  bindObsResize();
  if (!loading.value) void loadAll({ reloadSubPanels: true });
});
onDeactivated(() => { obsActive = false; unbindObsResize(); });
onBeforeUnmount(() => { isAlive = false; stopSwrRevalidate?.(); stopSwrRevalidate = null; unbindObsResize(); loadAbortCtrl?.abort(); loadAbortCtrl = null; loadGate.deactivate(); });
</script>

<style scoped>
.observability-view { position: relative; min-width: 0; max-width: 100%; }
.observability-ambient { position: fixed; inset: -80px; z-index: -1; pointer-events: none; background-color: var(--lg-canvas-bg); background-image: var(--lg-cockpit-aurora), var(--lg-canvas-ambient); }
@media screen and (max-width: 1100px) { .observability-ambient { display: none !important; background: none !important; } }
.observability-view__kpis { display: grid; grid-template-columns: repeat(auto-fit, minmax(min(100%, 220px), 1fr)); gap: 12px; min-width: 0; }
.observability-view__kpi { border-radius: 14px; padding: 12px 14px; display: flex; flex-direction: column; align-items: flex-start; gap: 6px; min-width: 0; overflow-wrap: anywhere; word-break: keep-all; }
.observability-view__kpi .field-help, .observability-shortcut .field-help, .observability-shortcut strong { white-space: normal; overflow-wrap: anywhere; word-break: keep-all; line-height: 1.45; }
.observability-view__kpi strong { font-size: clamp(15px, 1.45vw, 18px); line-height: 1.3; white-space: normal; overflow-wrap: anywhere; }
.observability-shortcuts { display: grid; grid-template-columns: repeat(auto-fit, minmax(min(100%, 260px), 1fr)); gap: 10px; min-width: 0; }
.observability-shortcut { display: flex; align-items: center; justify-content: space-between; flex-wrap: wrap; gap: 10px 12px; padding: 12px 14px; border-radius: 12px; min-width: 0; }
.observability-shortcut > div { min-width: 0; flex: 1 1 200px; text-wrap: pretty; }
.observability-shortcut strong { display: block; margin-bottom: 2px; font-size: 13.5px; }
.observability-shortcut .el-button { flex: 0 0 auto; }
.observability-shortcut code { white-space: normal; overflow-wrap: anywhere; word-break: break-all; }
.obs-card-head { display: flex; align-items: baseline; justify-content: space-between; flex-wrap: wrap; gap: 6px 12px; }
.obs-swipe-hint { margin: 0; font-size: 12px; color: var(--lg-text-subtle, var(--el-text-color-secondary)); }
.obs-table-scroll { width: 100%; max-width: 100%; overflow-x: auto; }
@media (max-width: 900px) { .obs-table-scroll :deep(th.el-table__cell:first-child), .obs-table-scroll :deep(td.el-table__cell:first-child) { position: sticky; left: 0; z-index: 3; background: var(--lg-table-fixed-cell-bg, var(--lg-row-bg)); } }
.obs-table-scroll :deep(th.el-table__cell .cell) { white-space: nowrap; word-break: keep-all; overflow: visible; text-overflow: clip; padding: 0 10px; }
.obs-col-name { display: inline-block; word-break: keep-all; overflow-wrap: break-word; text-wrap: pretty; line-height: 1.38; }
.obs-status-tag, .obs-table-scroll :deep(.el-tag) { white-space: nowrap; max-width: 100%; height: auto; min-height: 22px; line-height: 1.35; }
.obs-table-scroll :deep(.obs-action-link) { white-space: nowrap; text-align: right; line-height: 1.38; height: auto; padding: 2px 4px; }
.obs-check-detail { display: flex; flex-wrap: wrap; align-items: baseline; gap: 6px; overflow-wrap: anywhere; word-break: break-word; }
.obs-check-account { display: inline-flex; align-items: baseline; gap: 4px; }
.obs-check-account__id { font-size: 12px; color: var(--lg-text-subtle, var(--el-text-color-secondary)); }
.ops-card { border-radius: 14px; padding: 14px 16px; display: flex; flex-direction: column; gap: 10px; min-width: 0; max-width: 100%; overflow-x: auto; font-variant-numeric: tabular-nums lining-nums; }
.ops-card h3 { margin: 0; font-size: 14.5px; }
.advanced-collapse { margin-top: 6px; padding: 8px 12px; border-radius: 10px; border: 1px dashed var(--lg-row-border); font-size: 12px; }
.advanced-collapse summary { cursor: pointer; font-weight: 600; }
.obs-restricted-card { border-style: dashed; }
.obs-permission-note { margin: 0; color: var(--lg-text-body, var(--el-text-color-secondary)); font-size: 13px; }
.observability-view :deep(.el-tabs__content), .observability-view :deep(.el-tab-pane) { min-width: 0; max-width: 100%; overflow: visible; }
.observability-view :deep(.el-table), .observability-view :deep(pre), .observability-view :deep(.code-block) { min-width: 0; max-width: 100%; overflow-x: auto; }
@media (max-width: 480px) {
  .observability-view__kpis { grid-template-columns: repeat(auto-fit, minmax(min(100%, 160px), 1fr)); gap: 8px; }
  .observability-view__kpi, .observability-shortcut, .ops-card { padding: 11px 12px; }
  .observability-shortcuts { grid-template-columns: minmax(0, 1fr); }
}
</style>
