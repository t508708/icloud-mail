<template>
  <section v-if="restricted" class="ops-card obs-restricted-card lg-crystal-panel lg-conic-rim lg-surface" role="status">
    <h3>{{ t("obsSec.egressTitle") }}</h3>
    <p class="obs-permission-note">
      {{ tt("当前角色无全局查看权限，已跳过代理出口熔断状态采集。", "Global view permission required to inspect egress circuit breakers.") }}
    </p>
  </section>
  <div v-else class="egress-stack">
    <section class="ops-card lg-crystal-panel lg-conic-rim lg-surface">
      <div class="egress-card-head">
        <div>
          <h3>{{ t("obsSec.egressTitle") }}</h3>
          <p class="field-help">{{ t("obsSec.egressSubtitle") }}</p>
        </div>
        <div class="egress-card-head__actions">
          <el-button
            v-if="canManageAccount && abnormalCount > 0"
            size="small"
            type="warning"
            plain
            :loading="resettingAll"
            @click="confirmResetAll"
          >
            {{ t("obsSec.egressResetAllBtn") }} ({{ abnormalCount }})
          </el-button>
          <p class="obs-swipe-hint">{{ t("common.swipeTableHint") }}</p>
        </div>
      </div>
      <div class="obs-table-scroll">
        <el-table :data="items" size="small" border style="width: 100%">
          <el-table-column prop="egress_key" :label="t('obsSec.colEgressNode')" min-width="175" />
          <el-table-column :label="t('obsSec.colBreakerState')" width="128">
            <template #default="{ row }">
              <el-tag class="egress-state-tag" :type="resolveEgressStateTag(row?.state)" size="small" disable-transitions>
                {{ resolveEgressStateLabel(row?.state) }}
              </el-tag>
            </template>
          </el-table-column>
          <el-table-column :label="t('obsSec.colAffectedAccounts')" width="106" align="center">
            <template #default="{ row }">
              <span class="lg-tabular">{{ Number(row?.affected_account_count || 0) }}</span>
            </template>
          </el-table-column>
          <el-table-column prop="consecutive_failures" :label="tt('连续失败', 'Failures')" width="92" align="center" />
          <el-table-column prop="rate_limited_count" :label="tt('限流', '429s')" width="78" align="center" />
          <el-table-column :label="tt('触发原因', 'Reason')" min-width="195">
            <template #default="{ row }">
              <div class="egress-reason-cell">
                <el-tag v-if="row?.tripped_by_risk" type="danger" size="small" effect="plain" disable-transitions>
                  {{ t("obsSec.egressRiskTag") }}
                </el-tag>
                <span>{{ formatEgressReason(row) }}</span>
              </div>
            </template>
          </el-table-column>
          <el-table-column :label="t('obsSec.colRemainingCooldown')" width="175">
            <template #default="{ row }">{{ formatEgressRemaining(row) }}</template>
          </el-table-column>
          <el-table-column :label="tt('操作', 'Action')" width="210" align="right">
            <template #default="{ row }">
              <div class="egress-row-actions">
                <el-button
                  v-if="canManageAccount && (isAbnormalEgressState(row?.state) || row?.tripped_by_risk)"
                  link
                  type="danger"
                  size="small"
                  :loading="Boolean(resettingKey && resettingKey === rowKey(row))"
                  @click="confirmResetSingle(row)"
                >
                  {{ t("obsSec.egressResetBtn") }}
                </el-button>
                <el-button
                  link
                  :type="isAbnormalEgressState(row?.state) ? 'warning' : 'primary'"
                  size="small"
                  @click="emit('inspect-accounts', row)"
                >
                  {{ isAbnormalEgressState(row?.state) ? tt("受限主号 ↗", "Throttled ↗") : tt("查看主号 ↗", "Accounts ↗") }}
                </el-button>
              </div>
            </template>
          </el-table-column>
        </el-table>
      </div>
    </section>

    <section class="ops-card lg-crystal-panel lg-conic-rim lg-surface">
      <div class="egress-card-head">
        <div>
          <h3>
            {{ t("obsSec.frozenTitle") }}
            <el-tag v-if="frozenAccounts.length > 0" type="danger" size="small" style="margin-left: 6px" disable-transitions>
              {{ frozenAccounts.length }}
            </el-tag>
          </h3>
          <p class="field-help">{{ t("obsSec.frozenSubtitle") }}</p>
        </div>
      </div>
      <p v-if="frozenAccounts.length === 0" class="frozen-empty field-help">{{ t("obsSec.frozenEmpty") }}</p>
      <div v-else class="obs-table-scroll">
        <el-table :data="frozenAccounts" size="small" border style="width: 100%">
          <el-table-column :label="t('obsSec.colAccount')" min-width="200">
            <template #default="{ row }">
              <div class="frozen-account-cell">
                <strong>{{ row?.email || tt(`账号 #${row?.account_id}`, `Account #${row?.account_id}`) }}</strong>
                <small v-if="row?.email" class="frozen-account-cell__id">#{{ row.account_id }}</small>
              </div>
            </template>
          </el-table-column>
          <el-table-column :label="t('obsSec.colFrozenState')" width="150">
            <template #default="{ row }">
              <el-tag :type="resolveFrozenStateTag(row?.state)" size="small" disable-transitions>
                {{ resolveFrozenStateLabel(row?.state) }}
              </el-tag>
            </template>
          </el-table-column>
          <el-table-column :label="t('obsSec.colFrozenReason')" min-width="220">
            <template #default="{ row }">
              <div class="frozen-reason-cell">
                <code v-if="row?.reason_code">{{ row.reason_code }}</code>
                <span v-if="row?.reason_detail" class="field-help">{{ row.reason_detail }}</span>
              </div>
            </template>
          </el-table-column>
          <el-table-column :label="t('obsSec.colFrozenUntil')" width="175">
            <template #default="{ row }">{{ formatFrozenRemaining(row) }}</template>
          </el-table-column>
          <el-table-column :label="tt('操作', 'Action')" width="130" align="right">
            <template #default="{ row }">
              <el-button
                v-if="canManageAccount"
                link
                type="warning"
                size="small"
                :loading="Number(unfreezingId) > 0 && Number(unfreezingId) === Number(row?.account_id)"
                @click="confirmUnfreeze(row)"
              >
                {{ t("obsSec.frozenUnfreezeBtn") }}
              </el-button>
              <span v-else class="field-help">-</span>
            </template>
          </el-table-column>
        </el-table>
      </div>
    </section>
  </div>
</template>

<script setup>
import { ElMessageBox } from "element-plus";
import { computed } from "vue";
import { useI18n as _useI18n } from "../../i18n/index.js";
import { formatTime } from "../../utils/format.js";

globalThis.defineOptions ??= () => {};
defineOptions({ name: "EgressBreakerTablePanel" });

const _i18n = typeof _useI18n === "function" ? _useI18n() : null;
const t = _i18n ? _i18n.t : (k) => k;
const tt = _i18n ? _i18n.tt : (zh) => zh;
const isEnglish = _i18n ? _i18n.isEnglish : { value: false };

const props = defineProps({
  items: { type: Array, default: () => [] },
  frozenAccounts: { type: Array, default: () => [] },
  restricted: { type: Boolean, default: false },
  canManageAccount: { type: Boolean, default: false },
  resettingKey: { type: String, default: "" },
  resettingAll: { type: Boolean, default: false },
  unfreezingId: { type: [Number, String], default: 0 },
});

const emit = defineEmits(["inspect-accounts", "reset-breaker", "reset-all", "unfreeze-account"]);

const abnormalCount = computed(() =>
  props.items.filter((row) => isAbnormalEgressState(row?.state) || Boolean(row?.tripped_by_risk)).length,
);

function rowKey(row) {
  return String(row?.fingerprint || row?.egress_key || "").trim();
}

function isAbnormalEgressState(state) {
  return Boolean(state && state !== "closed");
}

function resolveEgressStateTag(state) {
  if (state === "open") return "danger";
  if (state === "half_open") return "warning";
  return "success";
}

function resolveEgressStateLabel(state) {
  if (state === "open") return tt("暂停保护中", "Circuit Open");
  if (state === "half_open") return tt("试探恢复中", "Half-Open");
  return tt("正常", "Healthy");
}

function formatEgressReason(row) {
  const raw = String(row?.reason || "").trim();
  const reasonMap = {
    risk_lock_cascade: t("obsSec.egressReasonLockCascade"),
    risk_cascade: t("obsSec.egressReasonRiskCascade"),
    shared_rate_limit: t("obsSec.egressReasonSharedRate"),
    risk_lock_isolated: t("obsSec.egressReasonLockIsolated"),
    risk_isolated: t("obsSec.egressReasonRiskIsolated"),
    rate_limited: t("obsSec.egressReasonRateLimited"),
    network: t("obsSec.egressReasonNetwork"),
  };
  if (reasonMap[raw]) return reasonMap[raw];
  if (!raw || (!isAbnormalEgressState(row?.state) && raw === "-")) return "-";
  if (isEnglish.value && /[\u4e00-\u9fff]/.test(raw)) {
    if (raw.includes("429") || raw.includes("限流")) return "Upstream HTTP 429 rate-limited";
    if (raw.includes("超时")) return "Upstream connection timed out";
    return "Egress anomaly protection triggered";
  }
  return raw;
}

function formatRemainingDuration(iso) {
  if (!iso) return "";
  const target = Date.parse(String(iso));
  if (!Number.isFinite(target)) return "";
  const diffSec = Math.max(0, Math.ceil((target - Date.now()) / 1000));
  if (diffSec <= 0) return tt("即将恢复", "Ready to probe");
  const hours = Math.floor(diffSec / 3600);
  const mins = Math.floor((diffSec % 3600) / 60);
  const secs = diffSec % 60;
  if (hours > 0) return isEnglish.value ? `${hours}h ${mins}m` : `${hours} 小时 ${mins} 分`;
  if (mins > 0) return isEnglish.value ? `${mins}m ${secs}s` : `${mins} 分 ${secs} 秒`;
  return isEnglish.value ? `${secs}s` : `${secs} 秒`;
}

function formatEgressRemaining(row) {
  if (!row || !isAbnormalEgressState(row.state) || !row.open_until) return "-";
  const left = formatRemainingDuration(row.open_until);
  const at = formatTime(row.open_until, { seconds: false });
  return left ? `${left} · ${at}` : at;
}

function resolveFrozenStateTag(state) {
  if (state === "frozen_locked") return "danger";
  if (state === "frozen_restricted" || state === "frozen_unsupported_device") return "warning";
  return "info";
}

function resolveFrozenStateLabel(state) {
  if (state === "frozen_locked") return t("obsSec.frozenStateLocked");
  if (state === "frozen_restricted") return t("obsSec.frozenStateRestricted");
  if (state === "frozen_unsupported_device") return t("obsSec.frozenStateUnsupported");
  if (state === "cooldown") return t("obsSec.frozenStateCooldown");
  return state || "-";
}

function formatFrozenRemaining(row) {
  if (!row?.frozen_until) return t("obsSec.frozenPermanent");
  const left = formatRemainingDuration(row.frozen_until);
  const at = formatTime(row.frozen_until, { seconds: false });
  return left ? `${left} · ${at}` : at;
}

async function confirmResetSingle(row) {
  const key = rowKey(row);
  if (!key) return;
  try {
    await ElMessageBox.confirm(
      t("obsSec.egressResetConfirm", { node: row?.egress_key || key }),
      t("obsSec.egressResetBtn"),
      { type: "warning", confirmButtonText: t("obsSec.egressResetBtn"), cancelButtonText: tt("取消", "Cancel") },
    );
    emit("reset-breaker", row);
  } catch {
    // cancelled
  }
}

async function confirmResetAll() {
  try {
    await ElMessageBox.confirm(
      t("obsSec.egressResetAllConfirm"),
      t("obsSec.egressResetAllBtn"),
      { type: "warning", confirmButtonText: t("obsSec.egressResetAllBtn"), cancelButtonText: tt("取消", "Cancel") },
    );
    emit("reset-all");
  } catch {
    // cancelled
  }
}

async function confirmUnfreeze(row) {
  const label = row?.email || `#${row?.account_id}`;
  try {
    await ElMessageBox.confirm(
      t("obsSec.frozenUnfreezeConfirm", { account: label }),
      t("obsSec.frozenUnfreezeBtn"),
      { type: "warning", confirmButtonText: t("obsSec.frozenUnfreezeBtn"), cancelButtonText: tt("取消", "Cancel") },
    );
    emit("unfreeze-account", row);
  } catch {
    // cancelled
  }
}
</script>

<style scoped>
.egress-stack {
  display: flex;
  flex-direction: column;
  gap: 14px;
  min-width: 0;
  max-width: 100%;
}
.ops-card {
  border-radius: 14px;
  padding: 14px 16px;
  display: flex;
  flex-direction: column;
  gap: 10px;
  min-width: 0;
  max-width: 100%;
  overflow-x: auto;
  font-variant-numeric: tabular-nums lining-nums;
}
.egress-card-head { display: flex; align-items: flex-end; justify-content: space-between; flex-wrap: wrap; gap: 6px 12px; }
.egress-card-head__actions { display: flex; align-items: center; flex-wrap: wrap; gap: 8px 12px; }
.ops-card h3 { margin: 0 0 2px; font-size: 14.5px; display: flex; align-items: center; flex-wrap: wrap; }
.obs-swipe-hint { margin: 0; font-size: 12px; color: var(--lg-text-subtle, var(--el-text-color-secondary)); }
.obs-table-scroll { width: 100%; max-width: 100%; overflow-x: auto; }
.obs-table-scroll :deep(th.el-table__cell .cell) { white-space: nowrap; word-break: keep-all; }
.egress-state-tag, .obs-table-scroll :deep(.el-tag) { white-space: nowrap; }
.egress-reason-cell { display: flex; align-items: center; flex-wrap: wrap; gap: 6px; }
.egress-row-actions { display: inline-flex; align-items: center; justify-content: flex-end; gap: 8px; flex-wrap: nowrap; }
.frozen-empty { margin: 4px 0 0; }
.frozen-account-cell { display: flex; align-items: baseline; gap: 6px; flex-wrap: wrap; }
.frozen-account-cell__id { font-size: 11.5px; color: var(--lg-text-subtle, var(--el-text-color-secondary)); }
.frozen-reason-cell { display: flex; flex-direction: column; gap: 2px; overflow-wrap: anywhere; }
.frozen-reason-cell code { font-size: 12px; color: var(--lg-text-strong, var(--text)); }
.obs-restricted-card { border-style: dashed; }
.obs-permission-note { margin: 0; color: var(--lg-text-body, var(--el-text-color-secondary)); font-size: 13px; }
@media (max-width: 480px) { .ops-card { padding: 11px 12px; } }
</style>
