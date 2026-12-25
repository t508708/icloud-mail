<template>
  <div
    v-if="canGlobalView"
    v-liquid-specular
    class="pool-commercial-bar lg-control-bar lg-crystal-bar lg-conic-rim lg-motion-enter lg-tabular lg-tabular-nums"
    role="region"
    :aria-label="tt('邮箱池库存与推送概览', 'Pool inventory and webhook overview')"
  >
    <div
      class="pool-commercial-bar__sla"
      role="group"
      :aria-label="tt('当前活跃在库库存指标', 'Current active in-pool inventory metrics')"
      :aria-busy="slaInitialLoading ? 'true' : undefined"
    >
      <span class="pool-bar-scope pool-bar-scope--badge">{{ tt("活跃在库", "In Pool") }}</span>
      <span class="pool-sla-pill lg-crystal-subrow" :class="{ 'is-skeleton': slaInitialLoading }">
        <span class="pool-sla-pill__label">{{ tt("可分配", "Available") }}</span>
        <strong class="pool-sla-pill__value">{{ slaInitialLoading ? tt("加载中…", "Loading…") : formatPoolCount(inPoolAvailable) }}</strong>
      </span>
      <span class="pool-sla-dot" aria-hidden="true">·</span>
      <span
        class="pool-sla-pill lg-crystal-subrow"
        :class="{ 'is-skeleton': slaInitialLoading }"
        :title="occupiedPillTitle || undefined"
      >
        <span class="pool-sla-pill__label">{{ tt("已分配", "Claimed") }}</span>
        <strong class="pool-sla-pill__value">{{ slaInitialLoading ? tt("加载中…", "Loading…") : formatPoolCount(inPoolOccupied) }}</strong>
        <small v-if="!slaInitialLoading && occupiedBreakdownSubText" class="pool-sla-pill__sub">
          ({{ occupiedBreakdownSubText }})
        </small>
      </span>
      <template v-if="!slaInitialLoading && inPoolPaused !== null && inPoolPaused > 0">
        <span class="pool-sla-dot" aria-hidden="true">·</span>
        <span
          class="pool-sla-pill lg-crystal-subrow"
          :title="tt('仅在邮箱池暂停新分配，Apple 别名仍正常收信', 'Paused for new pool assignments only; Apple aliases remain active')"
        >
          <span class="pool-sla-pill__label">{{ tt("池内停派", "Paused") }}</span>
          <strong class="pool-sla-pill__value">{{ formatPoolCount(inPoolPaused) }}</strong>
        </span>
      </template>
      <template v-if="!slaInitialLoading && suspendedAliases !== null && suspendedAliases > 0">
        <span class="pool-sla-dot" aria-hidden="true">·</span>
        <span
          class="pool-sla-pill pool-sla-pill--warn lg-crystal-subrow"
          :title="tt('所属主号已停用，重新启用主号后自动恢复入池', 'Parent account is disabled; mailboxes return to the pool automatically once re-enabled')"
        >
          <span class="pool-sla-pill__label">{{ tt("主号停用冻结", "Account Paused") }}</span>
          <strong class="pool-sla-pill__value">{{ formatPoolCount(suspendedAliases) }}</strong>
        </span>
      </template>
      <template v-if="slaInitialLoading || inPoolTotal !== null">
        <span class="pool-sla-dot" aria-hidden="true">·</span>
        <span
          class="pool-sla-pill lg-crystal-subrow"
          :class="{ 'is-skeleton': slaInitialLoading }"
          :title="tt('活跃在库总计 = 可分配 + 已分配 + 池内停派', 'Active in-pool total = Available + Claimed + Paused')"
        >
          <span class="pool-sla-pill__label">{{ tt("活跃总计", "Active Total") }}</span>
          <strong class="pool-sla-pill__value">{{ slaInitialLoading ? "—" : formatPoolCount(inPoolTotal) }}</strong>
        </span>
      </template>
    </div>

    <span class="pool-commercial-bar__divider" aria-hidden="true" />

    <div
      class="pool-commercial-bar__sla"
      role="group"
      :aria-label="tt('动态与用量指标', 'Live activity and usage metrics')"
    >
      <span class="pool-bar-scope pool-bar-scope--badge">{{ tt("动态与用量", "Live Activity") }}</span>
      <template v-if="slaInitialLoading || claims24h !== null">
        <span
          class="pool-sla-pill lg-crystal-subrow"
          :class="{ 'is-skeleton': slaInitialLoading }"
          :title="claimsPillTitle"
        >
          <span class="pool-sla-pill__label">{{ tt("近24h领号", "24h Claims") }}</span>
          <strong class="pool-sla-pill__value">{{ slaInitialLoading ? "—" : formatPoolCount(claims24h) }}</strong>
          <small v-if="!slaInitialLoading && claimsWindowSubText" class="pool-sla-pill__sub">
            ({{ claimsWindowSubText }})
          </small>
        </span>
        <span class="pool-sla-dot" aria-hidden="true">·</span>
      </template>
      <template v-if="slaInitialLoading || otp24h !== null">
        <span
          class="pool-sla-pill lg-crystal-subrow"
          :class="{ 'is-skeleton': slaInitialLoading }"
          :title="otpPillTitle"
        >
          <span class="pool-sla-pill__label">{{ tt("近24h出码", "24h OTP") }}</span>
          <strong class="pool-sla-pill__value">{{ slaInitialLoading ? "—" : formatPoolCount(otp24h) }}</strong>
        </span>
        <span class="pool-sla-dot" aria-hidden="true">·</span>
      </template>
      <template v-if="!slaInitialLoading && allTimeLeaseRecords !== null">
        <span
          class="pool-sla-pill pool-sla-pill--historical lg-crystal-subrow"
          :title="tt('全量历史领号流水，包含已删主号与已释放记录，不等同于当前在库数', 'Full lease history including deleted accounts and released records; not equal to current in-pool inventory')"
        >
          <span class="pool-sla-pill__label">{{ tt("历史租约", "All-Time Leases") }}</span>
          <strong class="pool-sla-pill__value">{{ formatPoolCount(allTimeLeaseRecords) }}</strong>
          <small class="pool-sla-pill__sub">{{ tt("含已删历史", "incl. archived") }}</small>
        </span>
        <span class="pool-sla-dot" aria-hidden="true">·</span>
      </template>
      <span
        v-if="slaInitialLoading"
        class="pool-sla-pill lg-crystal-subrow is-skeleton"
      >
        <span class="pool-sla-pill__label">{{ tt("推送", "Webhook") }}</span>
        <strong class="pool-sla-pill__value">{{ tt("加载中…", "Loading…") }}</strong>
      </span>
      <template v-else-if="webhookDeliveries24h > 0">
        <span
          class="pool-sla-pill lg-crystal-subrow"
          :title="tt('近 24 小时 Webhook 推送次数', 'Webhook deliveries in last 24h')"
        >
          <span class="pool-sla-pill__label">{{ tt("24h推送", "24h Push") }}</span>
          <strong class="pool-sla-pill__value">{{ formatPoolCount(webhookDeliveries24h) }}</strong>
        </span>
        <span class="pool-sla-dot" aria-hidden="true">·</span>
        <span class="pool-sla-pill lg-crystal-subrow">
          <span class="pool-sla-pill__label">{{ tt("成功率", "Success") }}</span>
          <strong class="pool-sla-pill__value">{{ webhookSuccessPresentation.valueText }}</strong>
          <small v-if="webhookSuccessPresentation.subText" class="pool-sla-pill__sub">
            ({{ webhookSuccessPresentation.subText }})
          </small>
        </span>
      </template>
      <span
        v-else-if="webhookEnabledClients > 0"
        class="pool-sla-pill lg-crystal-subrow"
        :title="tt('已有项目启用 Webhook，近 24 小时暂无投递', 'Webhook enabled on active projects; no deliveries in last 24h')"
      >
        <span class="pool-sla-pill__label">{{ tt("24h推送", "24h Push") }}</span>
        <strong class="pool-sla-pill__value">0</strong>
      </span>
      <span
        v-else
        class="pool-sla-pill pool-sla-pill--quiet lg-crystal-subrow"
        :title="tt('当前所有项目使用轮询取码；为项目开启 Webhook 后将自动统计 24h 投递成功率', 'All projects currently poll for OTPs; 24h delivery success rate appears once a project enables Webhook')"
      >
        <span class="pool-sla-pill__label">{{ tt("推送", "Webhook") }}</span>
        <span class="pool-sla-dot" aria-hidden="true">·</span>
        <strong class="pool-sla-pill__value">{{ tt("未启用", "Off") }}</strong>
      </span>
    </div>

    <span class="pool-commercial-bar__divider" aria-hidden="true" />

    <div class="pool-commercial-bar__actions">
      <span class="pool-bar-scope" :title="tt('切换账单统计周期', 'Switch billing summary range')">{{ tt("周期", "Range") }}</span>
      <el-radio-group :model-value="days" size="small" :aria-label="tt('账单统计周期', 'Billing range')" @update:model-value="onDaysChange">
        <el-radio-button :value="7">{{ tt("7天", "7d") }}</el-radio-button>
        <el-radio-button :value="30">{{ tt("30天", "30d") }}</el-radio-button>
      </el-radio-group>
      <el-button
        size="small"
        type="primary"
        plain
        class="lg-motion-press"
        :aria-label="tt('导出 CSV 对账单', 'Export CSV billing statement')"
        :title="tt('导出 CSV 对账单', 'Export CSV billing statement')"
        :icon="Download"
        :loading="exporting"
        @click="handleExportCsv"
      >
        {{ tt("导出对账单", "Export CSV") }}
      </el-button>
      <el-button
        size="small"
        type="primary"
        class="lg-motion-press"
        :aria-label="tt('月度报表', 'Monthly report')"
        :icon="DataAnalysis"
        @click="billingDialogOpen = true"
      >
        {{ tt("月报", "Monthly") }}
      </el-button>
    </div>

    <PoolMonthlyBillingDialog
      v-model="billingDialogOpen"
      initial-period="month"
    />
  </div>
</template>

<script setup>
import { computed, onBeforeUnmount, onMounted, ref } from "vue";
import { ElMessage } from "element-plus";
import { DataAnalysis, Download } from "@element-plus/icons-vue";
import { downloadPoolUsageSummaryCsv } from "../api/pool.js";
import { vLiquidSpecular } from "../composables/useLiquidMotion.js";
import { useI18n } from "../i18n/index.js";
import { useAuth } from "../stores/auth.js";
import { formatNumber } from "../utils/format.js";
import { buildAppPublicPath } from "../utils/runtimePath.js";
import PoolMonthlyBillingDialog from "./pool/PoolMonthlyBillingDialog.vue";

const _i18n = useI18n();
const t = _i18n.t;
const tt =
  typeof _i18n.tt === "function"
    ? _i18n.tt
    : (zh, en) => (_i18n.isEnglish?.value ? en : zh);

const props = defineProps({
  days: { type: Number, default: 7 },
  autoLoad: { type: Boolean, default: true },
  enrolledTotal: { type: Number, default: null },
});
const emit = defineEmits(["update:days", "change", "error"]);

const auth = useAuth();
const canGlobalView = computed(() => auth.canAccount(0, "view"));
const exporting = ref(false);
const billingDialogOpen = ref(false);
const slaSnapshot = ref(null);
const slaLoadedOnce = ref(false);
const slaLoading = ref(true);
let alive = true;
let exportAbortCtrl = null;
let slaAbortCtrl = null;

const slaInitialLoading = computed(
  () => !slaLoadedOnce.value && (slaLoading.value || slaSnapshot.value === null),
);

function toNonNegInt(raw) {
  if (raw === null || raw === undefined || raw === "") return null;
  const num = Number(raw);
  return Number.isFinite(num) && num >= 0 ? Math.trunc(num) : null;
}

function formatPoolCount(raw) {
  const num = toNonNegInt(raw);
  return num !== null ? formatNumber(num) : "—";
}

function formatWebhookRate24h(sla) {
  const rawDeliveries = sla?.webhook_deliveries_24h ?? sla?.webhookDeliveries24h;
  const deliveries =
    rawDeliveries === null || rawDeliveries === undefined || rawDeliveries === ""
      ? NaN
      : Number(rawDeliveries);
  const noData = tt("暂无", "None");
  if (!Number.isFinite(deliveries) || deliveries <= 0) {
    return { valueText: "—", subText: noData };
  }
  const rawRate = sla?.webhook_success_rate_24h ?? sla?.webhookSuccessRate24h;
  const rate =
    rawRate === null || rawRate === undefined || rawRate === "" ? NaN : Number(rawRate);
  if (!Number.isFinite(rate)) {
    return { valueText: "—", subText: noData };
  }
  return { valueText: `${rate.toFixed(2)}%`, subText: "" };
}

const webhookSuccessPresentation = computed(() => formatWebhookRate24h(slaSnapshot.value));

const inPoolAvailable = computed(() => {
  const s = slaSnapshot.value;
  return toNonNegInt(
    s?.available_aliases ?? s?.availableAliases ?? s?.in_pool_available ?? s?.available_count,
  );
});

const inPoolLeased = computed(() => {
  const s = slaSnapshot.value;
  return toNonNegInt(
    s?.in_pool_leased ??
      s?.leased_aliases ??
      s?.leasing_count ??
      s?.leasingCount ??
      s?.active_leases ??
      s?.activeLeases,
  );
});

const inPoolUsed = computed(() => {
  const s = slaSnapshot.value;
  return toNonNegInt(
    s?.in_pool_used ?? s?.used_aliases,
  );
});

const inPoolOccupied = computed(() => {
  const s = slaSnapshot.value;
  const direct = toNonNegInt(
    s?.in_pool_claimed ??
      s?.inPoolClaimed ??
      s?.claimed_aliases ??
      s?.claimed_count ??
      s?.occupied_aliases ??
      s?.occupiedAliases ??
      s?.in_pool_occupied ??
      s?.occupied_count,
  );
  if (direct !== null) return direct;
  if (inPoolUsed.value !== null || inPoolLeased.value !== null) {
    if (inPoolUsed.value !== null) {
      return inPoolUsed.value + (inPoolLeased.value ?? 0);
    }
    const totalFromSla = toNonNegInt(
      s?.enrolled_aliases ??
        s?.enrolledAliases ??
        s?.in_pool_total ??
        s?.pool_total ??
        props.enrolledTotal,
    );
    if (totalFromSla !== null && inPoolAvailable.value !== null) {
      const paused = toNonNegInt(s?.paused_aliases ?? s?.pausedAliases ?? s?.in_pool_paused) ?? 0;
      return Math.max(0, totalFromSla - inPoolAvailable.value - paused);
    }
    const poolUsedFallback = toNonNegInt(s?.pool_used_aliases ?? s?.poolUsedAliases);
    if (poolUsedFallback !== null) return poolUsedFallback;
    return inPoolLeased.value;
  }
  const poolUsedFallback = toNonNegInt(s?.pool_used_aliases ?? s?.poolUsedAliases);
  if (poolUsedFallback !== null) return poolUsedFallback;
  return null;
});

const rawSlaPaused = computed(() => {
  const s = slaSnapshot.value;
  return toNonNegInt(
    s?.paused_aliases ??
      s?.pausedAliases ??
      s?.in_pool_paused ??
      s?.paused_count ??
      s?.disabled_aliases ??
      s?.inactive_aliases,
  );
});

const suspendedAliases = computed(() => {
  const s = slaSnapshot.value;
  return toNonNegInt(s?.suspended_aliases ?? s?.suspendedAliases);
});

const claims24h = computed(() => {
  const s = slaSnapshot.value;
  return toNonNegInt(s?.claims_24h ?? s?.claims24h);
});

const claims7d = computed(() => {
  const s = slaSnapshot.value;
  return toNonNegInt(s?.claims_7d ?? s?.claims7d);
});

const claims30d = computed(() => {
  const s = slaSnapshot.value;
  return toNonNegInt(s?.claims_30d ?? s?.claims30d);
});

const messages24h = computed(() => {
  const s = slaSnapshot.value;
  return toNonNegInt(s?.messages_24h ?? s?.messages24h);
});

const otp24h = computed(() => {
  const s = slaSnapshot.value;
  return toNonNegInt(s?.otp_24h ?? s?.otp24h);
});

const webhookDeliveries24h = computed(() => {
  const s = slaSnapshot.value;
  return toNonNegInt(s?.webhook_deliveries_24h ?? s?.webhookDeliveries24h) ?? 0;
});

const webhookEnabledClients = computed(() => {
  const s = slaSnapshot.value;
  return toNonNegInt(s?.webhook_enabled_clients ?? s?.webhookEnabledClients) ?? 0;
});

const claimsWindowSubText = computed(() => {
  if (props.days === 30) {
    return claims30d.value !== null
      ? tt("30天 {n}", "30d {n}", { n: formatPoolCount(claims30d.value) })
      : "";
  }
  return claims7d.value !== null
    ? tt("7天 {n}", "7d {n}", { n: formatPoolCount(claims7d.value) })
    : "";
});

const claimsPillTitle = computed(() => {
  const c24 = formatPoolCount(claims24h.value ?? 0);
  const c7 = claims7d.value !== null ? formatPoolCount(claims7d.value) : "—";
  const c30 = claims30d.value !== null ? formatPoolCount(claims30d.value) : "—";
  return tt(
    "领号动态：近24h {c24} · 近7天 {c7} · 近30天 {c30}",
    "Claim activity: 24h {c24} · 7d {c7} · 30d {c30}",
    { c24, c7, c30 },
  );
});

const otpPillTitle = computed(() => {
  if (messages24h.value !== null) {
    return tt("近24h收信 {n} 封", "{n} messages in 24h", {
      n: formatPoolCount(messages24h.value),
    });
  }
  return tt("近24h提取验证码数", "OTP codes extracted in 24h");
});

const inPoolTotal = computed(() => {
  const s = slaSnapshot.value;
  const direct = toNonNegInt(
    s?.enrolled_aliases ??
      s?.enrolledAliases ??
      s?.in_pool_total ??
      s?.pool_total ??
      s?.total_enrolled ??
      s?.member_total,
  );
  if (direct !== null) return direct;
  const fromProp = toNonNegInt(props.enrolledTotal);
  if (fromProp !== null) return fromProp;
  if (inPoolAvailable.value !== null && inPoolOccupied.value !== null && rawSlaPaused.value !== null) {
    return inPoolAvailable.value + inPoolOccupied.value + rawSlaPaused.value;
  }
  return null;
});

const inPoolPaused = computed(() => {
  if (rawSlaPaused.value !== null) return rawSlaPaused.value;
  if (
    inPoolTotal.value !== null &&
    inPoolAvailable.value !== null &&
    inPoolOccupied.value !== null &&
    inPoolTotal.value >= inPoolAvailable.value + inPoolOccupied.value
  ) {
    return inPoolTotal.value - inPoolAvailable.value - inPoolOccupied.value;
  }
  return null;
});

const allTimeLeaseRecords = computed(() => {
  const s = slaSnapshot.value;
  return toNonNegInt(
    s?.total_lease_records ?? s?.totalLeaseRecords ?? s?.all_time_leases ?? s?.historical_leases,
  );
});

const occupiedBreakdownSubText = computed(() => {
  if (inPoolLeased.value !== null && inPoolLeased.value > 0) {
    return tt("含租用中 {n}", "incl. {n} leasing", { n: formatPoolCount(inPoolLeased.value) });
  }
  return "";
});

const occupiedPillTitle = computed(() => {
  if (inPoolOccupied.value === null) return "";
  const leased = formatPoolCount(inPoolLeased.value ?? 0);
  const used = formatPoolCount(inPoolUsed.value ?? 0);
  return tt(
    "当前活跃在库已分配：已领用 {used} + 租用中 {leased}",
    "Active in-pool claimed: {used} claimed + {leased} leasing",
    { used, leased },
  );
});

async function refreshSla() {
  if (!alive || !canGlobalView.value || typeof globalThis.fetch !== "function") {
    return null;
  }
  slaAbortCtrl?.abort();
  const ctrl = new AbortController();
  slaAbortCtrl = ctrl;
  slaLoading.value = true;
  try {
    const resp = await globalThis.fetch(buildAppPublicPath("/api/v1/status"), {
      method: "GET",
      headers: { Accept: "application/json" },
      cache: "no-store",
      signal: ctrl.signal,
    });
    if (!resp.ok) return null;
    const payload = await resp.json();
    if (alive && !ctrl.signal.aborted && payload && typeof payload === "object") {
      slaSnapshot.value = payload.pool_sla || payload.data?.pool_sla || null;
      slaLoadedOnce.value = true;
    }
    return slaSnapshot.value;
  } catch {
    return null;
  } finally {
    if (alive && slaAbortCtrl === ctrl) {
      slaLoading.value = false;
      slaLoadedOnce.value = true;
    }
  }
}

defineExpose({ refreshSla });

function onDaysChange(nextDays) {
  emit("update:days", nextDays);
  emit("change", nextDays);
}

async function handleExportCsv() {
  if (!canGlobalView.value || exporting.value) return;
  const targetDays = props.days;
  exportAbortCtrl?.abort();
  const ctrl = new AbortController();
  exportAbortCtrl = ctrl;
  exporting.value = true;
  emit("error", null);
  try {
    await downloadPoolUsageSummaryCsv(targetDays, { signal: ctrl.signal });
    if (alive && !ctrl.signal.aborted) {
      ElMessage.success(t("poolSec.commercialBar.exportedToast", { days: targetDays }));
    }
  } catch (err) {
    if (alive && !ctrl.signal.aborted && err?.name !== "AbortError") {
      emit("error", err);
    }
  } finally {
    if (alive && exportAbortCtrl === ctrl) {
      exporting.value = false;
    }
  }
}

onMounted(() => {
  if (props.autoLoad && canGlobalView.value) {
    void refreshSla();
  }
});

onBeforeUnmount(() => {
  alive = false;
  exportAbortCtrl?.abort();
  slaAbortCtrl?.abort();
});
</script>

<style scoped>
.pool-commercial-bar {
  position: relative;
  top: auto;
  z-index: 2;
  display: flex;
  align-items: center;
  flex-wrap: wrap;
  gap: 8px 12px;
  padding: 8px 14px;
  margin-bottom: 10px;
  border-radius: var(--lg-radius-md, 16px);
  font-variant-numeric: tabular-nums lining-nums;
}
.pool-commercial-bar::before,
.pool-commercial-bar::after {
  pointer-events: none;
}
.pool-bar-scope--badge {
  padding: 2px 7px;
  border-radius: 999px;
  background: var(--primary-soft, var(--surface-subtle));
  color: var(--primary, var(--text-secondary));
  border: 1px solid color-mix(in srgb, var(--primary) 24%, var(--border));
}
.pool-sla-pill--historical {
  border-style: dashed;
}
.pool-sla-pill--warn {
  background: color-mix(in srgb, var(--warning) 12%, transparent);
  border-color: color-mix(in srgb, var(--warning) 34%, var(--border));
}
.pool-sla-pill--warn .pool-sla-pill__value {
  color: var(--warning);
}
.pool-sla-pill--quiet {
  opacity: 0.82;
}
.pool-commercial-bar__sla {
  display: inline-flex;
  align-items: center;
  flex-wrap: wrap;
  gap: 6px 8px;
  min-width: 0;
}
.pool-bar-scope {
  font-size: 11.5px;
  font-weight: 600;
  color: var(--text-muted, var(--text-secondary));
  letter-spacing: 0.01em;
  white-space: nowrap;
}
.pool-sla-pill {
  display: inline-flex;
  align-items: baseline;
  gap: 5px;
  padding: 3px 9px;
  border-radius: 999px;
  white-space: nowrap;
}
.pool-sla-dot {
  color: var(--text-muted, var(--text-secondary));
  font-weight: 700;
  user-select: none;
}
.pool-sla-pill.is-skeleton .pool-sla-pill__value {
  opacity: 0.68;
  animation: pool-sla-pulse 1.6s ease-in-out infinite;
}
.pool-sla-pill__label,
.pool-sla-pill__sub {
  font-size: 12px;
  color: var(--lg-text-body, var(--text-secondary));
}
.pool-sla-pill__value {
  font-size: 13px;
  font-weight: 650;
  color: var(--text-primary, inherit);
}
.pool-commercial-bar__divider {
  width: 1px;
  height: 18px;
  background: var(--lg-row-border, var(--border));
  flex-shrink: 0;
}
.pool-commercial-bar__actions {
  display: flex;
  align-items: center;
  flex-wrap: wrap;
  gap: 8px;
  margin-left: auto;
}
@media (max-width: 920px) {
  .pool-commercial-bar__divider {
    display: none;
  }
  .pool-commercial-bar__actions {
    margin-left: 0;
  }
}
@keyframes pool-sla-pulse {
  0%,
  100% {
    opacity: 0.88;
  }
  50% {
    opacity: 0.45;
  }
}
@media (prefers-reduced-motion: reduce) {
  .pool-sla-pill.is-skeleton .pool-sla-pill__value {
    animation: none;
  }
}
</style>
