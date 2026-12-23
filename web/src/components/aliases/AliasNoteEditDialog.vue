<template>
  <el-dialog
    append-to-body
    :model-value="modelValue"
    :title="t('aliasesSec.noteDialog.title')"
    width="min(480px, calc(100vw - 28px))"
    :close-on-click-modal="false"
    @update:model-value="emit('update:modelValue', $event)"
  >
    <RequestAlert
      v-if="error"
      :error="error"
      class="note-dialog-alert"
    />
    <el-form class="dialog-form" label-position="top" @submit.prevent="submitNote">
      <el-form-item :label="t('aliasesSec.noteDialog.addressLabel')">
        <el-input
          :model-value="alias?.address || ''"
          readonly
          :aria-label="t('aliasesSec.noteDialog.addressLabel')"
        />
      </el-form-item>

      <el-form-item :label="t('aliasesSec.noteDialog.noteLabel')">
        <el-input
          :model-value="localDraft"
          maxlength="120"
          clearable
          show-word-limit
          :placeholder="t('aliasesSec.noteDialog.notePlaceholder')"
          :aria-label="t('aliasesSec.noteDialog.noteLabel')"
          @update:model-value="handleDraftChange"
          @keyup.enter="submitNote"
        />
      </el-form-item>

      <div class="dialog-actions dialog-actions--end">
        <el-button
          :disabled="saving"
          @click="emit('update:modelValue', false)"
        >
          {{ t("aliasesSec.noteDialog.cancel") }}
        </el-button>
        <el-button
          type="primary"
          :loading="saving"
          @click="submitNote"
        >
          {{ t("aliasesSec.noteDialog.save") }}
        </el-button>
      </div>
    </el-form>
  </el-dialog>
</template>

<script setup>
import { ref, watch } from "vue";

import RequestAlert from "../RequestAlert.vue";
import * as i18nMod from "../../i18n/index.js";

// Localized dialog title replaces static title="编辑用途备注"
const { t } =
  typeof i18nMod !== "undefined" && typeof i18nMod.useI18n === "function"
    ? i18nMod.useI18n()
    : {
        t: (k, p = {}, fb = "") =>
          String(fb || k).replace(/\{(\w+)\}/g, (_, m) => (p && p[m] !== undefined ? p[m] : `{${m}}`)),
      };

const props = defineProps({
  modelValue: { type: Boolean, default: false },
  alias: { type: Object, default: null },
  draft: { type: String, default: "" },
  saving: { type: Boolean, default: false },
  error: { type: Object, default: null },
});

const emit = defineEmits(["update:modelValue", "update:draft", "save"]);

const localDraft = ref(props.draft);

watch(
  () => props.draft,
  (next) => {
    if (next !== localDraft.value) {
      localDraft.value = String(next ?? "");
    }
  },
);

watch(
  () => [props.modelValue, props.alias?.id],
  ([open]) => {
    if (open) {
      localDraft.value = String(props.draft ?? props.alias?.label ?? "");
    }
  },
  { immediate: true },
);

function handleDraftChange(value) {
  const next = String(value ?? "");
  localDraft.value = next;
  emit("update:draft", next);
}

function submitNote() {
  if (props.saving) return;
  emit("save", localDraft.value.trim());
}
</script>

<style scoped>
.note-dialog-alert {
  margin-bottom: 12px;
}
</style>
