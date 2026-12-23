<template>
  <aside class="td-switcher lg-crystal-panel lg-conic-rim" :aria-label="t('accountsSec.devices.switcherAria', {}, 'iCloud 账号切换')">
    <div class="td-switcher__head">
      <strong class="td-tabular-nums">
        {{ t("accountsSec.devices.switcherCountFmt", { count: formatNumber(accountsTotal || accounts.length) }, `iCloud 账号（${accountsTotal || accounts.length}）`) }}
      </strong>
      <el-input
        v-if="accountsTotal > 4 || accounts.length > 4 || accountsHasMore || searchDraft || appliedSearch"
        v-model="searchDraft"
        size="small"
        clearable
        :placeholder="t('accountsSec.devices.switcherPlaceholder', {}, '搜索名称或邮箱')"
        class="td-switcher__search"
        @input="emit('schedule-search')"
        @keyup.enter="emit('apply-search')"
        @clear="emit('apply-search')"
      />
    </div>
    <div class="td-switcher__list">
      <div v-if="!accounts.length && !loading" class="field-help td-switcher__empty">
        {{ t("accountsSec.devices.switcherEmpty", {}, "没有匹配的 iCloud 账号") }}
      </div>
      <button
        v-for="item in accounts"
        :key="item.id"
        type="button"
        class="td-account-pill lg-crystal-subrow"
        :class="{ 'is-active': selectedAccountId === item.id, 'is-disabled': !item.enabled }"
        @click="emit('select', item.id)"
      >
        <span class="td-account-pill__avatar" aria-hidden="true">
          {{ accountInitial(item) }}
        </span>
        <span class="td-account-pill__copy">
          <strong>{{ item.name || item.email }}</strong>
          <small>{{ item.appleLoginId || item.email }}</small>
        </span>
        <span class="td-account-pill__dot" :class="{ 'is-on': item.enabled }" />
      </button>
      <el-button
        v-if="accountsHasMore"
        size="small"
        text
        type="primary"
        class="td-tabular-nums"
        :loading="loadingMore"
        @click="emit('load-more')"
      >
        {{ loadMoreLabel || t("accountsSec.devices.loadMore", {}, "加载更多") }}
      </el-button>
    </div>
  </aside>
</template>

<script setup>
import { computed } from "vue";
import * as i18nMod from "../../i18n/index.js";
import { formatNumber } from "../../utils/format.js";

const _i18n = typeof i18nMod !== "undefined" && typeof i18nMod.useI18n === "function" ? i18nMod.useI18n() : null;
const t = (key, params = {}, fallback = "") =>
  _i18n ? _i18n.t(key, params, fallback) : String(fallback || key).replace(/\{(\w+)\}/g, (_, k) => params[k] ?? "");

const props = defineProps({
  accounts: { type: Array, default: () => [] },
  accountsTotal: { type: Number, default: 0 },
  accountsHasMore: { type: Boolean, default: false },
  loading: { type: Boolean, default: false },
  loadingMore: { type: Boolean, default: false },
  searchText: { type: String, default: "" },
  appliedSearch: { type: String, default: "" },
  selectedAccountId: { type: Number, default: 0 },
  loadMoreLabel: { type: String, default: "" },
});

const emit = defineEmits([
  "update:searchText",
  "schedule-search",
  "apply-search",
  "select",
  "load-more",
]);

const searchDraft = computed({
  get: () => props.searchText,
  set: (value) => emit("update:searchText", value),
});

function accountInitial(item) {
  const text = String(item?.name || item?.appleLoginId || item?.email || "A").trim();
  return text ? text.slice(0, 1).toUpperCase() : "A";
}
</script>

<style scoped>
.td-tabular-nums { font-variant-numeric: tabular-nums; }
.td-switcher { border-radius: 16px; padding: 16px; display: flex; flex-direction: column; gap: 12px; }
.td-switcher__head { display: flex; flex-direction: column; gap: 8px; font-size: 13px; color: var(--el-text-color-primary); }
.td-switcher__empty { padding: 8px 4px; }
.td-switcher__list { display: flex; flex-direction: column; gap: 6px; max-height: 560px; overflow-y: auto; scrollbar-width: none; -ms-overflow-style: none; }
.td-switcher__list::-webkit-scrollbar { width: 0; height: 0; display: none; }
.td-account-pill { width: 100%; border-radius: 10px; padding: 9px 10px; display: flex; align-items: center; gap: 10px; text-align: left; cursor: pointer; color: inherit; transition: background-color 0.15s ease, border-color 0.15s ease; }
.td-account-pill:hover { background: var(--el-fill-color-light); }
.td-account-pill.is-active { background: var(--el-color-primary-light-9); border-color: var(--el-color-primary-light-6); }
.td-account-pill.is-disabled { opacity: 0.65; }
.td-account-pill__avatar { width: 30px; height: 30px; border-radius: 8px; flex-shrink: 0; display: inline-flex; align-items: center; justify-content: center; font-size: 13px; font-weight: 700; background: var(--el-fill-color); color: var(--el-text-color-regular); }
.td-account-pill.is-active .td-account-pill__avatar { background: var(--el-color-primary); color: var(--el-color-white); }
.td-account-pill__copy { min-width: 0; flex: 1; display: flex; flex-direction: column; gap: 2px; }
.td-account-pill__copy strong { font-size: 13px; color: var(--el-text-color-primary); overflow: hidden; text-overflow: ellipsis; white-space: nowrap; }
.td-account-pill__copy small { font-size: 11px; color: var(--el-text-color-secondary); overflow: hidden; text-overflow: ellipsis; white-space: nowrap; }
.td-account-pill__dot { width: 7px; height: 7px; border-radius: 50%; flex-shrink: 0; background: var(--el-border-color-darker); }
.td-account-pill__dot.is-on { background: var(--el-color-success); }
@media (max-width: 960px) {
  .td-switcher__list { flex-direction: row; overflow-x: auto; max-height: none; padding-bottom: 4px; }
  .td-account-pill { width: auto; min-width: 210px; flex-shrink: 0; }
}
</style>
