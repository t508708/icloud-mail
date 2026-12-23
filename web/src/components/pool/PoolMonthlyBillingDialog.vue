<template>
  <el-dialog
    :model-value="modelValue"
    :title="t('poolSec.billingDialog.title')"
    width="min(840px, calc(100vw - 24px))"
    class="pool-billing-dialog lg-dialog-surface lg-tier-3 lg-crystal-panel"
    destroy-on-close
    append-to-body
    @update:model-value="$emit('update:modelValue', $event)"
  >
    <div class="billing-shell lg-tabular lg-tabular-nums">
      <div class="billing-toolbar">
        <div class="billing-periods lg-crystal-pill" role="tablist" :aria-label="t('poolSec.billingDialog.periodTabsAria')">
          <button
            v-for="opt in periodOptions"
            :key="opt.value"
            type="button"
            role="tab"
            class="billing-period-btn"
            :class="{ 'is-active': selectedPeriod === opt.value }"
            :aria-selected="selectedPeriod === opt.value ? 'true' : 'false'"
            @click="switchPeriod(opt.value)"
          >
            {{ opt.label }}
          </button>
        </div>

        <div class="billing-toolbar__actions">
          <el-button
            size="small"
            :icon="Refresh"
            :loading="loading"
            :disabled="!canGlobalView"
            @click="loadReport()"
          >
            {{ t("poolSec.billingDialog.refreshBtn") }}
          </el-button>
          <el-button
            size="small"
            type="primary"
            :icon="Download"
            :loading="downloading"
            :disabled="!canGlobalView || (loading && !report)"
            @click="handleDownloadCsv"
          >
            {{ t("poolSec.billingDialog.downloadCsvBtn") }}
          </el-button>
        </div>
      </div>

      <RequestAlert v-if="error" :error="error" closable @close="error = null" />

      <div v-if="!canGlobalView" class="billing-empty lg-crystal-subrow">
        {{ t("poolSec.billingDialog.rbacEmpty") }}
      </div>

      <div v-else-if="loading && !report" class="billing-loading">
        <el-skeleton :rows="5" animated role="status" :aria-label="t('poolSec.billingDialog.loadingAria')" />
      </div>

      <template v-else-if="report">
        <section class="billing-kpis" :aria-label="t('poolSec.billingDialog.kpisAria')">
          <article class="billing-kpi lg-crystal-subrow">
            <span class="billing-kpi__label">{{ t("poolSec.billingDialog.kpiClients") }}</span>
            <strong class="billing-kpi__value">{{ formatNumber(report.summary.activeClients) }} / {{ formatNumber(report.summary.totalClients) }}</strong>
            <small class="billing-kpi__sub">{{ t("poolSec.billingDialog.kpiClientsSub") }}</small>
          </article>

          <article class="billing-kpi lg-crystal-subrow">
            <span class="billing-kpi__label">{{ t("poolSec.billingDialog.kpiTotalCalls") }}</span>
            <strong class="billing-kpi__value">{{ formatNumber(report.summary.totalCalls) }}</strong>
            <small class="billing-kpi__sub">
              {{
                t("poolSec.billingDialog.kpiTotalCallsSub", {
                  claims: formatNumber(report.summary.totalClaims),
                  commits: formatNumber(report.summary.totalCommits),
                })
              }}
            </small>
          </article>

          <article class="billing-kpi lg-crystal-subrow">
            <span class="billing-kpi__label">{{ t("poolSec.billingDialog.kpiPeakLeases") }}</span>
            <strong class="billing-kpi__value">{{ formatNumber(report.summary.peakActiveLeases) }}</strong>
            <small class="billing-kpi__sub">
              {{
                report.summary.totalCurrentOccupiedAliases > 0
                  ? t("poolSec.billingDialog.kpiPeakCurrentSub", {
                      occupied: formatNumber(report.summary.totalCurrentOccupiedAliases),
                    })
                  : t("poolSec.billingDialog.kpiPeakLeasesSub")
              }}
            </small>
          </article>

          <article class="billing-kpi lg-crystal-subrow">
            <span class="billing-kpi__label">{{ t("poolSec.billingDialog.kpiWebhookFailRate") }}</span>
            <strong
              class="billing-kpi__value"
              :class="{
                'is-warn':
                  report.summary.totalWebhookDeliveries > 0 &&
                  report.summary.overallWebhookFailureRatePct >= 5,
                'is-quiet': report.summary.totalWebhookDeliveries === 0,
              }"
            >
              {{
                report.summary.totalWebhookDeliveries > 0
                  ? report.summary.overallWebhookFailureRateText
                  : t("poolSec.billingDialog.webhookOff")
              }}
            </strong>
            <small v-if="report.summary.totalWebhookDeliveries > 0" class="billing-kpi__sub">
              {{
                t("poolSec.billingDialog.kpiWebhookSub", {
                  failed: formatNumber(report.summary.totalWebhookFailed),
                  total: formatNumber(report.summary.totalWebhookDeliveries),
                })
              }}
            </small>
          </article>
        </section>

        <div v-if="report.items.length === 0" class="billing-empty lg-crystal-subrow">
          {{ t("poolSec.billingDialog.emptyPeriod", { period: activePeriodLabel }) }}
        </div>

        <div v-else class="billing-table-wrap" role="region" :aria-label="t('poolSec.billingDialog.tableRegionAria')">
          <table class="billing-table">
            <thead>
              <tr>
                <th scope="col">{{ t("poolSec.billingDialog.colProject") }}</th>
                <th scope="col" class="is-num">{{ t("poolSec.billingDialog.colCalls") }}</th>
                <th scope="col" class="is-num">{{ t("poolSec.billingDialog.colPeakLeases") }}</th>
                <th scope="col" class="is-num">{{ t("poolSec.billingDialog.colWebhookFail") }}</th>
                <th scope="col">{{ t("poolSec.billingDialog.colShare") }}</th>
              </tr>
            </thead>
            <tbody>
              <tr v-for="row in report.items" :key="`${row.clientId}-${row.project}`" class="billing-row">
                <td>
                  <div class="billing-client">
                    <div class="billing-client__main">
                      <strong>{{ row.project }}</strong>
                      <span class="billing-status-tag" :class="row.enabled ? 'is-ok' : 'is-muted'">
                        {{ row.enabled ? t("poolSec.billingDialog.statusEnabled") : t("poolSec.billingDialog.statusDisabled") }}
                      </span>
                    </div>
                    <small>
                      {{
                        t("poolSec.billingDialog.clientSub", {
                          id: row.clientId,
                          claims: formatNumber(row.claimCount),
                          commits: formatNumber(row.commitCount),
                        })
                      }}
                    </small>
                  </div>
                </td>
                <td class="is-num">
                  <strong>{{ formatNumber(row.totalCalls) }}</strong>
                </td>
                <td class="is-num">
                  <strong>{{ formatNumber(row.peakActiveLeases) }}</strong>
                  <small v-if="row.currentOccupiedAliases > 0" class="billing-cell-sub">
                    {{ t("poolSec.billingDialog.currentOccupiedSub", { count: formatNumber(row.currentOccupiedAliases) }) }}
                  </small>
                  <small v-if="row.activeLeases > 0" class="billing-cell-sub">
                    {{ t("poolSec.billingDialog.activeNowSub", { active: formatNumber(row.activeLeases) }) }}
                  </small>
                </td>
                <td class="is-num">
                  <strong
                    :class="{
                      'is-warn': row.webhookDeliveries > 0 && row.webhookFailureRatePct >= 5,
                      'is-quiet': row.webhookDeliveries === 0,
                    }"
                  >
                    {{ row.webhookDeliveries > 0 ? row.webhookFailureRateText : t("poolSec.billingDialog.webhookOff") }}
                  </strong>
                  <small v-if="row.webhookDeliveries > 0" class="billing-cell-sub">
                    {{ `${formatNumber(row.webhookFailed)} / ${formatNumber(row.webhookDeliveries)}` }}
                  </small>
                </td>
                <td>
                  <div class="billing-share">
                    <div class="billing-share__bar" aria-hidden="true">
                      <div
                        class="billing-share__fill"
                        :style="{ width: `${Math.min(100, Math.max(0, row.resourceSharePct))}%` }"
                      />
                    </div>
                    <span class="billing-share__pct">{{ row.resourceShareText }}</span>
                  </div>
                </td>
              </tr>
            </tbody>
          </table>
        </div>

        <p class="billing-footnote">
          {{ t("poolSec.billingDialog.footnotePrefix") }}<code>=</code>, <code>+</code>, <code>-</code>, <code>@</code>{{ t("poolSec.billingDialog.footnoteSuffix") }}
          <template v-if="report.windowStart && report.windowEnd">
            · {{
              t("poolSec.billingDialog.windowLabel", {
                start: formatTime(report.windowStart),
                end: formatTime(report.windowEnd),
              })
            }}
          </template>
        </p>
      </template>
    </div>

    <template #footer>
      <el-button @click="$emit('update:modelValue', false)">{{ t("poolSec.billingDialog.closeBtn") }}</el-button>
    </template>
  </el-dialog>
</template>

<script setup>
import { Download, Refresh } from "@element-plus/icons-vue";
import { ElMessage } from "element-plus";
import { computed, onBeforeUnmount, ref, watch } from "vue";

import {
  downloadCommercialReportCsv,
  getPoolCommercialReport,
  normalizeCommercialPeriod,
} from "../../api/admin.js";
import { useI18n } from "../../i18n/index.js";
import { useAuth } from "../../stores/auth.js";
import { createLatestRequestGate } from "../../utils/asyncState.js";
import { formatNumber, formatTime } from "../../utils/format.js";
import RequestAlert from "../RequestAlert.vue";

const props = defineProps({
  modelValue: { type: Boolean, default: false },
  initialPeriod: { type: String, default: "month" },
});
const emit = defineEmits(["update:modelValue", "period-change"]);
const { t } = useI18n();

const periodOptions = computed(() => [
  { value: "7d", label: t("poolSec.billingDialog.period7d") },
  { value: "30d", label: t("poolSec.billingDialog.period30d") },
  { value: "month", label: t("poolSec.billingDialog.periodMonth") },
]);

const auth = useAuth();
const canGlobalView = computed(() => auth.can("view") && auth.canAccount(0, "view"));
const selectedPeriod = ref(normalizeCommercialPeriod(props.initialPeriod));
const loading = ref(false);
const downloading = ref(false);
const error = ref(null);
const report = ref(null);

const loadGate = createLatestRequestGate();
let alive = true;
let reportAbortCtrl = null;

const activePeriodLabel = computed(
  () => periodOptions.value.find((item) => item.value === selectedPeriod.value)?.label || selectedPeriod.value,
);

function switchPeriod(nextPeriod) {
  const normalized = normalizeCommercialPeriod(nextPeriod);
  if (normalized === selectedPeriod.value && report.value) return;
  selectedPeriod.value = normalized;
  emit("period-change", normalized);
  void loadReport();
}

async function loadReport() {
  if (!canGlobalView.value) return null;
  if (!props.modelValue || !alive) return null;
  const targetPeriod = selectedPeriod.value;
  reportAbortCtrl?.abort();
  const ctrl = new AbortController();
  reportAbortCtrl = ctrl;
  const ticket = loadGate.begin(targetPeriod);
  loading.value = true;
  error.value = null;
  try {
    const data = await getPoolCommercialReport(
      { period: targetPeriod },
      { signal: ctrl.signal },
    );
    if (!alive || ctrl.signal.aborted || !loadGate.isCurrent(ticket, selectedPeriod.value)) {
      return null;
    }
    report.value = data;
    return data;
  } catch (err) {
    if (
      !alive ||
      ctrl.signal.aborted ||
      err?.name === "AbortError" ||
      !loadGate.isCurrent(ticket, selectedPeriod.value)
    ) {
      return null;
    }
    error.value = err;
    return null;
  } finally {
    if (alive && reportAbortCtrl === ctrl) {
      loading.value = false;
      reportAbortCtrl = null;
    }
  }
}

async function handleDownloadCsv() {
  if (!canGlobalView.value) return;
  if (downloading.value || !alive) return;
  downloading.value = true;
  error.value = null;
  try {
    const current =
      report.value && report.value.period === selectedPeriod.value
        ? report.value
        : await loadReport();
    if (!alive || !current) return;
    const { filename } = downloadCommercialReportCsv(current, {
      period: selectedPeriod.value,
    });
    ElMessage.success(t("poolSec.billingDialog.exportedMsg", { filename }));
  } catch (err) {
    if (alive && err?.name !== "AbortError") {
      error.value = err;
    }
  } finally {
    if (alive) {
      downloading.value = false;
    }
  }
}

watch(
  () => props.modelValue,
  (open) => {
    if (open && canGlobalView.value) {
      selectedPeriod.value = normalizeCommercialPeriod(props.initialPeriod || selectedPeriod.value);
      void loadReport();
    } else {
      reportAbortCtrl?.abort();
    }
  },
  { immediate: true },
);

onBeforeUnmount(() => {
  alive = false;
  reportAbortCtrl?.abort();
  loadGate.deactivate();
});
</script>

<style scoped>
.billing-shell {
  display: flex;
  flex-direction: column;
  gap: 14px;
  font-variant-numeric: tabular-nums lining-nums;
}

.billing-toolbar {
  display: flex;
  align-items: center;
  justify-content: space-between;
  flex-wrap: wrap;
  gap: 10px;
}

.billing-periods {
  display: inline-flex;
  align-items: center;
  gap: 6px;
  padding: 4px;
  border-radius: var(--lg-radius-pill, 999px);
}

.billing-period-btn {
  padding: 5px 12px;
  border: none;
  border-radius: var(--lg-radius-pill, 999px);
  background: transparent;
  color: var(--text-secondary);
  font-size: 12px;
  font-weight: 500;
  cursor: pointer;
}

.billing-period-btn.is-active {
  background: var(--primary);
  color: var(--el-color-white);
  font-weight: 600;
}

.billing-toolbar__actions {
  display: flex;
  align-items: center;
  gap: 8px;
}

.billing-kpis {
  display: grid;
  grid-template-columns: repeat(auto-fit, minmax(165px, 1fr));
  gap: 10px;
}

.billing-kpi {
  display: flex;
  flex-direction: column;
  gap: 3px;
  padding: 10px 12px;
  border-radius: 12px;
}

.billing-kpi__label {
  font-size: 12px;
  color: var(--text-secondary);
}

.billing-kpi__value {
  font-size: 18px;
  font-weight: 700;
  color: var(--text-primary);
}

.billing-kpi__value.is-warn,
.is-warn {
  color: var(--el-color-danger);
}
.billing-kpi__value.is-quiet,
.is-quiet {
  color: var(--text-secondary);
  font-weight: 500;
}

.billing-kpi__sub {
  font-size: 11px;
  color: var(--text-secondary);
}

.billing-table-wrap {
  overflow-x: auto;
  border: 1px solid var(--lg-row-border, var(--border));
  border-radius: 12px;
}

.billing-table {
  width: 100%;
  border-collapse: collapse;
  font-size: 13px;
}

.billing-table th,
.billing-table td {
  padding: 10px 12px;
  border-bottom: 1px solid var(--lg-row-border, var(--border));
  text-align: left;
  vertical-align: middle;
}

.billing-table th {
  font-size: 12px;
  font-weight: 600;
  color: var(--text-secondary);
  background: var(--surface-subtle);
  white-space: nowrap;
}

.billing-table .is-num {
  text-align: right;
  white-space: nowrap;
}

.billing-row:last-child td {
  border-bottom: none;
}

.billing-client {
  display: flex;
  flex-direction: column;
  gap: 2px;
}

.billing-client__main {
  display: flex;
  align-items: center;
  gap: 6px;
}

.billing-client small,
.billing-cell-sub {
  display: block;
  font-size: 11px;
  color: var(--text-secondary);
}

.billing-status-tag {
  padding: 1px 7px;
  border-radius: 999px;
  font-size: 11px;
  border: 1px solid transparent;
}

.billing-status-tag.is-ok {
  color: var(--el-color-success);
  background: var(--el-color-success-light-9);
}

.billing-status-tag.is-muted {
  color: var(--text-secondary);
  background: var(--surface-subtle);
}

.billing-share {
  display: flex;
  align-items: center;
  gap: 8px;
  min-width: 120px;
}

.billing-share__bar {
  flex: 1;
  height: 7px;
  border-radius: 999px;
  background: var(--border);
  overflow: hidden;
}

.billing-share__fill {
  height: 100%;
  border-radius: 999px;
  background: var(--primary);
}

.billing-share__pct {
  min-width: 44px;
  text-align: right;
  font-size: 12px;
  font-weight: 600;
}

.billing-empty {
  padding: 28px 16px;
  text-align: center;
  color: var(--text-secondary);
  border: 1px dashed var(--border);
  border-radius: 12px;
}

.billing-footnote {
  margin: 0;
  font-size: 12px;
  color: var(--text-secondary);
}
</style>
