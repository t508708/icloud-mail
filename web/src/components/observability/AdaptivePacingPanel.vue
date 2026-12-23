<template>
  <div class="pacing-panel page-stack" :aria-label="t('obsSec.pacingTitle')">
    <RequestAlert v-if="error" :error="error" closable @close="error = null" />

    <section v-liquid-specular class="lg-crystal-panel lg-conic-rim lg-surface lg-tier-2 lg-motion-enter pacing-card" :style="useLiquidStagger(0)">
      <div class="pacing-card__head">
        <div>
          <h3>{{ t("obsSec.pacingTitle") }}</h3>
          <p class="field-help">
            {{ t("obsSec.pacingSubtitle") }}
            <template v-if="model.checked_at && formatTime(model.checked_at, { seconds: true }) !== '-'">
              · {{ tt("采集于", "Checked") }} {{ formatTime(model.checked_at, { seconds: true }) }}
            </template>
          </p>
        </div>
        <div class="pacing-card__actions lg-tabular">
          <span class="lg-badge lg-badge--info pacing-nowrap">{{ t("obsSec.avgHealthScore") }} {{ model.summary.average_health_score }}</span>
          <el-button size="small" :loading="loading" @click="loadPacing">{{ tt("刷新节拍", "Refresh") }}</el-button>
        </div>
      </div>

      <div class="pacing-toolbar" role="region" :aria-label="tt('节拍档位筛选', 'Filter by pacing tier')">
        <div class="pacing-pills lg-tabular" role="group" :aria-label="tt('按节拍档位筛选主号', 'Filter accounts by tier')">
          <button
            type="button"
            class="pacing-pill lg-crystal-subrow lg-motion-press"
            :class="{ 'is-active': selectedTier === 'all' }"
            :aria-pressed="selectedTier === 'all'"
            @click="selectTier('all')"
          >
            <span class="pacing-pill__label">{{ tt("全部账号", "All Accounts") }}</span>
            <strong class="pacing-pill__count">{{ model.summary.total }}</strong>
          </button>

          <button
            v-for="capsule in tierCapsules"
            :key="capsule.tier"
            type="button"
            class="pacing-pill lg-crystal-subrow lg-motion-press"
            :class="[`pacing-pill--${capsule.tier}`, { 'is-active': selectedTier === capsule.tier }]"
            :aria-pressed="selectedTier === capsule.tier"
            @click="selectTier(capsule.tier)"
          >
            <span class="pacing-pill__dot" aria-hidden="true" />
            <span class="pacing-pill__label">{{ capsule.label }}</span>
            <code class="pacing-pill__mult">{{ capsule.multiplierLabel }}</code>
            <strong class="pacing-pill__count">{{ capsule.count }}</strong>
          </button>
        </div>

        <div class="pacing-search">
          <el-input
            v-model="searchQuery"
            size="small"
            clearable
            :placeholder="tt('搜索账号邮箱、#ID、节律档位或原因说明…', 'Search email, #ID, tier, or reason…')"
            :aria-label="tt('搜索账号节拍', 'Search account pacing')"
          />
        </div>
      </div>

      <p v-if="!canViewAnyPacing" class="pacing-permission-note lg-crystal-subrow" role="status">
        {{ tt("当前角色暂无任何主号查看权限。", "Insufficient permissions to view account pacing.") }}
      </p>

      <EmptyState
        v-else-if="!loading && filteredItems.length === 0"
        :title="hasActiveFilter ? tt('无匹配主号', 'No matching accounts') : tt('暂无主号节拍数据', 'No pacing telemetry yet')"
        :description="
          hasActiveFilter
            ? tt('请重置筛选条件后重试。', 'Reset filters or clear search keywords to view all accounts.')
            : tt('接入主号并产生同步调度后将在此展示健康分与动态间隔。', 'Connect an account and run sync to see live health scores and intervals.')
        "
      >
        <el-button v-if="hasActiveFilter" size="small" @click="resetFilters">{{ tt("重置筛选", "Reset Filters") }}</el-button>
      </EmptyState>

      <template v-else>
        <p class="obs-swipe-hint">{{ t("common.swipeTableHint") }}</p>
        <div class="pacing-table-wrap" role="region" :aria-label="tt('主号自适应节拍列表', 'Adaptive pacing table')" tabindex="0">
          <table class="pacing-table lg-tabular">
            <thead>
              <tr>
                <th>{{ t("obsSec.colAccount") }}</th>
                <th>{{ t("obsSec.colHealthScore") }}</th>
                <th>{{ t("obsSec.colTier") }}</th>
                <th>{{ t("obsSec.colEffectiveInterval") }}</th>
                <th>{{ t("obsSec.colWindow24h") }}</th>
                <th>{{ t("obsSec.colReason") }}</th>
                <th v-if="showActionsColumn">{{ t("obsSec.colMode") }}</th>
              </tr>
            </thead>
            <tbody>
              <tr v-for="row in filteredItems" :key="row.account_id || row.email" class="pacing-row lg-table-row-solid lg-crystal-subrow" data-optical-row="1">
                <td>
                  <div class="pacing-account">
                    <strong class="pacing-account__email">{{ formatPacingAccountLabel(row) }}</strong>
                    <div class="pacing-account__sub">
                      <span v-if="row.account_id > 0 && resolvePacingAccountEmail(row)" class="pacing-account__id">#{{ row.account_id }}</span>
                      <span class="lg-badge pacing-mode-badge pacing-nowrap" :class="row.mode === 'pinned_cautious' ? 'lg-badge--warn' : 'lg-badge--info'">
                        {{ row.mode_label }}
                      </span>
                      <template v-if="row.account_id > 0">
                        <router-link class="pacing-jump-link" :to="{ name: 'account-detail', params: { id: row.account_id } }">{{ tt("详情 ↗", "Account ↗") }}</router-link>
                        <router-link v-if="row.rate_limited_24h > 0 || resolvePacingTier(row) === 'cooldown' || resolvePacingTier(row) === 'cautious'" class="pacing-jump-link is-warn" :to="{ name: 'account-edit', params: { id: row.account_id }, query: { focus: 'proxy' } }">{{ tt("独立代理 ↗", "Proxy ↗") }}</router-link>
                        <router-link v-if="row.challenges_24h > 0" class="pacing-jump-link is-warn" :to="{ name: 'approvals', query: { account_id: String(row.account_id) } }">{{ tt("待办验证 ↗", "Verify ↗") }}</router-link>
                      </template>
                    </div>
                  </div>
                </td>

                <td class="pacing-score-cell">
                  <div
                    class="pacing-meter"
                    role="progressbar"
                    :aria-label="`${formatPacingAccountLabel(row)} ${t('obsSec.colHealthScore')}`"
                    :aria-valuenow="row.health_score"
                    aria-valuemin="0"
                    aria-valuemax="100"
                  >
                    <div class="pacing-meter__track">
                      <div class="pacing-meter__fill lg-motion-state" :class="row.bar_class" :style="{ width: `${row.health_score}%` }" />
                    </div>
                    <span class="pacing-meter__value">{{ row.health_score }} / 100</span>
                  </div>
                </td>

                <td>
                  <span class="lg-badge lg-motion-state pacing-nowrap" :class="row.badge_class">
                    {{ row.tier_label }} · {{ row.effective_multiplier_text || row.interval_multiplier_text }}
                  </span>
                </td>

                <td>
                  <div class="pacing-interval-cell">
                    <strong class="pacing-interval">
                      {{ row.effective_interval_text || formatRecommendedIntervalSeconds(row.effective_interval_seconds || row.recommended_interval_seconds) }}
                    </strong>
                    <small v-if="row.health_interval_hint" class="pacing-health-hint">{{ row.health_interval_hint }}</small>
                  </div>
                </td>

                <td>
                  <div class="pacing-window-counts">
                    <span :class="row.success_24h > 0 ? 'pacing-count-ok' : 'pacing-count-muted'">{{ row.success_24h > 0 ? tt(`建号 ${row.success_24h}`, `Created ${row.success_24h}`) : tt("无建号", "0 created") }}</span>
                    <span class="pacing-count-sep">/</span>
                    <span :class="row.rate_limited_24h > 0 ? 'pacing-count-err' : 'pacing-count-muted'">{{ tt(`限流 ${row.rate_limited_24h}`, `429s ${row.rate_limited_24h}`) }}</span>
                    <span v-if="row.challenges_24h > 0" class="pacing-count-warn">· {{ tt(`验证 ${row.challenges_24h}`, `2FA ${row.challenges_24h}`) }}</span>
                    <span v-if="resolvePacingWindowAnomalyBadge(row)" class="pacing-count-anomaly">{{ resolvePacingWindowAnomalyBadge(row) }}</span>
                  </div>
                </td>

                <td class="pacing-reason-cell">
                  <span v-if="resolvePacingProtectionReasonBadge(row)" class="lg-badge lg-badge--warn pacing-protection-badge">
                    {{ resolvePacingProtectionReasonBadge(row) }}
                  </span>
                  <span class="pacing-reason-text">{{ row.reason_label }}</span>
                  <small v-if="row.cooldown_until && formatTime(row.cooldown_until, { seconds: true }) !== '-'" class="pacing-cooldown-note">
                    {{ tt("冷却至", "Cooldown until") }} {{ formatTime(row.cooldown_until, { seconds: true }) }}
                  </small>
                </td>

                <td v-if="showActionsColumn" class="pacing-actions-cell">
                  <div v-if="canManageAccountPacing(row)" class="pacing-actions">
                    <el-button
                      size="small"
                      :type="row.mode === 'auto' ? 'primary' : 'default'"
                      plain
                      :loading="updatingModeMap[row.account_id] === 'auto'"
                      :disabled="Boolean(updatingModeMap[row.account_id]) || row.mode === 'auto'"
                      @click="changeAccountMode(row, 'auto')"
                    >
                      {{ tt("自动学习", "Auto") }}
                    </el-button>
                    <el-button
                      size="small"
                      :type="row.mode === 'pinned_cautious' ? 'warning' : 'default'"
                      plain
                      :loading="updatingModeMap[row.account_id] === 'pinned_cautious'"
                      :disabled="Boolean(updatingModeMap[row.account_id]) || row.mode === 'pinned_cautious'"
                      @click="changeAccountMode(row, 'pinned_cautious')"
                    >
                      {{ tt("锁定谨慎", "Pin Cautious") }}
                    </el-button>
                    <el-button
                      size="small"
                      plain
                      :loading="updatingModeMap[row.account_id] === 'reset_window'"
                      :disabled="Boolean(updatingModeMap[row.account_id])"
                      @click="changeAccountMode(row, 'reset_window')"
                    >
                      {{ tt("重置统计窗口", "Reset Window") }}
                    </el-button>
                  </div>
                  <span v-else class="pacing-readonly-tag">{{ tt("只读", "Read-Only") }}</span>
                </td>
              </tr>
            </tbody>
          </table>
        </div>
      </template>

      <small v-if="canViewAnyPacing && !showActionsColumn" class="field-help pacing-readonly-footer">
        {{ tt("当前为只读权限；具备主号管理权限的角色可切换节拍模式或重置窗口。", "Read-only view; account managers can switch pacing modes or reset windows.") }}
      </small>
    </section>
  </div>
</template>

<script setup>
import { computed, onBeforeUnmount, onMounted, reactive, ref, watch } from "vue";
import { ElMessage } from "element-plus";

import {
  PACING_MODE_META,
  PACING_TIERS,
  PACING_TIER_META,
  filterAdaptivePacingItems,
  getSystemAdaptivePacing,
  normalizePacingTier,
  normalizeSystemAdaptivePacing,
  updateAccountPacingMode,
} from "../../api/admin.js";
import { getPacingModeMeta, getPacingTierMeta } from "../../api/admin/adaptivePacing.js";
import { useLiquidStagger, vLiquidSpecular } from "../../composables/useLiquidMotion.js";
import { useI18n as _useI18n } from "../../i18n/index.js";
import { useAuth } from "../../stores/auth.js";
import { createLatestRequestGate } from "../../utils/asyncState.js";
import { formatTime } from "../../utils/format.js";
import EmptyState from "../EmptyState.vue";
import RequestAlert from "../RequestAlert.vue";

const _i18n = typeof _useI18n === "function" ? _useI18n() : null;
const t = _i18n ? _i18n.t : (k) => k;
const tt = _i18n ? _i18n.tt : (zh) => zh;
const isEnglish = _i18n ? _i18n.isEnglish : { value: false };

const auth = useAuth();
const loading = ref(false);
const error = ref(null);
const selectedTier = ref("all");
const searchQuery = ref("");
const rawPayload = ref({});
const model = ref(normalizeSystemAdaptivePacing({}));
const updatingModeMap = reactive({});
const loadGate = createLatestRequestGate();

let isAlive = true;
let loadAbortCtrl = null;
const modeAbortControllers = new Map();

if (typeof watch === "function") {
  watch(() => isEnglish.value, () => { model.value = normalizeSystemAdaptivePacing(rawPayload.value); });
}

const canViewAnyPacing = computed(() => {
  if (typeof auth?.canAnyAccount === "function") return Boolean(auth.canAnyAccount("view"));
  return Boolean(auth?.can?.("view"));
});

function canManageAccountPacing(row) {
  if (!row || !Number.isInteger(Number(row.account_id)) || Number(row.account_id) <= 0) return false;
  return Boolean(auth.canAccount(row.account_id, "manage_account"));
}

const showActionsColumn = computed(() => model.value.items.some((row) => canManageAccountPacing(row)));

const tierCapsules = computed(() => {
  void isEnglish.value;
  return PACING_TIERS.map((tier) => {
    const meta = typeof getPacingTierMeta === "function" ? getPacingTierMeta(tier) : PACING_TIER_META[tier];
    return {
      tier,
      label: meta.label,
      multiplierLabel: meta.multiplierLabel,
      count: model.value.summary[tier] ?? 0,
    };
  });
});

const hasActiveFilter = computed(() => selectedTier.value !== "all" || Boolean(String(searchQuery.value || "").trim()));

const filteredItems = computed(() =>
  filterAdaptivePacingItems(model.value.items, {
    tier: selectedTier.value,
    query: searchQuery.value,
  }),
);

function selectTier(tier) {
  const clean = String(tier ?? "all").trim().toLowerCase();
  if (clean === "all") {
    selectedTier.value = "all";
    return;
  }
  const normalized = normalizePacingTier(clean);
  selectedTier.value = selectedTier.value === normalized ? "all" : normalized;
}

function resetFilters() {
  selectedTier.value = "all";
  searchQuery.value = "";
}

function resolvePacingAccountEmail(row) {
  const candidate = String(row?.account_email || row?.email || "").trim();
  if (!candidate || candidate === "-" || /^(?:(?:主号|账号|Account)\s*)?#\d+$/i.test(candidate)) return "";
  return candidate;
}

function formatPacingAccountLabel(row) {
  const email = resolvePacingAccountEmail(row);
  if (email) return email;
  const id = Number(row?.account_id);
  return Number.isInteger(id) && id > 0 ? tt(`账号 #${id}`, `Account #${id}`) : "-";
}

function formatRecommendedIntervalSeconds(value) {
  const sec = Math.trunc(Number(value) || 0);
  if (sec <= 0) return tt("默认基线", "Default baseline");
  if (sec < 60) return `${sec}s`;
  if (sec < 3600) {
    const mins = (sec / 60).toFixed(1).replace(/\.0$/, "");
    return `${mins}m (${sec}s)`;
  }
  const hours = (sec / 3600).toFixed(1).replace(/\.0$/, "");
  return `${hours}h (${sec}s)`;
}

function resolvePacingTier(row) {
  return String(row?.pacing_tier || row?.tier || "standard").trim().toLowerCase();
}

function resolvePacingAnomalyCount(row) {
  const failures24h = Number(row?.failures_24h ?? row?.sync_failures_24h ?? row?.last_24h?.sync_failure_count ?? 0) || 0;
  const consecutiveErrors = Number(row?.consecutive_errors ?? row?.consecutive_failures ?? 0) || 0;
  if (failures24h > 0) return Math.trunc(failures24h);
  if (consecutiveErrors > 0) return Math.trunc(consecutiveErrors);
  return 0;
}

function hasNon429ReasonCode(row) {
  const code = String(row?.reason_code || "").trim();
  if (!code || /^(?:healthy|ok|normal|standard|accelerated|auto|none)$/i.test(code)) return false;
  return !/(?:^|_)(?:429|rate_limit|rate_limited|throttle|throttled)(?:$|_)/i.test(code);
}

function isNon429ProtectivePacing(row) {
  if ((Number(row?.rate_limited_24h) || 0) > 0) return false;
  const tier = resolvePacingTier(row);
  const syncFailed = String(row?.last_sync_status || "").trim().toLowerCase() === "failed";
  return tier === "cautious" || tier === "cooldown" || resolvePacingAnomalyCount(row) > 0 || syncFailed || hasNon429ReasonCode(row);
}

function resolvePacingWindowAnomalyBadge(row) {
  const anomalyCount = resolvePacingAnomalyCount(row);
  if ((Number(row?.rate_limited_24h) || 0) === 0 && anomalyCount > 0) return tt(`· 异常 ${anomalyCount}`, `· ${anomalyCount} errors`);
  if (!isNon429ProtectivePacing(row)) return "";
  const syncFailed = String(row?.last_sync_status || "").trim().toLowerCase() === "failed";
  if (row?.mode === "pinned_cautious" && !syncFailed && !hasNon429ReasonCode(row) && !(Number(row?.last_7d?.sync_failure_count) > 0)) {
    return tt("· 锁定谨慎保护", "· Pinned cautious");
  }
  if ((Number(row?.challenges_24h) || 0) > 0 && !syncFailed && !hasNon429ReasonCode(row)) return "";
  return tt("· 通道连续异常保护", "· Channel error guard");
}

function resolvePacingProtectionReasonBadge(row) {
  if (!isNon429ProtectivePacing(row)) return "";
  const anomalyCount = resolvePacingAnomalyCount(row);
  const syncFailed = String(row?.last_sync_status || "").trim().toLowerCase() === "failed";
  if (anomalyCount > 0) return tt(`通道连续异常保护（异常 ${anomalyCount}）· 非 429 限流`, `Channel error guard (${anomalyCount} errors) · non-429`);
  if (syncFailed || hasNon429ReasonCode(row) || Number(row?.last_7d?.sync_failure_count) > 0) {
    return tt("通道连续异常保护 · 非 429 限流", "Channel error guard · non-429");
  }
  if (row?.mode === "pinned_cautious") return tt("手动锁定谨慎保护 · 非 429 限流", "Pinned cautious guard · non-429");
  if ((Number(row?.challenges_24h) || 0) > 0) return tt("二次验证挑战保护 · 非 429 限流", "2FA challenge guard · non-429");
  return tt("通道连续异常保护 · 非 429 限流", "Channel error guard · non-429");
}

async function loadPacing() {
  if (!canViewAnyPacing.value) {
    rawPayload.value = {};
    model.value = normalizeSystemAdaptivePacing({});
    loading.value = false;
    return;
  }
  const ticket = loadGate.begin("adaptive-pacing-load");
  loadAbortCtrl?.abort();
  const ctrl = new AbortController();
  loadAbortCtrl = ctrl;
  loading.value = true;
  error.value = null;
  try {
    const nextModel = await getSystemAdaptivePacing({}, { signal: ctrl.signal });
    if (isAlive && !ctrl.signal.aborted && loadGate.isCurrent(ticket)) {
      rawPayload.value = { checked_at: nextModel.checked_at, items: nextModel.items };
      model.value = nextModel;
    }
  } catch (err) {
    if (isAlive && !ctrl.signal.aborted && err?.name !== "AbortError" && err?.code !== "ERR_CANCELED" && loadGate.isCurrent(ticket)) {
      error.value = err;
    }
  } finally {
    if (isAlive && loadGate.isCurrent(ticket)) loading.value = false;
  }
}

async function changeAccountMode(row, mode) {
  if (!canManageAccountPacing(row)) return false;
  const accountId = Number(row.account_id);
  if (updatingModeMap[accountId]) return false;

  modeAbortControllers.get(accountId)?.abort();
  const ctrl = new AbortController();
  modeAbortControllers.set(accountId, ctrl);
  updatingModeMap[accountId] = mode;
  error.value = null;

  try {
    const updatedItem = await updateAccountPacingMode(
      accountId,
      { mode },
      { csrfToken: auth.state.csrfToken, signal: ctrl.signal },
    );
    if (!isAlive || ctrl.signal.aborted) return false;

    const nextItems = model.value.items.map((item) =>
      item.account_id === accountId ? { ...item, ...updatedItem, email: updatedItem.email || item.email } : item,
    );
    rawPayload.value = { checked_at: model.value.checked_at, items: nextItems };
    model.value = normalizeSystemAdaptivePacing(rawPayload.value);

    const modeMeta = typeof getPacingModeMeta === "function" ? getPacingModeMeta(mode) : PACING_MODE_META[mode];
    const actionLabel = modeMeta?.label || mode;
    ElMessage.success(
      isEnglish.value
        ? `Applied "${actionLabel}" pacing to ${formatPacingAccountLabel(row)}`
        : `${formatPacingAccountLabel(row)} 已应用「${actionLabel}」节拍策略`,
    );
    await loadPacing();
    return true;
  } catch (err) {
    if (isAlive && !ctrl.signal.aborted && err?.name !== "AbortError" && err?.code !== "ERR_CANCELED") error.value = err;
    return false;
  } finally {
    if (modeAbortControllers.get(accountId) === ctrl) modeAbortControllers.delete(accountId);
    if (isAlive) delete updatingModeMap[accountId];
  }
}

defineExpose({ reload: loadPacing });
onMounted(loadPacing);
onBeforeUnmount(() => {
  isAlive = false;
  loadGate.deactivate();
  loadAbortCtrl?.abort();
  for (const ctrl of modeAbortControllers.values()) ctrl.abort();
  modeAbortControllers.clear();
});
</script>

<style scoped>
.pacing-card { padding: 16px 18px; display: grid; gap: 14px; }
.pacing-card__head { display: flex; justify-content: space-between; align-items: flex-start; gap: 12px; flex-wrap: wrap; }
.pacing-card__head h3 { margin: 0 0 4px; font-size: 15px; font-weight: 650; }
.pacing-card__actions { display: flex; align-items: center; gap: 8px; flex-wrap: wrap; }
.pacing-nowrap { white-space: nowrap; }
.obs-swipe-hint { margin: 0; font-size: 12px; color: var(--lg-text-subtle); }
.pacing-toolbar { display: flex; justify-content: space-between; align-items: center; gap: 12px; flex-wrap: wrap; }
.pacing-pills { display: flex; align-items: center; gap: 8px; flex-wrap: wrap; }
.pacing-pill {
  display: inline-flex; align-items: center; gap: 6px; padding: 6px 12px; border-radius: var(--lg-radius-pill);
  border: 1px solid var(--lg-row-border); color: var(--lg-text-body);
  font-size: 12.5px; font-weight: 600; cursor: pointer; white-space: nowrap;
  -webkit-backdrop-filter: none !important; backdrop-filter: none !important;
  transition: background-color 180ms var(--lg-ease-out), border-color 180ms var(--lg-ease-out), color 180ms var(--lg-ease-out);
}
.pacing-pill:hover { background: var(--lg-row-hover-bg); }
.pacing-pill.is-active { border-color: var(--primary); color: var(--lg-text-strong); background: var(--primary-soft); }
.pacing-pill__dot { width: 8px; height: 8px; border-radius: 50%; background: var(--lg-info-fg); }
.pacing-pill--accelerated .pacing-pill__dot { background: var(--lg-ok-fg); }
.pacing-pill--standard .pacing-pill__dot { background: var(--lg-info-fg); }
.pacing-pill--cautious .pacing-pill__dot { background: var(--lg-warn-fg); }
.pacing-pill--cooldown .pacing-pill__dot { background: var(--lg-err-fg); }
.pacing-pill__mult { font-size: 12px; padding: 1px 6px; border-radius: var(--lg-radius-pill); background: var(--lg-track-bg); color: var(--lg-text-subtle); }
.pacing-pill__count { color: var(--lg-text-strong); font-size: 13px; }
.pacing-search { min-width: 230px; flex: 0 1 280px; }
.pacing-permission-note { margin: 0; padding: 12px 14px; border-radius: var(--lg-radius-sm); border: 1px solid var(--lg-row-border); color: var(--lg-text-subtle); font-size: 13px; }
.pacing-table-wrap { overflow-x: auto; max-width: 100%; }
.pacing-table { width: 100%; min-width: 840px; border-collapse: separate; border-spacing: 0 6px; font-size: 13px; }
.pacing-table th { text-align: left; padding: 6px 10px; font-size: 12px; font-weight: 600; color: var(--lg-text-subtle); white-space: nowrap; }
.pacing-row, .pacing-row td { -webkit-backdrop-filter: none !important; backdrop-filter: none !important; }
.pacing-row { transition: background-color 160ms var(--lg-ease-out); }
.pacing-row:hover { background: var(--lg-row-hover-bg); }
.pacing-row td { padding: 10px; border-top: 1px solid var(--lg-row-border); border-bottom: 1px solid var(--lg-row-border); color: var(--lg-text-body); vertical-align: middle; }
.pacing-row td:first-child { border-left: 1px solid var(--lg-row-border); border-radius: 10px 0 0 10px; }
.pacing-row td:last-child { border-right: 1px solid var(--lg-row-border); border-radius: 0 10px 10px 0; }
.pacing-account { display: grid; gap: 4px; }
.pacing-account__email { color: var(--lg-text-strong); font-size: 13px; word-break: break-all; }
.pacing-account__sub { display: flex; align-items: center; gap: 6px; flex-wrap: wrap; }
.pacing-account__id { font-size: 12px; color: var(--lg-text-subtle); }
.pacing-mode-badge { padding: 1px 8px; font-size: 12px; }
.pacing-jump-link { font-size: 12px; font-weight: 600; color: var(--primary); text-decoration: none; white-space: nowrap; }
.pacing-jump-link:hover { text-decoration: underline; }
.pacing-jump-link.is-warn { color: var(--lg-warn-fg); }
.pacing-score-cell { min-width: 140px; }
.pacing-meter { display: grid; gap: 4px; }
.pacing-meter__track { height: 7px; border-radius: var(--lg-radius-pill); background: var(--lg-track-bg); overflow: hidden; }
.pacing-meter__fill { height: 100%; border-radius: inherit; background: var(--primary); }
.pacing-meter__fill.is-accelerated { background: var(--success); }
.pacing-meter__fill.is-standard { background: var(--primary); }
.pacing-meter__fill.is-cautious { background: var(--warning); }
.pacing-meter__fill.is-cooldown { background: var(--danger); }
.pacing-meter__value { font-size: 12px; color: var(--lg-text-subtle); }
.pacing-interval-cell { display: grid; gap: 2px; min-width: 140px; }
.pacing-interval { color: var(--lg-text-strong); font-size: 13px; white-space: nowrap; }
.pacing-health-hint { font-size: 11.5px; color: var(--lg-text-subtle); line-height: 1.35; }
.pacing-window-counts { display: inline-flex; align-items: center; gap: 5px; flex-wrap: wrap; font-size: 12.5px; }
.pacing-count-ok { color: var(--lg-ok-fg); font-weight: 600; }
.pacing-count-sep, .pacing-count-muted { color: var(--lg-text-subtle); }
.pacing-count-err { color: var(--lg-err-fg); font-weight: 650; }
.pacing-count-warn, .pacing-count-anomaly { color: var(--lg-warn-fg); font-weight: 600; }
.pacing-reason-cell { min-width: 210px; max-width: 360px; }
.pacing-protection-badge { display: inline-flex; margin-bottom: 4px; padding: 1px 8px; font-size: 11.5px; white-space: normal; }
.pacing-reason-text { display: block; font-size: 12.5px; color: var(--lg-text-body); line-height: 1.45; white-space: normal; overflow-wrap: anywhere; word-break: break-word; }
.pacing-cooldown-note { display: block; margin-top: 2px; font-size: 12px; color: var(--lg-err-fg); }
.pacing-actions-cell { white-space: nowrap; }
.pacing-actions { display: inline-flex; align-items: center; gap: 6px; flex-wrap: wrap; }
.pacing-readonly-tag { font-size: 12px; color: var(--lg-text-subtle); }
.pacing-readonly-footer { padding-top: 4px; border-top: 1px solid var(--lg-row-border); }
@media (max-width: 640px) {
  .pacing-card { padding: 14px; }
  .pacing-search { flex: 1 1 100%; }
}
</style>
