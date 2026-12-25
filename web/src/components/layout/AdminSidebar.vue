<template>
  <component
    :is="mode === 'drawer' ? 'div' : 'aside'"
    :id="mode === 'drawer' ? 'mobile-admin-navigation' : undefined"
    :class="rootClasses"
    :aria-label="tt('后台导航', 'Admin navigation')"
  >
    <div class="admin-sidebar__brand-row">
      <AppBrand />
      <button
        v-if="mode === 'drawer'"
        type="button"
        class="admin-drawer-close"
        data-testid="mobile-drawer-close"
        :aria-label="t('common.closeNav')"
        :title="t('common.closeNav')"
        @click="preloader.cancel(); emit('close')"
      >
        <Close aria-hidden="true" />
      </button>
    </div>

    <slot name="after-brand" />
    <nav
      ref="navRef"
      class="admin-nav"
      :class="{ 'has-lens-pill': pillReady }"
      :aria-label="tt('主菜单', 'Primary menu')"
    >
      <span
        class="admin-nav__lens-pill"
        :class="{ 'is-visible': pillReady, 'is-animated': pillAnimated }"
        :style="lensPillStyle"
        aria-hidden="true"
      />

      <template v-for="entry in resolvedEntries" :key="entry.key">
        <span v-if="entry.kind === 'group'" class="admin-nav__group">
          {{ pickLocalized(entry, "label") || entry.label }}
        </span>
        <RouterLink
          v-else
          :to="entry.to"
          class="admin-nav__item"
          :class="{ 'is-active': resolvedActiveSection === entry.section }"
          :data-nav-section="entry.section"
          :aria-current="resolvedActiveSection === entry.section ? 'page' : undefined"
          @click="preloader.cancel(); emit('navigate', entry)"
          @mouseenter="preloader.schedule(router, entry.to)"
          @mouseleave="preloader.cancel(entry.to)"
          @focus="preloader.schedule(router, entry.to)"
          @blur="preloader.cancel(entry.to)"
        >
          <span
            class="admin-nav__icon"
            :class="`admin-nav__icon--${entry.section}`"
            aria-hidden="true"
          >
            <component :is="entry.icon" />
          </span>
          <span class="admin-nav__label">{{ pickLocalized(entry, "label") || entry.label }}</span>
          <span
            v-if="entry.badgeCount > 0"
            class="admin-nav__badge lg-tabular"
            :class="entry.section === 'approvals' ? 'admin-nav__badge--warn' : 'admin-nav__badge--active'"
            :aria-label="tt(`${entry.badgeCount} 项待处理`, `${entry.badgeCount} pending`)"
          >
            {{ entry.badgeCount > 99 ? "99+" : String(entry.badgeCount) }}
          </span>
        </RouterLink>
      </template>
    </nav>

    <div class="admin-sidebar__footer">
      <div class="admin-sidebar__community" data-community-anchor="sidebar">
        <button
          type="button"
          class="admin-sidebar__community-head"
          :title="t('community.topbarAria')"
          @click="openSidebarCommunity"
        >
          <span class="admin-sidebar__community-icon" aria-hidden="true">
            <ChatDotRound />
          </span>
          <span class="admin-sidebar__community-copy">
            <strong>{{ t("community.sidebarTitle") }}</strong>
            <small>{{ t("community.sidebarSubtitle") }}</small>
          </span>
          <span class="admin-sidebar__community-qr">{{ t("community.sidebarQrBtn") }}</span>
        </button>
        <div class="admin-sidebar__community-links">
          <a
            class="admin-sidebar__community-pill admin-sidebar__community-pill--qq"
            :href="community.qq.url"
            target="_blank"
            rel="noopener noreferrer"
            :title="`${t('community.qqTitle')} ${community.qq.number}`"
          >
            <span class="lg-tabular">QQ {{ community.qq.number }}</span>
          </a>
          <a
            class="admin-sidebar__community-pill admin-sidebar__community-pill--tg"
            :href="community.telegram.url"
            target="_blank"
            rel="noopener noreferrer"
            :title="t('community.tgTitle')"
          >
            <span>TG ↗</span>
          </a>
        </div>
      </div>
      <div class="admin-sidebar__footer-main">
        <span class="admin-sidebar__username" :title="auth.state.username">
          {{ auth.state.username }}
        </span>
        <button
          type="button"
          class="quiet-action"
          :disabled="logoutLoading"
          @click="performLogout"
        >
          <SwitchButton aria-hidden="true" />
          <span>{{ logoutLoading ? t("topbar.loggingOut") : t("topbar.logout") }}</span>
        </button>
      </div>
    </div>
  </component>
</template>

<script setup>
import {
  Bell, ChatDotRound, Close, DataLine, Grid, House, Lock, Message,
  Monitor, Notebook, Odometer, Operation, Postcard, SwitchButton, User,
} from "@element-plus/icons-vue";
import { ElMessage } from "element-plus";
import { computed, nextTick, onBeforeUnmount, onMounted, ref, watch } from "vue";
import { RouterLink, useRoute, useRouter } from "vue-router";
import AppBrand from "../AppBrand.vue";
import { useCommunityDialog } from "../../composables/useCommunityDialog.js";
import { getCommunityConfig } from "../../config/community.js";
import { useI18n } from "../../i18n/index.js";
import { useAuth } from "../../stores/auth.js";
import { getActiveAdminSection } from "../../utils/adminNavigation.js";
import { DENSITY_CHANGE_EVENT } from "../../utils/densityPreference.js";
import { showRequestError } from "../../utils/feedback.js";
import { createHoverRoutePreloader } from "../../utils/routePreload.js";
import { ADMIN_BASE_PATH } from "../../utils/runtimePath.js";
import {
  cancelTransitionSplash,
  triggerLogoutTransitionSplash,
} from "../../utils/splashPreference.js";

defineOptions({ name: "AdminSidebar" });

const props = defineProps({
  mode: { type: String, default: "desktop" },
  entries: { type: Array, default: null },
  activeSection: { type: String, default: "" },
});

const emit = defineEmits(["navigate", "close"]);
const { locale, t, tt, pickLocalized } = useI18n();

const GROUP_LABELS = {
  operations: { zh: "运行与任务", en: "Operations" },
  assets: { zh: "账号与设备", en: "Accounts & Devices" },
  business: { zh: "邮箱与收件", en: "Mail & Pool" },
  system: { zh: "记录与安全", en: "Logs & Security" },
};

const DEFAULT_SIDEBAR_ITEMS = [
  { to: { name: "cockpit" }, label: "总览", labelEn: "Overview", icon: Odometer, section: "cockpit", group: "operations" },
  { to: { name: "approvals" }, label: "待办验证", labelEn: "Verifications", icon: Bell, section: "approvals", group: "operations" },
  { to: { name: "tasks" }, label: "批量任务", labelEn: "Batch Tasks", icon: Operation, section: "tasks", group: "operations" },
  { to: { name: "accounts" }, label: "账号列表", labelEn: "Accounts", icon: User, section: "accounts", group: "assets" },
  { to: { name: "devices" }, label: "受信任设备", labelEn: "Trusted Devices", icon: Monitor, section: "devices", group: "assets" },
  { to: { name: "family" }, label: "家庭共享", labelEn: "Family Sharing", icon: House, section: "family", group: "assets" },
  { to: { name: "aliases" }, label: "隐私邮箱", labelEn: "Hide My Email", icon: Message, section: "aliases", group: "business" },
  { to: { name: "pool" }, label: "邮箱池", labelEn: "Mailbox Pool", icon: Grid, section: "pool", group: "business" },
  { to: { name: "inbox" }, label: "收件箱", labelEn: "Inbox", icon: Postcard, section: "inbox", group: "business" },
  { to: { name: "records" }, label: "日志与审计", labelEn: "Logs & Audit", icon: Notebook, section: "records", group: "system" },
  { to: { name: "observability" }, label: "运行监测", labelEn: "Monitoring", icon: DataLine, section: "observability", group: "system" },
  { to: { name: "security" }, label: "安全设置", labelEn: "Security", icon: Lock, section: "security", group: "system" },
];

const route = useRoute();
const router = useRouter();
const auth = useAuth();
const logoutLoading = ref(false);
const navRef = ref(null);
const pillY = ref(0);
const pillHeight = ref(36);
const pillReady = ref(false);
const pillAnimated = ref(false);
const community = getCommunityConfig();
const { openCommunityDialog } = useCommunityDialog();

function openSidebarCommunity() {
  if (props.mode === "drawer") {
    emit("close");
  }
  openCommunityDialog({ source: "sidebar" });
}

const rootClasses = computed(() =>
  props.mode === "drawer"
    ? ["mobile-drawer__inner", "admin-sidebar--drawer"]
    : ["admin-sidebar", "lg-ios26-sidebar"],
);

const resolvedActiveSection = computed(() => {
  if (props.activeSection) return props.activeSection;
  if (route.path === "/family" || route.path.startsWith("/family/")) return "family";
  return getActiveAdminSection(route.path);
});

const resolvedEntries = computed(() => {
  void locale.value;
  if (Array.isArray(props.entries)) return props.entries;
  let lastGroup = "";
  return DEFAULT_SIDEBAR_ITEMS.flatMap((item) => {
    const out = [];
    if (item.group && item.group !== lastGroup) {
      lastGroup = item.group;
      const g = GROUP_LABELS[item.group];
      out.push({ kind: "group", key: `group:${item.group}`, label: g ? g.zh : item.group, labelEn: g ? g.en : item.group });
    }
    out.push({ kind: "item", key: `item:${item.section}`, ...item, badgeCount: 0 });
    return out;
  });
});

const lensPillStyle = computed(() => ({
  transform: `translate3d(0, ${pillY.value}px, 0)`,
  height: `${pillHeight.value}px`,
}));

function syncLensPill({ animate = false } = {}) {
  const container = navRef.value;
  if (!container || typeof container.querySelector !== "function") {
    pillReady.value = false;
    return;
  }
  const activeEl = container.querySelector(".admin-nav__item.is-active");
  if (!activeEl) {
    pillReady.value = false;
    pillAnimated.value = false;
    return;
  }
  const height = Number(activeEl.offsetHeight) || 0;
  if (height <= 0) {
    pillReady.value = false;
    pillAnimated.value = false;
    return;
  }
  const wasReady = pillReady.value;
  pillAnimated.value = Boolean(wasReady && animate);
  pillY.value = Number(activeEl.offsetTop) || 0;
  pillHeight.value = height;
  pillReady.value = true;
}

const preloader = createHoverRoutePreloader({ delayMs: 140 });
watch(() => route.fullPath, () => preloader.cancel());

async function performLogout() {
  if (logoutLoading.value) return;
  logoutLoading.value = true;
  ElMessage.closeAll();
  const splash = triggerLogoutTransitionSplash({ source: "sidebar" });
  try {
    await auth.logout({ checked: true });
  } catch (error) {
    showRequestError(
      error,
      tt("服务端退出失败，已清理本地会话。", "Server sign-out failed; local session cleared."),
    );
  } finally {
    logoutLoading.value = false;
  }
  try {
    await router.replace("/login");
  } catch {
    cancelTransitionSplash("logout-redirect-failed", { token: splash?.token });
    if (typeof window !== "undefined") {
      window.location.replace(`${ADMIN_BASE_PATH}/login`);
    }
  }
}

let resizeObserver = null;
const handleWindowResize = () => syncLensPill({ animate: false });
const handleDensityChange = () => {
  void nextTick(() => syncLensPill({ animate: false }));
};

watch(
  () => [resolvedActiveSection.value, resolvedEntries.value.length, locale.value],
  async ([, nextLen], [, prevLen]) => {
    await nextTick();
    syncLensPill({ animate: nextLen === prevLen });
  },
);

onMounted(() => {
  void nextTick(() => syncLensPill({ animate: false }));
  if (typeof globalThis.ResizeObserver === "function" && navRef.value) {
    resizeObserver = new globalThis.ResizeObserver(() => syncLensPill({ animate: false }));
    resizeObserver.observe(navRef.value);
  }
  globalThis.window?.addEventListener?.("resize", handleWindowResize, { passive: true });
  globalThis.window?.addEventListener?.(DENSITY_CHANGE_EVENT, handleDensityChange);
});

onBeforeUnmount(() => {
  preloader.cancel();
  resizeObserver?.disconnect?.();
  resizeObserver = null;
  globalThis.window?.removeEventListener?.("resize", handleWindowResize);
  globalThis.window?.removeEventListener?.(DENSITY_CHANGE_EVENT, handleDensityChange);
});
</script>

<style scoped>
/* Muse 2026 Token-Aligned Dual-Theme Liquid Glass Sidebar: blur(16px) saturate(180%) */
.lg-ios26-sidebar {
  color: #162235;
  background:
    linear-gradient(150deg, rgba(255, 255, 255, 0.56) 0%, rgba(232, 242, 255, 0.34) 55%, rgba(240, 236, 255, 0.40) 100%),
    rgba(255, 255, 255, 0.38);
  border: 1px solid rgba(182, 210, 248, 0.56);
  box-shadow:
    0 8px 24px rgba(15, 23, 42, 0.10),
    0 2px 4px rgba(15, 23, 42, 0.06),
    inset 0 1px 0 rgba(255, 255, 255, 0.72),
    inset 0 -1px 0 rgba(15, 23, 42, 0.05);
  -webkit-backdrop-filter: blur(16px) saturate(180%);
  backdrop-filter: blur(16px) saturate(180%);
}

.admin-sidebar--drawer { display: flex; flex-direction: column; flex: 1 1 auto; width: 100%; height: 100%; min-height: 0; overflow: hidden; color: #162235; background: transparent; border: 0; border-radius: 0; box-shadow: none; -webkit-backdrop-filter: none; backdrop-filter: none; }
.admin-sidebar--drawer .admin-sidebar__brand-row { flex: 0 0 auto; padding: 0 12px 10px 16px; padding-top: calc(14px + env(safe-area-inset-top, 0px)); border-bottom: 1px solid rgba(168, 198, 240, 0.34); }
.admin-sidebar--drawer .admin-drawer-close { margin-right: 0; }
.admin-sidebar--drawer .admin-nav { flex: 1 1 auto; min-height: 0; overflow-y: auto; overflow-x: hidden; overscroll-behavior: contain; -webkit-overflow-scrolling: touch; scrollbar-width: none; }
.admin-sidebar--drawer .admin-nav::-webkit-scrollbar { display: none; }
.admin-sidebar--drawer .admin-sidebar__footer { flex: 0 0 auto; padding: 10px 14px 0 16px; padding-bottom: calc(14px + env(safe-area-inset-bottom, 0px)); }

:deep(.app-brand__copy strong) { color: #070e1c; }
:deep(.app-brand__copy small) { color: #2b3c55; font-weight: 560; }
.admin-sidebar__brand-row { display: flex; align-items: center; justify-content: space-between; gap: 8px; }
.admin-sidebar__brand-row :deep(.app-brand) { flex: 1; min-width: 0; }
.admin-drawer-close {
  flex: 0 0 auto; width: 32px; height: 32px; margin-right: 12px; padding: 0;
  display: inline-flex; align-items: center; justify-content: center;
  border-radius: 10px; border: 1px solid rgba(148, 172, 206, 0.42);
  background: rgba(255, 255, 255, 0.56); color: #1e293b; cursor: pointer;
}
.admin-drawer-close svg { width: 15px; height: 15px; }

.admin-nav { position: relative; isolation: isolate; }
.admin-nav__group { color: #2b3d57; font-weight: 680; letter-spacing: 0.02em; }

.admin-nav__lens-pill {
  position: absolute; top: 0; left: 12px; right: 12px; z-index: 0; border-radius: 8px;
  pointer-events: none; opacity: 0;
  background: linear-gradient(180deg, rgba(255, 255, 255, 0.88) 0%, rgba(235, 245, 255, 0.74) 100%);
  border: 1px solid rgba(96, 165, 250, 0.34);
  box-shadow: inset 0 1px 0 rgba(255, 255, 255, 0.88), 0 4px 12px rgba(37, 99, 235, 0.10);
}
.admin-nav__lens-pill.is-visible { opacity: 1; }
.admin-nav__lens-pill.is-animated {
  transition:
    transform var(--lg-dur-morph, 340ms) var(--lg-ease-spring-fallback, cubic-bezier(0.22, 1, 0.36, 1)),
    height var(--lg-dur-morph, 340ms) var(--lg-ease-spring-fallback, cubic-bezier(0.22, 1, 0.36, 1)),
    opacity 160ms ease;
  transition-timing-function: var(--lg-ease-spring), var(--lg-ease-spring), ease;
}

.admin-nav__item { position: relative; z-index: 1; color: #101c2e; font-weight: 600; border-radius: 10px; }
.admin-nav__item:hover:not(.is-active) { color: #060c18; background: rgba(255, 255, 255, 0.56); border-color: rgba(168, 200, 244, 0.56); }
.admin-nav__item.is-active {
  color: #0044b2; font-weight: 680;
  background: linear-gradient(180deg, rgba(255, 255, 255, 0.92) 0%, rgba(232, 243, 255, 0.80) 100%);
  border-color: rgba(76, 148, 246, 0.44);
  box-shadow: inset 0 1px 0 rgba(255, 255, 255, 0.94), 0 4px 12px rgba(37, 99, 235, 0.12);
}
.admin-nav.has-lens-pill .admin-nav__item.is-active { background: transparent; border-color: transparent; box-shadow: none; }

.admin-nav__icon { background: rgba(255, 255, 255, 0.66); color: #334155; box-shadow: inset 0 1px 0 rgba(255, 255, 255, 0.85); }
.admin-nav__icon--cockpit, .admin-nav__icon--accounts, .admin-nav__icon--aliases, .admin-nav__icon--family { background: rgba(37, 99, 235, 0.12); color: #1d4ed8; }
.admin-nav__icon--approvals { background: rgba(245, 158, 11, 0.16); color: #b45309; }
.admin-nav__icon--inbox, .admin-nav__icon--pool { background: rgba(139, 92, 246, 0.14); color: #6d28d9; }
.admin-nav__icon--security, .admin-nav__icon--observability { background: rgba(16, 185, 129, 0.14); color: #047857; }

.admin-nav__label { flex: 1; min-width: 0; color: inherit; }
.admin-nav__badge { display: inline-flex; align-items: center; justify-content: center; min-width: 18px; height: 18px; padding: 0 6px; border-radius: 999px; font-size: 11px; font-weight: 700; line-height: 1; }
.admin-nav__badge--active { background: var(--primary-soft); color: var(--primary); }
.admin-nav__badge--warn { background: rgba(245, 158, 11, 0.18); color: #b45309; }
.admin-sidebar__footer { border-top-color: rgba(168, 198, 240, 0.44); }
.admin-sidebar__qq, .admin-sidebar__username, .quiet-action { color: #334155; }
.admin-sidebar__community {
  display: flex;
  flex-direction: column;
  gap: 7px;
  padding: 9px 10px;
  margin-bottom: 8px;
  border-radius: 12px;
  background: linear-gradient(155deg, rgba(255, 255, 255, 0.72) 0%, rgba(232, 244, 255, 0.54) 100%);
  border: 1px solid rgba(147, 197, 253, 0.52);
  box-shadow: inset 0 1px 0 rgba(255, 255, 255, 0.85), 0 3px 10px rgba(37, 99, 235, 0.08);
}
.admin-sidebar__community-head {
  display: flex;
  align-items: center;
  gap: 8px;
  width: 100%;
  padding: 0;
  border: 0;
  background: transparent;
  text-align: left;
  cursor: pointer;
  color: inherit;
}
.admin-sidebar__community-icon {
  flex: 0 0 auto;
  width: 26px;
  height: 26px;
  border-radius: 8px;
  display: inline-flex;
  align-items: center;
  justify-content: center;
  background: rgba(37, 99, 235, 0.14);
  color: #1d4ed8;
}
.admin-sidebar__community-icon svg { width: 14px; height: 14px; }
.admin-sidebar__community-copy {
  flex: 1 1 auto;
  min-width: 0;
  display: flex;
  flex-direction: column;
  gap: 1px;
}
.admin-sidebar__community-copy strong {
  font-size: 12.5px;
  font-weight: 700;
  line-height: 1.25;
  color: #0f172a;
}
.admin-sidebar__community-copy small {
  font-size: 11px;
  line-height: 1.2;
  color: #475569;
  white-space: nowrap;
  overflow: hidden;
  text-overflow: ellipsis;
}
.admin-sidebar__community-qr {
  flex: 0 0 auto;
  padding: 2px 7px;
  border-radius: 999px;
  font-size: 11px;
  font-weight: 700;
  background: rgba(37, 99, 235, 0.12);
  color: #1d4ed8;
  white-space: nowrap;
}
.admin-sidebar__community-links {
  display: grid;
  grid-template-columns: minmax(0, 1.72fr) minmax(0, 0.82fr);
  gap: 6px;
}
.admin-sidebar__community-pill {
  display: inline-flex;
  align-items: center;
  justify-content: center;
  min-height: 26px;
  padding: 0 6px;
  border-radius: 8px;
  font-size: 10.5px;
  font-weight: 680;
  text-decoration: none;
  white-space: nowrap;
  overflow: hidden;
  text-overflow: ellipsis;
  transition: filter 0.15s ease, background-color 0.15s ease;
}
.admin-sidebar__community-pill--qq {
  background: rgba(2, 132, 199, 0.14);
  border: 1px solid rgba(2, 132, 199, 0.28);
  color: #0369a1;
}
.admin-sidebar__community-pill--tg {
  background: rgba(14, 165, 233, 0.14);
  border: 1px solid rgba(14, 165, 233, 0.28);
  color: #0284c7;
}
.admin-sidebar__community-pill:hover { filter: brightness(0.95); }
</style>

<style>
/* Root-level dark / lite theme overrides kept unscoped so Vue never scopes the html ancestor */
html:is(.dark, [data-theme="dark"]) .admin-sidebar--drawer { color: #eef5ff; }
html:is(.dark, [data-theme="dark"]) .admin-sidebar--drawer .admin-sidebar__brand-row { border-bottom-color: rgba(165, 208, 255, 0.16); }
html:is(.dark, [data-theme="dark"]) .lg-ios26-sidebar {
  color: #eef5ff;
  background: linear-gradient(150deg, rgba(22, 38, 68, 0.38) 0%, rgba(10, 18, 34, 0.42) 55%, rgba(16, 26, 50, 0.40) 100%);
  border: 1px solid rgba(165, 208, 255, 0.24);
  box-shadow: 0 12px 28px rgba(0, 0, 0, 0.36), 0 2px 6px rgba(0, 0, 0, 0.24), inset 0 1px 0 rgba(255, 255, 255, 0.38), inset 0 -1px 0 rgba(0, 0, 0, 0.35);
  -webkit-backdrop-filter: blur(16px) saturate(180%);
  backdrop-filter: blur(16px) saturate(180%);
}
html:is([data-lg-intensity="tinted"], :not([data-lg-intensity])):not(.dark):not([data-theme="dark"]):not([data-lg-quality="lite"]) .lg-ios26-sidebar {
  background: var(--lg-glass-tint-sidebar, linear-gradient(180deg, rgba(236, 245, 255, 0.34) 0%, rgba(224, 239, 255, 0.29) 100%));
  border: 1px solid var(--lg-chrome-seam, rgba(104, 142, 194, 0.24));
  box-shadow: var(
    --lg-chrome-shadow,
    0 8px 24px rgba(15, 23, 42, 0.09),
    0 2px 4px rgba(15, 23, 42, 0.05),
    inset 0 1px 0 rgba(255, 255, 255, 0.68),
    inset 0 -1px 0 rgba(15, 23, 42, 0.05)
  );
  -webkit-backdrop-filter: blur(var(--lg-frosted-chrome, 18px)) saturate(var(--lg-glass-saturate, 142%));
  backdrop-filter: blur(var(--lg-frosted-chrome, 18px)) saturate(var(--lg-glass-saturate, 142%));
}
html:is(.dark, [data-theme="dark"]):is([data-lg-intensity="tinted"], :not([data-lg-intensity])):not([data-lg-quality="lite"]) .lg-ios26-sidebar {
  background: var(--lg-glass-tint-sidebar, rgba(14, 21, 38, 0.62));
  border: 1px solid var(--lg-chrome-seam, rgba(158, 192, 238, 0.22));
  box-shadow: var(
    --lg-chrome-shadow,
    0 12px 28px rgba(0, 0, 0, 0.38),
    0 2px 6px rgba(0, 0, 0, 0.24),
    inset 0 1px 0 rgba(226, 238, 255, 0.20),
    inset 0 -1px 0 rgba(0, 0, 0, 0.35)
  );
  -webkit-backdrop-filter: blur(var(--lg-frosted-chrome, 18px)) saturate(var(--lg-glass-saturate, 155%));
  backdrop-filter: blur(var(--lg-frosted-chrome, 18px)) saturate(var(--lg-glass-saturate, 155%));
}
html[data-lg-intensity="clear"]:not(.dark):not([data-theme="dark"]):not([data-lg-quality="lite"]) .lg-ios26-sidebar {
  background: var(--lg-glass-tint-sidebar, linear-gradient(180deg, rgba(240, 247, 255, 0.22) 0%, rgba(232, 243, 255, 0.16) 100%));
  border: 1px solid var(--lg-chrome-seam, rgba(136, 170, 214, 0.34));
  -webkit-backdrop-filter: blur(var(--lg-frosted-chrome, 8px)) saturate(var(--lg-glass-saturate, 126%)) brightness(var(--lg-glass-brightness, 100%));
  backdrop-filter: blur(var(--lg-frosted-chrome, 8px)) saturate(var(--lg-glass-saturate, 126%)) brightness(var(--lg-glass-brightness, 100%));
}
html:is(.dark, [data-theme="dark"])[data-lg-intensity="clear"]:not([data-lg-quality="lite"]) .lg-ios26-sidebar {
  background: var(--lg-glass-tint-sidebar, linear-gradient(180deg, rgba(16, 27, 50, 0.24) 0%, rgba(10, 18, 36, 0.18) 100%));
  border: 1px solid var(--lg-chrome-seam, rgba(165, 208, 255, 0.22));
  -webkit-backdrop-filter: blur(var(--lg-frosted-chrome, 8px)) saturate(var(--lg-glass-saturate, 124%)) brightness(var(--lg-glass-brightness, 100%));
  backdrop-filter: blur(var(--lg-frosted-chrome, 8px)) saturate(var(--lg-glass-saturate, 124%)) brightness(var(--lg-glass-brightness, 100%));
}
html[data-lg-intensity="solid"] .lg-ios26-sidebar {
  background: var(--lg-glass-tint-sidebar, rgba(246, 248, 252, 0.99));
  border: 1px solid rgba(15, 23, 42, 0.11);
  box-shadow: 0 8px 20px rgba(15, 23, 42, 0.08), 0 1px 3px rgba(15, 23, 42, 0.05);
  -webkit-backdrop-filter: none !important;
  backdrop-filter: none !important;
}
html:is(.dark, [data-theme="dark"])[data-lg-intensity="solid"] .lg-ios26-sidebar {
  background: var(--lg-glass-tint-sidebar, rgba(18, 24, 36, 0.99));
  border: 1px solid rgba(148, 178, 218, 0.16);
  box-shadow: 0 10px 24px rgba(0, 0, 0, 0.38), 0 1px 3px rgba(0, 0, 0, 0.24);
  -webkit-backdrop-filter: none !important;
  backdrop-filter: none !important;
}
html[data-lg-quality="lite"] .lg-ios26-sidebar { -webkit-backdrop-filter: none !important; backdrop-filter: none !important; background: rgba(248, 251, 255, 0.94); }
html:is(.dark, [data-theme="dark"])[data-lg-quality="lite"] .lg-ios26-sidebar { -webkit-backdrop-filter: none !important; backdrop-filter: none !important; background: rgba(14, 24, 44, 0.94); }
html:is(.dark, [data-theme="dark"]) :is(.lg-ios26-sidebar, .admin-sidebar--drawer) .app-brand__copy strong { color: #f8fbff !important; }
html:is(.dark, [data-theme="dark"]) :is(.lg-ios26-sidebar, .admin-sidebar--drawer) .app-brand__copy small { color: #c7d9f2 !important; }
html:is(.dark, [data-theme="dark"]) :is(.lg-ios26-sidebar, .admin-sidebar--drawer) .admin-drawer-close { border-color: rgba(165, 208, 255, 0.28); background: rgba(15, 26, 48, 0.62); color: #eef5ff; }
html:is(.dark, [data-theme="dark"]) :is(.lg-ios26-sidebar, .admin-sidebar--drawer) .admin-nav__group { color: #b9cde8; }
html:is(.dark, [data-theme="dark"]) :is(.lg-ios26-sidebar, .admin-sidebar--drawer) .admin-nav__lens-pill {
  background: linear-gradient(180deg, rgba(96, 165, 250, 0.30) 0%, rgba(37, 99, 235, 0.18) 100%);
  border-color: rgba(147, 197, 253, 0.36);
  box-shadow: inset 0 1px 0 rgba(255, 255, 255, 0.42), 0 4px 14px rgba(2, 8, 23, 0.34);
}
html:is(.dark, [data-theme="dark"]) :is(.lg-ios26-sidebar, .admin-sidebar--drawer) .admin-nav__item,
html:is(.dark, [data-theme="dark"]) :is(.lg-ios26-sidebar, .admin-sidebar--drawer) .admin-nav__item .admin-nav__label { color: #eef5ff !important; }
html:is(.dark, [data-theme="dark"]) :is(.lg-ios26-sidebar, .admin-sidebar--drawer) .admin-nav__item:hover:not(.is-active) { color: #ffffff !important; background: rgba(148, 197, 255, 0.12); border-color: rgba(165, 208, 255, 0.22); }
html:is(.dark, [data-theme="dark"]) :is(.lg-ios26-sidebar, .admin-sidebar--drawer) .admin-nav__item.is-active {
  color: #f8fbff !important;
  background: linear-gradient(180deg, rgba(96, 165, 250, 0.30) 0%, rgba(37, 99, 235, 0.18) 100%);
  border-color: rgba(147, 197, 253, 0.36);
  box-shadow: inset 0 1px 0 rgba(255, 255, 255, 0.42), 0 4px 14px rgba(2, 8, 23, 0.34);
}
html:is(.dark, [data-theme="dark"]) :is(.lg-ios26-sidebar, .admin-sidebar--drawer) .admin-nav__item.is-active .admin-nav__label { color: #f8fbff !important; }
html:is(.dark, [data-theme="dark"]) :is(.lg-ios26-sidebar, .admin-sidebar--drawer) .admin-nav.has-lens-pill .admin-nav__item.is-active { background: transparent; border-color: transparent; box-shadow: none; }
html:is(.dark, [data-theme="dark"]) :is(.lg-ios26-sidebar, .admin-sidebar--drawer) .admin-nav__icon { background: rgba(148, 197, 255, 0.14); color: #e6effb; box-shadow: inset 0 1px 0 rgba(255, 255, 255, 0.16); }
html:is(.dark, [data-theme="dark"]) :is(.lg-ios26-sidebar, .admin-sidebar--drawer) :is(.admin-nav__icon--cockpit, .admin-nav__icon--accounts, .admin-nav__icon--aliases, .admin-nav__icon--family) { background: rgba(59, 130, 246, 0.24); color: #93c5fd; }
html:is(.dark, [data-theme="dark"]) :is(.lg-ios26-sidebar, .admin-sidebar--drawer) .admin-nav__icon--approvals { background: rgba(245, 158, 11, 0.22); color: #fcd34d; }
html:is(.dark, [data-theme="dark"]) :is(.lg-ios26-sidebar, .admin-sidebar--drawer) :is(.admin-nav__icon--inbox, .admin-nav__icon--pool) { background: rgba(168, 85, 247, 0.24); color: #d8b4fe; }
html:is(.dark, [data-theme="dark"]) :is(.lg-ios26-sidebar, .admin-sidebar--drawer) :is(.admin-nav__icon--security, .admin-nav__icon--observability) { background: rgba(34, 197, 94, 0.22); color: #86efac; }
html:is(.dark, [data-theme="dark"]) :is(.lg-ios26-sidebar, .admin-sidebar--drawer) .admin-nav__badge--warn { background: rgba(245, 158, 11, 0.24); color: #fcd34d; }
html:is(.dark, [data-theme="dark"]) :is(.lg-ios26-sidebar, .admin-sidebar--drawer) .admin-sidebar__footer { border-top-color: rgba(165, 208, 255, 0.20); }
html:is(.dark, [data-theme="dark"]) :is(.lg-ios26-sidebar, .admin-sidebar--drawer) :is(.admin-sidebar__qq, .admin-sidebar__username, .quiet-action) { color: #dbeafe; }
html:is(.dark, [data-theme="dark"]) :is(.lg-ios26-sidebar, .admin-sidebar--drawer) .admin-sidebar__community {
  background: linear-gradient(155deg, rgba(30, 58, 110, 0.42) 0%, rgba(15, 28, 56, 0.48) 100%);
  border-color: rgba(147, 197, 253, 0.28);
  box-shadow: inset 0 1px 0 rgba(255, 255, 255, 0.18), 0 4px 12px rgba(2, 8, 23, 0.30);
}
html:is(.dark, [data-theme="dark"]) :is(.lg-ios26-sidebar, .admin-sidebar--drawer) .admin-sidebar__community-icon {
  background: rgba(59, 130, 246, 0.26);
  color: #93c5fd;
}
html:is(.dark, [data-theme="dark"]) :is(.lg-ios26-sidebar, .admin-sidebar--drawer) .admin-sidebar__community-copy strong { color: #f8fbff; }
html:is(.dark, [data-theme="dark"]) :is(.lg-ios26-sidebar, .admin-sidebar--drawer) .admin-sidebar__community-copy small { color: #b9cde8; }
html:is(.dark, [data-theme="dark"]) :is(.lg-ios26-sidebar, .admin-sidebar--drawer) .admin-sidebar__community-qr {
  background: rgba(59, 130, 246, 0.26);
  color: #bfdbfe;
}
html:is(.dark, [data-theme="dark"]) :is(.lg-ios26-sidebar, .admin-sidebar--drawer) .admin-sidebar__community-pill--qq {
  background: rgba(56, 189, 248, 0.18);
  border-color: rgba(56, 189, 248, 0.32);
  color: #bae6fd;
}
html:is(.dark, [data-theme="dark"]) :is(.lg-ios26-sidebar, .admin-sidebar--drawer) .admin-sidebar__community-pill--tg {
  background: rgba(14, 165, 233, 0.22);
  border-color: rgba(56, 189, 248, 0.34);
  color: #7dd3fc;
}
html:is([data-lg-intensity="tinted"], :not([data-lg-intensity])):not(.dark):not([data-theme="dark"]) :is(.lg-ios26-sidebar, .admin-sidebar--drawer) .admin-sidebar__community {
  background: linear-gradient(180deg, rgba(234, 244, 255, 0.28) 0%, rgba(220, 236, 255, 0.22) 100%);
  border-color: rgba(104, 142, 194, 0.24);
  box-shadow: inset 0 1px 0 rgba(255, 255, 255, 0.68), 0 3px 10px rgba(37, 99, 235, 0.06);
}
html:is([data-lg-intensity="tinted"], [data-lg-intensity="clear"], :not([data-lg-intensity])):not(.dark):not([data-theme="dark"]) :is(.lg-ios26-sidebar, .admin-sidebar--drawer) .admin-sidebar__community-copy small { color: #2b3d57; }
html:is([data-lg-intensity="tinted"], [data-lg-intensity="clear"], :not([data-lg-intensity])):not(.dark):not([data-theme="dark"]) :is(.lg-ios26-sidebar, .admin-sidebar--drawer) .admin-sidebar__community-qr { color: #0052b8; }
html:is([data-lg-intensity="tinted"], [data-lg-intensity="clear"], :not([data-lg-intensity])):not(.dark):not([data-theme="dark"]) :is(.lg-ios26-sidebar, .admin-sidebar--drawer) .admin-sidebar__community-pill--qq { color: #035388; }
html:is([data-lg-intensity="tinted"], [data-lg-intensity="clear"], :not([data-lg-intensity])):not(.dark):not([data-theme="dark"]) :is(.lg-ios26-sidebar, .admin-sidebar--drawer) .admin-sidebar__community-pill--tg { color: #0052b8; }
html:is([data-lg-intensity="tinted"], [data-lg-intensity="clear"], :not([data-lg-intensity])):not(.dark):not([data-theme="dark"]) :is(.lg-ios26-sidebar, .admin-sidebar--drawer) .admin-nav__badge--warn { color: #713f12; }
</style>
