<template>
  <section v-if="meta" class="cap-filter-banner lg-surface lg-crystal-card lg-conic-rim" role="region" :aria-label="tt('能力排查筛选', 'Capability diagnostics filter')">
    <div class="cap-filter-banner__info">
      <span class="cap-filter-banner__eyebrow">{{ tt("能力定向筛选", "Capability Filter") }}</span>
      <div class="cap-filter-banner__title-row">
        <strong>{{ meta.label }}</strong>
        <span class="cap-filter-banner__sub">{{ meta.subtitle }}</span>
        <span class="cap-filter-banner__count lg-tabular tabular-nums">
          {{ tt("匹配 {n} 个账号", "{n} matched", { n: formatNum(total) }) }}
        </span>
      </div>
    </div>

    <div class="cap-filter-banner__controls">
      <div class="cap-filter-banner__pills" role="group" :aria-label="tt('切换能力状态筛选', 'Filter by capability state')">
        <button
          v-for="opt in CAPABILITY_STATE_OPTIONS"
          :key="opt.value"
          type="button"
          class="cap-filter-pill lg-crystal-subrow"
          :class="{ 'is-active': capabilityState === opt.value }"
          @click="$emit('update:capabilityState', opt.value)"
        >
          {{ opt.label }}
        </button>
      </div>

      <div class="cap-filter-banner__actions">
        <el-button v-if="singleTarget" :type="singleTarget.buttonType" size="small" @click="$emit('open-target', singleTarget.to)">
          {{ tt("直达 {acc} · {label} →", "Open {acc} · {label} →", { acc: singleAccountLabel, label: singleTarget.label }) }}
        </el-button>
        <el-button size="small" plain @click="$emit('clear')">
          {{ tt("退出能力筛选", "Clear Filter") }}
        </el-button>
      </div>
    </div>
  </section>
</template>

<script setup>
import { computed } from "vue";
import * as i18nMod from "../../i18n/index.js";
import {
  CAPABILITY_META,
  CAPABILITY_STATE_OPTIONS,
  normalizeCapabilityKey,
  resolveAccountCapabilityTarget,
} from "../../utils/capabilityNavigation.js";
import * as formatExt from "../../utils/format.js";

const _i18n = typeof i18nMod !== "undefined" && typeof i18nMod.useI18n === "function" ? i18nMod.useI18n() : null;
const tt = (zh, en, params = {}) => (_i18n ? _i18n.tt(zh, en, params) : zh);
const formatNum = (val) => (typeof formatExt !== "undefined" && typeof formatExt.formatNumber === "function" ? formatExt.formatNumber(val) : String(Number(val) || 0));

const props = defineProps({
  capability: { type: String, default: "" },
  capabilityState: { type: String, default: "all" },
  total: { type: Number, default: 0 },
  singleAccount: { type: Object, default: null },
});

defineEmits(["update:capabilityState", "open-target", "clear"]);

const normalizedKey = computed(() => normalizeCapabilityKey(props.capability));
const meta = computed(() => CAPABILITY_META[normalizedKey.value] || null);

const singleAccountLabel = computed(() => {
  const acc = props.singleAccount;
  if (!acc) return "";
  return acc.email || acc.name || `#${acc.id}`;
});

const singleTarget = computed(() => {
  const acc = props.singleAccount;
  if (!acc?.id || !normalizedKey.value) return null;
  const bucket = acc.capabilityFocus?.bucket || props.capabilityState;
  return resolveAccountCapabilityTarget(acc.id, normalizedKey.value, bucket);
});
</script>

<style scoped>
.cap-filter-banner {
  display: flex;
  align-items: center;
  justify-content: space-between;
  flex-wrap: wrap;
  gap: 12px 16px;
  padding: 16px;
  border-radius: 16px;
}
.cap-filter-banner__info { display: flex; flex-direction: column; gap: 4px; min-width: 0; }
.cap-filter-banner__eyebrow { font-size: 11px; font-weight: 700; letter-spacing: 0.04em; color: var(--primary); }
.cap-filter-banner__title-row { display: flex; align-items: center; flex-wrap: wrap; gap: 8px; }
.cap-filter-banner__title-row strong { font-size: 14px; color: var(--text); }
.cap-filter-banner__sub { font-size: 12px; color: var(--text-secondary); }
.cap-filter-banner__count { font-size: 12px; padding: 2px 8px; border-radius: 999px; background: var(--primary-soft); color: var(--primary); font-weight: 600; }
.cap-filter-banner__controls { display: flex; align-items: center; flex-wrap: wrap; gap: 10px 12px; }
.cap-filter-banner__pills { display: flex; flex-wrap: wrap; gap: 6px; }
.cap-filter-pill { padding: 4px 10px; border-radius: 999px; color: var(--text-secondary); font-size: 12px; cursor: pointer; transition: color 0.12s ease, border-color 0.12s ease, background-color 0.12s ease; }
.cap-filter-pill:hover { color: var(--text); }
.cap-filter-pill.is-active { background: var(--primary-soft); color: var(--primary); border-color: var(--primary); font-weight: 600; }
.cap-filter-banner__actions { display: flex; align-items: center; flex-wrap: wrap; gap: 8px; }
</style>
