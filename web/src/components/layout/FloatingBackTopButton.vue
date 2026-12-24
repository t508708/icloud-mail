<template>
  <template v-if="useMobileTopbarDock">
    <Teleport to="#admin-topbar-mobile-backtop">
      <Transition name="lg-backtop-fade">
        <button
          v-if="visible"
          type="button"
          class="lg-floating-backtop lg-floating-backtop--topbar"
          data-testid="floating-back-top"
          :aria-label="labelText"
          :title="labelText"
          @click="scrollToTop"
        >
          <svg
            class="lg-floating-backtop__icon"
            viewBox="0 0 16 16"
            width="14"
            height="14"
            fill="none"
            aria-hidden="true"
          >
            <path
              d="M8 12.75V3.5M8 3.5L4.25 7.25M8 3.5L11.75 7.25"
              stroke="currentColor"
              stroke-width="1.85"
              stroke-linecap="round"
              stroke-linejoin="round"
            />
          </svg>
          <span class="lg-floating-backtop__label">{{ labelText }}</span>
        </button>
      </Transition>
    </Teleport>
  </template>
  <template v-else>
    <Teleport to="body">
      <Transition name="lg-backtop-fade">
        <button
          v-if="visible"
          type="button"
          class="lg-floating-backtop"
          data-testid="floating-back-top"
          :aria-label="labelText"
          :title="labelText"
          @click="scrollToTop"
        >
          <svg
            class="lg-floating-backtop__icon"
            viewBox="0 0 16 16"
            width="15"
            height="15"
            fill="none"
            aria-hidden="true"
          >
            <path
              d="M8 12.75V3.5M8 3.5L4.25 7.25M8 3.5L11.75 7.25"
              stroke="currentColor"
              stroke-width="1.75"
              stroke-linecap="round"
              stroke-linejoin="round"
            />
          </svg>
          <span class="lg-floating-backtop__label">{{ labelText }}</span>
        </button>
      </Transition>
    </Teleport>
  </template>
</template>

<script setup>
import { computed, nextTick, onBeforeUnmount, onMounted, ref, watch } from "vue";
import { useRoute } from "vue-router";
import { useI18n } from "../../i18n/index.js";

const SCROLL_THRESHOLD_DESKTOP_PX = 140;
const SCROLL_THRESHOLD_MOBILE_PX = 280;
const INNER_SCROLL_CLASSES = [
  "inbox-message-list", "inbox-global-list", "inbox-detail-pane", "admin-content", "el-table-v2__body",
];

const { t } = useI18n();
const labelText = computed(() => t("common.backToTop"));
const route = useRoute();
const visible = ref(false);
const isMobileViewport = ref(false);
const topbarSlotReady = ref(false);
let lastScrolledEl = null;
let scrollContainers = [];

const useMobileTopbarDock = computed(() => isMobileViewport.value && topbarSlotReady.value);

const activeThreshold = computed(() =>
  isMobileViewport.value ? SCROLL_THRESHOLD_MOBILE_PX : SCROLL_THRESHOLD_DESKTOP_PX,
);

function hasScrolledContainer(threshold) {
  if (lastScrolledEl && document.contains(lastScrolledEl) && lastScrolledEl.scrollTop > threshold) {
    return true;
  }
  for (const nodes of scrollContainers) {
    for (const node of nodes) {
      if (node.scrollTop > threshold) return true;
    }
  }
  return false;
}

function syncViewportMode() {
  if (typeof window === "undefined") return;
  isMobileViewport.value = Number(window.innerWidth || 1280) <= 900;
  topbarSlotReady.value =
    typeof document !== "undefined" && Boolean(document.getElementById("admin-topbar-mobile-backtop"));
}

function syncScrollState(event) {
  if (typeof window === "undefined") return;
  const docTop =
    window.scrollY ||
    document.documentElement?.scrollTop ||
    document.body?.scrollTop ||
    0;

  const target = event?.target;
  if (
    target &&
    target !== document &&
    target !== window &&
    target !== document.documentElement &&
    target !== document.body &&
    "scrollTop" in target &&
    !target.closest?.(".el-popper, .el-dialog, .el-drawer")
  ) {
    lastScrolledEl = target;
  }
  const threshold = activeThreshold.value;
  visible.value = docTop > threshold || hasScrolledContainer(threshold);
}

function scrollToTop() {
  if (typeof window === "undefined") return;
  const prefersReduced =
    typeof window.matchMedia === "function" &&
    window.matchMedia("(prefers-reduced-motion: reduce)").matches;
  const behavior = prefersReduced ? "auto" : "smooth";

  window.scrollTo({ top: 0, behavior });

  if (typeof document !== "undefined") {
    const targets = new Set();
    for (const nodes of scrollContainers) {
      for (const node of nodes) targets.add(node);
    }
    if (lastScrolledEl && document.contains(lastScrolledEl)) {
      targets.add(lastScrolledEl);
    }
    for (const el of targets) {
      if (el && Number(el.scrollTop) > 0) {
        if (typeof el.scrollTo === "function") {
          el.scrollTo({ top: 0, behavior });
        } else {
          el.scrollTop = 0;
        }
      }
    }
  }

  visible.value = false;
}

watch(
  () => route.fullPath,
  () => {
    lastScrolledEl = null;
    pendingScrollEvent = null;
    void nextTick(syncViewportAndScroll);
  },
);

let scrollRafId = 0;
let pendingScrollEvent = null;

function scheduleScrollSync(event) {
  pendingScrollEvent = event || pendingScrollEvent;
  if (scrollRafId) return;
  if (typeof window !== "undefined" && typeof window.requestAnimationFrame === "function") {
    scrollRafId = window.requestAnimationFrame(() => {
      scrollRafId = 0;
      const ev = pendingScrollEvent;
      pendingScrollEvent = null;
      syncScrollState(ev);
    });
  } else {
    const ev = pendingScrollEvent;
    pendingScrollEvent = null;
    syncScrollState(ev);
  }
}

function syncViewportAndScroll() {
  syncViewportMode();
  syncScrollState();
}

onMounted(() => {
  // Live collections follow mounted and removed panes across route changes.
  scrollContainers = INNER_SCROLL_CLASSES.map((name) => document.getElementsByClassName(name));
  window.addEventListener("scroll", scheduleScrollSync, { passive: true });
  window.addEventListener("resize", syncViewportAndScroll, { passive: true });
  document.addEventListener("scroll", scheduleScrollSync, {
    capture: true,
    passive: true,
  });
  syncViewportAndScroll();
});

onBeforeUnmount(() => {
  if (scrollRafId && typeof window !== "undefined" && typeof window.cancelAnimationFrame === "function") {
    window.cancelAnimationFrame(scrollRafId);
  }
  scrollRafId = 0;
  pendingScrollEvent = null;
  scrollContainers = [];
  lastScrolledEl = null;
  window.removeEventListener("scroll", scheduleScrollSync);
  window.removeEventListener("resize", syncViewportAndScroll);
  document.removeEventListener("scroll", scheduleScrollSync, { capture: true });
});
</script>

<style scoped>
.lg-floating-backtop {
  position: fixed;
  right: max(18px, calc(env(safe-area-inset-right, 0px) + 16px));
  bottom: max(22px, calc(env(safe-area-inset-bottom, 0px) + 18px));
  z-index: 1850;
  display: inline-flex;
  align-items: center;
  gap: 5px;
  height: 34px;
  padding: 0 13px 0 10px;
  border-radius: 999px;
  border: 1px solid var(--lg-popper-rim, var(--border-strong));
  background: var(--lg-popper-bg, var(--surface));
  color: var(--lg-text-strong, var(--text));
  box-shadow:
    inset 0 1px 0 rgba(255, 255, 255, 0.42),
    0 10px 24px -6px rgba(15, 23, 42, 0.24),
    0 2px 8px rgba(37, 99, 235, 0.14);
  font-size: 12px;
  font-weight: 660;
  line-height: 1;
  white-space: nowrap;
  cursor: pointer;
  user-select: none;
  -webkit-backdrop-filter: none !important;
  backdrop-filter: none !important;
  transition:
    transform 160ms ease,
    border-color 160ms ease,
    box-shadow 160ms ease,
    color 160ms ease;
}

.lg-floating-backtop:hover {
  color: var(--primary);
  border-color: color-mix(in srgb, var(--primary) 52%, var(--lg-popper-rim));
  transform: translateY(-2px);
  box-shadow:
    inset 0 1px 0 rgba(255, 255, 255, 0.56),
    0 14px 28px -6px rgba(15, 23, 42, 0.30),
    0 4px 12px rgba(37, 99, 235, 0.22);
}

.lg-floating-backtop:active {
  transform: translateY(0) scale(0.975);
}

.lg-floating-backtop:focus-visible {
  outline: 2px solid var(--primary);
  outline-offset: 2px;
}

.lg-floating-backtop__icon {
  flex: 0 0 auto;
  color: var(--primary);
}

.lg-backtop-fade-enter-active,
.lg-backtop-fade-leave-active {
  transition: opacity 180ms ease, transform 180ms ease;
}

.lg-backtop-fade-enter-from,
.lg-backtop-fade-leave-to {
  opacity: 0;
  transform: translateY(10px) scale(0.95);
}

.lg-floating-backtop--topbar {
  position: static;
  right: auto;
  bottom: auto;
  z-index: auto;
  flex: 0 0 auto;
  width: 28px;
  height: 28px;
  padding: 0;
  justify-content: center;
  border-radius: 999px;
  border: 1px solid var(--lg-chip-glass-rim, var(--lg-popper-rim, var(--border-strong)));
  background: var(--lg-chip-glass-bg, var(--lg-popper-bg, var(--surface)));
  box-shadow: var(--lg-chip-glass-shadow, inset 0 1px 0 rgba(255, 255, 255, 0.42));
}

.lg-floating-backtop--topbar .lg-floating-backtop__label {
  display: none;
}

.lg-floating-backtop--topbar:hover {
  transform: translateY(-1px);
}

@media (max-width: 960px) {
  .lg-floating-backtop:not(.lg-floating-backtop--topbar) {
    right: max(4px, calc(env(safe-area-inset-right, 0px) + 4px));
    bottom: max(6px, calc(env(safe-area-inset-bottom, 0px) + 6px));
    width: 30px;
    height: 30px;
    padding: 0;
    justify-content: center;
    opacity: 0.9;
  }
  .lg-floating-backtop__label {
    display: none;
  }
}
</style>

<style>
html:is(.dark, [data-theme="dark"]) .lg-floating-backtop {
  color: #eef5ff;
  background: linear-gradient(168deg, rgba(22, 36, 62, 0.96) 0%, rgba(14, 24, 44, 0.94) 100%);
  border-color: rgba(154, 198, 255, 0.42);
  box-shadow:
    inset 0 1px 0 rgba(220, 238, 255, 0.22),
    0 12px 26px -6px rgba(2, 6, 18, 0.54),
    0 2px 8px rgba(0, 0, 0, 0.34);
}

html:is(.dark, [data-theme="dark"]) .lg-floating-backtop .lg-floating-backtop__icon {
  color: #72b4ff;
}

html:is(.dark, [data-theme="dark"]) .lg-floating-backtop:hover {
  color: #ffffff;
  border-color: rgba(147, 197, 253, 0.62);
}
</style>
