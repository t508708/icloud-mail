<template>
  <el-drawer
    append-to-body
    :model-value="modelValue"
    size="min(980px, 95vw)"
    destroy-on-close
    class="pool-webhook-drawer lg-drawer-surface lg-tier-3"
    :aria-label="t('poolSec.webhookDrawer.drawerAria')"
    @update:model-value="emit('update:modelValue', $event)"
  >
    <template #header>
      <div class="webhook-drawer__header">
        <div>
          <span class="webhook-drawer__title">{{ t("poolSec.webhookDrawer.title") }}</span>
          <p class="webhook-drawer__subtitle">
            {{ t("poolSec.webhookDrawer.subtitle") }}
          </p>
        </div>
        <el-tag v-if="!canReplay" size="small" type="info" effect="plain">
          {{ t("poolSec.webhookDrawer.readOnlyTag") }}
        </el-tag>
      </div>
    </template>

    <div class="webhook-drawer__body lg-motion-enter lg-tabular lg-tabular-nums">
      <RequestAlert
        v-if="error"
        :error="error"
        closable
        @close="error = null"
      />

      <div
        class="webhook-drawer__summary lg-crystal-subrow"
        role="region"
        :aria-label="t('poolSec.webhookDrawer.summaryAria')"
        :aria-busy="isInitialLoading ? 'true' : undefined"
      >
        <div class="webhook-kpi-pill">
          <span>{{ t("poolSec.webhookDrawer.kpiTotal") }}</span>
          <strong>{{ isInitialLoading ? "—" : formatNumber(summary.total) }}</strong>
        </div>
        <div
          class="webhook-kpi-pill"
          :class="{ 'is-danger': !isInitialLoading && summary.deadLetter > 0 }"
        >
          <span>{{ t("poolSec.webhookDrawer.kpiDeadLetter") }}</span>
          <strong>{{ isInitialLoading ? "—" : formatNumber(summary.deadLetter) }}</strong>
        </div>
        <div
          class="webhook-kpi-pill"
          :class="{ 'is-warning': !isInitialLoading && summary.failed > 0 }"
        >
          <span>{{ t("poolSec.webhookDrawer.kpiFailed") }}</span>
          <strong>{{ isInitialLoading ? "—" : formatNumber(summary.failed) }}</strong>
        </div>
        <div class="webhook-kpi-pill">
          <span>{{ t("poolSec.webhookDrawer.kpiPending") }}</span>
          <strong>{{ isInitialLoading ? "—" : formatNumber(summary.pending) }}</strong>
        </div>
        <div
          class="webhook-kpi-pill"
          :class="{ 'is-success': !isInitialLoading && summary.delivered > 0 }"
        >
          <span>{{ t("poolSec.webhookDrawer.kpiDelivered") }}</span>
          <strong>{{ isInitialLoading ? "—" : formatNumber(summary.delivered) }}</strong>
        </div>
      </div>

      <div class="webhook-drawer__filters" role="search" :aria-label="t('poolSec.webhookDrawer.filtersAria')">
        <el-select
          :model-value="clientIdFilter"
          clearable
          filterable
          :placeholder="t('poolSec.webhookDrawer.clientPlaceholder')"
          class="webhook-drawer__client-select"
          @update:model-value="handleClientChange"
        >
          <el-option
            v-for="opt in clientOptions"
            :key="opt.value"
            :label="opt.label"
            :value="opt.value"
          />
        </el-select>

        <el-radio-group
          :model-value="statusFilter"
          size="small"
          :aria-label="t('poolSec.webhookDrawer.statusFilterAria')"
          @update:model-value="handleStatusChange"
        >
          <el-radio-button value="">{{ t("poolSec.webhookDrawer.filterAll") }}</el-radio-button>
          <el-radio-button value="dead_letter">{{ t("poolSec.webhookDrawer.filterDeadLetter") }}</el-radio-button>
          <el-radio-button value="failed">{{ t("poolSec.webhookDrawer.filterFailed") }}</el-radio-button>
          <el-radio-button value="pending">{{ t("poolSec.webhookDrawer.filterPending") }}</el-radio-button>
          <el-radio-button value="delivered">{{ t("poolSec.webhookDrawer.filterDelivered") }}</el-radio-button>
        </el-radio-group>

        <el-button
          size="small"
          plain
          class="lg-motion-press"
          :loading="loading"
          @click="loadDeliveries()"
        >
          {{ t("poolSec.webhookDrawer.refreshBtn") }}
        </el-button>
      </div>

      <div class="webhook-drawer__table-wrap" role="region" :aria-label="t('poolSec.webhookDrawer.tableAria')" tabindex="0">
        <el-table
          :data="items"
          v-loading="loading"
          size="small"
          border
          row-class-name="lg-table-row-solid"
          class="webhook-drawer__table"
          :empty-text="
            isInitialLoading
              ? t('poolSec.webhookDrawer.loadingText')
              : t('poolSec.webhookDrawer.emptyText')
          "
        >
          <el-table-column :label="t('poolSec.webhookDrawer.colIdProject')" min-width="175">
            <template #default="{ row }">
              <div class="webhook-cell-main">
                <code class="webhook-delivery-code">{{ row.deliveryId || row.id }}</code>
                <span class="webhook-cell-sub">
                  {{ formatProjectLabel(row) }}
                  <template v-if="row.event"> · {{ row.event }}</template>
                </span>
              </div>
            </template>
          </el-table-column>

          <el-table-column :label="t('poolSec.webhookDrawer.colStatus')" width="115">
            <template #default="{ row }">
              <el-tag :type="statusTagType(row.status)" size="small">
                {{ statusLabel(row.status) }}
              </el-tag>
            </template>
          </el-table-column>

          <el-table-column :label="t('poolSec.webhookDrawer.colHttpLatency')" width="135">
            <template #default="{ row }">
              <div class="webhook-cell-main">
                <span>{{ row.httpStatus ? `HTTP ${row.httpStatus}` : t("poolSec.webhookDrawer.awaitingResponse") }}</span>
                <span class="webhook-cell-sub">
                  {{ row.durationMs ? `${row.durationMs} ms` : "-" }}
                </span>
              </div>
            </template>
          </el-table-column>

          <el-table-column :label="t('poolSec.webhookDrawer.colAttempts')" width="100">
            <template #default="{ row }">
              <span>
                {{
                  row.maxAttempts
                    ? t("poolSec.webhookDrawer.attemptsWithMax", {
                        attempts: row.attempts,
                        max: row.maxAttempts,
                      })
                    : t("poolSec.webhookDrawer.attemptsValue", { attempts: row.attempts })
                }}
              </span>
            </template>
          </el-table-column>

          <el-table-column :label="t('poolSec.webhookDrawer.colDetailTime')" min-width="230">
            <template #default="{ row }">
              <div class="webhook-cell-main">
                <span :class="{ 'is-error-text': Boolean(row.errorSummary) && row.status !== 'delivered' }">
                  {{ describeDeliveryDetail(row) }}
                </span>
                <span class="webhook-cell-sub">
                  {{ formatTime(row.replayedAt || row.updatedAt || row.createdAt, { seconds: true }) }}
                  <template v-if="row.replayedQueued"> · {{ t("poolSec.webhookDrawer.queuedNote") }}</template>
                </span>
              </div>
            </template>
          </el-table-column>

          <el-table-column
            v-if="canReplay"
            :label="t('poolSec.webhookDrawer.colActions')"
            width="116"
            fixed="right"
          >
            <template #default="{ row }">
              <el-button
                v-if="canReplayRow(row)"
                size="small"
                type="primary"
                plain
                class="lg-motion-press"
                :loading="replayingId === String(row.id)"
                :disabled="Boolean(replayingId) && replayingId !== String(row.id)"
                @click="replayRow(row)"
              >
                {{ t("poolSec.webhookDrawer.replayBtn", {}, "一键重放") }}
              </el-button>
              <el-button
                v-else-if="row.status === 'failed'"
                size="small"
                plain
                disabled
              >
                {{ t("poolSec.webhookDrawer.autoRetryingBtn", {}, "自动重试中") }}
              </el-button>
              <span v-else-if="row.status === 'pending'" class="webhook-cell-sub">
                {{ t("poolSec.webhookDrawer.statusPendingText", {}, "排队重放中") }}
              </span>
              <span v-else-if="row.status === 'delivered'" class="webhook-cell-sub">
                {{ t("poolSec.webhookDrawer.statusDeliveredText") }}
              </span>
              <span v-else class="webhook-cell-sub">{{ t("poolSec.webhookDrawer.notReplayableText") }}</span>
            </template>
          </el-table-column>
        </el-table>
      </div>

      <div v-if="isInitialLoading || total > 0" class="webhook-drawer__pagination">
        <span
          class="webhook-drawer__total"
          :class="{ 'is-loading': isInitialLoading }"
          :aria-busy="loading ? 'true' : undefined"
        >
          <template v-if="isInitialLoading">{{ t("poolSec.webhookDrawer.loadingShort") }}</template>
          <template v-else>
            {{ t("poolSec.webhookDrawer.totalItems", { total: formatNumber(total) }) }}
            <template v-if="loading"> · {{ t("poolSec.webhookDrawer.refreshingShort") }}</template>
          </template>
        </span>
        <el-pagination
          v-if="total > pageSize"
          layout="prev, pager, next"
          :pager-count="5"
          :current-page="page"
          :page-size="pageSize"
          :total="total"
          :disabled="loading"
          @current-change="changePage"
        />
      </div>
    </div>
  </el-drawer>
</template>

<script setup>
import { computed, onBeforeUnmount, ref, watch } from "vue";
import { ElMessage } from "element-plus";
import RequestAlert from "../RequestAlert.vue";
import { usePoolWebhookDeliveriesController } from "../../composables/pool/usePoolWebhookAndSandbox.js";
import { useI18n } from "../../i18n/index.js";
import { useAuth } from "../../stores/auth.js";
import { formatNumber, formatTime } from "../../utils/format.js";

const props = defineProps({
  modelValue: { type: Boolean, default: false },
  initialClientId: { type: [String, Number], default: "" },
  clients: { type: Array, default: () => [] },
});

const emit = defineEmits(["update:modelValue", "replayed"]);
const { t } = useI18n();

const auth = useAuth();
const {
  pageSize,
  clientIdFilter,
  statusFilter,
  page,
  items,
  total,
  summary,
  loading,
  replayingId,
  error,
  canView,
  canReplay,
  canReplayRow,
  loadDeliveries,
  setFilters,
  changePage,
  replayRow,
  resetDrawerState,
  dispose,
} = usePoolWebhookDeliveriesController({
  auth,
  onReplaySuccess(updated) {
    ElMessage.success(
      t("poolSec.webhookDrawer.replayQueuedMsg", { id: updated.deliveryId || updated.id }),
    );
    emit("replayed", updated);
  },
});

const clientNameMap = computed(() => {
  const map = new Map();
  for (const c of props.clients) {
    if (c?.id != null && c.project) {
      map.set(String(c.id), String(c.project));
    }
  }
  return map;
});

const clientOptions = computed(() => {
  const seen = new Set();
  const list = [];
  for (const c of props.clients) {
    if (c?.id == null) continue;
    const val = String(c.id);
    if (seen.has(val)) continue;
    seen.add(val);
    list.push({
      value: val,
      label: c.project ? `${c.project} (ID: ${val})` : t("poolSec.webhookDrawer.projectIdOnly", { id: val }),
    });
  }
  const active = String(clientIdFilter.value ?? "").trim();
  if (active && !seen.has(active)) {
    list.unshift({ value: active, label: t("poolSec.webhookDrawer.projectIdOnly", { id: active }) });
  }
  return list;
});

function formatProjectLabel(row) {
  const resolvedName =
    row.project || (row.clientId != null ? clientNameMap.value.get(String(row.clientId)) || "" : "");
  if (resolvedName && row.clientId != null) {
    return `${resolvedName} (ID: ${row.clientId})`;
  }
  if (resolvedName) return resolvedName;
  if (row.clientId != null && String(row.clientId) !== "") {
    return t("poolSec.webhookDrawer.projectIdOnly", { id: row.clientId });
  }
  return t("poolSec.webhookDrawer.unlinkedProject");
}

function describeDeliveryDetail(row) {
  if (row.status === "delivered") {
    return t("poolSec.webhookDrawer.detailDelivered");
  }
  if (row.status === "pending") {
    return row.errorSummary
      ? t("poolSec.webhookDrawer.detailPendingWithErr", { error: row.errorSummary })
      : t("poolSec.webhookDrawer.detailPending");
  }
  return row.errorSummary || t("poolSec.webhookDrawer.detailUnconfirmed");
}

function statusLabel(status) {
  if (isInitialLoading.value || status === "loading") return t("poolSec.webhookDrawer.loadingShort");
  if (status === "dead_letter") return t("poolSec.webhookDrawer.tagDeadLetter");
  if (status === "failed") return t("poolSec.webhookDrawer.tagFailed");
  if (status === "delivered") return t("poolSec.webhookDrawer.tagDelivered");
  return t("poolSec.webhookDrawer.statusPendingText");
}

function statusTagType(status) {
  if (isInitialLoading.value || status === "loading") return "info";
  if (status === "dead_letter") return "danger";
  if (status === "failed") return "warning";
  if (status === "delivered") return "success";
  return "info";
}

function handleClientChange(nextClientId) {
  void setFilters({ clientId: nextClientId ?? "" });
}

function handleStatusChange(nextStatus) {
  void setFilters({ status: nextStatus ?? "" });
}

const hasLoadedOnce = ref(false);
const isInitialLoading = computed(
  () =>
    !hasLoadedOnce.value &&
    (loading.value || (items.value.length === 0 && summary.value.total === 0)),
);

watch(loading, (nowLoading, wasLoading) => {
  if (wasLoading && !nowLoading) {
    hasLoadedOnce.value = true;
  }
});

watch(
  () => [props.modelValue, props.initialClientId],
  ([open, incomingClientId], prev) => {
    if (!open) {
      hasLoadedOnce.value = false;
      resetDrawerState();
      return;
    }
    if (!canView.value) {
      return;
    }
    const wasOpen = Array.isArray(prev) ? Boolean(prev[0]) : false;
    const normalizedClient = incomingClientId == null ? "" : String(incomingClientId).trim();
    if (!wasOpen) {
      clientIdFilter.value = normalizedClient;
      statusFilter.value = "";
      page.value = 1;
      void loadDeliveries();
    } else if (normalizedClient !== clientIdFilter.value) {
      void setFilters({ clientId: normalizedClient });
    }
  },
  { immediate: true },
);

onBeforeUnmount(() => {
  dispose();
});
</script>

<style scoped>
.webhook-drawer__header {
  display: flex;
  align-items: flex-start;
  justify-content: space-between;
  gap: 12px;
  flex-wrap: wrap;
}
.webhook-drawer__title {
  font-size: 16px;
  font-weight: 600;
  color: var(--text);
}
.webhook-drawer__subtitle {
  margin: 4px 0 0;
  font-size: 12px;
  color: var(--text-secondary);
  line-height: 1.5;
}
.webhook-drawer__body {
  display: flex;
  flex-direction: column;
  gap: 14px;
  font-variant-numeric: tabular-nums lining-nums;
}
.webhook-drawer__summary {
  display: grid;
  grid-template-columns: repeat(auto-fit, minmax(135px, 1fr));
  gap: 10px;
  padding: 12px;
  border-radius: 14px;
}
.webhook-kpi-pill {
  display: flex;
  flex-direction: column;
  gap: 4px;
  padding: 8px 12px;
  border-radius: 10px;
  border: 1px solid var(--border);
  background: var(--surface-subtle);
  font-size: 12px;
  color: var(--text-secondary);
}
.webhook-kpi-pill strong {
  font-size: 18px;
  font-weight: 700;
  color: var(--text);
}
.webhook-kpi-pill.is-danger strong {
  color: var(--danger);
}
.webhook-kpi-pill.is-warning strong {
  color: var(--warning);
}
.webhook-kpi-pill.is-success strong {
  color: var(--success);
}
.webhook-drawer__filters {
  display: flex;
  align-items: center;
  gap: 10px;
  flex-wrap: wrap;
}
.webhook-drawer__client-select {
  width: 250px;
  max-width: 100%;
}
.webhook-drawer__table-wrap {
  width: 100%;
  min-width: 0;
  max-width: 100%;
  overflow-x: auto;
  -webkit-overflow-scrolling: touch;
}
.webhook-drawer__table {
  min-width: 720px;
}
.webhook-cell-main {
  display: flex;
  flex-direction: column;
  gap: 2px;
}
.webhook-delivery-code {
  font-size: 12px;
  color: var(--text);
}
.webhook-cell-sub {
  font-size: 12px;
  color: var(--text-secondary);
}
.is-error-text {
  color: var(--danger);
  word-break: break-word;
}
.webhook-drawer__pagination {
  display: flex;
  align-items: center;
  justify-content: space-between;
  gap: 10px;
  padding-top: 4px;
  flex-wrap: nowrap;
}
.webhook-drawer__total {
  font-size: 12px;
  color: var(--text-secondary);
  white-space: nowrap;
}
.webhook-drawer__total.is-loading {
  opacity: 0.72;
}
:global(html body .el-drawer.pool-webhook-drawer::before) { z-index: 1 !important; pointer-events: none !important; }
:global(html body .el-drawer.pool-webhook-drawer .el-drawer__header) {
  position: relative; z-index: 4; isolation: isolate; margin-bottom: 0;
  background: transparent !important; border-bottom: 1px solid var(--border);
}
:global(html body .el-drawer.pool-webhook-drawer .el-drawer__body) {
  position: relative; z-index: 4; isolation: isolate; background: transparent !important;
}
</style>
