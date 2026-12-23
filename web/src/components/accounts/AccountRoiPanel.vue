<template>
  <div class="roi-panel page-stack" :aria-label="tt('单账号资产 ROI 与健康度看板', 'Account ROI & health dashboard')">
    <RequestAlert v-if="loadError" :error="loadError" closable @close="loadError = null" />

    <div v-if="loading && !model" class="lg-surface lg-tier-2 lg-crystal-panel lg-conic-rim roi-empty">
      <el-skeleton :rows="5" animated role="status" :aria-label="tt('正在加载账号资产 ROI 指标', 'Loading account ROI metrics')" />
    </div>

    <template v-else-if="model">
      <section class="roi-kpis" :aria-label="tt('资产 ROI 全局汇总', 'ROI global summary')">
        <article v-liquid-specular class="lg-surface lg-tier-2 lg-crystal-card lg-conic-rim lg-motion-enter roi-kpi" :style="useLiquidStagger(0)">
          <div class="roi-kpi__head">
            <span class="roi-kpi__label">{{ tt("隐私邮箱产出与池供给", "Active Aliases & Pool Supply") }}</span>
            <span class="lg-badge lg-badge--info lg-tabular">{{ tt("{en}/{tot} 号启用", "{en}/{tot} active", { en: formatNum(model.summary.enabledAccounts), tot: formatNum(model.summary.totalAccounts) }) }}</span>
          </div>
          <div class="roi-kpi__value lg-tabular">{{ formatNum(model.summary.totalActiveAliases) }}</div>
          <p class="roi-kpi__sub lg-tabular">{{ tt("累计产出 {life} · 池可领 {avail}", "Lifetime {life} · Pool ready {avail}", { life: formatNum(model.summary.totalLifetimeAliasesCreated), avail: formatNum(model.summary.totalPoolAvailable) }) }}</p>
        </article>

        <article v-liquid-specular class="lg-surface lg-tier-2 lg-crystal-card lg-conic-rim lg-motion-enter roi-kpi" :style="useLiquidStagger(1)">
          <div class="roi-kpi__head">
            <span class="roi-kpi__label">{{ tt("累计收信与验证码命中", "Messages & Code Hit Rate") }}</span>
            <span class="lg-badge lg-badge--ok lg-tabular">{{ tt("命中率 {pct}%", "Hit {pct}%", { pct: model.summary.verificationHitRatePct }) }}</span>
          </div>
          <div class="roi-kpi__value lg-tabular">{{ formatNum(model.summary.totalMessagesReceived) }}</div>
          <p class="roi-kpi__sub lg-tabular">{{ tt("验证码邮件 {n} 封", "{n} verification emails", { n: formatNum(model.summary.totalVerificationHits) }) }}</p>
        </article>

        <article v-liquid-specular class="lg-surface lg-tier-2 lg-crystal-card lg-conic-rim lg-motion-enter roi-kpi" :style="useLiquidStagger(2)">
          <div class="roi-kpi__head">
            <span class="roi-kpi__label">{{ tt("平均在线率与冷却", "Availability & Cooldown") }}</span>
            <span class="lg-badge lg-tabular" :class="model.summary.throttledAccounts > 0 ? 'lg-badge--warn' : 'lg-badge--ok'">{{ tt("冷却中 {n} 号", "{n} cooling", { n: formatNum(model.summary.throttledAccounts) }) }}</span>
          </div>
          <div class="roi-kpi__value lg-tabular">{{ model.summary.avgAvailabilityPct }}%</div>
          <p class="roi-kpi__sub lg-tabular">{{ tt("平均 ROI 分 {score} / 100", "Avg ROI {score} / 100", { score: model.summary.avgRoiScore }) }}</p>
        </article>

        <article v-liquid-specular class="lg-surface lg-tier-2 lg-crystal-card lg-conic-rim lg-motion-enter roi-kpi" :style="useLiquidStagger(3)">
          <div class="roi-kpi__head">
            <span class="roi-kpi__label">{{ tt("待处置闲置 / 低产 / 异常", "Pending Triage Accounts") }}</span>
            <span class="lg-badge lg-tabular" :class="model.summary.pendingDispositionCount > 0 ? 'lg-badge--warn' : 'lg-badge--ok'">
              {{ model.summary.pendingDispositionCount > 0 ? tt("建议治理", "Needs Triage") : tt("全量健康", "All Healthy") }}
            </span>
          </div>
          <div class="roi-kpi__value lg-tabular">{{ formatNum(model.summary.pendingDispositionCount) }}</div>
          <p class="roi-kpi__sub lg-tabular">{{ tt("异常 {act} · 闲置 {idle} · 低产 {low}", "Error {act} · Idle {idle} · Low {low}", { act: formatNum(model.summary.actionRequiredAccounts), idle: formatNum(model.summary.idleAccounts), low: formatNum(model.summary.lowYieldAccounts) }) }}</p>
        </article>
      </section>

      <section class="lg-surface lg-tier-1 lg-crystal-bar lg-conic-rim roi-toolbar">
        <div class="roi-pills" role="group" :aria-label="tt('按资产处置分类筛选', 'Filter by ROI disposition')">
          <button
            v-for="pill in dispositionPills"
            :key="pill.value"
            type="button"
            class="roi-pill lg-tabular"
            :class="{ 'is-active': dispositionFilter === pill.value }"
            :aria-pressed="dispositionFilter === pill.value ? 'true' : 'false'"
            :data-disposition="pill.value"
            @click="selectDisposition(pill.value)"
          >
            <span>{{ pill.label }}</span>
            <strong class="roi-pill__count">{{ formatNum(pillCounts[pill.value] ?? 0) }}</strong>
          </button>
        </div>

        <div class="roi-toolbar__controls">
          <el-select v-model="roleFilter" size="small" style="width: 120px" :aria-label="tt('按账号角色筛选', 'Filter by role')" @change="loadRoi">
            <el-option :label="tt('全部角色', 'All Roles')" value="all" />
            <el-option :label="tt('仅主号', 'Primary Only')" value="primary" />
            <el-option :label="tt('仅子号', 'Member Only')" value="member" />
          </el-select>
          <el-input v-model="searchQuery" clearable size="small" style="width: 196px" :prefix-icon="Search" :placeholder="tt('筛选账号邮箱/备注', 'Filter email or note')" @keyup.enter="loadRoi" @clear="loadRoi" />
          <el-select v-model="sortBy" size="small" style="width: 186px" @change="loadRoi">
            <el-option :label="tt('ROI 低分优先（待处置）', 'Lowest ROI (Needs Triage)')" value="roi_score_asc" />
            <el-option :label="tt('ROI 高分优先（主力）', 'Highest ROI (Core)')" value="roi_score_desc" />
            <el-option :label="tt('累计收信最多', 'Most Messages')" value="messages_desc" />
            <el-option :label="tt('当前启用别名最多', 'Most Active Aliases')" value="aliases_desc" />
            <el-option :label="tt('限流次数最多', 'Most Throttles')" value="throttles_desc" />
            <el-option :label="tt('存活账龄最长', 'Longest Account Age')" value="age_desc" />
          </el-select>
          <el-button v-if="hasActiveFilters" size="small" @click="resetFilters">{{ tt("重置筛选", "Reset") }}</el-button>
          <el-button size="small" :icon="Refresh" :loading="loading" @click="loadRoi">{{ tt("刷新", "Refresh") }}</el-button>
          <el-button v-if="selectedIds.length" size="small" type="primary" plain @click="launchBatch('account_doctor')">{{ tt("批量体检 ({n})", "Batch Check ({n})", { n: formatNum(selectedIds.length) }) }}</el-button>
          <el-button v-if="canSyncSelected" size="small" type="primary" @click="launchBatch('account_sync')">{{ tt("批量同步 ({n})", "Batch Sync ({n})", { n: formatNum(selectedIds.length) }) }}</el-button>
        </div>
      </section>

      <EmptyState v-if="!filteredItems.length" :title="tt('当前筛选下无账号数据', 'No matching accounts')" :description="tt('可切换处置标签、角色筛选或清空关键词。', 'Switch disposition pills, role filter, or clear search keywords.')">
        <el-button v-if="hasActiveFilters" @click="resetFilters">{{ tt("重置筛选", "Reset Filters") }}</el-button>
      </EmptyState>

      <section v-else class="lg-surface lg-tier-1 lg-crystal-panel lg-conic-rim roi-list-wrap" :aria-label="tt('单账号资产明细', 'Per-account ROI breakdown')">
        <div class="roi-select-all">
          <el-checkbox :model-value="allSelected" :indeterminate="selectedIds.length > 0 && !allSelected" @change="toggleSelectAll">
            {{
              filteredItems.length !== model.summary.totalAccounts
                ? tt("全选当前列表 ({cur} / 共 {tot} 个账号)", "Select all ({cur} of {tot} accounts)", { cur: formatNum(filteredItems.length), tot: formatNum(model.summary.totalAccounts) })
                : tt("全选当前列表 ({cur} 个账号)", "Select all ({cur} accounts)", { cur: formatNum(filteredItems.length) })
            }}
          </el-checkbox>
          <span v-if="selectedIds.length === 0 && candidateLowIds.length > 0">
            <el-button size="small" link type="primary" @click="selectAllCandidates">{{ tt("一键勾选 {n} 个待处置账号", "Select {n} accounts needing triage", { n: formatNum(candidateLowIds.length) }) }}</el-button>
          </span>
        </div>

        <div class="roi-rows">
          <article v-for="item in filteredItems" :key="item.accountId" class="roi-row lg-crystal-subrow" :data-disposition="item.disposition">
            <div class="roi-row__check">
              <el-checkbox :model-value="selectedSet.has(item.accountId)" :aria-label="tt('选择账号 {email}', 'Select {email}', { email: item.email })" @change="(val) => toggleRow(item.accountId, val)" />
            </div>
            <div class="roi-row__ident">
              <div class="roi-row__title">
                <span class="lg-badge lg-badge--info">{{ item.roleLabel }}</span>
                <span v-if="item.regionBadge" class="lg-badge lg-badge--info">{{ item.regionBadge }}</span>
                <strong>{{ item.email }}</strong>
                <span class="lg-badge" :class="item.dispositionMeta.badgeTone">{{ item.dispositionMeta.label }}</span>
                <span v-if="!item.enabled" class="lg-badge lg-badge--warn">{{ tt("已停用", "Disabled") }}</span>
              </div>
              <small class="roi-row__reason">{{ item.name ? `${item.name} · ` : "" }}{{ tt("账龄 {d} 天", "Age {d}d", { d: formatNum(item.ageDays) }) }} · {{ item.dispositionReason }}</small>
            </div>
            <div class="roi-row__metrics lg-tabular">
              <div class="roi-metric-cell"><span>{{ tt("当前启用 / 累计创建", "Active / Lifetime") }}</span><strong>{{ formatNum(item.activeAliases) }} / {{ formatNum(item.lifetimeCreatedCount) }}</strong></div>
              <div class="roi-metric-cell"><span>{{ tt("池可领 / 已消费", "Pool Ready / Used") }}</span><strong>{{ formatNum(item.poolAvailableCount) }} / {{ formatNum(item.poolConsumedCount) }}</strong></div>
              <div class="roi-metric-cell"><span>{{ tt("7日 / 总收信 (验证码)", "7d / Total Mail (Codes)") }}</span><strong>{{ formatNum(item.messagesLast7d) }} / {{ formatNum(item.totalMessagesReceived) }} ({{ formatNum(item.verificationMessagesCount) }})</strong></div>
              <div class="roi-metric-cell">
                <span>{{ tt("在线率 / 限流次数", "Uptime / Throttles") }}</span>
                <strong :class="{ 'is-warn': item.cooldownActive || item.throttleCount > 0 }">{{ tt("{pct}% / {n} 次", "{pct}% / {n}x", { pct: Math.round(item.availabilityPct), n: formatNum(item.throttleCount) }) }}</strong>
              </div>
            </div>
            <div class="roi-row__score lg-tabular">
              <div class="roi-score-bar" aria-hidden="true">
                <div class="roi-score-bar__fill" :class="item.roiScore >= 70 ? 'is-high' : item.roiScore >= 45 ? 'is-mid' : 'is-low'" :style="{ width: `${item.roiScore}%` }" />
              </div>
              <span>ROI <strong>{{ item.roiScore }}</strong></span>
              <el-button size="small" link type="primary" @click="router.push({ name: 'account-detail', params: { id: item.accountId } })">{{ tt("详情", "Details") }}</el-button>
            </div>
          </article>
        </div>
      </section>
    </template>
  </div>
</template>

<script setup>
import { Refresh, Search } from "@element-plus/icons-vue";
import { onBeforeUnmount, onMounted } from "vue";
import { useRoute, useRouter } from "vue-router";
import { getAccountsRoi } from "../../api/admin.js";
import { useAccountRoiPanel } from "../../composables/accounts/useAccountRoiPanel.js";
import { useLiquidStagger, vLiquidSpecular } from "../../composables/useLiquidMotion.js";
import * as i18nMod from "../../i18n/index.js";
import { useAuth } from "../../stores/auth.js";
import { openBatchCenter } from "../../stores/batchCenter.js";
import { createLatestRequestGate } from "../../utils/asyncState.js";
import * as formatExt from "../../utils/format.js";
import EmptyState from "../EmptyState.vue";
import RequestAlert from "../RequestAlert.vue";

const _i18n = typeof i18nMod !== "undefined" && typeof i18nMod.useI18n === "function" ? i18nMod.useI18n() : null;
const tt = (zh, en, params = {}) => (_i18n ? _i18n.tt(zh, en, params) : zh);
const formatNum = (val) => (typeof formatExt !== "undefined" && typeof formatExt.formatNumber === "function" ? formatExt.formatNumber(val) : String(Number(val) || 0));

const route = useRoute();
const router = useRouter();
const auth = useAuth();
const loadGate = createLatestRequestGate();

const {
  dispositionPills, dispositionFilter, roleFilter, searchQuery, sortBy, loading, loadError,
  model, filteredItems, pillCounts, hasActiveFilters, selectedIds, selectedSet, allSelected,
  canSyncSelected, candidateLowIds, loadRoi, selectDisposition, resetFilters, toggleRow,
  toggleSelectAll, selectAllCandidates, launchBatch, dispose,
} = useAccountRoiPanel({
  route, router, auth, fetchRoi: getAccountsRoi, openBatch: openBatchCenter, loadGate,
});

onMounted(() => { void loadRoi(); });
onBeforeUnmount(() => { dispose(); });
</script>

<style scoped>
.roi-empty { padding: 20px; border-radius: 16px; }
.roi-kpis { display: grid; grid-template-columns: repeat(auto-fit, minmax(215px, 1fr)); gap: 12px; }
.roi-kpi { padding: 16px; border-radius: 16px; display: grid; gap: 6px; }
.roi-kpi__head { display: flex; align-items: center; justify-content: space-between; gap: 8px; }
.roi-kpi__label { font-size: 13px; color: var(--el-text-color-secondary); font-weight: 500; }
.roi-kpi__value { font-size: 26px; font-weight: 700; line-height: 1.15; }
.roi-kpi__sub { margin: 0; font-size: 12px; color: var(--el-text-color-secondary); }
.roi-toolbar { padding: 16px; border-radius: 16px; display: flex; align-items: center; justify-content: space-between; flex-wrap: wrap; gap: 10px; }
.roi-pills { display: flex; flex-wrap: wrap; gap: 6px; }
.roi-pill { display: inline-flex; align-items: center; gap: 5px; border: 1px solid var(--lg-border-subtle, var(--border)); background: transparent; color: var(--el-text-color-regular); border-radius: 999px; padding: 4px 11px; font-size: 12px; cursor: pointer; }
.roi-pill__count { font-size: 11px; opacity: 0.82; font-variant-numeric: tabular-nums lining-nums; }
.roi-pill.is-active { background: var(--el-color-primary-light-9); border-color: var(--el-color-primary); color: var(--el-color-primary); font-weight: 600; }
.roi-toolbar__controls { display: flex; align-items: center; flex-wrap: wrap; gap: 8px; }
.roi-list-wrap { padding: 16px; border-radius: 16px; display: grid; gap: 10px; }
.roi-select-all { display: flex; align-items: center; justify-content: space-between; flex-wrap: wrap; gap: 8px; padding-bottom: 6px; border-bottom: 1px solid var(--el-border-color-lighter); }
.roi-rows { display: grid; gap: 8px; }
.roi-row { display: grid; grid-template-columns: auto minmax(200px, 1.8fr) minmax(260px, 2.4fr) minmax(130px, 0.9fr); align-items: center; gap: 12px; padding: 12px 14px; border-radius: 12px; }
.roi-row__ident { display: grid; gap: 4px; min-width: 0; }
.roi-row__title { display: flex; align-items: center; gap: 8px; flex-wrap: wrap; word-break: break-all; }
.roi-row__reason { font-size: 12px; color: var(--el-text-color-secondary); }
.roi-row__metrics { display: grid; grid-template-columns: repeat(auto-fit, minmax(115px, 1fr)); gap: 8px; }
.roi-metric-cell { display: grid; gap: 2px; font-size: 12px; }
.roi-metric-cell span { color: var(--el-text-color-secondary); font-size: 11px; }
.roi-metric-cell .is-warn { color: var(--el-color-warning); }
.roi-row__score { display: flex; align-items: center; justify-content: flex-end; gap: 8px; flex-wrap: wrap; }
.roi-score-bar { width: 58px; height: 6px; border-radius: 999px; background: var(--el-fill-color-light); overflow: hidden; }
.roi-score-bar__fill { height: 100%; }
.roi-score-bar__fill.is-high { background: var(--el-color-success); }
.roi-score-bar__fill.is-mid { background: var(--el-color-warning); }
.roi-score-bar__fill.is-low { background: var(--el-color-danger); }
@media (max-width: 960px) { .roi-row { grid-template-columns: 1fr; align-items: flex-start; } .roi-row__score { justify-content: flex-start; } }
</style>
