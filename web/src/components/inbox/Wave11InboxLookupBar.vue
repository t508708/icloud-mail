<template>
  <section class="section-block inbox-workbench lg-crystal-bar lg-conic-rim lg-tabular lg-tabular-nums" :aria-label="t('inboxSec.lookupBar.regionAria')">
    <div class="inbox-search-row">
      <InboxAccountMultiSelect
        :model-value="selectedAccountIds"
        @update:model-value="$emit('update:selectedAccountIds', $event)"
        @change="$emit('accounts-change', $event)"
      />
      <el-autocomplete
        :model-value="searchDraft"
        class="inbox-search-input"
        :fetch-suggestions="fetchSuggestions"
        :debounce="220"
        :trigger-on-focus="true"
        value-key="address"
        clearable
        :placeholder="t('inboxSec.lookupBar.addressPlaceholder')"
        :aria-label="t('inboxSec.lookupBar.addressAria')"
        @update:model-value="onDraftChange"
        @input="$emit('search-input', $event)"
        @select="$emit('suggestion-select', $event)"
        @keyup.enter="$emit('submit-lookup')"
      >
        <template #prefix>
          <el-icon aria-hidden="true"><Search /></el-icon>
        </template>
        <template #default="{ item }">
          <div class="inbox-suggest-item">
            <div class="inbox-suggest-item__main">
              <strong>{{ safeDecodeAddr(item.address) }}</strong>
              <el-tag
                v-if="item.label || item.alias_label || item.alias_remark"
                size="small"
                type="info"
                effect="plain"
              >
                {{ item.label || item.alias_label || item.alias_remark }}
              </el-tag>
            </div>
            <div class="inbox-suggest-item__meta">
              <span>{{ safeDecodeAddr(resolveAccountEmail(item)) || t("inboxSec.lookupBar.unlinkedAccount") }}</span>
              <span v-if="item.latest_received_at">{{ formatTime(item.latest_received_at) }}</span>
            </div>
          </div>
        </template>
      </el-autocomplete>
      <el-button
        type="primary"
        :icon="Search"
        :loading="loading && !alias"
        @click="$emit('submit-lookup')"
      >
        {{ t("inboxSec.lookupBar.lookupBtn") }}
      </el-button>
      <el-button
        v-if="alias"
        plain
        class="lg-motion-press"
        @click="$emit('return-global')"
      >
        {{ t("inboxSec.lookupBar.exitLookupBtn") }}
      </el-button>
    </div>

    <div
      v-if="recentLookups.length"
      class="inbox-recent-bar lg-tabular-nums"
      :aria-label="t('inboxSec.lookupBar.recentAria')"
    >
      <span class="inbox-recent-bar__title">
        <el-icon aria-hidden="true"><Clock /></el-icon>{{ t("inboxSec.lookupBar.recentLabel") }}
      </span>
      <div class="inbox-recent-chips">
        <button
          v-for="item in recentLookups"
          :key="`${item.address}#${item.tag || ''}`"
          type="button"
          class="inbox-recent-chip lg-crystal-subrow"
          :class="{
            'is-active':
              alias &&
              alias.address?.toLowerCase() === item.address &&
              (activeTag || '').toLowerCase() === (item.tag || ''),
          }"
          @click="$emit('select-recent', item)"
        >
          <span>
            {{
              item.tag
                ? `${item.address.split("@")[0]}+${item.tag}@${item.address.split("@")[1]}`
                : item.address
            }}
          </span>
          <small v-if="item.label">{{ item.label }}</small>
        </button>
      </div>
      <el-button size="small" text :icon="Delete" @click="$emit('clear-recent')">
        {{ t("inboxSec.lookupBar.clearRecentBtn") }}
      </el-button>
    </div>
  </section>
</template>

<script setup>
import { Clock, Delete, Search } from "@element-plus/icons-vue";
import InboxAccountMultiSelect from "./InboxAccountMultiSelect.vue";
import * as i18nMod from "../../i18n/index.js";
import * as inboxUtilMod from "../../utils/inbox.js";

globalThis.defineOptions ??= () => {};
defineOptions({ name: "Wave11InboxLookupBar" });

const i18n = typeof i18nMod !== "undefined" && typeof i18nMod.useI18n === "function" ? i18nMod.useI18n() : null;
const t = (key, params = {}, fallback = "") => (i18n ? i18n.t(key, params, fallback) : fallback || key);
const safeDecodeAddr = (raw) =>
  typeof inboxUtilMod !== "undefined" && typeof inboxUtilMod.decodeAtEncodedAddress === "function"
    ? inboxUtilMod.decodeAtEncodedAddress(raw)
    : String(raw ?? "");

defineProps({
  selectedAccountIds: { type: Array, default: () => [] },
  searchDraft: { type: String, default: "" },
  loading: { type: Boolean, default: false },
  alias: { type: Object, default: null },
  activeTag: { type: String, default: "" },
  recentLookups: { type: Array, default: () => [] },
  fetchSuggestions: { type: Function, required: true },
  resolveAccountEmail: { type: Function, required: true },
  formatTime: { type: Function, required: true },
});

const emit = defineEmits([
  "update:selectedAccountIds",
  "update:searchDraft",
  "accounts-change",
  "search-input",
  "suggestion-select",
  "submit-lookup",
  "return-global",
  "select-recent",
  "clear-recent",
]);

function onDraftChange(nextVal) {
  emit("update:searchDraft", nextVal);
}
</script>

<style scoped>
.inbox-workbench {
  padding: 12px 14px;
  border-radius: var(--lg-radius-md, 16px);
  gap: 12px;
  font-variant-numeric: tabular-nums lining-nums;
}
.inbox-search-row {
  display: flex;
  align-items: center;
  gap: 10px;
}
.inbox-search-input {
  flex: 1 1 auto;
  min-width: 0;
}
.inbox-suggest-item {
  display: flex;
  flex-direction: column;
  gap: 3px;
  padding: 5px 0;
  line-height: 1.35;
}
.inbox-suggest-item__main {
  display: flex;
  align-items: center;
  gap: 8px;
}
.inbox-suggest-item__main strong {
  font-size: 13px;
  color: var(--text);
}
.inbox-suggest-item__meta {
  display: flex;
  align-items: center;
  justify-content: space-between;
  gap: 12px;
  font-size: 11px;
  color: var(--text-muted);
  font-variant-numeric: tabular-nums lining-nums;
}
.inbox-recent-bar {
  display: flex;
  align-items: center;
  flex-wrap: wrap;
  gap: 8px 10px;
  font-variant-numeric: tabular-nums lining-nums;
}
.inbox-recent-bar__title {
  display: inline-flex;
  align-items: center;
  gap: 5px;
  color: var(--text-muted);
  font-size: 12px;
  font-weight: 560;
}
.inbox-recent-chips {
  display: flex;
  align-items: center;
  flex-wrap: wrap;
  gap: 6px;
  flex: 1 1 auto;
}
.inbox-recent-chip {
  display: inline-flex;
  align-items: center;
  gap: 6px;
  padding: 4px 10px;
  border-radius: 999px;
  color: var(--text-secondary);
  font-size: 12px;
  cursor: pointer;
  transition:
    border-color 140ms var(--lg-ease-out),
    background-color 140ms var(--lg-ease-out),
    color 140ms var(--lg-ease-out);
}
.inbox-recent-chip:hover {
  color: var(--text);
  border-color: var(--border-strong);
  background: var(--row-hover);
}
.inbox-recent-chip.is-active {
  color: var(--primary);
  background: var(--primary-soft);
  border-color: color-mix(in srgb, var(--primary) 35%, var(--border));
  font-weight: 600;
}
.inbox-recent-chip small {
  color: var(--text-muted);
  font-size: 11px;
}
@media (max-width: 720px) {
  .inbox-search-row {
    flex-direction: column;
    align-items: stretch;
  }
}
</style>
