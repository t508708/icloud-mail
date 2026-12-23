<template>
  <section
    class="lg-crystal-tray lg-motion-enter cockpit-river"
    :style="staggerStyle"
    aria-labelledby="cockpit-river-title"
  >
    <header class="cockpit-river__head">
      <div class="cockpit-river__title-row">
        <h2 id="cockpit-river-title">{{ t("dashboard.riverTitle") }}</h2>
        <span class="lg-badge lg-motion-state" :class="streamBadge.tone" :data-stream-state="streamBadge.state">
          <span v-if="streamBadge.pulsing" class="lg-pulse-dot" aria-hidden="true" />{{ streamBadge.label }}
        </span>
      </div>
      <button type="button" class="river-pause-btn lg-crystal-subrow lg-motion-press" :aria-pressed="paused ? 'true' : 'false'" @click="$emit('toggle-pause')">
        {{ pauseButtonLabel }}
      </button>
    </header>

    <slot name="pulse">
      <CockpitThroughputPulse v-if="throughput" :throughput="calibratedThroughput" :connection-state="connectionState" />
    </slot>

    <div class="cockpit-river__controls">
      <div ref="segTrackRef" class="lg-segmented" role="tablist" :aria-label="t('dashboard.riverTitle')">
        <span class="lg-segmented__thumb" :style="thumbStyle" aria-hidden="true" />
        <button
          v-for="tab in filterTabs"
          :key="tab.key"
          type="button"
          role="tab"
          class="lg-segmented__btn lg-tabular"
          :class="{ 'is-active': activeFilter === tab.key }"
          :aria-selected="activeFilter === tab.key ? 'true' : 'false'"
          :title="tab.hint"
          :data-seg-active="activeFilter === tab.key ? 'true' : 'false'"
          @click="activeFilter = tab.key"
        >
          {{ tab.label }}<span class="cockpit-river__count">{{ tab.count }}</span>
        </button>
      </div>
      <router-link :to="{ name: 'records' }" class="cockpit-river__link lg-crystal-subrow">
        {{ t("dashboard.riverOpenRecords") }} <el-icon aria-hidden="true"><ArrowRight /></el-icon>
      </router-link>
    </div>
    <p class="cockpit-river__classification" role="note">{{ classificationHint }}</p>

    <p v-if="degradedNotice" class="cockpit-river__notice" role="status">{{ degradedNotice }}</p>

    <div class="cockpit-river__viewport">
      <div v-if="filteredEvents.length === 0" v-liquid-specular class="cockpit-river__empty lg-crystal-card lg-conic-rim"><p>{{ emptyMessage }}</p></div>
      <TransitionGroup
        v-else
        v-river-move="filteredEvents"
        name="lg-stream"
        :move-class="batchMoves ? 'river-move-probe' : 'lg-stream-move'"
        tag="ul"
        class="cockpit-river__list"
        aria-live="polite"
      >
        <li
          v-for="event in filteredEvents"
          :key="event.uid"
          v-liquid-specular
          class="river-item lg-crystal-card lg-conic-rim lg-motion-state"
          :class="{ 'lg-stream-fresh': freshUids?.has?.(event.uid) }"
        >
          <router-link :to="event.to || event.route || { name: 'records' }" class="river-item__link">
            <div class="river-item__top">
              <span class="lg-badge river-item__badge" :class="liquidBadgeTone(event.displaySeverity || event.severity)">
                {{ event.displayBadge }}
              </span>
              <span class="river-item__meta-right">
                <span
                  v-if="event.repeatCount > 1"
                  class="lg-badge lg-badge--info river-item__repeat lg-tabular"
                  :title="tt(`合并 ${event.repeatCount} 条重复动态`, `Merged ${event.repeatCount} consecutive events`)"
                >×{{ event.repeatCount }}</span>
                <time class="river-item__time lg-tabular">
                  {{ (event.timestamp || event.occurred_at) ? formatTime(event.timestamp || event.occurred_at, { seconds: true }) : t("common.justNow") }}
                </time>
              </span>
            </div>
            <p class="river-item__title">{{ event.displayTitle }}</p>
            <span v-if="event.displayMeta" class="river-item__meta">{{ event.displayMeta }}</span>
          </router-link>
        </li>
      </TransitionGroup>
    </div>
  </section>
</template>

<script setup>
import { ArrowRight } from "@element-plus/icons-vue";
import { computed, ref, watch } from "vue";

import { resolveStreamBadge } from "../../composables/cockpit/useRealtimeCockpitStream.js";
import { liquidBadgeTone, useLiquidSegmented, useLiquidStagger, vLiquidSpecular } from "../../composables/useLiquidMotion.js";
import { useI18n } from "../../i18n/index.js";
import { calibrateThroughputWithAlerts, partitionCockpitEvents } from "../../utils/cockpitAlertSemantics.js";
import { formatTime } from "../../utils/format.js";
import { vRiverMove } from "./riverMove.js";
import CockpitThroughputPulse from "./CockpitThroughputPulse.vue";

const props = defineProps({
  events: { type: Array, default: () => [] },
  eventGroups: { type: Object, default: null },
  paused: { type: Boolean, default: false },
  bufferedCount: { type: Number, default: 0 },
  freshUids: { type: Object, default: () => new Set() },
  connectionState: { type: String, default: "live_sse" },
  throughput: { type: Object, default: null },
  degradedNotice: { type: String, default: "" },
  staggerIndex: { type: Number, default: 3 },
});
defineEmits(["toggle-pause"]);

const { locale, t, tt } = useI18n();
const batchMoves = typeof Element !== "undefined" && typeof Element.prototype.animate === "function";
const staggerStyle = useLiquidStagger(props.staggerIndex);
const activeFilter = ref("all"), segTrackRef = ref(null);
const { thumbStyle, syncThumb } = useLiquidSegmented(segTrackRef, activeFilter);

const streamBadge = computed(() => {
  void locale.value;
  return resolveStreamBadge({
    connectionState: props.connectionState,
    paused: props.paused,
    degradedNotice: props.degradedNotice,
  });
});

const pauseButtonLabel = computed(() => {
  if (!props.paused) return tt("暂停", "Pause");
  if (props.bufferedCount > 0) {
    return tt(`展开 ${props.bufferedCount} 条新动态`, `Show ${props.bufferedCount} new`);
  }
  return tt("继续", "Resume");
});

const eventGroups = computed(() => {
  void locale.value;
  return props.eventGroups ?? partitionCockpitEvents(props.events);
});
const calibratedThroughput = computed(() =>
  calibrateThroughputWithAlerts(props.throughput),
);

const EVENT_COLLAPSE_WINDOW_MS = 5_000;
const FAILED_LOGIN_COLLAPSE_WINDOW_MS = 3_600_000;

function resolveEventEpochMs(ev) {
  if (!ev || typeof ev !== "object") return 0;
  const sortNum = Number(ev.sortTime);
  if (Number.isFinite(sortNum) && sortNum > 0) return sortNum;
  const raw = ev.occurred_at ?? ev.occurredAt ?? ev.timestamp ?? ev.time ?? "";
  if (typeof raw === "number" && Number.isFinite(raw) && raw > 0) return raw;
  const parsed = Date.parse(String(raw || "").trim());
  return Number.isFinite(parsed) && parsed > 0 ? parsed : 0;
}

const resolveEventActionKey = (ev) => String(ev?.action || ev?.operation || ev?.eventType || "").trim().toLowerCase();
const resolveEventActorKey = (ev) => String(ev?.actor || ev?.username || ev?.operator || ev?.admin_username || "").trim().toLowerCase();
const resolveEventTargetKey = (ev) => {
  const direct = String(ev?.target || ev?.resource_id || ev?.resourceId || "").trim().toLowerCase();
  if (direct) return direct;
  const acct = Number(ev?.account_id ?? ev?.accountId) || 0;
  return acct > 0 ? `account:${acct}` : "";
};

function isFailedSignInEvent(ev) {
  if (!ev || typeof ev !== "object") return false;
  const sev = String(ev.displaySeverity || ev.severity || ev.rawSeverity || "").toLowerCase();
  const act = resolveEventActionKey(ev);
  const title = String(ev.displayTitle || ev.title || ev.summary || "");
  if (/(登录失败|failed sign-in|sign-in failed)/i.test(title)) return true;
  return (sev === "err" || sev === "error" || sev === "warn") && /^(login|auth\.login|admin\.login|admin_login)$/.test(act);
}

function sameOptionalKey(a, b) {
  if (a && b) return a === b;
  return a === b;
}

function canCollapseRiverPair(prev, item) {
  if (!prev || !item) return false;
  const tPrev = resolveEventEpochMs(prev);
  const tItem = resolveEventEpochMs(item);
  if (tPrev <= 0 || tItem <= 0) return false;
  const deltaMs = Math.abs(tPrev - tItem);

  // X7: Aggregate consecutive failed sign-in attempts within 1h for the same actor/meta
  if (
    isFailedSignInEvent(prev) &&
    isFailedSignInEvent(item) &&
    prev.displayMeta === item.displayMeta &&
    sameOptionalKey(resolveEventActorKey(prev), resolveEventActorKey(item))
  ) {
    return deltaMs <= FAILED_LOGIN_COLLAPSE_WINDOW_MS;
  }

  if (
    prev.category !== item.category ||
    prev.displayBadge !== item.displayBadge ||
    prev.displayTitle !== item.displayTitle ||
    prev.displayMeta !== item.displayMeta
  ) {
    return false;
  }
  if (
    !sameOptionalKey(resolveEventActionKey(prev), resolveEventActionKey(item)) ||
    !sameOptionalKey(resolveEventActorKey(prev), resolveEventActorKey(item)) ||
    !sameOptionalKey(resolveEventTargetKey(prev), resolveEventTargetKey(item))
  ) {
    return false;
  }
  return deltaMs <= EVENT_COLLAPSE_WINDOW_MS;
}

function collapseConsecutiveRiverEvents(list = []) {
  const collapsed = [];
  for (const item of Array.isArray(list) ? list : []) {
    if (!item) continue;
    const itemCount = Math.max(1, Number(item.repeatCount ?? item.repeat_count) || 1);
    const prev = collapsed[collapsed.length - 1];
    if (canCollapseRiverPair(prev, item)) {
      prev.repeatCount = (prev.repeatCount || 1) + itemCount;
      continue;
    }
    collapsed.push({ ...item, repeatCount: itemCount });
  }
  return collapsed;
}

const partitioned = computed(() => {
  const raw = eventGroups.value;
  return {
    all: collapseConsecutiveRiverEvents(raw.all),
    alerts: collapseConsecutiveRiverEvents(raw.alerts),
    audits: collapseConsecutiveRiverEvents(raw.audits),
  };
});
const alertCount = computed(() => partitioned.value.alerts.length);
const auditCount = computed(() => partitioned.value.audits.length);
const filterTabs = computed(() => [
  { key: "all", label: t("dashboard.riverTabAll"), count: partitioned.value.all.length, hint: tt("全部动态", "All activity") },
  { key: "alert", label: t("dashboard.riverTabAlerts"), count: alertCount.value, hint: tt("失败、拒绝、超时和服务告警", "Failures, denials, timeouts, and service alerts") },
  { key: "audit", label: tt("操作记录", "Activity"), count: auditCount.value, hint: tt("认证待办、自动处理进度和已完成操作", "Verification requests, automation progress, and completed actions") },
]);
const classificationHint = computed(() => {
  if (activeFilter.value === "alert") return tt("仅异常：显示失败、拒绝、超时和服务告警。", "Alerts only: failures, denials, timeouts, and service alerts.");
  if (activeFilter.value === "audit") return tt("操作记录：显示认证待办、自动处理进度和已完成操作。", "Activity: verification requests, automation progress, and completed actions.");
  return tt("全部动态：包含操作记录和异常。", "All activity: includes operations and alerts.");
});
const filteredEvents = computed(() =>
  activeFilter.value === "alert"
    ? partitioned.value.alerts
    : activeFilter.value === "audit"
      ? partitioned.value.audits
      : partitioned.value.all,
);
const emptyMessage = computed(() =>
  activeFilter.value === "alert"
    ? tt("当前暂无异常动态", "No alerts right now")
    : activeFilter.value === "audit"
      ? tt("暂无操作记录", "No recent activity")
      : t("dashboard.riverEmpty"),
);
watch([() => partitioned.value.all.length, alertCount, auditCount, locale], () => syncThumb(), { flush: "post" });
</script>

<style scoped>
.cockpit-river {
  display: flex;
  flex-direction: column;
  gap: 14px;
  padding: 20px;
  min-width: 0;
  border-radius: var(--lg-radius-lg, 16px);
}
.cockpit-river__head { display: flex; align-items: center; justify-content: space-between; gap: 12px; flex-wrap: wrap; }
.cockpit-river__title-row { display: flex; align-items: center; gap: 10px; flex-wrap: wrap; min-width: 0; }
.cockpit-river__title-row h2 { font-size: 15px; font-weight: 680; color: var(--lg-text-strong); }
.river-pause-btn {
  padding: 5px 12px;
  border-radius: 10px;
  border: 1px solid var(--lg-row-border);
  background: var(--lg-row-bg);
  color: var(--lg-text-strong);
  font-size: 12px;
  font-weight: 640;
  cursor: pointer;
  white-space: nowrap;
}
.river-pause-btn:hover { border-color: var(--lg-info-rim); color: var(--primary); }
.cockpit-river__controls { display: flex; align-items: center; justify-content: space-between; gap: 10px; flex-wrap: wrap; }
.cockpit-river__count { display: inline-grid; place-items: center; min-width: 18px; height: 18px; padding: 0 5px; border-radius: 8px; background: var(--lg-track-bg); font-size: 11px; }
.cockpit-river__link {
  display: inline-flex;
  align-items: center;
  gap: 4px;
  padding: 4px 10px;
  border-radius: 10px;
  background: var(--lg-row-bg);
  border: 1px solid var(--lg-row-border);
  font-size: 12px;
  font-weight: 640;
  color: var(--primary);
  white-space: nowrap;
  text-decoration: none;
}
.cockpit-river__link:hover { border-color: var(--lg-info-rim); }
.cockpit-river__classification { margin: -4px 0 0; color: var(--lg-text-subtle); font-size: 11.5px; line-height: 1.4; }
.cockpit-river__notice { padding: 8px 12px; border-radius: 8px; background: var(--lg-warn-bg); border: 1px solid var(--lg-warn-rim); color: var(--lg-warn-fg); font-size: 12px; }
.cockpit-river__viewport { position: relative; max-height: 368px; overflow-y: auto; overflow-x: hidden; padding-right: 4px; scrollbar-width: thin; scrollbar-color: var(--lg-scrollbar-thumb) transparent; -webkit-mask-image: none !important; mask-image: none !important; }
.cockpit-river__list { position: relative; list-style: none; margin: 0; padding: 0; display: flex; flex-direction: column; gap: 10px; }
.river-move-probe { transition: none !important; }
.river-item { position: relative; border-radius: 12px; background: var(--lg-row-bg); border: 1px solid var(--lg-row-border); min-width: 0; }
.river-item:hover { border-color: var(--lg-chip-glass-rim); }
.river-item__link { display: flex; flex-direction: column; gap: 5px; padding: 11px 13px; color: inherit; min-width: 0; text-decoration: none; }
.river-item__top { display: flex; align-items: center; justify-content: space-between; gap: 8px; min-width: 0; }
.river-item__badge { max-width: 58%; overflow: hidden; text-overflow: ellipsis; white-space: nowrap; }
.river-item__meta-right { display: inline-flex; align-items: center; gap: 6px; flex-shrink: 0; }
.river-item__repeat { padding: 1px 6px; font-size: 11px; font-weight: 700; }
.river-item__time { flex-shrink: 0; font-size: 11.5px; color: var(--lg-text-subtle); white-space: nowrap; }
.river-item__title { font-size: 12.8px; font-weight: 560; line-height: 1.42; color: var(--lg-text-strong); display: -webkit-box; -webkit-line-clamp: 2; -webkit-box-orient: vertical; overflow: hidden; overflow-wrap: anywhere; }
.river-item__meta { font-size: 11.5px; color: var(--lg-text-subtle); overflow: hidden; text-overflow: ellipsis; white-space: nowrap; }
.cockpit-river__empty { position: relative; display: grid; place-items: center; min-height: 140px; padding: 20px; border-radius: 12px; background: var(--lg-row-bg); border: 1px solid var(--lg-row-border); color: var(--lg-text-subtle); font-size: 12.5px; text-align: center; }
@media (max-width: 680px) { .cockpit-river { padding: 16px 18px; } .lg-segmented { max-width: 100%; overflow-x: auto; } }
</style>
