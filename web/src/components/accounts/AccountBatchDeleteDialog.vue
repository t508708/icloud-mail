<template>
  <el-dialog
    append-to-body
    :model-value="modelValue"
    :title="t('accountsSec.batchDelete.title')"
    width="min(760px, calc(100vw - 20px))"
    class="account-batch-delete-dialog"
    destroy-on-close
    :show-close="!submitting"
    :close-on-click-modal="!submitting"
    :close-on-press-escape="!submitting"
    @update:model-value="handleVisibleChange"
  >
    <div class="batch-delete-body">
      <template v-if="deleteResult">
        <div class="batch-delete-receipt-head lg-crystal-subrow">
          <strong>{{ t("accountsSec.batchDelete.resultTitle") }}</strong>
          <div class="batch-summary-badges">
            <el-tag type="success" effect="plain" disable-transitions>
              {{ t("accountsSec.batchDelete.resultDeleted", { n: formatNumber(deleteResult.deleted) }) }}
            </el-tag>
            <el-tag v-if="deleteResult.failed > 0" type="danger" effect="plain" disable-transitions>
              {{ t("accountsSec.batchDelete.resultFailed", { n: formatNumber(deleteResult.failed) }) }}
            </el-tag>
            <el-tag
              v-if="deleteResult.summary.runtimeHandoverPendingCount > 0"
              type="warning"
              effect="plain"
              disable-transitions
            >
              {{
                t("accountsSec.batchDelete.resultHandover", {
                  n: formatNumber(deleteResult.summary.runtimeHandoverPendingCount),
                })
              }}
            </el-tag>
          </div>
        </div>

        <el-alert
          v-if="deleteResult.summary.runtimeHandoverPendingCount > 0"
          type="info"
          show-icon
          :closable="false"
          :title="t('accountsSec.batchDelete.handoverTip')"
        />

        <div class="batch-delete-list" role="region" :aria-label="t('accountsSec.batchDelete.resultTitle')">
          <div
            v-for="item in deleteResult.results"
            :key="`del-res-${item.accountId}-${item.email}`"
            class="batch-delete-row lg-crystal-subrow"
          >
            <div class="batch-delete-row__main">
              <strong class="batch-delete-row__email" :title="item.email || `#${item.accountId}`">
                {{ item.email || `#${item.accountId}` }}
              </strong>
              <el-tag
                size="small"
                :type="item.accountRole === 'member' ? 'warning' : 'info'"
                effect="plain"
                disable-transitions
              >
                {{ item.accountRole === "member" ? t("accountsSec.roles.member") : t("accountsSec.roles.primary") }}
              </el-tag>
              <el-tag v-if="item.cascaded" size="small" type="warning" effect="plain" disable-transitions>
                {{ t("accountsSec.batchDelete.cascadedBadge") }}
              </el-tag>
            </div>
            <div class="batch-delete-row__status">
              <el-tag size="small" :type="resolveResultTone(item)" effect="plain" disable-transitions>
                {{ resolveResultStatusLabel(item) }}
              </el-tag>
              <small v-if="item.message || item.code" class="batch-delete-row__detail">
                {{ item.message || item.code }}
              </small>
            </div>
          </div>
        </div>
      </template>

      <template v-else>
        <div class="batch-safe-callout lg-crystal-subrow" role="note">
          <div class="batch-safe-callout__title">
            <el-icon><InfoFilled /></el-icon>
            <strong>{{ t("accountsSec.batchDelete.safeNoticeTitle") }}</strong>
          </div>
          <p>{{ t("accountsSec.batchDelete.safeNoticeDesc") }}</p>
        </div>

        <RequestAlert v-if="submitError" :error="submitError" closable @close="submitError = null" />

        <div v-if="previewLoading && !previewData" class="batch-delete-loading lg-crystal-subrow" role="status">
          <el-icon class="is-loading"><Loading /></el-icon>
          <span>{{ t("accountsSec.batchDelete.loadingPreview") }}</span>
        </div>

        <div v-else-if="previewError" class="batch-delete-error">
          <RequestAlert :error="previewError" />
          <el-button plain :icon="Refresh" @click="loadDryRunPreview">
            {{ t("accountsSec.batchDelete.retryPreviewBtn") }}
          </el-button>
        </div>

        <template v-else-if="previewData">
          <div class="batch-stat-grid" :aria-busy="previewLoading ? 'true' : 'false'">
            <div class="batch-stat-card lg-crystal-subrow">
              <span class="batch-stat-card__label">{{ t("accountsSec.batchDelete.statPrimary") }}</span>
              <strong class="batch-stat-card__value tabular-nums">
                {{ formatNumber(previewSummary.primaryCount) }}
              </strong>
            </div>
            <div class="batch-stat-card lg-crystal-subrow">
              <span class="batch-stat-card__label">{{ t("accountsSec.batchDelete.statMember") }}</span>
              <strong class="batch-stat-card__value tabular-nums">
                {{ formatNumber(previewSummary.memberCount) }}
              </strong>
            </div>
            <div class="batch-stat-card lg-crystal-subrow">
              <span class="batch-stat-card__label">{{ t("accountsSec.batchDelete.statAliases") }}</span>
              <strong class="batch-stat-card__value tabular-nums">
                {{ formatNumber(previewSummary.aliasCount) }}
              </strong>
            </div>
            <div
              class="batch-stat-card lg-crystal-subrow"
              :class="{ 'batch-stat-card--danger': previewSummary.forbiddenCount > 0 }"
            >
              <span class="batch-stat-card__label">{{ t("accountsSec.batchDelete.statForbidden") }}</span>
              <strong class="batch-stat-card__value tabular-nums">
                {{ formatNumber(previewSummary.forbiddenCount) }}
              </strong>
            </div>
          </div>

          <div v-if="hasDetachedOrCascadeSection" class="batch-detached-panel">
            <div class="batch-detached-panel__head">
              <el-icon class="batch-detached-panel__icon"><WarningFilled /></el-icon>
              <strong>
                {{
                  cascadeMembers
                    ? t("accountsSec.batchDelete.detachedCascadedTitle", { count: formatNumber(affectedMemberListCount) })
                    : t("accountsSec.batchDelete.detachedTitle", { count: formatNumber(affectedMemberListCount) })
                }}
              </strong>
            </div>

            <p v-if="displayedAttachedMembers.length > 0" class="batch-detached-panel__desc">
              {{ t("accountsSec.batchDelete.detachedDesc") }}
            </p>

            <div v-if="displayedAttachedMembers.length > 0" class="batch-detached-list">
              <div
                v-for="member in displayedAttachedMembers"
                :key="`detached-${member.accountId}-${member.email}`"
                class="batch-detached-item"
              >
                <div class="batch-detached-item__left">
                  <strong :title="member.email">{{ member.email || `#${member.accountId}` }}</strong>
                  <small v-if="member.organizerEmail">
                    {{ t("accountsSec.batchDelete.memberOrganizerLabel", { email: member.organizerEmail }) }}
                  </small>
                </div>
                <el-tag size="small" type="info" effect="plain" disable-transitions>
                  {{ t("accountsSec.batchDelete.memberAliasCount", { count: formatNumber(member.aliasCount) }) }}
                </el-tag>
              </div>
            </div>

            <p v-if="previewSummary.unauthorizedAttachedMemberCount > 0" class="batch-unauthorized-hint">
              {{
                t("accountsSec.batchDelete.unauthorizedHint", {
                  count: formatNumber(previewSummary.unauthorizedAttachedMemberCount),
                })
              }}
            </p>

            <el-radio-group
              v-model="cascadeMembers"
              class="batch-cascade-options"
              :disabled="previewLoading || submitting"
              @change="handleCascadeModeChange"
            >
              <label class="batch-cascade-card" :class="{ 'is-active': !cascadeMembers }">
                <el-radio :value="false">
                  <div class="batch-cascade-card__copy">
                    <strong>{{ t("accountsSec.batchDelete.cascadeOptionKeepTitle") }}</strong>
                    <small>{{ t("accountsSec.batchDelete.cascadeOptionKeepDesc") }}</small>
                  </div>
                </el-radio>
              </label>
              <label class="batch-cascade-card batch-cascade-card--danger" :class="{ 'is-active': cascadeMembers }">
                <el-radio :value="true">
                  <div class="batch-cascade-card__copy">
                    <strong>{{ t("accountsSec.batchDelete.cascadeOptionCascadeTitle") }}</strong>
                    <small>{{ t("accountsSec.batchDelete.cascadeOptionCascadeDesc") }}</small>
                  </div>
                </el-radio>
              </label>
            </el-radio-group>
          </div>

          <div v-if="previewData.results.length > 0" class="batch-targets-block">
            <div class="batch-targets-block__head">
              <strong>
                {{ t("accountsSec.batchDelete.targetListTitle", { count: formatNumber(previewData.results.length) }) }}
              </strong>
              <el-icon v-if="previewLoading" class="is-loading"><Loading /></el-icon>
            </div>
            <div class="batch-delete-list batch-delete-list--compact">
              <div
                v-for="item in previewData.results"
                :key="`preview-${item.accountId}-${item.email}`"
                class="batch-delete-row lg-crystal-subrow"
              >
                <div class="batch-delete-row__main">
                  <strong class="batch-delete-row__email" :title="item.email || `#${item.accountId}`">
                    {{ item.email || `#${item.accountId}` }}
                  </strong>
                  <el-tag
                    size="small"
                    :type="item.accountRole === 'member' ? 'warning' : 'info'"
                    effect="plain"
                    disable-transitions
                  >
                    {{ item.accountRole === "member" ? t("accountsSec.roles.member") : t("accountsSec.roles.primary") }}
                  </el-tag>
                  <el-tag v-if="item.cascaded" size="small" type="warning" effect="plain" disable-transitions>
                    {{ t("accountsSec.batchDelete.cascadedBadge") }}
                  </el-tag>
                  <small v-if="item.aliasCount > 0" class="batch-delete-row__aliases tabular-nums">
                    {{ t("accountsSec.batchDelete.memberAliasCount", { count: formatNumber(item.aliasCount) }) }}
                  </small>
                </div>
                <div class="batch-delete-row__status">
                  <el-tag size="small" :type="resolvePreviewItemTone(item)" effect="plain" disable-transitions>
                    {{ resolvePreviewItemLabel(item) }}
                  </el-tag>
                  <small v-if="!item.deletable && item.message" class="batch-delete-row__detail">
                    {{ item.message }}
                  </small>
                </div>
              </div>
            </div>
          </div>

          <el-alert
            v-if="previewSummary.deletableCount <= 0"
            type="warning"
            show-icon
            :closable="false"
            :title="t('accountsSec.batchDelete.noDeletableWarn')"
          />

          <div v-else-if="requireDeleteKeyword" class="batch-keyword-gate lg-crystal-subrow">
            <label class="batch-keyword-gate__label" for="account-batch-delete-keyword">
              {{
                t("accountsSec.batchDelete.keywordLabel", {
                  count: formatNumber(previewSummary.totalTargets),
                })
              }}
            </label>
            <el-input
              id="account-batch-delete-keyword"
              v-model="confirmKeyword"
              :disabled="submitting"
              :placeholder="t('accountsSec.batchDelete.keywordPlaceholder')"
              autocomplete="off"
              spellcheck="false"
            />
          </div>
        </template>
      </template>
    </div>

    <template #footer>
      <div class="batch-dialog-footer">
        <template v-if="deleteResult">
          <el-button
            v-if="failedDeleteItems.length > 0"
            plain
            :icon="CopyDocument"
            @click="copyFailedDeletes"
          >
            {{ t("accountsSec.batchDelete.copyFailedBtn", { count: failedDeleteItems.length }) }}
          </el-button>
          <span class="batch-dialog-footer__spacer" />
          <el-button type="primary" @click="closeDialog">
            {{ t("accountsSec.batchDelete.doneBtn") }}
          </el-button>
        </template>

        <template v-else>
          <el-button :disabled="submitting" @click="closeDialog">
            {{ t("accountsSec.batchDelete.cancelBtn") }}
          </el-button>
          <HoldConfirmButton
            :label="
              t('accountsSec.batchDelete.holdDeleteLabel', {
                count: formatNumber(previewSummary.deletableCount),
              })
            "
            :holding-label="t('accountsSec.batchDelete.holdingLabel')"
            :loading-label="t('accountsSec.batchDelete.deletingLabel')"
            :loading="submitting"
            :disabled="!canConfirmDelete"
            @confirm="handleConfirmDelete"
          />
        </template>
      </div>
    </template>
  </el-dialog>
</template>

<script setup>
import { CopyDocument, InfoFilled, Loading, Refresh, WarningFilled } from "@element-plus/icons-vue";
import { ElMessage } from "element-plus";
import { computed, onBeforeUnmount, ref, shallowRef, watch } from "vue";

import { batchDeleteAccounts } from "../../api/admin.js";
import { useI18n } from "../../i18n/index.js";
import { useAuth } from "../../stores/auth.js";
import { createLatestRequestGate } from "../../utils/asyncState.js";
import { copyText } from "../../utils/clipboard.js";
import { showRequestError, successMessage } from "../../utils/feedback.js";
import { formatNumber } from "../../utils/format.js";
import HoldConfirmButton from "../common/HoldConfirmButton.vue";
import RequestAlert from "../RequestAlert.vue";

const props = defineProps({
  modelValue: { type: Boolean, default: false },
  accountIds: { type: Array, default: () => [] },
});

const emit = defineEmits(["update:modelValue", "completed"]);

const { t } = useI18n();
const auth = useAuth();

const cascadeMembers = ref(false);
const confirmKeyword = ref("");
const previewLoading = ref(false);
const previewError = ref(null);
const previewData = shallowRef(null);
const initialDetachedMembers = shallowRef([]);
const submitting = ref(false);
const submitError = ref(null);
const deleteResult = shallowRef(null);

const previewGate = createLatestRequestGate();
let previewAbortController = null;

const normalizedAccountIds = computed(() => {
  const seen = new Set();
  const out = [];
  for (const raw of props.accountIds || []) {
    const id = Number(raw);
    if (Number.isSafeInteger(id) && id > 0 && !seen.has(id)) {
      seen.add(id);
      out.push(id);
    }
  }
  return out;
});

const previewSummary = computed(() => {
  const sum = previewData.value?.summary;
  return {
    totalTargets: Number(sum?.totalTargets || 0),
    primaryCount: Number(sum?.primaryCount || 0),
    memberCount: Number(sum?.memberCount || 0),
    aliasCount: Number(sum?.aliasCount || 0),
    detachedMemberCount: Number(sum?.detachedMemberCount || 0),
    cascadedMemberCount: Number(sum?.cascadedMemberCount || 0),
    unauthorizedAttachedMemberCount: Number(sum?.unauthorizedAttachedMemberCount || 0),
    forbiddenCount: Number(sum?.forbiddenCount || 0),
    deletableCount: Number(sum?.deletableCount || 0),
  };
});

const displayedAttachedMembers = computed(() => {
  if (!previewData.value) return [];
  if (!cascadeMembers.value) {
    return previewData.value.detachedMembers || [];
  }
  const cascaded = (previewData.value.results || []).filter((item) => item.cascaded);
  if (cascaded.length > 0) return cascaded;
  return initialDetachedMembers.value;
});

const affectedMemberListCount = computed(() => {
  if (cascadeMembers.value) {
    return (
      previewSummary.value.cascadedMemberCount ||
      displayedAttachedMembers.value.length ||
      previewSummary.value.detachedMemberCount
    );
  }
  return (
    previewSummary.value.detachedMemberCount ||
    displayedAttachedMembers.value.length
  );
});

const hasDetachedOrCascadeSection = computed(() => {
  if (!previewData.value) return false;
  return (
    cascadeMembers.value ||
    (previewData.value.detachedMembers?.length || 0) > 0 ||
    previewSummary.value.detachedMemberCount > 0 ||
    previewSummary.value.cascadedMemberCount > 0 ||
    previewSummary.value.unauthorizedAttachedMemberCount > 0 ||
    initialDetachedMembers.value.length > 0
  );
});

const requireDeleteKeyword = computed(
  () => previewSummary.value.totalTargets >= 10 || cascadeMembers.value,
);

const canConfirmDelete = computed(() => {
  if (previewLoading.value || submitting.value || previewError.value || !previewData.value) {
    return false;
  }
  if (previewSummary.value.deletableCount <= 0) return false;
  if (requireDeleteKeyword.value && confirmKeyword.value.trim() !== "DELETE") {
    return false;
  }
  return true;
});

function abortPreviewRequest() {
  previewAbortController?.abort();
  previewAbortController = null;
}

async function loadDryRunPreview() {
  const ids = normalizedAccountIds.value;
  if (!props.modelValue || !ids.length) {
    previewData.value = null;
    return;
  }
  const mode = Boolean(cascadeMembers.value);
  const key = `${ids.join(",")}|${mode ? 1 : 0}`;
  const ticket = previewGate.begin(key);
  abortPreviewRequest();
  const controller = new AbortController();
  previewAbortController = controller;
  previewLoading.value = true;
  previewError.value = null;

  try {
    const res = await batchDeleteAccounts(
      {
        account_ids: ids,
        cascade_members: mode,
        dry_run: true,
      },
      auth.state.csrfToken,
      { signal: controller.signal },
    );
    if (controller.signal.aborted || !previewGate.isCurrent(ticket, key)) return;
    previewData.value = res;
    if (!mode && Array.isArray(res.detachedMembers) && res.detachedMembers.length > 0) {
      initialDetachedMembers.value = res.detachedMembers;
    }
  } catch (error) {
    if (error?.name === "AbortError" || controller.signal.aborted) return;
    if (previewGate.isCurrent(ticket, key)) {
      previewError.value = error;
    }
  } finally {
    if (previewAbortController === controller) {
      previewAbortController = null;
    }
    if (previewGate.isCurrent(ticket, key)) {
      previewLoading.value = false;
    }
  }
}

function handleCascadeModeChange() {
  submitError.value = null;
  void loadDryRunPreview();
}

watch(
  () => [props.modelValue, normalizedAccountIds.value.join(",")],
  ([open]) => {
    if (open) {
      cascadeMembers.value = false;
      confirmKeyword.value = "";
      previewError.value = null;
      previewData.value = null;
      initialDetachedMembers.value = [];
      submitError.value = null;
      deleteResult.value = null;
      void loadDryRunPreview();
    } else {
      abortPreviewRequest();
      previewGate.invalidate();
      confirmKeyword.value = "";
    }
  },
  { immediate: true },
);

onBeforeUnmount(() => {
  abortPreviewRequest();
  previewGate.deactivate();
});

function resolvePreviewItemTone(item) {
  if (item.deletable) return "danger";
  return "warning";
}

function resolvePreviewItemLabel(item) {
  if (item.deletable) return t("accountsSec.batchDelete.deletableBadge");
  if (item.code === "FORBIDDEN_CASCADE_MEMBER") {
    return t("accountsSec.batchDelete.forbiddenCascadeBadge");
  }
  return t("accountsSec.batchDelete.forbiddenBadge");
}

function resolveResultTone(item) {
  if (item.deleted && item.runtimeHandoverPending) return "warning";
  if (item.deleted) return "success";
  return "danger";
}

function resolveResultStatusLabel(item) {
  if (item.deleted && item.runtimeHandoverPending) {
    return t("accountsSec.batchDelete.statusHandoverPending");
  }
  if (item.deleted) return t("accountsSec.batchDelete.statusDeleted");
  if (item.code === "FORBIDDEN_CASCADE_MEMBER") {
    return t("accountsSec.batchDelete.statusForbiddenCascade");
  }
  if (item.code === "FORBIDDEN") {
    return t("accountsSec.batchDelete.statusForbidden");
  }
  return t("accountsSec.batchDelete.statusFailed");
}

async function handleConfirmDelete() {
  if (!canConfirmDelete.value) return;
  const ids = normalizedAccountIds.value;
  if (!ids.length) return;
  submitting.value = true;
  submitError.value = null;
  try {
    const res = await batchDeleteAccounts(
      {
        account_ids: ids,
        cascade_members: Boolean(cascadeMembers.value),
        dry_run: false,
      },
      auth.state.csrfToken,
    );
    deleteResult.value = res;
    if (res.deleted > 0) {
      successMessage(
        t("accountsSec.batchDelete.deleteSuccessToast", {
          deleted: formatNumber(res.deleted),
        }),
      );
    }
    emit("completed", res);
  } catch (error) {
    submitError.value = error;
    showRequestError(error);
  } finally {
    submitting.value = false;
  }
}

const failedDeleteItems = computed(() =>
  (deleteResult.value?.results || []).filter((item) => !item.deleted),
);

async function copyFailedDeletes() {
  if (!failedDeleteItems.value.length) return;
  const lines = failedDeleteItems.value.map((item) => {
    const idLabel = item.email || `#${item.accountId}`;
    const reason = item.message || item.code || t("accountsSec.batchDelete.statusFailed");
    return `${idLabel} - ${reason}`;
  });
  const ok = await copyText(lines.join("\n"));
  if (ok) {
    successMessage(
      t("accountsSec.batchDelete.copiedFailedToast", { count: lines.length }),
    );
  } else {
    ElMessage.error(t("accountsSec.batchCreate.copyFailedError"));
  }
}

function handleVisibleChange(val) {
  if (submitting.value) return;
  emit("update:modelValue", val);
}

function closeDialog() {
  if (submitting.value) return;
  emit("update:modelValue", false);
}
</script>

<style scoped>
.batch-delete-body {
  display: flex;
  flex-direction: column;
  gap: 14px;
  min-width: 0;
}

.batch-safe-callout {
  display: flex;
  flex-direction: column;
  gap: 4px;
  padding: 12px 14px;
  border-radius: 12px;
  border: 1px solid color-mix(in srgb, var(--el-color-primary) 34%, var(--border));
}

.batch-safe-callout__title {
  display: flex;
  align-items: center;
  gap: 6px;
  font-size: 13px;
  color: var(--el-color-primary);
}

.batch-safe-callout p {
  margin: 0;
  font-size: 12px;
  line-height: 1.5;
  color: var(--text-secondary);
}

.batch-delete-loading {
  display: flex;
  align-items: center;
  justify-content: center;
  gap: 8px;
  padding: 28px 16px;
  border-radius: 12px;
  border: 1px solid var(--border);
  color: var(--text-secondary);
  font-size: 13px;
}

.batch-delete-error {
  display: flex;
  flex-direction: column;
  align-items: flex-start;
  gap: 10px;
}

.batch-stat-grid {
  display: grid;
  grid-template-columns: repeat(4, minmax(0, 1fr));
  gap: 10px;
}

.batch-stat-card {
  display: flex;
  flex-direction: column;
  gap: 4px;
  padding: 12px;
  border-radius: 12px;
  border: 1px solid var(--border);
}

.batch-stat-card--danger {
  border-color: color-mix(in srgb, var(--el-color-danger) 45%, var(--border));
}

.batch-stat-card__label {
  font-size: 11.5px;
  color: var(--text-secondary);
}

.batch-stat-card__value {
  font-size: 20px;
  line-height: 1.2;
  color: var(--text);
}

.batch-stat-card--danger .batch-stat-card__value {
  color: var(--el-color-danger);
}

.batch-detached-panel {
  display: flex;
  flex-direction: column;
  gap: 10px;
  padding: 14px;
  border-radius: 14px;
  border: 1px solid color-mix(in srgb, var(--el-color-warning) 48%, var(--border));
  background: color-mix(in srgb, var(--el-color-warning) 8%, transparent);
}

.batch-detached-panel__head {
  display: flex;
  align-items: center;
  gap: 6px;
  font-size: 13px;
  color: var(--el-color-warning-dark-2, var(--el-color-warning));
}

.batch-detached-panel__icon {
  flex: 0 0 auto;
}

.batch-detached-panel__desc,
.batch-unauthorized-hint {
  margin: 0;
  font-size: 12px;
  line-height: 1.5;
  color: var(--text-secondary);
}

.batch-unauthorized-hint {
  padding: 8px 10px;
  border-radius: 8px;
  background: color-mix(in srgb, var(--el-color-warning) 10%, transparent);
  color: var(--el-color-warning-dark-2, var(--el-color-warning));
}

.batch-detached-list {
  display: flex;
  flex-direction: column;
  gap: 6px;
  max-height: 168px;
  overflow-y: auto;
}

.batch-detached-item {
  display: flex;
  align-items: center;
  justify-content: space-between;
  gap: 8px;
  padding: 7px 10px;
  border-radius: 9px;
  background: color-mix(in srgb, var(--surface) 75%, transparent);
  border: 1px solid var(--border);
}

.batch-detached-item__left {
  display: flex;
  flex-direction: column;
  gap: 2px;
  min-width: 0;
}

.batch-detached-item__left strong {
  font-size: 12.5px;
  overflow: hidden;
  text-overflow: ellipsis;
  white-space: nowrap;
}

.batch-detached-item__left small {
  font-size: 11px;
  color: var(--text-secondary);
}

.batch-cascade-options {
  display: flex;
  flex-direction: column;
  align-items: stretch;
  gap: 8px;
  width: 100%;
}

.batch-cascade-card {
  display: flex;
  align-items: flex-start;
  padding: 10px 12px;
  border-radius: 10px;
  border: 1px solid var(--border);
  background: color-mix(in srgb, var(--surface) 72%, transparent);
  cursor: pointer;
  transition: border-color 140ms ease, background-color 140ms ease;
}

.batch-cascade-card.is-active {
  border-color: var(--el-color-primary);
}

.batch-cascade-card--danger.is-active {
  border-color: var(--el-color-danger);
}

.batch-cascade-card :deep(.el-radio) {
  height: auto;
  align-items: flex-start;
  white-space: normal;
  margin-right: 0;
  width: 100%;
}

.batch-cascade-card :deep(.el-radio__input) {
  margin-top: 2px;
}

.batch-cascade-card :deep(.el-radio__label) {
  white-space: normal;
  line-height: 1.4;
}

.batch-cascade-card__copy {
  display: flex;
  flex-direction: column;
  gap: 2px;
}

.batch-cascade-card__copy strong {
  font-size: 12.5px;
  color: var(--text);
}

.batch-cascade-card__copy small {
  font-size: 11.5px;
  color: var(--text-secondary);
}

.batch-targets-block {
  display: flex;
  flex-direction: column;
  gap: 8px;
}

.batch-targets-block__head,
.batch-delete-receipt-head {
  display: flex;
  align-items: center;
  justify-content: space-between;
  flex-wrap: wrap;
  gap: 8px;
}

.batch-delete-receipt-head {
  padding: 12px 14px;
  border-radius: 12px;
  border: 1px solid var(--border);
}

.batch-summary-badges {
  display: flex;
  align-items: center;
  flex-wrap: wrap;
  gap: 6px;
}

.batch-delete-list {
  display: flex;
  flex-direction: column;
  gap: 6px;
  max-height: 320px;
  overflow-y: auto;
}

.batch-delete-list--compact {
  max-height: 210px;
}

.batch-delete-row {
  display: flex;
  align-items: center;
  justify-content: space-between;
  gap: 10px;
  padding: 8px 12px;
  border-radius: 10px;
  border: 1px solid var(--border);
}

.batch-delete-row__main {
  display: flex;
  align-items: center;
  flex-wrap: wrap;
  gap: 6px;
  min-width: 0;
  flex: 1 1 auto;
}

.batch-delete-row__email {
  font-size: 12.5px;
  overflow: hidden;
  text-overflow: ellipsis;
  white-space: nowrap;
  max-width: 100%;
}

.batch-delete-row__aliases {
  font-size: 11.5px;
  color: var(--text-secondary);
}

.batch-delete-row__status {
  display: flex;
  flex-direction: column;
  align-items: flex-end;
  gap: 2px;
  flex: 0 1 auto;
  max-width: 48%;
  text-align: right;
}

.batch-delete-row__detail {
  font-size: 11px;
  color: var(--text-secondary);
  word-break: break-word;
}

.batch-keyword-gate {
  display: flex;
  flex-direction: column;
  gap: 8px;
  padding: 12px 14px;
  border-radius: 12px;
  border: 1px solid color-mix(in srgb, var(--el-color-danger) 42%, var(--border));
}

.batch-keyword-gate__label {
  font-size: 12.5px;
  font-weight: 600;
  color: var(--el-color-danger);
  line-height: 1.45;
}

.batch-dialog-footer {
  display: flex;
  align-items: center;
  justify-content: flex-end;
  flex-wrap: wrap;
  gap: 8px;
  width: 100%;
}

.batch-dialog-footer__spacer {
  flex: 1 1 auto;
}

.tabular-nums {
  font-variant-numeric: tabular-nums lining-nums;
}

@media (max-width: 640px) {
  .batch-stat-grid {
    grid-template-columns: repeat(2, minmax(0, 1fr));
  }

  .batch-delete-row {
    flex-direction: column;
    align-items: flex-start;
  }

  .batch-delete-row__status {
    align-items: flex-start;
    max-width: 100%;
    text-align: left;
  }
}
</style>
