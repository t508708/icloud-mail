<template>
  <div class="inbox-account-multiselect lg-tabular lg-tabular-nums">
    <el-select
      class="inbox-account-multiselect__control"
      :model-value="normalizedSelectedIds"
      multiple
      collapse-tags
      collapse-tags-tooltip
      :max-collapse-tags="1"
      filterable
      clearable
      :filter-method="handleFilterMethod"
      :loading="loadingAccounts"
      :disabled="disabled"
      :placeholder="resolvedPlaceholder"
      :aria-label="t('inboxSec.accountSelect.selectAria')"
      @update:model-value="handleSelectionChange"
      @clear="selectAllAccounts"
      @visible-change="handleVisibleChange"
    >
      <template #header>
        <div class="inbox-account-multiselect__header lg-tabular-nums">
          <span class="inbox-account-multiselect__summary">
            {{
              normalizedSelectedIds.length > 0
                ? t("inboxSec.accountSelect.selectedCount", { count: formatNum(normalizedSelectedIds.length) })
                : t("inboxSec.accountSelect.currentAll")
            }}
          </span>
          <el-button
            size="small"
            text
            type="primary"
            :disabled="normalizedSelectedIds.length === 0"
            @click.stop="selectAllAccounts"
          >
            {{ t("inboxSec.accountSelect.clearAllBtn", {}, "全部主号（清空已选）") }}
          </el-button>
        </div>
      </template>

      <el-option
        v-for="acc in filteredOptions"
        :key="acc.id"
        :label="formatAccountPrimaryLabel(acc)"
        :value="acc.id"
      >
        <div class="inbox-account-option">
          <div class="inbox-account-option__main">
            <span class="inbox-account-option__email">{{ formatAccountPrimaryLabel(acc) }}</span>
            <span class="inbox-account-option__status" :class="{ 'is-disabled': acc.enabled === false }">
              {{ acc.enabled === false ? t("inboxSec.accountSelect.statusDisabled") : t("inboxSec.accountSelect.statusActive") }}
            </span>
          </div>
          <div v-if="acc.name" class="inbox-account-option__note">{{ acc.name }}</div>
        </div>
      </el-option>
    </el-select>
  </div>
</template>

<script setup>
import { computed, onBeforeUnmount, onMounted, ref } from "vue";

import { getAccountPage } from "../../api/admin.js";
import { normalizeAccountIdsParam } from "../../api/admin/inboxSearch.js";
import * as i18nMod from "../../i18n/index.js";
import * as fmtMod from "../../utils/format.js";

const i18n = typeof i18nMod !== "undefined" && typeof i18nMod.useI18n === "function" ? i18nMod.useI18n() : null;
const t = (key, params = {}, fallback = "") => (i18n ? i18n.t(key, params, fallback) : fallback || key);
const formatNum = (val) => (typeof fmtMod !== "undefined" && typeof fmtMod.formatNumber === "function" ? fmtMod.formatNumber(val) : String(val ?? 0));

const props = defineProps({
  modelValue: { type: Array, default: () => [] },
  accounts: { type: Array, default: null },
  disabled: { type: Boolean, default: false },
  placeholder: { type: String, default: "" },
});

const emit = defineEmits(["update:modelValue", "change"]);

const resolvedPlaceholder = computed(() =>
  !props.placeholder || props.placeholder === "全部主号"
    ? t("inboxSec.accountSelect.placeholder")
    : props.placeholder,
);

const remoteAccounts = ref([]);
const loadingAccounts = ref(false);
const loadedOnce = ref(false);
const filterKeyword = ref("");
let loadAbortController = null;
let isAlive = true;

const normalizedSelectedIds = computed(() => normalizeAccountIdsParam(props.modelValue));

const availableAccounts = computed(() => {
  const raw = Array.isArray(props.accounts) ? props.accounts : remoteAccounts.value;
  return raw
    .filter((item) => item && Number.isFinite(Number(item.id)) && Number(item.id) >= 1)
    .map((item) => ({
      ...item,
      id: Math.trunc(Number(item.id)),
      email: String(item.email || item.appleLoginId || item.apple_login_id || "").trim(),
      name: String(item.name || item.remark || "").trim(),
      mailboxType: String(item.mailboxType || item.mailbox_type || "icloud").trim(),
      emailSuffix: String(item.emailSuffix || item.email_suffix || "").trim(),
      enabled: item.enabled !== false,
    }));
});

function formatAccountPrimaryLabel(acc) {
  if (!acc) return "";
  if (acc.mailboxType === "custom" && acc.emailSuffix) return `@${acc.emailSuffix.replace(/^@+/, "")}`;
  return acc.email || t("inboxSec.accountSelect.accountFallback", { id: acc.id });
}

const filteredOptions = computed(() => {
  const q = filterKeyword.value.trim().toLowerCase();
  if (!q) return availableAccounts.value;
  return availableAccounts.value.filter((acc) => {
    const label = formatAccountPrimaryLabel(acc).toLowerCase();
    return label.includes(q) || acc.name.toLowerCase().includes(q) || String(acc.id).includes(q);
  });
});

function handleFilterMethod(query = "") {
  filterKeyword.value = String(query ?? "");
}

function emitNormalized(nextIds) {
  const clean = normalizeAccountIdsParam(nextIds);
  emit("update:modelValue", clean);
  emit("change", clean);
}

function handleSelectionChange(nextValue) {
  emitNormalized(Array.isArray(nextValue) ? nextValue : nextValue == null ? [] : [nextValue]);
}

function selectSingleAccount(accountId) {
  emitNormalized([accountId]);
}

function selectAllAccounts() {
  filterKeyword.value = "";
  emitNormalized([]);
}

async function loadAccountOptions() {
  if (!isAlive || Array.isArray(props.accounts) || loadingAccounts.value) return;
  loadAbortController?.abort();
  const controller = new AbortController();
  loadAbortController = controller;
  loadingAccounts.value = true;
  try {
    const page = await getAccountPage({ limit: 200, offset: 0, signal: controller.signal });
    if (!isAlive || loadAbortController !== controller) return;
    remoteAccounts.value = Array.isArray(page?.items) ? page.items : [];
    loadedOnce.value = true;
  } catch { /* retry on next open */ } finally {
    if (loadAbortController === controller) {
      loadAbortController = null;
      loadingAccounts.value = false;
    }
  }
}

function handleVisibleChange(visible) {
  if (!visible) { filterKeyword.value = ""; return; }
  if (!loadedOnce.value && !Array.isArray(props.accounts)) void loadAccountOptions();
}

onMounted(() => { if (!Array.isArray(props.accounts)) void loadAccountOptions(); });
onBeforeUnmount(() => { isAlive = false; loadAbortController?.abort(); loadAbortController = null; });

defineExpose({ normalizedSelectedIds, selectSingleAccount, selectAllAccounts, handleSelectionChange, loadAccountOptions });
</script>

<style scoped>
.inbox-account-multiselect { width: 240px; flex: 0 0 240px; min-width: 0; font-variant-numeric: tabular-nums lining-nums; }
.inbox-account-multiselect__control { width: 100%; }
.inbox-account-multiselect__header { display: flex; align-items: center; justify-content: space-between; gap: 8px; padding: 2px 4px; font-size: 12px; color: var(--text-secondary); }
.inbox-account-multiselect__summary { font-weight: 560; }
.inbox-account-option { display: flex; flex-direction: column; gap: 2px; padding: 2px 0; line-height: 1.35; }
.inbox-account-option__main { display: flex; align-items: center; justify-content: space-between; gap: 8px; }
.inbox-account-option__email { font-size: 12px; font-weight: 600; color: var(--text); overflow: hidden; text-overflow: ellipsis; white-space: nowrap; }
.inbox-account-option__status { flex: 0 0 auto; font-size: 11px; color: var(--success); }
.inbox-account-option__status.is-disabled { color: var(--warning); }
.inbox-account-option__note { font-size: 11px; color: var(--text-muted); overflow: hidden; text-overflow: ellipsis; white-space: nowrap; }
@media (max-width: 720px) { .inbox-account-multiselect { width: 100%; flex: 1 1 auto; } }
</style>
