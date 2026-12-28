<template>
  <section
    v-if="canViewSla"
    v-liquid-specular
    class="lg-crystal-panel lg-conic-rim lg-surface lg-tier-2 lg-motion-enter sla-panel lg-tabular"
    :style="useLiquidStagger(0)"
    aria-labelledby="sla-self-heal-heading"
  >
    <div class="sla-panel__head">
      <div>
        <div class="sla-panel__title-row">
          <h3 id="sla-self-heal-heading">{{ t("obsSec.slaTitle") }}</h3>
          <span class="lg-badge lg-motion-state sla-nowrap" :class="postureBadgeTone">{{ localizedPostureBadge }}</span>
          <span v-if="stale" class="lg-badge lg-badge--warn sla-nowrap">{{ tt("上次快照", "Last Snapshot") }}</span>
        </div>
        <p class="field-help">
          {{ t("obsSec.slaSubtitle") }}
          <template v-if="summary.generated_at && formatTime(summary.generated_at, { seconds: true }) !== '-'">
            · {{ tt("更新于", "Updated") }} {{ formatTime(summary.generated_at, { seconds: true }) }}
          </template>
        </p>
      </div>
      <div class="sla-panel__actions">
        <el-button
          size="small"
          class="lg-motion-press"
          :icon="Refresh"
          :loading="loading"
          :title="loading ? tt('正在同步 SLA…', 'Refreshing SLA…') : tt('刷新 SLA 快照', 'Refresh SLA')"
          @click="loadSlaSummary"
        >
          {{ loading ? tt("刷新中…", "Refreshing…") : tt("刷新 SLA", "Refresh SLA") }}
        </el-button>
      </div>
    </div>

    <RequestAlert v-if="error" :error="error" closable @close="error = null" />

    <div class="sla-kpis" role="list" :aria-label="tt('SLA 与自愈指标', 'SLA and self-heal metrics')">
      <div class="sla-kpi lg-crystal-subrow" role="listitem">
        <div class="sla-kpi__head">
          <span class="sla-kpi__label">{{ t("obsSec.avail24h") }}</span>
          <span class="lg-badge sla-sample-badge" :class="window24hDisplay.badgeTone">
            {{ window24hDisplay.badgeText }}
          </span>
        </div>
        <strong class="sla-kpi__value" :class="window24hDisplay.hasAvailability ? availabilityToneClass(window24hDisplay.availabilityPct) : ''">
          {{ window24hDisplay.valueText }}
        </strong>
        <span class="sla-kpi__sub">
          {{ window24hDisplay.subText }}
        </span>
        <span v-if="window24hDisplay.basisText" class="sla-kpi__basis">
          {{ window24hDisplay.basisText }}
        </span>
      </div>

      <div class="sla-kpi lg-crystal-subrow" role="listitem">
        <div class="sla-kpi__head">
          <span class="sla-kpi__label">{{ t("obsSec.avail7d") }}</span>
          <span class="lg-badge sla-sample-badge" :class="window7dDisplay.badgeTone">
            {{ window7dDisplay.badgeText }}
          </span>
        </div>
        <strong class="sla-kpi__value" :class="window7dDisplay.hasAvailability ? availabilityToneClass(window7dDisplay.availabilityPct) : ''">
          {{ window7dDisplay.valueText }}
        </strong>
        <span class="sla-kpi__sub">
          {{ window7dDisplay.subText }}
        </span>
        <span v-if="window7dDisplay.basisText" class="sla-kpi__basis">
          {{ window7dDisplay.basisText }}
        </span>
      </div>

      <div class="sla-kpi lg-crystal-subrow" role="listitem">
        <span class="sla-kpi__label">{{ t("obsSec.p95Latency") }}</span>
        <strong class="sla-kpi__value sla-kpi__value--latency">
          <span>{{ formatDeliveryLatencyMs(summary.p95_delivery_ms, "--", { compact: true }) }}</span>
          <small v-if="summary.p95_delivery_ms !== null && summary.p95_delivery_ms >= 10000" class="sla-kpi__raw-ms">({{ summary.p95_delivery_raw_ms_text }})</small>
        </strong>
        <span class="sla-kpi__sub">24h {{ summary.windows["24h"].p95_delivery_text }} · 7d {{ summary.windows["7d"].p95_delivery_text }}</span>
        <span v-if="summary.backfill_excluded_samples > 0" class="sla-kpi__backfill">
          {{ tt(`已剔除历史回填 ${summary.backfill_excluded_samples} 封`, `Excluded ${summary.backfill_excluded_samples} backfilled messages`) }}
        </span>
      </div>

      <div class="sla-kpi lg-crystal-subrow" role="listitem">
        <span class="sla-kpi__label">{{ t("obsSec.healSuccessRate") }}</span>
        <strong class="sla-kpi__value" :class="availabilityToneClass(summary.self_heal_success_rate_pct)">
          {{ formatSlaPercent(summary.self_heal_success_rate_pct) }}
        </strong>
        <span class="sla-kpi__sub">
          {{
            summary.windows["7d"].completed_probes > 0
              ? tt(`7d 完成探测 ${summary.windows["7d"].completed_probes} 次`, `${summary.windows["7d"].completed_probes} probes in 7d`)
              : tt("冷却后自动探测恢复率", "Post-cooldown recovery rate")
          }}
        </span>
      </div>
    </div>

    <div class="sla-states" role="group" :aria-label="tt('主号四态分布', 'Account state breakdown')">
      <button
        v-for="card in localizedStateCards"
        :key="card.key"
        type="button"
        class="sla-state-tile lg-crystal-subrow lg-motion-press lg-motion-state"
        :class="{ 'is-selected': activeStateFilter === card.key }"
        :aria-pressed="activeStateFilter === card.key ? 'true' : 'false'"
        @click="toggleCardFilter(card.key)"
      >
        <div class="sla-state-tile__top">
          <span class="lg-badge sla-nowrap" :class="card.badgeTone">{{ card.label }}</span>
          <span class="sla-state-tile__pct">{{ card.ratioPct }}%</span>
        </div>
        <div class="sla-state-tile__count">{{ card.count }}</div>
        <div class="sla-state-tile__bar" aria-hidden="true">
          <div class="sla-state-tile__bar-fill" :class="`is-${card.key}`" :style="{ width: `${card.ratioPct}%` }" />
        </div>
      </button>
    </div>

    <div v-if="!endpointNotReady" class="sla-transitions sla-attention">
      <div class="sla-transitions__toolbar">
        <div class="sla-transitions__heading">
          <h4>{{ tt("当前异常与待处置主号", "Accounts Requiring Attention") }}</h4>
          <span class="sla-transitions__count">
            {{
              activeStateFilter === "all"
                ? tt(`共 ${attentionAccounts.length} 个`, `${attentionAccounts.length} total`)
                : `${filteredAttentionAccounts.length} / ${attentionAccounts.length}`
            }}
          </span>
        </div>
        <div class="sla-toolbar-right">
          <p v-if="filteredAttentionAccounts.length > 0" class="obs-swipe-hint">{{ t("common.swipeTableHint") }}</p>
          <el-button v-if="activeStateFilter !== 'all' && attentionAccounts.length > 0" size="small" text type="primary" @click="setStateFilter('all')">
            {{ tt(`查看全部 (${attentionAccounts.length})`, `Show All (${attentionAccounts.length})`) }}
          </el-button>
        </div>
      </div>

      <p v-if="!loading && attentionAccounts.length === 0 && !hasAttentionAccounts" class="sla-attention__note lg-crystal-subrow">
        {{ tt("当前可见主号均健康在线，无需人工介入。", "All visible accounts are healthy and online.") }}
      </p>
      <p v-else-if="!loading && attentionAccounts.length === 0 && hasAttentionAccounts" class="sla-attention__note lg-crystal-subrow">
        {{ tt("检测到非健康主号计数，请点击右上角刷新同步明细。", "Non-healthy count detected; click Refresh SLA to load details.") }}
      </p>
      <p v-else-if="!loading && filteredAttentionAccounts.length === 0" class="sla-attention__note lg-crystal-subrow">
        {{ tt(`当前筛选下无待处置主号（另有 ${attentionAccounts.length} 个处于其他状态）。`, `No accounts in this filter (${attentionAccounts.length} in other non-healthy states).`) }}
      </p>
      <div v-else-if="filteredAttentionAccounts.length > 0" class="sla-table-wrap" role="region" :aria-label="tt('待处置主号表', 'Attention accounts table')" tabindex="0">
        <table class="sla-table">
          <thead>
            <tr>
              <th>{{ tt("主号", "Account") }}</th>
              <th>{{ tt("状态", "State") }}</th>
              <th>{{ tt("原因", "Reason") }}</th>
              <th>{{ tt("失败 / 探测", "Fails / Probes") }}</th>
              <th>{{ tt("冷却截止", "Cooldown Until") }}</th>
              <th>{{ tt("操作", "Actions") }}</th>
            </tr>
          </thead>
          <tbody>
            <tr v-for="item in filteredAttentionAccounts" :key="item.uid" class="sla-table__row lg-table-row-solid lg-crystal-subrow" data-optical-row="1">
              <td>
                <div class="sla-account-cell">
                  <strong>{{ formatAccountPrimaryLabel(item) }}</strong>
                  <span v-if="resolveReadableAccountEmail(item) && item.account_id > 0" class="sla-account-cell__id">#{{ item.account_id }}</span>
                </div>
              </td>
              <td>
                <span v-if="isLockedSlaRow(item)" class="lg-badge lg-badge--err sla-nowrap sla-badge--locked">{{ tt("账号已封禁（不可自愈）", "Account Locked (Unrecoverable)") }}</span>
                <span v-else class="lg-badge sla-nowrap" :class="resolveStateMeta(item.state).badgeTone">{{ resolveStateMeta(item.state).label }}</span>
              </td>
              <td class="sla-reason-cell"><div>{{ humanizeSlaReason(item) }}</div></td>
              <td>
                <div class="sla-attempt-cell">
                  <span>{{ tt(`失败 ${item.consecutive_failures} · 探测 ${item.probe_attempts}`, `Fails ${item.consecutive_failures} · Probes ${item.probe_attempts}`) }}</span>
                  <span v-if="(item.last_transition_at || item.updated_at) && formatTime(item.last_transition_at || item.updated_at, { seconds: true }) !== '-'" class="sla-attempt-cell__sub">
                    {{ formatTime(item.last_transition_at || item.updated_at, { seconds: true }) }}
                  </span>
                </div>
              </td>
              <td>{{ item.cooldown_until ? formatTime(item.cooldown_until, { seconds: true }) : "-" }}</td>
              <td>
                <div class="sla-row-actions">
                  <template v-if="isLockedSlaRow(item)">
                    <span class="sla-panel__readonly sla-panel__readonly--locked">{{ tt("不可自愈", "Unrecoverable") }}</span>
                    <router-link
                      v-if="item.account_id > 0 && auth.canAccount(item.account_id, 'view')"
                      class="sla-jump-link"
                      :to="{ name: 'account-detail', params: { id: item.account_id } }"
                    >
                      {{ tt("查看账号详情 ↗", "View Account Details ↗") }}
                    </router-link>
                  </template>
                  <template v-else>
                    <el-button
                      v-if="isActionableRow(item) && auth.canAccount(item.account_id, 'manage_account')"
                      size="small"
                      type="primary"
                      plain
                      class="lg-motion-press"
                      :loading="isProbingAccount(item.account_id)"
                      :disabled="loading || isProbingAccount(item.account_id)"
                      @click="handleTriggerProbe(item)"
                    >
                      {{ tt("立即探测", "Probe Now") }}
                    </el-button>
                    <span v-else-if="isActionableRow(item)" class="sla-panel__readonly">{{ tt("仅查看", "View Only") }}</span>
                    <span v-else class="sla-panel__readonly">{{ item.state === "probing" ? tt("探测中", "Probing") : "-" }}</span>
                    <template v-if="item.account_id > 0 && auth.canAccount(item.account_id, 'view')">
                      <router-link class="sla-jump-link" :to="{ name: 'account-detail', params: { id: item.account_id }, query: { action: 'connect_all' } }">{{ tt("修复连接 ↗", "Reconnect ↗") }}</router-link>
                      <router-link class="sla-jump-link" :to="{ name: 'devices', query: { account: String(item.account_id), action: 'open_doctor' } }">{{ tt("设备诊断 ↗", "Diagnostics ↗") }}</router-link>
                      <router-link v-if="item.state === 'manual_required'" class="sla-jump-link is-warn" :to="{ name: 'approvals', query: { account_id: String(item.account_id) } }">{{ tt("待办验证 ↗", "Verifications ↗") }}</router-link>
                    </template>
                  </template>
                </div>
              </td>
            </tr>
          </tbody>
        </table>
      </div>
    </div>

    <div class="sla-transitions">
      <div class="sla-transitions__toolbar">
        <div class="sla-transitions__heading">
          <h4>{{ tt("近 7 天状态跃迁流水（Top 50）", "7-Day State Transitions (Top 50)") }}</h4>
          <span class="sla-transitions__count">{{ filteredTransitions.length }} / {{ summary.recent_transitions.length }}</span>
        </div>
        <div ref="segTrackRef" class="lg-segmented" role="tablist" :aria-label="tt('按自愈状态筛选', 'Filter by self-heal state')">
          <div class="lg-segmented__thumb" :style="thumbStyle" aria-hidden="true" />
          <button
            v-for="opt in filterOptions"
            :key="opt.key"
            type="button"
            role="tab"
            class="lg-segmented__btn"
            :class="{ 'is-active': activeStateFilter === opt.key }"
            :aria-selected="activeStateFilter === opt.key ? 'true' : 'false'"
            :data-seg-active="activeStateFilter === opt.key ? 'true' : 'false'"
            @click="setStateFilter(opt.key)"
          >
            <span>{{ opt.label }}</span>
          </button>
        </div>
      </div>

      <EmptyState
        v-if="!loading && endpointNotReady"
        :title="tt('SLA 遥测待就绪', 'SLA Telemetry Pending')"
        :description="tt('尚无采集样本或风控流转记录。', 'No SLA samples or state transitions recorded yet.')"
      />
      <EmptyState
        v-else-if="!loading && transitionsAgedOut"
        :title="tt('近 7 天窗口内暂无新增状态跃迁流水', 'No new state transitions in the 7-day window')"
        :description="tt('历史跃迁已滑出 7 天窗口，可在上方待处置列表操作。', 'Older transitions aged out of the 7-day window; use the attention list above.')"
      />
      <EmptyState
        v-else-if="!loading && summary.recent_transitions.length === 0"
        :title="tt('近期无风控自愈流转记录', 'No recent self-heal transitions')"
        :description="tt('可见主号均平稳运行，未触发隔离或探测。', 'All visible accounts are running steadily without quarantine events.')"
      />
      <EmptyState
        v-else-if="!loading && filteredTransitions.length === 0"
        :title="tt('当前筛选下无流水记录', 'No transitions match this filter')"
        :description="tt('请切换上方状态筛选查看其他记录。', 'Switch the state filter above to view other transitions.')"
      />
      <template v-else>
        <p class="obs-swipe-hint">{{ t("common.swipeTableHint") }}</p>
        <div class="sla-table-wrap" role="region" :aria-label="tt('状态跃迁流水表', 'State transitions table')" tabindex="0">
          <table class="sla-table">
            <thead>
              <tr>
                <th>{{ tt("主号", "Account") }}</th>
                <th>{{ tt("状态跃迁", "Transition") }}</th>
                <th>{{ tt("触发原因", "Reason") }}</th>
                <th>{{ tt("探测 / 冷却", "Probe / Cooldown") }}</th>
                <th>{{ tt("时间", "Time") }}</th>
                <th>{{ tt("操作", "Actions") }}</th>
              </tr>
            </thead>
            <tbody>
              <tr v-for="row in filteredTransitions" :key="row.uid" class="sla-table__row lg-table-row-solid lg-crystal-subrow" data-optical-row="1">
                <td>
                  <div class="sla-account-cell">
                    <strong>{{ formatAccountPrimaryLabel(row) }}</strong>
                    <span v-if="resolveReadableAccountEmail(row) && row.account_id > 0" class="sla-account-cell__id">#{{ row.account_id }}</span>
                  </div>
                </td>
                <td>
                  <div class="sla-transition-badges">
                    <template v-if="row.from_state">
                      <span class="lg-badge sla-nowrap" :class="resolveStateMeta(row.from_state).badgeTone">{{ resolveStateMeta(row.from_state).shortLabel }}</span>
                      <span class="sla-transition-arrow" aria-hidden="true">→</span>
                    </template>
                    <span v-if="isLockedSlaRow(row)" class="lg-badge lg-badge--err sla-nowrap sla-badge--locked">{{ tt("账号已封禁（不可自愈）", "Account Locked (Unrecoverable)") }}</span>
                    <template v-else>
                      <span class="lg-badge sla-nowrap" :class="resolveStateMeta(row.to_state).badgeTone">{{ resolveStateMeta(row.to_state).label }}</span>
                      <span v-if="row.current_state && row.current_state !== row.to_state" class="lg-badge sla-nowrap" :class="resolveStateMeta(row.current_state).badgeTone">
                        {{ tt("当前·", "Now: ") }}{{ resolveStateMeta(row.current_state).shortLabel }}
                      </span>
                    </template>
                  </div>
                </td>
                <td class="sla-reason-cell">{{ humanizeSlaReason(row) }}</td>
                <td>
                  <div class="sla-attempt-cell">
                    <span>{{ tt(`第 ${row.probe_attempts} 次`, `Attempt #${row.probe_attempts}`) }}</span>
                    <span v-if="row.next_probe_at && formatTime(row.next_probe_at, { seconds: true }) !== '-'" class="sla-attempt-cell__sub">
                      {{ tt("冷却至", "Until") }} {{ formatTime(row.next_probe_at, { seconds: true }) }}
                    </span>
                  </div>
                </td>
                <td>{{ row.occurred_at ? formatTime(row.occurred_at, { seconds: true }) : "-" }}</td>
                <td>
                  <div class="sla-row-actions">
                    <template v-if="isLockedSlaRow(row)">
                      <span class="sla-panel__readonly sla-panel__readonly--locked">{{ tt("不可自愈", "Unrecoverable") }}</span>
                      <router-link
                        v-if="row.account_id > 0 && auth.canAccount(row.account_id, 'view')"
                        class="sla-jump-link"
                        :to="{ name: 'account-detail', params: { id: row.account_id } }"
                      >
                        {{ tt("查看账号详情 ↗", "View Account Details ↗") }}
                      </router-link>
                    </template>
                    <template v-else>
                      <el-button
                        v-if="isActionableRow(row) && auth.canAccount(row.account_id, 'manage_account')"
                        size="small"
                        type="primary"
                        plain
                        class="lg-motion-press"
                        :loading="isProbingAccount(row.account_id)"
                        :disabled="loading || isProbingAccount(row.account_id)"
                        @click="handleTriggerProbe(row)"
                      >
                        {{ tt("立即探测", "Probe Now") }}
                      </el-button>
                      <span v-else-if="isActionableRow(row)" class="sla-panel__readonly">{{ tt("仅查看", "View Only") }}</span>
                      <span v-else class="sla-panel__readonly">{{ resolveTransitionEffectiveState(row) === "probing" ? tt("探测中", "Probing") : "-" }}</span>
                      <template v-if="row.account_id > 0 && auth.canAccount(row.account_id, 'view')">
                        <router-link class="sla-jump-link" :to="{ name: 'account-detail', params: { id: row.account_id }, query: { action: 'connect_all' } }">{{ tt("修复连接 ↗", "Reconnect ↗") }}</router-link>
                        <router-link class="sla-jump-link" :to="{ name: 'devices', query: { account: String(row.account_id), action: 'open_doctor' } }">{{ tt("设备诊断 ↗", "Diagnostics ↗") }}</router-link>
                      </template>
                    </template>
                  </div>
                </td>
              </tr>
            </tbody>
          </table>
        </div>
      </template>
    </div>

    <details class="sla-advanced-collapse lg-crystal-subrow" data-testid="sla-advanced-diagnostics">
      <summary>{{ tt("高级诊断（指标字段与原始原因码）", "Advanced Diagnostics (Fields & Raw Codes)") }}</summary>
      <div class="sla-advanced-collapse__body">
        <div class="sla-advanced-collapse__metrics">
          <span>24h SLA: <code>windows["24h"].availability_pct</code></span>
          <span>7d SLA: <code>windows["7d"].availability_pct</code></span>
          <span>P95: <code>p95_delivery_ms</code></span>
          <span>{{ tt("自愈率：", "Heal Rate: ") }}<code>self_heal_success_rate_pct</code></span>
        </div>
        <div v-if="rawReasonMappings.length > 0" class="sla-advanced-collapse__codes">
          <strong>{{ tt("原始原因码：", "Raw codes: ") }}</strong>
          <span v-for="entry in rawReasonMappings" :key="entry.key" class="sla-advanced-code-chip">{{ entry.accountLabel }} → <code>{{ entry.code }}</code></span>
        </div>
      </div>
    </details>
  </section>
</template>

<script setup>
import { Refresh } from "@element-plus/icons-vue";
import { ElMessage } from "element-plus";
import { computed, onBeforeUnmount, onMounted, ref } from "vue";

import {
  createSlaSelfHealPanelState,
  formatDeliveryLatencyMs,
  formatSlaPercent,
  getSelfHealStateMeta,
  resolveTransitionEffectiveState,
} from "../../api/admin.js";
import { humanizeSlaReasonCode, isSelfHealAccountLocked } from "../../api/admin/slaSelfHealModel.js";
import { useLiquidSegmented, useLiquidStagger, vLiquidSpecular } from "../../composables/useLiquidMotion.js";
import { useI18n as _useI18n } from "../../i18n/index.js";
import { useAuth } from "../../stores/auth.js";
import { formatTime } from "../../utils/format.js";
import {
  fetchEnrichedSystemSlaSummary,
  resolveSlaWindowDisplay,
} from "../../utils/slaSelfHealModel.js";
import EmptyState from "../EmptyState.vue";
import RequestAlert from "../RequestAlert.vue";

const _i18n = typeof _useI18n === "function" ? _useI18n() : null;
const t = _i18n ? _i18n.t : (k) => k;
const tt = _i18n ? _i18n.tt : (zh) => zh;
const isEnglish = _i18n ? _i18n.isEnglish : { value: false };

const auth = useAuth();
const segTrackRef = ref(null);

const filterOptions = computed(() => [
  { key: "all", label: tt("全部", "All") },
  { key: "healthy", label: tt("健康", "Healthy") },
  { key: "quarantined", label: tt("隔离中", "Quarantined") },
  { key: "probing", label: tt("探测中", "Probing") },
  { key: "manual_required", label: tt("需人工", "Manual") },
]);

const panel = createSlaSelfHealPanelState({
  auth,
  fetchSummary: typeof fetchEnrichedSystemSlaSummary === "function" ? fetchEnrichedSystemSlaSummary : undefined,
  notifySuccess: (msg) => ElMessage.success(msg),
  notifyWarning: (msg) => ElMessage.warning(msg),
  notifyError: (msg) => ElMessage.error(msg),
});

const {
  loading, stale, endpointNotReady, error, activeStateFilter, summary, canViewSla, stateCards,
  attentionAccounts, filteredAttentionAccounts, hasAttentionAccounts, transitionsAgedOut,
  postureBadgeTone, postureBadgeText, filteredTransitions, isActionableRow, isProbingAccount,
  setStateFilter, loadSlaSummary, handleTriggerProbe, dispose,
} = panel;

const { thumbStyle } = useLiquidSegmented(segTrackRef, activeStateFilter);

function resolveStateMeta(state) {
  void isEnglish.value;
  return getSelfHealStateMeta(state);
}

function isLockedSlaRow(row) {
  return isSelfHealAccountLocked(row);
}

const localizedStateCards = computed(() => {
  void isEnglish.value;
  return stateCards.value.map((card) => {
    const meta = getSelfHealStateMeta(card.key);
    return { ...card, label: meta.label, shortLabel: meta.shortLabel };
  });
});

const localizedPostureBadge = computed(() => {
  void isEnglish.value;
  const raw = String(postureBadgeText.value || "");
  if (!isEnglish.value || !/[\u4e00-\u9fff]/.test(raw)) return raw;
  const counts = summary.value?.state_counts || {};
  if ((counts.manual_required || 0) > 0) return `${counts.manual_required} Manual Required`;
  if ((counts.quarantined || 0) + (counts.probing || 0) > 0) return `Self-Healing (${(counts.quarantined || 0) + (counts.probing || 0)})`;
  if (endpointNotReady.value) return "Telemetry Pending";
  if ((counts.total || 0) === 0) return "No Visible Accounts";
  return "All Accounts Healthy";
});

function fallbackSlaWin(winObj = {}) {
  const pct = winObj?.availability_pct;
  const has = typeof pct === "number" && Number.isFinite(pct);
  return {
    hasAvailability: has,
    availabilityPct: has ? pct : null,
    valueText: has ? formatSlaPercent(pct) : "--",
    subText: "",
    basisText: "",
    badgeText: "",
    badgeTone: "lg-badge--neutral",
  };
}
const window24hDisplay = computed(() => {
  void isEnglish.value;
  return typeof resolveSlaWindowDisplay === "function"
    ? resolveSlaWindowDisplay(summary.value, "24h")
    : fallbackSlaWin(summary.value?.windows?.["24h"]);
});

const window7dDisplay = computed(() => {
  void isEnglish.value;
  return typeof resolveSlaWindowDisplay === "function"
    ? resolveSlaWindowDisplay(summary.value, "7d")
    : fallbackSlaWin(summary.value?.windows?.["7d"]);
});

function humanizeSlaReason(rowOrReason) {
  void isEnglish.value;
  const mapCode = typeof humanizeSlaReasonCode === "function" ? humanizeSlaReasonCode : (_c, fb) => fb;
  if (rowOrReason && typeof rowOrReason === "object") {
    const code = String(rowOrReason.reason_code || rowOrReason.last_error_code || "").trim();
    if (code) {
      const mapped = mapCode(code, "");
      if (mapped) return mapped;
    }
    return humanizeSlaReason(rowOrReason.reason);
  }
  const val = String(rowOrReason ?? "").trim();
  if (!val || val === "-") return "-";
  if (/^[a-z0-9_.:-]+$/i.test(val)) {
    return mapCode(val, tt("上游未归类状态（见底部高级诊断）", "Unclassified upstream code (see diagnostics below)"));
  }
  if (isEnglish.value && /[\u4e00-\u9fff]/.test(val)) {
    return "Channel anomaly or cooldown protection triggered";
  }
  return val;
}

const rawReasonMappings = computed(() => {
  const out = [], seen = new Set();
  for (const row of [...attentionAccounts.value, ...(summary.value?.recent_transitions || [])]) {
    const code = String(row?.reason_code || row?.last_error_code || "").trim();
    if (!code) continue;
    const key = `${row.account_id || 0}:${code}`;
    if (seen.has(key)) continue;
    seen.add(key);
    out.push({ key, accountLabel: formatAccountPrimaryLabel(row), code });
    if (out.length >= 20) break;
  }
  return out;
});

function availabilityToneClass(pct) {
  if (pct === null || pct === undefined) return "";
  if (pct < 95) return "is-danger";
  if (pct < 99) return "is-warn";
  return "is-ok";
}

function toggleCardFilter(stateKey) {
  setStateFilter(activeStateFilter.value === stateKey ? "all" : stateKey);
}

function resolveReadableAccountEmail(row) {
  const candidate = String(row?.account_email || row?.email || "").trim();
  if (!candidate || candidate === "-" || /^(?:(?:主号|账号|Account)\s*)?#\d+$/i.test(candidate)) return "";
  return candidate;
}

function formatAccountPrimaryLabel(row) {
  const email = resolveReadableAccountEmail(row);
  if (email) return email;
  const id = Number(row?.account_id);
  return Number.isInteger(id) && id > 0 ? tt(`账号 #${id}`, `Account #${id}`) : "-";
}

defineExpose({ reload: loadSlaSummary });
onMounted(() => { void loadSlaSummary(); });
onBeforeUnmount(() => { dispose(); });
</script>

<style scoped>
.sla-panel { padding: 16px 18px; display: grid; gap: 14px; font-variant-numeric: tabular-nums lining-nums; }
.sla-panel__head { display: flex; justify-content: space-between; align-items: flex-start; gap: 12px; flex-wrap: wrap; }
.sla-panel__title-row { display: flex; align-items: center; flex-wrap: wrap; gap: 8px; margin-bottom: 4px; }
.sla-panel__title-row h3 { margin: 0; font-size: 15px; font-weight: 650; color: var(--lg-text-strong); }
.sla-panel__actions, .sla-toolbar-right { display: flex; align-items: center; gap: 8px; flex-wrap: wrap; }
.sla-nowrap, .sla-sample-badge { white-space: nowrap; }
.obs-swipe-hint { margin: 0; font-size: 12px; color: var(--lg-text-subtle); }
.sla-kpis { display: grid; grid-template-columns: repeat(auto-fit, minmax(195px, 1fr)); gap: 10px; }
.sla-kpi { padding: 12px 14px; border-radius: var(--lg-radius-sm); display: grid; gap: 5px; }
.sla-kpi__head { display: flex; align-items: center; justify-content: space-between; gap: 6px; flex-wrap: wrap; }
.sla-kpi__label { font-size: 12px; font-weight: 600; color: var(--lg-text-subtle); }
.sla-kpi__value { font-size: clamp(1.45rem, 1.85vw, 1.8rem); font-weight: 720; line-height: 1.15; letter-spacing: -0.02em; color: var(--lg-text-strong); }
.sla-kpi__value.is-ok { color: var(--lg-ok-fg); }
.sla-kpi__value.is-warn { color: var(--lg-warn-fg); }
.sla-kpi__value.is-danger { color: var(--lg-err-fg); }
.sla-kpi__value--latency { display: flex; align-items: baseline; flex-wrap: wrap; gap: 6px; }
.sla-kpi__raw-ms { font-size: 12px; font-weight: 560; letter-spacing: 0; color: var(--lg-text-subtle); }
.sla-kpi__sub { font-size: 12px; color: var(--lg-text-subtle); }
.sla-kpi__basis { font-size: 11px; line-height: 1.45; color: var(--lg-text-subtle); }
.sla-kpi__backfill { font-size: 11px; line-height: 1.45; color: var(--lg-info-fg); }
.sla-states { display: grid; grid-template-columns: repeat(auto-fit, minmax(180px, 1fr)); gap: 10px; }
.sla-state-tile { text-align: left; padding: 11px 13px; border-radius: var(--lg-radius-sm); display: grid; gap: 7px; cursor: pointer; color: var(--lg-text-strong); }
.sla-state-tile:hover { background: var(--lg-row-hover-bg); }
.sla-state-tile.is-selected { border-color: var(--primary); background: var(--lg-row-hover-bg); }
.sla-state-tile__top { display: flex; align-items: center; justify-content: space-between; gap: 8px; }
.sla-state-tile__pct { font-size: 12px; font-weight: 600; color: var(--lg-text-subtle); }
.sla-state-tile__count { font-size: 20px; font-weight: 700; line-height: 1.15; color: var(--lg-text-strong); }
.sla-state-tile__bar { height: 5px; border-radius: var(--lg-radius-pill); background: var(--lg-track-bg); overflow: hidden; }
.sla-state-tile__bar-fill { height: 100%; border-radius: inherit; transition: width var(--lg-dur-state) var(--lg-ease-smooth); }
.sla-state-tile__bar-fill.is-healthy { background: var(--success); }
.sla-state-tile__bar-fill.is-quarantined { background: var(--warning); }
.sla-state-tile__bar-fill.is-probing { background: var(--primary); }
.sla-state-tile__bar-fill.is-manual_required { background: var(--danger); }
.sla-transitions { display: grid; gap: 10px; padding-top: 8px; border-top: 1px solid var(--lg-row-border); }
.sla-attention__note { margin: 0; padding: 9px 12px; font-size: 12px; color: var(--lg-text-subtle); border: 1px solid var(--lg-row-border); border-radius: var(--lg-radius-xs); -webkit-backdrop-filter: none !important; backdrop-filter: none !important; }
.sla-transitions__toolbar { display: flex; align-items: center; justify-content: space-between; flex-wrap: wrap; gap: 10px; }
.sla-transitions__heading { display: flex; align-items: baseline; gap: 8px; }
.sla-transitions__heading h4 { margin: 0; font-size: 14px; font-weight: 650; color: var(--lg-text-strong); }
.sla-transitions__count { font-size: 12px; color: var(--lg-text-subtle); }
.sla-table-wrap { overflow-x: auto; max-width: 100%; }
.sla-table { width: 100%; min-width: 720px; border-collapse: separate; border-spacing: 0 6px; font-size: 13px; }
.sla-table th { text-align: left; padding: 6px 10px; font-size: 12px; font-weight: 600; color: var(--lg-text-subtle); white-space: nowrap; }
.sla-table__row { -webkit-backdrop-filter: none !important; backdrop-filter: none !important; transition: background-color 160ms var(--lg-ease-out); }
.sla-table__row:hover { background: var(--lg-row-hover-bg); }
.sla-table__row td { padding: 10px; border-top: 1px solid var(--lg-row-border); border-bottom: 1px solid var(--lg-row-border); color: var(--lg-text-body); vertical-align: middle; }
.sla-table__row td:first-child { border-left: 1px solid var(--lg-row-border); border-radius: var(--lg-radius-xs) 0 0 var(--lg-radius-xs); color: var(--lg-text-strong); }
.sla-table__row td:last-child { border-right: 1px solid var(--lg-row-border); border-radius: 0 var(--lg-radius-xs) var(--lg-radius-xs) 0; }
.sla-account-cell { display: flex; align-items: baseline; gap: 6px; flex-wrap: wrap; }
.sla-account-cell__id, .sla-transition-arrow, .sla-attempt-cell__sub, .sla-panel__readonly { font-size: 12px; color: var(--lg-text-subtle); }
.sla-panel__readonly--locked { color: var(--lg-err-fg, #dc2626); font-weight: 600; }
.sla-badge--locked { font-weight: 650; }
.sla-transition-badges { display: inline-flex; align-items: center; gap: 6px; flex-wrap: wrap; }
.sla-reason-cell { max-width: 280px; word-break: break-word; }
.sla-attempt-cell { display: grid; gap: 2px; }
.sla-row-actions { display: inline-flex; align-items: center; gap: 8px; flex-wrap: wrap; }
.sla-jump-link { font-size: 12px; font-weight: 600; color: var(--primary); text-decoration: none; white-space: nowrap; }
.sla-jump-link:hover { text-decoration: underline; }
.sla-jump-link.is-warn { color: var(--lg-warn-fg); }
.sla-transitions :deep(.empty-state) { display: grid; grid-template-columns: auto minmax(0, 1fr); align-items: center; text-align: left; padding: 14px 18px; gap: 4px 14px; min-height: 0; }
.sla-transitions :deep(.empty-state__halo) { grid-row: 1 / span 2; width: 38px; height: 38px; margin: 0; }
.sla-transitions :deep(.empty-state__title) { margin-top: 0; }
.sla-transitions :deep(.empty-state p) { margin: 0; }
.sla-advanced-collapse { padding: 10px 13px; border-radius: var(--lg-radius-xs); border: 1px dashed var(--lg-row-border); font-size: 12px; color: var(--lg-text-subtle); }
.sla-advanced-collapse summary { cursor: pointer; font-weight: 600; color: var(--lg-text-body); user-select: none; }
.sla-advanced-collapse__body { margin-top: 8px; display: grid; gap: 6px; }
.sla-advanced-collapse__metrics, .sla-advanced-collapse__codes { display: flex; flex-wrap: wrap; gap: 6px 14px; align-items: center; }
.sla-advanced-code-chip { padding: 2px 8px; border-radius: var(--lg-radius-pill); background: transparent; border: 1px solid var(--lg-row-border); color: var(--lg-text-body); }
@media (max-width: 640px) { .sla-panel { padding: 14px; } }
</style>
