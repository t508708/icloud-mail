<template>
  <div class="challenges-empty-overview lg-crystal-tray">
    <div class="lg-crystal-card lg-conic-rim challenges-empty-compact" role="status">
      <div class="challenges-empty-compact__copy">
        <strong>{{ statusFilter === "pending" ? t("challengesSec.emptyPendingTitle") : t("challengesSec.emptyFilteredTitle") }}</strong>
        <span class="field-help">{{ t("challengesSec.emptyPendingHint") }}</span>
      </div>
      <el-button
        v-if="statusFilter === 'pending' && recentHistoryTotal > 0"
        size="small"
        plain
        @click="$emit('switch-all')"
      >
        {{ tt(`查看全部历史（${formatNumber(recentHistoryTotal)}）`, `View all history (${formatNumber(recentHistoryTotal)})`) }}
      </el-button>
    </div>

    <div class="challenges-overview-grid lg-crystal-tray">
      <div class="lg-crystal-card lg-conic-rim challenges-overview-card">
        <span class="challenges-overview-card__label">{{ tt("当前待人工审批", "Pending manual approval") }}</span>
        <strong class="challenges-overview-card__val lg-tabular">0</strong>
        <span class="field-help">{{ tt("所有托管账号均无阻塞中的双重认证或推送挑战", "Zero accounts blocked on 2FA or push challenges") }}</span>
      </div>
      <div class="lg-crystal-card lg-conic-rim challenges-overview-card">
        <span class="challenges-overview-card__label">{{ tt("自动续期与验证码通道", "Automated renewal & code channel") }}</span>
        <strong class="challenges-overview-card__val">{{ tt("本机受信任设备就绪", "Local trusted device ready") }}</strong>
        <span class="field-help">{{ tt("支持本机虚拟设备自动签发 6 位验证码与静默保活续期", "Auto-generates 6-digit device codes for silent session renewal") }}</span>
      </div>
      <div class="lg-crystal-card lg-conic-rim challenges-overview-card">
        <span class="challenges-overview-card__label">{{ tt("历史已处置记录", "Processed challenge history") }}</span>
        <strong class="challenges-overview-card__val lg-tabular">{{ formatNumber(recentHistoryTotal) }}</strong>
        <span class="field-help">{{ tt("含设备登录、网页保活续期与安全圈配对核验归档", "Includes device sign-in, web session renewal, and pairing logs") }}</span>
      </div>
    </div>

    <div v-if="statusFilter === 'pending' && recentHistoryItems.length > 0" class="lg-crystal-panel lg-conic-rim challenges-recent-panel">
      <div class="challenges-recent-panel__head">
        <div>
          <h3 class="challenges-recent-panel__title">{{ tt("最近已处理验证记录", "Recent processed verifications") }}</h3>
          <p class="field-help">{{ tt("以下为近期已完成或自动核验的认证记录摘要，可切换至「全部」查看完整列表。", "Recent completed or auto-verified authentication events.") }}</p>
        </div>
        <el-button size="small" type="primary" plain @click="$emit('switch-all')">
          {{ tt("切换到全部记录", "Switch to All") }}
        </el-button>
      </div>
      <p v-if="isNarrowViewport" class="pool-swipe-hint">{{ tt("↔ 左右滑动可查看全部列", "↔ Swipe horizontally for all columns") }}</p>
      <el-table :data="recentHistoryItems" size="small" stripe border style="width: 100%">
        <el-table-column :label="t('challengesSec.colAccount')" :width="isNarrowViewport ? 172 : undefined" :min-width="isNarrowViewport ? 172 : 190" :fixed="isNarrowViewport ? 'left' : false">
          <template #default="{ row }">
            <div class="challenges-account-cell">
              <strong class="challenges-account-cell__name">{{ stripClaimToken(row.accountName, row) || t("challengesSec.accountTag", { id: row.accountId }) }}</strong>
              <div class="field-help challenges-account-cell__email">{{ stripClaimToken(row.appleLoginId, row) || "-" }}</div>
            </div>
          </template>
        </el-table-column>
        <el-table-column :label="t('challengesSec.colPurpose')" width="146">
          <template #default="{ row }"><el-tag size="small" effect="plain" disable-transitions>{{ purposeLabel(row.purpose) }}</el-tag></template>
        </el-table-column>
        <el-table-column :label="t('challengesSec.colStatus')" width="108">
          <template #default="{ row }"><el-tag :type="statusTag(row.status)" size="small" disable-transitions>{{ statusLabel(row.status) }}</el-tag></template>
        </el-table-column>
        <el-table-column :label="t('challengesSec.colSummary')" min-width="220">
          <template #default="{ row }"><span class="field-help">{{ formatSummary(row) }}</span></template>
        </el-table-column>
        <el-table-column :label="t('challengesSec.colCreatedAt')" width="168">
          <template #default="{ row }">{{ row.createdAt ? formatTime(row.createdAt, { seconds: true }) : "-" }}</template>
        </el-table-column>
      </el-table>
    </div>
  </div>
</template>

<script setup>
import { useI18n } from "../../i18n/index.js";
import { formatNumber, formatTime } from "../../utils/format.js";

defineOptions({ name: "ChallengesEmptyOverview" });

defineProps({
  statusFilter: { type: String, default: "pending" },
  recentHistoryTotal: { type: Number, default: 0 },
  recentHistoryItems: { type: Array, default: () => [] },
  isNarrowViewport: { type: Boolean, default: false },
  stripClaimToken: { type: Function, required: true },
  purposeLabel: { type: Function, required: true },
  statusTag: { type: Function, required: true },
  statusLabel: { type: Function, required: true },
  formatSummary: { type: Function, required: true },
});

defineEmits(["switch-all"]);

const { t, tt } = useI18n();
</script>

<style scoped>
.challenges-empty-overview { display: flex; flex-direction: column; gap: 12px; width: 100%; height: auto; min-height: 0; flex: 0 0 auto; }
.challenges-empty-compact { display: flex; align-items: center; justify-content: space-between; flex-wrap: wrap; gap: 8px 14px; padding: 16px 20px; height: auto !important; min-height: 0 !important; flex: 0 0 auto !important; }
.challenges-empty-compact__copy { display: flex; align-items: baseline; flex-wrap: wrap; gap: 6px 12px; min-width: 0; }
.challenges-empty-compact strong { font-size: 13.8px; }
.challenges-overview-grid { display: grid; grid-template-columns: repeat(3, minmax(0, 1fr)); gap: 12px; }
.challenges-overview-card { display: flex; flex-direction: column; gap: 6px; padding: 16px 18px; min-width: 0; height: auto !important; min-height: 0 !important; }
.challenges-overview-card__label { font-size: 12px; font-weight: 600; color: var(--lg-text-subtle, var(--text-secondary)); }
.challenges-overview-card__val { font-size: 18px; font-weight: 720; color: var(--lg-text-strong, var(--text)); line-height: 1.25; }
.challenges-recent-panel { display: flex; flex-direction: column; gap: 12px; padding: 18px 20px; height: auto !important; min-height: 0 !important; flex: 0 0 auto !important; }
.challenges-recent-panel__head { display: flex; align-items: flex-start; justify-content: space-between; flex-wrap: wrap; gap: 10px 16px; }
.challenges-recent-panel__title { margin: 0 0 4px; font-size: 14.5px; font-weight: 680; color: var(--lg-text-strong, var(--text)); }
.challenges-account-cell { min-width: 0; }
.challenges-account-cell__name { display: block; white-space: normal; word-break: keep-all; overflow-wrap: break-word; line-height: 1.35; }
.challenges-account-cell__email { margin-top: 2px; white-space: normal; overflow-wrap: anywhere; word-break: break-all; line-height: 1.3; font-size: 11.5px; }
@media (max-width: 900px) {
  .challenges-overview-grid { grid-template-columns: minmax(0, 1fr); gap: 10px; }
}
@media (max-width: 768px) {
  .challenges-empty-compact { padding: 14px 16px; }
  .challenges-recent-panel { padding: 14px 16px; }
}
</style>
