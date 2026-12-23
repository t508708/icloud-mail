<template>
  <section v-liquid-specular class="cockpit-pulse lg-crystal-card lg-conic-rim lg-tabular" :aria-label="tt('近 15 分钟动态分布', 'Last 15m activity pulse')">
    <header class="cockpit-pulse__head">
      <strong class="cockpit-pulse__title">{{ tt("近 15 分钟动态", "Last 15m Pulse") }}</strong>
      <div class="cockpit-pulse__metrics" :aria-label="tt('15 分钟汇总', '15m totals')">
        <span class="pulse-metric">
          <i class="pulse-dot pulse-dot--sync" aria-hidden="true" />{{ tt("同步", "Sync") }} <b>{{ summary.totalSyncOk }}</b>
        </span>
        <span class="pulse-metric">
          <i class="pulse-dot pulse-dot--alias" aria-hidden="true" />{{ tt("新建", "Created") }} <b>{{ summary.totalAliasCreated }}</b>
        </span>
        <span class="pulse-metric" :class="{ 'pulse-metric--err': summary.totalErrors > 0 }">
          <i class="pulse-dot pulse-dot--err" aria-hidden="true" />{{ tt("错误", "Errors") }} <b>{{ summary.totalErrors }}</b>
        </span>
      </div>
    </header>

    <div class="cockpit-pulse__bars" role="list" :aria-label="tt('按分钟分布', 'Per-minute bars')">
      <button
        v-for="(bar, idx) in barItems"
        :key="idx"
        type="button"
        role="listitem"
        class="pulse-col"
        :class="{ 'is-error': bar.errors > 0, 'is-active': activeIndex === idx }"
        :aria-label="bar.ariaLabel"
        @mouseenter="scheduleActiveIndex(idx)"
        @mouseleave="scheduleActiveIndex(-1)"
        @focus="scheduleActiveIndex(idx, true)"
        @blur="scheduleActiveIndex(-1, true)"
      >
        <span class="pulse-col__track" aria-hidden="true">
          <span v-if="bar.total === 0" class="pulse-seg pulse-seg--idle" />
          <template v-else>
            <span v-if="bar.errPct > 0" class="pulse-seg pulse-seg--err" :style="{ height: `${bar.errPct}%` }" />
            <span v-if="bar.aliasPct > 0" class="pulse-seg pulse-seg--alias" :style="{ height: `${bar.aliasPct}%` }" />
            <span v-if="bar.syncPct > 0" class="pulse-seg pulse-seg--sync" :style="{ height: `${bar.syncPct}%` }" />
            <span v-if="bar.otherPct > 0" class="pulse-seg pulse-seg--other" :style="{ height: `${bar.otherPct}%` }" />
          </template>
        </span>
      </button>
    </div>

    <footer class="cockpit-pulse__foot">
      <span class="cockpit-pulse__tick">{{ firstMinute }}</span>
      <span class="cockpit-pulse__readout" role="status">{{ activeReadout }}</span>
      <span class="cockpit-pulse__tick">{{ lastMinute }}</span>
    </footer>
  </section>
</template>

<script setup>
import { computed, onActivated, onBeforeUnmount, onDeactivated, ref } from "vue";
import { formatBucketMinuteLocal, summarizeThroughput } from "../../composables/cockpit/useRealtimeCockpitStream.js";
import { vLiquidSpecular } from "../../composables/useLiquidMotion.js";
import { useI18n } from "../../i18n/index.js";

const props = defineProps({
  throughput: { type: Object, default: null },
  connectionState: { type: String, default: "live_sse" },
});

const { locale, tt } = useI18n();
const activeIndex = ref(-1);
let pendingIndex = -1;
let hoveredIndex = -1;
let focusedIndex = -1;
let hoverRafId = null;
let active = true;

function flushActiveIndex() {
  hoverRafId = null;
  if (activeIndex.value !== pendingIndex) {
    activeIndex.value = pendingIndex;
  }
}

function resetInteraction() {
  active = false;
  if (hoverRafId !== null && typeof cancelAnimationFrame === "function") {
    cancelAnimationFrame(hoverRafId);
  }
  hoveredIndex = focusedIndex = pendingIndex = -1;
  flushActiveIndex();
}

function scheduleActiveIndex(nextIndex, focus = false) {
  if (!active) return;
  if (focus) focusedIndex = nextIndex;
  else hoveredIndex = nextIndex;
  pendingIndex = nextIndex >= 0 ? nextIndex : (focus ? hoveredIndex : focusedIndex);
  if (hoverRafId !== null || pendingIndex === activeIndex.value) return;
  if (typeof requestAnimationFrame === "function") {
    hoverRafId = requestAnimationFrame(flushActiveIndex);
  } else {
    flushActiveIndex();
  }
}

onActivated(() => { active = true; });
onDeactivated(resetInteraction);
onBeforeUnmount(resetInteraction);

const summary = computed(() => {
  if (props.throughput && typeof props.throughput.peakPerMinute === "number" && Array.isArray(props.throughput.buckets)) {
    return props.throughput;
  }
  return summarizeThroughput(props.throughput);
});

const barItems = computed(() => {
  void locale.value;
  const peak = Math.max(1, Number(summary.value.peakPerMinute) || 1);
  return summary.value.buckets.map((bucket) => {
    const syncOk = Math.max(0, Number(bucket.sync_ok) || 0);
    const aliasCreated = Math.max(0, Number(bucket.alias_created) || 0);
    const errors = Math.max(0, Number(bucket.errors) || 0);
    const categorized = syncOk + aliasCreated + errors;
    const total = Math.max(categorized, Math.max(0, Number(bucket.events ?? bucket.total) || 0));
    const other = Math.max(0, total - categorized);
    const scalePct = total > 0 ? Math.max(16, Math.min(100, Math.round((total / peak) * 100))) : 0;
    const errPct = total > 0 && errors > 0 ? Math.max(10, Math.round((errors / total) * scalePct)) : 0;
    const aliasPct = total > 0 && aliasCreated > 0 ? Math.max(8, Math.round((aliasCreated / total) * scalePct)) : 0;
    const syncPct = total > 0 && syncOk > 0 ? Math.max(8, Math.round((syncOk / total) * scalePct)) : 0;
    const usedPct = errPct + aliasPct + syncPct;
    const otherPct = total > 0 && other > 0 ? Math.max(8, Math.max(scalePct - usedPct, Math.round((other / total) * scalePct))) : 0;
    const rawSum = usedPct + otherPct;
    const normFactor = rawSum > 100 ? 100 / rawSum : rawSum > 0 && rawSum < scalePct ? scalePct / rawSum : 1;
    const minuteKey = bucket.minute || "--:--";
    const minuteLabel = formatBucketMinuteLocal(minuteKey);
    const ariaLabel = tt(
      `${minuteLabel} 共 ${total} 条：同步 ${syncOk}，新建 ${aliasCreated}，错误 ${errors}${other > 0 ? `，其他 ${other}` : ""}`,
      `${minuteLabel} total ${total}: sync ${syncOk}, created ${aliasCreated}, errors ${errors}${other > 0 ? `, other ${other}` : ""}`,
    );
    return {
      minute: minuteKey,
      displayMinute: minuteLabel,
      sync_ok: syncOk,
      alias_created: aliasCreated,
      errors,
      other,
      total,
      errPct: Math.round(errPct * normFactor * 10) / 10,
      aliasPct: Math.round(aliasPct * normFactor * 10) / 10,
      syncPct: Math.round(syncPct * normFactor * 10) / 10,
      otherPct: Math.round(otherPct * normFactor * 10) / 10,
      ariaLabel,
    };
  });
});

const firstMinute = computed(() => barItems.value[0]?.displayMinute || "--:--");
const lastMinute = computed(() => barItems.value[barItems.value.length - 1]?.displayMinute || "--:--");
const peakDisplay = computed(() => (summary.value.totalEvents > 0 ? summary.value.peakPerMinute : 0));

const activeReadout = computed(() => {
  void locale.value;
  const focused = activeIndex.value >= 0 ? barItems.value[activeIndex.value] : null;
  if (focused) {
    const extra = focused.other > 0 ? tt(` · 其他 ${focused.other}`, ` · Other ${focused.other}`) : "";
    return tt(
      `${focused.displayMinute} · 同步 ${focused.sync_ok} · 新建 ${focused.alias_created} · 错误 ${focused.errors}${extra}`,
      `${focused.displayMinute} · Sync ${focused.sync_ok} · New ${focused.alias_created} · Errors ${focused.errors}${extra}`,
    );
  }
  return tt(`峰值 ${peakDisplay.value}/分钟`, `Peak ${peakDisplay.value}/min`);
});
</script>

<style scoped>
.cockpit-pulse {
  position: relative;
  display: flex;
  flex-direction: column;
  gap: 8px;
  padding: 13px 15px;
  border-radius: 12px;
  background: var(--lg-row-bg);
  border: 1px solid var(--lg-row-border);
  font-variant-numeric: tabular-nums lining-nums;
}
.cockpit-pulse__head { display: flex; align-items: center; justify-content: space-between; flex-wrap: wrap; gap: 6px 10px; }
.cockpit-pulse__title { font-size: 12px; font-weight: 660; color: var(--lg-text-strong); }
.cockpit-pulse__metrics { display: inline-flex; align-items: center; flex-wrap: wrap; gap: 8px; font-size: 11.5px; color: var(--lg-text-body); }
.pulse-metric { display: inline-flex; align-items: center; gap: 4px; }
.pulse-metric b { font-weight: 700; color: var(--lg-text-strong); }
.pulse-metric--err, .pulse-metric--err b { color: var(--lg-err-fg); }
.pulse-dot { width: 6px; height: 6px; border-radius: 999px; display: inline-block; }
.pulse-dot--sync { background: var(--primary); }
.pulse-dot--alias { background: var(--success); }
.pulse-dot--err { background: var(--danger); }
.cockpit-pulse__bars { display: grid; grid-template-columns: repeat(15, minmax(0, 1fr)); gap: 4px; height: 36px; align-items: stretch; }
.pulse-col {
  padding: 0;
  border: 1px solid transparent;
  border-radius: 4px;
  background: var(--lg-track-bg);
  cursor: pointer;
  display: flex;
  align-items: flex-end;
  overflow: hidden;
}
.pulse-col.is-active { background: var(--lg-row-hover-bg); border-color: var(--lg-info-rim); }
.pulse-col:focus-visible { outline: 2px solid var(--focus-ring); outline-offset: 1px; }
.pulse-col.is-error { border-color: var(--lg-err-rim); }
.pulse-col__track { width: 100%; height: 100%; display: flex; flex-direction: column; justify-content: flex-end; gap: 1px; }
.pulse-seg { display: block; width: 100%; border-radius: 2px; transition: height var(--lg-dur-state) var(--lg-ease-smooth); }
.pulse-seg--idle { height: 3px; background: var(--lg-row-border); }
.pulse-seg--sync { background: var(--primary); }
.pulse-seg--alias { background: var(--success); }
.pulse-seg--err { background: var(--danger); }
.pulse-seg--other { background: var(--lg-info-fg, var(--primary)); opacity: 0.55; }
.cockpit-pulse__foot { display: flex; align-items: center; justify-content: space-between; gap: 8px; font-size: 11px; color: var(--lg-text-subtle); }
.cockpit-pulse__readout { color: var(--lg-text-body); font-weight: 560; text-align: center; overflow: hidden; text-overflow: ellipsis; white-space: nowrap; }
@media (prefers-reduced-motion: reduce) { .pulse-col, .pulse-seg { transition: none; } }
</style>
