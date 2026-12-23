<template>
  <section
    class="account-health-bar lg-surface lg-tier-1 lg-control-bar lg-crystal-bar lg-conic-rim lg-tabular lg-tabular-nums"
    role="region"
    :aria-label="tt('全池账号健康分级筛选与批量巡检栏', 'Account health filter and batch inspection bar')"
  >
    <div class="account-health-bar__pills" role="group" :aria-label="tt('按账号健康状态快速筛选', 'Filter by account health')">
      <button
        type="button"
        class="health-pill lg-crystal-subrow"
        :class="{ 'is-active': normalizedActiveTier === 'all' }"
        :aria-pressed="normalizedActiveTier === 'all' ? 'true' : 'false'"
        @click="selectTier('all')"
      >
        <span class="health-pill__label">{{ tt("全池可见账号", "All Accounts") }}</span>
        <strong v-if="props.summary" class="health-pill__count">{{ formatNum(summary.total) }}</strong>
        <span v-else class="health-pill__skeleton" aria-hidden="true" />
      </button>

      <button
        v-for="tier in summary.tiers"
        :key="tier.key"
        type="button"
        class="health-pill lg-crystal-subrow"
        :class="[`health-pill--${tier.tone}`, { 'is-active': normalizedActiveTier === tier.key }]"
        :aria-pressed="normalizedActiveTier === tier.key ? 'true' : 'false'"
        @click="toggleTier(tier.key)"
      >
        <span class="health-pill__dot" aria-hidden="true" />
        <span class="health-pill__label">{{ tier.label }}</span>
        <strong v-if="props.summary" class="health-pill__count">{{ formatNum(tier.count) }}</strong>
        <span v-else class="health-pill__skeleton" aria-hidden="true" />
      </button>
    </div>

    <div class="account-health-bar__actions">
      <el-button v-if="normalizedActiveTier !== 'all'" size="small" link type="primary" @click="selectTier('all')">
        {{ tt("清除健康筛选", "Clear Health Filter") }}
      </el-button>

      <el-button
        v-if="canInspectAbnormal"
        size="small"
        type="warning"
        plain
        :icon="FirstAidKit"
        :disabled="inspectableAbnormalIds.length === 0"
        @click="handleInspectAbnormal"
      >
        {{ tt("一键巡检异常账号 ({n})", "Inspect Abnormal ({n})", { n: formatNum(inspectableAbnormalIds.length) }) }}
      </el-button>
    </div>
  </section>
</template>

<script setup>
import { FirstAidKit } from "@element-plus/icons-vue";
import { ElMessage } from "element-plus";
import { computed } from "vue";

import * as i18nMod from "../../i18n/index.js";
import { useAuth } from "../../stores/auth.js";
import { openBatchCenter } from "../../stores/batchCenter.js";
import {
  normalizeAccountHealthBucket,
  normalizeAccountHealthSummary,
  resolveHealthInspectionIds,
} from "../../utils/accountPoolHealth.js";
import * as formatExt from "../../utils/format.js";

const props = defineProps({
  summary: { type: Object, default: null },
  modelValue: { type: String, default: "all" },
});

const emit = defineEmits(["update:modelValue", "change", "inspect-abnormal"]);

const auth = useAuth();

const _i18n = typeof i18nMod !== "undefined" && typeof i18nMod.useI18n === "function" ? i18nMod.useI18n() : null;
const tt = (zh, en, params = {}) => (_i18n ? _i18n.tt(zh, en, params) : zh);
const formatNum = (val) => (typeof formatExt !== "undefined" && typeof formatExt.formatNumber === "function" ? formatExt.formatNumber(val) : String(Number(val) || 0));

const normalizedActiveTier = computed(() => normalizeAccountHealthBucket(props.modelValue));
const canInspectAbnormal = computed(() => auth.canAnyAccount("manage_account"));
const summary = computed(() => normalizeAccountHealthSummary(props.summary));
const inspectableAbnormalIds = computed(() =>
  resolveHealthInspectionIds(summary.value, (id) => auth.canAccount(id, "manage_account")),
);

function selectTier(nextTier) {
  const normalized = normalizeAccountHealthBucket(nextTier);
  emit("update:modelValue", normalized);
  emit("change", normalized);
}

function toggleTier(tierKey) {
  const next = normalizedActiveTier.value === tierKey ? "all" : tierKey;
  selectTier(next);
}

function handleInspectAbnormal() {
  if (!canInspectAbnormal.value || inspectableAbnormalIds.value.length === 0) return;
  const targetIds = [...inspectableAbnormalIds.value];
  openBatchCenter({ kind: "account_doctor", accountIds: targetIds, autoHeal: false });
  emit("inspect-abnormal", targetIds);
  ElMessage.info(tt("已将 {n} 个异常/告警账号载入批量体检工作台", "Loaded {n} abnormal accounts into Batch Diagnostics", { n: targetIds.length }));
}
</script>

<style scoped>
.account-health-bar {
  display: flex;
  align-items: center;
  justify-content: space-between;
  flex-wrap: wrap;
  gap: 10px;
  padding: 16px;
  border-radius: 16px;
  font-variant-numeric: tabular-nums lining-nums;
}
.account-health-bar__pills,
.account-health-bar__actions {
  display: flex;
  align-items: center;
  flex-wrap: wrap;
  gap: 8px;
}
.health-pill__skeleton {
  display: inline-block;
  width: 18px;
  height: 14px;
  border-radius: 6px;
  background: rgba(148, 163, 184, 0.25);
  animation: health-pill-pulse 1.4s ease-in-out infinite;
}
@keyframes health-pill-pulse {
  0%, 100% { opacity: 0.85; }
  50% { opacity: 0.35; }
}
.health-pill {
  display: inline-flex;
  align-items: center;
  gap: 6px;
  padding: 5px 12px;
  border-radius: var(--lg-radius-pill, 999px);
  color: var(--lg-text-body, var(--text-secondary));
  font-size: 12px;
  line-height: 18px;
  cursor: pointer;
  transition: border-color 0.16s ease, background-color 0.16s ease, color 0.16s ease;
}
.health-pill:hover { border-color: var(--primary); color: var(--text-primary); }
.health-pill:focus-visible { outline: 3px solid var(--focus-ring); outline-offset: 2px; }
.health-pill.is-active { border-color: var(--primary); background: var(--primary-soft, rgba(37, 99, 235, 0.12)); color: var(--primary); font-weight: 600; }
.health-pill__dot { width: 7px; height: 7px; border-radius: 50%; background: currentColor; }
.health-pill--ok .health-pill__dot { background: var(--el-color-success, #16a34a); }
.health-pill--warn .health-pill__dot { background: var(--el-color-warning, #d97706); }
.health-pill--challenge .health-pill__dot { background: var(--el-color-primary, #2563eb); }
.health-pill--err .health-pill__dot { background: var(--el-color-danger, #dc2626); }
.health-pill__count { font-weight: 700; font-variant-numeric: tabular-nums lining-nums; }
</style>
