<template>
  <Teleport to="body">
    <div
      v-if="visible"
      class="lg-prism-splash"
      :class="{
        'is-leaving': phase === 'leaving',
        'is-reduced-motion': reducedMotion,
      }"
      data-prism-splash="active"
      aria-hidden="true"
    >
      <div class="lg-prism-splash__backdrop" />
      <div class="lg-prism-splash__prism">
        <div class="lg-prism-splash__sheen" />
        <div class="lg-prism-splash__glyph">
          <svg viewBox="0 0 32 32" width="28" height="28" fill="none" aria-hidden="true">
            <rect x="3" y="6" width="26" height="20" rx="5" stroke="currentColor" stroke-width="2.2" />
            <path d="M5.5 9.2L16 17.4L26.5 9.2" stroke="currentColor" stroke-width="2.2" stroke-linecap="round" stroke-linejoin="round" />
          </svg>
        </div>
        <div class="lg-prism-splash__meta">
          <strong>{{ t("brand.title", {}, "隐私邮箱") }}</strong>
          <span>{{ t("brand.subtitle", {}, "收件与邮箱池") }}</span>
        </div>
      </div>
    </div>
  </Teleport>
</template>

<script setup>
import { onBeforeUnmount, onMounted, ref } from "vue";
import { useI18n } from "../../i18n/index.js";
import {
  SPLASH_DURATION_MS,
  markSplashPlayedThisSession,
  shouldAutoPlaySplash,
} from "../../utils/splashPreference.js";

const { t } = useI18n();
const visible = ref(false);
const phase = ref("idle");
const reducedMotion = ref(false);
let leaveTimer = 0;
let unmountTimer = 0;

function clearTimers() {
  if (leaveTimer) {
    clearTimeout(leaveTimer);
    leaveTimer = 0;
  }
  if (unmountTimer) {
    clearTimeout(unmountTimer);
    unmountTimer = 0;
  }
}

function detectReducedMotion() {
  if (typeof window === "undefined" || typeof window.matchMedia !== "function") return false;
  return Boolean(window.matchMedia("(prefers-reduced-motion: reduce)").matches);
}

function playSplash() {
  clearTimers();
  reducedMotion.value = detectReducedMotion();
  if (reducedMotion.value) {
    markSplashPlayedThisSession();
    visible.value = false;
    phase.value = "idle";
    return;
  }
  visible.value = true;
  phase.value = "active";
  markSplashPlayedThisSession();
  const totalDuration = SPLASH_DURATION_MS;
  const fadeOutMs = 180;
  const holdMs = Math.max(200, totalDuration - fadeOutMs);
  leaveTimer = setTimeout(() => {
    leaveTimer = 0;
    phase.value = "leaving";
  }, holdMs);
  unmountTimer = setTimeout(() => {
    unmountTimer = 0;
    visible.value = false;
    phase.value = "idle";
  }, holdMs + fadeOutMs + 20);
}

onMounted(() => {
  if (shouldAutoPlaySplash()) {
    playSplash();
  }
});

onBeforeUnmount(() => {
  clearTimers();
});
</script>

<style>
.lg-prism-splash {
  position: fixed;
  inset: 0;
  z-index: 4200;
  display: grid;
  place-items: center;
  pointer-events: none;
  user-select: none;
  contain: layout style paint;
  opacity: 1;
  transition: opacity 180ms ease-out;
}

.lg-prism-splash.is-leaving {
  opacity: 0;
}

.lg-prism-splash__backdrop {
  position: absolute;
  inset: 0;
  background: radial-gradient(
    circle at 50% 44%,
    rgba(var(--lg-glow-rgb, 118, 162, 232), 0.20),
    rgba(244, 248, 255, 0.50) 52%,
    rgba(235, 242, 252, 0.30) 100%
  );
  backdrop-filter: blur(10px) saturate(145%);
  -webkit-backdrop-filter: blur(10px) saturate(145%);
}

html:is(.dark, [data-theme="dark"]) .lg-prism-splash__backdrop {
  background: radial-gradient(
    circle at 50% 44%,
    rgba(var(--lg-glow-rgb, 96, 146, 232), 0.28),
    rgba(11, 17, 30, 0.64) 54%,
    rgba(8, 13, 24, 0.42) 100%
  );
}

.lg-prism-splash__prism {
  position: relative;
  display: flex;
  align-items: center;
  gap: 14px;
  padding: 16px 26px 16px 18px;
  border-radius: var(--lg-r-dialog, 20px);
  border: 1px solid var(--lg-token-border, rgba(255, 255, 255, 0.46));
  background: linear-gradient(
    145deg,
    rgba(255, 255, 255, 0.86),
    rgba(240, 247, 255, 0.68)
  );
  box-shadow:
    0 20px 48px -14px rgba(var(--lg-glow-rgb, 80, 132, 224), 0.34),
    inset 0 1px 1.4px rgba(255, 255, 255, 0.75);
  overflow: hidden;
  will-change: transform, opacity;
  opacity: 1;
  transform: translate3d(0, 0, 0) scale(1);
  transition: transform 180ms ease-out;
  animation: lg-prism-pop-in 190ms cubic-bezier(0.22, 1, 0.36, 1) both;
}

.lg-prism-splash.is-leaving .lg-prism-splash__prism {
  transform: translate3d(0, -6px, 0) scale(1.025);
}

html:is(.dark, [data-theme="dark"]) .lg-prism-splash__prism {
  background: linear-gradient(
    145deg,
    rgba(26, 38, 62, 0.90),
    rgba(17, 26, 44, 0.80)
  );
  box-shadow:
    0 20px 48px -14px rgba(0, 0, 0, 0.56),
    inset 0 1px 1.2px rgba(255, 255, 255, 0.24);
}

.lg-prism-splash__sheen {
  position: absolute;
  inset: -40% -60%;
  background: linear-gradient(
    112deg,
    transparent 34%,
    rgba(122, 198, 255, 0.28) 44%,
    rgba(255, 255, 255, 0.76) 50%,
    rgba(198, 152, 255, 0.28) 56%,
    transparent 66%
  );
  transform: translate3d(-65%, 0, 0);
  animation: lg-prism-sheen 520ms cubic-bezier(0.22, 1, 0.36, 1) 40ms forwards;
}

.lg-prism-splash__glyph {
  position: relative;
  z-index: 1;
  width: 44px;
  height: 44px;
  border-radius: 13px;
  display: grid;
  place-items: center;
  color: #fff;
  background: linear-gradient(135deg, #2563eb 0%, #3b82f6 52%, #6366f1 100%);
  box-shadow: 0 8px 18px -6px rgba(37, 99, 235, 0.55);
}

.lg-prism-splash__meta {
  position: relative;
  z-index: 1;
  display: flex;
  flex-direction: column;
  gap: 2px;
}

.lg-prism-splash__meta strong {
  font-size: 16px;
  font-weight: 700;
  letter-spacing: -0.01em;
  color: var(--lg-text-strong, #0f172a);
}

.lg-prism-splash__meta span {
  font-size: 12px;
  color: var(--lg-text-muted, #475569);
}

.lg-prism-splash.is-reduced-motion .lg-prism-splash__sheen {
  display: none;
}

.lg-prism-splash.is-reduced-motion .lg-prism-splash__prism {
  animation: none;
}

@keyframes lg-prism-pop-in {
  0% {
    opacity: 0.72;
    transform: translate3d(0, 10px, 0) scale(0.94);
  }
  100% {
    opacity: 1;
    transform: translate3d(0, 0, 0) scale(1);
  }
}

@keyframes lg-prism-sheen {
  0% { transform: translate3d(-65%, 0, 0); opacity: 0; }
  25% { opacity: 1; }
  100% { transform: translate3d(65%, 0, 0); opacity: 0; }
}

@media (prefers-reduced-motion: reduce) {
  .lg-prism-splash.is-leaving .lg-prism-splash__prism {
    transform: none;
  }
}
</style>
