<template>
  <el-dialog
    append-to-body
    :model-value="modelValue"
    :title="t('aliasesSec.exportDialog.title')"
    width="min(540px, calc(100vw - 28px))"
    :close-on-click-modal="false"
    @update:model-value="emit('update:modelValue', $event)"
  >
    <el-form class="dialog-form" label-position="top">
      <el-form-item :label="t('aliasesSec.exportDialog.scopeLabel')">
        <el-radio-group v-model="scope">
          <el-radio-button value="current" :disabled="total === 0">
            <span class="tabular-nums">{{ t("aliasesSec.exportDialog.scopeCurrent", { count: formatNumber(total) }) }}</span>
          </el-radio-button>
          <el-radio-button value="selected" :disabled="selectedCount === 0">
            <span class="tabular-nums">{{ t("aliasesSec.exportDialog.scopeSelected", { count: formatNumber(selectedCount) }) }}</span>
          </el-radio-button>
        </el-radio-group>
      </el-form-item>

      <el-form-item :label="t('aliasesSec.exportDialog.formatLabel')">
        <el-radio-group v-model="format">
          <el-radio-button value="csv">{{ t("aliasesSec.exportDialog.formatCsv") }}</el-radio-button>
          <el-radio-button value="json">{{ t("aliasesSec.exportDialog.formatJson") }}</el-radio-button>
          <el-radio-button value="txt_otp">{{ t("aliasesSec.exportDialog.formatTxtOtp") }}</el-radio-button>
          <el-radio-button value="txt_imap">{{ t("aliasesSec.exportDialog.formatTxtImap") }}</el-radio-button>
        </el-radio-group>
      </el-form-item>

      <el-form-item v-if="format === 'csv' || format === 'json'" :label="t('aliasesSec.exportDialog.credPolicyLabel')">
        <el-switch
          v-model="includeCredentials"
          :active-text="t('aliasesSec.exportDialog.includeCredsActive')"
          :inactive-text="t('aliasesSec.exportDialog.includeCredsInactive')"
        />
        <p class="export-dialog-note">
          {{
            includeCredentials
              ? t("aliasesSec.exportDialog.includeCredsNoteOn")
              : t("aliasesSec.exportDialog.includeCredsNoteOff")
          }}
        </p>
      </el-form-item>
      <p v-else class="export-dialog-note">
        {{ t("aliasesSec.exportDialog.txtNote") }}
      </p>

      <div class="dialog-actions dialog-actions--end">
        <el-button
          :disabled="busy"
          @click="emit('update:modelValue', false)"
        >
          {{ t("aliasesSec.exportDialog.cancel") }}
        </el-button>
        <el-button
          type="primary"
          :icon="Download"
          :loading="busy"
          :disabled="!canExport"
          @click="handleConfirmExport"
        >
          {{ t("aliasesSec.exportDialog.confirmBtn") }}
        </el-button>
      </div>
    </el-form>

    <template v-if="canRotateCredentials">
      <el-divider />
      <div class="credential-governance-callout">
        <div class="credential-governance-callout__body">
          <strong>{{ t("aliasesSec.exportDialog.governanceTitle") }}</strong>
          <small>{{ t("aliasesSec.exportDialog.governanceDesc") }}</small>
        </div>
        <el-button
          type="danger"
          plain
          size="small"
          :icon="RefreshLeft"
          :loading="rotatingAllCredentials"
          :disabled="rotatingAllCredentials || busy"
          @click="emit('rotate-all')"
        >
          {{ t("aliasesSec.exportDialog.rotateAllBtn") }}
        </el-button>
      </div>
    </template>
  </el-dialog>
</template>

<script setup>
import { Download, RefreshLeft } from "@element-plus/icons-vue";
import { computed, ref, watch } from "vue";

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

const props = defineProps({
  modelValue: { type: Boolean, default: false },
  total: { type: Number, default: 0 },
  selectedCount: { type: Number, default: 0 },
  exportingAll: { type: Boolean, default: false },
  exportingSelected: { type: Boolean, default: false },
  rotatingAllCredentials: { type: Boolean, default: false },
  canRotateCredentials: { type: Boolean, default: true },
});

const emit = defineEmits([
  "update:modelValue",
  "export-structured",
  "download-all-txt",
  "download-selected-txt",
  "rotate-all",
]);

const scope = ref("current");
const format = ref("csv");
const includeCredentials = ref(false);

const busy = computed(
  () => props.exportingAll || props.exportingSelected || props.rotatingAllCredentials,
);

const canExport = computed(() => {
  if (busy.value) return false;
  if (scope.value === "selected") return props.selectedCount > 0;
  return props.total > 0;
});

watch(
  () => props.modelValue,
  (open) => {
    if (!open) return;
    scope.value = props.selectedCount > 0 ? "selected" : "current";
    format.value = "csv";
    includeCredentials.value = false;
  },
);

function handleConfirmExport() {
  if (!canExport.value) return;
  if (format.value === "csv" || format.value === "json") {
    emit("export-structured", {
      scope: scope.value,
      fileType: format.value,
      includeCredentials: includeCredentials.value,
    });
    return;
  }
  const txtFormat =
    format.value === "txt_otp" ? ALIAS_EXPORT_OTP : ALIAS_EXPORT_IMAP;
  if (scope.value === "selected") {
    emit("download-selected-txt", txtFormat);
  } else {
    emit("download-all-txt", txtFormat);
  }
  emit("update:modelValue", false);
}
</script>

<style scoped>
.tabular-nums {
  font-variant-numeric: tabular-nums lining-nums;
}

.export-dialog-note {
  margin: 8px 0 0;
  color: var(--text-secondary);
  font-size: 12px;
  line-height: 1.55;
}

.credential-governance-callout {
  display: flex;
  align-items: center;
  justify-content: space-between;
  gap: 12px;
  padding: 12px 14px;
  border: 1px solid var(--danger-border);
  border-radius: 12px;
  background: var(--danger-soft);
}

.credential-governance-callout__body {
  display: grid;
  gap: 4px;
  min-width: 0;
}

.credential-governance-callout__body strong {
  color: var(--danger);
  font-size: 13px;
}

.credential-governance-callout__body small {
  color: var(--text-secondary);
  font-size: 12px;
  line-height: 1.5;
}
</style>
