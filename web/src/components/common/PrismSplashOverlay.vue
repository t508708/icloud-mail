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
      :data-prism-mode="activeMode"
      aria-hidden="true"
    >
      <div class="lg-prism-splash__backdrop" />
      <div class="lg-prism-splash__prism">
        <div class="lg-prism-splash__sheen" />
        <div class="lg-prism-splash__glyph">
          <svg viewBox="0 0 64 64" width="100%" height="100%" fill="none" aria-hidden="true">
            <defs>
              <linearGradient id="prism-im-bg" x1="8" y1="4" x2="56" y2="60" gradientUnits="userSpaceOnUse">
                <stop offset="0%" stop-color="#38bdf8" />
                <stop offset="48%" stop-color="#2563eb" />
                <stop offset="100%" stop-color="#1d3b9a" />
              </linearGradient>
              <linearGradient id="prism-im-dome" x1="32" y1="3" x2="32" y2="34" gradientUnits="userSpaceOnUse">
                <stop offset="0%" stop-color="#ffffff" stop-opacity="0.46" />
                <stop offset="55%" stop-color="#e0f2fe" stop-opacity="0.12" />
                <stop offset="100%" stop-color="#ffffff" stop-opacity="0" />
              </linearGradient>
              <radialGradient id="prism-im-caustic" cx="0.72" cy="0.88" r="0.56">
                <stop offset="0%" stop-color="#7dd3fc" stop-opacity="0.55" />
                <stop offset="100%" stop-color="#38bdf8" stop-opacity="0" />
              </radialGradient>
              <linearGradient id="prism-im-rim" x1="12" y1="4" x2="52" y2="60" gradientUnits="userSpaceOnUse">
                <stop offset="0%" stop-color="#ffffff" stop-opacity="0.75" />
                <stop offset="42%" stop-color="#bae6fd" stop-opacity="0.28" />
                <stop offset="100%" stop-color="#93c5fd" stop-opacity="0.48" />
              </linearGradient>
              <linearGradient id="prism-im-env" x1="32" y1="19" x2="32" y2="47" gradientUnits="userSpaceOnUse">
                <stop offset="0%" stop-color="#ffffff" stop-opacity="0.98" />
                <stop offset="100%" stop-color="#dbeafe" stop-opacity="0.90" />
              </linearGradient>
              <linearGradient id="prism-im-flap" x1="32" y1="19" x2="32" y2="36" gradientUnits="userSpaceOnUse">
                <stop offset="0%" stop-color="#ffffff" stop-opacity="0.99" />
                <stop offset="100%" stop-color="#bfdbfe" stop-opacity="0.84" />
              </linearGradient>
              <linearGradient id="prism-im-fold" x1="15" y1="22" x2="49" y2="36" gradientUnits="userSpaceOnUse">
                <stop offset="0%" stop-color="#2563eb" stop-opacity="0.78" />
                <stop offset="50%" stop-color="#1d4ed8" stop-opacity="0.92" />
                <stop offset="100%" stop-color="#0284c7" stop-opacity="0.78" />
              </linearGradient>
              <filter id="prism-im-shadow" x="6" y="14" width="52" height="44" filterUnits="userSpaceOnUse" color-interpolation-filters="sRGB">
                <feDropShadow dx="0" dy="3.2" stdDeviation="2.8" flood-color="#0b1f52" flood-opacity="0.30" />
              </filter>
              <linearGradient id="prism-im-spark" x1="46" y1="10" x2="56" y2="22" gradientUnits="userSpaceOnUse">
                <stop offset="0%" stop-color="#ffffff" />
                <stop offset="100%" stop-color="#bae6fd" />
              </linearGradient>
            </defs>

            <rect x="3" y="3" width="58" height="58" rx="16" fill="url(#prism-im-bg)" />
            <rect x="3" y="3" width="58" height="58" rx="16" fill="url(#prism-im-caustic)" />
            <path d="M19 3.8H45C53.2 3.8 59.8 10.2 60.2 18.4C52.6 24.4 42.7 27.8 32 27.8C21.3 27.8 11.4 24.4 3.8 18.4C4.2 10.2 10.8 3.8 19 3.8Z" fill="url(#prism-im-dome)" />
            <rect x="3.75" y="3.75" width="56.5" height="56.5" rx="15.25" stroke="url(#prism-im-rim)" stroke-width="1.5" />

            <g filter="url(#prism-im-shadow)">
              <rect x="13" y="19.5" width="38" height="27.5" rx="7" fill="url(#prism-im-env)" />
              <path d="M15.2 44.4L26.2 34.4M48.8 44.4L37.8 34.4" stroke="#60a5fa" stroke-opacity="0.34" stroke-width="1.8" stroke-linecap="round" />
              <path d="M13.8 24.2C14.3 21.5 16.7 19.5 19.6 19.5H44.4C47.3 19.5 49.7 21.5 50.2 24.2L34.7 35.1C33.1 36.2 30.9 36.2 29.3 35.1L13.8 24.2Z" fill="url(#prism-im-flap)" />
              <path d="M16.2 23.6L29.7 33.2C31.1 34.2 32.9 34.2 34.3 33.2L47.8 23.6" stroke="url(#prism-im-fold)" stroke-width="2.4" stroke-linecap="round" stroke-linejoin="round" />
              <rect x="13.6" y="20.1" width="36.8" height="26.3" rx="6.4" stroke="#ffffff" stroke-opacity="0.72" stroke-width="1.2" />
            </g>

            <path d="M49.5 9.2L51.1 13.7L55.6 15.3L51.1 16.9L49.5 21.4L47.9 16.9L43.4 15.3L47.9 13.7L49.5 9.2Z" fill="url(#prism-im-spark)" />
          </svg>
        </div>
        <div class="lg-prism-splash__meta">
          <strong>{{ t("brand.title", {}, "隐私邮箱") }}</strong>
          <span>{{ statusText }}</span>
          <div class="lg-prism-splash__progress">
            <span class="lg-prism-splash__progress-bar" />
          </div>
        </div>
      </div>
    </div>
  </Teleport>
</template>

<script setup>
import { computed, onBeforeUnmount, onMounted, ref } from "vue";
import { useI18n } from "../../i18n/index.js";
import {
  SPLASH_ADMIN_READY_EVENT,
  SPLASH_CANCEL_EVENT,
  SPLASH_LOGIN_READY_EVENT,
  SPLASH_LOGOUT_MIN_DURATION_MS,
  SPLASH_MAX_DURATION_MS,
  SPLASH_MIN_DURATION_MS,
  SPLASH_TRIGGER_EVENT,
  consumePendingTransitionSplash,
} from "../../utils/splashPreference.js";

const FADE_OUT_MS = 320;
const REDUCED_HOLD_MS = 200;
const REDUCED_FADE_MS = 180;

const { t } = useI18n();
const visible = ref(false);
const phase = ref("idle");
const reducedMotion = ref(false);
const activeMode = ref("login");
let activeToken = 0;
let activeMinDurationMs = SPLASH_MIN_DURATION_MS;
let targetReady = false;
let startedAt = 0;
let minTimer = 0;
let maxTimer = 0;
let unmountTimer = 0;

const statusText = computed(() =>
  activeMode.value === "logout"
    ? t("splash.leavingConsole", {}, "正在安全退出控制台…")
    : t("splash.enteringConsole", {}, "正在载入控制台…"),
);

function clearTimers() {
  if (minTimer) {
    clearTimeout(minTimer);
    minTimer = 0;
  }
  if (maxTimer) {
    clearTimeout(maxTimer);
    maxTimer = 0;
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

function beginLeave() {
  if (!visible.value || phase.value === "leaving") return;
  if (minTimer) {
    clearTimeout(minTimer);
    minTimer = 0;
  }
  if (maxTimer) {
    clearTimeout(maxTimer);
    maxTimer = 0;
  }
  phase.value = "leaving";
  const fadeMs = reducedMotion.value ? REDUCED_FADE_MS : FADE_OUT_MS;
  unmountTimer = setTimeout(() => {
    unmountTimer = 0;
    visible.value = false;
    phase.value = "idle";
    activeToken = 0;
    targetReady = false;
  }, fadeMs + 20);
}

function startSplash(detail = {}) {
  clearTimers();
  consumePendingTransitionSplash();
  reducedMotion.value = detectReducedMotion();
  const mode = detail?.mode === "logout" ? "logout" : "login";
  activeMode.value = mode;
  activeToken = Number(detail?.token) || 0;
  const rawMinDuration = Number(detail?.minDurationMs);
  const fallbackMin = mode === "logout" ? SPLASH_LOGOUT_MIN_DURATION_MS : SPLASH_MIN_DURATION_MS;
  activeMinDurationMs = reducedMotion.value
    ? REDUCED_HOLD_MS
    : Number.isFinite(rawMinDuration) && rawMinDuration >= 0
      ? rawMinDuration
      : fallbackMin;
  targetReady = false;
  startedAt = Number(detail?.triggeredAt) || Date.now();
  visible.value = true;
  phase.value = "active";

  maxTimer = setTimeout(() => {
    maxTimer = 0;
    beginLeave();
  }, SPLASH_MAX_DURATION_MS);
}

function handleTriggerEvent(event) {
  startSplash(event?.detail || {});
}

function handleTargetReady(expectedMode, event) {
  if (!visible.value || phase.value === "leaving") return;
  if (activeMode.value !== expectedMode) return;
  const detail = event?.detail || {};
  const eventToken = Number(detail?.token);
  if (Number.isFinite(eventToken) && eventToken > 0 && activeToken > 0 && eventToken !== activeToken) {
    return;
  }

  targetReady = true;
  const holdMs = reducedMotion.value ? REDUCED_HOLD_MS : activeMinDurationMs;
  const elapsed = Date.now() - startedAt;
  if (elapsed >= holdMs) {
    beginLeave();
    return;
  }
  if (minTimer) clearTimeout(minTimer);
  minTimer = setTimeout(() => {
    minTimer = 0;
    if (targetReady) beginLeave();
  }, holdMs - elapsed);
}

function handleAdminReady(event) {
  handleTargetReady("login", event);
}

function handleLoginReady(event) {
  handleTargetReady("logout", event);
}

function handleCancel(event) {
  const eventToken = Number(event?.detail?.token);
  if (Number.isFinite(eventToken) && eventToken > 0 && activeToken > 0 && eventToken !== activeToken) {
    return;
  }
  clearTimers();
  visible.value = false;
  phase.value = "idle";
  activeToken = 0;
  targetReady = false;
}

onMounted(() => {
  window.addEventListener(SPLASH_TRIGGER_EVENT, handleTriggerEvent);
  window.addEventListener(SPLASH_ADMIN_READY_EVENT, handleAdminReady);
  window.addEventListener(SPLASH_LOGIN_READY_EVENT, handleLoginReady);
  window.addEventListener(SPLASH_CANCEL_EVENT, handleCancel);
  const pending = consumePendingTransitionSplash();
  if (pending) {
    startSplash(pending);
  }
});

onBeforeUnmount(() => {
  window.removeEventListener(SPLASH_TRIGGER_EVENT, handleTriggerEvent);
  window.removeEventListener(SPLASH_ADMIN_READY_EVENT, handleAdminReady);
  window.removeEventListener(SPLASH_LOGIN_READY_EVENT, handleLoginReady);
  window.removeEventListener(SPLASH_CANCEL_EVENT, handleCancel);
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
  pointer-events: auto;
  user-select: none;
  contain: layout style paint;
  opacity: 1;
  transition: opacity 320ms cubic-bezier(0.22, 1, 0.36, 1);
}

.lg-prism-splash.is-leaving {
  opacity: 0;
  pointer-events: none;
}

.lg-prism-splash__backdrop {
  position: absolute;
  inset: 0;
  background: radial-gradient(
    circle at 50% 44%,
    rgba(214, 226, 240, 0.42),
    rgba(200, 215, 232, 0.68) 54%,
    rgba(186, 204, 224, 0.56) 100%
  );
  backdrop-filter: blur(12px) saturate(135%);
  -webkit-backdrop-filter: blur(12px) saturate(135%);
}

html:is(.dark, [data-theme="dark"]) .lg-prism-splash__backdrop {
  background: radial-gradient(
    circle at 50% 44%,
    rgba(30, 44, 64, 0.42),
    rgba(15, 23, 34, 0.78) 54%,
    rgba(11, 17, 26, 0.68) 100%
  );
  backdrop-filter: blur(12px) saturate(118%);
  -webkit-backdrop-filter: blur(12px) saturate(118%);
}

.lg-prism-splash__prism {
  position: relative;
  display: flex;
  align-items: center;
  gap: 15px;
  min-width: 248px;
  padding: 18px 26px 18px 20px;
  border-radius: var(--lg-r-dialog, 20px);
  border: 1px solid rgba(148, 174, 210, 0.38);
  background: linear-gradient(
    145deg,
    rgba(247, 250, 254, 0.92),
    rgba(232, 240, 250, 0.86)
  );
  box-shadow:
    0 24px 56px -14px rgba(15, 23, 42, 0.20),
    0 0 0 1px rgba(148, 174, 210, 0.20),
    0 0 28px -8px rgba(59, 130, 246, 0.16),
    inset 0 1px 1px rgba(255, 255, 255, 0.56);
  overflow: hidden;
  will-change: transform, opacity;
  opacity: 1;
  transform: translate3d(0, 0, 0) scale(1);
  transition: transform 320ms cubic-bezier(0.22, 1, 0.36, 1), opacity 320ms ease;
  animation: lg-prism-pop-in 240ms cubic-bezier(0.22, 1, 0.36, 1) both;
}

.lg-prism-splash.is-leaving .lg-prism-splash__prism {
  transform: translate3d(0, -8px, 0) scale(1.03);
}

html:is(.dark, [data-theme="dark"]) .lg-prism-splash__prism {
  border-color: rgba(148, 178, 218, 0.22);
  background: linear-gradient(
    145deg,
    rgba(24, 34, 49, 0.92),
    rgba(15, 23, 34, 0.88)
  );
  box-shadow:
    0 24px 56px -14px rgba(0, 0, 0, 0.60),
    inset 0 1px 1px rgba(255, 255, 255, 0.14);
}

html:is([data-lg-intensity="clear"], :not([data-lg-intensity])):not(.dark):not([data-theme="dark"]):not([data-lg-reduced-transparency="1"]):not([data-lg-quality="lite"]):not([data-lg-quality="minimal"]) .lg-prism-splash__backdrop {
  background: radial-gradient(
    circle at 50% 44%,
    rgba(244, 249, 255, 0.28),
    rgba(232, 243, 255, 0.40) 54%,
    rgba(222, 237, 255, 0.34) 100%
  );
  -webkit-backdrop-filter: blur(8px) saturate(var(--lg-glass-saturate, 126%)) brightness(var(--lg-glass-brightness, 100%));
  backdrop-filter: blur(8px) saturate(var(--lg-glass-saturate, 126%)) brightness(var(--lg-glass-brightness, 100%));
}

html:is(.dark, [data-theme="dark"]):is([data-lg-intensity="clear"], :not([data-lg-intensity])):not([data-lg-reduced-transparency="1"]):not([data-lg-quality="lite"]):not([data-lg-quality="minimal"]) .lg-prism-splash__backdrop {
  background: radial-gradient(
    circle at 50% 44%,
    rgba(24, 38, 64, 0.30),
    rgba(12, 20, 36, 0.52) 54%,
    rgba(8, 14, 28, 0.44) 100%
  );
  -webkit-backdrop-filter: blur(8px) saturate(var(--lg-glass-saturate, 124%)) brightness(var(--lg-glass-brightness, 100%));
  backdrop-filter: blur(8px) saturate(var(--lg-glass-saturate, 124%)) brightness(var(--lg-glass-brightness, 100%));
}

html:is([data-lg-intensity="clear"], :not([data-lg-intensity])):not(.dark):not([data-theme="dark"]):not([data-lg-reduced-transparency="1"]):not([data-lg-quality="lite"]):not([data-lg-quality="minimal"]) .lg-prism-splash__prism {
  border-color: rgba(136, 170, 214, 0.44);
  background: linear-gradient(
    145deg,
    rgba(246, 250, 255, 0.64),
    rgba(234, 244, 255, 0.50)
  );
  box-shadow:
    0 24px 56px -14px rgba(15, 23, 42, 0.18),
    0 0 0 1px rgba(255, 255, 255, 0.38),
    inset 0 1px 1px rgba(255, 255, 255, 0.78);
  -webkit-backdrop-filter: blur(10px) saturate(var(--lg-glass-saturate, 126%)) brightness(var(--lg-glass-brightness, 100%));
  backdrop-filter: blur(10px) saturate(var(--lg-glass-saturate, 126%)) brightness(var(--lg-glass-brightness, 100%));
}

html:is(.dark, [data-theme="dark"]):is([data-lg-intensity="clear"], :not([data-lg-intensity])):not([data-lg-reduced-transparency="1"]):not([data-lg-quality="lite"]):not([data-lg-quality="minimal"]) .lg-prism-splash__prism {
  border-color: rgba(165, 208, 255, 0.24);
  background: linear-gradient(
    145deg,
    rgba(20, 32, 56, 0.68),
    rgba(12, 20, 38, 0.58)
  );
  box-shadow:
    0 24px 56px -14px rgba(0, 0, 0, 0.56),
    inset 0 1px 1px rgba(226, 240, 255, 0.22);
  -webkit-backdrop-filter: blur(10px) saturate(var(--lg-glass-saturate, 124%)) brightness(var(--lg-glass-brightness, 100%));
  backdrop-filter: blur(10px) saturate(var(--lg-glass-saturate, 124%)) brightness(var(--lg-glass-brightness, 100%));
}

html[data-lg-intensity="solid"] .lg-prism-splash__backdrop,
html[data-lg-reduced-transparency="1"] .lg-prism-splash__backdrop {
  background: rgba(200, 215, 232, 0.92);
  -webkit-backdrop-filter: none !important;
  backdrop-filter: none !important;
}

html:is(.dark, [data-theme="dark"])[data-lg-intensity="solid"] .lg-prism-splash__backdrop,
html:is(.dark, [data-theme="dark"])[data-lg-reduced-transparency="1"] .lg-prism-splash__backdrop {
  background: rgba(15, 23, 34, 0.94);
  -webkit-backdrop-filter: none !important;
  backdrop-filter: none !important;
}

html[data-lg-intensity="solid"] .lg-prism-splash__prism,
html[data-lg-reduced-transparency="1"] .lg-prism-splash__prism {
  border-color: rgba(15, 23, 42, 0.12);
  background: rgba(246, 248, 252, 0.99);
  box-shadow:
    0 20px 44px -14px rgba(15, 23, 42, 0.18),
    0 4px 12px rgba(15, 23, 42, 0.06);
  -webkit-backdrop-filter: none !important;
  backdrop-filter: none !important;
}

html:is(.dark, [data-theme="dark"])[data-lg-intensity="solid"] .lg-prism-splash__prism,
html:is(.dark, [data-theme="dark"])[data-lg-reduced-transparency="1"] .lg-prism-splash__prism {
  border-color: rgba(148, 178, 218, 0.18);
  background: rgba(20, 27, 39, 0.99);
  box-shadow: 0 22px 48px -12px rgba(0, 0, 0, 0.62);
  -webkit-backdrop-filter: none !important;
  backdrop-filter: none !important;
}

.lg-prism-splash__sheen {
  position: absolute;
  inset: -40% -60%;
  background: linear-gradient(
    112deg,
    transparent 34%,
    rgba(122, 198, 255, 0.28) 44%,
    rgba(255, 255, 255, 0.78) 50%,
    rgba(198, 152, 255, 0.26) 56%,
    transparent 66%
  );
  transform: translate3d(-65%, 0, 0);
  animation: lg-prism-sheen 1250ms cubic-bezier(0.22, 1, 0.36, 1) 60ms infinite;
}

.lg-prism-splash__glyph {
  position: relative;
  z-index: 1;
  width: 48px;
  height: 48px;
  flex: 0 0 48px;
  padding: 0;
  border-radius: 0;
  display: grid;
  place-items: center;
  background: transparent;
  box-shadow: none;
}

.lg-prism-splash__glyph svg {
  display: block;
  width: 100%;
  height: 100%;
  filter: drop-shadow(0 10px 18px rgba(37, 99, 235, 0.34));
}

html:is(.dark, [data-theme="dark"]) .lg-prism-splash__glyph svg {
  filter: drop-shadow(0 10px 22px rgba(29, 78, 216, 0.48));
}

.lg-prism-splash__meta {
  position: relative;
  z-index: 1;
  flex: 1 1 auto;
  min-width: 0;
  display: flex;
  flex-direction: column;
  gap: 3px;
}

.lg-prism-splash__meta strong {
  font-size: 16px;
  font-weight: 700;
  letter-spacing: -0.01em;
  color: var(--lg-text-strong, #0f172a);
}

.lg-prism-splash__meta span {
  font-size: 12px;
  color: var(--lg-text-subtle, var(--text-secondary, #475569));
}

html:is(.dark, [data-theme="dark"]) .lg-prism-splash__meta span {
  color: var(--lg-text-subtle, #cbd5e1);
}

.lg-prism-splash__progress {
  position: relative;
  margin-top: 7px;
  width: 100%;
  height: 3.5px;
  border-radius: 999px;
  overflow: hidden;
  background: rgba(59, 130, 246, 0.22);
}

html:is(.dark, [data-theme="dark"]) .lg-prism-splash__progress {
  background: rgba(147, 197, 253, 0.26);
}

.lg-prism-splash__progress-bar {
  position: absolute;
  inset: 0 auto 0 0;
  width: 54%;
  border-radius: 999px;
  background: linear-gradient(90deg, rgba(59, 130, 246, 0.32), #3b82f6 52%, #6366f1 100%);
  box-shadow: 0 0 8px rgba(59, 130, 246, 0.45);
  animation: lg-prism-progress 1150ms cubic-bezier(0.37, 0, 0.63, 1) infinite;
}

.lg-prism-splash.is-reduced-motion:not(.is-leaving) {
  transition-duration: 180ms;
  animation: lg-prism-fade-in 180ms ease both;
}

.lg-prism-splash.is-reduced-motion.is-leaving {
  animation: none;
  opacity: 0;
  transition: opacity 0.16s ease-out;
}

.lg-prism-splash.is-reduced-motion .lg-prism-splash__sheen,
.lg-prism-splash.is-reduced-motion .lg-prism-splash__progress {
  display: none;
}

.lg-prism-splash.is-reduced-motion .lg-prism-splash__prism {
  animation: none;
  transform: none;
  transition: none;
}

@keyframes lg-prism-pop-in {
  0% {
    opacity: 0.68;
    transform: translate3d(0, 12px, 0) scale(0.94);
  }
  100% {
    opacity: 1;
    transform: translate3d(0, 0, 0) scale(1);
  }
}

@keyframes lg-prism-fade-in {
  0% { opacity: 0; }
  100% { opacity: 1; }
}

@keyframes lg-prism-sheen {
  0% { transform: translate3d(-65%, 0, 0); opacity: 0; }
  22% { opacity: 1; }
  75% { opacity: 0.9; }
  100% { transform: translate3d(65%, 0, 0); opacity: 0; }
}

@keyframes lg-prism-progress {
  0% { transform: translateX(-110%); }
  100% { transform: translateX(260%); }
}

@media (prefers-reduced-motion: reduce) {
  .lg-prism-splash:not(.is-leaving) {
    animation: lg-prism-fade-in 180ms ease both;
  }

  .lg-prism-splash.is-leaving {
    animation: none;
    opacity: 0;
    transition: opacity 0.16s ease-out;
  }

  .lg-prism-splash.is-leaving .lg-prism-splash__prism {
    transform: none;
  }
}
</style>
