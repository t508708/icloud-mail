<template>
  <el-dialog
    append-to-body
    :model-value="modelValue"
    :title="t('accountsSec.batchCreate.title')"
    width="min(940px, calc(100vw - 20px))"
    class="account-batch-create-dialog"
    destroy-on-close
    :show-close="!busy"
    :close-on-click-modal="!busy"
    :close-on-press-escape="!busy"
    @update:model-value="handleVisibleChange"
  >
    <div class="batch-create-body">
      <template v-if="importResult">
        <div class="batch-result-header lg-crystal-subrow">
          <div class="batch-result-header__title">
            <strong>{{ t("accountsSec.batchCreate.resultTitle") }}</strong>
          </div>
          <div class="batch-summary-badges">
            <el-tag type="info" effect="plain" disable-transitions>
              {{ t("accountsSec.batchCreate.resultRequested", { n: formatNumber(importResult.requested) }) }}
            </el-tag>
            <el-tag type="success" effect="plain" disable-transitions>
              {{ t("accountsSec.batchCreate.resultCreated", { n: formatNumber(importResult.created) }) }}
            </el-tag>
            <el-tag v-if="importResult.skipped > 0" type="warning" effect="plain" disable-transitions>
              {{ t("accountsSec.batchCreate.resultSkipped", { n: formatNumber(importResult.skipped) }) }}
            </el-tag>
            <el-tag v-if="importResult.failed > 0" type="danger" effect="plain" disable-transitions>
              {{ t("accountsSec.batchCreate.resultFailed", { n: formatNumber(importResult.failed) }) }}
            </el-tag>
          </div>
        </div>

        <div class="batch-result-list" role="region" :aria-label="t('accountsSec.batchCreate.resultTitle')">
          <div
            v-for="(item, idx) in importResult.results"
            :key="`res-${idx}-${item.email}`"
            class="batch-result-row lg-crystal-subrow"
          >
            <div class="batch-result-row__main">
              <span class="batch-line-chip tabular-nums">#{{ resolveResultLineNo(item, idx) }}</span>
              <strong class="batch-result-row__email" :title="item.email">{{ item.email || "-" }}</strong>
              <el-tag
                size="small"
                :type="item.accountRole === 'member' ? 'warning' : 'info'"
                effect="plain"
                disable-transitions
              >
                {{ item.accountRole === "member" ? t("accountsSec.roles.member") : t("accountsSec.roles.primary") }}
              </el-tag>
            </div>
            <div class="batch-result-row__status">
              <el-tag size="small" :type="resolveServerStatusTagType(item)" effect="plain" disable-transitions>
                {{ resolveServerStatusLabel(item, true) }}
              </el-tag>
              <small v-if="resolveServerStatusDetail(item)" class="batch-result-row__detail">
                {{ resolveServerStatusDetail(item) }}
              </small>
            </div>
          </div>
        </div>
      </template>

      <template v-else>
        <RequestAlert v-if="requestError" :error="requestError" closable @close="requestError = null" />

        <div class="batch-role-switcher">
          <el-segmented
            v-model="defaults.accountRole"
            :options="roleSegmentOptions"
            :disabled="busy"
            block
            @change="handleDefaultRoleChange"
          />
          <p v-if="defaults.accountRole === 'member'" class="batch-inline-hint batch-inline-hint--accent">
            {{ t("accountsSec.batchCreate.roleMemberTip") }}
          </p>
        </div>

        <div class="batch-config-card lg-crystal-subrow">
          <div class="batch-config-grid">
            <div class="batch-field">
              <label class="batch-field__label">{{ t("accountsSec.batchCreate.enabledLabel") }}</label>
              <el-select v-model="defaults.enabled" :disabled="busy" @change="handleDefaultEnabledChange">
                <el-option :label="t('accountsSec.batchCreate.enabledActive')" :value="true" />
                <el-option :label="t('accountsSec.batchCreate.enabledDisabled')" :value="false" />
              </el-select>
              <small class="batch-field__hint">{{ t("accountsSec.batchCreate.enabledHint") }}</small>
            </div>

            <div class="batch-field">
              <label class="batch-field__label">{{ t("accountsSec.batchCreate.receiveModeLabel") }}</label>
              <el-select v-model="defaults.receiveMode" :disabled="busy" @change="handleDefaultReceiveModeChange">
                <el-option :label="t('accountsSec.batchCreate.receiveModeNative')" value="apple_native" />
                <el-option :label="t('accountsSec.batchCreate.receiveModeNone')" value="none" />
                <el-option :label="t('accountsSec.batchCreate.receiveModeWebmail')" value="webmail" />
                <el-option :label="t('accountsSec.batchCreate.receiveModeImap')" value="imap" />
              </el-select>
            </div>

            <div class="batch-field">
              <label class="batch-field__label">{{ t("accountsSec.batchCreate.regionLabel") }}</label>
              <el-select v-model="defaults.region" :disabled="busy" @change="handleDefaultRegionChange">
                <el-option :label="t('accountsSec.batchCreate.regionGlobal')" value="global" />
                <el-option :label="t('accountsSec.batchCreate.regionCn')" value="cn" />
              </el-select>
            </div>

            <div class="batch-field">
              <label class="batch-field__label">{{ t("accountsSec.batchCreate.duplicatePolicyLabel") }}</label>
              <el-select v-model="onDuplicate" :disabled="busy" @change="markDryRunStale">
                <el-option :label="t('accountsSec.batchCreate.duplicateSkip')" value="skip" />
                <el-option :label="t('accountsSec.batchCreate.duplicateAbort')" value="abort" />
              </el-select>
            </div>
          </div>

          <div class="batch-proxy-grid">
            <div class="batch-field">
              <label class="batch-field__label">{{ t("accountsSec.batchCreate.proxyEndpointLabel") }}</label>
              <el-input
                v-model="defaults.proxyEndpoint"
                clearable
                :disabled="busy"
                :placeholder="t('accountsSec.batchCreate.proxyEndpointPlaceholder')"
                @input="markDryRunStale"
              />
            </div>
            <div class="batch-field">
              <label class="batch-field__label">{{ t("accountsSec.batchCreate.proxyUpstreamLabel") }}</label>
              <el-input
                v-model="defaults.proxyUpstream"
                clearable
                :disabled="busy"
                :placeholder="t('accountsSec.batchCreate.proxyUpstreamPlaceholder')"
                @input="markDryRunStale"
              />
            </div>
          </div>
          <p v-if="proxyValidationWarning" class="batch-inline-hint batch-inline-hint--warn">
            {{ proxyValidationWarning }}
          </p>

          <div class="batch-autologin-box">
            <el-checkbox
              v-model="defaults.autoLoginEnabled"
              :disabled="busy"
              @change="markDryRunStale"
            >
              {{ t("accountsSec.batchCreate.autoLoginCheckbox") }}
            </el-checkbox>
            <p class="batch-inline-hint">
              {{ t("accountsSec.batchCreate.autoLoginHint") }}
            </p>
            <p v-if="autoLoginMissingPasswordCount > 0" class="batch-inline-hint batch-inline-hint--warn">
              {{ t("accountsSec.batchCreate.autoLoginMissingPasswordWarn", { count: autoLoginMissingPasswordCount }) }}
            </p>
          </div>
        </div>

        <div class="batch-input-section">
          <div class="batch-section-head">
            <label class="batch-field__label" for="account-batch-textarea">
              {{ t("accountsSec.batchCreate.inputLabel") }}
            </label>
            <span v-if="parsedRows.length > 0" class="batch-count-pill tabular-nums">
              {{ t("accountsSec.batchCreate.parsedCountBadge", { count: formatNumber(parsedRows.length) }) }}
            </span>
          </div>
          <p class="batch-inline-hint">{{ t("accountsSec.batchCreate.inputFormatHint") }}</p>
          <el-input
            id="account-batch-textarea"
            v-model="rawText"
            type="textarea"
            :rows="5"
            resize="vertical"
            :disabled="busy"
            :placeholder="t('accountsSec.batchCreate.inputPlaceholder')"
          />

          <div class="batch-input-actions">
            <el-button
              type="primary"
              plain
              :icon="Search"
              :loading="dryRunning"
              :disabled="busy || (!rawText.trim() && parsedRows.length === 0)"
              @click="handleParseAndDryRun"
            >
              {{ t("accountsSec.batchCreate.parsePreviewBtn") }}
            </el-button>
            <el-button
              plain
              :disabled="busy || !rawText.trim()"
              @click="parseRawTextToRows({ force: true })"
            >
              {{ t("accountsSec.batchCreate.parseLocalOnlyBtn") }}
            </el-button>
            <el-button
              text
              :disabled="busy || (!rawText && parsedRows.length === 0)"
              @click="handleClearInput"
            >
              {{ t("accountsSec.batchCreate.clearInputBtn") }}
            </el-button>
          </div>

          <el-alert
            v-if="parsedRows.length > ACCOUNT_BATCH_MAX_ITEMS"
            type="error"
            show-icon
            :closable="false"
            :title="t('accountsSec.batchCreate.overLimitWarn', { count: parsedRows.length, max: ACCOUNT_BATCH_MAX_ITEMS })"
          />
        </div>

        <div v-if="parsedRows.length > 0" class="batch-preview-section">
          <div class="batch-preview-head">
            <strong>{{ t("accountsSec.batchCreate.previewTitle") }}</strong>
            <div class="batch-summary-badges">
              <el-tag size="small" type="info" effect="plain" disable-transitions>
                {{ t("accountsSec.batchCreate.summaryTotal", { n: formatNumber(previewStats.total) }) }}
              </el-tag>
              <el-tag size="small" type="success" effect="plain" disable-transitions>
                {{ t("accountsSec.batchCreate.summaryReady", { n: formatNumber(previewStats.ready) }) }}
              </el-tag>
              <el-tag v-if="previewStats.skipped > 0" size="small" type="warning" effect="plain" disable-transitions>
                {{ t("accountsSec.batchCreate.summarySkipped", { n: formatNumber(previewStats.skipped) }) }}
              </el-tag>
              <el-tag v-if="previewStats.errors > 0" size="small" type="danger" effect="plain" disable-transitions>
                {{ t("accountsSec.batchCreate.summaryErrors", { n: formatNumber(previewStats.errors) }) }}
              </el-tag>
            </div>
          </div>

          <p v-if="dryRunStale && hasDryRunSnapshot" class="batch-inline-hint batch-inline-hint--warn">
            {{ t("accountsSec.batchCreate.previewStaleTip") }}
          </p>

          <div class="batch-preview-table" role="region" :aria-label="t('accountsSec.batchCreate.previewTitle')">
            <div class="batch-preview-table__header" aria-hidden="true">
              <span>{{ t("accountsSec.batchCreate.colLine") }}</span>
              <span>{{ t("accountsSec.batchCreate.colAccount") }}</span>
              <span>{{ t("accountsSec.batchCreate.colRole") }}</span>
              <span>{{ t("accountsSec.batchCreate.colEnabled") }}</span>
              <span>{{ t("accountsSec.batchCreate.colStatus") }}</span>
              <span>{{ t("accountsSec.batchCreate.colAction") }}</span>
            </div>

            <div
              v-for="(row, idx) in parsedRows"
              :key="row.id"
              class="batch-preview-row lg-crystal-subrow"
              :class="{
                'is-error': resolveRowBadgeMeta(row).tone === 'danger',
                'is-warning': resolveRowBadgeMeta(row).tone === 'warning',
              }"
            >
              <div class="batch-preview-cell batch-preview-cell--line">
                <span class="batch-line-chip tabular-nums">#{{ row.lineNo }}</span>
              </div>

              <div class="batch-preview-cell batch-preview-cell--account">
                <el-input
                  v-model="row.email"
                  size="small"
                  :disabled="busy"
                  :placeholder="t('accountsSec.batchCreate.emailPlaceholder')"
                  @input="handleRowEmailInput(idx)"
                />
                <div class="batch-row-meta">
                  <span v-if="row.name" class="batch-meta-chip" :title="row.name">{{ row.name }}</span>
                  <span class="batch-meta-chip">{{ row.region.toUpperCase() }}</span>
                  <span class="batch-meta-chip" :class="{ 'batch-meta-chip--ok': Boolean(row.password) }">
                    {{ row.password ? t("accountsSec.batchCreate.passwordSavedBadge") : t("accountsSec.batchCreate.noPasswordBadge") }}
                  </span>
                  <span v-if="row.proxyEndpoint" class="batch-meta-chip" :title="row.proxyEndpoint">
                    {{ t("accountsSec.batchCreate.proxyBadge") }}
                  </span>
                </div>
              </div>

              <div class="batch-preview-cell batch-preview-cell--role">
                <el-select
                  v-model="row.accountRole"
                  size="small"
                  :disabled="busy"
                  @change="handleRowFieldMutation(idx)"
                >
                  <el-option :label="t('accountsSec.roles.primary')" value="primary" />
                  <el-option :label="t('accountsSec.roles.member')" value="member" />
                </el-select>
              </div>

              <div class="batch-preview-cell batch-preview-cell--enabled">
                <el-switch
                  v-model="row.enabled"
                  size="small"
                  :disabled="busy"
                  @change="handleRowFieldMutation(idx)"
                />
              </div>

              <div class="batch-preview-cell batch-preview-cell--status">
                <el-tag
                  size="small"
                  :type="resolveRowBadgeMeta(row).tone"
                  effect="plain"
                  disable-transitions
                >
                  {{ resolveRowBadgeMeta(row).label }}
                </el-tag>
                <small v-if="resolveRowBadgeMeta(row).detail" class="batch-status-detail">
                  {{ resolveRowBadgeMeta(row).detail }}
                </small>
              </div>

              <div class="batch-preview-cell batch-preview-cell--action">
                <el-button
                  link
                  type="danger"
                  :icon="Delete"
                  :disabled="busy"
                  :aria-label="t('accountsSec.batchCreate.removeRowAria', { line: row.lineNo })"
                  @click="removePreviewRow(idx)"
                />
              </div>
            </div>
          </div>
        </div>
      </template>
    </div>

    <template #footer>
      <div class="batch-dialog-footer">
        <template v-if="importResult">
          <el-button
            v-if="failedResultItems.length > 0"
            plain
            :icon="CopyDocument"
            @click="copyFailedResults"
          >
            {{ t("accountsSec.batchCreate.copyFailedBtn", { count: failedResultItems.length }) }}
          </el-button>
          <span class="batch-dialog-footer__spacer" />
          <el-button plain @click="resetForAnotherImport">
            {{ t("accountsSec.batchCreate.importMoreBtn") }}
          </el-button>
          <el-button type="primary" @click="closeDialog">
            {{ t("accountsSec.batchCreate.closeBtn") }}
          </el-button>
        </template>

        <template v-else>
          <el-button :disabled="busy" @click="closeDialog">
            {{ t("accountsSec.batchCreate.cancelBtn") }}
          </el-button>
          <el-button
            type="primary"
            :icon="Upload"
            :loading="submitting"
            :disabled="!canSubmitImport"
            @click="handleConfirmImport"
          >
            {{
              submitting
                ? t("accountsSec.batchCreate.importingBtn")
                : previewStats.ready > 0
                  ? t("accountsSec.batchCreate.confirmImportBtn", { count: formatNumber(previewStats.ready) })
                  : t("accountsSec.batchCreate.confirmImportPlainBtn")
            }}
          </el-button>
        </template>
      </div>
    </template>
  </el-dialog>
</template>

<script setup>
import { CopyDocument, Delete, Search, Upload } from "@element-plus/icons-vue";
import { ElMessage } from "element-plus";
import { computed, onBeforeUnmount, reactive, ref, watch } from "vue";

import { batchCreateAccounts } from "../../api/admin.js";
import { useI18n } from "../../i18n/index.js";
import { useAuth } from "../../stores/auth.js";
import {
  ACCOUNT_BATCH_MAX_ITEMS,
  buildBatchCreatePayload,
  isProxyEndpointToken,
  normalizeBatchEmail,
  parseAccountBatchText,
  validateBatchRows,
} from "../../utils/accountBatchParser.js";
import { copyText } from "../../utils/clipboard.js";
import { showRequestError, successMessage } from "../../utils/feedback.js";
import { formatNumber } from "../../utils/format.js";
import RequestAlert from "../RequestAlert.vue";

const props = defineProps({
  modelValue: { type: Boolean, default: false },
  defaultRole: { type: String, default: "primary" },
});

const emit = defineEmits(["update:modelValue", "completed"]);

const { t } = useI18n();
const auth = useAuth();

const defaults = reactive({
  accountRole: props.defaultRole === "member" ? "member" : "primary",
  enabled: true,
  receiveMode: "apple_native",
  region: "global",
  proxyEndpoint: "",
  proxyUpstream: "",
  autoLoginEnabled: false,
});

const onDuplicate = ref("skip");
const rawText = ref("");
const lastParsedRawText = ref("");
const parsedRows = ref([]);
const dryRunByRowId = ref(new Map());
const hasDryRunSnapshot = ref(false);
const dryRunStale = ref(false);
const dryRunning = ref(false);
const submitting = ref(false);
const requestError = ref(null);
const importResult = ref(null);
const submittedRowSnapshot = ref([]);

let prevDefaultRole = defaults.accountRole;
let prevDefaultEnabled = defaults.enabled;
let prevDefaultReceiveMode = defaults.receiveMode;
let prevDefaultRegion = defaults.region;
let parseDebounceTimer = null;

const busy = computed(() => dryRunning.value || submitting.value);

const roleSegmentOptions = computed(() => [
  { label: t("accountsSec.batchCreate.rolePrimaryOption"), value: "primary" },
  { label: t("accountsSec.batchCreate.roleMemberOption"), value: "member" },
]);

const proxyValidationWarning = computed(() => {
  const endpoint = String(defaults.proxyEndpoint || "").trim();
  const upstream = String(defaults.proxyUpstream || "").trim();
  if (endpoint && !isProxyEndpointToken(endpoint)) {
    return t("accountsSec.batchCreate.clientErrInvalidProxy");
  }
  if (upstream && !isProxyEndpointToken(upstream)) {
    return t("accountsSec.batchCreate.clientErrInvalidProxy");
  }
  if (upstream && !endpoint && !parsedRows.value.some((r) => Boolean(String(r.proxyEndpoint || "").trim()))) {
    return t("accountsSec.batchCreate.proxyUpstreamNeedEndpoint");
  }
  return "";
});

const autoLoginMissingPasswordCount = computed(() => {
  if (!defaults.autoLoginEnabled) return 0;
  return parsedRows.value.filter((row) => !String(row.password || "").trim()).length;
});

function clearParseDebounce() {
  if (parseDebounceTimer !== null) {
    clearTimeout(parseDebounceTimer);
    parseDebounceTimer = null;
  }
}

function clearSecrets() {
  rawText.value = "";
  lastParsedRawText.value = "";
  parsedRows.value = [];
  submittedRowSnapshot.value = [];
  dryRunByRowId.value = new Map();
  hasDryRunSnapshot.value = false;
  dryRunStale.value = false;
}

function resetStateForOpen() {
  clearParseDebounce();
  const initialRole = props.defaultRole === "member" ? "member" : "primary";
  defaults.accountRole = initialRole;
  defaults.enabled = initialRole === "member" ? false : true;
  defaults.receiveMode = initialRole === "member" ? "none" : "apple_native";
  defaults.region = "global";
  defaults.proxyEndpoint = "";
  defaults.proxyUpstream = "";
  defaults.autoLoginEnabled = false;
  prevDefaultRole = defaults.accountRole;
  prevDefaultEnabled = defaults.enabled;
  prevDefaultReceiveMode = defaults.receiveMode;
  prevDefaultRegion = defaults.region;
  onDuplicate.value = "skip";
  requestError.value = null;
  importResult.value = null;
  clearSecrets();
}

watch(
  () => props.modelValue,
  (open) => {
    if (open) {
      resetStateForOpen();
    } else {
      clearParseDebounce();
      clearSecrets();
    }
  },
);

watch(rawText, (next) => {
  if (!props.modelValue || importResult.value) return;
  clearParseDebounce();
  if (!String(next || "").trim()) {
    parsedRows.value = [];
    lastParsedRawText.value = "";
    dryRunByRowId.value = new Map();
    hasDryRunSnapshot.value = false;
    dryRunStale.value = false;
    return;
  }
  parseDebounceTimer = setTimeout(() => {
    parseDebounceTimer = null;
    parseRawTextToRows({ force: true });
  }, 240);
});

onBeforeUnmount(() => {
  clearParseDebounce();
  clearSecrets();
});

function markDryRunStale() {
  if (hasDryRunSnapshot.value) {
    dryRunStale.value = true;
  }
}

function handleDefaultRoleChange(nextRole) {
  if (parsedRows.value.length > 0) {
    parsedRows.value = parsedRows.value.map((row) =>
      row.accountRole === prevDefaultRole ? { ...row, accountRole: nextRole } : row,
    );
  }
  prevDefaultRole = nextRole;
  markDryRunStale();
}

function handleDefaultEnabledChange(nextEnabled) {
  if (parsedRows.value.length > 0) {
    parsedRows.value = parsedRows.value.map((row) =>
      row.enabled === prevDefaultEnabled ? { ...row, enabled: Boolean(nextEnabled) } : row,
    );
  }
  prevDefaultEnabled = Boolean(nextEnabled);
  markDryRunStale();
}

function handleDefaultReceiveModeChange(nextMode) {
  if (parsedRows.value.length > 0) {
    parsedRows.value = parsedRows.value.map((row) =>
      row.receiveMode === prevDefaultReceiveMode ? { ...row, receiveMode: nextMode } : row,
    );
  }
  prevDefaultReceiveMode = nextMode;
  markDryRunStale();
}

function handleDefaultRegionChange(nextRegion) {
  if (parsedRows.value.length > 0) {
    parsedRows.value = parsedRows.value.map((row) =>
      row.region === prevDefaultRegion ? { ...row, region: nextRegion } : row,
    );
  }
  prevDefaultRegion = nextRegion;
  markDryRunStale();
}

function parseRawTextToRows({ force = false } = {}) {
  clearParseDebounce();
  if (!force && parsedRows.value.length > 0 && rawText.value === lastParsedRawText.value) {
    return parsedRows.value;
  }
  const rows = parseAccountBatchText(rawText.value, {
    accountRole: defaults.accountRole,
    enabled: defaults.enabled,
    region: defaults.region,
    receiveMode: defaults.receiveMode,
  });
  parsedRows.value = rows;
  lastParsedRawText.value = rawText.value;
  dryRunByRowId.value = new Map();
  hasDryRunSnapshot.value = false;
  dryRunStale.value = false;
  requestError.value = null;
  return rows;
}

function handleClearInput() {
  clearParseDebounce();
  requestError.value = null;
  clearSecrets();
}

function handleRowEmailInput(index) {
  const target = parsedRows.value[index];
  if (!target) return;
  const next = parsedRows.value.map((row, idx) =>
    idx === index ? { ...row, _parseError: "" } : row,
  );
  parsedRows.value = validateBatchRows(next);
  const nextDry = new Map(dryRunByRowId.value);
  nextDry.delete(target.id);
  dryRunByRowId.value = nextDry;
  markDryRunStale();
}

function handleRowFieldMutation(index) {
  const target = parsedRows.value[index];
  if (!target) return;
  const nextDry = new Map(dryRunByRowId.value);
  nextDry.delete(target.id);
  dryRunByRowId.value = nextDry;
  markDryRunStale();
}

function removePreviewRow(index) {
  const target = parsedRows.value[index];
  if (!target) return;
  const remaining = parsedRows.value.filter((_, idx) => idx !== index);
  parsedRows.value = validateBatchRows(remaining);
  const nextDry = new Map(dryRunByRowId.value);
  nextDry.delete(target.id);
  dryRunByRowId.value = nextDry;
  markDryRunStale();
}

function translateClientError(code) {
  switch (code) {
    case "missing_email":
      return t("accountsSec.batchCreate.clientErrMissingEmail");
    case "invalid_email":
      return t("accountsSec.batchCreate.clientErrInvalidEmail");
    case "too_many_columns":
      return t("accountsSec.batchCreate.clientErrTooManyColumns");
    case "invalid_region":
      return t("accountsSec.batchCreate.clientErrInvalidRegion");
    case "invalid_proxy":
      return t("accountsSec.batchCreate.clientErrInvalidProxy");
    case "invalid_fourth_column":
      return t("accountsSec.batchCreate.clientErrInvalidFourthCol");
    default:
      return code || "";
  }
}

function translateServerCode(code) {
  switch (String(code || "").toUpperCase()) {
    case "DUPLICATE_IN_BATCH":
      return t("accountsSec.batchCreate.serverErrDuplicateInBatch");
    case "ACCOUNT_EXISTS":
      return t("accountsSec.batchCreate.serverErrAccountExists");
    case "ALIAS_CONFLICT":
      return t("accountsSec.batchCreate.serverErrAliasConflict");
    case "FORBIDDEN":
    case "APPROVE_SIGNIN_FORBIDDEN":
      return t("accountsSec.batchCreate.serverErrApproveSigninForbidden");
    default:
      return "";
  }
}

function resolveServerStatusTagType(item) {
  const st = String(item?.status || "").toLowerCase();
  if (st === "created" || st === "ready" || st === "ok") return "success";
  if (st === "skipped" || st === "duplicate") return "warning";
  return "danger";
}

function resolveServerStatusLabel(item, committed = false) {
  const st = String(item?.status || "").toLowerCase();
  if (st === "created") return t("accountsSec.batchCreate.statusCreated");
  if (st === "ready" || st === "ok") return t("accountsSec.batchCreate.statusReady");
  if (st === "skipped" || st === "duplicate") {
    return committed
      ? t("accountsSec.batchCreate.statusSkippedDone")
      : t("accountsSec.batchCreate.statusSkipped");
  }
  return t("accountsSec.batchCreate.statusError");
}

function resolveServerStatusDetail(item) {
  const msg = String(item?.message || "").trim();
  const translated = translateServerCode(item?.code);
  if (msg) return msg;
  if (translated) return translated;
  return item?.code || "";
}

function resolveRowBadgeMeta(row) {
  const serverItem = dryRunByRowId.value.get(row.id);
  if (row.clientError) {
    return {
      tone: "danger",
      label: t("accountsSec.batchCreate.statusError"),
      detail: translateClientError(row.clientError),
    };
  }
  if (serverItem) {
    return {
      tone: resolveServerStatusTagType(serverItem),
      label: resolveServerStatusLabel(serverItem, false),
      detail: resolveServerStatusDetail(serverItem),
    };
  }
  if (row.duplicateInBatch) {
    return {
      tone: onDuplicate.value === "abort" ? "danger" : "warning",
      label:
        onDuplicate.value === "abort"
          ? t("accountsSec.batchCreate.statusDuplicate")
          : t("accountsSec.batchCreate.statusSkipped"),
      detail: t("accountsSec.batchCreate.serverErrDuplicateInBatch"),
    };
  }
  return {
    tone: "info",
    label: t("accountsSec.batchCreate.statusPending"),
    detail: "",
  };
}

const previewStats = computed(() => {
  let ready = 0;
  let skipped = 0;
  let errors = 0;
  for (const row of parsedRows.value) {
    const meta = resolveRowBadgeMeta(row);
    if (meta.tone === "danger") {
      errors += 1;
    } else if (meta.tone === "warning") {
      skipped += 1;
    } else {
      ready += 1;
    }
  }
  return {
    total: parsedRows.value.length,
    ready,
    skipped,
    errors,
  };
});

const canSubmitImport = computed(() => {
  if (busy.value) return false;
  if (parsedRows.value.length === 0 || parsedRows.value.length > ACCOUNT_BATCH_MAX_ITEMS) return false;
  if (proxyValidationWarning.value) return false;
  if (onDuplicate.value === "abort" && (previewStats.value.errors > 0 || previewStats.value.skipped > 0)) {
    return false;
  }
  return previewStats.value.ready > 0;
});

function applyServerResultsToRows(rows, results = []) {
  const mapped = new Map();
  const byEmailFallback = new Map();
  for (const item of results) {
    const idx = Number(item?.index);
    if (Number.isInteger(idx) && idx >= 0 && idx < rows.length) {
      mapped.set(rows[idx].id, item);
      continue;
    }
    const emailKey = normalizeBatchEmail(item?.email);
    if (emailKey && !byEmailFallback.has(emailKey)) {
      byEmailFallback.set(emailKey, item);
    }
  }
  for (const row of rows) {
    if (!mapped.has(row.id)) {
      const fallback = byEmailFallback.get(normalizeBatchEmail(row.email));
      if (fallback) mapped.set(row.id, fallback);
    }
  }
  dryRunByRowId.value = mapped;
  hasDryRunSnapshot.value = true;
  dryRunStale.value = false;
}

function buildPayloadFromRows(rows, dryRun) {
  return buildBatchCreatePayload({
    rows,
    defaults: {
      accountRole: defaults.accountRole,
      enabled: defaults.enabled,
      receiveMode: defaults.receiveMode,
      region: defaults.region,
      proxyEndpoint: defaults.proxyEndpoint,
      proxyUpstream: defaults.proxyUpstream,
      autoLoginEnabled: defaults.autoLoginEnabled,
    },
    onDuplicate: onDuplicate.value,
    dryRun,
  });
}

async function handleParseAndDryRun() {
  if (busy.value) return;
  const rows = parseRawTextToRows({ force: false });
  if (!rows.length) {
    ElMessage.warning(t("accountsSec.batchCreate.emptyInputWarn"));
    return;
  }
  if (rows.length > ACCOUNT_BATCH_MAX_ITEMS) {
    ElMessage.warning(
      t("accountsSec.batchCreate.overLimitWarn", {
        count: rows.length,
        max: ACCOUNT_BATCH_MAX_ITEMS,
      }),
    );
    return;
  }
  if (proxyValidationWarning.value) {
    ElMessage.warning(proxyValidationWarning.value);
    return;
  }

  dryRunning.value = true;
  requestError.value = null;
  try {
    const payload = buildPayloadFromRows(rows, true);
    const res = await batchCreateAccounts(payload, auth.state.csrfToken);
    applyServerResultsToRows(rows, res.results);
    ElMessage.info(
      t("accountsSec.batchCreate.dryRunSuccessToast", {
        ready: formatNumber(res.ready),
        skipped: formatNumber(res.skipped),
        failed: formatNumber(res.failed),
      }),
    );
  } catch (error) {
    const detailResults = error?.details?.results;
    if (Array.isArray(detailResults) && detailResults.length > 0) {
      applyServerResultsToRows(rows, detailResults);
    }
    requestError.value = error;
    showRequestError(error);
  } finally {
    dryRunning.value = false;
  }
}

async function handleConfirmImport() {
  if (!canSubmitImport.value) return;
  const rows = parsedRows.value.map((r) => ({ ...r }));
  submitting.value = true;
  requestError.value = null;
  submittedRowSnapshot.value = rows;
  try {
    const payload = buildPayloadFromRows(rows, false);
    const res = await batchCreateAccounts(payload, auth.state.csrfToken);
    importResult.value = res;
    if (res.created > 0) {
      successMessage(
        t("accountsSec.batchCreate.importSuccessToast", {
          created: formatNumber(res.created),
        }),
      );
      emit("completed", res);
    } else if (res.skipped > 0 || res.failed > 0) {
      emit("completed", res);
    }
  } catch (error) {
    const detailResults = error?.details?.results;
    if (Array.isArray(detailResults) && detailResults.length > 0) {
      applyServerResultsToRows(parsedRows.value, detailResults);
    }
    requestError.value = error;
    if (onDuplicate.value === "abort" && (error?.status === 409 || error?.status === 400)) {
      ElMessage.warning(t("accountsSec.batchCreate.abortNotice"));
    } else {
      showRequestError(error);
    }
  } finally {
    submitting.value = false;
  }
}

function resolveResultLineNo(item, idx) {
  const itemIdx = Number(item?.index);
  const resolvedIdx = Number.isInteger(itemIdx) && itemIdx >= 0 ? itemIdx : idx;
  const snap = submittedRowSnapshot.value[resolvedIdx];
  return snap?.lineNo ?? resolvedIdx + 1;
}

const failedResultItems = computed(() => {
  if (!importResult.value?.results) return [];
  return importResult.value.results
    .map((item, idx) => ({ item, idx }))
    .filter(({ item }) => {
      const st = String(item?.status || "").toLowerCase();
      return st !== "created" && st !== "ready";
    });
});

async function copyFailedResults() {
  if (!failedResultItems.value.length) return;
  const lines = failedResultItems.value.map(({ item, idx }) => {
    const itemIdx = Number(item?.index);
    const resolvedIdx = Number.isInteger(itemIdx) && itemIdx >= 0 ? itemIdx : idx;
    const snap = submittedRowSnapshot.value[resolvedIdx];
    const reason = resolveServerStatusDetail(item);
    if (snap?.rawLine) {
      return reason ? `${snap.rawLine} # ${reason}` : snap.rawLine;
    }
    return reason ? `${item.email || ""} # ${reason}` : item.email || "";
  });
  const ok = await copyText(lines.join("\n"));
  if (ok) {
    successMessage(
      t("accountsSec.batchCreate.copiedFailedToast", { count: lines.length }),
    );
  } else {
    ElMessage.error(t("accountsSec.batchCreate.copyFailedError"));
  }
}

function resetForAnotherImport() {
  importResult.value = null;
  requestError.value = null;
  clearSecrets();
}

function handleVisibleChange(val) {
  if (busy.value) return;
  emit("update:modelValue", val);
}

function closeDialog() {
  if (busy.value) return;
  emit("update:modelValue", false);
}
</script>

<style scoped>
.batch-create-body {
  display: flex;
  flex-direction: column;
  gap: 14px;
  min-width: 0;
}

.batch-role-switcher {
  display: flex;
  flex-direction: column;
  gap: 6px;
}

.batch-config-card {
  display: flex;
  flex-direction: column;
  gap: 12px;
  padding: 14px;
  border-radius: 14px;
  border: 1px solid var(--border);
}

.batch-config-grid {
  display: grid;
  grid-template-columns: repeat(4, minmax(0, 1fr));
  gap: 10px 12px;
}

.batch-proxy-grid {
  display: grid;
  grid-template-columns: repeat(2, minmax(0, 1fr));
  gap: 10px 12px;
}

.batch-field {
  display: flex;
  flex-direction: column;
  gap: 4px;
  min-width: 0;
}

.batch-field__label {
  font-size: 12px;
  font-weight: 600;
  color: var(--text-secondary);
}

.batch-field__hint {
  font-size: 11.5px;
  line-height: 1.45;
  color: var(--text-muted, var(--text-secondary));
}

.batch-autologin-box {
  display: flex;
  flex-direction: column;
  gap: 4px;
  padding-top: 8px;
  border-top: 1px dashed var(--border);
}

.batch-inline-hint {
  margin: 0;
  font-size: 12px;
  line-height: 1.5;
  color: var(--text-secondary);
}

.batch-inline-hint--accent {
  color: var(--el-color-primary);
}

.batch-inline-hint--warn {
  color: var(--el-color-warning-dark-2, var(--el-color-warning));
}

.batch-input-section {
  display: flex;
  flex-direction: column;
  gap: 8px;
  min-width: 0;
}

.batch-section-head {
  display: flex;
  align-items: center;
  justify-content: space-between;
  gap: 8px;
  flex-wrap: wrap;
}

.batch-count-pill {
  padding: 2px 9px;
  border-radius: 999px;
  border: 1px solid var(--border);
  background: var(--el-fill-color-light);
  color: var(--text-secondary);
  font-size: 11.5px;
}

.batch-input-actions {
  display: flex;
  align-items: center;
  flex-wrap: wrap;
  gap: 8px;
}

.batch-preview-section {
  display: flex;
  flex-direction: column;
  gap: 8px;
  min-width: 0;
}

.batch-preview-head {
  display: flex;
  align-items: center;
  justify-content: space-between;
  gap: 8px;
  flex-wrap: wrap;
}

.batch-summary-badges {
  display: flex;
  align-items: center;
  flex-wrap: wrap;
  gap: 6px;
}

.batch-preview-table {
  display: flex;
  flex-direction: column;
  gap: 6px;
  max-height: 320px;
  overflow-y: auto;
  padding-right: 2px;
}

.batch-preview-table__header,
.batch-preview-row {
  display: grid;
  grid-template-columns: 44px minmax(200px, 1.8fr) 92px 58px minmax(140px, 1.2fr) 36px;
  align-items: center;
  gap: 8px;
}

.batch-preview-table__header {
  padding: 4px 10px;
  font-size: 11.5px;
  font-weight: 600;
  color: var(--text-secondary);
}

.batch-preview-row {
  padding: 8px 10px;
  border-radius: 10px;
  border: 1px solid var(--border);
}

.batch-preview-row.is-error {
  border-color: color-mix(in srgb, var(--el-color-danger) 42%, var(--border));
}

.batch-preview-row.is-warning {
  border-color: color-mix(in srgb, var(--el-color-warning) 42%, var(--border));
}

.batch-preview-cell {
  min-width: 0;
}

.batch-preview-cell--account {
  display: flex;
  flex-direction: column;
  gap: 4px;
}

.batch-preview-cell--enabled,
.batch-preview-cell--action {
  display: flex;
  justify-content: center;
}

.batch-preview-cell--status {
  display: flex;
  flex-direction: column;
  align-items: flex-start;
  gap: 3px;
}

.batch-row-meta {
  display: flex;
  align-items: center;
  flex-wrap: wrap;
  gap: 4px;
}

.batch-meta-chip {
  display: inline-flex;
  align-items: center;
  max-width: 150px;
  overflow: hidden;
  text-overflow: ellipsis;
  white-space: nowrap;
  padding: 1px 6px;
  border-radius: 6px;
  background: var(--el-fill-color-light);
  color: var(--text-secondary);
  font-size: 11px;
}

.batch-meta-chip--ok {
  color: var(--el-color-success-dark-2, var(--el-color-success));
}

.batch-line-chip {
  display: inline-flex;
  align-items: center;
  justify-content: center;
  padding: 2px 6px;
  border-radius: 6px;
  background: var(--el-fill-color-light);
  color: var(--text-secondary);
  font-size: 11px;
}

.batch-status-detail {
  font-size: 11px;
  line-height: 1.35;
  color: var(--text-secondary);
  word-break: break-word;
}

.batch-result-header {
  display: flex;
  align-items: center;
  justify-content: space-between;
  flex-wrap: wrap;
  gap: 10px;
  padding: 12px 14px;
  border-radius: 12px;
  border: 1px solid var(--border);
}

.batch-result-list {
  display: flex;
  flex-direction: column;
  gap: 6px;
  max-height: 360px;
  overflow-y: auto;
}

.batch-result-row {
  display: flex;
  align-items: center;
  justify-content: space-between;
  gap: 10px;
  padding: 9px 12px;
  border-radius: 10px;
  border: 1px solid var(--border);
}

.batch-result-row__main {
  display: flex;
  align-items: center;
  gap: 8px;
  min-width: 0;
  flex: 1 1 auto;
}

.batch-result-row__email {
  overflow: hidden;
  text-overflow: ellipsis;
  white-space: nowrap;
  font-size: 13px;
}

.batch-result-row__status {
  display: flex;
  flex-direction: column;
  align-items: flex-end;
  gap: 2px;
  flex: 0 1 auto;
  max-width: 48%;
  text-align: right;
}

.batch-result-row__detail {
  font-size: 11.5px;
  color: var(--text-secondary);
  word-break: break-word;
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

@media (max-width: 820px) {
  .batch-config-grid {
    grid-template-columns: repeat(2, minmax(0, 1fr));
  }
}

@media (max-width: 640px) {
  .batch-config-grid,
  .batch-proxy-grid {
    grid-template-columns: minmax(0, 1fr);
  }

  .batch-preview-table__header {
    display: none;
  }

  .batch-preview-row {
    grid-template-columns: minmax(0, 1fr) auto;
    gap: 8px;
  }

  .batch-preview-cell--line {
    grid-column: 1 / 2;
  }

  .batch-preview-cell--action {
    grid-column: 2 / 3;
    grid-row: 1 / 2;
    justify-content: flex-end;
  }

  .batch-preview-cell--account,
  .batch-preview-cell--status {
    grid-column: 1 / -1;
  }

  .batch-preview-cell--role {
    grid-column: 1 / 2;
  }

  .batch-preview-cell--enabled {
    grid-column: 2 / 3;
    justify-content: flex-end;
  }

  .batch-result-row {
    flex-direction: column;
    align-items: flex-start;
  }

  .batch-result-row__status {
    align-items: flex-start;
    max-width: 100%;
    text-align: left;
  }
}
</style>
