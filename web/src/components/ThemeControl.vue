<script setup>
import { computed, onBeforeUnmount, onMounted, ref } from "vue";
import { Check, Monitor, Moon, Sunny } from "@element-plus/icons-vue";
import { useLiquidPress } from "../composables/useLiquidMotion.js";
import { useI18n } from "../i18n/index.js";
import { useTheme } from "../stores/theme.js";
import { getGlassIntensity, setGlassIntensity } from "../utils/liquidGlassSdfLens.js";
import {
  SPLASH_PREFERENCE_EVENT,
  isSplashEnabled,
  setSplashEnabled,
} from "../utils/splashPreference.js";

const { preference, setTheme } = useTheme();
const { pressClasses, triggerPress } = useLiquidPress();
const { t } = useI18n();
const glassIntensity = ref(getGlassIntensity());
const splashEnabled = ref(isSplashEnabled());

const options = computed(() => [
  { value: "light", label: t("theme.light"), icon: Sunny },
  { value: "dark", label: t("theme.dark"), icon: Moon },
  { value: "system", label: t("theme.system"), icon: Monitor },
]);
const intensityOptions = computed(() => [
  { value: "clear", label: t("theme.glassClear") },
  { value: "tinted", label: t("theme.glassTinted") },
  { value: "solid", label: t("theme.glassSolid") },
]);
const currentTitle = computed(() => {
  const themeMap = { light: t("theme.light"), dark: t("theme.dark"), system: t("theme.system") };
  const glassMap = { clear: t("theme.shortClear"), tinted: t("theme.shortTinted"), solid: t("theme.shortSolid") };
  return t("theme.currentTitle", {
    theme: themeMap[preference.value] || preference.value,
    glass: glassMap[glassIntensity.value] || glassIntensity.value,
  });
});

function handleSelectTheme(nextValue, event = null) {
  triggerPress();
  setTheme(nextValue, event);
}

function handleSelectIntensity(nextValue) {
  triggerPress();
  glassIntensity.value = setGlassIntensity(nextValue);
}

function handleToggleSplash() {
  triggerPress();
  splashEnabled.value = setSplashEnabled(!splashEnabled.value);
}

function syncIntensityFromEvent() {
  glassIntensity.value = getGlassIntensity();
}

function syncSplashFromEvent() {
  splashEnabled.value = isSplashEnabled();
}

onMounted(() => {
  glassIntensity.value = getGlassIntensity();
  splashEnabled.value = isSplashEnabled();
  window.addEventListener("icloud:glass-intensity-change", syncIntensityFromEvent);
  window.addEventListener(SPLASH_PREFERENCE_EVENT, syncSplashFromEvent);
});

onBeforeUnmount(() => {
  window.removeEventListener("icloud:glass-intensity-change", syncIntensityFromEvent);
  window.removeEventListener(SPLASH_PREFERENCE_EVENT, syncSplashFromEvent);
});
</script>

<template>
  <el-dropdown trigger="click" placement="bottom-end">
    <button
      class="theme-control lg-pill-control lg-motion-state"
      :class="pressClasses"
      type="button"
      :aria-label="t('theme.ariaLabel')"
      :title="currentTitle"
      @click="triggerPress"
    >
      <Sunny v-if="preference === 'light'" class="theme-control__icon" aria-hidden="true" />
      <Moon v-else-if="preference === 'dark'" class="theme-control__icon" aria-hidden="true" />
      <Monitor v-else class="theme-control__icon" aria-hidden="true" />
    </button>
    <template #dropdown>
      <el-dropdown-menu :aria-label="t('theme.ariaLabel')">
        <el-dropdown-item
          v-for="option in options"
          :key="option.value"
          :aria-current="preference === option.value ? 'true' : undefined"
          @click="handleSelectTheme(option.value, $event)"
        >
          <component :is="option.icon" class="theme-control__icon" aria-hidden="true" />
          <span>{{ option.label }}</span>
          <Check v-if="preference === option.value" class="theme-control__icon theme-control__check" aria-hidden="true" />
        </el-dropdown-item>
        <el-dropdown-item
          v-for="(item, idx) in intensityOptions"
          :key="item.value"
          :divided="idx === 0"
          :aria-current="glassIntensity === item.value ? 'true' : undefined"
          @click="handleSelectIntensity(item.value)"
        >
          <span>{{ item.label }}</span>
          <Check v-if="glassIntensity === item.value" class="theme-control__icon theme-control__check" aria-hidden="true" />
        </el-dropdown-item>
        <el-dropdown-item
          divided
          :aria-checked="splashEnabled ? 'true' : 'false'"
          data-splash-toggle="true"
          @click="handleToggleSplash"
        >
          <span>{{ splashEnabled ? t("theme.splashEnabled") : t("theme.splashDisabled") }}</span>
          <Check v-if="splashEnabled" class="theme-control__icon theme-control__check" aria-hidden="true" />
        </el-dropdown-item>
      </el-dropdown-menu>
    </template>
  </el-dropdown>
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
.theme-control:hover {
  background: var(--lg-chip-glass-hover-bg, var(--lg-row-hover-bg, var(--el-fill-color-light)));
  border-color: var(--lg-info-rim, var(--lg-rim-mid-1, var(--el-border-color)));
  box-shadow: var(--lg-chip-glass-hover-shadow, var(--lg-spec-top-1));
}
.theme-control:focus-visible {
  outline: 3px solid var(--focus-ring);
  outline-offset: 2px;
}
.theme-control__icon { width: 17px; height: 17px; flex: 0 0 17px; }
.theme-control__check { margin-left: auto; color: var(--primary); }
</style>
