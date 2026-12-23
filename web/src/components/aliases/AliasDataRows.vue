<template>
  <template v-if="mode === 'cell' && column && row">
    <el-checkbox
      v-if="column.key === 'selection'"
      :model-value="isAliasSelected(row.id)"
      :disabled="selectionBusy"
      :data-selection-id="row.id"
      :data-selection-disabled="selectionBusy"
      :aria-label="t('aliasesSec.rows.selectRowAria', { address: row.address })"
      @change="emit('toggle-select', row, $event)"
    />
    <template v-else-if="column.key === 'address'">
      <div class="primary-stack">
        <div class="alias-address-line">
          <strong class="alias-address-text" :title="row.address">{{ row.address }}</strong>
          <CopyFeedbackButton
            :text="row.address"
            :label="t('common.copy', {}, '复制')"
            :copied-label="t('common.copied', {}, '已复制')"
            :aria-label="t('aliasesSec.rows.copyAddressAria', { address: row.address }, `复制 ${row.address}`)"
          />
        </div>
        <small
          :class="hasCleanNote(row.label) ? 'alias-note-text' : 'alias-note-placeholder'"
          :title="formatAliasNoteHoverTitle(row.label)"
        >{{ formatAliasNoteDisplay(row.label) }}</small>
      </div>
    </template>
    <template v-else-if="column.key === 'account'">
      <el-button
        class="account-link"
        link
        type="primary"
        @click="emit('open-account', row.accountId)"
      >
        {{ formatAliasAccountIdentity(row) || t("aliasesSec.rows.viewAccount") }}
      </el-button>
    </template>
    <template v-else-if="column.key === 'group'">
      <button
        type="button"
        class="alias-group-trigger alias-group-select"
        :class="{ 'is-loading': Boolean(movingAliasIds[row.id]) }"
        :disabled="!canManageGroups || Boolean(movingAliasIds[row.id])"
        :aria-busy="Boolean(movingAliasIds[row.id]) ? 'true' : undefined"
        :aria-label="t('aliasesSec.rows.selectGroupAria')"
        aria-haspopup="listbox"
        :aria-expanded="isPopoverOpenFor('group', row) ? 'true' : 'false'"
        :aria-controls="popoverControlId('group', row)"
        :data-group-value="row.groupId == null ? '' : String(row.groupId)"
        @click="emit('open-group-picker', row, $event)"
        @keydown="handleTriggerKeydown('open-group-picker', row, $event)"
      >
        <span class="alias-group-trigger__label">{{ row.groupId == null ? t("aliasesSec.rows.ungrouped") : resolveRowGroupLabel(row) }}</span>
        <span v-if="movingAliasIds[row.id]" class="alias-group-trigger__caret" aria-hidden="true">…</span>
        <svg v-else class="alias-group-trigger__caret" viewBox="0 0 12 12" width="12" height="12" aria-hidden="true">
          <path d="M2.5 4.5L6 8l3.5-3.5" fill="none" stroke="currentColor" stroke-width="1.5" stroke-linecap="round" stroke-linejoin="round" />
        </svg>
      </button>
    </template>
    <template v-else-if="column.key === 'lastAccessedAt'">
      <span
        class="tabular-nums"
        :class="{ 'alias-note-placeholder': !row.lastAccessedAt || formatTime(row.lastAccessedAt) === '-' }"
        :title="row.lastAccessedAt ? undefined : t('aliasesSec.rows.noApiCallHover')"
      >{{ formatLastAccessedDisplay(row.lastAccessedAt) }}</span>
    </template>
    <template v-else-if="column.key === 'latestReceivedAt'">
      <span
        class="tabular-nums"
        :class="{ 'alias-note-placeholder': !row.latestReceivedAt || formatTime(row.latestReceivedAt) === '-' }"
      >{{ formatLatestMailDisplay(row.latestReceivedAt) }}</span>
    </template>
    <template v-else-if="column.key === 'status'">
      <div class="alias-status-cell">
        <el-tag
          :type="resolveAliasStatusMeta(row).tagType"
          effect="plain"
          size="small"
          disable-transitions
        >
          {{ resolveAliasStatusMeta(row).label }}
        </el-tag>
        <small
          v-if="resolveAliasStatusMeta(row).poolSubnote"
          class="alias-pool-subnote"
          :title="resolveAliasStatusMeta(row).poolSubnoteHint"
        >
          {{ resolveAliasStatusMeta(row).poolSubnote }}
        </small>
        <small v-if="resolveAliasStatusMeta(row).timeCaption" class="alias-status-time tabular-nums">
          {{ resolveAliasStatusMeta(row).timeCaption }}
        </small>
      </div>
    </template>
    <template v-else-if="column.key === 'actions'">
      <div class="icon-action-row">
        <el-button
          v-if="!isAliasConfirmationPending(row)"
          size="small"
          type="primary"
          plain
          :icon="Message"
          @click="emit('open-inbox-drawer', row)"
        >
          {{ t("aliasesSec.rows.mailBtn") }}
        </el-button>
        <el-button
          v-if="isAliasExportable(row)"
          size="small"
          :icon="CopyDocument"
          :loading="Boolean(copyLoading[`${row.id}:otp`])"
          @click="copyAliasLine(row, ALIAS_EXPORT_OTP)"
        >
          {{ t("aliasesSec.rows.otpBtn") }}
        </el-button>
        <button
          type="button"
          class="el-button el-button--primary el-button--small is-link alias-more-trigger"
          aria-haspopup="menu"
          :aria-expanded="isPopoverOpenFor('more', row) ? 'true' : 'false'"
          :aria-controls="popoverControlId('more', row)"
          @click="emit('open-more-menu', row, $event)"
          @keydown="handleTriggerKeydown('open-more-menu', row, $event)"
        >
          <svg class="alias-more-trigger__icon" viewBox="0 0 16 16" width="14" height="14" aria-hidden="true">
            <circle cx="3" cy="8" r="1.35" fill="currentColor" />
            <circle cx="8" cy="8" r="1.35" fill="currentColor" />
            <circle cx="13" cy="8" r="1.35" fill="currentColor" />
          </svg>
          <span>{{ t("aliasesSec.rows.moreActionsBtn") }}</span>
        </button>
      </div>
    </template>
  </template>

  <div v-else-if="mode === 'mobile'" class="mobile-record-list" :aria-busy="loading">
    <article v-for="alias in aliases" :key="alias.id" class="mobile-record lg-crystal-card lg-conic-rim">
      <header class="mobile-record__header">
        <div class="mobile-alias-selection">
          <el-checkbox
            class="mobile-alias-selection__checkbox"
            :model-value="isAliasSelected(alias.id)"
            :disabled="selectionBusy"
            :data-selection-id="alias.id"
            :data-selection-disabled="selectionBusy"
            :aria-label="t('aliasesSec.rows.selectRowAria', { address: alias.address })"
            @change="emit('toggle-select', alias, $event)"
          />
          <div class="primary-stack">
            <div class="alias-address-line">
              <strong class="alias-address-text" :title="alias.address">{{ alias.address }}</strong>
              <CopyFeedbackButton
                :text="alias.address"
                :label="t('common.copy', {}, '复制')"
                :copied-label="t('common.copied', {}, '已复制')"
                :aria-label="t('aliasesSec.rows.copyAddressAria', { address: alias.address }, `复制 ${alias.address}`)"
              />
            </div>
            <small
              :class="hasCleanNote(alias.label) ? 'alias-note-text' : 'alias-note-placeholder'"
              :title="formatAliasNoteHoverTitle(alias.label)"
            >{{ formatAliasNoteDisplay(alias.label) }}</small>
          </div>
        </div>
        <div class="alias-status-cell alias-status-cell--mobile">
          <el-tag
            :type="resolveAliasStatusMeta(alias).tagType"
            effect="plain"
            size="small"
            disable-transitions
          >
            {{ resolveAliasStatusMeta(alias).label }}
          </el-tag>
          <small
            v-if="resolveAliasStatusMeta(alias).poolSubnote"
            class="alias-pool-subnote"
            :title="resolveAliasStatusMeta(alias).poolSubnoteHint"
          >
            {{ resolveAliasStatusMeta(alias).poolSubnote }}
          </small>
          <small v-if="resolveAliasStatusMeta(alias).timeCaption" class="alias-status-time tabular-nums">
            {{ resolveAliasStatusMeta(alias).timeCaption }}
          </small>
        </div>
      </header>
      <dl class="mobile-kv-list">
        <div>
          <dt>{{ t("aliasesSec.rows.mobileAccountLabel") }}</dt>
          <dd>{{ formatAliasAccountIdentity(alias) || "-" }}</dd>
        </div>
        <div>
          <dt>{{ t("aliasesSec.columns.lastAccessedAt") }}</dt>
          <dd class="tabular-nums">{{ formatLastAccessedDisplay(alias.lastAccessedAt) }}</dd>
        </div>
        <div>
          <dt>{{ t("aliasesSec.columns.latestReceivedAt") }}</dt>
          <dd class="tabular-nums">{{ formatLatestMailDisplay(alias.latestReceivedAt) }}</dd>
        </div>
        <div>
          <dt>{{ t("aliasesSec.rows.mobileGroupLabel") }}</dt>
          <dd>{{ formatGroupLabel(alias.groupName) }}</dd>
        </div>
      </dl>
      <footer class="mobile-record__actions mobile-record__actions--direct-link">
        <el-button
          v-if="isAliasExportable(alias)"
          :icon="CopyDocument"
          :loading="Boolean(copyLoading[`${alias.id}:otp`])"
          @click="copyAliasLine(alias, ALIAS_EXPORT_OTP)"
        >
          {{ t("aliasesSec.rows.copyOtpFormat") }}
        </el-button>
        <el-button
          v-if="isAliasExportable(alias)"
          :icon="CopyDocument"
          :loading="Boolean(copyLoading[`${alias.id}:imap`])"
          @click="copyAliasLine(alias, ALIAS_EXPORT_IMAP)"
        >
          {{ t("aliasesSec.rows.copyImapFormat") }}
        </el-button>
        <el-button
          v-if="!isAliasConfirmationPending(alias)"
          type="primary"
          plain
          :icon="Message"
          @click="emit('open-inbox-drawer', alias)"
        >
          {{ t("aliasesSec.rows.viewRecentMail") }}
        </el-button>
        <el-button
          v-if="isAliasReceiveAvailable(alias)"
          @click="openAliasInbox(alias)"
        >
          {{ t("aliasesSec.rows.openOtpPageShort") }}
        </el-button>
        <el-button
          v-if="!isAliasConfirmationPending(alias)"
          :icon="Share"
          @click="emit('open-share-dialog', alias)"
        >
          {{ t("aliasesSec.rows.shareAndLinkShort") }}
        </el-button>
        <el-button
          v-if="isLegacyDirectLinkAvailable(alias)"
          :icon="CopyDocument"
          :loading="Boolean(copyLoading[`${alias.id}:legacy-link`])"
          @click="emit('copy-legacy-link', alias)"
        >
          {{ t("aliasesSec.rows.copyLegacyLink") }}
        </el-button>
        <el-button
          v-if="canEditAliasNote(alias)"
          :icon="EditPen"
          @click="emit('edit-note', alias)"
        >
          {{ t("aliasesSec.rows.actionEditNote") }}
        </el-button>
        <el-button
          v-if="!isAliasConfirmationPending(alias) && canManageAccount(alias.accountId)"
          :loading="Boolean(togglingAliasIds[alias.id])"
          @click="emit('toggle-enabled', alias)"
        >
          {{ (alias.configuredEnabled ?? alias.enabled) ? t("aliasesSec.rows.disableShort") : t("aliasesSec.rows.enableShort") }}
        </el-button>
        <button
          type="button"
          class="alias-group-trigger mobile-alias-group-select"
          :class="{ 'is-loading': Boolean(movingAliasIds[alias.id]) }"
          :disabled="!canManageGroups || Boolean(movingAliasIds[alias.id])"
          :aria-busy="Boolean(movingAliasIds[alias.id]) ? 'true' : undefined"
          :aria-label="t('aliasesSec.rows.selectGroupAria')"
          aria-haspopup="listbox"
          :aria-expanded="isPopoverOpenFor('group', alias) ? 'true' : 'false'"
          :aria-controls="popoverControlId('group', alias)"
          :data-group-value="alias.groupId == null ? '' : String(alias.groupId)"
          @click="emit('open-group-picker', alias, $event)"
          @keydown="handleTriggerKeydown('open-group-picker', alias, $event)"
        >
          <span class="alias-group-trigger__label">{{ alias.groupId == null ? t("aliasesSec.rows.ungrouped") : resolveRowGroupLabel(alias) }}</span>
          <span v-if="movingAliasIds[alias.id]" class="alias-group-trigger__caret" aria-hidden="true">…</span>
          <svg v-else class="alias-group-trigger__caret" viewBox="0 0 12 12" width="12" height="12" aria-hidden="true">
            <path d="M2.5 4.5L6 8l3.5-3.5" fill="none" stroke="currentColor" stroke-width="1.5" stroke-linecap="round" stroke-linejoin="round" />
          </svg>
        </button>
        <el-button
          :icon="Setting"
          :aria-label="t('aliasesSec.rows.manageAccountAria', { address: alias.address })"
          @click="emit('open-account', alias.accountId)"
        >
          {{ t("aliasesSec.rows.manageParentAccountShort") }}
        </el-button>
      </footer>
    </article>
  </div>
</template>

<script setup>
import {
  CopyDocument,
  EditPen,
  Message,
  MoreFilled,
  Setting,
  Share,
} from "@element-plus/icons-vue";
import CopyFeedbackButton from "../common/CopyFeedbackButton.vue";

import * as i18nMod from "../../i18n/index.js";
import { ALIAS_EXPORT_IMAP, ALIAS_EXPORT_OTP } from "../../utils/aliasExport.js";
import { formatTime } from "../../utils/format.js";
import {
  isAliasConfirmationPending,
  isAliasExportable,
  isAliasReceiveAvailable,
  isAliasShareLinkAvailable,
  isLegacyDirectLinkAvailable,
} from "../../composables/aliases/aliasPredicates.js";

// Sanitized hover helper replaces raw :title="row.label || undefined" and :title="alias.label || undefined"
// Account link fallback localized from {{ formatAliasAccountIdentity(row) || "查看主号" }}
const _i18n =
  typeof i18nMod !== "undefined" && typeof i18nMod.useI18n === "function"
    ? i18nMod.useI18n()
    : null;
const isEnglish = _i18n?.isEnglish ?? { value: false };
const t = _i18n
  ? _i18n.t
  : (k, p = {}, fb = "") =>
      String(fb || k).replace(/\{(\w+)\}/g, (_, m) => (p && p[m] !== undefined ? p[m] : `{${m}}`));
const tt =
  _i18n && typeof _i18n.tt === "function"
    ? _i18n.tt
    : (zh, en) => (isEnglish.value ? en : zh);

const props = defineProps({
  mode: { type: String, default: "cell" },
  column: { type: Object, default: null },
  row: { type: Object, default: null },
  aliases: { type: Array, default: () => [] },
  groups: { type: Array, default: () => [] },
  loading: { type: Boolean, default: false },
  selectionBusy: { type: Boolean, default: false },
  canManageGroups: { type: Boolean, default: true },
  movingAliasIds: { type: Object, default: () => ({}) },
  togglingAliasIds: { type: Object, default: () => ({}) },
  deletingSingleIds: { type: Object, default: () => ({}) },
  copyLoading: { type: Object, default: () => ({}) },
  isAliasSelected: { type: Function, required: true },
  formatAliasAccountIdentity: { type: Function, required: true },
  canManageAccount: { type: Function, default: () => true },
  canWriteHmeAccount: { type: Function, default: () => true },
  activePopover: { type: Object, default: () => null },
});

const emit = defineEmits([
  "toggle-select",
  "open-account",
  "move-alias",
  "open-group-picker",
  "open-more-menu",
  "open-inbox-drawer",
  "open-inbox-page",
  "open-share-dialog",
  "copy-line",
  "copy-share-link",
  "copy-legacy-link",
  "edit-note",
  "toggle-enabled",
  "delete-local",
]);

function canEditAliasNote(alias) {
  if (!alias?.id) return false;
  return (
    props.canManageAccount(alias.accountId) ||
    props.canWriteHmeAccount(alias.accountId)
  );
}

function copyAliasLine(alias, format) {
  emit("copy-line", alias, format);
}

function openAliasInbox(alias) {
  emit("open-inbox-page", alias);
}

function isPopoverOpenFor(type, targetRow) {
  return Boolean(
    targetRow?.id != null &&
      props.activePopover?.type === type &&
      props.activePopover?.row?.id === targetRow.id,
  );
}

function popoverControlId(type, targetRow) {
  return isPopoverOpenFor(type, targetRow)
    ? `alias-shared-popover-${type}-${targetRow.id}`
    : undefined;
}

function handleTriggerKeydown(eventName, targetRow, event) {
  if (event?.key === "ArrowDown" || event?.key === "ArrowUp") {
    event.preventDefault?.();
    event.stopPropagation?.();
    if (!isPopoverOpenFor(eventName === "open-group-picker" ? "group" : "more", targetRow)) {
      emit(eventName, targetRow, event);
    }
  }
}

function formatGroupLabel(name) {
  const raw = String(name || "").trim();
  if (!raw) return t("aliasesSec.rows.ungrouped");
  if (raw.toLowerCase() === "default") return t("aliasesSec.rows.defaultGroup");
  return raw;
}

function resolveRowGroupLabel(item) {
  if (!item || item.groupId == null || item.groupId === "") {
    return t("aliasesSec.rows.ungrouped");
  }
  const targetId = String(item.groupId);
  const matched = Array.isArray(props.groups)
    ? props.groups.find((group) => group && String(group.id) === targetId)
    : null;
  if (matched) return formatGroupLabel(matched.name);
  if (item.groupName) return formatGroupLabel(item.groupName);
  return t("aliasesSec.rows.ungrouped");
}

function formatLastAccessedDisplay(ts) {
  const formatted = formatTime(ts);
  return formatted === "-" ? t("aliasesSec.rows.noApiCallYet") : formatted;
}

function formatLatestMailDisplay(ts) {
  const formatted = formatTime(ts);
  return formatted === "-" ? t("aliasesSec.rows.noMailYet") : formatted;
}

function stripInternalBatchCodes(label) {
  const raw = String(label || "").trim();
  if (!raw) return { kind: "empty", text: "" };
  if (/^(?:auto|batch|sync|pool|hme|req|job|task|trace)[-_][0-9a-z_-]{3,}$/i.test(raw)) {
    return { kind: "auto", text: "" };
  }
  const suffixMatch = raw.match(/^(.*?)\s*[-_]\s*([0-9A-F]{8}|(?:batch|sync|req|job|trace)[-_][0-9a-z_-]{3,})$/i);
  const base = suffixMatch ? suffixMatch[1].trim() : raw;
  const cleaned = base
    .replace(/\b(?:batch|sync|req|job|trace|task)[-_][0-9a-z_-]{3,}\b/gi, "")
    .replace(/（\s*批次\s*#?[0-9a-z_-]+\s*）/gi, "")
    .replace(/\(\s*batch\s*#?[0-9a-z_-]+\s*\)/gi, "")
    .trim();
  if (!cleaned || /^(?:auto|batch|sync|pool|hme)$/i.test(cleaned)) {
    return { kind: "auto", text: "" };
  }
  return { kind: "user", text: cleaned };
}

function hasCleanNote(label) {
  const parsed = stripInternalBatchCodes(label);
  return parsed.kind === "user" || parsed.kind === "auto";
}

function formatAliasNoteDisplay(label) {
  const parsed = stripInternalBatchCodes(label);
  if (parsed.kind === "empty") return t("aliasesSec.rows.noNote");
  if (parsed.kind === "auto") return t("aliasesSec.rows.autoCreatedNote");
  return parsed.text;
}

function formatAliasNoteHoverTitle(label) {
  const parsed = stripInternalBatchCodes(label);
  return parsed.kind === "user" ? parsed.text : undefined;
}

function resolveAliasPoolSubnoteMeta(item, isActiveAlias) {
  if (!item || !isActiveAlias) return { poolSubnote: "", poolSubnoteHint: "" };
  const poolState = String(
    item.poolState ?? item.pool_state ?? item.poolStatus ?? item.pool_status ?? "",
  )
    .trim()
    .toLowerCase();
  if (poolState === "used") {
    return {
      poolSubnote: tt("邮箱池已领用", "Claimed in Pool"),
      poolSubnoteHint: tt(
        "该隐私邮箱已在邮箱池领用，不再参与新分配，Apple 侧仍正常启用收信",
        "Claimed in mailbox pool and excluded from new dispatch; Apple alias remains active for mail",
      ),
    };
  }
  if (
    poolState === "paused" ||
    poolState === "disabled" ||
    item.poolPaused === true ||
    item.pool_paused === true ||
    (Boolean(item.inPool ?? item.in_pool) &&
      (item.poolAssignable === false || item.pool_assignable === false))
  ) {
    return {
      poolSubnote: tt("池内停派", "Pool Paused"),
      poolSubnoteHint: tt(
        "仅在邮箱池暂停新分配，Apple 侧别名本身仍正常启用收信",
        "Paused for new pool assignments only; Apple alias remains active for mail",
      ),
    };
  }
  const rawLabel = `${item.poolStatusLabel ?? item.pool_status_label ?? ""} ${item.poolStatusLabelEn ?? item.pool_status_label_en ?? ""}`.trim();
  if (/已分配|已使用|已领用|assigned|claimed/i.test(rawLabel)) {
    return {
      poolSubnote: tt("邮箱池已领用", "Claimed in Pool"),
      poolSubnoteHint: tt(
        "该隐私邮箱已在邮箱池领用，不再参与新分配，Apple 侧仍正常启用收信",
        "Claimed in mailbox pool and excluded from new dispatch; Apple alias remains active for mail",
      ),
    };
  }
  if (/停派|暂停|paused/i.test(rawLabel)) {
    return {
      poolSubnote: tt("池内停派", "Pool Paused"),
      poolSubnoteHint: tt(
        "仅在邮箱池暂停新分配，Apple 侧别名本身仍正常启用收信",
        "Paused for new pool assignments only; Apple alias remains active for mail",
      ),
    };
  }
  return { poolSubnote: "", poolSubnoteHint: "" };
}

function resolveAliasStatusMeta(item) {
  if (!item) {
    return {
      tagType: "info",
      label: t("aliasesSec.rows.statusDisabled"),
      timeCaption: "",
      poolSubnote: "",
      poolSubnoteHint: "",
    };
  }
  let tagType = "info";
  let label = t("aliasesSec.rows.statusDisabled");
  let isActiveAlias = false;
  if (isAliasConfirmationPending(item)) {
    tagType = "warning";
    label = t("aliasesSec.rows.statusPending");
  } else if ((item.accountEnabled === false || item.account_enabled === false) && Boolean(item.configuredEnabled ?? item.configured_enabled ?? item.enabled)) {
    tagType = "info";
    label = t("aliasesSec.rows.statusAccountPaused");
  } else if (item.lastSyncStatus === "error" || item.syncStatus === "error" || item.syncError) {
    tagType = "danger";
    label = t("aliasesSec.rows.statusSyncError");
  } else if (item.configuredEnabled ?? item.configured_enabled ?? item.enabled) {
    tagType = "success";
    label = t("aliasesSec.rows.statusEnabled");
    isActiveAlias = true;
  }

  const { poolSubnote, poolSubnoteHint } = resolveAliasPoolSubnoteMeta(item, isActiveAlias);

  const createdTs = item.createdAt || item.created_at || "";
  const statusUpdatedTs = item.statusUpdatedAt || item.status_updated_at || "";
  const directorySyncedTs =
    item.directorySyncedAt ||
    item.directory_synced_at ||
    item.lastSyncedAt ||
    item.last_synced_at ||
    item.updatedAt ||
    item.updated_at ||
    "";

  let timeCaption = "";
  const formattedCreated = formatTime(createdTs);
  const formattedStatusUpdated = formatTime(statusUpdatedTs);
  const formattedDirectory = formatTime(directorySyncedTs);

  if (formattedStatusUpdated !== "-" && statusUpdatedTs !== directorySyncedTs) {
    timeCaption = t("aliasesSec.rows.statusUpdatedAtPrefix", { time: formattedStatusUpdated });
  } else if (formattedCreated !== "-" && createdTs !== directorySyncedTs) {
    timeCaption = t("aliasesSec.rows.createdAtPrefix", { time: formattedCreated });
  } else if (formattedDirectory !== "-") {
    timeCaption = t("aliasesSec.rows.directoryVerifiedAt", { time: formattedDirectory });
  } else if (formattedCreated !== "-") {
    timeCaption = t("aliasesSec.rows.createdAtPrefix", { time: formattedCreated });
  }

  return { tagType, label, timeCaption, poolSubnote, poolSubnoteHint };
}
</script>

<style scoped>
.tabular-nums {
  font-variant-numeric: tabular-nums lining-nums;
}

.primary-stack { width: 100%; flex: 1 1 auto; min-width: 0; }
.alias-address-line { display: flex; align-items: center; justify-content: space-between; gap: 8px; width: 100%; min-width: 0; }
.alias-address-text { flex: 1 1 auto; min-width: 0; overflow: hidden; text-overflow: ellipsis; white-space: nowrap; }
.alias-address-line :deep(.lg-copy-btn) { flex-shrink: 0; }
.icon-action-row { display: inline-flex; align-items: center; justify-content: flex-end; gap: 6px; flex-wrap: nowrap; }

.alias-note-text {
  color: var(--text-secondary);
  font-weight: 500;
}

.alias-note-placeholder {
  color: var(--text-muted);
}

.alias-status-cell {
  display: grid;
  justify-items: start;
  gap: 2px;
  min-width: 0;
}

.alias-status-cell--mobile {
  justify-items: end;
}

.alias-pool-subnote {
  color: var(--el-color-warning, var(--text-secondary));
  font-size: 11px;
  font-weight: 560;
  line-height: 1.2;
  white-space: nowrap;
  overflow: hidden;
  text-overflow: ellipsis;
  max-width: 100%;
}

.alias-status-time {
  color: var(--text-muted, var(--text-secondary));
  font-size: 11.5px;
  line-height: 1.2;
  white-space: nowrap;
  overflow: hidden;
  text-overflow: ellipsis;
  max-width: 100%;
}

.alias-group-trigger {
  display: inline-flex;
  align-items: center;
  justify-content: space-between;
  gap: 6px;
  height: 30px;
  padding: 0 9px;
  border-radius: 8px;
  border: 1px solid var(--lg-control-rim, var(--border));
  background: var(--lg-control-bg, var(--surface));
  color: var(--text);
  font-family: inherit;
  font-size: 12.5px;
  line-height: 1;
  cursor: pointer;
  min-width: 0;
  max-width: 100%;
}

.alias-group-trigger:hover:not(:disabled) { border-color: var(--primary); }
.alias-group-trigger:focus-visible { outline: 2px solid var(--focus-ring); outline-offset: 1px; }
.alias-group-trigger:disabled { opacity: 0.58; cursor: not-allowed; }
.alias-group-trigger__label { flex: 1 1 auto; min-width: 0; overflow: hidden; text-overflow: ellipsis; white-space: nowrap; text-align: left; }
.alias-group-trigger__caret { flex: 0 0 auto; color: var(--text-muted, var(--text-secondary)); }
.alias-group-select { width: 132px; }
.mobile-alias-group-select { min-width: 132px; height: 32px; }
.alias-more-trigger { display: inline-flex; align-items: center; gap: 4px; }
.alias-more-trigger__icon { flex: 0 0 auto; }

.account-link {
  max-width: 100%;
  justify-content: flex-start;
}

.account-link :deep(span) {
  overflow: hidden;
  text-overflow: ellipsis;
  white-space: nowrap;
}

.mobile-alias-selection {
  display: flex;
  width: 100%;
  min-width: 0;
  max-width: 100%;
  flex: 1 1 auto;
  align-items: flex-start;
  gap: 10px;
}

.mobile-alias-selection .primary-stack {
  min-width: 0;
  flex: 1 1 auto;
}

.mobile-alias-selection__checkbox {
  flex: 0 0 auto;
  margin-top: 1px;
}
</style>
