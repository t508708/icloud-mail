<template>
  <div class="gov-panel page-stack lg-crystal-tray" :aria-label="t('obsSec.govTitle')">
    <RequestAlert v-if="error" :error="error" closable @close="error = null" />

    <section v-liquid-specular class="lg-crystal-panel lg-conic-rim lg-surface lg-tier-2 lg-motion-enter gov-card" :style="useLiquidStagger(0)">
      <div class="gov-card__head">
        <div>
          <h3>{{ t("obsSec.poolUtilizationLabel") }}</h3>
          <p class="field-help">
            {{ t("obsSec.govSubtitle") }}
            <template v-if="model.checked_at"> · {{ tt("采集于", "Checked") }} {{ formatTime(model.checked_at, { seconds: true }) }}</template>
          </p>
        </div>
        <span class="lg-badge lg-tabular gov-nowrap" :class="poolUsageTone">
          {{ t("obsSec.poolUtilizationLabel") }} {{ poolSummary.utilizationPctText }}
        </span>
      </div>

      <div class="gov-meter" role="progressbar" :aria-label="t('obsSec.poolUtilizationLabel')" :aria-valuenow="poolSummary.utilizationPct" aria-valuemin="0" aria-valuemax="100">
        <div class="gov-meter__track"><div class="gov-meter__fill lg-motion-state" :class="poolBarClass" :style="{ width: `${poolSummary.utilizationPct}%` }" /></div>
        <div class="gov-meter__caption lg-tabular">
          <span>{{ tt(`已占用 ${poolSummary.occupied} / 在池容量 ${poolSummary.enrolled}`, `Occupied ${poolSummary.occupied} / Enrolled ${poolSummary.enrolled}`) }}</span>
          <strong>{{ poolSummary.utilizationPctText }}</strong>
        </div>
      </div>

      <div class="gov-metrics lg-tabular">
        <div class="gov-metric lg-crystal-subrow"><span>{{ t("obsSec.poolUtilizationLabel") }}</span><strong>{{ poolSummary.utilizationPctText }}</strong></div>
        <div class="gov-metric lg-crystal-subrow"><span>{{ t("obsSec.poolEnrolledLabel") }}</span><strong>{{ formatNumber(poolSummary.enrolled) }}</strong></div>
        <div class="gov-metric lg-crystal-subrow"><span>{{ t("obsSec.poolUsedLabel") }}</span><strong>{{ formatNumber(poolSummary.used) }} / {{ formatNumber(poolSummary.leased) }}</strong></div>
        <div class="gov-metric lg-crystal-subrow">
          <span>{{ t("obsSec.poolAvailableLabel") }} / {{ t("obsSec.poolPausedLabel") }}</span>
          <strong>{{ formatNumber(poolSummary.available) }} / {{ formatNumber(poolSummary.paused) }}</strong>
          <small v-if="poolSummary.suspended > 0" class="gov-metric__sub">
            {{ tt("冻结 {n}", "{n} frozen", { n: formatNumber(poolSummary.suspended) }) }}
          </small>
        </div>
      </div>
    </section>

    <section v-liquid-specular class="lg-crystal-panel lg-conic-rim lg-surface lg-tier-2 lg-motion-enter gov-card" :style="useLiquidStagger(1)">
      <div class="gov-card__head">
        <div>
          <h3>{{ t("obsSec.archiveSectionTitle") }}</h3>
          <p class="field-help">{{ tt("当前保留策略：", "Retention policy: ") }}<strong>{{ localizedRetentionLabel }}</strong></p>
        </div>
        <span class="lg-badge lg-tabular gov-nowrap" :class="usageTone">
          {{ archiveStatusBadgeText }}
        </span>
      </div>

      <div class="gov-meter" role="progressbar" :aria-valuenow="isArchiveUnlimited ? 0 : archive.usage_pct" aria-valuemin="0" aria-valuemax="100">
        <div class="gov-meter__track"><div class="gov-meter__fill lg-motion-state" :class="usageBarClass" :style="{ width: `${isArchiveUnlimited ? 0 : archive.usage_pct}%` }" /></div>
        <div class="gov-meter__caption lg-tabular">
          <span>
            {{
              isArchiveUnlimited
                ? tt(`已用 ${archive.used_bytes_text} / 上限 不限`, `Used ${archive.used_bytes_text} / Cap Unlimited`)
                : tt(`已用 ${archive.used_bytes_text} / 上限 ${archive.max_bytes_text}`, `Used ${archive.used_bytes_text} / Cap ${archive.max_bytes_text}`)
            }}
          </span>
          <span>{{ isArchiveUnlimited ? tt("不限", "Unlimited") : archive.usage_pct_text }}</span>
        </div>
      </div>

      <div class="gov-metrics lg-tabular">
        <div class="gov-metric lg-crystal-subrow"><span>{{ tt("有效正文数", "Available Bodies") }}</span><strong>{{ formatNumber(archive.available_messages) }}</strong></div>
        <div class="gov-metric lg-crystal-subrow"><span>{{ tt("已淘汰数", "Evicted Bodies") }}</span><strong>{{ formatNumber(archive.evicted_messages) }}</strong></div>
        <div class="gov-metric lg-crystal-subrow"><span>{{ tt("超限 / 缺失", "Oversized / Missing") }}</span><strong>{{ formatNumber(archive.oversized_messages) }} / {{ formatNumber(archive.missing_messages) }}</strong></div>
        <div class="gov-metric lg-crystal-subrow"><span>{{ tt("最早可读取归档", "Oldest Archive") }}</span><strong>{{ archive.oldest_available_at ? formatTime(archive.oldest_available_at, { seconds: true }) : tt("暂无归档", "None") }}</strong></div>
      </div>

      <div class="gov-prune">
        <div class="gov-prune__inputs">
          <label class="gov-prune__label" for="gov-retention-days">{{ tt("单次保留天数（0 沿用配置）：", "Retention days (0 = use config):") }}</label>
          <el-input-number id="gov-retention-days" v-model="pruneDays" size="small" :min="0" :max="3650" :step="1" step-strictly controls-position="right" :placeholder="tt('默认', 'Default')" :disabled="!canManageGovernance || pruning" />
          <el-button size="small" type="primary" class="lg-motion-press" :loading="pruning" :disabled="!canManageGovernance || loading || savingPolicy" @click="handlePrune">{{ tt("执行安全收敛", "Prune Archive") }}</el-button>
          <el-button size="small" :loading="loading" :disabled="savingPolicy" @click="loadGovernance">{{ tt("刷新快照", "Refresh") }}</el-button>
        </div>
        <small v-if="!canManageGovernance" class="field-help">{{ tt("只读权限；需账号管理权限方可执行收敛。", "Read-only; account management permission required to prune.") }}</small>
      </div>
    </section>

    <section v-liquid-specular class="lg-crystal-panel lg-conic-rim lg-surface lg-tier-2 lg-motion-enter gov-card" :style="useLiquidStagger(2)">
      <div class="gov-card__head">
        <div>
          <h3>{{ tt("自动清理策略", "Auto Cleanup Policy") }}</h3>
          <p class="field-help">
            {{ tt("统一配置磁盘归档上限、历史元数据保留与孤儿文件巡检，保存后立即生效。", "Configure archive disk limits, metadata retention, and orphan file GC. Takes effect immediately on save.") }}
            <template v-if="policy.updated_at"> · {{ tt("更新于", "Updated") }} {{ formatTime(policy.updated_at, { seconds: true }) }}</template>
          </p>
        </div>
        <span class="lg-badge gov-nowrap" :class="policyForm.auto_cleanup_enabled ? 'lg-badge--ok' : 'lg-badge--warn'">
          {{ policyForm.auto_cleanup_enabled ? tt("自动清理已开启", "Auto Cleanup On") : tt("自动清理已暂停", "Auto Cleanup Paused") }}
        </span>
      </div>

      <div class="gov-policy-switches">
        <div class="gov-policy-switch lg-crystal-subrow">
          <div>
            <label class="gov-policy__label" for="gov-policy-auto-cleanup">{{ tt("自动清理总开关", "Auto Cleanup Master Switch") }}</label>
            <small class="field-help">{{ tt("关闭后停止后台周期清理，仍可手动执行安全收敛。", "Pauses background cleanup jobs while keeping manual prune available.") }}</small>
          </div>
          <el-switch
            id="gov-policy-auto-cleanup"
            v-model="policyForm.auto_cleanup_enabled"
            inline-prompt
            :active-text="tt('开启', 'On')"
            :inactive-text="tt('关闭', 'Off')"
            :disabled="!canManageGovernance || savingPolicy"
          />
        </div>

        <div class="gov-policy-switch lg-crystal-subrow">
          <div>
            <label class="gov-policy__label" for="gov-policy-clear-search">{{ tt("清空已淘汰全文索引正文", "Clear Evicted Search Body") }}</label>
            <small class="field-help">{{ tt("正文被淘汰时同步清空全文检索冗余文本，降低数据库体积。", "Clears search index body text upon eviction to curb DB growth.") }}</small>
          </div>
          <el-switch
            id="gov-policy-clear-search"
            v-model="policyForm.clear_evicted_search_body"
            inline-prompt
            :active-text="tt('开启', 'On')"
            :inactive-text="tt('关闭', 'Off')"
            :disabled="!canManageGovernance || savingPolicy"
          />
        </div>

        <div class="gov-policy-switch lg-crystal-subrow">
          <div>
            <label class="gov-policy__label" for="gov-policy-orphan-gc">{{ tt("孤儿文件巡检开关", "Orphan Archive File GC") }}</label>
            <small class="field-help">{{ tt("定期清理磁盘上已无数据库引用的残留归档文件。", "Periodically removes disk archive files no longer referenced in DB.") }}</small>
          </div>
          <el-switch
            id="gov-policy-orphan-gc"
            v-model="policyForm.orphan_file_gc_enabled"
            inline-prompt
            :active-text="tt('开启', 'On')"
            :inactive-text="tt('关闭', 'Off')"
            :disabled="!canManageGovernance || savingPolicy"
          />
        </div>
      </div>

      <div class="gov-policy-grid">
        <div class="gov-policy-field lg-crystal-subrow">
          <div class="gov-policy-field__head">
            <label class="gov-policy__label" for="gov-policy-disk-limit">{{ tt("磁盘上限 (GB)", "Disk Cap (GB)") }}</label>
            <span class="gov-policy-field__preview lg-tabular">{{ diskLimitPreviewText }}</span>
          </div>
          <el-input-number
            id="gov-policy-disk-limit"
            v-model="policyForm.disk_limit_gb"
            size="small"
            :min="0"
            :max="1024"
            :step="0.5"
            :precision="4"
            controls-position="right"
            :disabled="!canManageGovernance || savingPolicy"
          />
          <small class="field-help">{{ tt("0 = 不限；开启上限时合法范围为 0.0625 ~ 1024 GB（64 MiB ~ 1 TiB）。", "0 = Unlimited; when set, valid range is 0.0625–1024 GB (64 MiB–1 TiB).") }}</small>
        </div>

        <div class="gov-policy-field lg-crystal-subrow">
          <label class="gov-policy__label" for="gov-policy-disk-retention">{{ tt("磁盘保留天数", "Disk Retention Days") }}</label>
          <el-input-number
            id="gov-policy-disk-retention"
            v-model="policyForm.disk_retention_days"
            size="small"
            :min="0"
            :max="3650"
            :step="1"
            step-strictly
            controls-position="right"
            :disabled="!canManageGovernance || savingPolicy"
          />
          <small class="field-help">{{ tt("0 = 不按天数淘汰磁盘正文（仅按容量上限 FIFO）；范围 0 ~ 3650 天。", "0 = No age-based disk eviction (FIFO by cap only); range 0–3650 days.") }}</small>
        </div>

        <div class="gov-policy-field lg-crystal-subrow">
          <label class="gov-policy__label" for="gov-policy-meta-retention">{{ tt("DB 元数据保留天数", "DB Metadata Retention Days") }}</label>
          <el-input-number
            id="gov-policy-meta-retention"
            v-model="policyForm.metadata_retention_days"
            size="small"
            :min="0"
            :max="3650"
            :step="1"
            step-strictly
            controls-position="right"
            :disabled="!canManageGovernance || savingPolicy"
          />
          <small class="field-help">{{ tt("0 = 不删除历史记录；开启时合法范围为 7 ~ 3650 天。", "0 = Never delete history records; when enabled, valid range is 7–3650 days.") }}</small>
        </div>

        <div class="gov-policy-field lg-crystal-subrow">
          <label class="gov-policy__label" for="gov-policy-keep-latest">{{ tt("每别名保底条数", "Keep Latest Per Alias") }}</label>
          <el-input-number
            id="gov-policy-keep-latest"
            v-model="policyForm.keep_latest_per_alias"
            size="small"
            :min="1"
            :max="100"
            :step="1"
            step-strictly
            controls-position="right"
            :disabled="!canManageGovernance || savingPolicy"
          />
          <small class="field-help">{{ tt("每个别名至少保留最近 N 封邮件（1 ~ 100 条），避免关键收件被误删。", "Always keep at least the latest N messages per alias (1–100).") }}</small>
        </div>

        <div class="gov-policy-field lg-crystal-subrow">
          <label class="gov-policy__label" for="gov-policy-batch-retention">{{ tt("批量任务保留天数", "Batch Job Retention Days") }}</label>
          <el-input-number
            id="gov-policy-batch-retention"
            v-model="policyForm.batch_job_retention_days"
            size="small"
            :min="7"
            :max="3650"
            :step="1"
            step-strictly
            controls-position="right"
            :disabled="!canManageGovernance || savingPolicy"
          />
          <small class="field-help">{{ tt("历史批量任务审计与进度保留天数（7 ~ 3650 天）。", "Retention period for historical batch job records (7–3650 days).") }}</small>
        </div>

        <div class="gov-policy-field lg-crystal-subrow">
          <label class="gov-policy__label" for="gov-policy-unattributed-retention">{{ tt("未归属邮件保留天数", "Unattributed Mail Retention Days") }}</label>
          <el-input-number
            id="gov-policy-unattributed-retention"
            v-model="policyForm.unattributed_retention_days"
            size="small"
            :min="7"
            :max="3650"
            :step="1"
            step-strictly
            controls-position="right"
            :disabled="!canManageGovernance || savingPolicy"
          />
          <small class="field-help">{{ tt("无法匹配到具体别名的未归属邮件保留天数（7 ~ 3650 天）。", "Retention period for unattributed messages (7–3650 days).") }}</small>
        </div>
      </div>

      <p v-if="policyValidationError" class="gov-policy-error" role="alert">{{ policyValidationError }}</p>

      <div class="gov-policy-actions">
        <el-button
          size="small"
          type="primary"
          class="lg-motion-press"
          :loading="savingPolicy"
          :disabled="!canManageGovernance || loading || pruning || !policyLoaded || Boolean(policyValidationError)"
          @click="handleSavePolicy"
        >
          {{ tt("保存策略", "Save Policy") }}
        </el-button>
        <el-button
          size="small"
          :disabled="savingPolicy || !policyDirty"
          @click="resetPolicyForm"
        >
          {{ tt("恢复已保存值", "Reset Changes") }}
        </el-button>
        <small v-if="!canManageGovernance" class="field-help">{{ tt("只读权限；需账号管理权限方可修改自动清理策略。", "Read-only; account management permission required to update policy.") }}</small>
      </div>
    </section>

    <section v-liquid-specular class="lg-crystal-panel lg-conic-rim lg-surface lg-tier-2 lg-motion-enter gov-card" :style="useLiquidStagger(3)">
      <div class="gov-card__head">
        <div>
          <h3>{{ tt("多项目资源与成本分摊排行", "Project Resource & Cost Allocation") }}</h3>
          <p class="field-help">
            {{
              hasRecentActivity7d
                ? tt("按近 7 日领号、核销与 Webhook 活动单元折算资源占比。", "Allocated by 7-day claims, commits, and webhook delivery units.")
                : tt("近 7 日无新增活动，按当前存量持有别名与归档存储展示占比。", "No 7-day activity; showing static share by occupied aliases and archive storage.")
            }}
          </p>
        </div>
        <span class="lg-badge lg-badge--info lg-tabular gov-nowrap">{{ tt(`共 ${model.clients.length} 个项目`, `${model.clients.length} Projects`) }}</span>
      </div>

      <EmptyState
        v-if="!loading && model.clients.length === 0"
        :title="tt('暂无项目分摊记录', 'No project usage records')"
        :description="tt('创建邮箱池项目并产生领号后将自动展示分摊排行。', 'Create a pool project and claim mailboxes to track allocation.')"
      />
      <template v-else>
        <p class="obs-swipe-hint">{{ t("common.swipeTableHint") }}</p>
        <div class="gov-table-wrap" role="region" :aria-label="tt('多项目资源与成本分摊排行表', 'Project allocation table')" tabindex="0">
          <table class="gov-table lg-tabular">
            <thead>
              <tr>
                <th>{{ tt("项目", "Project") }}</th>
                <th>{{ tt("状态", "Status") }}</th>
                <th>{{ tt("租约 / 占用", "Leases / Occupied") }}</th>
                <th>{{ tt("共享", "Shared") }}</th>
                <th>{{ tt("归档邮件", "Archived Mail") }}</th>
                <th>{{ tt("7d 领 / 销 / 推", "7d Claim / Commit / Hook") }}</th>
                <th>{{ tt("7d 单元", "7d Units") }}</th>
                <th>{{ hasRecentActivity7d ? tt("活动占比", "Activity Share") : tt("持有占比", "Holding Share") }}</th>
              </tr>
            </thead>
            <tbody>
              <tr v-for="item in sortedClients" :key="item.client_id" class="gov-row lg-crystal-subrow">
                <td><strong>{{ item.client_name }}</strong></td>
                <td><span class="lg-badge gov-nowrap" :class="item.enabled ? 'lg-badge--ok' : 'lg-badge--warn'">{{ item.enabled ? tt("启用", "Enabled") : tt("停用", "Disabled") }}</span></td>
                <td>{{ item.active_leases }} / {{ resolveClientOccupiedAliases(item) }}</td>
                <td>{{ item.shared_aliases }}</td>
                <td>{{ item.archived_messages }} ({{ item.archived_bytes_text || formatGovernanceBytes(item.archived_bytes) }})</td>
                <td>{{ item.claims_7d }} / {{ item.commits_7d }} / {{ item.webhook_deliveries_7d }}</td>
                <td><strong>{{ hasRecentActivity7d ? item.activity_units_7d : tt("静默 0", "Idle 0") }}</strong></td>
                <td class="gov-row__share">
                  <template v-if="hasRecentActivity7d || hasAnyStaticHolding">
                    <div class="gov-share-bar" aria-hidden="true"><div class="gov-share-bar__fill" :style="{ width: `${resolveClientSharePct(item)}%` }" /></div>
                    <span>{{ resolveClientShareText(item) }}</span>
                  </template>
                  <span v-else class="field-help">{{ tt("无占用", "None") }}</span>
                </td>
              </tr>
            </tbody>
          </table>
        </div>
      </template>
    </section>
  </div>
</template>

<script setup>
import { computed, onBeforeUnmount, onMounted, reactive, ref } from "vue";
import { ElMessage } from "element-plus";

import { apiRequest } from "../api/client.js";
import {
  buildResourceGovernancePolicyPayload,
  bytesToGovernanceGB,
  formatGovernanceBytes,
  governanceGBToBytes,
  normalizeResourceGovernance,
  pruneResourceGovernance,
  updateResourceGovernancePolicy,
  validateResourceGovernancePolicy,
} from "../api/ops.js";
import { useLiquidStagger, vLiquidSpecular } from "../composables/useLiquidMotion.js";
import { useI18n as _useI18n } from "../i18n/index.js";
import { useAuth } from "../stores/auth.js";
import { createLatestRequestGate } from "../utils/asyncState.js";
import { formatNumber, formatTime } from "../utils/format.js";
import EmptyState from "./EmptyState.vue";
import RequestAlert from "./RequestAlert.vue";

const _i18n = typeof _useI18n === "function" ? _useI18n() : null;
const t = _i18n ? _i18n.t : (k) => k;
const tt = _i18n ? _i18n.tt : (zh) => zh;
const isEnglish = _i18n ? _i18n.isEnglish : { value: false };

const auth = useAuth();
const loading = ref(false), pruning = ref(false), savingPolicy = ref(false), policyLoaded = ref(false), error = ref(null), pruneDays = ref(undefined);
const model = ref(normalizeResourceGovernance({}));
const rawPool = ref({});
const loadGate = createLatestRequestGate();
let alive = true, abortCtrl = null, statsAbortCtrl = null, pruneAbortCtrl = null, policyAbortCtrl = null;

const canViewGovernance = computed(() => auth.canAccount(0, "view"));
const canManageGovernance = computed(() => auth.canAccount(0, "manage_account"));
const archive = computed(() => model.value.archive);
const policy = computed(() => model.value.policy);

const policyForm = reactive({
  auto_cleanup_enabled: true,
  disk_limit_gb: bytesToGovernanceGB(model.value.policy.disk_limit_bytes),
  disk_retention_days: model.value.policy.disk_retention_days,
  metadata_retention_days: model.value.policy.metadata_retention_days,
  keep_latest_per_alias: model.value.policy.keep_latest_per_alias,
  clear_evicted_search_body: model.value.policy.clear_evicted_search_body,
  batch_job_retention_days: model.value.policy.batch_job_retention_days,
  unattributed_retention_days: model.value.policy.unattributed_retention_days,
  orphan_file_gc_enabled: model.value.policy.orphan_file_gc_enabled,
});

function syncPolicyForm(nextPolicy) {
  if (!nextPolicy) return;
  policyForm.auto_cleanup_enabled = Boolean(nextPolicy.auto_cleanup_enabled);
  policyForm.disk_limit_gb = bytesToGovernanceGB(nextPolicy.disk_limit_bytes);
  policyForm.disk_retention_days = Number(nextPolicy.disk_retention_days) || 0;
  policyForm.metadata_retention_days = Number(nextPolicy.metadata_retention_days) || 0;
  policyForm.keep_latest_per_alias = Math.max(1, Number(nextPolicy.keep_latest_per_alias) || 5);
  policyForm.clear_evicted_search_body = Boolean(nextPolicy.clear_evicted_search_body);
  policyForm.batch_job_retention_days = Number(nextPolicy.batch_job_retention_days) || 90;
  policyForm.unattributed_retention_days = Number(nextPolicy.unattributed_retention_days) || 30;
  policyForm.orphan_file_gc_enabled = Boolean(nextPolicy.orphan_file_gc_enabled);
}

function resetPolicyForm() {
  syncPolicyForm(policy.value);
}

const currentPolicyPayload = computed(() => buildResourceGovernancePolicyPayload({
  auto_cleanup_enabled: policyForm.auto_cleanup_enabled,
  disk_limit_bytes: governanceGBToBytes(policyForm.disk_limit_gb),
  disk_retention_days: policyForm.disk_retention_days,
  metadata_retention_days: policyForm.metadata_retention_days,
  keep_latest_per_alias: policyForm.keep_latest_per_alias,
  clear_evicted_search_body: policyForm.clear_evicted_search_body,
  batch_job_retention_days: policyForm.batch_job_retention_days,
  unattributed_retention_days: policyForm.unattributed_retention_days,
  orphan_file_gc_enabled: policyForm.orphan_file_gc_enabled,
}));

const policyValidationError = computed(() => validateResourceGovernancePolicy(currentPolicyPayload.value));

const diskLimitPreviewText = computed(() => {
  const bytes = currentPolicyPayload.value.disk_limit_bytes;
  return bytes === 0 ? tt("不限", "Unlimited") : formatGovernanceBytes(bytes);
});

const policyDirty = computed(() => {
  const saved = buildResourceGovernancePolicyPayload(policy.value);
  const current = currentPolicyPayload.value;
  return Object.keys(saved).some((key) => saved[key] !== current[key]);
});

const isArchiveUnlimited = computed(() => Number(archive.value?.max_bytes) === 0);

const archiveStatusBadgeText = computed(() => {
  if (isArchiveUnlimited.value) {
    return tt("容量不限", "Unlimited");
  }
  if (!archive.value.configured) {
    return tt("归档未启用", "Archive Disabled");
  }
  return `${tt("存储占用", "Used")} ${archive.value.usage_pct_text}`;
});

const localizedRetentionLabel = computed(() => {
  const days = Number(archive.value?.retention_days) || 0;
  if (days === 0 && isArchiveUnlimited.value) {
    return tt("容量不限（按天数或手动清理）", "Unlimited cap (by retention days or manual prune)");
  }
  return days === 0 ? tt("按容量上限 FIFO 淘汰", "FIFO eviction by capacity cap") : tt(`${days} 天自动淘汰`, `${days}-day auto-eviction`);
});

function resolveClientOccupiedAliases(c) {
  if (c?.has_occupied_aliases || (c?.occupied_aliases != null && c?.has_occupied_aliases !== false)) {
    return Math.max(0, Number(c.occupied_aliases) || 0);
  }
  return Math.max(0, (Number(c?.active_leases) || 0) + (Number(c?.shared_aliases) || 0));
}

const totalOccupiedAliases = computed(() => model.value.clients.reduce((sum, c) => sum + resolveClientOccupiedAliases(c), 0));
const totalArchivedBytes = computed(() => model.value.clients.reduce((sum, c) => sum + (Number(c?.archived_bytes) || 0), 0));
const totalArchivedMessages = computed(() => model.value.clients.reduce((sum, c) => sum + (Number(c?.archived_messages) || 0), 0));
const hasServerStorageShare = computed(() => model.value.clients.some((c) => Boolean(c?.has_storage_share) && (Number(c?.storage_share_pct) || 0) > 0));
const hasRecentActivity7d = computed(() => model.value.clients.some((c) => (Number(c.activity_units_7d) || 0) > 0));
const hasAnyStaticHolding = computed(
  () => totalOccupiedAliases.value > 0 || totalArchivedBytes.value > 0 || totalArchivedMessages.value > 0 || hasServerStorageShare.value,
);

const poolSummary = computed(() => {
  const p = rawPool.value && typeof rawPool.value === "object" ? rawPool.value : {};
  const hasPoolPayload = Object.keys(p).length > 0;
  const available = Math.max(0, Math.trunc(Number(p.available) || 0));
  const leased = Math.max(0, Math.trunc(Number(p.leased) || 0));
  const used = hasPoolPayload ? Math.max(0, Math.trunc(Number(p.used) || 0)) : totalOccupiedAliases.value;
  const paused = Math.max(0, Math.trunc(Number(p.paused) || 0));
  const suspended = Math.max(0, Math.trunc(Number(p.suspended) || 0));
  const occupied = Number.isFinite(Number(p.occupied)) ? Math.max(0, Math.trunc(Number(p.occupied))) : used + leased;
  const rawEnrolled = Number(p.enrolled ?? p.total_enrolled ?? p.capacity);
  const enrolled = Number.isFinite(rawEnrolled) && rawEnrolled > 0 ? Math.trunc(rawEnrolled) : available + leased + used + paused;
  const rawPct = p.pool_utilization_percent ?? p.utilization_pct ?? p.utilizationPct;
  const pct = rawPct !== undefined && rawPct !== null && Number.isFinite(Number(rawPct))
    ? Math.min(100, Math.max(0, Math.round(Number(rawPct) * 10) / 10))
    : enrolled > 0
      ? Math.min(100, Math.max(0, Math.round((occupied / enrolled) * 1000) / 10))
      : 0;
  return {
    available,
    leased,
    used,
    paused,
    suspended,
    occupied,
    enrolled,
    utilizationPct: pct,
    utilizationPctText: `${pct.toFixed(1)}%`,
  };
});

const poolUsageTone = computed(() => (poolSummary.value.utilizationPct >= 90 ? "lg-badge--err" : poolSummary.value.utilizationPct >= 75 ? "lg-badge--warn" : "lg-badge--ok"));
const poolBarClass = computed(() => (poolSummary.value.utilizationPct >= 90 ? "is-high" : poolSummary.value.utilizationPct >= 75 ? "is-mid" : "is-ok"));

function staticHoldingScore(c) {
  if (hasServerStorageShare.value) return Number(c?.storage_share_pct) || 0;
  if (totalOccupiedAliases.value > 0) return resolveClientOccupiedAliases(c);
  if (totalArchivedBytes.value > 0) return Number(c?.archived_bytes) || 0;
  return Number(c?.archived_messages) || 0;
}

const sortedClients = computed(() => {
  const list = [...model.value.clients];
  if (hasRecentActivity7d.value || !hasAnyStaticHolding.value) return list;
  return list.sort((a, b) => staticHoldingScore(b) - staticHoldingScore(a));
});

function resolveClientSharePct(item) {
  if (hasRecentActivity7d.value) return Number(item.cost_share_pct) || 0;
  if (!hasAnyStaticHolding.value) return 0;
  if (hasServerStorageShare.value) return Math.min(100, Math.max(0, Number(item.storage_share_pct) || 0));
  const denom = totalOccupiedAliases.value > 0 ? totalOccupiedAliases.value : totalArchivedBytes.value > 0 ? totalArchivedBytes.value : totalArchivedMessages.value;
  if (denom <= 0) return 0;
  return Math.min(100, Math.round((staticHoldingScore(item) / denom) * 1000) / 10);
}

function resolveClientShareText(item) {
  if (hasRecentActivity7d.value) return item.cost_share_pct_text;
  if (hasServerStorageShare.value && item.storage_share_pct_text) return item.storage_share_pct_text;
  return `${resolveClientSharePct(item).toFixed(1)}%`;
}

const usageTone = computed(() => (isArchiveUnlimited.value || !archive.value.configured ? "lg-badge--info" : archive.value.usage_pct >= 90 ? "lg-badge--err" : archive.value.usage_pct >= 75 ? "lg-badge--warn" : "lg-badge--ok"));
const usageBarClass = computed(() => (isArchiveUnlimited.value ? "is-ok" : archive.value.usage_pct >= 90 ? "is-high" : archive.value.usage_pct >= 75 ? "is-mid" : "is-ok"));

async function loadGovernance() {
  if (!canViewGovernance.value || savingPolicy.value) return;
  const ticket = loadGate.begin("resource-governance");
  statsAbortCtrl?.abort();
  abortCtrl?.abort();
  const ctrl = new AbortController();
  abortCtrl = ctrl;
  loading.value = true;
  error.value = null;
  try {
    const raw = await apiRequest("/system/resource-governance", { method: "GET", signal: ctrl.signal });
    if (alive && loadGate.isCurrent(ticket)) {
      const root = raw && typeof raw === "object" && !Array.isArray(raw) ? (raw.data && typeof raw.data === "object" ? raw.data : raw) : {};
      rawPool.value = root.pool && typeof root.pool === "object" ? root.pool : root.pool_utilization_percent != null ? { pool_utilization_percent: root.pool_utilization_percent } : {};
      const nextModel = normalizeResourceGovernance(raw);
      model.value = nextModel;
      const hasValidPolicy = Boolean(root.policy && typeof root.policy === "object" && !Array.isArray(root.policy));
      if (hasValidPolicy) {
        syncPolicyForm(nextModel.policy);
        policyLoaded.value = true;
      }
    }
  } catch (err) {
    if (alive && err?.name !== "AbortError" && loadGate.isCurrent(ticket)) error.value = err;
  } finally {
    if (alive && loadGate.isCurrent(ticket)) loading.value = false;
  }
}

async function refreshGovernanceStatsSilently() {
  if (!canViewGovernance.value) return;
  loadGate.invalidate();
  abortCtrl?.abort();
  loading.value = false;
  statsAbortCtrl?.abort();
  const ctrl = new AbortController();
  statsAbortCtrl = ctrl;
  try {
    const raw = await apiRequest("/system/resource-governance", { method: "GET", signal: ctrl.signal });
    if (!alive || ctrl.signal.aborted || statsAbortCtrl !== ctrl) return;
    const root = raw && typeof raw === "object" && !Array.isArray(raw) ? (raw.data && typeof raw.data === "object" ? raw.data : raw) : {};
    rawPool.value = root.pool && typeof root.pool === "object" ? root.pool : root.pool_utilization_percent != null ? { pool_utilization_percent: root.pool_utilization_percent } : {};
    const nextModel = normalizeResourceGovernance(raw);
    model.value = {
      ...model.value,
      archive: nextModel.archive,
      clients: nextModel.clients,
      checked_at: nextModel.checked_at,
    };
  } catch {
    // Silent background stats refresh after a successful policy save must not
    // clobber error state or overwrite in-progress policyForm edits.
  } finally {
    if (statsAbortCtrl === ctrl) statsAbortCtrl = null;
  }
}

async function handleSavePolicy() {
  if (!canManageGovernance.value || !policyLoaded.value || savingPolicy.value || pruning.value) return;
  if (policyValidationError.value) {
    ElMessage.warning(policyValidationError.value);
    return;
  }
  loadGate.invalidate();
  abortCtrl?.abort();
  loading.value = false;
  statsAbortCtrl?.abort();
  policyAbortCtrl?.abort();
  const ctrl = new AbortController();
  policyAbortCtrl = ctrl;
  savingPolicy.value = true;
  error.value = null;
  try {
    const res = await updateResourceGovernancePolicy(currentPolicyPayload.value, {
      csrfToken: auth.state.csrfToken,
      signal: ctrl.signal,
    });
    if (!alive || ctrl.signal.aborted) return;
    model.value = {
      ...model.value,
      policy: res.policy,
      ...(res.archive ? { archive: res.archive } : {}),
    };
    syncPolicyForm(res.policy);
    ElMessage.success(
      isEnglish.value
        ? "Auto cleanup policy saved and applied."
        : "自动清理策略已保存并生效。",
    );
    if (res.archive_refresh_error || !res.archive) {
      void refreshGovernanceStatsSilently();
    }
  } catch (err) {
    if (alive && !ctrl.signal.aborted && err?.name !== "AbortError") error.value = err;
  } finally {
    if (alive && policyAbortCtrl === ctrl) savingPolicy.value = false;
  }
}

async function handlePrune() {
  if (!canManageGovernance.value || pruning.value || savingPolicy.value) return;
  pruneAbortCtrl?.abort();
  const ctrl = new AbortController();
  pruneAbortCtrl = ctrl;
  pruning.value = true;
  error.value = null;
  try {
    const payload = pruneDays.value !== undefined && pruneDays.value !== null ? { retention_days: pruneDays.value } : {};
    const res = await pruneResourceGovernance(payload, { csrfToken: auth.state.csrfToken, signal: ctrl.signal });
    if (!alive || ctrl.signal.aborted) return;
    ElMessage.success(
      isEnglish.value
        ? `Archive pruned: evicted ${res.retention_evicted_messages} bodies, freed ${formatGovernanceBytes(res.retention_freed_bytes)}`
        : `安全收敛完成：淘汰 ${res.retention_evicted_messages} 封归档正文，释放 ${formatGovernanceBytes(res.retention_freed_bytes)}`,
    );
    await loadGovernance();
  } catch (err) {
    if (alive && !ctrl.signal.aborted && err?.name !== "AbortError") error.value = err;
  } finally {
    if (alive && pruneAbortCtrl === ctrl) pruning.value = false;
  }
}

defineExpose({ reload: loadGovernance });
onMounted(loadGovernance);
onBeforeUnmount(() => {
  alive = false;
  abortCtrl?.abort();
  statsAbortCtrl?.abort();
  pruneAbortCtrl?.abort();
  policyAbortCtrl?.abort();
  loadGate.deactivate();
});
</script>

<style scoped>
.gov-card { padding: 16px 18px; display: grid; gap: 14px; }
.gov-card__head { display: flex; justify-content: space-between; align-items: flex-start; gap: 12px; flex-wrap: wrap; }
.gov-card__head h3 { margin: 0 0 4px; font-size: 15px; font-weight: 650; }
.gov-nowrap { white-space: nowrap; }
.obs-swipe-hint { margin: 0; font-size: 12px; color: var(--lg-text-subtle); }
.gov-meter { display: grid; gap: 6px; }
.gov-meter__track { height: 8px; border-radius: var(--lg-radius-pill); background: var(--lg-track-bg); overflow: hidden; }
.gov-meter__fill { height: 100%; border-radius: inherit; background: var(--success); }
.gov-meter__fill.is-mid { background: var(--warning); }
.gov-meter__fill.is-high { background: var(--danger); }
.gov-meter__caption { display: flex; justify-content: space-between; font-size: 12px; color: var(--lg-text-subtle); }
.gov-metrics { display: grid; grid-template-columns: repeat(auto-fit, minmax(150px, 1fr)); gap: 10px; }
.gov-metric { padding: 10px 12px; border-radius: var(--lg-radius-sm); border: 1px solid var(--lg-row-border); display: grid; gap: 4px; }
.gov-metric span { font-size: 12px; color: var(--lg-text-subtle); }
.gov-metric strong { font-size: 14px; color: var(--lg-text-strong); }
.gov-metric__sub { font-size: 11px; color: var(--lg-text-subtle); }
.gov-prune { display: grid; gap: 6px; padding-top: 8px; border-top: 1px solid var(--lg-row-border); }
.gov-prune__inputs { display: flex; align-items: center; flex-wrap: wrap; gap: 8px; }
.gov-prune__label { font-size: 13px; color: var(--lg-text-body); }
.gov-policy-switches { display: grid; grid-template-columns: repeat(auto-fit, minmax(240px, 1fr)); gap: 10px; }
.gov-policy-switch { padding: 10px 12px; border-radius: var(--lg-radius-sm); border: 1px solid var(--lg-row-border); display: flex; justify-content: space-between; align-items: center; gap: 12px; }
.gov-policy-grid { display: grid; grid-template-columns: repeat(auto-fit, minmax(220px, 1fr)); gap: 10px; }
.gov-policy-field { padding: 10px 12px; border-radius: var(--lg-radius-sm); border: 1px solid var(--lg-row-border); display: grid; gap: 6px; align-content: start; }
.gov-policy-field__head { display: flex; justify-content: space-between; align-items: center; gap: 8px; }
.gov-policy-field__preview { font-size: 12px; font-weight: 600; color: var(--lg-text-strong); }
.gov-policy__label { font-size: 13px; font-weight: 600; color: var(--lg-text-strong); display: block; }
.gov-policy-error { margin: 0; font-size: 12px; color: var(--danger); font-weight: 500; }
.gov-policy-actions { display: flex; align-items: center; flex-wrap: wrap; gap: 8px; padding-top: 4px; border-top: 1px solid var(--lg-row-border); }
.gov-table-wrap { overflow-x: auto; max-width: 100%; }
.gov-table { width: 100%; min-width: 720px; border-collapse: separate; border-spacing: 0 6px; font-size: 13px; }
.gov-table th { text-align: left; padding: 6px 10px; font-size: 12px; font-weight: 600; color: var(--lg-text-subtle); white-space: nowrap; }
.gov-row { transition: background-color 160ms var(--lg-ease-out); }
.gov-row:hover { background: var(--lg-row-hover-bg); }
.gov-row td { padding: 10px; border-top: 1px solid var(--lg-row-border); border-bottom: 1px solid var(--lg-row-border); color: var(--lg-text-body); }
.gov-row td:first-child { border-left: 1px solid var(--lg-row-border); border-radius: 10px 0 0 10px; color: var(--lg-text-strong); }
.gov-row td:last-child { border-right: 1px solid var(--lg-row-border); border-radius: 0 10px 10px 0; }
.gov-row__share { display: flex; align-items: center; gap: 8px; min-width: 130px; }
.gov-share-bar { flex: 1; height: 6px; border-radius: var(--lg-radius-pill); background: var(--lg-track-bg); overflow: hidden; }
.gov-share-bar__fill { height: 100%; border-radius: inherit; background: var(--primary); }
@media (max-width: 640px) { .gov-card { padding: 14px; } .gov-prune__inputs, .gov-policy-actions { align-items: stretch; } }
</style>
