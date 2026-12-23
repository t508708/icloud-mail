<template>
  <div class="cutover-cockpit page-stack lg-crystal-tray" aria-labelledby="cutover-masthead-title">
    <header v-liquid-specular class="lg-surface lg-tier-1 lg-motion-enter cutover-masthead lg-crystal-bar lg-conic-rim" :style="useLiquidStagger(0)">
      <div class="cutover-masthead__main">
        <h2 id="cutover-masthead-title" class="cutover-masthead__title">{{ t("securitySec.cockpitTitle") }}</h2>
        <span v-if="model" class="lg-badge lg-motion-state" :class="model.stageMeta.tone">
          <span v-if="model.jobBusy || isTerminalCutover" class="lg-pulse-dot" aria-hidden="true" />
          {{ model.stageMeta.badge }}
        </span>
        <span v-if="model" class="cutover-masthead__meta lg-tabular">
          {{ tt("活动密钥", "Active key") }} <code class="key-id-token">{{ formatFriendlyKeyId(model.activeKeyId) }}</code>
          <template v-if="model.loadedKeyIds.length > 1 || (model.loadedKeyIds.length === 1 && model.loadedKeyIds[0] !== model.activeKeyId)">
            · {{ tt("已加载", "Loaded") }} <code class="key-id-token">{{ model.loadedKeyIds.map((id) => formatFriendlyKeyId(id)).join(", ") }}</code>
          </template>
          <template v-else> · {{ tt("单命名主密钥运行中", "Single named master key active") }}</template>
        </span>
      </div>
      <div class="cutover-masthead__actions">
        <el-button class="lg-motion-press" size="small" :icon="Refresh" :loading="loading" :aria-label="tt('刷新盘点', 'Refresh inventory')" @click="loadInventory({ manual: true })">
          {{ tt("刷新盘点", "Refresh") }}
        </el-button>
      </div>
    </header>

    <Transition name="lg-enter">
      <section v-if="alertBanner" class="lg-surface lg-tier-3 cutover-alert lg-crystal-bar lg-conic-rim" role="status">
        <span class="lg-badge" :class="alertBanner.tone">{{ alertBanner.label }}</span>
        <p class="cutover-alert__text">{{ sanitizeCutoverText(alertBanner.message) }}</p>
      </section>
    </Transition>

    <RequestAlert v-if="actionError" :error="actionError" closable @close="actionError = null" />

    <div v-if="forbidden" class="lg-surface lg-tier-2 cutover-empty lg-crystal-card lg-conic-rim">
      <span class="lg-badge lg-badge--warn">{{ tt("权限受限", "Restricted") }}</span>
      <p class="cutover-empty__desc">{{ tt("当前角色无密钥环管理权限，请使用超级管理员账号访问。", "Global keyring management permission is required to inspect or rotate encryption keys.") }}</p>
    </div>

    <div v-else-if="loading && !model" class="lg-surface lg-tier-2 cutover-empty lg-crystal-panel lg-conic-rim">
      <el-skeleton :rows="5" animated role="status" :aria-label="tt(`正在盘点 ${columnCount} 项加密凭据域`, `Scanning ${columnCount} encrypted credential domains`)" />
    </div>

    <div v-else-if="loadError && !model" class="lg-surface lg-tier-2 cutover-empty lg-crystal-card lg-conic-rim">
      <RequestAlert :error="loadError" />
    </div>

    <template v-else-if="model">
      <section class="cutover-kpis lg-crystal-tray" :aria-label="tt('加密切换核心指标', 'Cutover KPIs')">
        <article v-liquid-specular class="lg-surface lg-tier-2 lg-motion-enter cutover-kpi lg-crystal-card lg-conic-rim" :style="useLiquidStagger(1)">
          <div class="cutover-kpi__head">
            <span class="cutover-kpi__label">{{ tt("v2 信封覆盖率", "v2 Envelope Coverage") }}</span>
            <span class="lg-badge" :class="model.inventory.v2CoveragePct >= 100 ? 'lg-badge--ok' : 'lg-badge--warn'">
              <template v-if="model.inventory.activeTargetCount > 0">
                {{ tt(`${model.inventory.coveredActiveTargetCount}/${model.inventory.activeTargetCount} 在用就绪`, `${model.inventory.coveredActiveTargetCount}/${model.inventory.activeTargetCount} active ready`) }}<template v-if="model.inventory.emptyTargetCount > 0"> · {{ tt(`${model.inventory.emptyTargetCount} 空域`, `${model.inventory.emptyTargetCount} empty`) }}</template>
              </template>
              <template v-else>{{ tt(`${model.inventory.emptyTargetCount} 空域待写入`, `${model.inventory.emptyTargetCount} empty domains`) }}</template>
            </span>
          </div>
          <div class="cutover-kpi__value lg-tabular">{{ formatPct(model.inventory.v2CoveragePct) }}</div>
          <p class="cutover-kpi__sub lg-tabular">
            {{ tt(`已升级 ${model.inventory.v2Count} / 非空 ${model.inventory.totalNonEmpty} 条`, `Upgraded ${model.inventory.v2Count} / ${model.inventory.totalNonEmpty} non-empty`) }}
            <span v-if="rotationDeltaNote" class="cutover-kpi__delta">{{ rotationDeltaNote }}</span>
          </p>
        </article>

        <article v-liquid-specular class="lg-surface lg-tier-2 lg-motion-enter cutover-kpi lg-crystal-card lg-conic-rim" :style="useLiquidStagger(2)">
          <div class="cutover-kpi__head">
            <span class="cutover-kpi__label">{{ tt("待迁移 v1 密文", "Legacy v1 Records") }}</span>
            <span class="lg-badge" :class="model.inventory.legacyEnvelopeCount === 0 ? 'lg-badge--ok' : 'lg-badge--info'">
              {{ model.v2WriteEnabled ? tt("新写已切 v2", "Writing v2") : tt("当前写 v1", "Writing v1") }}
            </span>
          </div>
          <div class="cutover-kpi__value lg-tabular">{{ model.inventory.legacyEnvelopeCount }}</div>
          <p class="cutover-kpi__sub lg-tabular">
            {{ tt(`无标识 ${model.inventory.unkeyedCount} 条 · 损坏 ${model.inventory.corruptCount} 条`, `Unkeyed ${model.inventory.unkeyedCount} · Corrupt ${model.inventory.corruptCount}`) }}
          </p>
        </article>

        <article v-liquid-specular class="lg-surface lg-tier-2 lg-motion-enter cutover-kpi lg-crystal-card lg-conic-rim" :style="useLiquidStagger(3)">
          <div class="cutover-kpi__head">
            <span class="cutover-kpi__label">{{ tt("无标识令牌门禁", "Unkeyed Token Policy") }}</span>
            <span class="lg-badge" :class="model.rejectUnkeyedTokens ? 'lg-badge--ok' : 'lg-badge--warn'">
              {{ model.rejectUnkeyedTokens ? tt("严格拦截", "Strict") : tt("双读兼容", "Compat") }}
            </span>
          </div>
          <div class="cutover-kpi__value">{{ model.rejectUnkeyedTokens ? tt("已收紧", "Enforced") : tt("放行旧版", "Permissive") }}</div>
          <p class="cutover-kpi__sub">
            {{ model.envRejectUnkeyedTokens ? tt("由服务端启动基线锁定", "Locked by server startup policy") : tt("支持在线切换与回退", "Toggles online without restart") }}
          </p>
        </article>

        <article v-liquid-specular class="lg-surface lg-tier-2 lg-motion-enter cutover-kpi lg-crystal-card lg-conic-rim" :style="useLiquidStagger(4)">
          <div class="cutover-kpi__head">
            <span class="cutover-kpi__label">{{ tt("初代主密钥退役", "Primary Key Retirement") }}</span>
            <span class="lg-badge" :class="isTerminalCutover || model.inventory.readyToRetirePrimary ? 'lg-badge--ok' : 'lg-badge--info'">
              {{ tt("绑定", "Bound") }} {{ formatFriendlyKeyId(model.inventory.boundKeyId || (isTerminalCutover ? model.activeKeyId : "primary")) }}
            </span>
          </div>
          <div class="cutover-kpi__value lg-tabular">{{ pendingRetireCount }}</div>
          <p class="cutover-kpi__sub">
            {{ isTerminalCutover ? tt("已完成终态切换 · 初代密钥已退役", "Cutover complete · primary retired") : model.inventory.primaryCount === 0 ? tt("初代主密钥引用已清零", "Zero primary key references") : tt("条密文仍引用初代主密钥", "records still reference primary") }}
          </p>
        </article>
      </section>

      <section v-liquid-specular class="lg-surface lg-tier-2 lg-motion-enter cutover-panel lg-crystal-panel lg-conic-rim" :style="useLiquidStagger(5)" aria-labelledby="cutover-pipeline-title">
        <div class="cutover-panel__header">
          <div>
            <h3 id="cutover-pipeline-title" class="cutover-panel__title">{{ tt("四阶段安全切换流水线", "4-Stage Progressive Cutover Pipeline") }}</h3>
            <p class="cutover-panel__desc">{{ sanitizeCutoverText(model.stageMeta.summary) }}</p>
          </div>
          <span class="cutover-panel__hint">{{ tt("未满足前置门禁的操作受前后端双重锁定", "Actions remain locked until prerequisite safety gates pass") }}</span>
        </div>

        <div class="cutover-steps">
          <div class="cutover-step lg-crystal-subrow" :class="{ 'is-done': model.v2WriteEnabled, 'lg-completed-item': model.v2WriteEnabled }">
            <div class="cutover-step__top">
              <span class="cutover-step__num lg-tabular">01</span>
              <strong class="cutover-step__name">{{ tt("开启 v2 信封写入", "Enable v2 Envelope Writes") }}</strong>
              <CompletionBadge
                v-if="model.v2WriteEnabled"
                fallback-zh="已开启"
                fallback-en="Enabled"
                :just-completed="cutoverShimmer.isShining('step-v2')"
              />
              <span v-else class="lg-badge lg-badge--info">
                {{ tt("待开启", "Pending") }}
              </span>
            </div>
            <p class="cutover-step__body">
              {{ isTerminalCutover ? tt("已永久锁定带命名密钥标识的 v2 信封写入。", "Permanently locked to named-key v2 envelope writes.") : tt("新写凭据使用带 kid 的 v2 信封，同时无损读取存量 v1 密文。", "Writes new credentials in kid-tagged v2 envelopes while reading legacy v1.") }}
            </p>
          </div>

          <div class="cutover-step lg-crystal-subrow" :class="{ 'is-done': reencryptComplete, 'lg-completed-item': reencryptComplete }">
            <div class="cutover-step__top">
              <span class="cutover-step__num lg-tabular">02</span>
              <strong class="cutover-step__name">{{ tt("存量密文在线重加密", "Online Batch Re-encryption") }}</strong>
              <span class="lg-badge" :class="model.jobBusy ? 'lg-badge--info' : model.inventory.corruptCount > 0 ? 'lg-badge--err' : reencryptComplete ? 'lg-badge--ok' : 'lg-badge--warn'">
                {{ model.jobBusy ? ((typeof isEnglish !== "undefined" && isEnglish) ? "Running" : "运行中") : model.inventory.corruptCount > 0 ? ((typeof isEnglish !== "undefined" && isEnglish) ? `${model.inventory.corruptCount} corrupt` : `异常密文 ${model.inventory.corruptCount} 条`) : (model.primaryRetired || model.cutoverStage === "stage4_primary_retired") && reencryptComplete ? ((typeof isEnglish !== "undefined" && isEnglish) ? "0 pending · Complete" : "待处理 0 · 已完成终态切换") : reencryptComplete ? ((typeof isEnglish !== "undefined" && isEnglish) ? "100% covered" : "100% 覆盖") : ((typeof isEnglish !== "undefined" && isEnglish) ? `${pendingReencryptCount} pending` : `待迁移 ${pendingReencryptCount} 条`) }}
              </span>
              <CompletionBadge
                v-if="reencryptComplete && !model.jobBusy && model.inventory.corruptCount === 0 && (model.latestJob?.finished_at || model.latestJob?.completed_at || model.latestJob?.updated_at)"
                :timestamp="model.latestJob?.finished_at || model.latestJob?.completed_at || model.latestJob?.updated_at"
                fallback-zh="已完成"
                fallback-en="Complete"
                :just-completed="cutoverShimmer.isShining('step-reencrypt')"
              />
            </div>
            <p class="cutover-step__body">
              {{ tt(`按游标将 ${columnCount} 项凭据域重包装为当前密钥 `, `Re-wraps ${columnCount} credential columns online under active key `) }}<code class="key-id-token">{{ formatFriendlyKeyId(model.activeKeyId) }}</code>{{ tt("，支持断点续跑。", " with cursor resume.") }}
            </p>
            <div class="cutover-step__actions">
              <el-button
                class="lg-motion-press"
                size="small"
                :type="isTerminalCutover && reencryptComplete ? 'info' : 'primary'"
                :plain="Boolean(isTerminalCutover && reencryptComplete)"
                :disabled="!canExecute('reencrypt')"
                :loading="submittingAction === 'reencrypt'"
                @click="openConfirm('reencrypt')"
              >
                {{ model.jobBusy ? tt("后台重加密执行中…", "Re-encrypting…") : isTerminalCutover && reencryptComplete ? tt("已完成终态切换", "Cutover Complete") : t("securitySec.startReencryptBtn") }}
              </el-button>
            </div>
          </div>

          <div class="cutover-step lg-crystal-subrow" :class="{ 'is-done': model.rejectUnkeyedTokens, 'lg-completed-item': model.rejectUnkeyedTokens }">
            <div class="cutover-step__top">
              <span class="cutover-step__num lg-tabular">03</span>
              <strong class="cutover-step__name">{{ tt("拦截无标识旧版令牌", "Reject Unkeyed Legacy Tokens") }}</strong>
              <CompletionBadge
                v-if="model.rejectUnkeyedTokens"
                fallback-zh="已拦截"
                fallback-en="Blocked"
                :just-completed="cutoverShimmer.isShining('step-reject')"
              />
              <span v-else class="lg-badge lg-badge--warn">
                {{ tt("兼容放行", "Permitted") }}
              </span>
            </div>
            <p class="cutover-step__body">
              {{ tt("全库非空密文 100% 携带 kid 且零损坏时解锁，拒绝无标识派生令牌。", "Unlocks once 100% of records carry a key ID with zero corruption.") }}
            </p>
            <div class="cutover-step__actions">
              <el-button
                v-if="!model.rejectUnkeyedTokens"
                class="lg-motion-press"
                size="small"
                type="warning"
                :disabled="!canExecute('reject_on')"
                :loading="submittingAction === 'reject_on'"
                @click="openConfirm('reject_on')"
              >
                {{ t("securitySec.enableStrictTokenBtn") }}
              </el-button>
              <el-button
                v-else
                class="lg-motion-press"
                size="small"
                :type="!canExecute('reject_off') ? 'info' : 'default'"
                plain
                :disabled="!canExecute('reject_off')"
                :loading="submittingAction === 'reject_off'"
                @click="openConfirm('reject_off')"
              >
                {{ isTerminalCutover ? tt("初代密钥已退役锁定", "Locked (primary retired)") : model.envRejectUnkeyedTokens ? tt("已由启动配置锁定", "Locked by config") : tt("回退兼容放行", "Revert to Compat") }}
              </el-button>
            </div>
          </div>

          <div class="cutover-step lg-crystal-subrow" :class="{ 'is-done': isTerminalCutover, 'lg-completed-item': isTerminalCutover }">
            <div class="cutover-step__top">
              <span class="cutover-step__num lg-tabular">04</span>
              <strong class="cutover-step__name">{{ tt("退役初代主密钥", "Retire Primary Master Key") }}</strong>
              <span class="lg-badge" :class="isTerminalCutover ? 'lg-badge--ok' : 'lg-badge--info'">
                {{ isTerminalCutover ? ((typeof isEnglish !== "undefined" && isEnglish) ? "0 pending · Complete" : "待处理 0 · 已完成终态切换") : model.gates.canRetirePrimary ? ((typeof isEnglish !== "undefined" && isEnglish) ? "0 pending · Ready" : "待处理 0 · 可安全退役") : pendingRetireCount > 0 ? ((typeof isEnglish !== "undefined" && isEnglish) ? `${pendingRetireCount} pending` : `待退役 ${pendingRetireCount} 条`) : ((typeof isEnglish !== "undefined" && isEnglish) ? "Gate locked" : "门禁锁定") }}
              </span>
            </div>
            <p class="cutover-step__body">
              {{ tt("切换至命名主密钥、初代引用清零且开启令牌拦截后永久迁出初代锚点。", "Permanently unbinds primary once named key is active, primary refs reach 0, and strict tokens are on.") }}
            </p>
            <div class="cutover-step__actions">
              <el-button
                class="lg-motion-press"
                size="small"
                :type="isTerminalCutover ? 'info' : 'danger'"
                plain
                :disabled="!canExecute('retire')"
                :loading="submittingAction === 'retire'"
                @click="openConfirm('retire')"
              >
                {{ isTerminalCutover ? tt("已完成终态切换", "Cutover Complete") : t("securitySec.retirePrimaryBtn") }}
              </el-button>
            </div>
          </div>
        </div>

        <details class="cutover-advanced" :class="'lg-crystal-subrow'" data-testid="cutover-advanced-diagnostics">
          <summary>{{ tt("安全门禁解锁条件说明", "Safety Gate Prerequisites") }}</summary>
          <div class="cutover-advanced__body">
            <span>{{ tt("步骤 01：服务端默认启用带 kid 的 v2 信封写入，同时兼容读取 v1/v2。", "Step 01: Server writes kid-tagged v2 envelopes while reading both v1 and v2.") }}</span>
            <span>{{ tt("步骤 03：无标识记录归零且损坏数为 0 时，方可开启旧版令牌拦截。", "Step 03: Requires 0 unkeyed records and 0 corrupt rows before blocking legacy tokens.") }}</span>
            <span>{{ tt("步骤 04：活跃密钥为命名密钥、初代主密钥引用为 0 且已开启令牌拦截后可退役初代主密钥。", "Step 04: Requires named active key, 0 primary references, and strict token enforcement.") }}</span>
          </div>
        </details>
      </section>

      <section class="lg-surface lg-tier-2 lg-motion-enter cutover-panel lg-crystal-panel lg-conic-rim" :style="useLiquidStagger(6)" aria-labelledby="cutover-matrix-title">
        <div class="cutover-panel__header">
          <div>
            <h3 id="cutover-matrix-title" class="cutover-panel__title">
              {{ tt(`全库 ${tableCount} 表 ${columnCount} 加密列覆盖率明细`, `Envelope Coverage Across ${tableCount} Tables / ${columnCount} Columns`) }}
            </h3>
            <p class="cutover-panel__desc">{{ tt("按业务凭据域只读统计 v1/v2 分布与密钥引用。", "Read-only distribution of v1/v2 envelopes and key IDs per credential domain.") }}</p>
          </div>

          <div ref="filterTrackRef" class="lg-segmented" role="tablist" :aria-label="tt('加密列状态筛选', 'Filter credential domains')">
            <span class="lg-segmented__thumb" :style="thumbStyle" aria-hidden="true" />
            <button
              v-for="tab in filterTabs"
              :key="tab.key"
              type="button"
              role="tab"
              class="lg-segmented__btn lg-tabular"
              :class="{ 'is-active': filterKey === tab.key }"
              :aria-selected="filterKey === tab.key ? 'true' : 'false'"
              :data-seg-active="filterKey === tab.key ? 'true' : 'false'"
              @click="filterKey = tab.key"
            >
              {{ tab.label }} ({{ tab.count }})
            </button>
          </div>
        </div>

        <div ref="matrixScrollRef" class="lg-scroll-fade cutover-matrix" v-bind="scrollMaskAttrs">
          <div v-if="!filteredTargets.length" class="cutover-matrix__empty">{{ tt("当前筛选下暂无凭据域记录。", "No credential domains match this filter.") }}</div>
          <div v-for="row in activeFilteredTargets" :key="row.name" class="cutover-row lg-crystal-subrow">
            <div class="cutover-row__ident">
              <div class="cutover-row__title-line">
                <strong class="cutover-row__label">{{ row.label }}</strong>
                <span class="cutover-row__prefix">{{ tt("凭据域", "Domain") }}</span>
              </div>
              <span class="cutover-row__coord" :title="`${row.label} (${row.prefix})`">{{ tt(`前缀 ${row.prefix}`, `Prefix ${row.prefix}`) }}</span>
            </div>

            <div class="cutover-row__counts lg-tabular">
              <span>
                {{ tt("非空", "Rows") }} <strong>{{ row.nonEmptyRows }}</strong>
                <small v-if="row.activeRows != null && row.inactiveRows > 0" class="cutover-row__sub">
                  {{ tt(`（启用 ${row.activeRows} · 停用 ${row.inactiveRows}）`, ` (${row.activeRows} active · ${row.inactiveRows} inactive)`) }}
                </small>
              </span>
              <span :class="{ 'is-warn': row.v1LegacyCount > 0 }">{{ tt("v1 残留", "v1") }} <strong>{{ row.v1LegacyCount }}</strong></span>
              <span>v2 <strong>{{ row.v2Count }}</strong></span>
              <span v-if="row.corruptCount > 0" class="is-err">{{ tt("损坏", "Corrupt") }} <strong>{{ row.corruptCount }}</strong></span>
            </div>

            <div class="cutover-row__keys lg-tabular" :title="formatFriendlyKeyDist(row.byKeyId)">
              {{ formatFriendlyKeyDist(row.byKeyId) }}
            </div>

            <div class="cutover-row__progress">
              <div class="cutover-bar" aria-hidden="true">
                <div
                  class="cutover-bar__fill lg-motion-state"
                  :class="row.corruptCount > 0 ? 'is-err' : row.nonEmptyRows === 0 ? 'is-empty' : row.v2CoveragePct != null && row.v2CoveragePct >= 100 ? 'is-ok' : 'is-warn'"
                  :style="{ width: row.nonEmptyRows === 0 && row.corruptCount === 0 ? '0%' : `${Math.min(100, Math.max(0, Number(row.v2CoveragePct) || 0))}%` }"
                />
              </div>
              <span
                class="lg-badge lg-tabular"
                :class="row.corruptCount > 0 ? 'lg-badge--err' : row.nonEmptyRows === 0 ? 'lg-badge--info' : row.v2CoveragePct != null && row.v2CoveragePct >= 100 ? 'lg-badge--ok' : 'lg-badge--warn'"
              >
                {{ row.nonEmptyRows === 0 && row.corruptCount === 0 ? tt("无密文", "Empty") : formatPct(row.v2CoveragePct) }}
              </span>
            </div>
          </div>

          <details v-if="emptyFilteredTargets.length > 0" class="cutover-advanced cutover-empty-collapse lg-crystal-subrow" :open="filterKey === 'empty'">
            <summary>{{ tt(`无存量数据凭据域（${emptyFilteredTargets.length} 项，新写入默认受 v2 保护）`, `Empty Credential Domains (${emptyFilteredTargets.length}, protected by v2 on write)`) }}</summary>
            <div class="cutover-empty-chips">
              <span v-for="emptyRow in emptyFilteredTargets" :key="emptyRow.name" class="lg-badge lg-badge--info">
                {{ emptyRow.label }} · {{ tt("无密文", "Empty") }}
              </span>
            </div>
          </details>
        </div>
      </section>
    </template>

    <el-dialog append-to-body v-model="confirmDialog.visible" :title="confirmMeta.title" width="min(480px, calc(100vw - 28px))" class="lg-dialog-surface lg-tier-3" destroy-on-close>
      <p class="cutover-dialog__body">{{ confirmMeta.body }}</p>
      <p class="cutover-dialog__rollback"><strong>{{ tt("回滚保障：", "Rollback: ") }}</strong>{{ confirmMeta.rollback }}</p>
      <template #footer>
        <el-button @click="confirmDialog.visible = false">{{ tt("取消", "Cancel") }}</el-button>
        <el-button :type="confirmMeta.confirmType" :disabled="!canExecute(confirmDialog.action)" :loading="Boolean(submittingAction)" @click="executeConfirmedAction">
          {{ confirmMeta.confirmText }}
        </el-button>
      </template>
    </el-dialog>
  </div>
</template>

<script setup>
import { Refresh } from "@element-plus/icons-vue";
import { ElMessage } from "element-plus";
import { computed, onActivated, onBeforeUnmount, onDeactivated, onMounted, reactive, ref, watch } from "vue";

import { getKeyRotationInventory, retirePrimaryMasterKey, setRejectUnkeyedTokens, startKeyRotation } from "../../api/admin.js";
import { useLiquidScrollMask, useLiquidSegmented, useLiquidStagger, vLiquidSpecular } from "../../composables/useLiquidMotion.js";
import { useI18n as _useI18n } from "../../i18n/index.js";
import { useAuth } from "../../stores/auth.js";
import { createActionLock, createLatestRequestGate } from "../../utils/asyncState.js";
import {
  canExecuteCutoverAction,
  formatKeyDistribution,
  formatPct,
  isInventoryFullyCovered,
  normalizeKeyInventoryPayload,
  resolveCutoverAlert,
  resolveKeyRotationJobCounts,
  summarizeInventoryTargetCounts,
} from "../../utils/cryptoCutover.js";
import { useCompletionShimmer } from "../../utils/completionState.js";
import CompletionBadge from "../common/CompletionBadge.vue";
import RequestAlert from "../RequestAlert.vue";

const _i18n = typeof _useI18n === "function" ? _useI18n() : null;
const t = _i18n ? _i18n.t : (k) => k;
const tt = _i18n ? _i18n.tt : (zh) => zh;
const isEnglish = _i18n ? _i18n.isEnglish : { value: false };

const auth = useAuth();
const loading = ref(false);
const stale = ref(false);
const forbidden = ref(false);
const loadError = ref(null);
const actionError = ref(null);
const rawPayload = ref(null);
const submittingAction = ref("");
const filterKey = ref("all");
const filterTrackRef = ref(null);
const matrixScrollRef = ref(null);

const loadGate = createLatestRequestGate();
const actionLock = createActionLock();
let pollTimer = null;
let active = true;
let refreshOnActivate = false;
let loadAbort = null;

const confirmDialog = reactive({ visible: false, action: "" });

const canManageKeys = computed(() => auth.can("manage_keys"));
const model = computed(() => {
  if (typeof isEnglish !== "undefined") void isEnglish.value;
  return rawPayload.value ? normalizeKeyInventoryPayload(rawPayload.value) : null;
});
const targetCounts = computed(() => summarizeInventoryTargetCounts(model.value?.inventory?.targets));
const tableCount = computed(() => targetCounts.value.tableCount);
const columnCount = computed(() => targetCounts.value.columnCount);
const isFullyCovered = computed(() => isInventoryFullyCovered(model.value?.inventory));
const pendingReencryptCount = computed(() => {
  const { inventory, activeKeyId } = model.value || {};
  if (!inventory) return 0;
  const staleNamedCount =
    activeKeyId && activeKeyId !== "primary"
      ? Object.entries(inventory.byKeyId || {}).reduce(
          (sum, [kid, count]) =>
            kid !== activeKeyId && kid !== "primary" && kid !== "unkeyed" && kid !== "corrupt"
              ? sum + (Number(count) > 0 ? Math.trunc(Number(count)) : 0)
              : sum,
          0,
        )
      : 0;
  return (
    inventory.legacyEnvelopeCount +
    inventory.unkeyedCount +
    (activeKeyId && activeKeyId !== "primary" ? inventory.primaryCount : 0) +
    staleNamedCount
  );
});
const reencryptComplete = computed(
  () =>
    !!(model.value?.v2WriteEnabled || model.value?.primaryRetired || model.value?.cutoverStage === "stage4_primary_retired") &&
    isFullyCovered.value &&
    pendingReencryptCount.value === 0,
);
const isTerminalCutover = computed(
  () => Boolean(model.value?.primaryRetired || model.value?.cutoverStage === "stage4_primary_retired"),
);
const pendingRetireCount = computed(() => {
  if (!model.value?.inventory || isTerminalCutover.value) return 0;
  return model.value.inventory.primaryCount;
});
const rotationDeltaNote = computed(() => {
  const en = typeof isEnglish !== "undefined" && Boolean(isEnglish.value);
  const inv = model.value?.inventory;
  const counts = resolveKeyRotationJobCounts(model.value?.job);
  if (!inv || counts.total <= 0) return "";
  const diff = inv.totalNonEmpty - counts.total;
  if (diff > 0) return en ? `(scanned ${counts.total} + ${diff} new v2)` : `（换钥扫描 ${counts.total} 条 + 切换后新写 v2 ${diff} 条）`;
  if (diff < 0) return en ? `(scanned ${counts.total}, ${Math.abs(diff)} cleaned)` : `（换钥扫描 ${counts.total} 条，此后清理 ${Math.abs(diff)} 条）`;
  return en ? `(matches last scan of ${counts.total})` : `（与上次换钥扫描 ${counts.total} 条一致）`;
});
const canExecute = (action) =>
  canExecuteCutoverAction(action, model.value, {
    canManageKeys: canManageKeys.value,
    forbidden: forbidden.value,
    stale: stale.value,
    loading: loading.value,
    submittingAction: submittingAction.value,
  });

const alertBanner = computed(() => {
  if (typeof isEnglish !== "undefined") void isEnglish.value;
  return resolveCutoverAlert(model.value, { canManageKeys: canManageKeys.value, stale: stale.value });
});

const filterTabs = computed(() => {
  const en = typeof isEnglish !== "undefined" && Boolean(isEnglish.value);
  const list = model.value?.inventory.targets || [];
  const pending = list.filter((x) => x.versionUnknown || x.v1LegacyCount > 0 || x.unkeyedCount > 0 || x.corruptCount > 0).length;
  const coveredActive = list.filter((x) => x.nonEmptyRows > 0 && !x.versionUnknown && x.v1LegacyCount === 0 && x.unkeyedCount === 0 && x.corruptCount === 0).length;
  const emptyClean = list.filter((x) => x.nonEmptyRows === 0 && !x.versionUnknown && x.v1LegacyCount === 0 && x.unkeyedCount === 0 && x.corruptCount === 0).length;
  return [
    { key: "all", label: en ? "All Domains" : "全部凭据域", count: list.length },
    { key: "pending", label: en ? "Pending / Corrupt" : "待迁移 / 异常", count: pending },
    { key: "covered", label: en ? "100% Ready" : "在用 100% 就绪", count: coveredActive },
    ...(emptyClean > 0 ? [{ key: "empty", label: en ? "Empty" : "无密文空域", count: emptyClean }] : []),
  ];
});

const filteredTargets = computed(() => {
  const list = model.value?.inventory.targets || [];
  if (filterKey.value === "pending") return list.filter((x) => x.versionUnknown || x.v1LegacyCount > 0 || x.unkeyedCount > 0 || x.corruptCount > 0);
  if (filterKey.value === "covered") return list.filter((x) => x.nonEmptyRows > 0 && !x.versionUnknown && x.v1LegacyCount === 0 && x.unkeyedCount === 0 && x.corruptCount === 0);
  if (filterKey.value === "empty") return list.filter((x) => x.nonEmptyRows === 0 && !x.versionUnknown && x.v1LegacyCount === 0 && x.unkeyedCount === 0 && x.corruptCount === 0);
  return list;
});

const activeFilteredTargets = computed(() =>
  filteredTargets.value.filter((x) => x.nonEmptyRows > 0 || x.corruptCount > 0 || x.v1LegacyCount > 0 || x.unkeyedCount > 0),
);
const emptyFilteredTargets = computed(() =>
  filteredTargets.value.filter((x) => x.nonEmptyRows === 0 && x.corruptCount === 0 && x.v1LegacyCount === 0 && x.unkeyedCount === 0),
);

const { thumbStyle, syncThumb } = useLiquidSegmented(filterTrackRef, filterKey);
const { scrollMaskAttrs, updateMask } = useLiquidScrollMask(matrixScrollRef);
const cutoverShimmer = useCompletionShimmer();
watch(
  () => [
    Boolean(model.value?.v2WriteEnabled),
    Boolean(reencryptComplete.value && !model.value?.jobBusy && (model.value?.inventory?.corruptCount || 0) === 0),
    Boolean(model.value?.rejectUnkeyedTokens),
  ],
  ([v2, reenc, rej]) => {
    cutoverShimmer.observe([
      { key: "step-v2", completed: v2 },
      { key: "step-reencrypt", completed: reenc },
      { key: "step-reject", completed: rej },
    ]);
  },
  { immediate: true },
);

watch(filteredTargets, () => { syncThumb(); updateMask(); });

function formatFriendlyKeyId(rawKid) {
  const raw = String(rawKid ?? "").trim();
  if (!raw) return "-";
  if (raw === "主轮换密钥（当前在用）" || raw === "configured_key") {
    return tt("主轮换密钥（当前在用）", "Active Primary Key");
  }
  const lower = raw.toLowerCase();
  if (lower === "primary" || raw === "初代主密钥") return tt("初代主密钥", "Primary Key");
  if (lower === "unkeyed") return tt("无标识旧密文", "Unkeyed");
  if (lower === "corrupt") return tt("异常密文", "Corrupt");
  const qMatch = raw.match(/^k(\d{4})q([1-4])$/i);
  if (qMatch) {
    const activeRaw = String(model.value?.activeKeyId || "").trim().toLowerCase();
    if (!activeRaw || activeRaw === lower || activeRaw === "主轮换密钥（当前在用）") {
      return tt("主轮换密钥（当前在用）", "Active Primary Key");
    }
    return tt(`${qMatch[1]} Q${qMatch[2]} 轮换密钥`, `${qMatch[1]} Q${qMatch[2]} Rotation Key`);
  }
  return raw;
}

function formatFriendlyKeyDist(byKeyId) {
  if (!byKeyId || typeof byKeyId !== "object") return formatKeyDistribution(byKeyId);
  const mapped = {};
  for (const [kid, count] of Object.entries(byKeyId)) {
    const num = Number(count);
    if (!Number.isFinite(num) || num <= 0) continue;
    const label = formatFriendlyKeyId(kid);
    mapped[label] = (mapped[label] || 0) + Math.trunc(num);
  }
  const entries = Object.entries(mapped).sort((a, b) => b[1] - a[1]);
  return entries.length ? entries.map(([k, v]) => `${k}: ${v}`).join(" · ") : tt("无密文", "Empty");
}

function sanitizeCutoverText(text) {
  let out = String(text ?? "");
  if (!out) return "";
  if (typeof isEnglish !== "undefined" && isEnglish.value) {
    out = out
      .replaceAll("主轮换密钥（当前在用）", "Active Primary Key")
      .replaceAll("初代主密钥", "Primary Key");
  }
  return out.replace(/\bk(\d{4})q([1-4])\b/gi, (m) => formatFriendlyKeyId(m));
}

const confirmMeta = computed(() => {
  const action = confirmDialog.action || "reencrypt";
  const specs = {
    reencrypt: {
      title: tt("确认启动在线逐批重加密", "Start Online Batch Re-encryption"),
      body: tt(
        `后台将按游标把 ${tableCount.value} 表 ${columnCount.value} 加密列中的存量密文重包装为当前活动密钥的 v2 信封，期间业务无需停机。`,
        `Re-encrypts legacy ciphertexts across ${tableCount.value} tables / ${columnCount.value} columns into v2 envelopes online without downtime.`,
      ),
      rollback: tt("双读内核始终兼容 v1 与 v2 信封。", "Dual-read kernel remains compatible with both v1 and v2 envelopes."),
      confirmText: tt("立即启动重加密", "Start Re-encryption"),
      confirmType: "primary",
    },
    reject_on: {
      title: tt("确认开启无 kid 令牌拦截", "Block Unkeyed Legacy Tokens"),
      body: tt("开启后服务端将拒绝任何未携带 kid 的旧版派生令牌。", "The server will reject any legacy derived tokens missing a key ID (kid)."),
      rollback: tt("在步骤 04 退役初代主密钥前可随时切回兼容放行。", "Can be reverted to compatibility mode at any time before Step 04."),
      confirmText: tt("确认开启拦截", "Block Legacy Tokens"),
      confirmType: "warning",
    },
    reject_off: {
      title: tt("确认回退兼容放行旧版令牌", "Revert to Legacy Token Compatibility"),
      body: tt("关闭拦截后临时允许无 kid 派生令牌（期间自动锁定初代主密钥退役门禁）。", "Temporarily accepts unkeyed tokens and locks primary key retirement."),
      rollback: tt("排查完毕后可随时重新开启拦截。", "Re-enable strict token blocking once verification completes."),
      confirmText: tt("确认回退放行", "Revert to Compat"),
      confirmType: "primary",
    },
    retire: {
      title: tt("确认永久退役初代主密钥", "Permanently Retire Primary Key"),
      body: tt("将校验全库初代主密钥引用为 0 且已开启令牌拦截，把主密钥锚点永久迁至当前命名密钥。", "Verifies zero primary references and strict token blocking, permanently rebinding to the active named key."),
      rollback: tt("执行前请确认新主密钥配置与离线备份已妥善归档。", "Ensure the active named key and offline backups are securely archived before proceeding."),
      confirmText: tt("确认退役初代主密钥", "Retire Primary Key"),
      confirmType: "danger",
    },
  };
  return specs[action] || specs.reencrypt;
});

function stopPolling() {
  if (pollTimer !== null) { clearTimeout(pollTimer); pollTimer = null; }
}

function schedulePollingIfBusy() {
  stopPolling();
  if (active && model.value?.jobBusy) {
    pollTimer = setTimeout(() => { void loadInventory({ silent: true }); }, 3000);
  }
}

async function loadInventory({ silent = false } = {}) {
  if (!active) {
    refreshOnActivate = true;
    return;
  }
  stopPolling();
  loadAbort?.abort();
  const controller = new AbortController();
  loadAbort = controller;
  const ticket = loadGate.begin("inventory");
  if (!silent) loading.value = true;
  try {
    const res = await getKeyRotationInventory({ signal: controller.signal });
    if (!loadGate.isCurrent(ticket)) return;
    rawPayload.value = res;
    forbidden.value = false;
    stale.value = false;
    loadError.value = null;
    schedulePollingIfBusy();
  } catch (err) {
    if (!loadGate.isCurrent(ticket) || err?.name === "AbortError") return;
    if (Number(err?.status) === 403) {
      forbidden.value = true;
      rawPayload.value = null;
      stopPolling();
      return;
    }
    loadError.value = err;
    stale.value = Boolean(rawPayload.value);
    stopPolling();
  } finally {
    if (loadGate.isCurrent(ticket) && !silent) loading.value = false;
  }
}

function openConfirm(action) {
  if (!canExecute(action)) return;
  confirmDialog.action = action;
  confirmDialog.visible = true;
}

async function executeConfirmedAction() {
  const action = confirmDialog.action;
  if (!canExecute(action) || !actionLock.acquire()) return;
  submittingAction.value = action;
  actionError.value = null;
  try {
    if (action === "reencrypt") {
      await startKeyRotation(auth.state.csrfToken);
      ElMessage.success(tt("已启动后台在线重加密任务", "Online batch re-encryption started"));
    } else if (action === "reject_on") {
      const res = await setRejectUnkeyedTokens(true, auth.state.csrfToken);
      if (res?.reject_unkeyed_tokens === false) ElMessage.warning(tt("未进入严格拦截态，请刷新核查覆盖率", "Strict mode not active; refresh and verify coverage"));
      else ElMessage.success(tt("已开启无 kid 旧版令牌拦截", "Unkeyed legacy tokens blocked"));
    } else if (action === "reject_off") {
      const res = await setRejectUnkeyedTokens(false, auth.state.csrfToken);
      if (res?.reject_unkeyed_tokens === true) ElMessage.warning(tt("服务端配置已锁定严格拦截模式", "Strict token blocking is locked by server config"));
      else ElMessage.success(tt("已回退为兼容放行旧版令牌", "Reverted to legacy token compatibility"));
    } else if (action === "retire") {
      await retirePrimaryMasterKey(auth.state.csrfToken);
      ElMessage.success(tt("初代主密钥已安全退役", "Primary master key retired"));
    }
    confirmDialog.visible = false;
    await loadInventory();
  } catch (err) {
    if (err?.data?.inventory && rawPayload.value) {
      const b = err.data.inventory;
      rawPayload.value = { ...rawPayload.value, inventory: b };
      const detail = tt(`（初代密钥=${b.primary_count ?? 0}，无标识=${b.unkeyed_count ?? 0}，异常=${b.corrupt_count ?? 0}）`, ` (primary=${b.primary_count ?? 0}, unkeyed=${b.unkeyed_count ?? 0}, corrupt=${b.corrupt_count ?? 0})`);
      err.message = `${err.message || tt("操作被安全门禁拦截", "Blocked by safety gate")}${detail}`;
    }
    actionError.value = err;
  } finally {
    submittingAction.value = "";
    actionLock.release();
  }
}

onMounted(() => { void loadInventory(); });
onDeactivated(() => {
  active = false;
  stopPolling();
});
onActivated(() => {
  if (active) return;
  active = true;
  if (refreshOnActivate) {
    refreshOnActivate = false;
    void loadInventory();
  } else if (!loading.value) schedulePollingIfBusy();
});
onBeforeUnmount(() => { active = false; stopPolling(); loadAbort?.abort(); loadGate.deactivate(); });
</script>

<style scoped>
.cutover-masthead { display: flex; align-items: center; justify-content: space-between; flex-wrap: wrap; gap: 12px; padding: 14px 18px; }
.cutover-masthead__main { display: flex; align-items: center; flex-wrap: wrap; gap: 10px; }
.cutover-masthead__title { margin: 0; font-size: 0.9375rem; font-weight: 650; }
.cutover-masthead__meta { font-size: 0.75rem; color: var(--lg-text-subtle); }
.cutover-alert { display: flex; align-items: center; flex-wrap: wrap; gap: 10px; padding: 12px 16px; }
.cutover-alert__text { margin: 0; font-size: 0.8125rem; color: var(--lg-text-body); }
.cutover-empty { padding: 20px; }
.cutover-empty__desc { margin: 10px 0 0; font-size: 0.8125rem; color: var(--lg-text-body); }
.cutover-kpis { display: grid; grid-template-columns: repeat(auto-fit, minmax(215px, 1fr)); gap: 14px; }
.cutover-kpi { padding: 16px 18px; display: flex; flex-direction: column; gap: 8px; }
.cutover-kpi__head { display: flex; align-items: center; justify-content: space-between; gap: 8px; flex-wrap: wrap; }
.cutover-kpi__label { font-size: 0.8125rem; font-weight: 600; color: var(--lg-text-body); word-break: keep-all; }
.cutover-kpi__value { font-size: clamp(1.65rem, 2.1vw, 2.05rem); font-weight: 720; line-height: 1.08; letter-spacing: -0.02em; color: var(--lg-text-strong); }
.cutover-kpi__sub { margin: 0; font-size: 0.75rem; color: var(--lg-text-subtle); display: flex; flex-direction: column; gap: 2px; }
.cutover-kpi__delta { color: var(--lg-text-subtle); opacity: 0.92; }
.cutover-panel { padding: 18px; display: flex; flex-direction: column; gap: 14px; }
.cutover-panel__header { display: flex; align-items: flex-start; justify-content: space-between; flex-wrap: wrap; gap: 12px; }
.cutover-panel__title { margin: 0; font-size: 0.9375rem; font-weight: 650; }
.cutover-panel__desc { margin: 4px 0 0; font-size: 0.8125rem; color: var(--lg-text-body); }
.cutover-panel__hint { font-size: 0.75rem; color: var(--lg-text-subtle); }
.cutover-steps { display: grid; grid-template-columns: repeat(auto-fit, minmax(235px, 1fr)); gap: 12px; }
.cutover-step { border-radius: var(--lg-radius-sm); padding: 14px; border: 1px solid var(--lg-row-border); display: flex; flex-direction: column; gap: 10px; }
.cutover-step.is-done { border-color: var(--lg-ok-rim); }
.cutover-step__top { display: flex; align-items: center; justify-content: space-between; flex-wrap: wrap; gap: 8px; }
.cutover-step__num { font-size: 0.75rem; font-weight: 700; color: var(--lg-text-subtle); }
.cutover-step__name { flex: 1; min-width: 140px; font-size: 0.8125rem; color: var(--lg-text-strong); word-break: keep-all; text-wrap: pretty; }
.cutover-step__body { margin: 0; font-size: 0.75rem; line-height: 1.5; color: var(--lg-text-body); flex: 1; }
.cutover-step__actions { display: flex; flex-wrap: wrap; gap: 8px; }
.cutover-matrix { max-height: 440px; overflow-y: auto; display: flex; flex-direction: column; gap: 8px; padding-right: 2px; }
.cutover-matrix__empty { padding: 20px; text-align: center; font-size: 0.8125rem; color: var(--lg-text-subtle); }
.cutover-row { display: grid; grid-template-columns: minmax(210px, 1.4fr) minmax(190px, 1.1fr) minmax(130px, 0.9fr) minmax(150px, 0.9fr); align-items: center; gap: 12px; padding: 10px 14px; border-radius: var(--lg-radius-sm); border: 1px solid var(--lg-row-border); }
.cutover-row__ident { display: flex; flex-direction: column; gap: 2px; min-width: 0; }
.cutover-row__title-line { display: flex; align-items: center; gap: 8px; }
.cutover-row__label { font-size: 0.8125rem; color: var(--lg-text-strong); }
.cutover-row__prefix { font-size: 0.75rem; padding: 1px 6px; border-radius: 6px; background: var(--lg-info-bg); color: var(--lg-info-fg); }
.cutover-row__coord { font-size: 0.75rem; color: var(--lg-text-subtle); overflow: hidden; text-overflow: ellipsis; white-space: nowrap; }
.cutover-row__counts { display: flex; flex-wrap: wrap; gap: 10px; font-size: 0.75rem; color: var(--lg-text-body); }
.cutover-row__counts .is-warn { color: var(--lg-warn-fg); }
.cutover-row__counts .is-err { color: var(--lg-err-fg); }
.cutover-row__keys { font-size: 0.75rem; color: var(--lg-text-subtle); overflow: hidden; text-overflow: ellipsis; white-space: nowrap; }
.cutover-row__progress { display: flex; align-items: center; justify-content: flex-end; gap: 10px; }
.cutover-bar { flex: 1; min-width: 64px; height: 6px; border-radius: var(--lg-radius-pill); background: var(--lg-track-bg); overflow: hidden; }
.cutover-bar__fill { height: 100%; border-radius: inherit; }
.cutover-bar__fill.is-ok { background: var(--lg-ok-fg); }
.cutover-bar__fill.is-empty { background: transparent; }
.cutover-bar__fill.is-warn { background: var(--lg-warn-fg); }
.cutover-bar__fill.is-err { background: var(--lg-err-fg); }
.cutover-advanced { padding: 10px 14px; border-radius: var(--lg-radius-sm); border: 1px solid var(--lg-row-border); font-size: 0.75rem; color: var(--lg-text-subtle); }
.cutover-advanced summary { cursor: pointer; font-weight: 600; color: var(--lg-text-body); }
.cutover-advanced__body { margin-top: 8px; display: flex; flex-direction: column; gap: 4px; line-height: 1.5; }
.cutover-empty-chips { margin-top: 10px; display: flex; flex-wrap: wrap; gap: 6px; }
.cutover-dialog__body { margin: 0 0 10px; font-size: 0.8125rem; line-height: 1.55; }
.cutover-dialog__rollback { margin: 0; font-size: 0.75rem; line-height: 1.5; color: var(--lg-text-subtle); }
@media (max-width: 920px) {
  .cutover-row { grid-template-columns: 1fr; gap: 8px; }
  .cutover-row__progress { justify-content: space-between; }
}
</style>
