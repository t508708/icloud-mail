<template>
  <el-drawer
    append-to-body
    :model-value="modelValue"
    size="min(960px, 95vw)"
    destroy-on-close
    class="inbox-drawer lg-drawer-surface lg-tier-3 lg-crystal-panel"
    :aria-label="drawerTitle"
    @update:model-value="$emit('update:modelValue', $event)"
  >
    <template #header>
      <div class="inbox-drawer__header">
        <span class="inbox-drawer__title">{{ drawerTitle }}</span>
        <el-tag
          v-if="activeTag"
          size="small"
          type="info"
          effect="plain"
          class="inbox-drawer__tag lg-motion-state"
          :class="pressClasses"
          @click="triggerPress"
        >
          +{{ activeTag }}
        </el-tag>
      </div>
    </template>

    <div class="inbox-drawer__body lg-motion-enter lg-tabular lg-tabular-nums">
      <RequestAlert
        v-if="loadError"
        :error="loadError"
        closable
        @close="loadError = null"
      />

      <MailboxMessageFilterBar
        v-if="alias"
        compact
        :keyword="mailKeyword"
        :attachment-filter="attachmentFilter"
        :sort="mailSort"
        :order="mailOrder"
        :shown-count="filteredShownCount"
        :total-count="filteredTotalCount"
        :loading="loading"
        @update:keyword="handleMailKeywordUpdate"
        @search="handleMailSearchSubmit"
        @update:attachment-filter="handleAttachmentFilterUpdate"
        @sort-change="handleMailSortChange"
        @clear="handleClearMailFilters"
      />

      <MailboxMessageViewer
        :alias="alias"
        :messages="sortedFilteredMessages"
        :total-archived="totalArchived"
        :pane-title="drawerPaneTitle"
        :sync-warning="syncWarning"
        :loading="loading"
        :syncing="syncing"
        :active-tag="activeTag"
        :remote-images="remoteImages"
        compact
        @sync="handleSync"
        @clear-tag="handleClearTag"
        @toggle-remote-images="handleToggleRemoteImages"
        @copy-share="handleCopyShare"
        @copy-otp-link="handleCopyOtpLink"
        @open-full-page="handleOpenFullPage"
        @open-account="handleOpenAccount"
      />
    </div>
  </el-drawer>
</template>

<script setup>
import { computed, onBeforeUnmount, ref, watch } from "vue";
import { useRouter } from "vue-router";

import MailboxMessageFilterBar from "./inbox/MailboxMessageFilterBar.vue";
import MailboxMessageViewer from "./MailboxMessageViewer.vue";
import RequestAlert from "./RequestAlert.vue";
import * as adminApi from "../api/admin.js";
import * as inboxSearchApi from "../api/admin/inboxSearch.js";
import { apiRequest } from "../api/client.js";
import { useInboxMessageFilter } from "../composables/useInboxMessageFilter.js";
import { useLiquidPress } from "../composables/useLiquidMotion.js";
import * as i18nMod from "../i18n/index.js";
import { useAuth } from "../stores/auth.js";
import { createLatestRequestGate } from "../utils/asyncState.js";
import { buildOTPDirectLink, copyText } from "../utils/clipboard.js";
import { showRequestError, successMessage } from "../utils/feedback.js";
import { buildInboxShareLink, localizeInboxSyncWarning, parsePlusTagAddress } from "../utils/inbox.js";

const i18n = typeof i18nMod !== "undefined" && typeof i18nMod.useI18n === "function" ? i18nMod.useI18n() : null;
const t = (key, params = {}, fallback = "") => (i18n ? i18n.t(key, params, fallback) : fallback || key);

const inboxSearch = typeof inboxSearchApi !== "undefined" ? inboxSearchApi : null;

const props = defineProps({
  modelValue: { type: Boolean, default: false },
  aliasId: { type: [Number, String], default: null },
  address: { type: String, default: "" },
  initialTag: { type: String, default: "" },
});

const emit = defineEmits(["update:modelValue"]);

const router = useRouter();
const auth = useAuth();
const { pressClasses, triggerPress } = useLiquidPress();

const alias = ref(null);
const messages = ref([]);
const totalArchived = ref(0);
const syncWarning = ref("");
const loading = ref(false);
const syncing = ref(false);
const loadError = ref(null);
const activeTag = ref("");
const remoteImages = ref(false);
const mailSort = ref("received_at");
const mailOrder = ref("desc");

const {
  keyword: mailKeyword,
  attachmentFilter,
  filteredMessages,
  shownCount: filteredShownCount,
  totalCount: filteredTotalCount,
  remoteParams: mailRemoteParams,
  setKeyword: handleMailKeywordUpdate,
  submitSearchNow: handleMailSearchSubmit,
  setAttachmentFilter: handleAttachmentFilterUpdate,
  clearFilters: handleClearMailFilters,
  resetForNewMailbox: resetMailFilters,
  dispose: disposeMailFilters,
} = typeof useInboxMessageFilter === "function"
  ? useInboxMessageFilter(messages, {
      totalArchivedRef: totalArchived,
      onRemoteChange: () => {
        if (!props.modelValue || (!alias.value?.id && !props.aliasId)) return;
        void loadDrawerInbox();
      },
    })
  : {
      keyword: ref(""),
      attachmentFilter: ref("all"),
      filteredMessages: messages,
      shownCount: computed(() => messages.value.length),
      totalCount: computed(() => messages.value.length),
      remoteParams: computed(() => ({ q: "", hasAttachment: "" })),
      setKeyword: () => {},
      submitSearchNow: () => {},
      setAttachmentFilter: () => {},
      clearFilters: () => {},
      resetForNewMailbox: () => {},
      dispose: () => {},
    };

function sortClientFallback(list) {
  if (inboxSearch && typeof inboxSearch.sortInboxMessagesClient === "function") {
    return inboxSearch.sortInboxMessagesClient(list, { sort: mailSort.value, order: mailOrder.value });
  }
  const copy = Array.isArray(list) ? [...list] : [];
  if (mailSort.value === "received_at" && mailOrder.value === "desc") return copy;
  const dir = mailOrder.value === "asc" ? 1 : -1;
  return copy.sort((a, b) => {
    const diff = mailSort.value === "size_bytes" || mailSort.value === "size" || mailSort.value === "content_bytes"
      ? (Number(a?.size_bytes ?? a?.content_bytes ?? a?.size) || 0) - (Number(b?.size_bytes ?? b?.content_bytes ?? b?.size) || 0)
      : mailSort.value === "subject"
        ? String(a?.subject ?? "").localeCompare(String(b?.subject ?? ""))
        : (Date.parse(a?.received_at ?? "") || 0) - (Date.parse(b?.received_at ?? "") || 0);
    return diff !== 0 ? diff * dir : ((Number(a?.id) || 0) - (Number(b?.id) || 0)) * dir;
  });
}

const sortedFilteredMessages = computed(() => sortClientFallback(filteredMessages.value));

const drawerPaneTitle = computed(() => {
  if (mailSort.value === "received_at") {
    return mailOrder.value === "asc"
      ? t("inboxSec.titles.oldestMail", {}, "最早邮件")
      : t("inboxSec.titles.latestMail", {}, "最新邮件");
  }
  return t("inboxSec.titles.mailList", {}, "邮件列表");
});

const requestGate = createLatestRequestGate();
let activeAbortController = null;
let syncAbortController = null;
let syncOpSeq = 0;
let activeSyncOpId = 0;

const drawerTitle = computed(() => {
  const addr = alias.value?.address || props.address;
  if (addr) return t("inboxSec.drawer.titleWithAddr", { address: addr }, `收件查看 · ${addr}`);
  return t("inboxSec.drawer.titleFallback", {}, "收件查看");
});

function abortInFlight() {
  if (activeAbortController) {
    activeAbortController.abort();
    activeAbortController = null;
  }
}

function abortSyncInFlight() {
  if (syncAbortController) {
    syncAbortController.abort();
    syncAbortController = null;
  }
  syncOpSeq += 1;
  activeSyncOpId = 0;
  syncing.value = false;
}

function resetState() {
  abortInFlight();
  abortSyncInFlight();
  resetMailFilters();
  requestGate.invalidate();
  alias.value = null;
  messages.value = [];
  totalArchived.value = 0;
  syncWarning.value = "";
  loadError.value = null;
  loading.value = false;
  syncing.value = false;
  remoteImages.value = false;
  mailSort.value = "received_at";
  mailOrder.value = "desc";
}

function applyMessagesPayload(data) {
  if (data?.alias) {
    alias.value = data.alias;
  }
  messages.value = Array.isArray(data?.messages) ? data.messages : [];
  totalArchived.value = Number(data?.total_archived) || 0;
  syncWarning.value = localizeInboxSyncWarning(data?.sync_warning || "", data?.data_as_of);
}

async function fetchMessages(resolvedAliasId, { tag = activeTag.value, signal, ticket } = {}) {
  const { q, hasAttachment } = mailRemoteParams.value;
  const hasCustomSort = mailSort.value !== "received_at" || mailOrder.value !== "desc";
  const limit = q || hasAttachment || hasCustomSort ? 10 : 5;
  let data;
  if (inboxSearch && typeof inboxSearch.listAliasMessagesSorted === "function" && hasCustomSort) {
    data = await inboxSearch.listAliasMessagesSorted(resolvedAliasId, {
      limit, tag, remoteImages: remoteImages.value, q, hasAttachment,
      sort: mailSort.value, order: mailOrder.value, signal,
    });
  } else if (!hasCustomSort && typeof adminApi.getAliasMessages === "function") {
    data = await adminApi.getAliasMessages(resolvedAliasId, {
      limit, tag, remoteImages: remoteImages.value, q, hasAttachment, signal,
    });
  } else if (inboxSearch && typeof inboxSearch.listAliasMessagesSorted === "function") {
    data = await inboxSearch.listAliasMessagesSorted(resolvedAliasId, {
      limit, tag, remoteImages: remoteImages.value, q, hasAttachment,
      sort: mailSort.value, order: mailOrder.value, signal,
    });
  } else {
    const params = new URLSearchParams({ limit: String(limit), remote_images: remoteImages.value ? "1" : "0" });
    if (tag) params.set("tag", tag);
    if (q) params.set("q", q);
    if (hasAttachment) params.set("has_attachment", hasAttachment);
    if (hasCustomSort) {
      params.set("sort", mailSort.value);
      params.set("order", mailOrder.value);
    }
    data = await apiRequest(`/aliases/${encodeURIComponent(resolvedAliasId)}/messages?${params.toString()}`, { signal });
  }
  if (!requestGate.isCurrent(ticket)) return;
  applyMessagesPayload(data);
}

async function loadDrawerInbox() {
  if (!props.modelValue) return;
  const parsed = parsePlusTagAddress(props.address);
  const explicitId = Number(props.aliasId || alias.value?.id);
  const hasAliasId = Number.isFinite(explicitId) && explicitId > 0;
  if (!hasAliasId && !parsed.normalized) {
    return;
  }

  abortInFlight();
  abortSyncInFlight();
  activeAbortController = new AbortController();
  const signal = activeAbortController.signal;
  const { q: sigQ, hasAttachment: sigAtt } = mailRemoteParams.value;
  const ticket = requestGate.begin(
    `${explicitId || ""}:${parsed.normalized}:${activeTag.value}:${sigQ}:${sigAtt}:${mailSort.value}:${mailOrder.value}`,
  );

  loading.value = true;
  loadError.value = null;

  try {
    let targetId = hasAliasId ? Math.trunc(explicitId) : null;
    let resolvedTag = activeTag.value;

    if (!targetId) {
      const lookup = await apiRequest(`/inbox/lookup?address=${encodeURIComponent(parsed.normalized)}`, { signal });
      if (!requestGate.isCurrent(ticket)) return;
      if (lookup?.alias) {
        alias.value = lookup.alias;
        targetId = lookup.alias.id;
      }
      if (!resolvedTag && (lookup?.matched_tag || parsed.tag)) {
        resolvedTag = lookup?.matched_tag || parsed.tag;
        activeTag.value = resolvedTag;
      }
    }

    if (!targetId) {
      throw new Error(t("inboxSec.drawer.aliasNotFound", {}, "未找到对应的隐私邮箱。"));
    }

    await fetchMessages(targetId, { tag: resolvedTag, signal, ticket });
  } catch (error) {
    if (error?.name === "AbortError" || !requestGate.isCurrent(ticket)) {
      return;
    }
    loadError.value = error;
  } finally {
    if (requestGate.isCurrent(ticket)) {
      loading.value = false;
    }
  }
}

function handleMailSortChange(payload = {}) {
  const rawSort = String(payload?.sort || mailSort.value || "received_at").trim().toLowerCase();
  const nextSort = rawSort === "size" || rawSort === "content_bytes" || rawSort === "size_bytes"
    ? "size_bytes"
    : rawSort === "subject"
      ? "subject"
      : "received_at";
  const nextOrder = String(payload?.order || mailOrder.value || "desc").trim().toLowerCase() === "asc" ? "asc" : "desc";
  if (mailSort.value === nextSort && mailOrder.value === nextOrder) return;
  mailSort.value = nextSort;
  mailOrder.value = nextOrder;
  if (props.modelValue && (alias.value?.id || props.aliasId)) {
    void loadDrawerInbox();
  }
}

watch(
  () => [props.modelValue, props.aliasId, props.address, props.initialTag],
  ([open, , address, initialTag]) => {
    if (!open) {
      resetState();
      return;
    }
    resetMailFilters();
    mailSort.value = "received_at";
    mailOrder.value = "desc";
    const parsed = parsePlusTagAddress(address);
    activeTag.value = String(initialTag || parsed.tag || "").trim();
    remoteImages.value = false;
    loadDrawerInbox();
  },
  { immediate: true },
);

onBeforeUnmount(() => {
  abortInFlight();
  abortSyncInFlight();
  disposeMailFilters();
  requestGate.deactivate();
});

async function handleSync() {
  const targetId = alias.value?.id || props.aliasId;
  if (!targetId || syncing.value) return;

  abortSyncInFlight();
  const currentSyncOpId = ++syncOpSeq;
  activeSyncOpId = currentSyncOpId;
  const controller = new AbortController();
  syncAbortController = controller;
  const signal = controller.signal;
  const targetTag = activeTag.value;
  const targetRemoteImages = remoteImages.value;

  syncing.value = true;
  loadError.value = null;
  try {
    const data = await apiRequest(`/aliases/${encodeURIComponent(targetId)}/messages/sync`, {
      method: "POST",
      body: { limit: 5, tag: targetTag, remote_images: targetRemoteImages },
      csrfToken: auth.state.csrfToken,
      signal,
    });
    const currentId = alias.value?.id || props.aliasId;
    if (activeSyncOpId !== currentSyncOpId || !props.modelValue || Number(currentId) !== Number(targetId)) {
      return;
    }
    abortInFlight();
    requestGate.invalidate();
    loading.value = false;
    applyMessagesPayload(data);
    if (!data?.sync_warning) {
      successMessage(t("inboxSec.header.syncedSuccess", {}, "已同步最新邮件"));
    }
  } catch (error) {
    if (error?.name === "AbortError" || activeSyncOpId !== currentSyncOpId) {
      return;
    }
    showRequestError(error, t("inboxSec.header.syncFailed", {}, "同步邮件失败，请稍后重试。"));
  } finally {
    if (activeSyncOpId === currentSyncOpId) {
      activeSyncOpId = 0;
      if (syncAbortController === controller) {
        syncAbortController = null;
      }
      syncing.value = false;
    }
  }
}

function handleClearTag() {
  activeTag.value = "";
  loadDrawerInbox();
}

function handleToggleRemoteImages() {
  remoteImages.value = !remoteImages.value;
  loadDrawerInbox();
}

async function revealAliasIfNeeded(targetAlias) {
  const targetId = targetAlias?.id || alias.value?.id || props.aliasId;
  if (!targetId) return targetAlias || alias.value || null;
  let revealed = null;
  if (typeof adminApi.revealAliasCredentials === "function") {
    const res = await adminApi.revealAliasCredentials(targetId, auth.state.csrfToken);
    revealed = res?.alias || res || null;
  } else {
    try {
      const data = await apiRequest(`/aliases/${encodeURIComponent(targetId)}/reveal`, {
        method: "POST",
        body: {},
        csrfToken: auth.state.csrfToken,
      });
      revealed = data?.alias || data || null;
    } catch (err) {
      if (err?.status === 404 || err?.status === 405) {
        const fallback = await apiRequest(`/aliases/${encodeURIComponent(targetId)}`);
        revealed = fallback?.alias || fallback || null;
      } else {
        throw err;
      }
    }
  }
  if (revealed && alias.value && Number(alias.value.id) === Number(targetId)) {
    alias.value = { ...alias.value, ...revealed };
  }
  return revealed ? { ...(targetAlias || {}), ...revealed } : targetAlias;
}

async function handleCopyShare(targetAlias) {
  try {
    let resolved = targetAlias || alias.value;
    let path = resolved?.inbox_share_path || resolved?.inboxSharePath;
    if (!path && (resolved?.id || props.aliasId)) {
      resolved = await revealAliasIfNeeded(resolved);
      path = resolved?.inbox_share_path || resolved?.inboxSharePath;
    }
    if (!path) return;
    if (await copyText(buildInboxShareLink(path))) {
      successMessage(t("inboxSec.header.shareCopied", {}, "已复制查件分享链接"));
    } else {
      showRequestError(new Error(t("inboxSec.header.copyManualErr", {}, "复制失败，请手动复制。")));
    }
  } catch (error) {
    showRequestError(error);
  }
}

async function handleCopyOtpLink(targetAlias) {
  try {
    let resolved = targetAlias || alias.value;
    let path = resolved?.otp_url_path || resolved?.otpUrlPath;
    if (!path && (resolved?.id || props.aliasId)) {
      resolved = await revealAliasIfNeeded(resolved);
      path = resolved?.otp_url_path || resolved?.otpUrlPath || resolved?.direct_link_path || resolved?.directLinkPath;
    }
    if (!path) return;
    if (await copyText(buildOTPDirectLink(path))) {
      successMessage(t("inboxSec.header.otpLinkCopied", {}, "已复制 OTP 接口链接"));
    } else {
      showRequestError(new Error(t("inboxSec.header.copyManualErr", {}, "复制失败，请手动复制。")));
    }
  } catch (error) {
    showRequestError(error);
  }
}

function handleOpenFullPage(targetAlias) {
  emit("update:modelValue", false);
  const query = {};
  if (targetAlias?.id) query.alias_id = String(targetAlias.id);
  if (targetAlias?.address) query.address = targetAlias.address;
  if (activeTag.value) query.tag = activeTag.value;
  router.push({ name: "inbox", query });
}

function handleOpenAccount(targetAlias) {
  const accountId = targetAlias?.account_id || targetAlias?.accountId;
  if (!accountId) return;
  emit("update:modelValue", false);
  router.push({ name: "account-detail", params: { id: accountId } });
}
</script>

<style scoped>
.inbox-drawer__header {
  display: flex;
  align-items: center;
  gap: 10px;
  min-width: 0;
}

.inbox-drawer__title {
  font-size: 17px;
  line-height: 22px;
  font-weight: 650;
  letter-spacing: -0.015em;
  color: var(--lg-text-strong, var(--text));
  overflow: hidden;
  text-overflow: ellipsis;
  white-space: nowrap;
}

.inbox-drawer__tag {
  border-radius: var(--lg-radius-pill, 999px);
  font-variant-numeric: tabular-nums lining-nums;
}

.inbox-drawer__body {
  position: relative;
  z-index: 4;
  isolation: isolate;
  display: flex;
  flex-direction: column;
  flex: 1 1 auto;
  min-height: 0;
  gap: 14px;
  font-variant-numeric: tabular-nums lining-nums;
  -webkit-backdrop-filter: none;
  backdrop-filter: none;
}

:global(html body .el-drawer.inbox-drawer::before) {
  z-index: 1 !important;
  pointer-events: none !important;
}

:global(html body .el-drawer.inbox-drawer .el-drawer__header) {
  position: relative;
  z-index: 4;
  isolation: isolate;
  margin-bottom: 0;
  background: transparent !important;
  border-bottom: 1px solid var(--border);
}

:global(html body .el-drawer.inbox-drawer .el-drawer__body) {
  position: relative;
  z-index: 4;
  isolation: isolate;
  display: flex;
  flex-direction: column;
  flex: 1 1 auto;
  min-height: 0;
  overflow-y: auto;
  background: transparent !important;
}

:global(html body .el-drawer.inbox-drawer :is(.inbox-alias-bar, .inbox-list-pane, .inbox-detail-pane, .inbox-filter-bar)) {
  position: relative;
  z-index: 4;
  isolation: isolate;
}
</style>
