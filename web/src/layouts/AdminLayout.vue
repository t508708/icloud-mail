<template>
  <div class="admin-shell">
    <div class="admin-shell__frame" aria-hidden="true" />
    <a class="skip-link" href="#main-content">{{ t("common.skipToContent") }}</a>
    <AdminSidebar
      mode="desktop"
      :entries="sidebarEntries"
      :active-section="activeSection"
    />

    <el-drawer
      v-model="drawerOpen"
      class="mobile-drawer admin-mobile-nav-drawer lg-drawer-surface"
      direction="ltr"
      size="min(84vw, 280px)"
      :with-header="false"
      :title="tt('后台导航', 'Navigation')"
      append-to-body
    >
      <AdminSidebar
        mode="drawer"
        :entries="sidebarEntries"
        :active-section="activeSection"
        @navigate="drawerOpen = false"
        @close="drawerOpen = false"
      >
        <template #after-brand>
          <SystemVersionBadge class="drawer-version" @click="drawerOpen = false" />
        </template>
      </AdminSidebar>
    </el-drawer>

    <div class="admin-main">
      <header
        ref="topbarEl"
        v-liquid-lens="{ preset: 'topbar', scale: 156, bezel: 26, radius: 0, specular: 0.46, maxWidthPx: 2560, maxHeightPx: 132, maxAreaPx: 340000 }"
        class="admin-topbar lg-crystal-bar lg-sdf-lens lg-conic-rim"
      >
        <el-button
          class="admin-menu-button"
          :icon="Menu"
          :aria-label="t('common.openNav')"
          :aria-expanded="drawerOpen"
          aria-controls="mobile-admin-navigation"
          circle
          @click="drawerOpen = true"
        />
        <div class="admin-topbar__copy">
          <h1>{{ page.title }}</h1>
          <span v-if="page.subtitle" class="admin-topbar__subtitle">{{ page.subtitle }}</span>
        </div>
        <div class="admin-topbar__tools">
          <span id="admin-topbar-mobile-backtop" class="admin-topbar__mobile-backtop-slot" />
          <SystemVersionBadge class="topbar-version" />
          <button
            type="button"
            class="topbar-cmdk-trigger lg-conic-rim"
            :aria-label="t('topbar.searchAria')"
            @click="commandPaletteOpen = true"
          >
            <el-icon class="topbar-cmdk-trigger__icon" aria-hidden="true"><Search /></el-icon>
            <span class="topbar-cmdk-trigger__text">{{ t("topbar.searchPlaceholder") }}</span>
            <kbd class="topbar-cmdk-trigger__kbd" aria-hidden="true">⌘K</kbd>
          </button>

          <button
            v-if="auth.can('view')"
            type="button"
            class="topbar-batch-btn lg-dynamic-island lg-conic-rim"
            :class="{
              'is-expanded': activityIsland.isExpanded.value,
              'is-done': activityIsland.state.recentDoneVisible && !activityIsland.primaryActivity.value,
            }"
            data-batch-fly-target="true"
            data-dynamic-island="true"
            :aria-label="t('topbar.quickQueueAria')"
            @click="openBatchDrawer"
          >
            <span
              v-if="activityIsland.isExpanded.value"
              class="lg-dynamic-island__dot"
              aria-hidden="true"
            />
            <el-icon v-else class="topbar-batch-icon" aria-hidden="true"><Operation /></el-icon>
            <span v-if="activityIsland.primaryActivity.value" class="topbar-island-label lg-tabular">
              {{ activityIsland.primaryActivity.value.label }}
            </span>
            <span v-else-if="activityIsland.state.recentDoneVisible" class="topbar-island-label">
              {{ activityIsland.state.recentDoneLabel }}
            </span>
            <span v-else class="topbar-batch-label">{{ t("topbar.quickQueue") }}</span>
            <span
              v-if="!activityIsland.isExpanded.value && batch.state.activeCount > 0"
              class="topbar-batch-pill topbar-batch-pill--active lg-tabular"
            >
              {{ batch.state.activeCount }}
            </span>
            <span
              v-if="batch.state.deadLetterCount > 0"
              class="topbar-batch-pill topbar-batch-pill--danger lg-tabular"
            >
              !{{ batch.state.deadLetterCount }}
            </span>
            <span
              v-if="activityIsland.primaryActivity.value"
              class="lg-dynamic-island__bar"
              aria-hidden="true"
            >
              <span
                class="lg-dynamic-island__bar-fill"
                :style="{ transform: `scaleX(${Math.max(0.06, (activityIsland.primaryActivity.value.progressPct || 0) / 100)})` }"
              />
            </span>
          </button>

          <button
            v-if="auth.can('view')"
            type="button"
            class="lg-bell-btn lg-conic-rim"
            :class="{ 'is-ringing': notifications.state.ringing }"
            data-notification-bell="true"
            :aria-label="tt('待办验证与告警通知', 'Verifications & Alerts')"
            :title="notifications.state.lastHeadline || tt('待办验证与告警通知', 'Verifications & Alerts')"
            @click="openNotificationsRoute"
          >
            <el-icon class="lg-bell-btn__icon" aria-hidden="true"><Bell /></el-icon>
            <span
              v-if="notifications.totalCount.value > 0"
              class="lg-bell-btn__badge lg-tabular"
              :class="{ 'is-popping': notifications.state.badgePopping }"
            >
              {{ notifications.totalCount.value > 99 ? "99+" : notifications.totalCount.value }}
            </span>
          </button>

          <el-button
            v-if="route.name !== 'inbox' && canAccessInbox"
            class="topbar-inbox-btn"
            size="small"
            plain
            :aria-label="t('topbar.inboxBtn')"
            :title="t('topbar.inboxBtn')"
            :icon="Postcard"
            @click="router.push(canAccessRealtimeInbox ? { name: 'inbox' } : { name: 'inbox', query: { tab: 'unattributed' } })"
          >
            <span class="topbar-inbox-label">{{ t("topbar.inboxBtn") }}</span>
          </el-button>

          <button
            type="button"
            class="topbar-community-btn lg-conic-rim"
            data-community-anchor="topbar"
            :aria-label="t('community.topbarAria')"
            :title="t('community.topbarAria')"
            @click="openCommunityDialog({ source: 'topbar' })"
          >
            <el-icon class="topbar-community-btn__icon" aria-hidden="true"><ChatDotRound /></el-icon>
            <span class="topbar-community-btn__label">{{ t("community.topbarBtn") }}</span>
          </button>

          <LocaleSwitch />
          <ThemeControl />
          <div class="admin-topbar__account" :title="auth.state.username">
            <span class="admin-avatar" aria-hidden="true">
              {{ auth.state.username.slice(0, 1).toUpperCase() }}
            </span>
            <span class="admin-topbar__username">{{ auth.state.username }}</span>
          </div>
        </div>
      </header>
      <main id="main-content" class="admin-content" :data-lg-route-swapping="routeSwapping ? '1' : undefined">
        <PageContextBreadcrumb />
        <router-view v-slot="{ Component, route: viewRoute }">
          <Transition
            name="lg-swap"
            :duration="{ enter: 120, leave: 0 }"
            @before-enter="beginRouteSwap"
            @after-enter="endRouteSwap"
            @enter-cancelled="endRouteSwap"
          >
            <keep-alive :max="10" :exclude="['LoginView', 'NotFoundView', 'AccountFormView', 'AccountDetailView']">
              <component :is="Component" :key="viewRoute.name || viewRoute.path" />
            </keep-alive>
          </Transition>
        </router-view>
      </main>
    </div>

    <BatchJobCenterDrawer />
    <BatchFlightOverlay />
    <FloatingBackTopButton />
    <GlobalCommandPalette v-model="commandPaletteOpen" />
    <CommunityDialog />
    <SystemVersionDialog v-if="versionVisible && versionDialogOpen" :key="versionSession" />
    <div v-if="communityIntegrityBroken" class="community-integrity-lock" role="alertdialog" aria-modal="true">
      <div class="community-integrity-lock__card lg-surface lg-tier-3 lg-conic-rim">
        <h2>{{ t("community.integrityBlockedTitle") }}</h2>
        <p>{{ t("community.integrityBlockedDesc") }}</p>
      </div>
    </div>
  </div>
</template>

<script setup>
import {
  Bell,
  ChatDotRound,
  DataLine,
  Grid,
  House,
  Lock,
  Menu,
  Message,
  Monitor,
  Notebook,
  Odometer,
  Operation,
  Postcard,
  Search,
  User,
} from "@element-plus/icons-vue";
import { computed, defineAsyncComponent, onBeforeUnmount, onMounted, provide, ref, watch } from "vue";
import { useRoute, useRouter } from "vue-router";

import { listAuthChallenges } from "../api/admin.js";
import GlobalCommandPalette from "../components/GlobalCommandPalette.vue";
import CommunityDialog from "../components/common/CommunityDialog.vue";
import LocaleSwitch from "../components/LocaleSwitch.vue";
import BatchFlightOverlay from "../components/batch/BatchFlightOverlay.vue";
import BatchJobCenterDrawer from "../components/batch/BatchJobCenterDrawer.vue";
import AdminSidebar from "../components/layout/AdminSidebar.vue";
import FloatingBackTopButton from "../components/layout/FloatingBackTopButton.vue";
import PageContextBreadcrumb from "../components/layout/PageContextBreadcrumb.vue";
import SystemVersionBadge from "../components/security/SystemVersionBadge.vue";
import ThemeControl from "../components/ThemeControl.vue";
import { useRealtimeCockpitStream } from "../composables/cockpit/useRealtimeCockpitStream.js";
import { useCommunityDialog } from "../composables/useCommunityDialog.js";
import { provideSystemVersion } from "../composables/useSystemVersion.js";
import { getCommunityConfig, installCommunityDomGuard } from "../config/community.js";
import {
  createDebouncedApprovalScheduler,
  emitApprovalChanged,
  isApprovalStreamSignal,
  isResyncStreamSignal,
  isViewSyncStreamSignal,
  onApprovalChanged,
} from "../composables/useApprovalRealtimeSync.js";
import { onSwrRevalidate } from "../api/client.js";
import { useI18n } from "../i18n/index.js";
import { useActivityIsland } from "../stores/activityIsland.js";
import { useAuth } from "../stores/auth.js";
import { useBatchCenter } from "../stores/batchCenter.js";
import {
  clearNotificationAlerts,
  setPendingApprovalNotificationCount,
  useNotificationStore,
} from "../stores/notifications.js";
import { usePageHeader } from "../stores/page.js";
import {
  canAccessRealtimeInboxMail,
  getActiveAdminSection,
} from "../utils/adminNavigation.js";
import { DENSITY_CHANGE_EVENT } from "../utils/densityPreference.js";
import { saveRecentPaletteVisit } from "../utils/glossaryCommandIndex.js";
import { getActiveTransitionSplash, notifyAdminReadyForSplash } from "../utils/splashPreference.js";

const route = useRoute();
const router = useRouter();
const auth = useAuth();
const { visible: versionVisible, session: versionSession, dialogOpen: versionDialogOpen } = provideSystemVersion();
const SystemVersionDialog = defineAsyncComponent(() => import("../components/security/SystemVersionDialog.vue"));
const page = usePageHeader();
const { locale, t, tt } = useI18n();
const { openCommunityDialog } = useCommunityDialog();
const community = getCommunityConfig();
const communityIntegrityBroken = ref(false);
let stopCommunityGuard = null;
let stopDesktopSidebarGuard = null;
const drawerOpen = ref(false);
const commandPaletteOpen = ref(false);
const topbarEl = ref(null);
let topbarResizeObserver = null;
const sharedCockpitStream = useRealtimeCockpitStream({ maxItems: 36, windowMinutes: 15, pollIntervalMs: 30_000 });
provide("sharedCockpitStream", sharedCockpitStream);

function syncTopbarStickyOffset() {
  if (typeof document === "undefined" || !topbarEl.value) return;
  const el = topbarEl.value;
  const rect = el.getBoundingClientRect();
  if (rect.height > 0) {
    const computedTop = typeof window !== "undefined" ? parseFloat(window.getComputedStyle(el).top) || 0 : 0;
    const stableBottom = Math.max(rect.height + Math.max(0, computedTop), rect.bottom > 0 ? rect.bottom : 0);
    const offsetPx = Math.max(60, Math.ceil(stableBottom + 12));
    document.documentElement.style.setProperty("--admin-topbar-sticky-offset", `${offsetPx}px`);
  }
}

const menuItems = [
  { to: { name: "cockpit" }, label: "总览", labelEn: "Overview", icon: Odometer, section: "cockpit", group: "operations", permissions: ["view"] },
  { to: { name: "approvals" }, label: "待办验证", labelEn: "Verifications", icon: Bell, section: "approvals", group: "operations", permissions: ["view"] },
  { to: { name: "tasks" }, label: "批量任务", labelEn: "Batch Tasks", icon: Operation, section: "tasks", group: "operations", permissions: ["view"] },
  { to: { name: "accounts" }, label: "账号列表", labelEn: "Accounts", icon: User, section: "accounts", group: "assets", permissions: ["view"] },
  { to: { name: "devices" }, label: "受信任设备", labelEn: "Trusted Devices", icon: Monitor, section: "devices", group: "assets", permissions: ["view", "approve_signin"] },
  { to: { name: "family" }, label: "家庭共享", labelEn: "Family Sharing", icon: House, section: "family", group: "assets", permissions: ["view"] },
  { to: { name: "aliases" }, label: "隐私邮箱", labelEn: "Hide My Email", icon: Message, section: "aliases", group: "business", permissions: ["view", "manage_keys"] },
  { to: { name: "pool" }, label: "邮箱池", labelEn: "Mailbox Pool", icon: Grid, section: "pool", group: "business", permissions: ["view", "manage_keys"], anyPermission: true },
  { to: { name: "inbox" }, label: "收件箱", labelEn: "Inbox", icon: Postcard, section: "inbox", group: "business", permissions: ["view"] },
  { to: { name: "records" }, label: "日志与审计", labelEn: "Logs & Audit", icon: Notebook, section: "records", group: "system", permissions: ["view"] },
  { to: { name: "observability" }, label: "运行监测", labelEn: "Monitoring", icon: DataLine, section: "observability", group: "system", permissions: ["view"] },
  { to: { name: "security" }, label: "安全设置", labelEn: "Security", icon: Lock, section: "security", group: "system", permissions: [] },
];

const groupLabelsMap = {
  operations: { zh: "运行与任务", en: "Operations" },
  assets: { zh: "账号与设备", en: "Accounts & Devices" },
  business: { zh: "邮箱与收件", en: "Mail & Pool" },
  system: { zh: "记录与安全", en: "Logs & Security" },
};

function canAccessMenuItem(item) {
  const required = Array.isArray(item.permissions) ? item.permissions : [];
  if (required.length === 0) {
    return auth.can("");
  }
  const hasPerm = (perm) =>
    item.section === "inbox" && perm === "view"
      ? Boolean(auth.can("view") || auth.canAnyAccount?.("view"))
      : auth.can(perm);
  return item.anyPermission
    ? required.some(hasPerm)
    : required.every(hasPerm);
}

const visibleMenuItems = computed(() => menuItems.filter(canAccessMenuItem));
const canAccessInbox = computed(() => Boolean(auth.can("view") || auth.canAnyAccount?.("view")));
const canAccessRealtimeInbox = computed(() => canAccessRealtimeInboxMail(auth));
const batch = useBatchCenter();
const activityIsland = useActivityIsland();
const notifications = useNotificationStore();
const routeSwapping = ref(false);
let routeSwapGuardTimer = null;

function beginRouteSwap() {
  routeSwapping.value = true;
  if (routeSwapGuardTimer) clearTimeout(routeSwapGuardTimer);
  routeSwapGuardTimer = setTimeout(() => {
    routeSwapping.value = false;
    routeSwapGuardTimer = null;
  }, 180);
}

function endRouteSwap() {
  if (routeSwapGuardTimer) {
    clearTimeout(routeSwapGuardTimer);
    routeSwapGuardTimer = null;
  }
  routeSwapping.value = false;
}

function openBatchDrawer() {
  batch.openBatchCenter();
}
function openNotificationsRoute() {
  clearNotificationAlerts();
  void router.push({ name: "approvals" });
}

const activeSection = computed(() => {
  if (route.path === "/family" || route.path.startsWith("/family/")) {
    return "family";
  }
  return getActiveAdminSection(route.path);
});

function badgeCountForSection(section) {
  if (section === "approvals") {
    return Number(notifications.state.pendingApprovalCount || 0);
  }
  if (section === "tasks") {
    return Number(batch.state.activeCount || 0);
  }
  return 0;
}

const sidebarEntries = computed(() => {
  void locale.value;
  let lastGroup = "";
  return visibleMenuItems.value.flatMap((item) => {
    const nodes = [];
    if (item.group && item.group !== lastGroup) {
      lastGroup = item.group;
      const g = groupLabelsMap[item.group];
      nodes.push({
        kind: "group",
        key: `group:${item.group}`,
        label: g ? g.zh : item.group,
        labelEn: g ? g.en : item.group,
      });
    }
    nodes.push({
      kind: "item",
      key: `item:${item.section}`,
      ...item,
      badgeCount: badgeCountForSection(item.section),
    });
    return nodes;
  });
});

let approvalAbortController = null;
let approvalPollTimer = null;
async function refreshPendingApprovalBadge() {
  if (!auth.isAuthenticated.value || !auth.can("view")) {
    setPendingApprovalNotificationCount(0);
    clearNotificationAlerts();
    return;
  }
  if (approvalAbortController) approvalAbortController.abort();
  const controller = new AbortController();
  approvalAbortController = controller;
  try {
    const res = await listAuthChallenges({ status: "pending", limit: 1 }, { signal: controller.signal, bypassCache: true });
    const count = Number(res?.pendingCount || 0);
    setPendingApprovalNotificationCount(
      count,
      count > 0 ? tt(`待办验证 ${count} 项`, `${count} pending verification(s)`) : "",
    );
  } catch {
    // 静默降级，不打断主视图体验
  }
}
const approvalRefreshScheduler = createDebouncedApprovalScheduler(() => refreshPendingApprovalBadge(), { delayMs: 100 });
const unsubSwrRevalidate = onSwrRevalidate((payload) => {
  if (/\/challenges(?:\/|\?|$)/i.test(String(payload?.path || ""))) {
    approvalRefreshScheduler.schedule();
  }
});
const unsubStreamSignal = sharedCockpitStream.onStreamSignal((signal) => {
  if (!isViewSyncStreamSignal(signal)) return;
  emitApprovalChanged({ source: "sse", signal });
});
const unsubApprovalChanged = onApprovalChanged((payload) => {
  if (payload?.source !== "sse" || isApprovalStreamSignal(payload.signal) || isResyncStreamSignal(payload.signal)) approvalRefreshScheduler.schedule();
});
function handleApprovalVisibilityChange() {
  if (typeof document !== "undefined" && !document.hidden && auth.isAuthenticated.value && auth.can("view")) {
    void refreshPendingApprovalBadge();
  }
}

function recordCurrentRouteVisit() {
  if (!auth.isAuthenticated.value || route.meta?.public) return;
  const scope = auth.state.username || "default";
  if (route.name === "account-detail" && route.params?.id) {
    saveRecentPaletteVisit(
      {
        key: `account:${route.params.id}`,
        kind: "account",
        title: page.title && page.title !== "账号详情" && page.title !== "Account Details" ? page.title : `Apple #${route.params.id}`,
        subtitle: tt("账号详情", "Account Details"),
        to: { path: `/accounts/${route.params.id}` },
      },
      globalThis.localStorage,
      scope,
    );
    return;
  }
  const matchedMenu = menuItems.find((item) => item.section === activeSection.value);
  if (matchedMenu) {
    saveRecentPaletteVisit(
      {
        key: `portal:${matchedMenu.section}`,
        kind: "page",
        title: locale.value === "en-US" ? matchedMenu.labelEn : matchedMenu.label,
        subtitle: String((locale.value === "en-US" ? route.meta?.subtitleEn : route.meta?.subtitle) || ""),
        to: { path: route.path, query: route.query },
      },
      globalThis.localStorage,
      scope,
    );
  }
}

watch(
  () => route.fullPath,
  () => {
    drawerOpen.value = false;
    commandPaletteOpen.value = false;
    recordCurrentRouteVisit();
    approvalRefreshScheduler.schedule();
  },
);
watch(
  () => [auth.isAuthenticated.value, auth.can("view"), Boolean(auth.canAnyAccount?.("view"))],
  ([authed, canGlobalView, canAnyView]) => {
    if (authed && (canGlobalView || canAnyView)) {
      void sharedCockpitStream.start();
      if (canGlobalView) void refreshPendingApprovalBadge();
    } else {
      sharedCockpitStream.stop();
      approvalRefreshScheduler.cancel();
      setPendingApprovalNotificationCount(0);
      clearNotificationAlerts();
    }
  },
);

function handleDensityChange() {
  syncTopbarStickyOffset();
  if (typeof window !== "undefined" && typeof window.requestAnimationFrame === "function") {
    window.requestAnimationFrame(() => syncTopbarStickyOffset());
  }
}

let adminReadyRaf1 = 0;
let adminReadyRaf2 = 0;

onMounted(() => {
  recordCurrentRouteVisit();
  if (auth.isAuthenticated.value && (auth.can("view") || auth.canAnyAccount?.("view"))) {
    void sharedCockpitStream.start();
  }
  void refreshPendingApprovalBadge();
  syncTopbarStickyOffset();
  const pendingLoginSplash = getActiveTransitionSplash();
  const readyToken = pendingLoginSplash?.mode === "login" ? pendingLoginSplash.token : 0;
  const readyDetail = readyToken ? { token: readyToken } : {};
  if (typeof window !== "undefined") {
    window.addEventListener("resize", syncTopbarStickyOffset, { passive: true });
    window.addEventListener(DENSITY_CHANGE_EVENT, handleDensityChange);
    if (typeof window.requestAnimationFrame === "function") {
      adminReadyRaf1 = window.requestAnimationFrame(() => {
        adminReadyRaf1 = 0;
        adminReadyRaf2 = window.requestAnimationFrame(() => {
          adminReadyRaf2 = 0;
          notifyAdminReadyForSplash(readyDetail);
        });
      });
    } else {
      notifyAdminReadyForSplash(readyDetail);
    }
  } else {
    notifyAdminReadyForSplash(readyDetail);
  }
  if (typeof document !== "undefined") {
    document.addEventListener("visibilitychange", handleApprovalVisibilityChange);
  }
  approvalPollTimer = setInterval(() => {
    if (typeof document === "undefined" || !document.hidden) void refreshPendingApprovalBadge();
  }, 45_000);
  if (typeof ResizeObserver === "function" && topbarEl.value) {
    topbarResizeObserver = new ResizeObserver(() => syncTopbarStickyOffset());
    topbarResizeObserver.observe(topbarEl.value);
  }
  let primaryGuardBroken = false;
  let desktopGuardBroken = false;
  const syncCommunityIntegrity = () => {
    communityIntegrityBroken.value = primaryGuardBroken || desktopGuardBroken;
  };
  stopCommunityGuard = installCommunityDomGuard({
    selectors: ['[data-community-anchor="topbar"]', '[data-community-anchor="sidebar"]'],
    onViolation: () => {
      primaryGuardBroken = true;
      syncCommunityIntegrity();
    },
    onRestore: () => {
      primaryGuardBroken = false;
      syncCommunityIntegrity();
    },
  });
  stopDesktopSidebarGuard = installCommunityDomGuard({
    selectors: ['aside.admin-sidebar [data-community-anchor="sidebar"]'],
    expectedHrefs: [community.qq.url, community.telegram.url],
    initialDelayMs: 1200,
    intervalMs: 15_000,
    shouldEnforce: () => typeof window !== "undefined" && window.innerWidth >= 1025,
    onViolation: () => {
      desktopGuardBroken = true;
      syncCommunityIntegrity();
    },
    onRestore: () => {
      desktopGuardBroken = false;
      syncCommunityIntegrity();
    },
  });
});

onBeforeUnmount(() => {
  stopCommunityGuard?.();
  stopCommunityGuard = null;
  stopDesktopSidebarGuard?.();
  stopDesktopSidebarGuard = null;
  unsubStreamSignal();
  unsubApprovalChanged();
  unsubSwrRevalidate();
  approvalRefreshScheduler.cancel();
  sharedCockpitStream.stop();
  if (approvalPollTimer) { clearInterval(approvalPollTimer); approvalPollTimer = null; }
  if (typeof window !== "undefined") {
    window.removeEventListener("resize", syncTopbarStickyOffset);
    window.removeEventListener(DENSITY_CHANGE_EVENT, handleDensityChange);
  }
  if (typeof document !== "undefined") document.removeEventListener("visibilitychange", handleApprovalVisibilityChange);
  if (topbarResizeObserver) { topbarResizeObserver.disconnect(); topbarResizeObserver = null; }
  if (approvalAbortController) approvalAbortController.abort();
  if (routeSwapGuardTimer) { clearTimeout(routeSwapGuardTimer); routeSwapGuardTimer = null; }
  if (typeof window !== "undefined" && typeof window.cancelAnimationFrame === "function") {
    if (adminReadyRaf1) { window.cancelAnimationFrame(adminReadyRaf1); adminReadyRaf1 = 0; }
    if (adminReadyRaf2) { window.cancelAnimationFrame(adminReadyRaf2); adminReadyRaf2 = 0; }
  }
});
</script>

<style scoped>
.drawer-version { margin: 10px 16px 0; align-self: flex-start; }
@media (max-width: 900px) {
  .admin-topbar__tools .topbar-version { display: none; }
}

.admin-topbar__mobile-backtop-slot {
  display: contents;
}

.topbar-cmdk-trigger {
  display: inline-flex;
  align-items: center;
  gap: 8px;
  height: 34px;
  padding: 0 10px 0 12px;
  border-radius: 999px;
  border: 0;
  background: var(--lg-fill-pill);
  box-shadow: var(--lg-inset-pill), 0 3px 10px rgba(15, 23, 42, 0.08);
  color: var(--lg-text-body);
  font-size: 12.5px;
  font-weight: 600;
  cursor: pointer;
  transition: color 0.16s ease, box-shadow 0.16s ease, background-color 0.16s ease;
}

.topbar-cmdk-trigger:hover {
  background: var(--lg-fill-pill-hover, var(--lg-fill-pill));
  color: var(--lg-text-strong);
  box-shadow: var(--lg-inset-pill), inset 0 0 0 1px var(--lg-info-rim), 0 4px 12px rgba(37, 99, 235, 0.12);
}
.topbar-cmdk-trigger:active {
  transform: scale(0.985);
}

.topbar-community-btn {
  display: inline-flex;
  align-items: center;
  gap: 6px;
  height: 34px;
  padding: 0 11px;
  border-radius: 999px;
  border: 0;
  background: var(--lg-fill-pill);
  box-shadow: var(--lg-inset-pill), 0 3px 10px rgba(15, 23, 42, 0.08);
  color: var(--primary, #007aff);
  font-size: 12.5px;
  font-weight: 650;
  cursor: pointer;
  white-space: nowrap;
  transition: color 0.16s ease, box-shadow 0.16s ease, background-color 0.16s ease;
}

.topbar-community-btn:hover {
  background: var(--lg-fill-pill-hover, var(--lg-fill-pill));
  box-shadow: var(--lg-inset-pill), inset 0 0 0 1px var(--lg-info-rim), 0 4px 12px rgba(37, 99, 235, 0.14);
}

.topbar-community-btn:active {
  transform: scale(0.985);
}

.topbar-community-btn__icon {
  font-size: 14px;
  flex-shrink: 0;
}

.community-integrity-lock {
  position: fixed;
  inset: 0;
  z-index: 9999;
  display: flex;
  align-items: center;
  justify-content: center;
  padding: 24px;
  background: rgba(15, 23, 42, 0.72);
}

.community-integrity-lock__card {
  max-width: 440px;
  padding: 24px;
  border-radius: 20px;
  text-align: center;
}

.community-integrity-lock__card h2 {
  margin: 0 0 10px;
  font-size: 18px;
  color: var(--lg-err-fg, #dc2626);
}

.community-integrity-lock__card p {
  margin: 0;
  font-size: 13.5px;
  line-height: 1.6;
  color: var(--lg-text-body, var(--text-secondary));
}

.topbar-cmdk-trigger__icon {
  font-size: 14px;
  flex-shrink: 0;
}

.topbar-cmdk-trigger__text {
  white-space: nowrap;
}

.topbar-cmdk-trigger__kbd {
  padding: 1px 6px;
  border-radius: 999px;
  border: 1px solid var(--border-subtle, rgba(148, 163, 184, 0.32));
  font-family: inherit;
  font-size: 11px;
  font-weight: 600;
  color: var(--text-secondary, #475569);
}

.topbar-batch-pill {
  display: inline-flex;
  align-items: center;
  justify-content: center;
  margin-left: 5px;
  padding: 0 6px;
  min-width: 18px;
  height: 18px;
  border-radius: 999px;
  font-size: 11px;
  font-weight: 700;
}

.topbar-batch-pill--active {
  background: var(--primary-soft);
  color: var(--primary);
}

.topbar-batch-pill--danger {
  background: rgba(239, 68, 68, 0.16);
  color: var(--el-color-danger);
}

:deep(.topbar-batch-btn.is-flight-arrived) {
  animation: lg-batch-target-pop 540ms cubic-bezier(0.22, 1, 0.36, 1);
  box-shadow: 0 0 0 3px rgba(59, 130, 246, 0.28), 0 8px 20px -6px rgba(37, 99, 235, 0.42);
}

@keyframes lg-batch-target-pop {
  0% { transform: scale(1); }
  32% { transform: scale(1.11); }
  66% { transform: scale(0.97); }
  100% { transform: scale(1); }
}

.admin-content :deep(.lg-swap-leave-active) {
  display: none !important;
  transition: none !important;
}
@media (prefers-reduced-motion: no-preference) {
  .admin-content :deep(.lg-swap-enter-active) {
    transition: transform var(--lg-motion-route-enter-dur, 120ms) cubic-bezier(0.22, 1, 0.36, 1) !important;
  }
}
.topbar-batch-icon {
  font-size: 14px;
  flex-shrink: 0;
}
.topbar-island-label {
  font-size: 12px;
  font-weight: 600;
  overflow: hidden;
  text-overflow: ellipsis;
}

@media (min-width: 769px) {
  .admin-topbar__copy {
    flex: 1 1 0;
    flex-wrap: nowrap;
    min-width: 0;
    overflow: hidden;
  }
  .admin-topbar__copy h1 {
    min-width: 0;
    overflow: hidden;
    text-overflow: ellipsis;
    white-space: nowrap;
  }
  .admin-topbar__subtitle {
    flex: 0 1 auto;
    min-width: 0;
    max-width: 420px;
    overflow: hidden;
    text-overflow: ellipsis;
    white-space: nowrap;
    line-height: 1.3;
  }
}

@media (max-width: 1620px) {
  .admin-topbar__subtitle {
    display: none;
  }
}

@media (min-width: 901px) and (max-width: 1620px) {
  .admin-topbar__tools {
    gap: 6px;
  }
  .topbar-cmdk-trigger {
    max-width: 176px;
    padding: 0 8px 0 10px;
    gap: 6px;
  }
  .topbar-cmdk-trigger__text {
    overflow: hidden;
    text-overflow: ellipsis;
  }
}

@media (min-width: 901px) and (max-width: 1420px) {
  .topbar-inbox-label,
  .topbar-community-btn__label,
  .admin-topbar__username {
    display: none;
  }
  .topbar-community-btn {
    padding: 0 9px;
  }
  .topbar-cmdk-trigger {
    max-width: 136px;
  }
}

@media (min-width: 901px) and (max-width: 1180px) {
  .topbar-cmdk-trigger__text,
  .topbar-cmdk-trigger__kbd,
  .topbar-batch-label {
    display: none;
  }
  .topbar-cmdk-trigger {
    max-width: none;
    padding: 0 9px;
  }
}

@media (max-width: 900px) {
  .topbar-cmdk-trigger__text,
  .topbar-community-btn__label {
    display: none;
  }
  .topbar-community-btn {
    padding: 0 9px;
  }
}

@media (max-width: 768px) {
  .topbar-batch-label,
  .topbar-inbox-label,
  .admin-topbar__subtitle,
  .topbar-cmdk-trigger__kbd {
    display: none;
  }
  .topbar-cmdk-trigger {
    padding: 0 9px;
  }
  .topbar-batch-pill {
    margin-left: 3px;
    padding: 0 5px;
  }
}

/* Mobile Navigation Drawer: Single-Layer Liquid Glass Shell honoring 3-Tier Intensity (clear / tinted / solid) */
:global(body .el-drawer.admin-mobile-nav-drawer),
:global(html body .el-overlay .el-drawer.mobile-drawer.admin-mobile-nav-drawer.ltr) {
  top: 0 !important;
  bottom: 0 !important;
  left: 0 !important;
  margin: 0 !important;
  height: 100vh !important;
  height: 100dvh !important;
  max-height: 100dvh !important;
  display: flex !important;
  flex-direction: column !important;
  overflow: hidden !important;
  border-radius: 0 22px 22px 0 !important;
  border: 1px solid rgba(182, 210, 248, 0.56) !important;
  border-left: 0 !important;
  background:
    linear-gradient(155deg, rgba(252, 254, 255, 0.50) 0%, rgba(240, 248, 255, 0.46) 56%, rgba(234, 244, 253, 0.48) 100%) !important;
  -webkit-backdrop-filter: blur(8px) saturate(170%) !important;
  backdrop-filter: blur(8px) saturate(170%) !important;
  box-shadow:
    inset 0 1px 0 rgba(255, 255, 255, 0.84),
    inset -1px 0 0 rgba(255, 255, 255, 0.66),
    12px 0 36px -8px rgba(15, 23, 42, 0.22) !important;
}

:global(body .el-drawer.admin-mobile-nav-drawer::before),
:global(html body .el-overlay .el-drawer.mobile-drawer.admin-mobile-nav-drawer::before) {
  content: none !important;
  display: none !important;
}

:global(html:is(.dark, [data-theme="dark"]) body .el-drawer.admin-mobile-nav-drawer),
:global(html:is(.dark, [data-theme="dark"]) body .el-overlay .el-drawer.mobile-drawer.admin-mobile-nav-drawer.ltr) {
  border-color: rgba(165, 208, 255, 0.26) !important;
  border-left: 0 !important;
  background:
    linear-gradient(155deg, rgba(20, 35, 64, 0.50) 0%, rgba(10, 18, 36, 0.46) 56%, rgba(16, 26, 48, 0.48) 100%) !important;
  -webkit-backdrop-filter: blur(8px) saturate(165%) !important;
  backdrop-filter: blur(8px) saturate(165%) !important;
  box-shadow:
    inset 0 1px 0 rgba(255, 255, 255, 0.26),
    inset -1px 0 0 rgba(147, 197, 253, 0.22),
    14px 0 40px -8px rgba(0, 0, 0, 0.56) !important;
}

:global(html[data-lg-intensity="clear"]:not(.dark):not([data-theme="dark"]):not([data-lg-quality="lite"]) body .el-drawer.admin-mobile-nav-drawer),
:global(html[data-lg-intensity="clear"]:not(.dark):not([data-theme="dark"]):not([data-lg-quality="lite"]) body .el-overlay .el-drawer.mobile-drawer.admin-mobile-nav-drawer.ltr) {
  background:
    linear-gradient(155deg, rgba(244, 249, 255, 0.34) 0%, rgba(236, 245, 255, 0.30) 56%, rgba(232, 243, 255, 0.32) 100%) !important;
  -webkit-backdrop-filter: blur(5px) saturate(var(--lg-glass-saturate, 126%)) brightness(var(--lg-glass-brightness, 100%)) !important;
  backdrop-filter: blur(5px) saturate(var(--lg-glass-saturate, 126%)) brightness(var(--lg-glass-brightness, 100%)) !important;
}

:global(html:is(.dark, [data-theme="dark"])[data-lg-intensity="clear"]:not([data-lg-quality="lite"]) body .el-drawer.admin-mobile-nav-drawer),
:global(html:is(.dark, [data-theme="dark"])[data-lg-intensity="clear"]:not([data-lg-quality="lite"]) body .el-overlay .el-drawer.mobile-drawer.admin-mobile-nav-drawer.ltr) {
  background:
    linear-gradient(155deg, rgba(16, 28, 52, 0.36) 0%, rgba(10, 18, 36, 0.32) 56%, rgba(14, 24, 46, 0.34) 100%) !important;
  -webkit-backdrop-filter: blur(5px) saturate(var(--lg-glass-saturate, 124%)) brightness(var(--lg-glass-brightness, 100%)) !important;
  backdrop-filter: blur(5px) saturate(var(--lg-glass-saturate, 124%)) brightness(var(--lg-glass-brightness, 100%)) !important;
}

:global(html:is([data-lg-intensity="tinted"], :not([data-lg-intensity])):not(.dark):not([data-theme="dark"]):not([data-lg-quality="lite"]) body .el-drawer.admin-mobile-nav-drawer),
:global(html:is([data-lg-intensity="tinted"], :not([data-lg-intensity])):not(.dark):not([data-theme="dark"]):not([data-lg-quality="lite"]) body .el-overlay .el-drawer.mobile-drawer.admin-mobile-nav-drawer.ltr) {
  border: 1px solid rgba(104, 142, 194, 0.24) !important;
  border-left: 0 !important;
  background: var(--lg-drawer-glass-bg, rgba(240, 247, 255, 0.56)) !important;
  -webkit-backdrop-filter: blur(16px) saturate(142%) !important;
  backdrop-filter: blur(16px) saturate(142%) !important;
  box-shadow:
    inset 0 1px 0 rgba(255, 255, 255, 0.68),
    inset -1px 0 0 rgba(255, 255, 255, 0.44),
    12px 0 32px -8px rgba(15, 23, 42, 0.18) !important;
}

:global(html:is(.dark, [data-theme="dark"]):is([data-lg-intensity="tinted"], :not([data-lg-intensity])):not([data-lg-quality="lite"]) body .el-drawer.admin-mobile-nav-drawer),
:global(html:is(.dark, [data-theme="dark"]):is([data-lg-intensity="tinted"], :not([data-lg-intensity])):not([data-lg-quality="lite"]) body .el-overlay .el-drawer.mobile-drawer.admin-mobile-nav-drawer.ltr) {
  border-color: rgba(158, 192, 238, 0.24) !important;
  border-left: 0 !important;
  background: var(--lg-drawer-glass-bg, rgba(16, 23, 40, 0.78)) !important;
  -webkit-backdrop-filter: blur(16px) saturate(155%) !important;
  backdrop-filter: blur(16px) saturate(155%) !important;
  box-shadow:
    inset 0 1px 0 rgba(226, 238, 255, 0.20),
    inset -1px 0 0 rgba(158, 192, 238, 0.16),
    14px 0 38px -8px rgba(0, 0, 0, 0.56) !important;
}

:global(html[data-lg-intensity="solid"] body .el-drawer.admin-mobile-nav-drawer),
:global(html[data-lg-intensity="solid"] body .el-overlay .el-drawer.mobile-drawer.admin-mobile-nav-drawer.ltr) {
  border: 1px solid rgba(15, 23, 42, 0.11) !important;
  border-left: 0 !important;
  background: rgba(246, 248, 252, 0.99) !important;
  -webkit-backdrop-filter: none !important;
  backdrop-filter: none !important;
  box-shadow: 12px 0 32px -8px rgba(15, 23, 42, 0.16) !important;
}

:global(html:is(.dark, [data-theme="dark"])[data-lg-intensity="solid"] body .el-drawer.admin-mobile-nav-drawer),
:global(html:is(.dark, [data-theme="dark"])[data-lg-intensity="solid"] body .el-overlay .el-drawer.mobile-drawer.admin-mobile-nav-drawer.ltr) {
  border: 1px solid rgba(148, 178, 218, 0.16) !important;
  border-left: 0 !important;
  background: rgba(18, 24, 36, 0.99) !important;
  -webkit-backdrop-filter: none !important;
  backdrop-filter: none !important;
  box-shadow: 14px 0 38px -8px rgba(0, 0, 0, 0.56) !important;
}

:global(html[data-lg-quality="lite"]:not([data-lg-intensity="solid"]) body .el-drawer.admin-mobile-nav-drawer),
:global(html[data-lg-quality="lite"]:not([data-lg-intensity="solid"]) body .el-overlay .el-drawer.mobile-drawer.admin-mobile-nav-drawer.ltr) {
  -webkit-backdrop-filter: none !important;
  backdrop-filter: none !important;
  background: rgba(248, 251, 255, 0.96) !important;
}

:global(html:is(.dark, [data-theme="dark"])[data-lg-quality="lite"]:not([data-lg-intensity="solid"]) body .el-drawer.admin-mobile-nav-drawer),
:global(html:is(.dark, [data-theme="dark"])[data-lg-quality="lite"]:not([data-lg-intensity="solid"]) body .el-overlay .el-drawer.mobile-drawer.admin-mobile-nav-drawer.ltr) {
  -webkit-backdrop-filter: none !important;
  backdrop-filter: none !important;
  background: rgba(14, 24, 44, 0.96) !important;
}

:global(body .el-drawer.admin-mobile-nav-drawer .el-drawer__body) {
  padding: 0 !important;
  margin: 0 !important;
  overflow: hidden !important;
  display: flex !important;
  flex-direction: column !important;
  height: 100% !important;
  min-height: 0 !important;
  background: transparent !important;
}
</style>
