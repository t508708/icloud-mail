<template>
  <SectionHeader
    id="aliases-section-title"
    class="lg-crystal-bar lg-conic-rim"
    :title="t('aliasesSec.header.title')"
    :description="t('aliasesSec.header.desc')"
  >
    <template #actions>
      <span
        v-if="loading || total > 0"
        class="alias-toolbar-count lg-crystal-subrow"
        :class="{
          'alias-toolbar-count--skeleton': loading && total <= 0,
          'alias-toolbar-count--refreshing': loading && total > 0,
        }"
        role="status"
        aria-live="polite"
        :aria-busy="loading ? 'true' : undefined"
      >
        <template v-if="loading && total <= 0">{{ t("aliasesSec.header.loading") }}</template>
        <template v-else-if="activeTotal !== null">
          {{ t("aliasesSec.header.activeCount", { count: formatNumber(activeTotal) }) }}<small v-if="disabledTotal > 0" class="alias-toolbar-count__hint">{{ t("aliasesSec.header.disabledHint", { count: formatNumber(disabledTotal) }) }}</small><small v-if="loading" class="alias-toolbar-count__hint"> · {{ t("aliasesSec.header.refreshing") }}</small>
        </template>
        <template v-else>
          {{ t("aliasesSec.header.totalCount", { count: formatNumber(total) }) }}<small v-if="loading" class="alias-toolbar-count__hint"> · {{ t("aliasesSec.header.refreshing") }}</small>
        </template>
      </span>
      <el-button
        v-if="canCreateAliases"
        type="primary"
        :icon="Plus"
        :disabled="rotatingAllCredentials"
        @click="emit('open-create')"
      >
        {{ t("aliasesSec.header.createBtn") }}
      </el-button>
      <el-button
        v-if="canOpenBatchCenter"
        plain
        :icon="Operation"
        :disabled="rotatingAllCredentials"
        @click="emit('open-batch-center')"
      >
        {{ t("aliasesSec.header.batchTasksBtn") }}
      </el-button>
      <el-button
        v-if="canManageGroups"
        :icon="FolderAdd"
        :disabled="rotatingAllCredentials"
        @click="emit('open-group-dialog')"
      >
        {{ t("aliasesSec.header.manageGroupsBtn") }}
      </el-button>
      <el-button
        plain
        :icon="Download"
        :loading="exportingAll || exportingSelected"
        :disabled="(total === 0 && selectedCount === 0) || exportingAll || rotatingAllCredentials"
        @click="emit('open-export-dialog')"
      >
        {{ t("aliasesSec.header.exportStructuredBtn") }}
      </el-button>
      <el-popover trigger="click" placement="bottom-end" :width="232">
        <template #reference>
          <el-button :icon="MoreFilled" :aria-label="t('aliasesSec.header.moreActionsAria')">
            {{ t("aliasesSec.header.moreActionsBtn") }}
          </el-button>
        </template>
        <div class="alias-more-actions">
          <el-button
            v-if="canRotateCredentials"
            type="danger"
            plain
            :icon="RefreshLeft"
            :loading="rotatingAllCredentials"
            :disabled="rotatingAllCredentials || exportingAll"
            data-aria-label="轮换所有隐私邮箱令牌与凭证"
            :aria-label="t('aliasesSec.header.rotateAllAria')"
            @click="rotateAllCredentials"
          >
            {{ t("aliasesSec.header.rotateAllBtn", {}, "轮换全部令牌") }}
          </el-button>
          <el-button
            type="primary"
            :icon="CopyDocument"
            :loading="exportingAll"
            :disabled="total === 0 || exportingAll || rotatingAllCredentials"
            @click="copyAllAliases(ALIAS_EXPORT_OTP)"
          >
            {{ t("aliasesSec.header.copyAllOtpBtn") }}
          </el-button>
          <el-button
            type="primary"
            plain
            :icon="CopyDocument"
            :loading="exportingAll"
            :disabled="total === 0 || exportingAll || rotatingAllCredentials"
            @click="copyAllAliases(ALIAS_EXPORT_IMAP)"
          >
            {{ t("aliasesSec.header.copyAllImapBtn") }}
          </el-button>
          <el-button
            :icon="Download"
            :loading="exportingAll"
            :disabled="total === 0 || exportingAll || rotatingAllCredentials"
            @click="downloadAllAliasesFile(ALIAS_EXPORT_OTP)"
          >
            {{ t("aliasesSec.header.downloadAllOtpBtn") }}
          </el-button>
          <el-button
            :icon="Download"
            :loading="exportingAll"
            :disabled="total === 0 || exportingAll || rotatingAllCredentials"
            @click="downloadAllAliasesFile(ALIAS_EXPORT_IMAP)"
          >
            {{ t("aliasesSec.header.downloadAllImapBtn") }}
          </el-button>
        </div>
      </el-popover>
      <el-tooltip :content="t('aliasesSec.header.refreshTooltip')" placement="bottom">
        <el-button
          :icon="Refresh"
          circle
          :loading="loading"
          :disabled="rotatingAllCredentials"
          :aria-label="t('aliasesSec.header.refreshTooltip')"
          @click="emit('refresh')"
        />
      </el-tooltip>
    </template>
  </SectionHeader>
</template>

<script setup>
import {
  CopyDocument,
  Download,
  FolderAdd,
  MoreFilled,
  Operation,
  Plus,
  Refresh,
  RefreshLeft,
} from "@element-plus/icons-vue";

import SectionHeader from "../SectionHeader.vue";
import * as i18nMod from "../../i18n/index.js";
import { ALIAS_EXPORT_IMAP, ALIAS_EXPORT_OTP } from "../../utils/aliasExport.js";
import { formatNumber } from "../../utils/format.js";

const { t } =
  typeof i18nMod !== "undefined" && typeof i18nMod.useI18n === "function"
    ? i18nMod.useI18n()
    : {
        t: (k, p = {}, fb = "") =>
          String(fb || k).replace(/\{(\w+)\}/g, (_, m) => (p && p[m] !== undefined ? p[m] : `{${m}}`)),
      };

defineProps({
  total: { type: Number, default: 0 },
  activeTotal: { type: Number, default: null },
  disabledTotal: { type: Number, default: 0 },
  selectedCount: { type: Number, default: 0 },
  loading: { type: Boolean, default: false },
  exportingAll: { type: Boolean, default: false },
  exportingSelected: { type: Boolean, default: false },
  rotatingAllCredentials: { type: Boolean, default: false },
  canCreateAliases: { type: Boolean, default: true },
  canOpenBatchCenter: { type: Boolean, default: true },
  canManageGroups: { type: Boolean, default: true },
  canRotateCredentials: { type: Boolean, default: true },
});

const emit = defineEmits([
  "open-create",
  "open-batch-center",
  "open-group-dialog",
  "open-export-dialog",
  "rotate-all",
  "copy-all",
  "download-all",
  "refresh",
]);

function rotateAllCredentials() {
  emit("rotate-all");
}

function copyAllAliases(format) {
  emit("copy-all", format);
}

function downloadAllAliasesFile(format) {
  emit("download-all", format);
}
</script>

<style scoped>
.alias-toolbar-count {
  display: inline-flex;
  align-items: center;
  justify-content: center;
  min-width: 76px;
  height: 28px;
  padding: 0 11px;
  border-radius: 999px;
  font-size: 12.5px;
  font-weight: 500;
  font-variant-numeric: tabular-nums;
  color: var(--lg-text-body, var(--text-secondary));
  transition: opacity 0.18s ease;
}

.alias-toolbar-count--skeleton {
  animation: alias-toolbar-pulse 1.6s ease-in-out infinite;
}

.alias-toolbar-count--refreshing {
  opacity: 0.78;
}

.alias-toolbar-count__hint {
  font-size: 12px;
  opacity: 0.85;
}

@keyframes alias-toolbar-pulse {
  0%,
  100% {
    opacity: 0.92;
  }
  50% {
    opacity: 0.52;
  }
}

@media (prefers-reduced-motion: reduce) {
  .alias-toolbar-count--skeleton {
    animation: none;
  }
}

.alias-more-actions {
  display: grid;
  gap: 6px;
}

.alias-more-actions .el-button {
  width: 100%;
  margin-left: 0;
  justify-content: flex-start;
}
</style>
