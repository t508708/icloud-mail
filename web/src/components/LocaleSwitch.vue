<template>
  <button
    type="button"
    class="locale-switch-btn"
    data-testid="locale-switch"
    :aria-label="isEnglish ? t('common.switchToZh') : t('common.switchToEn')"
    :title="isEnglish ? t('common.switchToZh') : t('common.switchToEn')"
    @click="toggleLocale"
  >
    <span class="locale-switch-btn__code">{{ isEnglish ? "中文" : "EN" }}</span>
  </button>
</template>

<script setup>
import { useI18n } from "../i18n/index.js";

const { isEnglish, t, toggleLocale } = useI18n();
</script>

<style scoped>
.locale-switch-btn {
  display: inline-flex;
  align-items: center;
  justify-content: center;
  height: 30px;
  min-width: 40px;
  padding: 0 10px;
  border-radius: var(--lg-radius-btn, 10px);
  border: 1px solid var(--lg-chip-glass-rim, var(--border));
  background: var(--lg-chip-glass-bg, var(--surface-subtle));
  box-shadow: var(--lg-chip-glass-shadow, none);
  color: var(--lg-text-strong, var(--text));
  font-size: 12px;
  font-weight: 680;
  letter-spacing: 0.02em;
  line-height: 1;
  cursor: pointer;
  user-select: none;
  flex: 0 0 auto;
  transition: border-color 150ms ease, color 150ms ease, background 150ms ease;
}

.locale-switch-btn:hover {
  color: var(--primary);
  border-color: var(--lg-info-rim, var(--primary));
  background: var(--lg-chip-glass-hover-bg, var(--primary-soft));
}

.locale-switch-btn:focus-visible {
  outline: 2px solid var(--primary);
  outline-offset: 2px;
}
</style>
