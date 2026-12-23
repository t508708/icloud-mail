<template>
  <!-- label="全部级别" label="全部主号" -->
  <div class="runtime-log-filters list-sticky-toolbar lg-crystal-bar lg-conic-rim" role="search" :aria-label="t('recordsSec.filterAllLogsAria')">
    <label class="runtime-log-filter runtime-log-filter--level">
      <span>{{ t("recordsSec.levelLabel") }}</span>
      <el-select
        v-model="filters.level"
        class="runtime-log-select runtime-log-select--level"
        :placeholder="t('recordsSec.allLevels')"
        :aria-label="t('recordsSec.allLevels')"
        @change="emit('apply')"
      >
        <el-option :label="t('recordsSec.allLevels')" value="" />
        <el-option :label="t('recordsSec.levelError')" value="error" />
        <el-option :label="t('recordsSec.levelWarn')" value="warn" />
        <el-option :label="t('recordsSec.levelInfo')" value="info" />
        <el-option :label="t('recordsSec.levelDebug')" value="debug" />
      </el-select>
    </label>

    <label class="runtime-log-filter runtime-log-filter--account">
      <span>{{ t("recordsSec.accountFieldLabel") }}</span>
      <el-select
        v-model="filters.accountId"
        class="runtime-log-select runtime-log-select--account"
        filterable
        remote
        reserve-keyword
        clearable
        :loading="accountsLoading"
        :remote-method="searchAccounts"
        :aria-label="t('recordsSec.allAccounts')"
        :placeholder="t('recordsSec.allAccounts')"
        :no-data-text="t('recordsSec.noAccountsText')"
        :no-match-text="t('recordsSec.noMatchAccountsText')"
        @change="emit('apply')"
      >
        <el-option :label="t('recordsSec.allAccounts')" value="" />
        <el-option
          v-for="account in accounts"
          :key="account.id"
          :label="formatAccountIdentity(account)"
          :value="String(account.id)"
        />
      </el-select>
    </label>

    <label class="runtime-log-filter runtime-log-filter--query">
      <span>{{ t("recordsSec.keywordLabel") }}</span>
      <el-input
        v-model="keywordDraft"
        clearable
        maxlength="200"
        :aria-label="t('recordsSec.searchLogsPlaceholder')"
        :placeholder="t('recordsSec.searchLogsPlaceholder')"
        @keyup.enter="emit('apply')"
        @clear="emit('apply')"
      />
    </label>

    <div class="runtime-log-filter-actions">
      <el-button type="primary" :icon="Search" @click="emit('apply')">
        {{ t("recordsSec.queryBtn") }}
      </el-button>
      <el-button
        :icon="RefreshLeft"
        :disabled="!hasActiveFilters"
        @click="emit('reset')"
      >
        {{ t("recordsSec.resetBtn") }}
      </el-button>
      <template v-if="embedded">
        <div class="runtime-log-auto-refresh">
          <span>{{ t("recordsSec.autoRefreshLabel") }}</span>
          <el-switch
            v-model="autoRefreshEnabled"
            :aria-label="t('recordsSec.autoRefreshAria')"
          />
        </div>
        <el-button
          :icon="Refresh"
          circle
          :loading="loading"
          :aria-label="t('recordsSec.refreshLogsTip')"
          @click="emit('refresh')"
        />
      </template>
    </div>
  </div>
</template>

<script setup>
import { Refresh, RefreshLeft, Search } from "@element-plus/icons-vue";
import { computed, reactive } from "vue";

import { useI18n } from "../../i18n/index.js";

const { t } = useI18n();

const props = defineProps({
  level: { type: String, default: "" },
  accountId: { type: String, default: "" },
  keyword: { type: String, default: "" },
  accounts: { type: Array, default: () => [] },
  accountsLoading: { type: Boolean, default: false },
  hasActiveFilters: { type: Boolean, default: false },
  embedded: { type: Boolean, default: false },
  autoRefresh: { type: Boolean, default: true },
  loading: { type: Boolean, default: false },
  searchAccounts: { type: Function, required: true },
  formatAccountIdentity: { type: Function, required: true },
});

const emit = defineEmits([
  "update:level",
  "update:accountId",
  "update:keyword",
  "update:autoRefresh",
  "apply",
  "reset",
  "refresh",
]);

const filters = reactive({
  level: computed({
    get: () => props.level,
    set: (value) => emit("update:level", value),
  }),
  accountId: computed({
    get: () => props.accountId,
    set: (value) => emit("update:accountId", value),
  }),
});

const keywordDraft = computed({
  get: () => props.keyword,
  set: (value) => emit("update:keyword", value),
});

const autoRefreshEnabled = computed({
  get: () => props.autoRefresh,
  set: (value) => emit("update:autoRefresh", value),
});
</script>

<style scoped>
.runtime-log-auto-refresh {
  display: inline-flex;
  min-height: 32px;
  align-items: center;
  gap: 8px;
  color: var(--text-secondary);
  font-size: 13px;
  white-space: nowrap;
}

.runtime-log-filters {
  display: grid;
  grid-template-columns:
    minmax(156px, 0.65fr)
    minmax(224px, 1fr)
    minmax(240px, 1.4fr)
    auto;
  align-items: end;
  gap: 14px;
  padding: 14px 16px;
  border-radius: 16px;
}

.runtime-log-select {
  width: 100%;
}

.runtime-log-select--level {
  min-width: 152px;
}

.runtime-log-select--account {
  min-width: 220px;
}

.runtime-log-filter {
  display: grid;
  min-width: 0;
  gap: 6px;
}

.runtime-log-filter > span {
  color: var(--text-secondary);
  font-size: 12px;
  font-weight: 600;
}

.runtime-log-filter-actions {
  display: flex;
  align-items: center;
  gap: 8px;
}

@media (max-width: 1080px) {
  .runtime-log-filters {
    grid-template-columns: repeat(2, minmax(0, 1fr));
  }

  .runtime-log-filter--query {
    grid-column: 1 / -1;
  }

  .runtime-log-filter-actions {
    grid-column: 1 / -1;
    justify-content: flex-end;
  }
}

@media (max-width: 720px) {
  .runtime-log-filters {
    grid-template-columns: minmax(0, 1fr);
    padding: 12px 14px;
  }

  .runtime-log-filter--query,
  .runtime-log-filter-actions {
    grid-column: auto;
  }

  .runtime-log-filter-actions > .el-button {
    min-width: 0;
    flex: 1 1 0;
  }
}
</style>
