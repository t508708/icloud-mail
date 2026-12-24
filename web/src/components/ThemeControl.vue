<script setup>
import { computed, onBeforeUnmount, onMounted, ref } from "vue";
import { Monitor, Moon, Sunny } from "@element-plus/icons-vue";
import { useLiquidPress } from "../composables/useLiquidMotion.js";
import { useI18n } from "../i18n/index.js";
import { useTheme } from "../stores/theme.js";
import {
  DENSITY_CHANGE_EVENT,
  getDensityPreference,
  getResolvedDensity,
  setDensityPreference,
} from "../utils/densityPreference.js";
import { getGlassIntensity, setGlassIntensity } from "../utils/liquidGlassSdfLens.js";

const { preference, setTheme } = useTheme();
const { pressClasses, triggerPress } = useLiquidPress();
const { t } = useI18n();

const popoverOpen = ref(false);
const glassIntensity = ref(getGlassIntensity());
const densityPreference = ref(getDensityPreference());
const densityResolved = ref(getResolvedDensity(densityPreference.value));

const themeOptions = computed(() => [
  { value: "light", label: t("theme.light"), icon: Sunny },
  { value: "dark", label: t("theme.dark"), icon: Moon },
  { value: "system", label: t("theme.systemShort"), icon: Monitor },
]);

const intensityOptions = computed(() => [
  { value: "clear", label: t("theme.shortClear") },
  { value: "tinted", label: t("theme.shortTinted") },
  { value: "solid", label: t("theme.shortSolid") },
]);

const densityOptions = computed(() => [
  { value: "auto", label: t("theme.densityAuto") },
  { value: "65", label: "65%" },
  { value: "75", label: "75%" },
  { value: "85", label: "85%" },
  { value: "100", label: "100%" },
]);

const themeShortLabel = computed(() => {
  const map = {
    light: t("theme.light"),
    dark: t("theme.dark"),
    system: t("theme.system"),
  };
  return map[preference.value] || preference.value;
});

const glassShortLabel = computed(() => {
  const map = {
    clear: t("theme.shortClear"),
    tinted: t("theme.shortTinted"),
    solid: t("theme.shortSolid"),
  };
  return map[glassIntensity.value] || glassIntensity.value;
});

const densityLabel = (value) => {
  const map = {
    auto: t("theme.densityAuto"),
    "65": "65%",
    "75": "75%",
    "85": "85%",
    "100": "100%",
  };
  return map[value] || value;
};

const resolvedDensityLabel = computed(() => densityLabel(densityResolved.value));

const statusChipText = computed(() => `${themeShortLabel.value} · ${resolvedDensityLabel.value}`);

const densityHintText = computed(() => {
  if (densityPreference.value === "auto") {
    return t("theme.densityAutoHint", { resolved: resolvedDensityLabel.value });
  }
  return t("theme.densityLockedHint", { mode: densityLabel(densityPreference.value) });
});

const currentTitle = computed(() =>
  t("theme.currentTitle", {
    theme: themeShortLabel.value,
    glass: glassShortLabel.value,
    density: resolvedDensityLabel.value,
  }),
);

function handleSelectTheme(nextValue, event = null) {
  triggerPress();
  setTheme(nextValue, event);
}

function handleSelectIntensity(nextValue) {
  triggerPress();
  glassIntensity.value = setGlassIntensity(nextValue);
}

function handleSelectDensity(nextValue) {
  triggerPress();
  const next = setDensityPreference(nextValue);
  densityPreference.value = next.preference;
  densityResolved.value = next.resolved;
}

function syncIntensityFromEvent() {
  glassIntensity.value = getGlassIntensity();
}

function syncDensityFromEvent(event) {
  const detail = event?.detail;
  densityPreference.value = detail?.preference || getDensityPreference();
  densityResolved.value = detail?.resolved || getResolvedDensity(densityPreference.value);
}

onMounted(() => {
  glassIntensity.value = getGlassIntensity();
  densityPreference.value = getDensityPreference();
  densityResolved.value = getResolvedDensity(densityPreference.value);
  window.addEventListener("icloud:glass-intensity-change", syncIntensityFromEvent);
  window.addEventListener(DENSITY_CHANGE_EVENT, syncDensityFromEvent);
});

onBeforeUnmount(() => {
  window.removeEventListener("icloud:glass-intensity-change", syncIntensityFromEvent);
  window.removeEventListener(DENSITY_CHANGE_EVENT, syncDensityFromEvent);
});
</script>

<template>
  <el-popover
    v-model:visible="popoverOpen"
    trigger="click"
    placement="bottom-end"
    :width="324"
    :offset="10"
    popper-class="theme-control-popover lg-surface lg-tier-3 lg-conic-rim"
    :show-arrow="false"
  >
    <template #reference>
      <button
        class="theme-control lg-pill-control lg-motion-state"
        :class="[pressClasses, { 'is-open': popoverOpen }]"
        type="button"
        :aria-label="t('theme.ariaLabel')"
        :aria-expanded="popoverOpen ? 'true' : 'false'"
        :title="currentTitle"
        @click="triggerPress"
      >
        <Sunny v-if="preference === 'light'" class="theme-control__icon" aria-hidden="true" />
        <Moon v-else-if="preference === 'dark'" class="theme-control__icon" aria-hidden="true" />
        <Monitor v-else class="theme-control__icon" aria-hidden="true" />
      </button>
    </template>

    <div class="theme-panel" :aria-label="t('theme.panelTitle')">
      <header class="theme-panel__head">
        <span class="theme-panel__title">{{ t("theme.panelTitle") }}</span>
        <span class="theme-panel__status">{{ statusChipText }}</span>
      </header>

      <section class="theme-panel__group">
        <div class="theme-panel__label">{{ t("theme.sectionMode") }}</div>
        <div class="theme-panel__seg theme-panel__seg--3" role="radiogroup" :aria-label="t('theme.sectionMode')">
          <button
            v-for="option in themeOptions"
            :key="option.value"
            type="button"
            role="radio"
            class="theme-panel__option"
            :class="{ 'is-active': preference === option.value }"
            :aria-checked="preference === option.value ? 'true' : 'false'"
            :data-theme-choice="option.value"
            @click="handleSelectTheme(option.value, $event)"
          >
            <component :is="option.icon" class="theme-panel__option-icon" aria-hidden="true" />
            <span>{{ option.label }}</span>
          </button>
        </div>
      </section>

      <section class="theme-panel__group">
        <div class="theme-panel__label">{{ t("theme.sectionGlass") }}</div>
        <div class="theme-panel__seg theme-panel__seg--3" role="radiogroup" :aria-label="t('theme.sectionGlass')">
          <button
            v-for="item in intensityOptions"
            :key="item.value"
            type="button"
            role="radio"
            class="theme-panel__option"
            :class="{ 'is-active': glassIntensity === item.value }"
            :aria-checked="glassIntensity === item.value ? 'true' : 'false'"
            :data-glass-choice="item.value"
            @click="handleSelectIntensity(item.value)"
          >
            <span>{{ item.label }}</span>
          </button>
        </div>
      </section>

      <section class="theme-panel__group">
        <div class="theme-panel__label">{{ t("theme.sectionDensity") }}</div>
        <div class="theme-panel__seg theme-panel__seg--5" role="radiogroup" :aria-label="t('theme.sectionDensity')">
          <button
            v-for="item in densityOptions"
            :key="item.value"
            type="button"
            role="radio"
            class="theme-panel__option"
            :class="{ 'is-active': densityPreference === item.value }"
            :aria-checked="densityPreference === item.value ? 'true' : 'false'"
            :data-density-choice="item.value"
            @click="handleSelectDensity(item.value)"
          >
            <span>{{ item.label }}</span>
          </button>
        </div>
        <p class="theme-panel__hint">{{ densityHintText }}</p>
      </section>
    </div>
  </el-popover>
</template>

<style scoped>
.theme-control {
  display: inline-flex;
  align-items: center;
  justify-content: center;
  width: 34px;
  height: 34px;
  padding: 0;
  border: 1px solid var(--lg-chip-glass-rim, var(--lg-row-border, var(--el-border-color)));
  border-radius: var(--lg-radius-pill, 999px);
  color: var(--lg-text-strong, var(--el-text-color-primary));
  background: var(--lg-chip-glass-bg, var(--lg-row-bg, var(--el-fill-color-blank)));
  box-shadow: var(--lg-chip-glass-shadow, var(--lg-spec-top-1));
  cursor: pointer;
}
.theme-control:hover,
.theme-control.is-open {
  background: var(--lg-chip-glass-hover-bg, var(--lg-row-hover-bg, var(--el-fill-color-light)));
  border-color: var(--lg-info-rim, var(--lg-rim-mid-1, var(--el-border-color)));
  box-shadow: var(--lg-chip-glass-hover-shadow, var(--lg-spec-top-1));
}
.theme-control:focus-visible {
  outline: 3px solid var(--focus-ring);
  outline-offset: 2px;
}
.theme-control__icon {
  width: 17px;
  height: 17px;
  flex: 0 0 17px;
}
</style>

<style>
html body .el-popper.theme-control-popover {
  max-width: calc(100vw - 24px) !important;
  padding: 13px 14px 12px !important;
  border-radius: 16px !important;
  background: linear-gradient(
    155deg,
    rgba(252, 254, 255, 0.58) 0%,
    rgba(238, 246, 255, 0.46) 100%
  ) !important;
  border: 1px solid rgba(168, 200, 244, 0.50) !important;
  box-shadow:
    0 18px 42px -12px rgba(15, 23, 42, 0.18),
    0 4px 12px rgba(15, 23, 42, 0.08),
    inset 0 1px 0 rgba(255, 255, 255, 0.80) !important;
  -webkit-backdrop-filter: blur(8px) saturate(176%) !important;
  backdrop-filter: blur(8px) saturate(176%) !important;
  color: var(--lg-text-strong, #0f172a);
}

html:is(.dark, [data-theme="dark"]) body .el-popper.theme-control-popover {
  background: linear-gradient(
    155deg,
    rgba(20, 34, 62, 0.58) 0%,
    rgba(12, 21, 40, 0.48) 100%
  ) !important;
  border: 1px solid rgba(165, 208, 255, 0.28) !important;
  box-shadow:
    0 20px 44px -10px rgba(0, 0, 0, 0.56),
    0 4px 14px rgba(0, 0, 0, 0.34),
    inset 0 1px 0 rgba(255, 255, 255, 0.22) !important;
  -webkit-backdrop-filter: blur(8px) saturate(165%) !important;
  backdrop-filter: blur(8px) saturate(165%) !important;
  color: #f1f5f9;
}

html[data-lg-intensity="clear"]:not(.dark):not([data-theme="dark"]):not([data-lg-reduced-transparency="1"]):not([data-lg-quality="lite"]):not([data-lg-quality="minimal"]) body .el-popper.theme-control-popover {
  background: linear-gradient(
    155deg,
    rgba(244, 249, 255, 0.50) 0%,
    rgba(234, 244, 255, 0.40) 100%
  ) !important;
  border: 1px solid rgba(136, 170, 214, 0.42) !important;
  box-shadow:
    0 18px 42px -12px rgba(15, 23, 42, 0.18),
    0 4px 12px rgba(15, 23, 42, 0.08),
    inset 0 1px 0 rgba(255, 255, 255, 0.74) !important;
  -webkit-backdrop-filter: blur(8px) saturate(var(--lg-glass-saturate, 126%)) brightness(var(--lg-glass-brightness, 100%)) !important;
  backdrop-filter: blur(8px) saturate(var(--lg-glass-saturate, 126%)) brightness(var(--lg-glass-brightness, 100%)) !important;
  color: var(--lg-text-strong, #0f172a);
}

html:is(.dark, [data-theme="dark"])[data-lg-intensity="clear"]:not([data-lg-reduced-transparency="1"]):not([data-lg-quality="lite"]):not([data-lg-quality="minimal"]) body .el-popper.theme-control-popover {
  background: linear-gradient(
    155deg,
    rgba(18, 30, 54, 0.54) 0%,
    rgba(11, 19, 36, 0.44) 100%
  ) !important;
  border: 1px solid rgba(165, 208, 255, 0.24) !important;
  box-shadow:
    0 20px 44px -10px rgba(0, 0, 0, 0.56),
    0 4px 14px rgba(0, 0, 0, 0.34),
    inset 0 1px 0 rgba(255, 255, 255, 0.20) !important;
  -webkit-backdrop-filter: blur(8px) saturate(var(--lg-glass-saturate, 124%)) brightness(var(--lg-glass-brightness, 100%)) !important;
  backdrop-filter: blur(8px) saturate(var(--lg-glass-saturate, 124%)) brightness(var(--lg-glass-brightness, 100%)) !important;
  color: #f1f5f9;
}

html:is([data-lg-intensity="tinted"], :not([data-lg-intensity])):not(.dark):not([data-theme="dark"]):not([data-lg-reduced-transparency="1"]):not([data-lg-quality="lite"]):not([data-lg-quality="minimal"]) body .el-popper.theme-control-popover {
  background: rgba(240, 247, 255, 0.60) !important;
  border: 1px solid rgba(104, 142, 194, 0.24) !important;
  box-shadow:
    0 16px 38px -12px rgba(15, 23, 42, 0.16),
    0 4px 12px rgba(15, 23, 42, 0.07),
    inset 0 1px 0 rgba(255, 255, 255, 0.68) !important;
  -webkit-backdrop-filter: blur(var(--lg-dropdown-blur, 20px)) saturate(142%) !important;
  backdrop-filter: blur(var(--lg-dropdown-blur, 20px)) saturate(142%) !important;
}

html:is(.dark, [data-theme="dark"]):is([data-lg-intensity="tinted"], :not([data-lg-intensity])):not([data-lg-reduced-transparency="1"]):not([data-lg-quality="lite"]):not([data-lg-quality="minimal"]) body .el-popper.theme-control-popover {
  background: rgba(17, 25, 43, 0.84) !important;
  border: 1px solid rgba(158, 192, 238, 0.26) !important;
  box-shadow:
    0 20px 44px -10px rgba(0, 0, 0, 0.56),
    0 4px 14px rgba(0, 0, 0, 0.34),
    inset 0 1px 0 rgba(226, 238, 255, 0.18) !important;
  -webkit-backdrop-filter: blur(var(--lg-dropdown-blur, 20px)) saturate(155%) !important;
  backdrop-filter: blur(var(--lg-dropdown-blur, 20px)) saturate(155%) !important;
}

html[data-lg-intensity="solid"] body .el-popper.theme-control-popover,
html[data-lg-reduced-transparency="1"] body .el-popper.theme-control-popover {
  background: rgba(247, 249, 253, 0.99) !important;
  -webkit-backdrop-filter: none !important;
  backdrop-filter: none !important;
  border: 1px solid rgba(15, 23, 42, 0.12) !important;
  box-shadow:
    0 14px 32px -10px rgba(15, 23, 42, 0.16),
    0 3px 10px rgba(15, 23, 42, 0.06) !important;
}

html:is(.dark, [data-theme="dark"])[data-lg-intensity="solid"] body .el-popper.theme-control-popover,
html:is(.dark, [data-theme="dark"])[data-lg-reduced-transparency="1"] body .el-popper.theme-control-popover {
  background: rgba(20, 26, 38, 0.99) !important;
  -webkit-backdrop-filter: none !important;
  backdrop-filter: none !important;
  border: 1px solid rgba(148, 178, 218, 0.18) !important;
  box-shadow:
    0 18px 40px -10px rgba(0, 0, 0, 0.56),
    0 4px 12px rgba(0, 0, 0, 0.34) !important;
}

.theme-control-popover .theme-panel {
  display: flex;
  flex-direction: column;
  gap: 11px;
}

.theme-control-popover .theme-panel__head {
  display: flex;
  align-items: center;
  justify-content: space-between;
  gap: 8px;
  padding-bottom: 8px;
  border-bottom: 1px solid rgba(148, 163, 184, 0.22);
}

html:is(.dark, [data-theme="dark"]) .theme-control-popover .theme-panel__head {
  border-bottom-color: rgba(148, 197, 255, 0.16);
}

.theme-control-popover .theme-panel__title {
  font-size: 13px;
  font-weight: 700;
  color: #0f172a;
}

html:is(.dark, [data-theme="dark"]) .theme-control-popover .theme-panel__title {
  color: #f8fbff;
}

.theme-control-popover .theme-panel__status {
  display: inline-flex;
  align-items: center;
  padding: 2px 8px;
  border-radius: 999px;
  font-size: 11px;
  font-weight: 600;
  white-space: nowrap;
  color: #1d4ed8;
  background: rgba(37, 99, 235, 0.10);
  border: 1px solid rgba(59, 130, 246, 0.24);
}

html:is(.dark, [data-theme="dark"]) .theme-control-popover .theme-panel__status {
  color: #bfdbfe;
  background: rgba(59, 130, 246, 0.22);
  border-color: rgba(147, 197, 253, 0.32);
}

.theme-control-popover .theme-panel__group {
  display: flex;
  flex-direction: column;
  gap: 6px;
}

.theme-control-popover .theme-panel__label {
  font-size: 11.5px;
  font-weight: 650;
  color: #334155;
  padding-left: 2px;
}

html:is(.dark, [data-theme="dark"]) .theme-control-popover .theme-panel__label {
  color: #cbd5e1;
}

.theme-control-popover .theme-panel__seg {
  display: grid;
  gap: 3px;
  padding: 3px;
  border-radius: 11px;
  background: rgba(15, 23, 42, 0.055);
  border: 1px solid rgba(148, 163, 184, 0.22);
}

html:is(.dark, [data-theme="dark"]) .theme-control-popover .theme-panel__seg {
  background: rgba(255, 255, 255, 0.06);
  border-color: rgba(148, 197, 255, 0.16);
}

.theme-control-popover .theme-panel__seg--3 {
  grid-template-columns: repeat(3, minmax(0, 1fr));
}

.theme-control-popover .theme-panel__seg--4 {
  grid-template-columns: repeat(4, minmax(0, 1fr));
}

.theme-control-popover .theme-panel__seg--5 {
  grid-template-columns: repeat(5, minmax(0, 1fr));
}

.theme-control-popover .theme-panel__option {
  display: inline-flex;
  align-items: center;
  justify-content: center;
  gap: 4px;
  min-width: 0;
  height: 30px;
  padding: 0 4px;
  border: 1px solid transparent;
  border-radius: 8px;
  background: transparent;
  color: #334155;
  font-size: 12px;
  font-weight: 600;
  white-space: nowrap;
  cursor: pointer;
  transition: background-color 140ms ease, color 140ms ease, border-color 140ms ease, box-shadow 140ms ease;
}

html:is(.dark, [data-theme="dark"]) .theme-control-popover .theme-panel__option {
  color: #cbd5e1;
}

.theme-control-popover .theme-panel__option:hover:not(.is-active) {
  color: #0f172a;
  background: rgba(255, 255, 255, 0.56);
}

html:is(.dark, [data-theme="dark"]) .theme-control-popover .theme-panel__option:hover:not(.is-active) {
  color: #f8fafc;
  background: rgba(148, 197, 255, 0.12);
}

.theme-control-popover .theme-panel__option.is-active {
  color: #0044b2;
  background: linear-gradient(180deg, rgba(255, 255, 255, 0.96) 0%, rgba(235, 244, 255, 0.88) 100%);
  border-color: rgba(59, 130, 246, 0.36);
  box-shadow: 0 2px 6px rgba(15, 23, 42, 0.08), inset 0 1px 0 rgba(255, 255, 255, 0.92);
}

html:is(.dark, [data-theme="dark"]) .theme-control-popover .theme-panel__option.is-active {
  color: #f8fbff;
  background: linear-gradient(180deg, rgba(96, 165, 250, 0.36) 0%, rgba(37, 99, 235, 0.28) 100%);
  border-color: rgba(147, 197, 253, 0.44);
  box-shadow: 0 3px 10px rgba(2, 8, 23, 0.34), inset 0 1px 0 rgba(255, 255, 255, 0.30);
}

.theme-control-popover .theme-panel__option:focus-visible {
  outline: 2px solid var(--focus-ring, #2563eb);
  outline-offset: 1px;
}

.theme-control-popover .theme-panel__option-icon {
  width: 14px;
  height: 14px;
  flex: 0 0 14px;
}

.theme-control-popover .theme-panel__hint {
  margin: 0;
  padding: 0 2px;
  font-size: 11px;
  line-height: 1.4;
  color: #475569;
}

html:is(.dark, [data-theme="dark"]) .theme-control-popover .theme-panel__hint {
  color: #94a3b8;
}
</style>
