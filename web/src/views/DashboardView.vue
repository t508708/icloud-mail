<template>
  <section class="page-stack cockpit-page" aria-labelledby="cockpit-section-title">
    <div class="cockpit-ambient" aria-hidden="true" />

    <header
      v-liquid-specular
      v-liquid-lens="{ preset: 'nav', scale: 64, bezel: 28, specular: 0.44 }"
      :data-tone="posture.tone === 'lg-badge--err' ? 'err' : posture.tone === 'lg-badge--warn' ? 'warn' : posture.tone === 'lg-badge--ok' ? 'ok' : 'info'"
      class="lg-surface lg-tier-1 lg-sdf-lens lg-conic-rim lg-crystal-bar cockpit-masthead"
    >
      <div class="cockpit-masthead__status">
        <h2 id="cockpit-section-title" class="cockpit-masthead__title">{{ t("dashboard.title") }}</h2>
        <button
          type="button"
          class="lg-badge lg-motion-state lg-motion-press cockpit-posture-badge"
          :class="[posture.tone, { 'is-loading': initialLoading }]"
          :disabled="initialLoading || !summary"
          :aria-label="tt('点击查看服务与连接状态自检明细', 'Inspect service & connection health details')"
          @click="openHealthOverviewDrilldown"
        >
          <span v-if="summary && posture.ok" class="lg-pulse-dot" aria-hidden="true" />{{ initialLoading ? t("common.loading") : posture.text }}
        </button>
        <span v-if="summary" class="cockpit-masthead__clock lg-tabular">
          {{ updatedClockText }} · {{ streamSyncModeLabel }}
        </span>
      </div>
      <div class="cockpit-masthead__actions">
        <button
          v-if="summary && totalActionableCount > 0"
          type="button"
          class="cockpit-todo-pill cockpit-todo-pill--warn lg-tabular lg-motion-press"
          :aria-label="actionableAriaLabel"
          @click="jumpToPrioritySection"
        >
          <span aria-hidden="true">⚡</span>
          <span>{{ actionableButtonLabel }}</span>
        </button>
        <span
          v-else-if="summary && posture.ok && !matrixHealth.standbyDegradedChannelCount"
          class="cockpit-todo-pill cockpit-todo-pill--ok"
          role="status"
        >
          <span class="lg-pulse-dot" aria-hidden="true" />
          <span>{{ mastheadSteadyPillLabel }}</span>
        </span>
        <el-button v-if="canManageGlobalAccount" size="small" type="primary" :icon="Plus" @click="goTo({ name: 'account-new' })">
          {{ t("nav.newAccount") }}
        </el-button>
        <el-tooltip :content="t('dashboard.refreshNow')" placement="bottom">
          <el-button size="small" :icon="Refresh" circle :loading="loading" :aria-label="t('dashboard.refreshNow')" @click="handleManualRefresh()" />
        </el-tooltip>
      </div>
    </header>

    <div v-if="initialLoading" class="cockpit-skeleton">
      <GlassSkeleton variant="kpi-grid" :count="3" :label="t('common.loading')" />
    </div>
    <div v-else-if="loadError && !summary" class="lg-surface lg-crystal-panel cockpit-error">
      <RequestAlert :error="loadError" />
      <el-button :icon="Refresh" @click="handleManualRefresh()">{{ t("common.refresh") }}</el-button>
    </div>

    <template v-else-if="summary">
      <RequestAlert v-if="loadError" :error="loadError" closable @close="loadError = null" />
      <div
        v-if="antiBanAlertSummary.visible"
        class="lg-crystal-panel lg-conic-rim cockpit-antiban-banner"
        :class="antiBanAlertSummary.panicStop ? 'cockpit-antiban-banner--err' : 'cockpit-antiban-banner--warn'"
        role="alert"
      >
        <div class="cockpit-antiban-banner__content">
          <strong>
            {{ antiBanAlertSummary.panicStop ? t("securitySec.antiBan.bannerTitlePanic") : t("securitySec.antiBan.bannerTitleAlert") }}
          </strong>
          <span class="cockpit-antiban-banner__meta lg-tabular">
            <template v-if="antiBanAlertSummary.panicStop">{{ t("securitySec.antiBan.bannerDescPanic") }} · </template>
            {{ t("securitySec.antiBan.bannerStats", { frozen: antiBanAlertSummary.frozenCount, breakers: antiBanAlertSummary.breakerCount }) }}
          </span>
        </div>
        <div class="cockpit-antiban-banner__actions">
          <el-button size="small" :type="antiBanAlertSummary.panicStop ? 'danger' : 'warning'" plain @click="goTo({ name: 'security', query: { tab: 'antiban' } })">
            {{ t("securitySec.antiBan.bannerGoAntiBan") }}
          </el-button>
          <el-button v-if="antiBanAlertSummary.frozenCount > 0 || antiBanAlertSummary.breakerCount > 0" size="small" plain @click="goTo({ name: 'observability', query: { tab: 'egress' } })">
            {{ t("securitySec.antiBan.bannerGoEgress") }}
          </el-button>
        </div>
      </div>
      <CockpitKpiPlatters
        :accounts="accounts"
        :aliases="aliases"
        :pool="pool"
        :archive="archive"
        :gc-loading="gcLoading"
        :can-manage-account="canManageGlobalAccount"
        :format-bytes="formatBytes"
        :stagger-index="1"
        @run-gc="runArchiveGc"
      />
      <aside
        v-if="showCommunityBanner"
        class="lg-crystal-panel lg-conic-rim cockpit-community-strip"
        :aria-label="t('community.dashboardTitle')"
      >
        <div class="cockpit-community-strip__copy">
          <span class="lg-badge lg-badge--info">{{ t("community.loginCardBadge") }}</span>
          <div class="cockpit-community-strip__text">
            <strong>{{ t("community.dashboardTitle") }}</strong>
            <span>{{ t("community.dashboardDesc") }}</span>
          </div>
        </div>
        <div class="cockpit-community-strip__actions">
          <a
            class="cockpit-community-pill cockpit-community-pill--qq lg-motion-press"
            :href="community.qq.url"
            target="_blank"
            rel="noopener noreferrer"
          >
            <span class="lg-tabular">QQ {{ community.qq.number }}</span>
            <span aria-hidden="true">↗</span>
          </a>
          <a
            class="cockpit-community-pill cockpit-community-pill--tg lg-motion-press"
            :href="community.telegram.url"
            target="_blank"
            rel="noopener noreferrer"
          >
            <span>Telegram</span>
            <span aria-hidden="true">↗</span>
          </a>
          <button
            type="button"
            class="cockpit-community-pill cockpit-community-pill--ghost lg-motion-press"
            @click="openCommunityDialog({ source: 'dashboard' })"
          >
            {{ t("community.loginScanBtn") }}
          </button>
          <button
            v-if="accounts.total > 0"
            type="button"
            class="cockpit-community-strip__close"
            :title="t('community.dashboardDismiss')"
            :aria-label="t('community.dashboardDismiss')"
            @click="dismissCommunityBanner"
          >
            ×
          </button>
        </div>
      </aside>
      <div
        id="cockpit-priority-section"
        ref="prioritySectionRef"
        class="cockpit-priority-anchor"
        tabindex="-1"
      >
        <CockpitPriorityStack
          :attention-accounts="attentionAccounts"
          :abnormal-capabilities="abnormalCapabilityTargets"
          :pending-challenges="pendingChallengesList"
          :unattributed-messages="unattributedMessagesList"
          :pending-challenges-count="countsState.challengesCount"
          :pending-challenges-text="countsState.challengesText"
          :unattributed-count="countsState.unattributedCount"
          :unattributed-text="countsState.unattributedText"
          :total-actionable-count="totalActionableCount"
          :total-badge-text="countsState.totalBadgeText"
          :degraded-notice="countsState.degradedNotice"
          :standby-sleep-channels="matrixHealth.standbyChannelCount || 0"
          :scheduled-jobs-count="scheduledJobsCount"
          @navigate="goTo"
        />
      </div>

      <div class="cockpit-workbench">
        <div class="cockpit-workbench__left">
          <div
            v-if="abnormalCapabilityTargets.length > 0"
            class="lg-crystal-panel cockpit-capability-drillbar"
            role="region"
            :aria-label="tt('问题快速定位', 'Quick jump')"
          >
            <span class="cockpit-capability-drillbar__label">{{ tt("待查看项：", "Check items:") }}</span>
            <button
              v-for="target in abnormalCapabilityTargets"
              :key="target.key"
              type="button"
              class="cockpit-capability-chip lg-motion-press"
              :class="target.severity === 'err' ? 'cockpit-capability-chip--err' : 'cockpit-capability-chip--warn'"
              @click="openCapabilityDrilldown(target.tile)"
            >
              <span>{{ target.text }}</span>
              <span aria-hidden="true">↗</span>
            </button>
          </div>
          <CockpitCapabilityMatrix
            :metrics="metrics"
            :self-check="selfCheck"
            :self-check-state="selfCheckState"
            :attention-count="attentionAccounts.length"
            :degraded-notice="matrixNotice"
            :stagger-index="2"
            @inspect-tile="openCapabilityDrilldown"
            @inspect-health="openHealthOverviewDrilldown"
            @inspect-telemetry="openTelemetryDrilldown"
          />
        </div>
        <CockpitEventRiver
          :events="activeStreamItems"
          :event-groups="eventGroups"
          :paused="activeStreamPaused"
          :buffered-count="activeStreamBufferedCount"
          :fresh-uids="activeStreamFreshUids"
          :connection-state="activeStreamConnectionState"
          :throughput="calibratedThroughput"
          :degraded-notice="cockpitStream.degradedNotice.value"
          :stagger-index="3"
          @toggle-pause="cockpitStream.togglePause()"
        >
          <template #pulse>
            <CockpitThroughputPulse
              :throughput="calibratedThroughput"
              :connection-state="activeStreamConnectionState"
            />
          </template>
        </CockpitEventRiver>
      </div>
      <CockpitServiceDrilldownDrawer
        v-model="drilldownOpen"
        :target="drilldownTarget"
        :metrics="metrics"
        :self-check="selfCheck"
        :self-check-state="selfCheckState"
        :tiles="capabilityTiles"
        :attention-accounts="attentionAccounts"
        @navigate="goTo"
        @refresh-cockpit="loadCockpit({ silent: true })"
      />
    </template>
  </section>
</template>

<script setup>
import { Plus, Refresh } from "@element-plus/icons-vue";
import { computed, inject, onActivated, onBeforeUnmount, onDeactivated, onMounted, ref, shallowRef, watch } from "vue";
import { useRouter } from "vue-router";

import { getAntiBanOverview, getDashboardSummary, getSystemMetrics, getSystemSelfCheck, listAuthChallenges, listUnattributedMessages, runArchiveGC } from "../api/admin.js";
import { onSwrRevalidate } from "../api/client.js";
import CockpitCapabilityMatrix from "../components/cockpit/CockpitCapabilityMatrix.vue";
import CockpitEventRiver from "../components/cockpit/CockpitEventRiver.vue";
import CockpitKpiPlatters from "../components/cockpit/CockpitKpiPlatters.vue";
import CockpitPriorityStack from "../components/cockpit/CockpitPriorityStack.vue";
import CockpitServiceDrilldownDrawer from "../components/cockpit/CockpitServiceDrilldownDrawer.vue";
import CockpitThroughputPulse from "../components/cockpit/CockpitThroughputPulse.vue";
import GlassSkeleton from "../components/common/GlassSkeleton.vue";
import RequestAlert from "../components/RequestAlert.vue";
import { reportIslandActivity } from "../stores/activityIsland.js";
import { setPendingApprovalNotificationCount } from "../stores/notifications.js";
import { COCKPIT_STREAM_STATES, useRealtimeCockpitStream } from "../composables/cockpit/useRealtimeCockpitStream.js";
import { useApprovalViewAutoRefresh } from "../composables/useApprovalRealtimeSync.js";
import { useCommunityDialog } from "../composables/useCommunityDialog.js";
import { buildCapabilityHeatmap, vLiquidSpecular } from "../composables/useLiquidMotion.js";
import { getCommunityConfig } from "../config/community.js";
import { useI18n } from "../i18n/index.js";
import { useAuth } from "../stores/auth.js";
import { createActionLock, createLatestRequestGate } from "../utils/asyncState.js";
import { CAPABILITY_META, resolveCapabilityTileRoute } from "../utils/capabilityNavigation.js";
import {
  calibrateThroughputWithAlerts,
  partitionCockpitEvents,
  resolveConsistentCockpitCounts,
  resolveConsistentCockpitPosture,
  summarizeCapabilityMatrixHealth,
} from "../utils/cockpitAlertSemantics.js";
import { showRequestError, successMessage } from "../utils/feedback.js";
import { formatTime } from "../utils/format.js";
import { createLiveRefresh } from "../utils/liveRefresh.js";

defineOptions({ name: "DashboardView" });

const PAGE_PROBE_LIMIT = 8;
const router = useRouter();
const auth = useAuth();
const { locale, t, tt } = useI18n();
const { openCommunityDialog } = useCommunityDialog();
const community = getCommunityConfig();
const COMMUNITY_MUTE_KEY = "icloud_community_banner_mute_until";
function isCommunityBannerMuted() {
  try {
    const until = Number(globalThis.localStorage?.getItem(COMMUNITY_MUTE_KEY) || 0);
    return Number.isFinite(until) && until > Date.now();
  } catch {
    return false;
  }
}
const communityBannerMuted = ref(isCommunityBannerMuted());
const showCommunityBanner = computed(() => accounts.value.total === 0 || !communityBannerMuted.value);
function dismissCommunityBanner() {
  communityBannerMuted.value = true;
  try {
    globalThis.localStorage?.setItem(COMMUNITY_MUTE_KEY, String(Date.now() + 14 * 86_400_000));
  } catch {
    // ignore storage errors
  }
}
const canManageGlobalAccount = computed(() => auth.canAccount(0, "manage_account"));

const summary = shallowRef(null);
const metrics = shallowRef(null), selfCheck = shallowRef(null), selfCheckState = ref("loading"), countsState = shallowRef(resolveConsistentCockpitCounts());
const pendingChallengesList = shallowRef([]), unattributedMessagesList = shallowRef([]);
const antiBanOverview = shallowRef(null);
const antiBanAlertSummary = computed(() => {
  const data = antiBanOverview.value;
  if (!data || typeof data !== "object") {
    return { visible: false, panicStop: false, frozenCount: 0, breakerCount: 0 };
  }
  const panicStop = Boolean(data.panic_stop ?? data.policy?.panic_stop);
  const frozenList = Array.isArray(data.frozen_accounts) ? data.frozen_accounts : [];
  const breakers = Array.isArray(data.active_breakers) ? data.active_breakers : (Array.isArray(data.egress_breakers) ? data.egress_breakers : []);
  const riskOrOpenBreakers = breakers.filter((b) => Boolean(b?.tripped_by_risk || (b?.state && b.state !== "closed")));
  const visible = panicStop || frozenList.length > 0 || riskOrOpenBreakers.length > 0;
  return { visible, panicStop, frozenCount: frozenList.length, breakerCount: riskOrOpenBreakers.length };
});
const matrixNotice = ref("");
const loading = ref(true);
const hasLoadedOnce = ref(false);
const gcLoading = ref(false);
const loadError = ref(null);
const prioritySectionRef = ref(null);
const drilldownOpen = ref(false), drilldownTarget = ref(null);
const initialLoading = computed(() => !summary.value && !loadError.value && (loading.value || !hasLoadedOnce.value));

const injectedCockpitStream = inject("sharedCockpitStream", null);
const ownsCockpitStream = !injectedCockpitStream;
const cockpitStream = injectedCockpitStream || useRealtimeCockpitStream({ maxItems: 36, windowMinutes: 15, pollIntervalMs: 30_000 });
const isViewActive = ref(true);
const streamItemsSnapshot = shallowRef(cockpitStream.items.value);
const streamFreshUidsSnapshot = shallowRef(cockpitStream.freshUids.value);
const streamBufferedCountSnapshot = ref(cockpitStream.bufferedCount.value);
const streamPausedSnapshot = ref(cockpitStream.paused.value);
const streamConnectionStateSnapshot = ref(cockpitStream.connectionState.value);
const streamThroughputSnapshot = shallowRef(cockpitStream.throughput.value);
const activeStreamItems = computed(() => isViewActive.value ? cockpitStream.items.value : streamItemsSnapshot.value);
const activeStreamFreshUids = computed(() => isViewActive.value ? cockpitStream.freshUids.value : streamFreshUidsSnapshot.value);
const activeStreamBufferedCount = computed(() => isViewActive.value ? cockpitStream.bufferedCount.value : streamBufferedCountSnapshot.value);
const activeStreamPaused = computed(() => isViewActive.value ? cockpitStream.paused.value : streamPausedSnapshot.value);
const activeStreamConnectionState = computed(() => isViewActive.value ? cockpitStream.connectionState.value : streamConnectionStateSnapshot.value);
const activeStreamThroughput = computed(() => isViewActive.value ? cockpitStream.throughput.value : streamThroughputSnapshot.value);
const syncStreamSnapshot = () => {
  streamItemsSnapshot.value = cockpitStream.items.value;
  streamFreshUidsSnapshot.value = cockpitStream.freshUids.value;
  streamBufferedCountSnapshot.value = cockpitStream.bufferedCount.value;
  streamPausedSnapshot.value = cockpitStream.paused.value;
  streamConnectionStateSnapshot.value = cockpitStream.connectionState.value;
  streamThroughputSnapshot.value = cockpitStream.throughput.value;
};
watch([cockpitStream.items, cockpitStream.freshUids, cockpitStream.bufferedCount, cockpitStream.paused, cockpitStream.connectionState, cockpitStream.throughput], () => {
  if (isViewActive.value) syncStreamSnapshot();
});
const eventGroups = computed(() => {
  void locale.value;
  return partitionCockpitEvents(activeStreamItems.value);
});
const calibratedThroughput = computed(() =>
  calibrateThroughputWithAlerts(activeStreamThroughput.value),
);
const loadGate = createLatestRequestGate();
const actionLock = createActionLock();
let summaryAbortController = null;
let viewActive = true;
let wasDeactivated = false;

function toNonNegInt(value) {
  const num = Number(value);
  return Number.isFinite(num) && num >= 0 ? Math.trunc(num) : 0;
}

function formatBytes(value) {
  const bytes = Number(value);
  if (!Number.isFinite(bytes) || bytes <= 0) return "0 B";
  const units = ["B", "KB", "MB", "GB", "TB"];
  let size = bytes;
  let unitIndex = 0;
  while (size >= 1024 && unitIndex < units.length - 1) {
    size /= 1024;
    unitIndex += 1;
  }
  if (unitIndex === 0) return `${Math.trunc(size)} B`;
  const decimals = unitIndex >= 3 ? 2 : 1;
  return `${size.toFixed(decimals).replace(/\.0+$/, "")} ${units[unitIndex]}`;
}

const accounts = computed(() => {
  const raw = summary.value?.accounts || {};
  const webConnected = toNonNegInt(raw.apple_web_connected);
  const sc = selfCheckState.value !== "unavailable" ? selfCheck.value : null;
  const hasSelfCheckKeepalive =
    sc && sc.web_keepalive_active_count != null && sc.web_keepalive_total_count != null;
  const hasSummaryKeepalive =
    (raw.web_keepalive_active != null || raw.web_keepalive_ready != null) &&
    (raw.web_keepalive_total != null || raw.web_keepalive_enabled != null);
  const keepaliveReady = hasSelfCheckKeepalive
    ? toNonNegInt(sc.web_keepalive_active_count)
    : hasSummaryKeepalive
      ? toNonNegInt(raw.web_keepalive_active ?? raw.web_keepalive_ready)
      : null;
  const keepaliveTotal = hasSelfCheckKeepalive
    ? toNonNegInt(sc.web_keepalive_total_count)
    : hasSummaryKeepalive
      ? toNonNegInt(raw.web_keepalive_total ?? raw.web_keepalive_enabled)
      : null;
  return {
    total: toNonNegInt(raw.total),
    enabled: toNonNegInt(raw.enabled),
    disabled: toNonNegInt(raw.disabled),
    imap_healthy: toNonNegInt(raw.imap_healthy),
    imap_auth_paused: toNonNegInt(raw.imap_auth_paused),
    apple_web_connected: webConnected,
    apple_account_connected: toNonNegInt(raw.apple_account_connected),
    web_keepalive_ready: keepaliveReady,
    web_keepalive_total: keepaliveTotal,
    web_keepalive_enabled: keepaliveTotal,
    auto_create_enabled: toNonNegInt(raw.auto_create_enabled),
    proxy_enabled: toNonNegInt(raw.proxy_enabled),
  };
});

const aliases = computed(() => {
  const raw = summary.value?.aliases || {};
  return {
    total: toNonNegInt(raw.total),
    enabled: toNonNegInt(raw.enabled),
    with_mail: toNonNegInt(raw.with_mail),
    with_mail_24h: toNonNegInt(raw.with_mail_24h),
    created_last_hour: toNonNegInt(raw.created_last_hour),
    created_today: toNonNegInt(raw.created_today),
  };
});

const pool = computed(() => {
  const raw = summary.value?.pool || {};
  return {
    available: toNonNegInt(raw.available),
    leased: toNonNegInt(raw.leased),
    used: toNonNegInt(raw.used),
    paused: toNonNegInt(raw.paused),
    excluded_or_unpooled: toNonNegInt(raw.excluded_or_unpooled),
    shared_links: toNonNegInt(raw.shared_links),
    projects_total: toNonNegInt(raw.projects_total),
    projects_enabled: toNonNegInt(raw.projects_enabled),
  };
});

const archive = computed(() => {
  const raw = summary.value?.archive || {};
  return {
    content_bytes: toNonNegInt(raw.content_bytes),
    content_limit: toNonNegInt(raw.content_limit),
    message_count: toNonNegInt(raw.message_count),
    evicted_count: toNonNegInt(raw.evicted_count),
  };
});

const attentionAccounts = computed(() => {
  const items = summary.value?.attention_accounts;
  return (Array.isArray(items) ? items : []).filter((item) => item && item.enabled !== false && item.enabled !== 0);
});

const formattedGeneratedAt = computed(() => formatTime(summary.value?.generated_at, { seconds: true }));
const updatedClockText = computed(() =>
  locale.value === "en-US" ? `Updated ${formattedGeneratedAt.value}` : `更新于 ${formattedGeneratedAt.value}`,
);
const streamSyncModeLabel = computed(() =>
  activeStreamConnectionState.value === COCKPIT_STREAM_STATES.LIVE_SSE
    ? t("dashboard.liveConnected")
    : t("dashboard.livePolling"),
);

const totalActionableCount = computed(() => countsState.value.totalCount);
const actionablePillCountText = computed(() =>
  countsState.value.anyCapped ? `${totalActionableCount.value}+` : String(totalActionableCount.value),
);
const actionableButtonLabel = computed(() =>
  tt(`${actionablePillCountText.value} 项待处理 · 查看`, `${actionablePillCountText.value} action items · View`),
);
const actionableAriaLabel = computed(() =>
  tt(
    `${actionablePillCountText.value} 项待处理，点击查看待办处置区`,
    `${actionablePillCountText.value} action items, jump to action section`,
  ),
);

const matrixHealth = computed(() => {
  void locale.value;
  return summarizeCapabilityMatrixHealth({
    metrics: metrics.value,
    selfCheck: selfCheck.value,
    selfCheckState: selfCheckState.value,
    attentionCount: attentionAccounts.value.length,
  });
});
const scheduledJobsCount = computed(() => {
  const jobs = metrics.value?.jobs;
  if (!jobs || typeof jobs !== "object") return 0;
  if (jobs.scheduled_periodic != null) return toNonNegInt(jobs.scheduled_periodic);
  if (jobs.scheduled != null) return toNonNegInt(jobs.scheduled);
  return Math.max(0, toNonNegInt(jobs.pending) - toNonNegInt(jobs.queued_due ?? jobs.due_pending));
});
const posture = computed(() => {
  void locale.value;
  return resolveConsistentCockpitPosture({
    attentionCount: attentionAccounts.value.length,
    counts: countsState.value,
    matrixHealth: matrixHealth.value,
    selfCheck: selfCheck.value,
    selfCheckState: selfCheckState.value,
  });
});
const hasStandbyOrIdleChannels = computed(
  () =>
    (matrixHealth.value.standbyChannelCount || 0) > 0 ||
    Boolean(matrixHealth.value.standbyOnly) ||
    matrixHealth.value.allChannelsActive === false,
);
const mastheadSteadyPillLabel = computed(() =>
  hasStandbyOrIdleChannels.value ? tt("核心正常", "Core Healthy") : tt("运行平稳", "All Clear"),
);

function resolveAttentionFocusQuery(reason) {
  const code = String(reason || "").trim();
  if (code === "apple_auth_required") return { section: "mail", focus: "web" };
  if (code === "auto_login_action") return { section: "aps", focus: "aps" };
  if (code === "apple_store_login" || code === "store_auth_required") return { section: "icloud-plus", focus: "store" };
  if (code === "capability_action_required") return { section: "mail", focus: "web" };
  return { section: "mail", focus: "connection" };
}

const capabilityTiles = computed(() => {
  void locale.value;
  return metrics.value?.capabilities ? buildCapabilityHeatmap(metrics.value, selfCheck.value) : [];
});

const abnormalCapabilityTargets = computed(() => {
  void locale.value;
  if (!capabilityTiles.value.length) return [];
  const singleAccount = attentionAccounts.value.length === 1 ? attentionAccounts.value[0] : null;
  return capabilityTiles.value
    .filter((tile) => tile.broken > 0 || tile.recovering > 0 || tile.standbyDegraded || tile.companionStandbyDegraded)
    .map((tile) => {
      const meta = CAPABILITY_META[tile.key];
      const affectedCount = tile.broken + tile.recovering;
      const countKnown = !tile.roleCountsAmbiguous && tile.brokenCountKnown !== false && tile.recoveringCountKnown !== false;
      if (singleAccount && !tile.standby && countKnown && !tile.companionStandbyDegraded && affectedCount === 1 && tile.key !== "device_aps") {
        return {
          key: tile.key,
          severity: tile.severity,
          standby: false,
          tile,
          text: `${tile.label} · ${singleAccount.email}`,
          to: { name: "account-detail", params: { id: singleAccount.id }, query: { section: meta?.detailSection || "mail", focus: meta?.detailFocus || tile.key } },
        };
      }
      const alertSummary = tile.secondaryStatusLabel ? `${tile.statusLabel} · ${tile.secondaryStatusLabel}` : tile.statusLabel;
      return {
        key: tile.key,
        severity: tile.standby ? "warn" : tile.severity,
        standby: Boolean(tile.standby),
        tile,
        text: `${tile.label} (${alertSummary})`,
        to: resolveCapabilityTileRoute(tile),
      };
    });
});

function openCapabilityDrilldown(tile) {
  if (!tile) return;
  drilldownTarget.value = { mode: "capability", tile };
  drilldownOpen.value = true;
}
function openHealthOverviewDrilldown() {
  if (initialLoading.value || !summary.value) return;
  drilldownTarget.value = { mode: "health_overview" };
  drilldownOpen.value = true;
}
function openTelemetryDrilldown(kind) {
  const mode = kind === "aps" ? "telemetry_aps" : kind === "jobs" ? "telemetry_jobs" : "telemetry_nodes";
  drilldownTarget.value = { mode };
  drilldownOpen.value = true;
}

function enrichAccountDrilldownLocation(location) {
  if (!location || typeof location !== "object" || location.name !== "account-detail") return location;
  if (location.query?.focus) return location;
  const targetId = String(location.params?.id || "");
  const matched = attentionAccounts.value.find((item) => String(item?.id) === targetId);
  if (!matched) return location;
  return {
    ...location,
    query: { ...resolveAttentionFocusQuery(matched.reason), ...(location.query || {}) },
  };
}

function goTo(location) {
  void router.push(enrichAccountDrilldownLocation(location));
}

function jumpToPrioritySection() {
  const hasChallenges = countsState.value.challengesCount > 0;
  const hasUnattributed = countsState.value.unattributedCount > 0;
  const attCount = attentionAccounts.value.length;
  if (hasChallenges && !hasUnattributed && attCount === 0) {
    goTo({ name: "approvals", query: { status: "pending" } });
    return;
  }
  if (hasUnattributed && !hasChallenges && attCount === 0) {
    goTo({ name: "inbox", query: { tab: "unattributed" } });
    return;
  }
  if (attCount === 1 && !hasChallenges && !hasUnattributed) {
    const only = attentionAccounts.value[0];
    goTo({
      name: "account-detail",
      params: { id: only.id },
      query: { ...resolveAttentionFocusQuery(only.reason) },
    });
    return;
  }
  const coreTargets = abnormalCapabilityTargets.value.filter((item) => !item.standby);
  if (attCount === 0 && !hasChallenges && !hasUnattributed && coreTargets.length === 1) {
    openCapabilityDrilldown(coreTargets[0].tile);
    return;
  }
  const el = prioritySectionRef.value;
  if (el && typeof el.scrollIntoView === "function") {
    const prefersReduced =
      typeof globalThis.matchMedia === "function" &&
      globalThis.matchMedia("(prefers-reduced-motion: reduce)").matches;
    el.scrollIntoView({ behavior: prefersReduced ? "auto" : "smooth", block: "start" });
    el.focus?.({ preventScroll: true });
    return;
  }
  if (hasChallenges) goTo({ name: "approvals", query: { status: "pending" } });
  else if (hasUnattributed) goTo({ name: "inbox", query: { tab: "unattributed" } });
  else if (attCount > 0) goTo({ name: "account-detail", params: { id: attentionAccounts.value[0].id } });
}

function handleManualRefresh() {
  void loadCockpit();
  void cockpitStream.refresh();
}

async function loadCockpit({ silent = false } = {}) {
  const ticket = loadGate.begin("cockpit-load");
  summaryAbortController?.abort();
  const abortController = new AbortController();
  summaryAbortController = abortController;
  const signal = abortController.signal;
  if (!silent) { loading.value = true; loadError.value = null; }

  try {
    const probeLimit = PAGE_PROBE_LIMIT + 1;
    const [summaryRes, metricsRes, selfCheckRes, challengesRes, unattributedRes, antiBanRes] = await Promise.allSettled([
      getDashboardSummary({ signal, bypassCache: true }), getSystemMetrics({ signal, bypassCache: true }), getSystemSelfCheck({ signal, bypassCache: true }),
      listAuthChallenges({ status: "pending", limit: probeLimit }, { signal, bypassCache: true }),
      listUnattributedMessages({ status: "pending", limit: probeLimit }, { signal, bypassCache: true }),
      getAntiBanOverview({ signal, bypassCache: true }),
    ]);

    if (!viewActive || !loadGate.isCurrent(ticket, "cockpit-load")) return false;
    if (summaryRes.status === "rejected") {
      if (summaryRes.reason?.name !== "AbortError" && !silent) {
        loadError.value = summaryRes.reason;
        hasLoadedOnce.value = true;
      }
      return false;
    }

    const nextSummary = summaryRes.value || {};
    const nextAttentionList = Array.isArray(nextSummary.attention_accounts) ? nextSummary.attention_accounts : [];
    const metricsOk = metricsRes.status === "fulfilled";
    const selfCheckOk = selfCheckRes.status === "fulfilled";
    const isDegradingReject = (res) =>
      res.status === "rejected" &&
      res.reason?.name !== "AbortError" &&
      Number(res.reason?.status) !== 403;
    const metricsFailed = isDegradingReject(metricsRes);
    const selfCheckFailed = isDegradingReject(selfCheckRes);
    const challengesFailed = isDegradingReject(challengesRes);
    const unattributedFailed = isDegradingReject(unattributedRes);
    const antiBanFailed = isDegradingReject(antiBanRes);
    const failedSubsystems = [
      metricsFailed ? tt("运行指标", "metrics") : "",
      selfCheckFailed ? tt("系统自检", "self-check") : "",
      challengesFailed ? tt("待办验证", "approvals") : "",
      unattributedFailed ? tt("待归属邮件", "unattributed mail") : "",
      antiBanFailed ? tt("防封控态势", "anti-ban") : "",
    ].filter(Boolean);

    // Pair metrics & selfCheck atomically so standby/channel counts never flip between mismatched snapshots (#9)
    let nextMetrics = metrics.value;
    let nextSelfCheck = selfCheck.value;
    let nextSelfCheckState = selfCheckState.value;
    let nextMatrixNotice = "";

    if (metricsOk && selfCheckOk) {
      nextMetrics = metricsRes.value || {};
      nextSelfCheck = selfCheckRes.value || {};
      nextSelfCheckState = "ok";
    } else if (metricsOk && !nextMetrics) {
      nextMetrics = metricsRes.value || {};
      nextSelfCheckState = nextSelfCheck ? "stale" : "unavailable";
    } else if (selfCheckOk && !nextSelfCheck) {
      nextSelfCheck = selfCheckRes.value || {};
      nextSelfCheckState = "ok";
    } else {
      if (!selfCheckOk && selfCheckRes.reason?.name !== "AbortError") {
        nextSelfCheckState = nextSelfCheck ? "stale" : "unavailable";
      }
      if (!metricsOk && metricsRes.reason?.name !== "AbortError") {
        nextMatrixNotice = nextMetrics
          ? tt("指标刷新受限，当前展示最近快照。", "Metrics refresh limited; showing latest snapshot.")
          : tt("暂未开放底层指标采集。", "Underlying metrics unavailable for current role.");
      }
    }

    if (failedSubsystems.length > 0) {
      nextSelfCheckState = nextSelfCheck ? "stale" : "unavailable";
      nextMatrixNotice = tt(
        `部分数据刷新失败（${failedSubsystems.join("、")}），当前为降级快照，请稍后刷新确认。`,
        `Partial refresh failed (${failedSubsystems.join(", ")}); showing degraded snapshot.`,
      );
    }

    const challengesValue = challengesRes.status === "fulfilled" ? challengesRes.value : null;
    const unattributedValue = unattributedRes.status === "fulfilled" ? unattributedRes.value : null;
    const nextChallengesList =
      challengesRes.status === "fulfilled"
        ? (Array.isArray(challengesValue?.items) ? challengesValue.items.slice(0, PAGE_PROBE_LIMIT) : [])
        : pendingChallengesList.value;
    const nextUnattributedList =
      unattributedRes.status === "fulfilled"
        ? (Array.isArray(unattributedValue) ? unattributedValue.slice(0, PAGE_PROBE_LIMIT) : [])
        : unattributedMessagesList.value;

    const nextCounts = resolveConsistentCockpitCounts({
      attentionCount: nextAttentionList.length,
      metrics: nextMetrics,
      metricsOk: Boolean(nextMetrics),
      selfCheck: nextSelfCheck,
      challengesRes: challengesValue,
      challengesOk: challengesRes.status === "fulfilled",
      unattributedRes: unattributedValue,
      unattributedOk: unattributedRes.status === "fulfilled",
      pageLimit: PAGE_PROBE_LIMIT,
    });

    // Atomic state commit
    summary.value = nextSummary;
    metrics.value = nextMetrics;
    selfCheck.value = nextSelfCheck;
    selfCheckState.value = nextSelfCheckState;
    matrixNotice.value = nextMatrixNotice;
    pendingChallengesList.value = nextChallengesList;
    unattributedMessagesList.value = nextUnattributedList;
    if (antiBanRes.status === "fulfilled" && antiBanRes.value) {
      antiBanOverview.value = antiBanRes.value;
    } else if (antiBanRes.status === "rejected" && antiBanRes.reason?.status === 403) {
      antiBanOverview.value = null;
    } else if (antiBanFailed && antiBanOverview.value) {
      antiBanOverview.value = { ...antiBanOverview.value, _stale: true };
    }
    countsState.value = nextCounts;
    setPendingApprovalNotificationCount(nextCounts.challengesCount);
    hasLoadedOnce.value = true;
    loadError.value = null;
    return true;
  } finally {
    if (summaryAbortController === abortController && loadGate.isCurrent(ticket, "cockpit-load")) {
      loading.value = false;
      hasLoadedOnce.value = true;
    }
    if (summaryAbortController === abortController) summaryAbortController = null;
  }
}

async function runArchiveGc() {
  if (!canManageGlobalAccount.value || !actionLock.acquire("archive-gc")) return;
  gcLoading.value = true;
  reportIslandActivity({
    id: "cockpit-archive-gc",
    kind: "sync",
    status: "running",
    label: tt("正在清理邮件归档缓存…", "Cleaning archive cache…"),
    progressPct: 35,
  });
  try {
    const result = await runArchiveGC(auth.state.csrfToken);
    if (!viewActive) return;
    if (result?.archive && summary.value) summary.value = { ...summary.value, archive: result.archive };
    const tempFiles = toNonNegInt(result?.cleaned_temp_files), sessions = toNonNegInt(result?.cleaned_sessions);
    const currentBytes = formatBytes(result?.archive?.content_bytes ?? archive.value.content_bytes);
    reportIslandActivity({
      id: "cockpit-archive-gc",
      kind: "sync",
      status: "done",
      label: tt("归档清理已完成", "Archive cleanup done"),
      progressPct: 100,
    });
    successMessage(
      tt(
        `已清理 ${tempFiles} 个临时文件、${sessions} 个过期会话，当前归档 ${currentBytes}。`,
        `Cleaned ${tempFiles} temp files and ${sessions} expired sessions. Archive: ${currentBytes}.`,
      ),
      3600,
    );
    void loadCockpit({ silent: true });
    void cockpitStream.refresh();
  } catch (error) {
    reportIslandActivity({ id: "cockpit-archive-gc", status: "failed" });
    if (viewActive) showRequestError(error, tt("清理缓存失败，请稍后重试。", "Failed to clean cache. Please try again."));
  } finally {
    actionLock.release("archive-gc");
    if (viewActive) gcLoading.value = false;
  }
}

function handleLocaleChange() {
  if (!viewActive) return;
  void loadCockpit({ silent: true });
  void cockpitStream.refresh();
}

const liveRefresh = createLiveRefresh(() => loadCockpit({ silent: true }), { intervalMs: 30_000 });
useApprovalViewAutoRefresh(() => { if (viewActive) return loadCockpit({ silent: true }); }, { ignoreSources: ["cockpit"] });
let stopSwrRevalidate = null;
function handleSwrRevalidate(payload) {
  if (!viewActive) return;
  if (/\/(?:dashboard|system|challenges|accounts|observability)(?:\/|\?|$)/i.test(String(payload?.path || ""))) {
    void loadCockpit({ silent: true });
  }
}
onMounted(() => {
  viewActive = true;
  isViewActive.value = true;
  stopSwrRevalidate = onSwrRevalidate(handleSwrRevalidate);
  if (typeof window !== "undefined") window.addEventListener("icloud:locale-change", handleLocaleChange);
  void loadCockpit();
  void cockpitStream.start();
  liveRefresh.start({ immediate: false });
});
onActivated(() => {
  viewActive = true;
  isViewActive.value = true;
  syncStreamSnapshot();
  if (!wasDeactivated) return;
  wasDeactivated = false;
  void loadCockpit({ silent: Boolean(summary.value) });
  void cockpitStream.start();
  liveRefresh.start({ immediate: false });
});
onDeactivated(() => {
  viewActive = false;
  syncStreamSnapshot();
  isViewActive.value = false;
  wasDeactivated = true;
  loadGate.invalidate();
  summaryAbortController?.abort();
  if (ownsCockpitStream) cockpitStream.stop();
  liveRefresh.stop();
});
onBeforeUnmount(() => {
  viewActive = false;
  isViewActive.value = false;
  stopSwrRevalidate?.();
  stopSwrRevalidate = null;
  if (typeof window !== "undefined") window.removeEventListener("icloud:locale-change", handleLocaleChange);
  loadGate.deactivate();
  summaryAbortController?.abort();
  if (ownsCockpitStream) cockpitStream.stop();
  liveRefresh.stop();
});
</script>

<style scoped>
.cockpit-page { position: relative; gap: 16px; }
.cockpit-ambient { display: none !important; background: none !important; }
.cockpit-masthead { display: flex; align-items: center; justify-content: space-between; flex-wrap: wrap; gap: 10px 16px; padding: 12px 18px; border-radius: var(--lg-radius-lg, 16px); }
.cockpit-masthead__status { display: flex; align-items: center; flex-wrap: wrap; gap: 8px 10px; min-width: 0; }
.cockpit-masthead__title { display: inline-flex; align-items: center; padding: 3px 10px; border-radius: 8px; background: var(--lg-chip-glass-bg); border: 1px solid var(--lg-chip-glass-rim); font-size: 12.5px; font-weight: 660; color: var(--lg-text-strong); }
.cockpit-posture-badge { min-width: 88px; justify-content: center; cursor: pointer; font-family: inherit; }
.cockpit-posture-badge:disabled { cursor: default; }
.cockpit-posture-badge.is-loading { border-style: dashed; animation: cockpit-badge-pulse 1.5s ease-in-out infinite; }
@keyframes cockpit-badge-pulse { 0%, 100% { opacity: 0.92; } 50% { opacity: 0.55; } }
.cockpit-masthead__clock { font-size: 12px; font-weight: 540; color: var(--lg-text-body); }
.cockpit-masthead__actions { display: flex; align-items: center; flex-wrap: wrap; gap: 8px; }
.cockpit-todo-pill { display: inline-flex; align-items: center; gap: 6px; min-height: 28px; padding: 3px 10px; border-radius: 10px; font-size: 12px; font-weight: 650; white-space: nowrap; }
.cockpit-todo-pill--warn { border: 1px solid var(--lg-warn-rim); background: var(--lg-warn-bg); color: var(--lg-warn-fg); cursor: pointer; }
.cockpit-todo-pill--ok { border: 1px solid var(--lg-ok-rim); background: var(--lg-ok-bg); color: var(--lg-ok-fg); }
.cockpit-priority-anchor { scroll-margin-top: 84px; outline: none; }
.cockpit-skeleton, .cockpit-error { padding: 20px; border-radius: var(--lg-radius-lg, 16px); }
.cockpit-workbench { display: grid; grid-template-columns: minmax(0, 7fr) minmax(0, 5fr); gap: 16px; align-items: start; }
.cockpit-workbench__left { display: flex; flex-direction: column; gap: 12px; min-width: 0; }
.cockpit-capability-drillbar { display: flex; align-items: center; flex-wrap: wrap; gap: 8px; padding: 10px 14px; border-radius: 12px; }
.cockpit-capability-drillbar__label { font-size: 12px; font-weight: 650; color: var(--lg-text-body); }
.cockpit-capability-chip { display: inline-flex; align-items: center; gap: 5px; padding: 4px 10px; border-radius: 8px; font-size: 12px; font-weight: 650; cursor: pointer; }
.cockpit-capability-chip--err { border: 1px solid var(--lg-err-rim); background: var(--lg-err-bg); color: var(--lg-err-fg); }
.cockpit-capability-chip--warn { border: 1px solid var(--lg-warn-rim); background: var(--lg-warn-bg); color: var(--lg-warn-fg); }
.cockpit-antiban-banner {
  display: flex;
  align-items: center;
  justify-content: space-between;
  flex-wrap: wrap;
  gap: 10px 14px;
  padding: 12px 16px;
  border-radius: 14px;
}
.cockpit-antiban-banner--err {
  border: 1px solid var(--lg-err-rim);
  background: var(--lg-err-bg);
  color: var(--lg-err-fg);
}
.cockpit-antiban-banner--warn {
  border: 1px solid var(--lg-warn-rim);
  background: var(--lg-warn-bg);
  color: var(--lg-warn-fg);
}
.cockpit-antiban-banner__content {
  display: flex;
  flex-direction: column;
  gap: 2px;
  min-width: 0;
}
.cockpit-antiban-banner__content strong { font-size: 13.5px; font-weight: 700; }
.cockpit-antiban-banner__meta { font-size: 12.5px; opacity: 0.92; }
.cockpit-antiban-banner__actions { display: flex; align-items: center; flex-wrap: wrap; gap: 8px; }
.cockpit-community-strip {
  display: flex;
  align-items: center;
  justify-content: space-between;
  flex-wrap: wrap;
  gap: 10px 14px;
  padding: 12px 16px;
  border-radius: 14px;
}
.cockpit-community-strip__copy {
  display: flex;
  align-items: center;
  flex-wrap: wrap;
  gap: 8px 10px;
  min-width: 0;
  flex: 1 1 320px;
}
.cockpit-community-strip__text {
  display: flex;
  flex-direction: column;
  gap: 2px;
  min-width: 0;
}
.cockpit-community-strip__text strong {
  font-size: 13.5px;
  font-weight: 700;
  color: var(--lg-text-strong, var(--text));
}
.cockpit-community-strip__text span {
  font-size: 12.5px;
  color: var(--lg-text-subtle, var(--text-secondary));
}
.cockpit-community-strip__actions {
  display: flex;
  align-items: center;
  flex-wrap: wrap;
  gap: 8px;
}
.cockpit-community-pill {
  display: inline-flex;
  align-items: center;
  gap: 5px;
  min-height: 30px;
  padding: 0 11px;
  border-radius: 999px;
  font-size: 12px;
  font-weight: 650;
  text-decoration: none;
  white-space: nowrap;
  cursor: pointer;
  border: 1px solid transparent;
}
.cockpit-community-pill--qq {
  background: linear-gradient(135deg, #007aff 0%, #0284c7 100%);
  color: #ffffff;
}
.cockpit-community-pill--tg {
  background: linear-gradient(135deg, #229ed9 0%, #0ea5e9 100%);
  color: #ffffff;
}
.cockpit-community-pill--ghost {
  background: var(--lg-chip-glass-bg, var(--lg-row-bg));
  border-color: var(--lg-chip-glass-rim, var(--lg-row-border));
  color: var(--lg-text-strong, var(--text));
}
.cockpit-community-pill:hover { filter: brightness(1.06); }
.cockpit-community-strip__close {
  width: 26px;
  height: 26px;
  border-radius: 999px;
  border: 1px solid var(--lg-row-border, var(--border));
  background: transparent;
  color: var(--lg-text-subtle, var(--text-secondary));
  font-size: 15px;
  line-height: 1;
  cursor: pointer;
}
.cockpit-community-strip__close:hover {
  color: var(--lg-text-strong, var(--text));
  background: var(--lg-row-bg);
}
@media (max-width: 1240px) { .cockpit-workbench { grid-template-columns: minmax(0, 1fr); } }
@media screen and (max-width: 1100px) { .cockpit-ambient { display: none !important; background: none !important; } }
@media (max-width: 680px) { .cockpit-masthead { padding: 12px 16px; } }
</style>
