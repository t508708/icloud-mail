<template>
  <section
    class="inbox-message-filter-bar lg-crystal-bar lg-conic-rim lg-tabular lg-tabular-nums"
    :class="{ 'inbox-message-filter-bar--compact': compact }"
    :aria-label="t('inboxSec.filterBar.regionAria')"
  >
    <div
      class="inbox-message-filter-bar__controls"
      :class="{ 'inbox-message-filter-bar__controls--no-sort': !showSort }"
    >
      <el-input
        class="inbox-message-filter-bar__input"
        :model-value="keyword"
        clearable
        :placeholder="t('inboxSec.filterBar.searchPlaceholder')"
        :aria-label="t('inboxSec.filterBar.searchAria')"
        @update:model-value="$emit('update:keyword', $event)"
        @keyup.enter="$emit('search')"
        @clear="$emit('search')"
      >
        <template #prefix>
          <el-icon aria-hidden="true"><Search /></el-icon>
        </template>
      </el-input>

      <div
        ref="segTrackRef"
        class="lg-segmented inbox-message-filter-bar__seg"
        role="tablist"
        :aria-label="t('inboxSec.filterBar.attachAria')"
      >
        <span class="lg-segmented__thumb" :style="segThumbStyle" aria-hidden="true" />
        <button
          v-for="opt in attachmentOptions"
          :key="opt.value"
          type="button"
          role="tab"
          class="lg-segmented__btn"
          :class="{ 'is-active': normalizedAttachment === opt.value }"
          :aria-selected="normalizedAttachment === opt.value ? 'true' : 'false'"
          :data-seg-active="normalizedAttachment === opt.value ? 'true' : 'false'"
          :data-attachment-filter="opt.value"
          @click="$emit('update:attachmentFilter', opt.value)"
        >
          <el-icon v-if="opt.value === 'with'" aria-hidden="true"><Paperclip /></el-icon>
          <span>{{ opt.label }}</span>
        </button>
      </div>

      <el-select
        v-if="showSort"
        class="inbox-message-filter-bar__sort"
        :model-value="activeSortKey"
        :aria-label="t('inboxSec.filterBar.sortAria')"
        @update:model-value="handleSortSelect"
      >
        <el-option
          v-for="preset in sortPresets"
          :key="preset.key"
          :label="preset.label"
          :value="preset.key"
        />
      </el-select>
    </div>

    <div class="inbox-message-filter-bar__meta lg-tabular-nums">
      <span
        class="inbox-message-filter-bar__count"
        role="status"
        aria-live="polite"
      >
        <template v-if="isInitialCountPending">{{ tt("加载中…", "Loading…") }}</template>
        <template v-else>
          {{
            t("inboxSec.filterBar.shownCount", {
              shown: formatNum(safeShownCount),
              total: formatNum(safeTotalCount),
            })
          }}
          <span
            v-if="hasActiveFilter && safeShownCount === 0 && !loading"
            class="inbox-message-filter-bar__zero-hint"
          >
            {{ t("inboxSec.filterBar.zeroHint") }}
          </span>
        </template>
      </span>

      <el-button
        size="small"
        text
        type="primary"
        :icon="Close"
        class="inbox-message-filter-bar__clear lg-motion-press"
        :class="{ 'is-hidden': !hasActiveFilter }"
        :disabled="!hasActiveFilter"
        :tabindex="hasActiveFilter ? 0 : -1"
        :aria-hidden="hasActiveFilter ? 'false' : 'true'"
        @click="handleClearClick"
      >
        {{ t("inboxSec.filterBar.clearBtn") }}
      </el-button>
    </div>
  </section>
</template>

<script setup>
import { computed, ref } from "vue";
import { Close, Paperclip, Search } from "@element-plus/icons-vue";

import {
  normalizeAttachmentFilterMode,
  normalizeInboxKeyword,
} from "../../composables/useInboxMessageFilter.js";
import { useLiquidSegmented } from "../../composables/useLiquidMotion.js";
import * as i18nMod from "../../i18n/index.js";
import * as fmtMod from "../../utils/format.js";

const i18n = typeof i18nMod !== "undefined" && typeof i18nMod.useI18n === "function" ? i18nMod.useI18n() : null;
const tt = (zh, en) => (i18n && typeof i18n.tt === "function" ? i18n.tt(zh, en) : zh);
const t = (key, params = {}, fallback = "") => {
  if (key === "inboxSec.filterBar.searchPlaceholder") {
    return tt("搜主题 / 发件人 / 验证码…", "Filter subject, sender, OTP…");
  }
  return i18n ? i18n.t(key, params, fallback) : fallback || key;
};
const formatNum = (val) => (typeof fmtMod !== "undefined" && typeof fmtMod.formatNumber === "function" ? fmtMod.formatNumber(val) : String(val ?? 0));

const props = defineProps({
  keyword: { type: String, default: "" },
  attachmentFilter: { type: String, default: "all" },
  sort: { type: String, default: "received_at" },
  order: { type: String, default: "desc" },
  showSort: { type: Boolean, default: true },
  shownCount: { type: Number, default: 0 },
  totalCount: { type: Number, default: 0 },
  loading: { type: Boolean, default: false },
  initializing: { type: Boolean, default: false },
  compact: { type: Boolean, default: false },
});

const emit = defineEmits([
  "update:keyword",
  "search",
  "update:attachmentFilter",
  "update:sort",
  "update:order",
  "sort-change",
  "clear",
]);

const attachmentOptions = computed(() => [
  { value: "all", label: t("inboxSec.filterBar.attachAll") },
  { value: "with", label: t("inboxSec.filterBar.attachWith") },
  { value: "without", label: t("inboxSec.filterBar.attachWithout") },
]);

const sortPresets = computed(() => [
  { key: "received_at:desc", sort: "received_at", order: "desc", label: t("inboxSec.filterBar.sortNewest") },
  { key: "received_at:asc", sort: "received_at", order: "asc", label: t("inboxSec.filterBar.sortOldest") },
  { key: "size_bytes:desc", sort: "size_bytes", order: "desc", label: t("inboxSec.filterBar.sortSizeDesc") },
  { key: "size_bytes:asc", sort: "size_bytes", order: "asc", label: t("inboxSec.filterBar.sortSizeAsc") },
  { key: "subject:asc", sort: "subject", order: "asc", label: t("inboxSec.filterBar.sortSubjectAsc") },
  { key: "subject:desc", sort: "subject", order: "desc", label: t("inboxSec.filterBar.sortSubjectDesc") },
]);

const segTrackRef = ref(null);
const normalizedAttachment = computed(() =>
  normalizeAttachmentFilterMode(props.attachmentFilter),
);
const { thumbStyle: segThumbStyle } = useLiquidSegmented(segTrackRef, normalizedAttachment);

const activeSortKey = computed(() => {
  const rawSort = String(props.sort || "received_at").trim().toLowerCase();
  const normalizedSort =
    rawSort === "size_bytes" || rawSort === "content_bytes" || rawSort === "size"
      ? "size_bytes"
      : rawSort === "subject"
        ? "subject"
        : "received_at";
  const normalizedOrder = String(props.order || "desc").trim().toLowerCase() === "asc" ? "asc" : "desc";
  return `${normalizedSort}:${normalizedOrder}`;
});

function handleSortSelect(nextKey) {
  const list = sortPresets.value;
  const matched = list.find((item) => item.key === nextKey) || list[0];
  emit("update:sort", matched.sort);
  emit("update:order", matched.order);
  emit("sort-change", { sort: matched.sort, order: matched.order });
}

const hasActiveFilter = computed(
  () =>
    Boolean(normalizeInboxKeyword(props.keyword)) ||
    normalizedAttachment.value !== "all",
);

function handleClearClick() {
  if (!hasActiveFilter.value) return;
  emit("clear");
}

const safeShownCount = computed(() => {
  const num = Number(props.shownCount);
  return Number.isFinite(num) && num >= 0 ? Math.trunc(num) : 0;
});

const safeTotalCount = computed(() => {
  const num = Number(props.totalCount);
  const clean = Number.isFinite(num) && num >= 0 ? Math.trunc(num) : 0;
  return Math.max(clean, safeShownCount.value);
});

const isInitialCountPending = computed(() =>
  Boolean((props.initializing || props.loading) && safeShownCount.value === 0 && safeTotalCount.value === 0 && !hasActiveFilter.value),
);
</script>

<style scoped>
.inbox-message-filter-bar {
  display: grid;
  grid-template-columns: minmax(0, 1fr);
  row-gap: 8px;
  width: 100%;
  min-width: 0;
  padding: 10px 14px 8px;
  border-radius: var(--lg-radius-md, 16px);
  font-variant-numeric: tabular-nums lining-nums;
}

.inbox-message-filter-bar--compact {
  padding: 8px 12px 6px;
  row-gap: 6px;
}

.inbox-message-filter-bar__controls {
  display: grid;
  grid-template-columns: minmax(0, 1fr) auto auto;
  align-items: center;
  gap: 10px;
  width: 100%;
  min-width: 0;
}

.inbox-message-filter-bar__controls--no-sort {
  grid-template-columns: minmax(0, 1fr) auto;
}

.inbox-message-filter-bar__input {
  width: 100%;
  min-width: 0;
}

.inbox-message-filter-bar__seg {
  justify-self: start;
  white-space: nowrap;
}

.inbox-message-filter-bar__sort {
  width: 148px;
  min-width: 148px;
}

.inbox-message-filter-bar--compact .inbox-message-filter-bar__sort {
  width: 138px;
  min-width: 138px;
}

.inbox-message-filter-bar__meta {
  display: flex;
  align-items: center;
  justify-content: space-between;
  gap: 8px;
  width: 100%;
  min-height: 24px;
  font-size: 12px;
  color: var(--text-muted);
  font-variant-numeric: tabular-nums lining-nums;
}

.inbox-message-filter-bar__count {
  display: inline-flex;
  align-items: center;
  flex-wrap: wrap;
  gap: 4px;
  min-width: 0;
}

.inbox-message-filter-bar__zero-hint {
  color: var(--lg-warn-fg, var(--text-secondary));
  font-weight: 560;
}

.inbox-message-filter-bar__clear {
  flex: 0 0 auto;
  padding-inline: 6px;
}

.inbox-message-filter-bar__clear.is-hidden {
  visibility: hidden;
  pointer-events: none;
}

@media (max-width: 640px) {
  .inbox-message-filter-bar__controls,
  .inbox-message-filter-bar__controls--no-sort {
    grid-template-columns: 1fr;
  }

  .inbox-message-filter-bar__seg,
  .inbox-message-filter-bar__sort {
    width: 100%;
    min-width: 0;
    justify-self: stretch;
  }
}
</style>
