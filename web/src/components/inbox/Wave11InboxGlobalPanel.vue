<template>
  <section
    class="data-panel inbox-global-panel lg-crystal-panel lg-conic-rim lg-tabular lg-tabular-nums"
    :aria-label="t('inboxSec.globalPanel.regionAria')"
  >
    <div class="inbox-global-panel__head">
      <div class="inbox-global-panel__scope">
        <strong>
          {{
            selectedAccountCount > 0
              ? t("inboxSec.globalPanel.selectedAccountsScope", { count: formatNum(selectedAccountCount) })
              : t("inboxSec.globalPanel.allAccountsScope")
          }}
        </strong>
        <span
          class="inbox-sort-scope-badge"
          role="status"
          :aria-label="t('inboxSec.globalPanel.sortBadgeAria')"
        >
          {{ resolvedSortScopeLabel }}
        </span>
        <button
          type="button"
          class="inbox-sort-toggle-btn lg-crystal-subrow"
          @click="$emit('toggle-sort')"
        >
          {{
            isDefaultSort
              ? t("inboxSec.globalPanel.switchToOldest")
              : t("inboxSec.globalPanel.switchToNewest")
          }}
        </button>
        <button
          v-if="selectedAccountCount > 0"
          type="button"
          class="inbox-sort-toggle-btn lg-crystal-subrow"
          @click="$emit('clear-account-filter')"
        >
          {{ t("inboxSec.globalPanel.viewAllAccounts") }}
        </button>
        <span class="inbox-global-panel__sub">
          <template v-if="(initializing || loading) && totalArchived <= 0">{{ tt("加载中…", "Loading…") }}</template>
          <template v-else>{{ t("inboxSec.globalPanel.matchedTotal", { total: formatNum(totalArchived) }) }}</template>
        </span>
      </div>
    </div>

    <div
      v-if="concentrationHint"
      class="inbox-concentration-banner lg-crystal-subrow"
      role="status"
      :aria-label="t('inboxSec.globalPanel.concentrationAria')"
    >
      <div class="inbox-concentration-banner__summary">
        {{
          t("inboxSec.globalPanel.concentrationSummary", {
            count: formatNum(concentrationHint.pageCount),
            email: safeDecodeAddr(concentrationHint.accountEmail),
          })
        }}
      </div>
      <div v-if="concentrationHint.otherAccounts.length > 0 || concentrationHint.accountId > 0" class="inbox-concentration-banner__row">
        <span class="inbox-concentration-banner__label">{{ t("inboxSec.globalPanel.filterByAccountLabel", {}, "按主号筛选：") }}</span>
        <button
          v-for="acc in concentrationHint.otherAccounts"
          :key="acc.id"
          type="button"
          class="inbox-focus-chip lg-crystal-subrow"
          @click="$emit('focus-account', acc.id)"
        >
          {{ t("inboxSec.globalPanel.focusAccountBtn", { email: safeDecodeAddr(acc.email) }) }}
        </button>
        <button
          v-if="concentrationHint.accountId > 0"
          type="button"
          class="inbox-focus-chip inbox-focus-chip--subtle lg-crystal-subrow"
          @click="$emit('focus-account', concentrationHint.accountId)"
        >
          {{ t("inboxSec.globalPanel.onlyAccountBtn", { email: safeDecodeAddr(concentrationHint.accountEmail) }) }}
        </button>
      </div>
      <div v-if="concentrationHint.aliasShortcuts.length > 0" class="inbox-concentration-banner__row">
        <span class="inbox-concentration-banner__label">{{ t("inboxSec.globalPanel.locatePageAliasesLabel", {}, "定位当前页子号：") }}</span>
        <button
          v-for="sub in concentrationHint.aliasShortcuts"
          :key="sub.address"
          type="button"
          class="inbox-focus-chip inbox-focus-chip--alias lg-crystal-subrow"
          @click="$emit('open-mailbox', sub.msg)"
        >
          <span>{{ safeDecodeAddr(sub.address) }}</span>
          <small v-if="sub.label">{{ sub.label }}</small>
        </button>
      </div>
    </div>

    <ul v-if="messages.length > 0" ref="globalListRef" class="inbox-global-list" :aria-label="t('inboxSec.globalPanel.listAria')">
      <li v-for="(msg, idx) in messages" :key="rowKey(msg, idx)" class="inbox-global-row lg-crystal-subrow">
        <div class="inbox-global-row__main">
          <span class="inbox-global-row__subject">{{ msg.subject || t("inboxSec.globalPanel.noSubject") }}</span>
          <span v-if="resolveAliasAddress(msg)" class="inbox-global-pill" :title="t('inboxSec.globalPanel.aliasPillTitle')">
            {{ t("inboxSec.globalPanel.aliasPillText", { address: safeDecodeAddr(resolveAliasAddress(msg)) }) }}
          </span>
          <span v-if="resolveAliasLabel(msg)" class="inbox-global-remark lg-crystal-subrow" :title="t('inboxSec.globalPanel.aliasRemarkTitle')">
            {{ resolveAliasLabel(msg) }}
          </span>
          <button
            v-if="resolveAccountEmail(msg)"
            type="button"
            class="inbox-global-account-btn lg-crystal-subrow"
            :title="t('inboxSec.globalPanel.accountBtnTitle')"
            @click="$emit('open-account', msg)"
          >
            {{ t("inboxSec.globalPanel.accountBtnText", { email: safeDecodeAddr(resolveAccountEmail(msg)) }) }}
          </button>
        </div>
        <div class="inbox-global-row__actions">
          <time v-if="msg.received_at" class="inbox-global-row__time">
            {{ formatTime(msg.received_at) }}
          </time>
          <el-button
            v-if="resolveAliasAddress(msg) || msg.alias_id"
            size="small"
            text
            type="primary"
            @click="$emit('open-mailbox', msg)"
          >
            {{ t("inboxSec.globalPanel.openMailboxBtn") }}
          </el-button>
        </div>
      </li>
    </ul>

    <div v-if="totalArchived > 0" class="inbox-global-panel__footer inbox-global-panel__pager">
      <ListPagination
        :page="currentPage"
        :page-size="safeLimit"
        :page-sizes="pageSizes"
        :total="totalArchived"
        :loading="loading"
        :allow-all="false"
        :aria-label="t('inboxSec.globalPanel.paginationAria')"
        @change="emit('page-change', $event)"
        @size-change="emit('size-change', $event)"
      />
    </div>
  </section>
</template>

<script setup>
import { computed, ref, watch } from "vue";
import ListPagination from "../ListPagination.vue";
import {
  INBOX_GLOBAL_PAGE_SIZES,
  normalizeInboxGlobalPageSize,
  resolveGlobalMessageRowKey,
  resolveInboxPageFromOffset,
  resolveInboxTotalPages,
} from "../../composables/inbox/useInboxWorkspace.js";
import * as i18nMod from "../../i18n/index.js";
import * as fmtMod from "../../utils/format.js";
import * as inboxUtilMod from "../../utils/inbox.js";

globalThis.defineOptions ??= () => {};
defineOptions({ name: "Wave11InboxGlobalPanel" });

const i18n = typeof i18nMod !== "undefined" && typeof i18nMod.useI18n === "function" ? i18nMod.useI18n() : null;
const t = (key, params = {}, fallback = "") => (i18n ? i18n.t(key, params, fallback) : fallback || key);
const tt = (zh, en) => (i18n && typeof i18n.tt === "function" ? i18n.tt(zh, en) : zh);
const formatNum = (val) => (typeof fmtMod !== "undefined" && typeof fmtMod.formatNumber === "function" ? fmtMod.formatNumber(val) : String(val ?? 0));
const safeDecodeAddr = (raw) =>
  typeof inboxUtilMod !== "undefined" && typeof inboxUtilMod.decodeAtEncodedAddress === "function"
    ? inboxUtilMod.decodeAtEncodedAddress(raw)
    : String(raw ?? "");

const props = defineProps({
  selectedAccountCount: { type: Number, default: 0 },
  totalArchived: { type: Number, default: 0 },
  globalOffset: { type: Number, default: 0 },
  globalLimit: { type: Number, default: 20 },
  pageSizes: { type: Array, default: () => INBOX_GLOBAL_PAGE_SIZES },
  loading: { type: Boolean, default: false },
  initializing: { type: Boolean, default: false },
  messages: { type: Array, default: () => [] },
  sortScopeLabel: { type: String, default: "" },
  isDefaultSort: { type: Boolean, default: true },
  concentrationHint: { type: Object, default: null },
  resolveAliasAddress: { type: Function, required: true },
  resolveAliasLabel: { type: Function, required: true },
  resolveAccountEmail: { type: Function, required: true },
  formatTime: { type: Function, required: true },
});

const emit = defineEmits([
  "page-delta",
  "page-change",
  "size-change",
  "toggle-sort",
  "focus-account",
  "clear-account-filter",
  "open-account",
  "open-mailbox",
]);

const resolvedSortScopeLabel = computed(
  () => props.sortScopeLabel || t("inboxSec.globalPanel.sortNewestDesc", {}, "按最新收件时间全局倒序"),
);

const globalListRef = ref(null);
const safeLimit = computed(() => normalizeInboxGlobalPageSize(props.globalLimit));
const currentPage = computed(() => resolveInboxPageFromOffset(props.globalOffset, safeLimit.value));
const totalPages = computed(() => resolveInboxTotalPages(props.totalArchived, safeLimit.value));
const pageRangeStart = computed(() =>
  props.totalArchived <= 0 ? 0 : Math.min(props.totalArchived, Math.max(0, props.globalOffset) + 1),
);
const pageRangeEnd = computed(() =>
  props.totalArchived <= 0
    ? 0
    : Math.min(
        props.totalArchived,
        Math.max(0, props.globalOffset) + Math.max(props.messages.length, 0) ||
          Math.min(props.totalArchived, Math.max(0, props.globalOffset) + safeLimit.value),
      ),
);

function rowKey(msg, idx) {
  return resolveGlobalMessageRowKey(msg, idx);
}

function scrollToTop() {
  if (globalListRef.value && typeof globalListRef.value.scrollTop === "number") {
    globalListRef.value.scrollTop = 0;
  }
}

function handlePrevClick() {
  if (props.loading || currentPage.value <= 1) return;
  emit("page-delta", -1);
}

function handleNextClick() {
  if (props.loading || props.globalOffset + safeLimit.value >= props.totalArchived) return;
  emit("page-delta", 1);
}

watch(
  () => [props.globalOffset, props.globalLimit],
  () => {
    scrollToTop();
  },
);

defineExpose({ scrollToTop, handlePrevClick, handleNextClick });
</script>

<style scoped>
.inbox-global-panel {
  display: flex;
  flex-direction: column;
  gap: 10px;
  padding: 12px 14px;
  font-variant-numeric: tabular-nums lining-nums;
}
.inbox-global-panel__head {
  display: flex;
  align-items: center;
  justify-content: space-between;
  flex-wrap: wrap;
  gap: 8px 12px;
}
.inbox-global-panel__scope {
  display: flex;
  align-items: center;
  flex-wrap: wrap;
  gap: 6px 10px;
  font-size: 13px;
  color: var(--text);
}
.inbox-global-panel__sub {
  font-size: 12px;
  color: var(--text-muted);
}
.inbox-global-panel__pager {
  display: inline-flex;
  align-items: center;
  gap: 6px;
}
.inbox-global-panel__footer {
  display: flex;
  justify-content: flex-end;
  width: 100%;
  padding-top: 4px;
  border-top: 1px solid var(--border);
}
.inbox-sort-scope-badge {
  display: inline-flex;
  align-items: center;
  min-height: 22px;
  padding: 2px 10px;
  border-radius: 999px;
  border: 1px solid color-mix(in srgb, var(--primary) 30%, var(--border));
  background: var(--primary-soft);
  color: var(--primary);
  font-size: 12px;
  font-weight: 600;
}
.inbox-sort-toggle-btn {
  padding: 2px 9px;
  min-height: 22px;
  border-radius: 999px;
  color: var(--text-secondary);
  font-size: 11px;
  cursor: pointer;
}
.inbox-sort-toggle-btn:hover {
  color: var(--primary);
  border-color: var(--primary);
}
.inbox-concentration-banner {
  display: flex;
  flex-direction: column;
  gap: 6px;
  padding: 8px 12px;
  border-radius: 10px;
  font-size: 12px;
  color: var(--text-secondary);
}
.inbox-concentration-banner__row {
  display: flex;
  align-items: center;
  flex-wrap: wrap;
  gap: 6px;
}
.inbox-concentration-banner__label {
  color: var(--text-muted);
  font-size: 11px;
  font-weight: 560;
}
.inbox-focus-chip {
  display: inline-flex;
  align-items: center;
  gap: 5px;
  padding: 2px 9px;
  border-radius: 999px;
  border: 1px solid color-mix(in srgb, var(--primary) 28%, var(--border));
  color: var(--primary);
  font-size: 11px;
  font-weight: 560;
  cursor: pointer;
}
.inbox-focus-chip:hover {
  background: var(--primary-soft);
}
.inbox-focus-chip--subtle {
  border-color: var(--border);
  color: var(--text-secondary);
}
.inbox-focus-chip--alias {
  border-color: var(--border);
  color: var(--text);
}
.inbox-focus-chip small {
  color: var(--text-muted);
  font-size: 11px;
}
.inbox-global-list {
  list-style: none;
  margin: 0;
  padding: 0 2px 6px 0;
  scroll-padding-bottom: 8px;
  display: flex;
  flex-direction: column;
  gap: 6px;
  max-height: 244px;
  overflow-y: auto;
}
.inbox-global-row {
  display: flex;
  align-items: center;
  justify-content: space-between;
  flex-wrap: wrap;
  gap: 6px 12px;
  padding: 6px 10px;
  border-radius: 8px;
}
.inbox-global-row__main {
  display: flex;
  align-items: center;
  flex-wrap: wrap;
  gap: 6px 10px;
  min-width: 0;
}
.inbox-global-row__subject {
  font-size: 12px;
  font-weight: 600;
  color: var(--text);
}
.inbox-global-pill {
  display: inline-flex;
  align-items: center;
  padding: 2px 8px;
  border-radius: 999px;
  background: var(--primary-soft);
  color: var(--primary);
  font-size: 11px;
  font-weight: 560;
}
.inbox-global-remark {
  display: inline-flex;
  align-items: center;
  padding: 2px 8px;
  border-radius: 999px;
  color: var(--text-muted);
  font-size: 11px;
}
.inbox-global-account-btn {
  padding: 2px 8px;
  border-radius: 999px;
  color: var(--text-secondary);
  font-size: 11px;
  cursor: pointer;
}
.inbox-global-account-btn:hover {
  color: var(--primary);
  border-color: var(--primary);
}
.inbox-global-row__actions {
  display: inline-flex;
  align-items: center;
  gap: 8px;
  font-size: 11px;
  color: var(--text-muted);
}
@media (max-width: 768px) {
  .inbox-global-panel {
    padding: 10px;
  }
  .inbox-global-panel__footer,
  .inbox-global-panel__pager {
    display: flex;
    flex-wrap: wrap;
    justify-content: center;
    width: 100%;
    max-width: 100%;
    min-width: 0;
    overflow: visible;
    box-sizing: border-box;
  }
  .inbox-global-panel__footer :deep(.list-pagination) {
    display: flex;
    flex-wrap: wrap;
    align-items: center;
    justify-content: center;
    gap: 4px;
    width: 100%;
    max-width: 100%;
    min-width: 0;
    overflow: visible;
  }
  .inbox-global-panel__footer :deep(.list-pagination__summary),
  .inbox-global-panel__footer :deep(.list-pagination__size) {
    display: none;
  }
  .inbox-global-panel__footer :deep(.el-pagination) {
    display: flex;
    flex-wrap: wrap;
    justify-content: center;
    align-items: center;
    gap: 2px;
    max-width: 100%;
    min-width: 0;
    --el-pagination-button-width: 24px;
    --el-pagination-button-height: 26px;
    --el-pagination-font-size: 12px;
  }
  .inbox-global-panel__footer :deep(.el-pager) {
    display: inline-flex;
    flex-wrap: wrap;
    justify-content: center;
    gap: 2px;
    max-width: 100%;
  }
  .inbox-global-panel__footer :deep(.el-pagination button),
  .inbox-global-panel__footer :deep(.el-pager li) {
    min-width: 24px !important;
    height: 26px !important;
    line-height: 26px !important;
    padding: 0 4px !important;
    margin: 0 !important;
    font-size: 12px !important;
  }
}
</style>
