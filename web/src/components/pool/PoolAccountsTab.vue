<template>
  <div class="pool-tab-panel">
    <div class="pool-toolbar list-sticky-toolbar lg-crystal-bar lg-conic-rim">
      <div class="list-sort-bar" role="group" :aria-label="t('poolSec.accounts.sortGroupAria')">
        <span class="list-sort-bar__label">{{ t("poolSec.accounts.sortLabel") }}</span>
        <SortableColumnHeader
          :label="t('poolSec.accounts.sortId')"
          sort-key="id"
          :sort-by="sortBy"
          :sort-order="sortOrder"
          pill
          @sort-change="emit('sort-change', $event)"
        />
        <SortableColumnHeader
          :label="t('poolSec.accounts.sortTotalAliases')"
          sort-key="total_aliases"
          :sort-by="sortBy"
          :sort-order="sortOrder"
          pill
          @sort-change="emit('sort-change', $event)"
        />
      </div>
      <el-button
        v-if="loaded && autoEnrollSummary.needsAttention"
        type="primary"
        size="small"
        class="pool-toolbar__action"
        :loading="busy"
        @click="emit('enable-all-auto-enroll')"
      >
        {{ t("poolSec.accounts.enableAllAutoEnrollBtn") }}
      </el-button>
    </div>

    <el-alert
      v-if="loaded && autoEnrollSummary.needsAttention"
      type="warning"
      show-icon
      :closable="false"
      class="pool-unreachable-alert"
      :title="t('poolSec.accounts.autoEnrollBannerTitle')"
      :description="autoEnrollBannerDesc"
    />

    <el-alert
      v-if="unreachableTargetAccounts.length > 0"
      type="warning"
      show-icon
      :closable="false"
      class="pool-unreachable-alert"
      :title="t('poolSec.accounts.unreachableTitle', {}, '当前定时自动创建已关闭，所设空闲库存目标不会自动触发补齐')"
      :description="t('poolSec.accounts.unreachableDesc', { count: formatNumber(unreachableTargetAccounts.length) })"
    />

    <p class="pool-hint">
      {{ t("poolSec.accounts.topHintPrefix") }}<code>{{ t("poolSec.accounts.topHintZero") }}</code>{{ t("poolSec.accounts.topHintSuffix") }}
    </p>

    <div class="pool-table-viewport">
      <div ref="tableScrollRef" class="pool-table-scroll lg-crystal-panel lg-conic-rim" role="region" :aria-label="t('poolSec.accounts.tableRegionAria')" tabindex="0">
        <el-table
          :data="accounts"
          v-loading="loading"
          class="pool-table"
          :empty-text="
            !loaded || (loading && accounts.length === 0)
              ? t('poolSec.accounts.loadingText', {}, '加载中…')
              : t('poolSec.accounts.emptyText')
          "
        >
          <el-table-column min-width="230">
            <template #header>
              <SortableColumnHeader
                :label="t('poolSec.accounts.colEmail')"
                sort-key="email"
                :sort-by="sortBy"
                :sort-order="sortOrder"
                @sort-change="emit('sort-change', $event)"
              />
            </template>
            <template #default="{ row }">
              <div class="pool-account-cell">
                <router-link :to="{ name: 'account-detail', params: { id: row.account_id } }">
                  {{ row.email }}
                </router-link>
                <el-tag v-if="row.enabled === false" size="small" type="info" effect="plain">
                  {{ t("poolSec.accounts.accountDisabledTag") }}
                </el-tag>
              </div>
            </template>
          </el-table-column>

          <el-table-column width="138">
            <template #header>
              <SortableColumnHeader
                :label="t('poolSec.accounts.colAutoEnroll')"
                sort-key="pool_enabled"
                :sort-by="sortBy"
                :sort-order="sortOrder"
                @sort-change="emit('sort-change', $event)"
              />
            </template>
            <template #default="{ row }">
              <el-switch
                v-model="row.auto_enroll"
                :disabled="busy"
                @change="emit('toggle-auto-enroll', row, $event)"
              />
            </template>
          </el-table-column>

          <el-table-column min-width="155">
            <template #header>
              <SortableColumnHeader
                :label="t('poolSec.accounts.colAvailable')"
                sort-key="available_aliases"
                :sort-by="sortBy"
                :sort-order="sortOrder"
                @sort-change="emit('sort-change', $event)"
              />
            </template>
            <template #default="{ row }">
              <div class="pool-stock-cell pool-tabular">
                <strong class="pool-stock-available">{{ formatNumber(row.available ?? 0) }}</strong>
                <small class="pool-subnote">
                  <template v-if="row.enabled === false && Number(row.suspended) > 0">
                    <span class="pool-suspended-note">{{ t("poolSec.accounts.poolStatSuspended", { count: formatNumber(row.suspended) }) }}</span>
                  </template>
                  <template v-else-if="Number(row.used) > 0 || Number(row.leased) > 0 || Number(row.paused) > 0">
                    <span v-if="Number(row.used) > 0">{{ t("poolSec.accounts.poolStatUsed", { count: formatNumber(row.used) }) }}</span>
                    <span v-if="Number(row.leased) > 0"> · {{ t("poolSec.accounts.poolStatLeased", { count: formatNumber(row.leased) }) }}</span>
                    <span v-if="Number(row.paused) > 0"> · {{ t("poolSec.accounts.poolStatPaused", { count: formatNumber(row.paused) }) }}</span>
                  </template>
                  <template v-else-if="Number(row.total_aliases) > 0">
                    {{ t("poolSec.accounts.poolStatTotal", { count: formatNumber(row.total_aliases) }) }}
                  </template>
                </small>
              </div>
            </template>
          </el-table-column>

          <el-table-column :label="t('poolSec.accounts.colUnenrolled')" width="150">
            <template #default="{ row }">
              <div v-if="row.enabled !== false" class="pool-unenrolled-cell pool-tabular">
                <template v-if="Number(row.unenrolled_eligible) > 0">
                  <strong class="pool-unenrolled-count">{{ formatNumber(row.unenrolled_eligible) }}</strong>
                  <el-button
                    type="primary"
                    link
                    size="small"
                    :disabled="busy"
                    @click="emit('enroll-missing', row)"
                  >
                    {{ t("poolSec.accounts.enrollMissingBtn") }}
                  </el-button>
                </template>
                <span v-else class="pool-subnote">{{ t("poolSec.accounts.allEnrolledLabel") }}</span>
              </div>
              <span v-else class="pool-subnote">—</span>
            </template>
          </el-table-column>

          <el-table-column width="160">
            <template #header>
              <span :title="t('poolSec.accounts.colTargetHint')">{{ t("poolSec.accounts.colTarget") }}</span>
            </template>
            <template #default="{ row }">
              <el-input-number
                v-model="row.target"
                :min="0"
                :max="resolveTargetInputMax(row.target)"
                :step="1"
                :precision="0"
                controls-position="right"
                class="pool-target-input pool-tabular"
              />
            </template>
          </el-table-column>

          <el-table-column :label="t('poolSec.accounts.colAutoCreate')" min-width="185">
            <template #default="{ row }">
              <el-switch
                :model-value="row.auto_create"
                :disabled="busy"
                @change="emit('toggle-auto-create', row, $event)"
              />
              <div>
                <small class="pool-subnote pool-tabular">
                  {{
                    row.auto_create
                      ? t("poolSec.accounts.nextRunPrefix") + formatPoolDate(row.next_run_at)
                      : Number(row.target) > 0
                        ? t("poolSec.accounts.offWithTarget", { target: formatNumber(row.target) })
                        : t("poolSec.accounts.offLabel")
                  }}
                </small>
              </div>
              <small v-if="row.creation_status === 'cooldown'" class="pool-cooldown">
                {{ t("poolSec.accounts.cooldownNote") }}
              </small>
              <small v-else-if="row.last_error" class="pool-error">
                {{ row.last_error }}
              </small>
            </template>
          </el-table-column>

          <el-table-column class-name="pool-col-actions" align="center" header-align="center" :label="t('poolSec.accounts.colActions')" width="80" :fixed="!isNarrowViewport && hasHorizontalOverflow ? 'right' : false">
            <template #default="{ row }">
              <el-button
                type="primary"
                link
                :disabled="busy"
                @click="emit('save-account', row)"
              >
                {{ t("poolSec.accounts.saveBtn") }}
              </el-button>
            </template>
          </el-table-column>
        </el-table>
      </div>
    </div>
  </div>
</template>

<script setup>
import { computed, nextTick, watch } from "vue";
import { useI18n } from "../../i18n/index.js";
import { formatNumber } from "../../utils/format.js";
import { summarizePoolAccountAutoEnroll } from "../../utils/poolProjectOverview.js";
import SortableColumnHeader from "../SortableColumnHeader.vue";
import { formatPoolDate } from "../../composables/pool/usePoolHelpers.js";
import { usePoolTableViewport } from "./usePoolTableViewport.js";

const { t } = useI18n();
const POOL_TARGET_DEFAULT_MAX = 100000;
const { tableScrollRef, isNarrowViewport, hasHorizontalOverflow, measureHorizontalOverflow } = usePoolTableViewport();

const props = defineProps({
  accounts: { type: Array, default: () => [] },
  loaded: { type: Boolean, default: true },
  loading: { type: Boolean, default: false },
  busy: { type: Boolean, default: false },
  sortBy: { type: String, default: "" },
  sortOrder: { type: String, default: "" },
});

function resolveTargetInputMax(targetValue) {
  const current = Number(targetValue);
  return Number.isFinite(current) && current > POOL_TARGET_DEFAULT_MAX
    ? Math.ceil(current)
    : POOL_TARGET_DEFAULT_MAX;
}

const autoEnrollSummary = computed(() =>
  props.loaded ? summarizePoolAccountAutoEnroll(props.accounts) : {
    enabledTotal: 0,
    disabledAutoEnrollCount: 0,
    unenrolledAliasesTotal: 0,
    accountsWithUnenrolled: 0,
    needsAttention: false,
  },
);

const autoEnrollBannerDesc = computed(() => {
  const { disabledAutoEnrollCount, unenrolledAliasesTotal } = autoEnrollSummary.value;
  if (disabledAutoEnrollCount > 0 && unenrolledAliasesTotal > 0) {
    return t("poolSec.accounts.autoEnrollBannerBoth", {
      accounts: formatNumber(disabledAutoEnrollCount),
      aliases: formatNumber(unenrolledAliasesTotal),
    });
  }
  if (disabledAutoEnrollCount > 0) {
    return t("poolSec.accounts.autoEnrollBannerAccountsOnly", {
      accounts: formatNumber(disabledAutoEnrollCount),
    });
  }
  return t("poolSec.accounts.autoEnrollBannerAliasesOnly", {
    aliases: formatNumber(unenrolledAliasesTotal),
  });
});

const unreachableTargetAccounts = computed(() =>
  props.loaded && Array.isArray(props.accounts)
    ? props.accounts.filter((row) => Number(row?.target) > 0 && !row?.auto_create)
    : [],
);

const emit = defineEmits([
  "sort-change",
  "toggle-auto-enroll",
  "toggle-auto-create",
  "save-account",
  "enroll-missing",
  "enable-all-auto-enroll",
]);

if (typeof watch === "function") {
  watch(
    () => props.accounts?.length,
    () => (typeof nextTick === "function" ? void nextTick(() => measureHorizontalOverflow()) : measureHorizontalOverflow()),
  );
}
</script>

<style scoped>
.pool-toolbar {
  display: flex;
  align-items: center;
  gap: 10px;
  flex-wrap: wrap;
  padding: 8px 12px;
  margin: 12px 0;
}
.pool-toolbar__action {
  margin-left: auto;
}
.pool-unreachable-alert {
  margin: 0 0 12px;
}
.pool-hint {
  line-height: 1.7;
  color: var(--text-secondary);
  margin: 10px 0 14px;
}
.pool-table-scroll {
  min-width: 0;
  max-width: 100%;
  overflow-x: auto;
  overscroll-behavior-x: contain;
}
.pool-table-scroll .pool-table {
  width: 100%;
}
@media (max-width: 900px) {
  .pool-toolbar.list-sticky-toolbar,
  .pool-toolbar {
    position: relative !important;
    top: auto !important;
    z-index: 2;
  }
}
.pool-account-cell {
  display: flex;
  align-items: center;
  flex-wrap: wrap;
  gap: 6px;
}
.pool-stock-cell {
  display: flex;
  flex-direction: column;
  gap: 2px;
  line-height: 1.4;
}
.pool-stock-available {
  font-size: 14px;
  color: var(--text);
}
.pool-unenrolled-cell {
  display: flex;
  align-items: center;
  gap: 6px;
  flex-wrap: wrap;
}
.pool-unenrolled-count {
  color: var(--warning, var(--el-color-warning));
  font-size: 14px;
}
.pool-target-input {
  width: 132px;
}
.pool-subnote {
  color: var(--text-secondary);
}
.pool-suspended-note {
  color: var(--warning);
  font-weight: 560;
}
.pool-error {
  color: var(--danger);
}
.pool-cooldown {
  color: var(--success);
}
.pool-tabular {
  font-variant-numeric: tabular-nums lining-nums;
}
</style>
