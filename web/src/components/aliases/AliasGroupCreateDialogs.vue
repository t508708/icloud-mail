<template>
  <el-dialog
    append-to-body
    :model-value="groupDialogVisible"
    :title="t('aliasesSec.groupDialogs.manageTitle')"
    width="min(520px, calc(100vw - 28px))"
    :close-on-click-modal="false"
    @update:model-value="emit('update:groupDialogVisible', $event)"
  >
    <el-form class="dialog-form" @submit.prevent="emit('save-group')">
      <el-form-item :label="editingGroupId ? t('aliasesSec.groupDialogs.renameLabel') : t('aliasesSec.groupDialogs.createLabel')">
        <el-input
          :model-value="groupNameDraft"
          maxlength="100"
          show-word-limit
          :placeholder="t('aliasesSec.groupDialogs.namePlaceholder')"
          @update:model-value="emit('update:groupNameDraft', $event)"
          @keyup.enter="emit('save-group')"
        />
      </el-form-item>
      <div class="dialog-actions dialog-actions--end">
        <el-button
          type="primary"
          :loading="groupSaving"
          :disabled="!groupNameDraft.trim()"
          @click="emit('save-group')"
        >
          {{ editingGroupId ? t("aliasesSec.groupDialogs.saveNameBtn") : t("aliasesSec.groupDialogs.createBtn") }}
        </el-button>
        <el-button
          v-if="editingGroupId"
          :disabled="groupSaving"
          @click="emit('cancel-group-edit')"
        >
          {{ t("aliasesSec.groupDialogs.cancelEditBtn") }}
        </el-button>
      </div>
    </el-form>

    <el-divider />
    <div v-if="groups.length" class="mail-group-list">
      <div v-for="group in groups" :key="group.id" class="mail-group-row">
        <div class="mail-group-row__identity">
          <strong>{{ formatGroupLabel(group.name) }}</strong>
          <small class="tabular-nums">{{ t("aliasesSec.groupDialogs.aliasCount", { count: formatNumber(group.aliasCount) }) }}</small>
        </div>
        <div class="mail-group-row__actions">
          <el-button
            link
            type="primary"
            :icon="EditPen"
            :disabled="groupSaving"
            @click="emit('edit-group', group)"
          >
            {{ t("aliasesSec.groupDialogs.renameBtn") }}
          </el-button>
          <el-button
            link
            type="danger"
            :icon="Delete"
            :disabled="groupDeletingId === group.id"
            @click="emit('remove-group', group)"
          >
            {{ t("aliasesSec.groupDialogs.deleteBtn") }}
          </el-button>
        </div>
      </div>
    </div>
    <EmptyState
      v-else
      level="h3"
      :title="t('aliasesSec.groupDialogs.emptyTitle')"
      :description="t('aliasesSec.groupDialogs.emptyDesc')"
    />
  </el-dialog>

  <el-dialog
    append-to-body
    :model-value="createDialogVisible"
    :title="t('aliasesSec.groupDialogs.createAliasTitle')"
    width="min(540px, calc(100vw - 28px))"
    :close-on-click-modal="false"
    @update:model-value="emit('update:createDialogVisible', $event)"
  >
    <RequestAlert
      v-if="createError"
      :error="createError"
      class="create-dialog-alert"
    />
    <el-form class="dialog-form" label-position="top" @submit.prevent="submitCreate">
      <el-form-item :label="t('aliasesSec.groupDialogs.accountLabel')" required>
        <el-select
          v-model="draftAccountId"
          filterable
          remote
          reserve-keyword
          :loading="accountsLoading"
          :remote-method="searchAccounts"
          :placeholder="t('aliasesSec.groupDialogs.accountPlaceholder')"
          :no-data-text="t('aliasesSec.groupDialogs.noAvailableAccounts')"
          @change="syncCreateModeForAccount"
        >
          <el-option
            v-for="account in permittedAccounts"
            :key="account.id"
            :label="formatAccountIdentity(account)"
            :value="account.id"
          >
            <div class="primary-stack">
              <strong>{{ formatAccountIdentity(account) }}</strong>
              <small>{{ account.name || t("aliasesSec.groupDialogs.noAccountNote") }}</small>
            </div>
          </el-option>
        </el-select>
      </el-form-item>

      <el-form-item :label="t('aliasesSec.groupDialogs.modeLabel')">
        <el-radio-group v-model="draftMode">
          <el-radio-button
            value="apple_random"
            :disabled="!selectedAccountSupportsAppleRandom"
          >
            {{ t("aliasesSec.groupDialogs.modeAppleRandom") }}
          </el-radio-button>
          <el-radio-button
            value="manual"
            :disabled="!selectedAccountSupportsManual"
          >
            {{ t("aliasesSec.groupDialogs.modeManual") }}
          </el-radio-button>
        </el-radio-group>
        <p class="create-dialog-hint">
          {{
            draftMode === "apple_random"
              ? t("aliasesSec.groupDialogs.hintAppleRandom")
              : t("aliasesSec.groupDialogs.hintManual")
          }}
        </p>
      </el-form-item>

      <el-form-item v-if="draftMode === 'manual'" :label="t('aliasesSec.groupDialogs.addressLabel')" required>
        <el-input
          v-model="draftAddress"
          maxlength="254"
          :placeholder="t('aliasesSec.groupDialogs.addressPlaceholder')"
          autocomplete="off"
        />
      </el-form-item>

      <el-form-item :label="t('aliasesSec.groupDialogs.noteLabel')">
        <el-input
          v-model="draftLabel"
          maxlength="120"
          clearable
          show-word-limit
          :placeholder="t('aliasesSec.groupDialogs.notePlaceholder')"
        />
      </el-form-item>

      <el-form-item :label="t('aliasesSec.groupDialogs.assignGroupLabel')">
        <el-select v-model="draftGroupId" clearable :placeholder="t('aliasesSec.groupDialogs.assignGroupPlaceholder')">
          <el-option :label="t('aliasesSec.groupDialogs.ungrouped')" value="" />
          <el-option
            v-for="group in groups"
            :key="group.id"
            :label="formatGroupLabel(group.name)"
            :value="String(group.id)"
          />
        </el-select>
      </el-form-item>

      <div class="dialog-actions dialog-actions--end">
        <el-button
          :disabled="creatingAlias"
          @click="emit('update:createDialogVisible', false)"
        >
          {{ t("aliasesSec.groupDialogs.cancel") }}
        </el-button>
        <el-button
          type="primary"
          :loading="creatingAlias"
          :disabled="!canSubmitCreate"
          @click="submitCreate"
        >
          {{ draftMode === "apple_random" ? t("aliasesSec.groupDialogs.generateNowBtn") : t("aliasesSec.groupDialogs.saveManualBtn") }}
        </el-button>
      </div>
    </el-form>
  </el-dialog>
</template>

<script setup>
import { Delete, EditPen } from "@element-plus/icons-vue";
import { computed, ref, watch } from "vue";

import EmptyState from "../EmptyState.vue";
import RequestAlert from "../RequestAlert.vue";
import * as i18nMod from "../../i18n/index.js";
import { formatAccountIdentity } from "../../composables/aliases/aliasPredicates.js";
import { formatNumber } from "../../utils/format.js";

// Localized note form item replaces static label="用途备注（选填）"
const { t } =
  typeof i18nMod !== "undefined" && typeof i18nMod.useI18n === "function"
    ? i18nMod.useI18n()
    : {
        t: (k, p = {}, fb = "") =>
          String(fb || k).replace(/\{(\w+)\}/g, (_, m) => (p && p[m] !== undefined ? p[m] : `{${m}}`)),
      };

const props = defineProps({
  groupDialogVisible: { type: Boolean, default: false },
  groupNameDraft: { type: String, default: "" },
  editingGroupId: { type: [Number, String], default: null },
  groupSaving: { type: Boolean, default: false },
  groupDeletingId: { type: [Number, String], default: null },
  groups: { type: Array, default: () => [] },
  createDialogVisible: { type: Boolean, default: false },
  creatingAlias: { type: Boolean, default: false },
  createError: { type: Object, default: null },
  accounts: { type: Array, default: () => [] },
  accountsLoading: { type: Boolean, default: false },
  defaultAccountId: { type: [Number, String], default: "" },
  searchAccounts: { type: Function, default: () => {} },
  canWriteHmeAccount: { type: Function, default: () => true },
  canManageAccount: { type: Function, default: () => true },
});

const emit = defineEmits([
  "update:groupDialogVisible",
  "update:groupNameDraft",
  "save-group",
  "edit-group",
  "cancel-group-edit",
  "remove-group",
  "update:createDialogVisible",
  "submit-create",
]);

const draftAccountId = ref("");
const draftMode = ref("apple_random");
const draftAddress = ref("");
const draftLabel = ref("");
const draftGroupId = ref("");

function formatGroupLabel(name) {
  const raw = String(name || "").trim();
  if (!raw) return t("aliasesSec.groupDialogs.ungrouped");
  if (raw.toLowerCase() === "default") return t("aliasesSec.rows.defaultGroup");
  return raw;
}

const permittedAccounts = computed(() =>
  props.accounts.filter(
    (acc) => props.canWriteHmeAccount(acc.id) || props.canManageAccount(acc.id),
  ),
);

const activeAccount = computed(() =>
  permittedAccounts.value.find(
    (acc) => String(acc.id) === String(draftAccountId.value),
  ),
);

const selectedAccountSupportsAppleRandom = computed(() => {
  if (!activeAccount.value) return true;
  const isCustom = String(activeAccount.value.mailboxType || "").toLowerCase() === "custom";
  return !isCustom && props.canWriteHmeAccount(activeAccount.value.id);
});

const selectedAccountSupportsManual = computed(() => {
  if (!activeAccount.value) return true;
  return props.canManageAccount(activeAccount.value.id);
});

const canSubmitCreate = computed(() => {
  if (!draftAccountId.value) return false;
  if (draftMode.value === "manual") {
    return Boolean(draftAddress.value.trim()) && selectedAccountSupportsManual.value;
  }
  return selectedAccountSupportsAppleRandom.value;
});

function syncCreateModeForAccount() {
  if (draftMode.value === "apple_random" && !selectedAccountSupportsAppleRandom.value) {
    draftMode.value = "manual";
  } else if (draftMode.value === "manual" && !selectedAccountSupportsManual.value) {
    draftMode.value = "apple_random";
  }
}

watch(
  () => props.createDialogVisible,
  (open) => {
    if (!open) return;
    draftAccountId.value =
      props.defaultAccountId || permittedAccounts.value[0]?.id || "";
    draftAddress.value = "";
    draftLabel.value = "";
    draftGroupId.value = "";
    draftMode.value = "apple_random";
    syncCreateModeForAccount();
  },
);

function submitCreate() {
  if (!canSubmitCreate.value) return;
  emit("submit-create", {
    accountId: draftAccountId.value,
    mode: draftMode.value,
    address: draftAddress.value.trim(),
    label: draftLabel.value.trim(),
    groupId: draftGroupId.value || null,
  });
}
</script>

<style scoped>
.tabular-nums {
  font-variant-numeric: tabular-nums lining-nums;
}

.create-dialog-alert {
  margin-bottom: 12px;
}

.create-dialog-hint {
  margin: 6px 0 0;
  color: var(--text-secondary);
  font-size: 12px;
  line-height: 1.5;
}

.mail-group-list {
  display: grid;
  gap: 8px;
}

.mail-group-row {
  display: flex;
  align-items: center;
  justify-content: space-between;
  gap: 12px;
  padding: 10px 12px;
  border: 1px solid var(--border);
  border-radius: 10px;
  background: var(--lg-text-carrier-sub-bg, var(--surface-subtle));
}

.mail-group-row__identity {
  display: grid;
  min-width: 0;
  gap: 3px;
}

.mail-group-row__identity strong {
  overflow: hidden;
  text-overflow: ellipsis;
  white-space: nowrap;
}

.mail-group-row__identity small {
  color: var(--text-secondary);
  font-size: 12px;
}

.mail-group-row__actions {
  display: flex;
  flex: 0 0 auto;
  gap: 4px;
}
</style>
