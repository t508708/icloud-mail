<template>
  <div class="pool-tab-panel">
    <div class="pool-toolbar list-sticky-toolbar lg-crystal-bar lg-conic-rim">
      <el-select
        :model-value="sharedClientId"
        :placeholder="t('poolSec.shared.selectClientPlaceholder')"
        filterable
        teleported
        popper-class="pool-lease-filter-popper"
        :disabled="loading || busy || sharedExporting"
        @update:model-value="onClientChange"
      >
        <el-option
          v-for="client in sharedClients"
          :key="client.id"
          :label="client.project + (client.enabled ? '' : t('poolSec.shared.disabledSuffix'))"
          :value="client.id"
        />
      </el-select>
      <el-select
        :model-value="sharedAccountId"
        :placeholder="t('poolSec.shared.selectAccountPlaceholder')"
        clearable
        filterable
        remote
        reserve-keyword
        teleported
        popper-class="pool-lease-filter-popper"
        :remote-method="searchSharedAccounts"
        :loading="sharedAccountsLoading"
        :disabled="loading || busy || sharedExporting || sharedClaiming"
        @update:model-value="onAccountChange"
        @clear="onAccountChange('')"
      >
        <el-option
          v-for="account in sharedAccounts"
          :key="account.id"
          :label="account.email"
          :value="account.id"
        />
      </el-select>
      <el-input
        :model-value="sharedClaimCount"
        class="pool-claim-count-input"
        clearable
        inputmode="numeric"
        :placeholder="t('poolSec.shared.claimCountPlaceholder')"
        :disabled="loading || busy || sharedExporting || sharedClaiming"
        @update:model-value="emit('update:sharedClaimCount', $event)"
        @keyup.enter="emit('claim-mailboxes')"
      />
      <el-button
        type="primary"
        :icon="Link"
        :loading="busy || sharedClaiming"
        :disabled="!sharedCanAssociate || loading || sharedLoading || sharedExporting"
        @click="emit('claim-mailboxes')"
      >
        {{ t("poolSec.shared.claimAndExportBtn") }}
      </el-button>
      <el-button
        type="primary"
        plain
        :icon="Download"
        :loading="sharedExporting"
        :disabled="!sharedHasSelection || loading || sharedLoading || busy || sharedClaiming || sharedMailboxes.total === 0"
        @click="emit('download-mailboxes')"
      >
        {{ t("poolSec.shared.downloadTxtBtn") }}
      </el-button>
      <div class="list-sort-bar pool-toolbar__sort" role="group" :aria-label="t('poolSec.shared.sortGroupAria')">
        <span class="list-sort-bar__label">{{ t("poolSec.shared.sortLabel") }}</span>
        <SortableColumnHeader
          :label="t('poolSec.shared.sortId')"
          sort-key="id"
          :sort-by="sortBy"
          :sort-order="sortOrder"
          pill
          @sort-change="emit('sort-change', $event)"
        />
        <SortableColumnHeader
          :label="t('poolSec.shared.sortAccount')"
          sort-key="account_email"
          :sort-by="sortBy"
          :sort-order="sortOrder"
          pill
          @sort-change="emit('sort-change', $event)"
        />
        <SortableColumnHeader
          :label="t('poolSec.shared.sortEnabled')"
          sort-key="enabled"
          :sort-by="sortBy"
          :sort-order="sortOrder"
          pill
          @sort-change="emit('sort-change', $event)"
        />
        <SortableColumnHeader
          :label="t('poolSec.shared.sortUpdatedAt')"
          sort-key="updated_at"
          :sort-by="sortBy"
          :sort-order="sortOrder"
          pill
          @sort-change="emit('sort-change', $event)"
        />
      </div>
    </div>

    <p class="pool-hint">
      {{ t("poolSec.shared.topHint") }}
    </p>

    <div class="pool-table-viewport">
      <div ref="tableScrollRef" class="pool-table-scroll lg-crystal-panel lg-conic-rim" role="region" :aria-label="t('poolSec.shared.tableRegionAria')" tabindex="0">
        <el-table
          :data="sharedMailboxes.items"
          v-loading="loading || sharedLoading"
          class="pool-table"
          :empty-text="
            isInitialLoading
              ? t('poolSec.shared.loadingText', {}, '加载中…')
              : t('poolSec.shared.emptyText')
          "
        >
          <el-table-column prop="address" min-width="240">
            <template #header>
              <SortableColumnHeader
                :label="t('poolSec.shared.colAddress')"
                sort-key="address"
                :sort-by="sortBy"
                :sort-order="sortOrder"
                @sort-change="emit('sort-change', $event)"
              />
            </template>
          </el-table-column>
          <el-table-column :label="t('poolSec.shared.colAccount')" min-width="210">
            <template #default="{ row }">{{ row.account_email || (row.account_id ? `#${row.account_id}` : "-") }}</template>
          </el-table-column>
          <el-table-column :label="t('poolSec.shared.colSource')" min-width="115">
            <template #default="{ row }">{{ localSharedSourceName(row.source) }}</template>
          </el-table-column>
          <el-table-column class-name="pool-col-actions" align="center" header-align="center" :label="t('poolSec.shared.colActions')" width="190" :fixed="!isNarrowViewport && hasHorizontalOverflow ? 'right' : false">
            <template #default="{ row }">
              <div class="list-row-actions">
                <el-button
                  link
                  type="primary"
                  @click="emit('open-inbox', row.alias_id, row.address)"
                >
                  {{ t("poolSec.shared.mailBtn") }}
                </el-button>
                <el-button
                  v-if="row.source === 'shared'"
                  link
                  type="danger"
                  :icon="Delete"
                  :disabled="loading || sharedLoading || sharedExporting || sharedClaiming || busy"
                  @click="removeSharedMailbox(row)"
                >
                  {{ t("poolSec.shared.unbindBtn") }}
                </el-button>
              </div>
            </template>
          </el-table-column>
        </el-table>
      </div>

      <ListPagination
        class="lg-crystal-bar lg-conic-rim"
        :page="sharedPage"
        :page-size="sharedPageSize"
        :page-sizes="[20, 50, 100]"
        :allow-all="false"
        :total="sharedMailboxes.total || 0"
        :loading="isInitialLoading || loading || sharedLoading"
        :aria-label="t('poolSec.shared.paginationAria')"
        @change="onPageChange"
        @current-change="loadSharedMailboxes()"
        @size-change="emit('size-change', $event)"
      />
    </div>
  </div>
</template>

<script setup>
import { computed, nextTick, watch } from "vue";
import { Delete, Download, Link } from "@element-plus/icons-vue";
import { useI18n } from "../../i18n/index.js";
import ListPagination from "../ListPagination.vue";
import SortableColumnHeader from "../SortableColumnHeader.vue";
import { usePoolTableViewport } from "./usePoolTableViewport.js";

const { t } = useI18n();
const { tableScrollRef, isNarrowViewport, hasHorizontalOverflow, measureHorizontalOverflow } = usePoolTableViewport();

const props = defineProps({
  clients: { type: Array, default: () => [] },
  sharedClientId: { type: [String, Number], default: "" },
  sharedAccountId: { type: [String, Number], default: "" },
  sharedClaimCount: { type: [String, Number], default: "" },
  sharedAccounts: { type: Array, default: () => [] },
  sharedAccountsLoading: { type: Boolean, default: false },
  sharedMailboxes: { type: Object, required: true },
  sharedPage: { type: Number, default: 1 },
  sharedPageSize: { type: Number, default: 50 },
  sortBy: { type: String, default: "" },
  sortOrder: { type: String, default: "" },
  sharedLoading: { type: Boolean, default: false },
  sharedExporting: { type: Boolean, default: false },
  sharedClaiming: { type: Boolean, default: false },
  sharedHasSelection: { type: Boolean, default: false },
  sharedCanAssociate: { type: Boolean, default: false },
  searchSharedAccounts: { type: Function, required: true },
  loading: { type: Boolean, default: false },
  busy: { type: Boolean, default: false },
});

function localSharedSourceName(source) {
  if (source === "shared") return t("poolSec.shared.sourceShared");
  if (source === "claimed") return t("poolSec.shared.sourceClaimed");
  return t("poolSec.shared.sourceOther");
}

const sharedClients = computed(() =>
  (props.clients || []).filter((client) => (client?.mode || "exclusive") === "shared"),
);

const isInitialLoading = computed(
  () =>
    (props.loading || props.sharedLoading) &&
    (props.sharedMailboxes?.total ?? 0) <= 0 &&
    !(props.sharedMailboxes?.items?.length > 0),
);

const emit = defineEmits([
  "update:sharedClientId",
  "update:sharedAccountId",
  "update:sharedClaimCount",
  "update:sharedPage",
  "size-change",
  "sort-change",
  "change-selection",
  "claim-mailboxes",
  "download-mailboxes",
  "remove-mailbox",
  "reload-mailboxes",
  "open-inbox",
]);

function onClientChange(value) {
  emit("update:sharedClientId", value ?? "");
  emit("change-selection");
}

function onAccountChange(value) {
  emit("update:sharedAccountId", value ?? "");
  emit("change-selection");
}

function onPageChange(nextPage) {
  if (props.sharedExporting || props.sharedClaiming || props.busy || !props.sharedHasSelection) return;
  emit("update:sharedPage", nextPage);
  loadSharedMailboxes();
}

function removeSharedMailbox(row) {
  emit("remove-mailbox", row);
}

function loadSharedMailboxes() {
  emit("reload-mailboxes");
}
if (typeof watch === "function") {
  watch(
    () => props.sharedMailboxes?.items?.length,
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
  padding: 10px 12px;
  margin: 12px 0;
}
.pool-toolbar .el-select {
  width: 220px;
}
.pool-toolbar .pool-claim-count-input {
  width: 175px;
}
.pool-toolbar__sort {
  margin-left: auto;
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
.pool-tabular {
  font-variant-numeric: tabular-nums lining-nums;
}
</style>
