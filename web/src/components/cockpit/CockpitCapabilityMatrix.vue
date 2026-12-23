<template>
  <section
    class="lg-crystal-tray lg-motion-enter cockpit-matrix"
    :style="staggerStyle"
    aria-labelledby="cockpit-matrix-title"
  >
    <header class="cockpit-matrix__head">
      <div class="cockpit-matrix__title-row">
        <h2 id="cockpit-matrix-title">{{ tt("服务与连接状态", "Service & Channel Health") }}</h2>
        <button
          type="button"
          class="lg-badge lg-motion-state lg-motion-press cockpit-matrix__health-btn"
          :class="selfCheckBadge.tone"
          :aria-label="tt(`查看服务与连接状态自检明细：${selfCheckBadge.label}`, `Inspect service health details: ${selfCheckBadge.label}`)"
          @click="emit('inspect-health')"
        >
          <span v-if="selfCheckBadge.ok && !selfCheckBadge.standbyOnly" class="lg-pulse-dot" aria-hidden="true" />{{ selfCheckBadge.label }}
          <span class="cockpit-matrix__inspect-hint" aria-hidden="true">↗</span>
        </button>
      </div>
      <router-link :to="{ name: 'observability' }" class="cockpit-matrix__more lg-crystal-subrow lg-motion-press">
        {{ t("nav.observability") }} <el-icon aria-hidden="true"><ArrowRight /></el-icon>
      </router-link>
    </header>

    <p v-if="degradedNotice" class="cockpit-matrix__notice" role="status">{{ degradedNotice }}</p>

    <div class="cockpit-matrix__grid" role="list" :aria-label="tt('服务连接分布', 'Channel health distribution')">
      <router-link
        v-for="tile in tiles"
        :key="tile.key"
        :to="resolveTileRoute(tile)"
        custom
        v-slot="{ href, navigate } = {}"
      >
        <a
          :href="href"
          role="listitem"
          v-liquid-specular
          :data-tone="tile.severity === 'err' ? 'err' : tile.severity === 'warn' ? 'warn' : tile.severity === 'ok' ? 'ok' : 'info'"
          class="matrix-tile lg-crystal-card lg-conic-rim lg-motion-press lg-motion-state"
          :class="[`matrix-tile--${tile.severity}`, { 'matrix-tile--standby': tile.standby }]"
          @click="handleTileClick($event, tile, navigate)"
        >
          <div class="matrix-tile__top">
            <strong class="matrix-tile__name">{{ tile.label }}</strong>
            <div class="matrix-tile__badges">
              <span class="lg-badge" :class="liquidBadgeTone(tile.primarySeverity || tile.severity)">{{ tile.statusLabel }}</span>
              <span v-if="tile.secondaryStatusLabel" class="lg-badge" :class="liquidBadgeTone(tile.secondarySeverity || 'warn')">{{ tile.secondaryStatusLabel }}</span>
            </div>
          </div>
          <span class="matrix-tile__sub">{{ tile.subtitle }}</span>
          <div class="matrix-tile__counts lg-tabular">
            <template v-if="tile.roleCountsAmbiguous">
              <span v-if="tile.standby" :class="tile.standbyDegraded ? 'matrix-tile__warn' : tile.severity === 'ok' ? 'matrix-tile__ready' : 'matrix-tile__idle'">{{ tile.statusLabel }}</span>
              <template v-else>
                <span v-if="tile.broken > 0" class="matrix-tile__err">{{ tt("需处理", "Needs action") }}</span>
                <span v-else-if="tile.recovering > 0" class="matrix-tile__warn">{{ tt("恢复中", "Recovering") }}</span>
                <span v-else class="matrix-tile__ready">{{ tt("正常", "Ready") }}</span>
                <span v-if="tile.secondaryStatusLabel" class="matrix-tile__warn">{{ tile.secondaryStatusLabel }}</span>
                <span v-else-if="tile.companionStandbyDegraded" class="matrix-tile__warn">{{ tt("备用待重连", "Standby inactive") }}</span>
                <span v-if="tile.poolTotal > 0" class="matrix-tile__idle">{{ tile.poolReady }}/{{ tile.poolTotal }} {{ tt("在线", "ready") }}</span>
              </template>
            </template>
            <template v-else>
              <span class="matrix-tile__ready">
                <b>{{ tile.ready }}</b> {{ tile.standby ? tt("在线", "online") : tt("正常", "ready") }}
              </span>
              <span v-if="tile.recovering > 0" :class="tile.standby ? 'matrix-tile__idle' : 'matrix-tile__warn'">
                {{ tile.recoveringCountKnown === false ? tt("恢复中", "recovering") : `${tile.recovering} ${tt("刷新中", "refreshing")}` }}
              </span>
              <span v-if="tile.broken > 0" class="matrix-tile__err">
                {{ tile.brokenCountKnown === false ? tt("需处理", "needs action") : `${tile.broken} ${tt("异常", "error")}` }}
              </span>
              <span v-if="tile.standbyAccountUnready > 0" class="matrix-tile__warn">
                {{ tile.standbyAccountUnready }} {{ tile.standbyRevoked > 0 && tile.standbyRevoked === tile.standbyAccountUnready ? tt("已失效", "revoked") : tt("待保活", "inactive") }}
              </span>
              <span v-else-if="tile.companionStandbyDegraded" class="matrix-tile__warn">
                {{ tile.secondaryStatusLabel || (tile.companionCountKnown && tile.companionUnreadyCount > 0 ? `${tile.companionUnreadyCount} ${tt("备用待重连", "standby inactive")}` : tt("备用待重连", "standby inactive")) }}
              </span>
              <span v-if="tile.standbyPending > 0" class="matrix-tile__idle">{{ tile.standbyPending }} {{ tt("按需待命", "standby") }}</span>
              <span v-if="tile.configuredTotal === 0" class="matrix-tile__idle">{{ tile.notConfigured }} {{ tt("未启用", "off") }}</span>
            </template>
          </div>
          <div v-if="!tile.hideRatioBar && !tile.roleCountsAmbiguous" class="matrix-tile__bar" aria-hidden="true">
            <span v-if="tile.readyPct > 0" class="matrix-tile__seg matrix-tile__seg--ok" :style="{ width: `${tile.readyPct}%` }" />
            <span v-if="tile.warnPct > 0" class="matrix-tile__seg" :class="tile.standby ? 'matrix-tile__seg--standby' : 'matrix-tile__seg--warn'" :style="{ width: `${tile.warnPct}%` }" />
            <span v-if="tile.errPct > 0" class="matrix-tile__seg matrix-tile__seg--err" :style="{ width: `${tile.errPct}%` }" />
            <span v-if="tile.standbyPct > 0" class="matrix-tile__seg matrix-tile__seg--standby" :style="{ width: `${tile.standbyPct}%` }" />
          </div>
        </a>
      </router-link>
    </div>

    <footer class="cockpit-matrix__telemetry lg-tabular" :aria-label="tt('后台运行摘要', 'Runtime summary')">
      <router-link :to="apsTelemetryRoute" custom v-slot="{ href, navigate } = {}">
        <a :href="href" v-liquid-specular class="telemetry-pill telemetry-pill--link lg-crystal-card lg-conic-rim lg-motion-press" @click="handleTelemetryClick($event, 'aps', navigate)">
          <span class="telemetry-pill__label">{{ tt("设备推送 ↗", "Device Push ↗") }}</span>
          <strong>{{ apsConnected }} {{ tt("在线", "online") }}</strong>
          <small v-if="apsExpiringSoon > 0" class="telemetry-pill__warn">· {{ apsExpiringSoon }} {{ tt("临期", "expiring") }}</small>
        </a>
      </router-link>
      <router-link :to="{ name: 'tasks', query: runningJobs > 0 || duePendingJobs > 0 ? { focus: 'scheduler' } : undefined }" custom v-slot="{ href, navigate } = {}">
        <a :href="href" v-liquid-specular class="telemetry-pill telemetry-pill--link lg-crystal-card lg-conic-rim lg-motion-press" @click="handleTelemetryClick($event, 'jobs', navigate)">
          <span class="telemetry-pill__label">{{ tt("后台任务 ↗", "Background Jobs ↗") }}</span>
          <strong>{{ schedulerSummaryText }}</strong>
        </a>
      </router-link>
      <router-link :to="{ name: 'observability', query: openCircuits > 0 ? { tab: 'egress' } : undefined }" custom v-slot="{ href, navigate } = {}">
        <a :href="href" v-liquid-specular class="telemetry-pill telemetry-pill--link lg-crystal-card lg-conic-rim lg-motion-press" @click="handleTelemetryClick($event, 'nodes', navigate)">
          <span class="telemetry-pill__label">{{ tt("设备节点 / 出口 ↗", "Nodes / Egress ↗") }}</span>
          <strong>{{ healthyNodes }}/{{ totalNodes }} {{ tt("正常", "healthy") }}</strong>
          <small v-if="openCircuits > 0" class="telemetry-pill__err">· {{ openCircuits }} {{ tt("熔断", "open") }}</small>
        </a>
      </router-link>
    </footer>
  </section>
</template>

<script setup>
import { ArrowRight } from "@element-plus/icons-vue";
import { computed } from "vue";
import { buildCapabilityHeatmap, liquidBadgeTone, useLiquidStagger, vLiquidSpecular } from "../../composables/useLiquidMotion.js";
import { useI18n } from "../../i18n/index.js";
import { resolveCapabilityTileRoute } from "../../utils/capabilityNavigation.js";
import { summarizeCapabilityMatrixHealth } from "../../utils/cockpitAlertSemantics.js";

const props = defineProps({
  metrics: { type: Object, default: null },
  selfCheck: { type: Object, default: null },
  selfCheckState: { type: String, default: "loading" },
  degradedNotice: { type: String, default: "" },
  attentionCount: { type: Number, default: 0 },
  staggerIndex: { type: Number, default: 2 },
});

const emit = defineEmits(["inspect-tile", "inspect-health", "inspect-telemetry"]);

const { locale, t, tt } = useI18n();
const staggerStyle = useLiquidStagger(props.staggerIndex);
const tiles = computed(() => {
  void locale.value;
  return buildCapabilityHeatmap(props.metrics || {}, props.selfCheck);
});
const selfCheckBadge = computed(() => {
  void locale.value;
  return summarizeCapabilityMatrixHealth({
    metrics: props.metrics,
    tiles: tiles.value,
    selfCheck: props.selfCheck,
    selfCheckState: props.selfCheckState,
    attentionCount: props.attentionCount,
  });
});
const apsConnected = computed(() => Math.max(0, Number(props.metrics?.aps?.connected) || 0));
const apsExpiringSoon = computed(() => Math.max(0, Number(props.metrics?.aps?.expiring_soon) || 0));
const apsErrorCount = computed(() => Math.max(0, Number(props.metrics?.aps?.error) || 0));
const apsTelemetryRoute = computed(() => {
  if (apsErrorCount.value > 0) return { name: "devices", query: { filter: "broken", action: "open_doctor" } };
  if (apsExpiringSoon.value > 0) return { name: "devices", query: { filter: "expiring" } };
  return { name: "devices" };
});
const runningJobs = computed(() => Math.max(0, Number(props.metrics?.jobs?.running) || 0));
const pendingJobs = computed(() => Math.max(0, Number(props.metrics?.jobs?.pending) || 0));
const duePendingJobs = computed(() => {
  const jobs = props.metrics?.jobs;
  const rawDue = jobs?.queued_due ?? jobs?.due_pending;
  return rawDue != null ? Math.max(0, Number(rawDue) || 0) : 0;
});
const scheduledJobs = computed(() => {
  const jobs = props.metrics?.jobs;
  const rawScheduled = jobs?.scheduled_periodic ?? jobs?.scheduled;
  if (rawScheduled != null) return Math.max(0, Number(rawScheduled) || 0);
  return Math.max(0, pendingJobs.value - duePendingJobs.value);
});
const schedulerSummaryText = computed(() => {
  if (duePendingJobs.value > 0) {
    return tt(`${runningJobs.value} 运行 / ${duePendingJobs.value} 排队`, `${runningJobs.value} running / ${duePendingJobs.value} queued`);
  }
  if (scheduledJobs.value > 0) {
    return tt(`${runningJobs.value} 运行 / ${scheduledJobs.value} 定时`, `${runningJobs.value} running / ${scheduledJobs.value} scheduled`);
  }
  return tt(`${runningJobs.value} 运行`, `${runningJobs.value} running`);
});
const openCircuits = computed(() => Math.max(0, Number(props.metrics?.egress_open_circuits) || 0));
const sidecarList = computed(() => {
  const r = props.metrics?.sidecar_nodes;
  return Array.isArray(r) ? r : r && typeof r === "object" ? Object.values(r) : [];
});
const totalNodes = computed(() => sidecarList.value.length);
const healthyNodes = computed(() => sidecarList.value.filter((n) => n?.healthy).length);
function resolveTileRoute(tile) {
  if (!tile?.key && tile?.route === "accounts" && tile?.broken > 0) {
    return { name: "accounts", query: { health: "auth_invalid" } };
  }
  return resolveCapabilityTileRoute(tile);
}
function isPlainLeftClick(event) {
  return Boolean(event && !event.defaultPrevented && event.button === 0 && !event.metaKey && !event.ctrlKey && !event.shiftKey && !event.altKey);
}
function handleDrilldownLinkClick(event, onInspect, _navigate) {
  if (!isPlainLeftClick(event)) return;
  event.preventDefault();
  onInspect();
}
function handleTileClick(event, tile, navigate) {
  handleDrilldownLinkClick(event, () => emit("inspect-tile", tile), navigate);
}
function handleTelemetryClick(event, kind, navigate) {
  handleDrilldownLinkClick(event, () => emit("inspect-telemetry", kind), navigate);
}
</script>

<style scoped>
.cockpit-matrix {
  display: flex;
  flex-direction: column;
  gap: 14px;
  padding: 20px;
  min-width: 0;
  border-radius: var(--lg-radius-lg, 16px);
}
.cockpit-matrix__head { display: flex; align-items: center; justify-content: space-between; gap: 12px; flex-wrap: wrap; }
.cockpit-matrix__title-row { display: flex; align-items: center; gap: 10px; flex-wrap: wrap; min-width: 0; }
.cockpit-matrix__title-row h2 { font-size: 15px; font-weight: 680; color: var(--lg-text-strong); }
.cockpit-matrix__health-btn { cursor: pointer; font-family: inherit; }
.cockpit-matrix__inspect-hint { font-size: 11px; opacity: 0.78; margin-left: 2px; }
.cockpit-matrix__more {
  display: inline-flex;
  align-items: center;
  gap: 4px;
  padding: 5px 11px;
  border-radius: 10px;
  background: var(--lg-row-bg);
  border: 1px solid var(--lg-row-border);
  color: var(--primary);
  font-size: 12px;
  font-weight: 640;
  white-space: nowrap;
  text-decoration: none;
}
.cockpit-matrix__more:hover { border-color: var(--lg-info-rim); }
.cockpit-matrix__notice { padding: 8px 12px; border-radius: 8px; background: var(--lg-warn-bg); border: 1px solid var(--lg-warn-rim); color: var(--lg-warn-fg); font-size: 12px; }
.cockpit-matrix__grid { display: grid; grid-template-columns: repeat(2, minmax(0, 1fr)); gap: 10px; }
.matrix-tile {
  display: flex;
  flex-direction: column;
  gap: 6px;
  padding: 13px 15px;
  border-radius: 12px;
  color: var(--lg-text-strong);
  min-width: 0;
  text-decoration: none;
}
.matrix-tile:hover { background: var(--lg-row-hover-bg); border-color: var(--lg-chip-glass-rim); }
.matrix-tile--err { border-color: var(--lg-err-rim); }
.matrix-tile--warn { border-color: var(--lg-warn-rim); }
.matrix-tile--standby { border-style: dashed; opacity: 0.92; }
.matrix-tile--standby:hover { opacity: 1; }
.matrix-tile__top { display: flex; align-items: center; justify-content: space-between; gap: 8px; flex-wrap: wrap; min-width: 0; }
.matrix-tile__badges { display: inline-flex; align-items: center; gap: 5px; flex-wrap: wrap; }
.matrix-tile__name { font-size: 13px; font-weight: 650; overflow: hidden; text-overflow: ellipsis; white-space: nowrap; }
.matrix-tile__sub { font-size: 11.5px; color: var(--lg-text-subtle); }
.matrix-tile__counts { display: flex; align-items: center; flex-wrap: wrap; gap: 8px; margin-top: 2px; font-size: 12px; color: var(--lg-text-body); }
.matrix-tile__ready b { font-size: 14px; font-weight: 720; color: var(--lg-text-strong); }
.matrix-tile__warn { color: var(--lg-warn-fg); font-weight: 600; }
.matrix-tile__err { color: var(--lg-err-fg); font-weight: 600; }
.matrix-tile__idle { color: var(--lg-text-subtle); }
.matrix-tile__bar { display: flex; height: 4px; width: 100%; overflow: hidden; border-radius: 4px; background: var(--lg-track-bg); margin-top: 2px; }
.matrix-tile__seg { height: 100%; transition: width var(--lg-dur-state) var(--lg-ease-smooth); }
.matrix-tile__seg--ok { background: var(--success); }
.matrix-tile__seg--warn { background: var(--warning); }
.matrix-tile__seg--err { background: var(--danger); }
.matrix-tile__seg--standby { background: var(--lg-info-rim); }
.cockpit-matrix__telemetry { display: grid; grid-template-columns: repeat(3, minmax(0, 1fr)); gap: 8px; padding-top: 2px; }
.telemetry-pill {
  display: flex;
  flex-wrap: wrap;
  align-items: baseline;
  gap: 4px 6px;
  padding: 10px 12px;
  border-radius: 10px;
  font-size: 12px;
  min-width: 0;
  color: inherit;
  text-decoration: none;
}
.telemetry-pill--link:hover { background: var(--lg-row-hover-bg); border-color: var(--lg-chip-glass-rim); }
.telemetry-pill__label { width: 100%; font-size: 11.5px; color: var(--lg-text-subtle); }
.telemetry-pill strong { color: var(--lg-text-strong); font-weight: 660; }
.telemetry-pill__warn { color: var(--lg-warn-fg); }
.telemetry-pill__err { color: var(--lg-err-fg); font-weight: 600; }
@media (max-width: 680px) {
  .cockpit-matrix { padding: 16px 18px; }
  .cockpit-matrix__grid,
  .cockpit-matrix__telemetry { grid-template-columns: minmax(0, 1fr); }
}
</style>
