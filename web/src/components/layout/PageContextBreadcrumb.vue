<template>
  <div
    v-if="breadcrumb.visible"
    class="page-context-breadcrumb lg-crystal-bar lg-conic-rim"
    role="region"
    :aria-label="t('breadcrumb.regionAria')"
  >
    <button
      type="button"
      class="page-context-breadcrumb__back"
      @click="handleBack"
    >
      <span class="page-context-breadcrumb__arrow" aria-hidden="true">←</span>
      <span>{{ breadcrumb.backLabel }}</span>
      <span v-if="breadcrumb.preservedHint" class="page-context-breadcrumb__hint">
        {{ breadcrumb.preservedHint }}
      </span>
    </button>

    <span class="page-context-breadcrumb__divider" aria-hidden="true" />

    <nav class="page-context-breadcrumb__trail" :aria-label="t('breadcrumb.trailAria')">
      <template v-for="(item, idx) in breadcrumb.items" :key="item.key">
        <button
          v-if="!item.current && item.to"
          type="button"
          class="page-context-breadcrumb__link"
          @click="goItem(item.to)"
        >
          {{ item.label }}
        </button>
        <span
          v-else
          class="page-context-breadcrumb__current"
          aria-current="page"
        >
          {{ item.label }}
        </span>
        <span
          v-if="idx < breadcrumb.items.length - 1"
          class="page-context-breadcrumb__sep"
          aria-hidden="true"
        >
          /
        </span>
      </template>
    </nav>
  </div>
</template>

<script setup>
import { computed } from "vue";
import { useRoute, useRouter } from "vue-router";

import { useI18n } from "../../i18n/index.js";
import { usePageHeader } from "../../stores/page.js";
import {
  buildBreadcrumbModel,
  navigateBackWithContext,
  useNavigationContextState,
} from "../../utils/navigationContext.js";

const route = useRoute();
const router = useRouter();
const page = usePageHeader();
const navState = useNavigationContextState();
const { locale, t } = useI18n();

const breadcrumb = computed(() => {
  void locale.value;
  void navState.deepEntryOrigin;
  void navState.lastDetailSnapshot;
  return buildBreadcrumbModel(route, page);
});

function handleBack() {
  void navigateBackWithContext(router, route);
}

function goItem(target) {
  if (!target) return;
  void router.push(target);
}
</script>

<style scoped>
/* Frozen crystal bar breadcrumb with explicit dual-theme WCAG AA/AAA text contrast */
.page-context-breadcrumb {
  --pcb-back-bg: rgba(241, 245, 249, 0.72);
  --pcb-back-border: rgba(15, 23, 42, 0.16);
  --pcb-back-fg: #0052a8;
  --pcb-back-hover-bg: rgba(219, 234, 254, 0.88);
  --pcb-back-hover-border: rgba(0, 82, 168, 0.36);
  --pcb-back-hover-fg: #003d82;
  --pcb-hint-bg: rgba(0, 102, 204, 0.12);
  --pcb-hint-fg: #004794;
  --pcb-divider: rgba(15, 23, 42, 0.18);
  --pcb-link-fg: #334155;
  --pcb-link-hover-fg: #004794;
  --pcb-link-hover-bg: rgba(15, 23, 42, 0.06);
  --pcb-sep-fg: #475569;
  --pcb-current-fg: #0f172a;

  display: flex;
  align-items: center;
  flex-wrap: wrap;
  gap: 8px 12px;
  margin-bottom: 12px;
  padding: 10px 16px;
  border-radius: 12px;
  color: var(--pcb-current-fg);
  min-width: 0;
}

.page-context-breadcrumb__back {
  display: inline-flex;
  align-items: center;
  flex-wrap: wrap;
  gap: 6px;
  padding: 4px 10px;
  border-radius: 8px;
  border: 1px solid var(--pcb-back-border);
  background: var(--pcb-back-bg);
  box-shadow: var(--lg-chip-glass-shadow, none);
  color: var(--pcb-back-fg);
  font-size: 12.5px;
  font-weight: 650;
  cursor: pointer;
  transition: background-color 0.16s ease, border-color 0.16s ease, color 0.16s ease;
}

.page-context-breadcrumb__back:hover {
  background: var(--pcb-back-hover-bg);
  border-color: var(--pcb-back-hover-border);
  color: var(--pcb-back-hover-fg);
}

.page-context-breadcrumb__back:focus-visible,
.page-context-breadcrumb__link:focus-visible {
  outline: 2px solid var(--focus-ring);
  outline-offset: 2px;
}

.page-context-breadcrumb__arrow {
  font-size: 13px;
  line-height: 1;
}

.page-context-breadcrumb__hint {
  display: inline-flex;
  align-items: center;
  padding: 1px 7px;
  border-radius: 8px;
  background: var(--pcb-hint-bg);
  color: var(--pcb-hint-fg);
  font-size: 11px;
  font-weight: 600;
}

.page-context-breadcrumb__divider {
  width: 1px;
  height: 16px;
  background: var(--pcb-divider);
  flex-shrink: 0;
}

.page-context-breadcrumb__trail {
  display: flex;
  align-items: center;
  flex-wrap: wrap;
  gap: 4px 6px;
  min-width: 0;
  flex: 1 1 220px;
}

.page-context-breadcrumb__link {
  padding: 2px 6px;
  border: 0;
  border-radius: 8px;
  background: transparent;
  color: var(--pcb-link-fg);
  font-size: 12.5px;
  font-weight: 550;
  cursor: pointer;
  transition: color 0.15s ease, background-color 0.15s ease;
}

.page-context-breadcrumb__link:hover {
  color: var(--pcb-link-hover-fg);
  background: var(--pcb-link-hover-bg);
}

.page-context-breadcrumb__sep {
  color: var(--pcb-sep-fg);
  font-size: 12px;
  user-select: none;
}

.page-context-breadcrumb__current {
  color: var(--pcb-current-fg);
  font-size: 12.5px;
  font-weight: 650;
  overflow-wrap: anywhere;
  min-width: 0;
}

:global(html:is(.dark, .theme-dark, [data-theme="dark"]) .page-context-breadcrumb) {
  --pcb-back-bg: rgba(30, 58, 108, 0.56);
  --pcb-back-border: rgba(147, 197, 253, 0.38);
  --pcb-back-fg: #dbeafe;
  --pcb-back-hover-bg: rgba(37, 99, 235, 0.52);
  --pcb-back-hover-border: rgba(191, 219, 254, 0.62);
  --pcb-back-hover-fg: #f8fafc;
  --pcb-hint-bg: rgba(37, 99, 235, 0.4);
  --pcb-hint-fg: #eff6ff;
  --pcb-divider: rgba(148, 197, 255, 0.28);
  --pcb-link-fg: #e2e8f0;
  --pcb-link-hover-fg: #bfdbfe;
  --pcb-link-hover-bg: rgba(148, 197, 255, 0.16);
  --pcb-sep-fg: #94a3b8;
  --pcb-current-fg: #f8fafc;
}

@media (max-width: 640px) {
  .page-context-breadcrumb__divider {
    display: none;
  }
}
</style>
