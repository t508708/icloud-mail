<template>
  <el-dialog
    append-to-body
    :model-value="secretOpen"
    :title="localizedSecretTitle"
    width="min(730px,94vw)"
    @update:model-value="emit('update:secretOpen', $event)"
    @closed="emit('clear-secret')"
  >
    <el-input :model-value="secret" type="textarea" :rows="12" readonly />
    <template #footer>
      <el-button type="primary" @click="emit('copy-secret')">
        {{ t("poolSec.ruleDialogs.copyBtn") }}
      </el-button>
      <el-button @click="emit('update:secretOpen', false)">
        {{ t("poolSec.ruleDialogs.closeBtn") }}
      </el-button>
    </template>
  </el-dialog>

  <el-dialog
    append-to-body
    :model-value="ruleDialogOpen"
    :title="
      ruleForm.mode === 'create'
        ? t('poolSec.ruleDialogs.createTitle')
        : t('poolSec.ruleDialogs.editTitle', { project: ruleForm.project })
    "
    width="min(640px, 94vw)"
    destroy-on-close
    @update:model-value="emit('update:ruleDialogOpen', $event)"
  >
    <div class="pool-preset-section">
      <span class="pool-preset-section__label">{{ t("poolSec.ruleDialogs.presetLabel") }}</span>
      <div class="pool-preset-chips">
        <button
          v-for="preset in PROJECT_OTP_PRESETS"
          :key="preset.key"
          type="button"
          class="pool-preset-chip"
          @click="emit('apply-preset', preset)"
        >
          {{ preset.label }}
        </button>
      </div>
    </div>

    <el-form label-position="top" class="dialog-form" @submit.prevent="emit('submit-rule')">
      <el-form-item
        v-if="ruleForm.mode === 'create'"
        :label="t('poolSec.ruleDialogs.projectNameLabel')"
        required
      >
        <el-input
          v-model="ruleForm.project"
          maxlength="80"
          :placeholder="t('poolSec.ruleDialogs.projectNamePlaceholder')"
        />
      </el-form-item>
      <el-form-item
        :label="t('poolSec.ruleDialogs.projectModeLabel', {}, '项目池模式')"
      >
        <el-radio-group v-model="ruleForm.projectMode">
          <el-radio value="shared">{{ t('poolSec.clients.modeSharedOption', {}, '共用模式（跨项目并发）') }}</el-radio>
          <el-radio value="exclusive">{{ t('poolSec.clients.modeExclusiveOption', {}, '独占模式（买断独享）') }}</el-radio>
        </el-radio-group>
      </el-form-item>
      <el-form-item :label="t('poolSec.ruleDialogs.senderFilterLabel')">
        <el-input
          v-model="ruleForm.senderFilter"
          maxlength="500"
          :placeholder="t('poolSec.ruleDialogs.senderFilterPlaceholder')"
        />
      </el-form-item>
      <el-form-item :label="t('poolSec.ruleDialogs.subjectFilterLabel')">
        <el-input
          v-model="ruleForm.subjectFilter"
          maxlength="500"
          :placeholder="t('poolSec.ruleDialogs.subjectFilterPlaceholder')"
        />
      </el-form-item>
      <p class="pool-rule-preview">
        {{ t("poolSec.ruleDialogs.rulePreviewPrefix") }}{{ rulePreviewText }}
      </p>
    </el-form>

    <template #footer>
      <el-button @click="clearRuleFilters">{{ t("poolSec.ruleDialogs.clearRuleBtn") }}</el-button>
      <el-button @click="emit('update:ruleDialogOpen', false)">
        {{ t("poolSec.ruleDialogs.cancel") }}
      </el-button>
      <el-button type="primary" :loading="busy" @click="emit('submit-rule')">
        {{
          ruleForm.mode === "create"
            ? t("poolSec.ruleDialogs.createConfirm")
            : t("poolSec.ruleDialogs.saveConfirm")
        }}
      </el-button>
    </template>
  </el-dialog>
</template>

<script setup>
import { computed } from "vue";
import { useI18n } from "../../i18n/index.js";
import { PROJECT_OTP_PRESETS, describeProjectRule } from "../../utils/projectPresets.js";

const props = defineProps({
  secretOpen: { type: Boolean, default: false },
  secretTitle: { type: String, default: "" },
  secret: { type: String, default: "" },
  ruleDialogOpen: { type: Boolean, default: false },
  ruleForm: { type: Object, required: true },
  busy: { type: Boolean, default: false },
});

const emit = defineEmits([
  "update:secretOpen",
  "clear-secret",
  "copy-secret",
  "update:ruleDialogOpen",
  "apply-preset",
  "submit-rule",
]);

const { t, locale } = useI18n();

const localizedSecretTitle = computed(() => {
  const raw = String(props.secretTitle || "").trim();
  if (raw === "项目 Key（本次显示）") return t("poolSec.ruleDialogs.secretDialogTitle");
  if (raw === "新的项目 Key") return t("poolSec.ruleDialogs.secretRotateTitle");
  if (raw === "邮箱完整凭据") return t("poolSec.ruleDialogs.secretCredsTitle");
  return raw || t("poolSec.ruleDialogs.secretDialogTitle");
});

const rulePreviewText = computed(() => {
  void locale.value;
  return describeProjectRule({
    sender_filter: props.ruleForm?.senderFilter,
    subject_filter: props.ruleForm?.subjectFilter,
  });
});

function clearRuleFilters() {
  props.ruleForm.senderFilter = "";
  props.ruleForm.subjectFilter = "";
}
</script>

<style scoped>
.pool-preset-section {
  display: flex;
  flex-direction: column;
  gap: 8px;
  margin-bottom: 16px;
}
.pool-preset-section__label {
  font-size: 12px;
  font-weight: 600;
  color: var(--text-secondary);
}
.pool-preset-chips {
  display: flex;
  flex-wrap: wrap;
  gap: 6px;
}
.pool-preset-chip {
  padding: 4px 10px;
  border-radius: 999px;
  border: 1px solid var(--border);
  background: var(--surface-subtle);
  color: var(--text-secondary);
  font-size: 12px;
  cursor: pointer;
  transition:
    color 180ms var(--lg-ease-out, cubic-bezier(0.16, 1, 0.3, 1)),
    border-color 180ms var(--lg-ease-out, cubic-bezier(0.16, 1, 0.3, 1)),
    background-color 180ms var(--lg-ease-out, cubic-bezier(0.16, 1, 0.3, 1));
}
.pool-preset-chip:hover {
  color: var(--primary);
  border-color: var(--primary);
  background: var(--primary-soft);
}
.pool-rule-preview {
  line-height: 1.8;
  color: var(--text-secondary);
  margin: 0;
}
</style>
