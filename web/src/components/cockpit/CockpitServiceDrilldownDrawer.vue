<template>
  <el-drawer
    :model-value="modelValue"
    :title="drawerTitle"
    size="min(740px, 96vw)"
    class="service-drilldown-drawer lg-drawer-surface lg-tier-3 lg-crystal-panel"
    append-to-body
    destroy-on-close
    @update:model-value="handleVisibleChange"
  >
    <div class="drilldown-body lg-motion-enter lg-tabular">
      <div class="drilldown-toolbar">
        <div class="drilldown-toolbar__meta">
          <el-button v-if="canGoBackOverview" size="small" plain class="lg-motion-press" @click="returnToOverview">{{ tt("← 返回自检总览", "← Back to Overview") }}</el-button>
          <span v-if="activeModel?.statusLabel" class="lg-badge" :class="badgeClass(activeModel.severity)">{{ activeModel.statusLabel }}</span>
          <span v-if="activeModel?.subtitle" class="drilldown-toolbar__sub">{{ activeModel.subtitle }}</span>
        </div>
        <div class="drilldown-toolbar__actions">
          <el-button size="small" plain class="lg-motion-press" :loading="loading" @click="reloadCurrent({ refreshParent: true })">{{ tt("刷新明细", "Refresh") }}</el-button>
          <el-button v-if="activeModel?.secondaryRoute" size="small" plain @click="navigateTo(activeModel.secondaryRoute)">{{ activeModel.secondaryLabel }}</el-button>
          <el-button v-if="activeModel?.fullPageRoute" size="small" type="primary" plain @click="navigateTo(activeModel.fullPageRoute)">{{ activeModel.fullPageLabel }}</el-button>
        </div>
      </div>

      <RequestAlert v-if="loadError" :error="loadError" closable @close="loadError = null" />

      <section
        v-if="activeModel"
        class="drilldown-diagnosis lg-crystal-subrow"
        :class="`drilldown-diagnosis--${activeModel.diagnosisTone || 'info'}`"
        role="status"
      >
        <strong class="drilldown-diagnosis__title">{{ activeModel.diagnosisTitle }}</strong>
        <p class="drilldown-diagnosis__body">{{ activeModel.diagnosisBody }}</p>
        <p v-if="activeModel.channelLastSuccessAt" class="drilldown-diagnosis__meta">
          {{ tt("通道最近成功确认：", "Channel last confirmed: ") }}
          {{ formatTime(activeModel.channelLastSuccessAt, { seconds: true }) }}
          <span v-if="activeModel.channelLastSuccessElapsed">（{{ activeModel.channelLastSuccessElapsed }}）</span>
        </p>
      </section>

      <div v-if="activeModel?.summaryStats?.length" class="drilldown-stats">
        <div v-for="stat in activeModel.summaryStats" :key="stat.label" class="drilldown-stat lg-crystal-subrow">
          <span class="drilldown-stat__label">{{ stat.label }}</span>
          <strong class="drilldown-stat__val" :class="`drilldown-tone--${stat.tone || 'info'}`">{{ stat.value }}</strong>
        </div>
      </div>

      <div v-if="loading && !hasLoadedData" class="drilldown-loading">
        <el-skeleton :rows="5" animated />
      </div>

      <!-- 1. 能力通道 / 设备推送：受影响账号明细 -->
      <template v-else-if="isAccountListMode && activeModel">
        <div class="drilldown-section-head">
          <div class="drilldown-filter-tabs" role="tablist" :aria-label="tt('账号筛选', 'Account filter')">
            <button type="button" role="tab" class="drilldown-tab lg-motion-press" :class="{ 'is-active': accountFilter === 'problems' }" :aria-selected="accountFilter === 'problems'" @click="accountFilter = 'problems'">{{ tt("需关注 / 异常", "Issues") }} ({{ activeModel.problemAccounts.length }})</button>
            <button type="button" role="tab" class="drilldown-tab lg-motion-press" :class="{ 'is-active': accountFilter === 'all' }" :aria-selected="accountFilter === 'all'" @click="accountFilter = 'all'">{{ tt("全部账号", "All Accounts") }} ({{ activeModel.accounts.length }})</button>
          </div>
          <span class="drilldown-count-hint">
            {{ tt(`共显示 ${displayedAccounts.length} 个账号`, `Showing ${displayedAccounts.length} account(s)`) }}
          </span>
        </div>

        <div v-if="displayedAccounts.length === 0" class="drilldown-empty lg-crystal-subrow">
          <p class="drilldown-empty__title">
            {{
              accountFilter === "problems" && activeModel.accounts.length > 0
                ? tt("当前通道暂无异常或冷备失活账号", "No affected accounts in this channel")
                : tt("未能从当前接口匹配到具体账号明细", "No matching account rows found")
            }}
          </p>
          <div class="drilldown-empty__actions">
            <el-button
              v-if="accountFilter === 'problems' && activeModel.accounts.length > 0"
              size="small"
              plain
              @click="accountFilter = 'all'"
            >
              {{ tt(`查看全部 ${activeModel.accounts.length} 个账号`, `Show all ${activeModel.accounts.length} accounts`) }}
            </el-button>
            <el-button
              v-if="activeModel.fullPageRoute"
              size="small"
              type="primary"
              plain
              @click="navigateTo(activeModel.fullPageRoute)"
            >
              {{ activeModel.fullPageLabel }}
            </el-button>
          </div>
        </div>

        <ul v-else class="drilldown-account-list">
          <li
            v-for="item in displayedAccounts"
            :key="`acc-${item.id}`"
            class="drilldown-account-card lg-crystal-subrow"
            :class="`drilldown-account-card--${item.severity}`"
          >
            <div class="drilldown-account-card__top">
              <div class="drilldown-account-card__identity">
                <strong class="drilldown-account-card__name">{{ item.name }}</strong>
                <code class="drilldown-account-card__email">{{ item.email }}</code>
              </div>
              <div class="drilldown-account-card__badges">
                <span class="lg-badge lg-badge--info">{{ item.roleLabel }}</span>
                <span class="lg-badge" :class="badgeClass(item.severity)">{{ item.statusLabel }}</span>
                <span v-if="item.requiresManualAction" class="lg-badge lg-badge--err">
                  {{ tt("需人工处理", "Manual Action") }}
                </span>
              </div>
            </div>

            <p class="drilldown-account-card__reason">{{ item.reasonSummary }}</p>

            <div class="drilldown-account-card__meta">
              <span v-if="item.timestampRaw">
                {{ item.timestampKind }}：{{ formatTime(item.timestampRaw, { seconds: true }) }}
                <template v-if="item.durationText">（{{ item.durationText }}）</template>
              </span>
              <span v-else>{{ tt("暂无历史成功确认记录", "No prior confirmation timestamp") }}</span>
            </div>

            <ol v-if="item.manualGuidance?.length && (item.isProblem || expandedGuidance[item.id])" class="drilldown-guidance">
              <li v-for="(step, idx) in item.manualGuidance" :key="idx">{{ step }}</li>
            </ol>

            <div v-if="liveReadinessMap[item.id]" class="drilldown-live-check">
              <span class="lg-badge" :class="badgeClass(liveReadinessMap[item.id].severity || (liveReadinessMap[item.id].ok ? 'ok' : 'warn'))">
                {{ liveReadinessMap[item.id].badgeLabel || tt("实时核验", "Live Check") }}
              </span>
              <div class="drilldown-live-check__content">
                <span class="drilldown-live-check__text">{{ liveReadinessMap[item.id].text }}</span>
                <span v-if="liveReadinessMap[item.id].actionHint" class="drilldown-live-check__hint">
                  {{ liveReadinessMap[item.id].actionHint }}
                </span>
              </div>
            </div>

            <div class="drilldown-account-card__actions">
              <el-button size="small" type="primary" plain @click="navigateTo(item.detailRoute)">{{ tt("进入账号分区 ↗", "Open Account Section ↗") }}</el-button>
              <el-button v-if="item.deviceRoute" size="small" plain @click="navigateTo(item.deviceRoute)">{{ tt("设备诊断 ↗", "Device Doctor ↗") }}</el-button>
              <el-button v-if="item.canReadonlyVerify" size="small" plain :loading="Boolean(verifyingAccountMap[item.id])" @click="verifyAccountReadiness(item)">{{ tt("核验就绪状态", "Check Readiness") }}</el-button>
            </div>
          </li>
        </ul>
      </template>

      <!-- 2. 健康与自检总览 -->
      <template v-else-if="currentMode === 'health_overview' && activeModel">
        <section class="drilldown-block">
          <div class="drilldown-block__head">
            <h4>{{ tt("异常 / 冷备失活通道（点击查看具体账号）", "Abnormal / Standby Channels (Click for Accounts)") }}</h4>
            <button v-if="activeModel.keepaliveSummary.clickable" type="button" class="lg-badge drilldown-keepalive-btn lg-motion-press" :class="badgeClass(activeModel.keepaliveSummary.severity)" @click="drillIntoKeepaliveFromOverview">{{ activeModel.keepaliveSummary.label }} {{ activeModel.keepaliveSummary.pendingCount > 0 ? "→" : "↗" }}</button>
            <span v-else class="lg-badge" :class="badgeClass(activeModel.keepaliveSummary.severity)">{{ activeModel.keepaliveSummary.label }}</span>
          </div>

          <div v-if="activeModel.issueTiles.length > 0" class="drilldown-tile-list">
            <button
              v-for="tile in activeModel.issueTiles"
              :key="tile.key"
              type="button"
              class="drilldown-tile-row lg-crystal-subrow lg-motion-press"
              @click="drillIntoTileFromOverview(tile)"
            >
              <div class="drilldown-tile-row__main">
                <strong>{{ tile.label }}</strong>
                <span class="drilldown-tile-row__sub">{{ tile.subtitle }}</span>
              </div>
              <div class="drilldown-tile-row__right">
                <span class="lg-badge" :class="badgeClass(tile.primarySeverity || tile.severity)">{{ tile.statusLabel }}</span>
                <span v-if="tile.secondaryStatusLabel" class="lg-badge lg-badge--warn">{{ tile.secondaryStatusLabel }}</span>
                <span class="drilldown-tile-row__cta">{{ tt("查账号 →", "Accounts →") }}</span>
              </div>
            </button>
          </div>
          <p v-else class="drilldown-muted">{{ tt("全部 8 路协议与冷备通道均无异常或失活项。", "All 8 capability and standby channels are clean.") }}</p>
        </section>

        <section v-if="activeModel.keepaliveSummary.pendingCount > 0" class="drilldown-block" data-testid="keepalive-pending-section">
          <div class="drilldown-block__head">
            <h4>{{ tt(`网页自动保活待刷新账号 (${activeModel.keepaliveSummary.pendingCount})`, `Web Keepalive Pending Accounts (${activeModel.keepaliveSummary.pendingCount})`) }}</h4>
            <button type="button" class="drilldown-tab lg-motion-press" @click="drillIntoKeepaliveFromOverview">{{ tt("查看全部保活明细 →", "Inspect All Keepalive →") }}</button>
          </div>
          <ul v-if="activeModel.keepaliveSummary.pendingAccounts.length > 0" class="drilldown-compact-list">
            <li v-for="acc in activeModel.keepaliveSummary.pendingAccounts" :key="`ka-${acc.id}`" class="drilldown-compact-row lg-crystal-subrow">
              <div class="drilldown-compact-row__main">
                <strong>{{ acc.name }}</strong>
                <code>{{ acc.email }}</code>
                <span class="lg-badge" :class="badgeClass(acc.severity)">{{ acc.statusLabel }}</span>
                <span class="drilldown-compact-row__detail">{{ acc.reasonSummary }}</span>
              </div>
              <el-button size="small" type="primary" plain @click="navigateTo(acc.detailRoute)">{{ tt("定位账号 ↗", "Open ↗") }}</el-button>
            </li>
          </ul>
          <p v-else class="drilldown-muted">{{ tt("点击「查看全部保活明细」展开全部启用账号的网页保活状态与原因。", "Click Inspect All Keepalive to view per-account refresh status.") }}</p>
        </section>

        <section v-if="activeModel.attentionAccounts.length > 0" class="drilldown-block">
          <h4>{{ tt(`待关注账号 (${activeModel.attentionAccounts.length})`, `Attention Accounts (${activeModel.attentionAccounts.length})`) }}</h4>
          <ul class="drilldown-compact-list">
            <li v-for="att in activeModel.attentionAccounts" :key="`att-${att.id}`" class="drilldown-compact-row lg-crystal-subrow">
              <div class="drilldown-compact-row__main">
                <strong>{{ humanizeCockpitText(att.name, tt("未命名主号", "Unnamed")) }}</strong>
                <code>{{ att.email }}</code>
                <span class="drilldown-compact-row__detail">{{ humanizeCockpitText(att.detail || att.reason, "") }}</span>
              </div>
              <el-button size="small" type="primary" plain @click="navigateTo({ name: 'account-detail', params: { id: att.id } })">
                {{ tt("去处理 ↗", "Fix ↗") }}
              </el-button>
            </li>
          </ul>
        </section>

        <section v-if="activeModel.infraChecks.length > 0" class="drilldown-block">
          <h4>{{ tt("本地基础设施与运行自检项", "Infrastructure & Runtime Checks") }}</h4>
          <ul class="drilldown-compact-list">
            <li v-for="chk in activeModel.infraChecks" :key="chk.key" class="drilldown-compact-row lg-crystal-subrow">
              <div class="drilldown-compact-row__main">
                <span class="lg-badge" :class="badgeClass(chk.severity)">{{ chk.statusLabel }}</span>
                <strong>{{ chk.label }}</strong>
                <span v-if="chk.detail" class="drilldown-compact-row__detail">{{ chk.detail }}</span>
              </div>
              <el-button size="small" plain @click="navigateTo(chk.to)">
                {{ tt("查看 ↗", "Open ↗") }}
              </el-button>
            </li>
          </ul>
        </section>
      </template>

      <!-- 3. 后台任务明细 -->
      <template v-else-if="currentMode === 'telemetry_jobs' && activeModel">
        <section class="drilldown-block">
          <h4>{{ tt("按任务类型分布", "Queue Breakdown by Job Type") }}</h4>
          <ul v-if="activeModel.jobTypeRows.length > 0" class="drilldown-compact-list">
            <li v-for="row in activeModel.jobTypeRows" :key="row.key" class="drilldown-compact-row lg-crystal-subrow">
              <div class="drilldown-compact-row__main">
                <strong>{{ row.label }}</strong>
                <span class="drilldown-compact-row__detail">
                  {{ tt(`${row.running} 运行 · ${row.pending} 排队`, `${row.running} running · ${row.pending} queued`) }}
                  <template v-if="row.retrying > 0"> · {{ row.retrying }} {{ tt("重试中", "retrying") }}</template>
                  <template v-if="row.failed > 0"> · {{ row.failed }} {{ tt("失败", "failed") }}</template>
                </span>
              </div>
              <span class="lg-badge" :class="badgeClass(row.severity)">{{ row.total }}</span>
            </li>
          </ul>
          <p v-else class="drilldown-muted">{{ tt("当前无活跃或排队的分类任务记录。", "No active job-type entries reported.") }}</p>
        </section>

        <section v-if="activeModel.recentBatchJobs.length > 0" class="drilldown-block">
          <h4>{{ tt("最近批量任务", "Recent Batch Jobs") }}</h4>
          <ul class="drilldown-compact-list">
            <li v-for="job in activeModel.recentBatchJobs" :key="`job-${job.id}`" class="drilldown-compact-row lg-crystal-subrow">
              <div class="drilldown-compact-row__main">
                <span class="lg-badge" :class="badgeClass(job.severity)">{{ job.statusLabel }}</span>
                <strong>{{ job.kindLabel }} #{{ job.id }}</strong>
                <span class="drilldown-compact-row__detail">
                  {{ tt(`完成 ${job.completed}/${job.total}`, `${job.completed}/${job.total} done`) }}
                  <template v-if="job.failed > 0"> · {{ job.failed }} {{ tt("失败", "failed") }}</template>
                </span>
              </div>
              <el-button size="small" plain @click="navigateTo({ name: 'tasks' })">{{ tt("详情 ↗", "View ↗") }}</el-button>
            </li>
          </ul>
        </section>
      </template>

      <!-- 4. 设备节点与代理出口 -->
      <template v-else-if="currentMode === 'telemetry_nodes' && activeModel">
        <section class="drilldown-block">
          <h4>{{ tt("虚拟设备 Sidecar 节点", "Virtual Device Sidecar Nodes") }}</h4>
          <ul v-if="activeModel.nodes.length > 0" class="drilldown-compact-list">
            <li v-for="node in activeModel.nodes" :key="node.name" class="drilldown-compact-row lg-crystal-subrow">
              <div class="drilldown-compact-row__main">
                <span class="lg-badge" :class="badgeClass(node.severity)">{{ node.statusLabel }}</span>
                <strong>{{ node.name }}</strong>
                <span class="drilldown-compact-row__detail">
                  <template v-if="node.maxWorkers > 0">Worker {{ node.activeWorkers }}/{{ node.maxWorkers }}</template>
                  <template v-if="node.timeouts > 0"> · {{ tt(`超时 ${node.timeouts}`, `${node.timeouts} timeouts`) }}</template>
                  <template v-if="node.errorText"> · {{ node.errorText }}</template>
                </span>
              </div>
            </li>
          </ul>
          <p v-else class="drilldown-muted">{{ tt("未检测到外挂设备计算节点记录。", "No sidecar node diagnostics reported.") }}</p>
        </section>

        <section class="drilldown-block">
          <h4>{{ tt("代理与出口熔断状态", "Egress & Circuit Breaker Status") }}</h4>
          <ul v-if="activeModel.egressRows.length > 0" class="drilldown-compact-list">
            <li v-for="eg in activeModel.egressRows" :key="eg.key" class="drilldown-compact-row lg-crystal-subrow">
              <div class="drilldown-compact-row__main">
                <span class="lg-badge" :class="badgeClass(eg.severity)">{{ eg.statusLabel }}</span>
                <strong>{{ eg.key }}</strong>
                <span class="drilldown-compact-row__detail">
                  <template v-if="eg.failures > 0">{{ tt(`连续失败 ${eg.failures} 次`, `${eg.failures} failures`) }}</template>
                  <template v-if="eg.lastError"> · {{ eg.lastError }}</template>
                </span>
              </div>
            </li>
          </ul>
          <p v-else class="drilldown-muted">{{ tt("当前无异常或熔断出口记录。", "No egress circuit records reported.") }}</p>
        </section>

        <section v-if="activeModel.proxyAccounts.length > 0" class="drilldown-block">
          <h4>{{ tt(`已启用代理的账号 (${activeModel.proxyAccounts.length})`, `Proxy-Enabled Accounts (${activeModel.proxyAccounts.length})`) }}</h4>
          <ul class="drilldown-compact-list">
            <li v-for="acc in activeModel.proxyAccounts" :key="`proxy-${acc.id}`" class="drilldown-compact-row lg-crystal-subrow">
              <div class="drilldown-compact-row__main">
                <strong>{{ acc.name }}</strong>
                <code>{{ acc.email }}</code>
              </div>
              <el-button size="small" plain @click="navigateTo(acc.detailRoute)">
                {{ tt("检查代理 ↗", "Check Proxy ↗") }}
              </el-button>
            </li>
          </ul>
        </section>
      </template>
    </div>
  </el-drawer>
</template>

<script setup>
import { computed, onBeforeUnmount, onDeactivated, reactive, ref, shallowRef, watch } from "vue";
import { getAccountAutoLogin, getAccountPage, getAccountReadiness, listBatchJobs, listEgressHealth } from "../../api/admin.js";
import { invalidateApiCache } from "../../api/client.js";
import { emitApprovalChanged } from "../../composables/useApprovalRealtimeSync.js";
import RequestAlert from "../RequestAlert.vue";
import { liquidBadgeTone } from "../../composables/useLiquidMotion.js";
import { useI18n } from "../../i18n/index.js";
import { humanizeCockpitText } from "../../utils/cockpitAlertSemantics.js";
import { formatTime } from "../../utils/format.js";
import { buildCapabilityDrilldownModel, fetchRestrictedRetryDetails, resolveRestrictedRetryContext } from "../../utils/serviceDrilldown.js";
import {
  buildApsTelemetryDrilldown,
  buildHealthOverviewDrilldown,
  buildJobsTelemetryDrilldown,
  buildNodesTelemetryDrilldown,
  buildWebKeepaliveDrilldown,
  summarizeAccountLiveReadiness,
} from "../../utils/serviceDrilldownTelemetry.js";

const props = defineProps({
  modelValue: { type: Boolean, default: false },
  target: { type: Object, default: null },
  metrics: { type: Object, default: null },
  selfCheck: { type: Object, default: null },
  selfCheckState: { type: String, default: "ok" },
  tiles: { type: Array, default: () => [] },
  attentionAccounts: { type: Array, default: () => [] },
});

const emit = defineEmits(["update:modelValue", "navigate", "refresh-cockpit"]);
const { locale, tt } = useI18n();

const loading = ref(false);
const hasLoadedData = ref(false);
const loadError = ref(null);
const accountFilter = ref("problems");
const overrideTarget = ref(null);

const fetchedAccounts = ref([]);
const fetchedExpiringAccounts = ref([]);
const fetchedBatchJobs = ref([]);
const fetchedEgressItems = ref([]);

const expandedGuidance = reactive({});
const verifyingAccountMap = reactive({});
const liveReadinessMap = reactive({});
const restrictedContextMap = shallowRef({});

let activeAbortController = null;
let loadSeq = 0;

const effectiveTarget = computed(() => overrideTarget.value || props.target || { mode: "health_overview" });
const currentMode = computed(() => effectiveTarget.value?.mode || "health_overview");
const canGoBackOverview = computed(() => Boolean(overrideTarget.value && props.target?.mode === "health_overview"));
const isAccountListMode = computed(() => currentMode.value === "capability" || currentMode.value === "telemetry_aps" || currentMode.value === "web_keepalive");

function badgeClass(severity) {
  return liquidBadgeTone(severity);
}

const enabledAttentionAccounts = computed(() =>
  (Array.isArray(props.attentionAccounts) ? props.attentionAccounts : []).filter(
    (acc) => acc && acc.enabled !== false && acc.enabled !== 0,
  ),
);
const enabledFetchedAccounts = computed(() =>
  (Array.isArray(fetchedAccounts.value) ? fetchedAccounts.value : []).filter(
    (acc) => acc && acc.enabled !== false && acc.enabled !== 0,
  ),
);
const enabledFetchedExpiringAccounts = computed(() =>
  (Array.isArray(fetchedExpiringAccounts.value) ? fetchedExpiringAccounts.value : []).filter(
    (acc) => acc && acc.enabled !== false && acc.enabled !== 0,
  ),
);

const activeModel = computed(() => {
  void locale.value;
  const target = effectiveTarget.value;
  if (!target) return null;
  if (target.mode === "capability") {
    const freshTile = (props.tiles || []).find((t) => t.key === target.tile?.key) || target.tile || {};
    return buildCapabilityDrilldownModel({
      tile: freshTile,
      accounts: enabledFetchedAccounts.value,
      attentionAccounts: enabledAttentionAccounts.value,
      selfCheck: props.selfCheck,
      restrictedContextById: restrictedContextMap.value,
    });
  }
  if (target.mode === "telemetry_aps") {
    return buildApsTelemetryDrilldown({
      metrics: props.metrics,
      accounts: enabledFetchedAccounts.value,
      expiringAccounts: enabledFetchedExpiringAccounts.value,
      attentionAccounts: enabledAttentionAccounts.value,
    });
  }
  if (target.mode === "telemetry_jobs") {
    return buildJobsTelemetryDrilldown({
      metrics: props.metrics,
      batchJobs: fetchedBatchJobs.value,
    });
  }
  if (target.mode === "telemetry_nodes") {
    return buildNodesTelemetryDrilldown({
      metrics: props.metrics,
      egressItems: fetchedEgressItems.value,
      accounts: enabledFetchedAccounts.value,
    });
  }
  if (target.mode === "web_keepalive") {
    return buildWebKeepaliveDrilldown({
      selfCheck: props.selfCheck,
      selfCheckState: props.selfCheckState,
      accounts: enabledFetchedAccounts.value,
    });
  }
  return buildHealthOverviewDrilldown({
    selfCheck: props.selfCheck,
    selfCheckState: props.selfCheckState,
    tiles: props.tiles,
    attentionAccounts: enabledAttentionAccounts.value,
    accounts: enabledFetchedAccounts.value,
  });
});

const drawerTitle = computed(() => activeModel.value?.title || tt("服务与状态明细", "Service Health Details"));

const displayedAccounts = computed(() => {
  if (!isAccountListMode.value || !activeModel.value) return [];
  return accountFilter.value === "problems" ? activeModel.value.problemAccounts : activeModel.value.accounts;
});

async function collectAllCapabilityAccounts(baseQuery, signal) {
  const PAGE_SIZE = 100;
  const MAX_PAGES = 10;
  const all = [];
  const seen = new Set();
  let offset = 0;

  for (let page = 0; page < MAX_PAGES; page += 1) {
    if (signal?.aborted) break;
    const res = await getAccountPage({ limit: PAGE_SIZE, offset, ...baseQuery }, { signal, bypassCache: true });
    if (signal?.aborted) break;
    const items = Array.isArray(res?.items) ? res.items : [];
    for (const item of items) {
      const idKey = item?.id != null ? String(item.id) : "";
      if (idKey && seen.has(idKey)) continue;
      if (idKey) seen.add(idKey);
      all.push(item);
    }
    const total = Number(res?.total);
    const hasMore =
      typeof res?.hasMore === "boolean"
        ? res.hasMore
        : Number.isFinite(total) && total >= 0
          ? offset + items.length < total
          : items.length >= PAGE_SIZE;
    if (!hasMore || items.length === 0) break;
    offset += items.length;
  }
  return all;
}

function resetLiveCheckState() {
  for (const key of Object.keys(liveReadinessMap)) delete liveReadinessMap[key];
  for (const key of Object.keys(verifyingAccountMap)) delete verifyingAccountMap[key];
  restrictedContextMap.value = {};
}

async function enrichRestrictedAccounts(capabilityKey, seq, signal) {
  const candidates = (activeModel.value?.problemAccounts || [])
    .filter((item) => item?.id != null && item.issueKind === "signin_restricted" && (!item.nextRetryAt || item.autoLoginEnabled === null))
    .slice(0, 20);
  if (!candidates.length || typeof fetchRestrictedRetryDetails !== "function") return;
  const nextContexts = {};
  await Promise.allSettled(
    candidates.map(async (item) => {
      const account = fetchedAccounts.value.find((acc) => String(acc?.id) === String(item.id)) || null;
      const { context } = await fetchRestrictedRetryDetails({
        accountId: item.id,
        capabilityKey,
        account,
        getReadiness: typeof getAccountReadiness === "function" ? getAccountReadiness : null,
        getAutoLogin: typeof getAccountAutoLogin === "function" ? getAccountAutoLogin : null,
        signal,
      });
      if (context) nextContexts[String(item.id)] = context;
    }),
  );
  if (seq === loadSeq && !signal?.aborted) restrictedContextMap.value = { ...restrictedContextMap.value, ...nextContexts };
}

async function loadDrilldownData() {
  const target = effectiveTarget.value;
  if (!props.modelValue || !target) return;

  activeAbortController?.abort();
  const controller = new AbortController();
  activeAbortController = controller;
  const seq = ++loadSeq;

  loading.value = true;
  loadError.value = null;
  hasLoadedData.value = false;
  resetLiveCheckState();

  try {
    if (target.mode === "capability" && target.tile?.key) {
      const items = await collectAllCapabilityAccounts(
        { capability: target.tile.key, capabilityState: "all" },
        controller.signal,
      );
      if (seq !== loadSeq || controller.signal.aborted) return;
      fetchedAccounts.value = items;
      hasLoadedData.value = true;
      accountFilter.value = activeModel.value?.problemAccounts?.length > 0 ? "problems" : "all";
      void enrichRestrictedAccounts(target.tile.key, seq, controller.signal);
    } else if (target.mode === "telemetry_aps") {
      const needExpiring = Number(props.metrics?.aps?.expiring_soon) > 0;
      const [allRes, expRes] = await Promise.allSettled([
        collectAllCapabilityAccounts({ capability: "device_aps", capabilityState: "all" }, controller.signal),
        needExpiring ? collectAllCapabilityAccounts({ apsExpiring: true }, controller.signal) : Promise.resolve([]),
      ]);
      if (seq !== loadSeq || controller.signal.aborted) return;
      if (allRes.status === "fulfilled") fetchedAccounts.value = allRes.value;
      else loadError.value = allRes.reason;
      fetchedExpiringAccounts.value = expRes.status === "fulfilled" ? expRes.value : [];
      hasLoadedData.value = true;
      accountFilter.value = activeModel.value?.problemAccounts?.length > 0 ? "problems" : "all";
    } else if (target.mode === "telemetry_jobs") {
      try {
        const res = await listBatchJobs({ limit: 8 }, { signal: controller.signal, bypassCache: true });
        if (seq !== loadSeq || controller.signal.aborted) return;
        fetchedBatchJobs.value = Array.isArray(res?.items) ? res.items : Array.isArray(res) ? res : [];
      } catch (err) {
        if (seq !== loadSeq || controller.signal.aborted) return;
        if (err?.name !== "AbortError") fetchedBatchJobs.value = [];
      }
      hasLoadedData.value = true;
    } else if (target.mode === "telemetry_nodes") {
      const [egressRes, accountsRes] = await Promise.allSettled([
        listEgressHealth({ signal: controller.signal, bypassCache: true }),
        collectAllCapabilityAccounts({}, controller.signal),
      ]);
      if (seq !== loadSeq || controller.signal.aborted) return;
      fetchedEgressItems.value = egressRes.status === "fulfilled" ? egressRes.value : [];
      fetchedAccounts.value = accountsRes.status === "fulfilled" ? accountsRes.value : [];
      if (egressRes.status === "rejected" && egressRes.reason?.name !== "AbortError") {
        loadError.value = egressRes.reason;
      }
      hasLoadedData.value = true;
    } else if (target.mode === "web_keepalive") {
      const items = await collectAllCapabilityAccounts({}, controller.signal);
      if (seq !== loadSeq || controller.signal.aborted) return;
      fetchedAccounts.value = items;
      hasLoadedData.value = true;
      accountFilter.value = activeModel.value?.problemAccounts?.length > 0 ? "problems" : "all";
    } else if (target.mode === "health_overview") {
      const pending = Math.max(0, Number(props.selfCheck?.web_keepalive_total_count || 0) - Number(props.selfCheck?.web_keepalive_active_count || 0));
      const hasBackendPending = Array.isArray(props.selfCheck?.web_keepalive_pending_accounts) && props.selfCheck.web_keepalive_pending_accounts.length > 0;
      if (pending > 0 && !hasBackendPending) {
        try {
          const items = await collectAllCapabilityAccounts({}, controller.signal);
          if (seq !== loadSeq || controller.signal.aborted) return;
          fetchedAccounts.value = items;
        } catch (err) {
          if (seq !== loadSeq || controller.signal.aborted) return;
          if (err?.name !== "AbortError") fetchedAccounts.value = [];
        }
      }
      hasLoadedData.value = true;
    } else {
      hasLoadedData.value = true;
    }
  } catch (err) {
    if (seq === loadSeq && err?.name !== "AbortError") {
      loadError.value = err;
      hasLoadedData.value = true;
    }
  } finally {
    if (seq === loadSeq) loading.value = false;
  }
}

async function verifyAccountReadiness(item) {
  const signal = activeAbortController?.signal;
  if (!signal || signal.aborted || !item?.id || verifyingAccountMap[item.id]) return;
  const seq = loadSeq;
  verifyingAccountMap[item.id] = true;
  try {
    const [readiness, autoLogin] = await Promise.all([
      getAccountReadiness(item.id, { signal, bypassCache: true }),
      typeof getAccountAutoLogin === "function" ? getAccountAutoLogin(item.id, { signal, bypassCache: true }).catch(() => null) : Promise.resolve(null),
    ]);
    if (seq !== loadSeq) return;
    const rawAccount = fetchedAccounts.value.find((acc) => String(acc?.id) === String(item.id)) || null;
    const capabilityKey = item.capabilityKey || activeModel.value?.capabilityKey || "";
    if (item.issueKind === "signin_restricted" && typeof resolveRestrictedRetryContext === "function") {
      restrictedContextMap.value = { ...restrictedContextMap.value, [String(item.id)]: resolveRestrictedRetryContext({ focus: rawAccount?.capabilityFocus, account: rawAccount, readiness, capabilityKey, autoLogin }) };
    }
    liveReadinessMap[item.id] = summarizeAccountLiveReadiness(readiness, { capabilityKey, account: rawAccount, autoLogin });
    invalidateApiCache({ path: "/dashboard" });
    invalidateApiCache({ path: "/system" });
    emit("refresh-cockpit");
    emitApprovalChanged({ source: "cockpit-drilldown", accountId: item.id });
  } catch (err) {
    if (seq !== loadSeq) return;
    liveReadinessMap[item.id] = {
      ok: false,
      severity: "err",
      status: "error",
      badgeLabel: tt("实时核验：请求失败", "Live Check: Failed"),
      text: humanizeCockpitText(err?.message, tt("实时核验请求失败，请进入账号详情排查", "Readiness check failed")),
      actionHint: "",
      steps: [],
    };
  } finally {
    if (seq === loadSeq) verifyingAccountMap[item.id] = false;
  }
}

function reloadCurrent({ refreshParent = false } = {}) {
  if (refreshParent) {
    invalidateApiCache({ path: "/dashboard" });
    invalidateApiCache({ path: "/system" });
    emit("refresh-cockpit");
    emitApprovalChanged({ source: "cockpit-drilldown" });
  }
  void loadDrilldownData();
}

function drillIntoTileFromOverview(tile) {
  overrideTarget.value = { mode: "capability", tile };
  void loadDrilldownData();
}
function drillIntoKeepaliveFromOverview() {
  overrideTarget.value = { mode: "web_keepalive" };
  void loadDrilldownData();
}

function returnToOverview() {
  overrideTarget.value = null;
  void loadDrilldownData();
}

function stopDrilldown() {
  if (!activeAbortController) return;
  loadSeq += 1;
  activeAbortController.abort();
  activeAbortController = null;
  loading.value = false;
}

function handleVisibleChange(visible) {
  if (!visible) {
    stopDrilldown();
    overrideTarget.value = null;
  }
  emit("update:modelValue", visible);
}

function navigateTo(location) {
  if (!location) return;
  handleVisibleChange(false);
  emit("navigate", location);
}

watch(
  () => [props.modelValue, props.target],
  ([visible]) => {
    overrideTarget.value = null;
    if (visible) {
      fetchedAccounts.value = [];
      fetchedExpiringAccounts.value = [];
      fetchedBatchJobs.value = [];
      fetchedEgressItems.value = [];
      void loadDrilldownData();
    } else {
      stopDrilldown();
    }
  },
  { immediate: true },
);

onDeactivated(() => {
  if (props.modelValue) handleVisibleChange(false);
});
onBeforeUnmount(stopDrilldown);
</script>

<style scoped>
.drilldown-body { display: flex; flex-direction: column; gap: 14px; min-width: 0; }
.drilldown-toolbar { display: flex; align-items: center; justify-content: space-between; flex-wrap: wrap; gap: 10px; }
.drilldown-toolbar__meta, .drilldown-toolbar__actions { display: flex; align-items: center; flex-wrap: wrap; gap: 8px; min-width: 0; }
.drilldown-toolbar__sub { font-size: 12px; color: var(--lg-text-subtle); }
.drilldown-diagnosis { display: flex; flex-direction: column; gap: 6px; padding: 12px 14px; border-radius: 12px; border: 1px solid var(--lg-row-border); background: var(--lg-row-bg); }
.drilldown-diagnosis--err { border-color: var(--lg-err-rim); background: var(--lg-err-bg); }
.drilldown-diagnosis--warn { border-color: var(--lg-warn-rim); background: var(--lg-warn-bg); }
.drilldown-diagnosis--ok { border-color: var(--lg-ok-rim); background: var(--lg-ok-bg); }
.drilldown-diagnosis__title { font-size: 13.5px; font-weight: 680; color: var(--lg-text-strong); }
.drilldown-diagnosis__body { margin: 0; font-size: 12.5px; line-height: 1.55; color: var(--lg-text-body); }
.drilldown-diagnosis__meta { margin: 0; font-size: 11.5px; color: var(--lg-text-subtle); }
.drilldown-stats { display: grid; grid-template-columns: repeat(4, minmax(0, 1fr)); gap: 8px; }
.drilldown-stat { display: flex; flex-direction: column; gap: 3px; padding: 10px 12px; border-radius: 10px; background: var(--lg-row-bg); border: 1px solid var(--lg-row-border); }
.drilldown-stat__label { font-size: 11.5px; color: var(--lg-text-subtle); }
.drilldown-stat__val { font-size: 16px; font-weight: 720; color: var(--lg-text-strong); }
.drilldown-tone--ok { color: var(--lg-ok-fg); }
.drilldown-tone--warn { color: var(--lg-warn-fg); }
.drilldown-tone--err { color: var(--lg-err-fg); }
.drilldown-tone--info { color: var(--lg-text-strong); }
.drilldown-section-head { display: flex; align-items: center; justify-content: space-between; flex-wrap: wrap; gap: 8px; }
.drilldown-filter-tabs { display: inline-flex; align-items: center; gap: 6px; flex-wrap: wrap; }
.drilldown-tab { min-height: 30px; padding: 4px 11px; border-radius: 9px; border: 1px solid var(--lg-row-border); background: var(--lg-row-bg); color: var(--lg-text-body); font-size: 12px; font-weight: 620; cursor: pointer; }
.drilldown-tab.is-active { border-color: var(--lg-info-rim); background: var(--lg-chip-glass-bg); color: var(--lg-text-strong); }
.drilldown-keepalive-btn { cursor: pointer; font: inherit; transition: opacity 140ms ease, border-color 140ms ease; }
.drilldown-keepalive-btn:hover { opacity: 0.9; border-color: var(--lg-info-rim); }
.drilldown-count-hint, .drilldown-muted { font-size: 12px; color: var(--lg-text-subtle); margin: 0; }
.drilldown-empty { display: flex; flex-direction: column; align-items: flex-start; gap: 10px; padding: 16px; border-radius: 12px; background: var(--lg-row-bg); border: 1px solid var(--lg-row-border); }
.drilldown-empty__title { margin: 0; font-size: 13px; font-weight: 600; color: var(--lg-text-strong); }
.drilldown-empty__actions { display: flex; align-items: center; flex-wrap: wrap; gap: 8px; }
.drilldown-account-list, .drilldown-compact-list { list-style: none; margin: 0; padding: 0; display: flex; flex-direction: column; gap: 10px; }
.drilldown-account-card { display: flex; flex-direction: column; gap: 8px; padding: 13px 14px; border-radius: 12px; background: var(--lg-row-bg); border: 1px solid var(--lg-row-border); }
.drilldown-account-card--err { border-color: var(--lg-err-rim); }
.drilldown-account-card--warn { border-color: var(--lg-warn-rim); }
.drilldown-account-card__top { display: flex; align-items: flex-start; justify-content: space-between; flex-wrap: wrap; gap: 8px; }
.drilldown-account-card__identity { display: flex; align-items: center; flex-wrap: wrap; gap: 6px 8px; min-width: 0; }
.drilldown-account-card__name { font-size: 13.5px; font-weight: 670; color: var(--lg-text-strong); }
.drilldown-account-card__email { font-size: 12px; color: var(--lg-text-body); word-break: break-all; }
.drilldown-account-card__badges { display: inline-flex; align-items: center; flex-wrap: wrap; gap: 5px; }
.drilldown-account-card__reason { margin: 0; font-size: 12.5px; line-height: 1.5; color: var(--lg-text-body); }
.drilldown-account-card__meta { font-size: 11.5px; color: var(--lg-text-subtle); }
.drilldown-guidance { margin: 0; padding: 8px 12px 8px 26px; border-radius: 9px; background: var(--lg-chip-glass-bg); border: 1px solid var(--lg-row-border); font-size: 12px; line-height: 1.55; color: var(--lg-text-body); display: flex; flex-direction: column; gap: 4px; }
.drilldown-live-check { display: flex; align-items: flex-start; flex-wrap: wrap; gap: 6px 8px; font-size: 12px; color: var(--lg-text-body); }
.drilldown-live-check__content { display: flex; flex-direction: column; gap: 2px; min-width: 0; flex: 1 1 220px; }
.drilldown-live-check__hint { font-size: 11.5px; color: var(--lg-text-subtle); }
.drilldown-account-card__actions { display: flex; align-items: center; flex-wrap: wrap; gap: 8px; padding-top: 2px; }
.drilldown-block { display: flex; flex-direction: column; gap: 10px; }
.drilldown-block h4 { margin: 0; font-size: 13px; font-weight: 660; color: var(--lg-text-strong); }
.drilldown-block__head { display: flex; align-items: center; justify-content: space-between; flex-wrap: wrap; gap: 8px; }
.drilldown-tile-list { display: flex; flex-direction: column; gap: 8px; }
.drilldown-tile-row { display: flex; align-items: center; justify-content: space-between; flex-wrap: wrap; gap: 8px 12px; width: 100%; padding: 11px 13px; border-radius: 10px; background: var(--lg-row-bg); border: 1px solid var(--lg-row-border); text-align: left; cursor: pointer; color: var(--lg-text-strong); }
.drilldown-tile-row:hover { background: var(--lg-row-hover-bg); border-color: var(--lg-chip-glass-rim); }
.drilldown-tile-row__main { display: flex; flex-direction: column; gap: 2px; min-width: 0; }
.drilldown-tile-row__sub { font-size: 11.5px; color: var(--lg-text-subtle); }
.drilldown-tile-row__right { display: inline-flex; align-items: center; flex-wrap: wrap; gap: 6px; }
.drilldown-tile-row__cta { font-size: 12px; font-weight: 640; color: var(--primary); }
.drilldown-compact-row { display: flex; align-items: center; justify-content: space-between; flex-wrap: wrap; gap: 8px 12px; padding: 10px 12px; border-radius: 10px; background: var(--lg-row-bg); border: 1px solid var(--lg-row-border); }
.drilldown-compact-row__main { display: flex; align-items: center; flex-wrap: wrap; gap: 6px 8px; min-width: 0; font-size: 12.5px; color: var(--lg-text-strong); }
.drilldown-compact-row__detail { font-size: 12px; color: var(--lg-text-body); }
.drilldown-loading { padding: 8px 0; }
@media (max-width: 640px) {
  .drilldown-stats { grid-template-columns: repeat(2, minmax(0, 1fr)); }
  .drilldown-toolbar { align-items: flex-start; }
  .drilldown-account-card__actions :deep(.el-button) { margin-left: 0; }
}
:global(html body .el-drawer.service-drilldown-drawer::before) { z-index: 1 !important; pointer-events: none !important; }
:global(html body .el-drawer.service-drilldown-drawer .el-drawer__header) {
  position: relative; z-index: 4; isolation: isolate; margin-bottom: 0;
  background: transparent !important; border-bottom: 1px solid var(--border);
}
:global(html body .el-drawer.service-drilldown-drawer .el-drawer__body) {
  position: relative; z-index: 4; isolation: isolate; background: transparent !important;
}
</style>
