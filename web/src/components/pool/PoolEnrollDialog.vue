<template>
  <el-dialog
    append-to-body
    :model-value="open"
    :title="t('poolSec.enrollDialog.title')"
    width="min(760px,94vw)"
    destroy-on-close
    :show-close="!submitting"
    :close-on-click-modal="!submitting"
    :close-on-press-escape="!submitting"
    @update:model-value="emit('update:open', $event)"
  >
    <p>{{ t("poolSec.enrollDialog.desc") }}</p>
    <RequestAlert v-if="error" :error="error" closable @close="emit('clear-error')" />
    <p v-if="localizedProgress" class="pool-hint pool-tabular">{{ localizedProgress }}</p>

    <div class="pool-toolbar">
      <el-input
        :model-value="draft"
        :placeholder="t('poolSec.enrollDialog.searchPlaceholder')"
        :disabled="locked"
        @update:model-value="emit('update:draft', $event)"
        @keyup.enter="emit('apply-search')"
      />
      <el-button :disabled="locked" @click="emit('apply-search')">
        {{ t("poolSec.enrollDialog.searchBtn") }}
      </el-button>
      <el-button :disabled="locked || !items.length" @click="emit('select-page')">
        {{ t("poolSec.enrollDialog.selectPageBtn") }}
      </el-button>
      <el-button :disabled="locked || !items.length" @click="emit('invert-page')">
        {{ t("poolSec.enrollDialog.invertPageBtn") }}
      </el-button>
      <el-button
        :disabled="locked || !total"
        :loading="selectingAll"
        @click="emit('select-all')"
      >
        {{ t("poolSec.enrollDialog.selectAllBtn") }}
      </el-button>
      <el-button :disabled="locked || !selected.length" @click="emit('clear-selection')">
        {{ t("poolSec.enrollDialog.clearBtn") }}
      </el-button>
      <span class="pool-enrollment-count pool-tabular" aria-live="polite">
        {{ t("poolSec.enrollDialog.selectedCount", { count: formatNumber(selected.length) }) }}
      </span>
    </div>

    <div :ref="setContainerRef" @pointerdown.capture="onPointerDown">
      <el-table
        :ref="setTableRef"
        row-key="id"
        :data="items"
        v-loading="loading || selectingAll"
        max-height="380"
        class="pool-table pool-enroll-table"
        :empty-text="
          loading && items.length === 0
            ? t('poolSec.enrollDialog.loadingEmpty')
            : t('poolSec.enrollDialog.emptyText')
        "
        @selection-change="emit('selection-change', $event)"
      >
        <el-table-column
          type="selection"
          class-name="pool-col-selection"
          width="45"
          :selectable="(row) => !locked && isSelectable(row)"
        >
          <template #default="{ row }">
            <el-checkbox
              :model-value="selected.includes(row.id)"
              :disabled="locked || !isSelectable(row)"
              :data-selection-id="row.id"
              :data-selection-disabled="locked || !isSelectable(row)"
              :aria-label="t('poolSec.enrollDialog.checkRowAria', { address: row.address })"
              @change="emit('toggle-row', row, $event)"
            />
          </template>
        </el-table-column>
        <el-table-column prop="address" :label="t('poolSec.enrollDialog.colAddress')" />
        <el-table-column prop="accountEmail" :label="t('poolSec.enrollDialog.colAccount')" />
      </el-table>
    </div>

    <div v-if="total > 0 || loading" class="enroll-pagination pool-tabular" aria-live="polite">
      <span>
        <template v-if="loading && total <= 0">{{ t("poolSec.enrollDialog.loadingShort") }}</template>
        <template v-else>
          {{ t("poolSec.enrollDialog.totalItems", { total: formatNumber(total) }) }}
          <small v-if="loading"> · {{ t("poolSec.enrollDialog.refreshingShort") }}</small>
        </template>
      </span>
      <el-pagination
        v-if="total > 0"
        background
        layout="prev, pager, next"
        size="small"
        :current-page="page"
        :page-size="pageSize"
        :total="total"
        :disabled="locked"
        :pager-count="5"
        @current-change="emit('page-change', $event)"
      />
    </div>

    <template #footer>
      <el-button :disabled="submitting" @click="emit('close')">
        {{ t("poolSec.enrollDialog.cancel") }}
      </el-button>
      <MorphSubmitProgressButton
        class="pool-tabular"
        :state="submitMorphState"
        :progress-pct="submitProgressPct"
        :idle-label="t('poolSec.enrollDialog.submitCount', { count: formatNumber(selected.length) })"
        :progress-label="localizedProgress || t('poolSec.enrollDialog.submittingShort', {}, '入池处理中…')"
        :done-label="t('poolSec.enrollDialog.submitDone', {}, '已加入邮箱池')"
        :disabled="selected.length === 0 || locked"
        @click="emit('submit')"
      />
    </template>
  </el-dialog>
</template>

<script setup>
import { computed, onBeforeUnmount, ref, watch } from "vue";
import MorphSubmitProgressButton from "../common/MorphSubmitProgressButton.vue";
import RequestAlert from "../RequestAlert.vue";
import { useI18n } from "../../i18n/index.js";
import { formatNumber } from "../../utils/format.js";

const props = defineProps({
  open: { type: Boolean, default: false },
  draft: { type: String, default: "" },
  items: { type: Array, default: () => [] },
  selected: { type: Array, default: () => [] },
  total: { type: Number, default: 0 },
  page: { type: Number, default: 1 },
  pageSize: { type: Number, default: 50 },
  progress: { type: String, default: "" },
  loading: { type: Boolean, default: false },
  selectingAll: { type: Boolean, default: false },
  submitting: { type: Boolean, default: false },
  locked: { type: Boolean, default: false },
  error: { type: [Object, Error], default: null },
  isSelectable: { type: Function, required: true },
  setTableRef: { type: Function, required: true },
  setContainerRef: { type: Function, required: true },
  onPointerDown: { type: Function, required: true },
});

const emit = defineEmits([
  "update:open",
  "update:draft",
  "clear-error",
  "apply-search",
  "select-page",
  "invert-page",
  "select-all",
  "clear-selection",
  "selection-change",
  "toggle-row",
  "page-change",
  "close",
  "submit",
]);

const { t } = useI18n();

const localizedProgress = computed(() => {
  const raw = String(props.progress || "").trim();
  if (!raw) return "";
  const match = raw.match(/^已完成\s*(\d+)\s*\/\s*(\d+)$/);
  if (match) {
    return t("poolSec.enrollDialog.progressDone", {
      done: formatNumber(match[1]),
      total: formatNumber(match[2]),
    });
  }
  return raw;
});

const submitProgressPct = computed(() => {
  const raw = String(props.progress || "").trim();
  const match = raw.match(/(\d+)\s*\/\s*(\d+)/);
  if (match) {
    const done = Number(match[1]) || 0;
    const total = Number(match[2]) || 0;
    if (total > 0) return Math.max(8, Math.min(100, Math.round((done / total) * 100)));
  }
  return props.submitting ? 35 : 0;
});

const submitDoneFlash = ref(false);
let submitDoneTimer = null;

watch(
  () => props.submitting,
  (next, prev) => {
    if (prev && !next && !props.error) {
      submitDoneFlash.value = true;
      if (submitDoneTimer) clearTimeout(submitDoneTimer);
      submitDoneTimer = setTimeout(() => {
        submitDoneFlash.value = false;
        submitDoneTimer = null;
      }, 1100);
    } else if (next) {
      submitDoneFlash.value = false;
    }
  },
);

const submitMorphState = computed(() => {
  if (props.submitting) return "progress";
  if (submitDoneFlash.value) return "done";
  return "idle";
});

onBeforeUnmount(() => {
  if (submitDoneTimer) clearTimeout(submitDoneTimer);
});
</script>

<style scoped>
.pool-toolbar {
  display: flex;
  gap: 12px;
  flex-wrap: wrap;
  margin: 16px 0;
  align-items: center;
}
.pool-toolbar .el-input {
  width: 230px;
}
.pool-hint {
  line-height: 1.8;
  color: var(--text-secondary);
  margin: 14px 0 20px;
}
.enroll-pagination {
  display: flex;
  align-items: center;
  justify-content: space-between;
  gap: 12px;
  margin-top: 12px;
  color: var(--text-secondary);
  font-size: 13px;
}
.pool-tabular {
  font-variant-numeric: tabular-nums lining-nums;
}
.pool-enroll-table :deep(th.pool-col-selection),
.pool-enroll-table :deep(td.pool-col-selection) {
  background: color-mix(in srgb, var(--surface) 58%, transparent) !important;
  background-color: color-mix(in srgb, var(--surface) 58%, transparent) !important;
  background-image: linear-gradient(180deg, rgba(255, 255, 255, 0.16), rgba(255, 255, 255, 0.04)) !important;
  -webkit-backdrop-filter: blur(14px) saturate(125%) !important;
  backdrop-filter: blur(14px) saturate(125%) !important;
  border-right: 1px solid var(--lg-crystal-subrow-rim, var(--border));
}
.pool-enroll-table :deep(.pool-col-selection .cell) {
  display: flex;
  align-items: center;
  justify-content: center;
  min-height: 38px;
}
.pool-enroll-table :deep(.pool-col-selection .el-checkbox__inner) {
  background: color-mix(in srgb, var(--surface) 48%, transparent) !important;
  background-color: color-mix(in srgb, var(--surface) 48%, transparent) !important;
  background-image: linear-gradient(180deg, rgba(255, 255, 255, 0.18), rgba(255, 255, 255, 0.06)) !important;
  border-color: var(--lg-crystal-subrow-rim, var(--border-strong)) !important;
}
@media (max-width: 560px) {
  .enroll-pagination {
    flex-wrap: nowrap;
    gap: 8px;
  }
}
</style>
