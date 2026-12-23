<template>
  <section ref="inboxRootRef" class="page-stack lg-tabular lg-tabular-nums" aria-labelledby="inbox-page-title">
    <SectionHeader id="inbox-page-title" class="lg-crystal-bar lg-conic-rim" :title="t('inboxSec.header.title')" :description="t('inboxSec.header.desc')">
      <template #actions>
        <div class="inbox-header-actions">
          <span v-if="!canAccessMailTab" class="field-help inbox-perm-note">{{ t("inboxSec.header.permNote") }}</span>
          <el-button size="small" plain class="lg-motion-press" :aria-label="t('inboxSec.header.journeyAria')" @click="openJourneyDrawer()">{{ t("inboxSec.header.journeyBtn", {}, "链路追踪") }}</el-button>
          <div ref="inboxTabTrackRef" class="lg-segmented" role="tablist" :aria-label="t('inboxSec.header.tabsAria')">
            <span class="lg-segmented__thumb" :style="inboxThumbStyle" aria-hidden="true" />
            <button v-if="canAccessMailTab" type="button" role="tab" class="lg-segmented__btn" :class="{ 'is-active': activeInboxTab === 'mail' }" :aria-selected="activeInboxTab === 'mail' ? 'true' : 'false'" :data-seg-active="activeInboxTab === 'mail' ? 'true' : 'false'" @click="selectInboxTab('mail')">{{ t("inboxSec.header.tabMail", {}, "查件与取码") }}</button>
            <button type="button" role="tab" class="lg-segmented__btn lg-tabular" :class="{ 'is-active': activeInboxTab === 'unattributed' }" :aria-selected="activeInboxTab === 'unattributed' ? 'true' : 'false'" :data-seg-active="activeInboxTab === 'unattributed' ? 'true' : 'false'" @click="selectInboxTab('unattributed')">{{ t("inboxSec.header.tabUnattributed") }}<span v-if="unattributedCount > 0" class="inbox-tab-badge">{{ formatNum(unattributedCount) }}</span></button>
          </div>
        </div>
      </template>
    </SectionHeader>

    <Transition name="lg-swap" :duration="{ enter: 120, leave: 0 }">
      <UnattributedMailPanel v-if="activeInboxTab === 'unattributed' || !canAccessMailTab" key="unattributed" @count-change="unattributedCount = $event" />

      <div v-else key="mail" class="page-stack">
      <Wave11InboxLookupBar v-model:selected-account-ids="selectedAccountIds" v-model:search-draft="searchDraft" :loading="loading" :alias="alias" :active-tag="activeTag" :recent-lookups="recentLookups" :fetch-suggestions="fetchMailboxSuggestions" :resolve-account-email="resolveMessageAccountEmail" :format-time="formatRelativeMailTime" @accounts-change="handleSelectedAccountsChange" @search-input="handleSearchInput" @suggestion-select="handleSuggestionSelect" @submit-lookup="submitLookup" @return-global="switchToGlobalSearch" @select-recent="selectRecentLookup" @clear-recent="handleClearRecent" />
      <RequestAlert v-if="loadError" :error="loadError" closable @close="loadError = null" />
      <MailboxMessageFilterBar :keyword="mailKeyword" :attachment-filter="attachmentFilter" :sort="mailSort" :order="mailOrder" :shown-count="filteredShownCount" :total-count="displayedFilterTotalCount" :loading="loading" :initializing="isInitialMailLoading" @update:keyword="handleMailKeywordUpdate" @search="handleMailSearchSubmit" @update:attachment-filter="handleAttachmentFilterUpdate" @sort-change="handleMailSortChange" @clear="handleClearMailFilters" />
      <div v-if="!alias && syncWarning" class="inbox-ondemand-note" role="status">{{ syncWarning }}</div>
      <Wave11InboxGlobalPanel v-if="!alias && (sortedFilteredMessages.length > 0 || globalSearchedOnce)" ref="globalPanelRef" :selected-account-count="selectedAccountIds.length" :total-archived="totalArchived" :global-offset="globalOffset" :global-limit="globalLimit" :page-sizes="globalPageSizes" :loading="loading" :initializing="isInitialMailLoading" :messages="sortedFilteredMessages" :sort-scope-label="globalSortScopeLabel" :is-default-sort="isDefaultMailSort" :concentration-hint="globalConcentrationHint" :resolve-alias-address="resolveMessageAliasAddress" :resolve-alias-label="resolveMessageAliasLabel" :resolve-account-email="resolveMessageAccountEmail" :format-time="formatRelativeMailTime" @page-delta="changeGlobalPage" @page-change="handleGlobalPageChange" @size-change="handleGlobalPageSizeChange" @toggle-sort="toggleGlobalTimeOrder" @focus-account="focusAccountById" @clear-account-filter="handleSelectedAccountsChange([])" @open-account="handleOpenAccount" @open-mailbox="openMailboxFromMessage" />
      <template v-if="alias || loading || isInitialMailLoading || sortedFilteredMessages.length > 0">
        <MailboxMessageViewer :alias="alias" :messages="sortedFilteredMessages" :total-archived="totalArchived" :pane-title="viewerPaneTitle" :sync-warning="alias ? syncWarning : null" :loading="loading" :initializing="isInitialMailLoading" :syncing="syncing" :active-tag="activeTag" :remote-images="remoteImages" @sync="handleSync" @clear-tag="handleClearTag" @toggle-remote-images="handleToggleRemoteImages" @copy-share="handleCopyShare" @copy-otp-link="handleCopyOtpLink" @open-account="handleOpenAccount" />
      </template>

      <EmptyState v-else class="lg-crystal-panel lg-conic-rim" :title="selectedAccountIds.length > 0 ? t('inboxSec.header.emptySelectedTitle') : t('inboxSec.header.emptyGlobalTitle')" :description="t('inboxSec.header.emptyDesc')">
        <div class="button-row">
          <el-button type="primary" @click="loadGlobalInboxMessages({ resetOffset: true })">{{ t("inboxSec.header.refreshGlobalBtn") }}</el-button>
          <el-button @click="router.push({ name: 'aliases' })">{{ t("inboxSec.header.goAliasesBtn") }}</el-button>
          <el-button @click="router.push({ name: 'pool' })">{{ t("inboxSec.header.goPoolBtn") }}</el-button>
        </div>
      </EmptyState>
      </div>
    </Transition>

    <MailJourneyDrawer :model-value="journeyDrawerVisible" :trace-id="journeyTraceId" :message-id="journeyMessageId" :recent-messages="sortedFilteredMessages" @update:model-value="handleJourneyDrawerVisibleChange" @trace-change="handleJourneyTraceChange" @open-account="handleOpenJourneyAccount" />
  </section>
</template>

<script setup>
import { computed, onActivated, onBeforeUnmount, onDeactivated, onMounted, ref, shallowRef, watch } from "vue";
import { useRoute, useRouter } from "vue-router";
import EmptyState from "../components/EmptyState.vue";
import MailJourneyDrawer from "../components/inbox/MailJourneyDrawer.vue";
import MailboxMessageFilterBar from "../components/inbox/MailboxMessageFilterBar.vue";
import MailboxMessageViewer from "../components/MailboxMessageViewer.vue";
import RequestAlert from "../components/RequestAlert.vue";
import SectionHeader from "../components/SectionHeader.vue";
import UnattributedMailPanel from "../components/inbox/UnattributedInboxPanel.vue";
import Wave11InboxGlobalPanel from "../components/inbox/Wave11InboxGlobalPanel.vue";
import Wave11InboxLookupBar from "../components/inbox/Wave11InboxLookupBar.vue";
import * as inboxWs from "../composables/inbox/useInboxWorkspace.js";
import { useInboxMessageFilter } from "../composables/useInboxMessageFilter.js";
import { useLiquidSegmented } from "../composables/useLiquidMotion.js";
import * as adminApi from "../api/admin.js";
import * as inboxSearch from "../api/admin/inboxSearch.js";
import { apiRequest } from "../api/client.js";
import { useI18n } from "../i18n/index.js";
import { useAuth } from "../stores/auth.js";
import { canAccessInboxPortal, canAccessRealtimeInboxMail, resolvePermittedInboxTab } from "../utils/adminNavigation.js";
import { createLatestRequestGate } from "../utils/asyncState.js";
import { buildOTPDirectLink, copyText } from "../utils/clipboard.js";
import { showRequestError, successMessage } from "../utils/feedback.js";
import { formatNumber as formatNum } from "../utils/format.js";
import { buildInboxShareLink, clearRecentInboxLookups, formatRelativeMailTime, loadRecentInboxLookups, localizeInboxSyncWarning, parsePlusTagAddress, saveRecentInboxLookup } from "../utils/inbox.js";
import { ADMIN_BASE_PATH } from "../utils/runtimePath.js";

globalThis.defineOptions ??= () => {};
defineOptions({ name: "MailboxInboxView" });

const { t } = useI18n();

const route = useRoute();
const router = useRouter();
const auth = useAuth();
const inboxRootRef = ref(null);
const globalPanelRef = ref(null);
const inboxTabTrackRef = ref(null);
const canAccessMailTab = computed(() => canAccessRealtimeInboxMail(auth));
const canAccessUnattributedTab = computed(() => canAccessInboxPortal(auth));
const resolveInboxTab = (rawTab) => resolvePermittedInboxTab(rawTab, auth);
const activeInboxTab = ref(resolveInboxTab(route.query?.tab));
const unattributedCount = ref(0);
const journeyDrawerVisible = ref(false);
const journeyTraceId = ref(String(route.query?.trace_id || "").trim());
const journeyMessageId = ref(null);
const { thumbStyle: inboxThumbStyle } = useLiquidSegmented(inboxTabTrackRef, activeInboxTab);

const selectedAccountIds = shallowRef([]);
const knownAccounts = shallowRef([]);
const mailSort = ref("received_at");
const mailOrder = ref("desc");
const globalLimit = ref(20);
const globalOffset = ref(0);
const globalPageSizes = inboxWs.INBOX_GLOBAL_PAGE_SIZES;
const currentGlobalPage = computed(() => inboxWs.resolveInboxPageFromOffset(globalOffset.value, globalLimit.value));
const globalSearchedOnce = ref(false);
let inboxActive = true;
let badgeController = null;

const normalizeSortFieldLocal = (raw) => {
  const clean = String(raw || "received_at").trim().toLowerCase();
  if (clean === "size" || clean === "content_bytes" || clean === "size_bytes") return "size_bytes";
  return clean === "subject" ? "subject" : "received_at";
};
const isDefaultMailSort = computed(() => normalizeSortFieldLocal(mailSort.value) === "received_at" && mailOrder.value === "desc");
const isOldestMailSort = computed(() => normalizeSortFieldLocal(mailSort.value) === "received_at" && mailOrder.value === "asc");
const isLatestMailSort = computed(() => normalizeSortFieldLocal(mailSort.value) === "received_at" && mailOrder.value !== "asc");
const viewerPaneTitle = computed(() => {
  if (alias.value || sortedFilteredMessages.value.length === 0) {
    if (isOldestMailSort.value) return t("inboxSec.titles.oldestMail", {}, "最早邮件");
    if (isLatestMailSort.value) return t("inboxSec.titles.latestMail", {}, "最新邮件");
    return t("inboxSec.titles.mailList", {}, "邮件列表");
  }
  const start = formatNum(Math.max(1, globalOffset.value + 1));
  const end = formatNum(globalOffset.value + sortedFilteredMessages.value.length);
  if (isOldestMailSort.value) return t("inboxSec.titles.oldestMailRange", { start, end }, `最早邮件（${start}–${end}）`);
  if (isLatestMailSort.value) return t("inboxSec.titles.latestMailRange", { start, end }, `最新邮件（${start}–${end}）`);
  return t("inboxSec.titles.mailListRange", { start, end }, `邮件列表（${start}–${end}）`);
});
const globalSortScopeLabel = computed(() => {
  const field = normalizeSortFieldLocal(mailSort.value);
  if (field === "received_at") return mailOrder.value === "asc" ? t("inboxSec.sortScope.timeAsc", {}, "按最早收件时间全局正序") : t("inboxSec.sortScope.timeDesc", {}, "按最新收件时间全局倒序");
  if (field === "size_bytes") return mailOrder.value === "asc" ? t("inboxSec.sortScope.sizeAsc", {}, "按邮件大小全局升序") : t("inboxSec.sortScope.sizeDesc", {}, "按邮件大小全局降序");
  return mailOrder.value === "asc" ? t("inboxSec.sortScope.subjectAsc", {}, "按主题全局 A→Z") : t("inboxSec.sortScope.subjectDesc", {}, "按主题全局 Z→A");
});
function registerObservedAccounts(items = [], source = "account") {
  if (!Array.isArray(items) || items.length === 0) return;
  const map = new Map(knownAccounts.value.map((a) => [a.id, a]));
  let changed = false;
  for (const raw of items) {
    const id = Math.trunc(Number(source === "owned" ? (raw?.account_id ?? raw?.accountId ?? 0) : (raw?.id ?? 0)));
    const email = String(source === "owned" ? (raw?.account_email || raw?.account_apple_id || raw?.accountEmail || raw?.accountAppleId || "") : (raw?.email || raw?.appleLoginId || raw?.apple_login_id || "")).trim();
    if (id <= 0 || !email || /^#\d+$/.test(email)) continue;
    if (!map.has(id) || map.get(id).email !== email) { map.set(id, { id, email }); changed = true; }
  }
  if (changed) knownAccounts.value = Array.from(map.values());
}
const knownAccountMap = computed(() => new Map(knownAccounts.value.map((a) => [a.id, a])));
async function loadKnownAccountsSilent() {
  if (!canAccessMailTab.value) return;
  try {
    const page = await adminApi.getAccountPage({ limit: 200, offset: 0 });
    if (inboxActive && Array.isArray(page?.items)) registerObservedAccounts(page.items);
  } catch { /* silent */ }
}
const hasRouteAliasTarget = () => Boolean((route.query?.alias_id && Number(route.query.alias_id) > 0) || String(route.query?.address || "").trim());

function selectInboxTab(nextTab) {
  const normalized = resolveInboxTab(nextTab);
  activeInboxTab.value = normalized;
  const nextQuery = { ...route.query };
  if (normalized === "unattributed") nextQuery.tab = "unattributed";
  else delete nextQuery.tab;
  void router.replace({ name: "inbox", query: nextQuery });
  if (normalized === "mail" && canAccessMailTab.value && !alias.value && !globalSearchedOnce.value) void loadGlobalInboxMessages({ resetOffset: true });
}

watch([() => route.query?.tab, canAccessMailTab], ([nextTab, mailAllowed]) => {
  activeInboxTab.value = resolveInboxTab(nextTab);
  if (!mailAllowed && nextTab !== "unattributed") void router.replace({ name: "inbox", query: { ...route.query, tab: "unattributed" } });
}, { immediate: true });

function cancelBadgeRequest() {
  badgeController?.abort();
  badgeController = null;
}
watch([activeInboxTab, canAccessUnattributedTab], cancelBadgeRequest);

async function refreshUnattributedBadgeSilent() {
  if (!inboxActive || !canAccessUnattributedTab.value || activeInboxTab.value === "unattributed") return;
  cancelBadgeRequest();
  const controller = new AbortController();
  badgeController = controller;
  try {
    const items = await adminApi.listUnattributedMessages({ status: "pending", limit: 100 }, { signal: controller.signal });
    if (inboxActive && badgeController === controller && canAccessUnattributedTab.value &&
        activeInboxTab.value !== "unattributed" && Array.isArray(items)) unattributedCount.value = items.length;
  } catch { /* Keep the last count on transient errors. */ }
  finally {
    if (badgeController === controller) badgeController = null;
  }
}

onMounted(() => {
  void refreshUnattributedBadgeSilent();
  if (canAccessMailTab.value && activeInboxTab.value === "mail") void loadKnownAccountsSilent();
  if (canAccessMailTab.value && activeInboxTab.value === "mail" && !hasRouteAliasTarget() && !alias.value) {
    void loadGlobalInboxMessages({ resetOffset: true });
  }
});

onDeactivated(() => { inboxActive = false; cancelBadgeRequest(); });
onActivated(() => {
  if (inboxActive) return;
  inboxActive = true;
  void refreshUnattributedBadgeSilent();
  if (!canAccessMailTab.value || activeInboxTab.value !== "mail" || loading.value || syncing.value) return;
  if (alias.value?.id) void loadMailbox({ aliasId: alias.value.id, address: alias.value.address, tag: activeTag.value, updateRoute: false, preserveAliasOnError: true, silent: true });
  else void loadGlobalInboxMessages({ silent: true });
});

const recentLookupScope = () => ({ adminBasePath: ADMIN_BASE_PATH, username: auth.state.username || "" });
const searchDraft = ref("");
const lastTypedQuery = ref("");
const skipNextEnterLookup = ref(false);
const recentLookups = shallowRef(loadRecentInboxLookups(undefined, recentLookupScope()));
const alias = shallowRef(null);
const messages = shallowRef([]);
const totalArchived = ref(0);
const syncWarning = ref("");
const activeTag = ref("");
const remoteImages = ref(false);
const loading = ref(false);
const syncing = ref(false);
const loadError = ref(null);
const hasLoadedMailOnce = ref(false);
const isInitialMailLoading = computed(() => Boolean(canAccessMailTab.value && !hasLoadedMailOnce.value && !loadError.value));

const {
  keyword: mailKeyword, attachmentFilter, filteredMessages, shownCount: filteredShownCount, totalCount: filteredTotalCount, remoteParams: mailRemoteParams,
  setKeyword: handleMailKeywordUpdate, submitSearchNow: handleMailSearchSubmit, setAttachmentFilter: handleAttachmentFilterUpdate,
  clearFilters: handleClearMailFilters, resetForNewMailbox: resetMailFilters, dispose: disposeMailFilters,
} = useInboxMessageFilter(messages, {
  totalArchivedRef: totalArchived,
  onRemoteChange: () => {
    if (!canAccessMailTab.value) return;
    if (alias.value?.id) void loadMailbox({ aliasId: alias.value.id, address: alias.value.address, tag: activeTag.value, updateRoute: false, preserveAliasOnError: true });
    else void loadGlobalInboxMessages({ resetOffset: true });
  },
});

const displayedFilterTotalCount = computed(() =>
  !alias.value && !mailRemoteParams.value.q && !mailRemoteParams.value.hasAttachment && totalArchived.value > filteredTotalCount.value ? totalArchived.value : filteredTotalCount.value,
);

const sortedFilteredMessages = computed(() =>
  inboxSearch.sortInboxMessagesClient(filteredMessages.value, { sort: mailSort.value, order: mailOrder.value }),
);

const mailboxGate = createLatestRequestGate();
let mailboxAbortController = null;
let syncAbortController = null;
let suggestAbortController = null;
let syncOpSeq = 0;
let activeSyncOpId = 0;
let syncingRouteQuery = false;

function abortMailboxRequest() { if (mailboxAbortController) { mailboxAbortController.abort(); mailboxAbortController = null; } }
function abortSyncRequest() {
  if (syncAbortController) { syncAbortController.abort(); syncAbortController = null; }
  syncOpSeq += 1; activeSyncOpId = 0; syncing.value = false;
}
function abortSuggestRequest() { if (suggestAbortController) { suggestAbortController.abort(); suggestAbortController = null; } }

onBeforeUnmount(() => {
  inboxActive = false;
  cancelBadgeRequest();
  abortMailboxRequest(); abortSyncRequest(); abortSuggestRequest();
  disposeMailFilters(); mailboxGate.deactivate();
});

watch(() => auth.state.username, () => { recentLookups.value = loadRecentInboxLookups(undefined, recentLookupScope()); });

function resolveMessageAliasAddress(msg) {
  if (!msg || typeof msg !== "object") return "";
  if (msg.alias_address || msg.aliasAddress) return String(msg.alias_address || msg.aliasAddress);
  const toField = Array.isArray(msg.to) ? msg.to[0] : msg.to;
  return typeof toField === "string" ? toField : toField && typeof toField === "object" ? String(toField.email || toField.address || "") : "";
}
const resolveMessageAliasLabel = (msg) => (msg && typeof msg === "object" ? String(msg.alias_label || msg.alias_remark || msg.aliasLabel || msg.aliasRemark || "") : "");
function resolveMessageAccountEmail(msg) {
  if (!msg || typeof msg !== "object") return "";
  const direct = String(msg.account_email || msg.account_apple_id || msg.accountEmail || msg.accountAppleId || "").trim();
  if (direct && !/^#\d+$/.test(direct)) return direct;
  const accId = Math.trunc(Number(msg.account_id || msg.accountId || 0));
  return accId > 0 && knownAccountMap.value.has(accId) ? knownAccountMap.value.get(accId).email : "";
}
const globalConcentrationHint = computed(() => {
  if (alias.value || selectedAccountIds.value.length > 0) return null;
  const list = sortedFilteredMessages.value;
  if (!Array.isArray(list) || list.length < 2) return null;
  const pageAccKeys = new Set();
  let firstAccId = 0;
  let firstAccEmail = "";
  const aliasMap = new Map();
  for (const msg of list) {
    const email = resolveMessageAccountEmail(msg);
    const id = Math.trunc(Number(msg?.account_id || msg?.accountId || 0));
    const key = email ? email.toLowerCase() : id > 0 ? `id:${id}` : "";
    if (!key) return null;
    pageAccKeys.add(key);
    if (pageAccKeys.size > 1) return null;
    if (!firstAccEmail && email) firstAccEmail = email;
    if (!firstAccId && id > 0) firstAccId = id;
    const addr = resolveMessageAliasAddress(msg);
    if (addr && !aliasMap.has(addr.toLowerCase()) && aliasMap.size < 4) {
      aliasMap.set(addr.toLowerCase(), { address: addr, label: resolveMessageAliasLabel(msg), msg });
    }
  }
  if (!firstAccEmail) return null;
  const otherAccounts = knownAccounts.value.filter((a) => a.id !== firstAccId && a.email.toLowerCase() !== firstAccEmail.toLowerCase()).slice(0, 5);
  const distinctRecentEmails = new Set(knownAccounts.value.map((a) => a.email.toLowerCase()));
  for (const r of recentLookups.value) if (r?.accountEmail) distinctRecentEmails.add(String(r.accountEmail).toLowerCase());
  distinctRecentEmails.add(firstAccEmail.toLowerCase());
  if (distinctRecentEmails.size <= 1 && otherAccounts.length === 0) return null;
  return { pageCount: list.length, accountId: firstAccId, accountEmail: firstAccEmail, otherAccounts, aliasShortcuts: Array.from(aliasMap.values()) };
});

async function fetchMailboxSuggestions(queryString, callback) {
  if (!canAccessMailTab.value) { callback([]); return; }
  abortSuggestRequest();
  suggestAbortController = new AbortController();
  const signal = suggestAbortController.signal;
  const trimmed = String(queryString || "").trim();
  try {
    const data = await inboxSearch.suggestAdminInboxAliases({ q: trimmed, accountIds: selectedAccountIds.value, limit: 12, signal });
    callback(Array.isArray(data?.items) ? data.items : []);
  } catch (error) {
    if (error?.name !== "AbortError") callback([]);
  }
}

function recordRecent(resolvedAlias, tag = "") {
  if (!resolvedAlias?.address) return;
  recentLookups.value = saveRecentInboxLookup({
    id: resolvedAlias.id, address: resolvedAlias.address,
    label: resolvedAlias.label || resolvedAlias.alias_label || resolvedAlias.alias_remark || "",
    accountEmail: resolvedAlias.account_email || resolvedAlias.account_apple_id || resolvedAlias.accountEmail || "",
    tag, viewedAt: new Date().toISOString(),
  }, undefined, recentLookupScope());
}

async function syncRouteQuery(resolvedAlias, tag = "") {
  const nextQuery = {};
  if (resolvedAlias?.id) nextQuery.alias_id = String(resolvedAlias.id);
  if (resolvedAlias?.address) nextQuery.address = resolvedAlias.address;
  if (tag) nextQuery.tag = tag;
  if (route.query.trace_id) nextQuery.trace_id = String(route.query.trace_id);
  if (["alias_id", "address", "tag", "trace_id"].every((k) => String(route.query[k] || "") === String(nextQuery[k] || ""))) return;
  syncingRouteQuery = true;
  try { await router.replace({ query: nextQuery }); } finally { syncingRouteQuery = false; }
}

function applyMessagesPayload(data) {
  if (data?.alias) {
    const rawAlias = data.alias;
    const accId = Math.trunc(Number(rawAlias.account_id || rawAlias.accountId || 0));
    const mappedEmail = !rawAlias.account_email && !rawAlias.account_apple_id && accId > 0 ? knownAccountMap.value.get(accId)?.email : "";
    alias.value = mappedEmail ? { ...rawAlias, account_email: mappedEmail } : rawAlias;
    registerObservedAccounts([alias.value], "owned");
  }
  const rawList = Array.isArray(data?.messages) ? data.messages : Array.isArray(data?.items) ? data.items : [];
  registerObservedAccounts(rawList, "owned");
  messages.value = !data?.alias && !alias.value ? inboxWs.ensureDistinctViewerMessageKeys(rawList) : rawList;
  totalArchived.value = Number(data?.total_archived ?? data?.total ?? rawList.length) || 0;
  hasLoadedMailOnce.value = true;
  syncWarning.value = localizeInboxSyncWarning(data?.sync_warning || "", data?.data_as_of);
}

async function loadGlobalInboxMessages({ resetOffset = false, silent = false, scrollTop = false } = {}) {
  if (!canAccessMailTab.value) return;
  const safeLimit = inboxWs.normalizeInboxGlobalPageSize(globalLimit.value);
  if (safeLimit !== globalLimit.value) globalLimit.value = safeLimit;
  if (resetOffset) globalOffset.value = 0;
  abortMailboxRequest(); abortSyncRequest();
  mailboxAbortController = new AbortController();
  const signal = mailboxAbortController.signal;
  const { q, hasAttachment } = mailRemoteParams.value;
  const accountKey = selectedAccountIds.value.join(",");
  const safeSort = normalizeSortFieldLocal(mailSort.value);
  const ticket = mailboxGate.begin(`global:${accountKey}:${q}:${hasAttachment}:${safeSort}:${mailOrder.value}:${globalLimit.value}:${globalOffset.value}`);
  alias.value = null; activeTag.value = ""; syncWarning.value = "";
  if (!silent) loading.value = true;
  loadError.value = null;
  try {
    const data = await inboxSearch.searchAdminInboxMessages({ accountIds: selectedAccountIds.value, q, hasAttachment, sort: safeSort, order: mailOrder.value, limit: globalLimit.value, offset: globalOffset.value, signal });
    if (!mailboxGate.isCurrent(ticket)) return;
    const nextTotal = Number(data?.total_archived ?? data?.total ?? 0) || 0;
    const clampedOffset = inboxWs.resolveClampedOverflowOffset(globalOffset.value, nextTotal, globalLimit.value);
    if (clampedOffset !== globalOffset.value) { globalOffset.value = clampedOffset; return loadGlobalInboxMessages({ silent, scrollTop }); }
    globalSearchedOnce.value = true;
    applyMessagesPayload(data);
    if (scrollTop) queueMicrotask(() => inboxWs.scrollInboxContainersToTop(inboxRootRef.value, globalPanelRef.value));
  } catch (error) {
    if (error?.name === "AbortError" || !mailboxGate.isCurrent(ticket)) return;
    if (!silent) { messages.value = []; totalArchived.value = 0; }
    hasLoadedMailOnce.value = true;
    loadError.value = error;
  } finally {
    if (mailboxGate.isCurrent(ticket)) loading.value = false;
  }
}

function handleGlobalPageChange(pageOrPayload) {
  const nextOffset = inboxWs.resolveInboxOffsetForPage(pageOrPayload, { pageSize: globalLimit.value, totalArchived: totalArchived.value });
  if (nextOffset === globalOffset.value) return Promise.resolve();
  globalOffset.value = nextOffset;
  return loadGlobalInboxMessages({ scrollTop: true });
}

function handleGlobalPageSizeChange(nextSize) {
  const resolvedSize = inboxWs.normalizeInboxGlobalPageSize(nextSize, globalLimit.value);
  if (resolvedSize === globalLimit.value) return Promise.resolve();
  globalLimit.value = resolvedSize; globalOffset.value = 0;
  mailboxGate.invalidate();
  return loadGlobalInboxMessages({ resetOffset: true, scrollTop: true });
}

function changeGlobalPage(deltaPages) {
  const delta = Math.trunc(Number(deltaPages) || 0);
  return delta !== 0 ? handleGlobalPageChange(currentGlobalPage.value + delta) : Promise.resolve();
}

function fetchAliasMessages(targetId, resolvedTag, signal) {
  const { q, hasAttachment } = mailRemoteParams.value;
  const safeSort = normalizeSortFieldLocal(mailSort.value);
  const hasCustomSort = safeSort !== "received_at" || mailOrder.value !== "desc";
  const limit = q || hasAttachment || hasCustomSort ? 10 : 5;
  if (!hasCustomSort) {
    return adminApi.getAliasMessages(targetId, { limit, tag: resolvedTag, remoteImages: remoteImages.value, q, hasAttachment, signal });
  }
  return inboxSearch.listAliasMessagesSorted(targetId, { limit, tag: resolvedTag, remoteImages: remoteImages.value, q, hasAttachment, sort: safeSort, order: mailOrder.value, signal });
}

async function loadMailbox({ aliasId = null, address = "", tag = "", updateRoute = true, preserveAliasOnError = false, silent = false } = {}) {
  if (!canAccessMailTab.value) return;
  const parsed = parsePlusTagAddress(address);
  const numericId = Number(aliasId);
  const hasAliasId = Number.isFinite(numericId) && numericId > 0;
  if (!hasAliasId && !parsed.normalized) return;

  abortMailboxRequest(); abortSyncRequest();
  mailboxAbortController = new AbortController();
  const signal = mailboxAbortController.signal;
  const { q: sigQ, hasAttachment: sigAtt } = mailRemoteParams.value;
  const ticket = mailboxGate.begin(`${aliasId || ""}:${parsed.normalized}:${tag}:${sigQ}:${sigAtt}:${mailSort.value}:${mailOrder.value}`);
  if (!silent) loading.value = true;
  loadError.value = null;

  try {
    let targetId = hasAliasId ? Math.trunc(numericId) : null;
    let resolvedTag = String(tag || parsed.tag || "").trim();
    if (!targetId) {
      const lookup = await apiRequest(`/inbox/lookup?address=${encodeURIComponent(parsed.normalized)}`, { signal });
      if (!mailboxGate.isCurrent(ticket)) return;
      if (lookup?.alias) { alias.value = lookup.alias; targetId = lookup.alias.id; }
      if (!tag && (lookup?.matched_tag || parsed.tag)) resolvedTag = lookup?.matched_tag || parsed.tag;
    }
    if (!targetId) throw new Error(t("inboxSec.header.aliasNotFound"));

    activeTag.value = resolvedTag;
    const data = await fetchAliasMessages(targetId, resolvedTag, signal);
    if (!mailboxGate.isCurrent(ticket)) return;
    applyMessagesPayload(data);

    const resolvedAlias = data?.alias || alias.value;
    if (resolvedAlias?.address) {
      searchDraft.value = resolvedTag ? `${resolvedAlias.address.split("@")[0]}+${resolvedTag}@${resolvedAlias.address.split("@")[1]}` : resolvedAlias.address;
      recordRecent(resolvedAlias, resolvedTag);
    }
    if (updateRoute && resolvedAlias) await syncRouteQuery(resolvedAlias, resolvedTag);
  } catch (error) {
    if (error?.name === "AbortError" || !mailboxGate.isCurrent(ticket)) return;
    if (!preserveAliasOnError && !silent) {
      alias.value = null; messages.value = []; totalArchived.value = 0; syncWarning.value = ""; activeTag.value = "";
    }
    hasLoadedMailOnce.value = true;
    loadError.value = error;
  } finally {
    if (mailboxGate.isCurrent(ticket)) loading.value = false;
  }
}

watch(() => [route.query.alias_id, route.query.address, route.query.tag, canAccessMailTab.value], ([aliasId, address, tag, mailAllowed]) => {
  if (syncingRouteQuery || !mailAllowed) return;
  const rawAddress = String(address || "").trim();
  const hasId = Boolean(aliasId && Number(aliasId) > 0);
  if (!hasId && !rawAddress) return;
  resetMailFilters(); remoteImages.value = false;
  loadMailbox({ aliasId: hasId ? Number(aliasId) : null, address: rawAddress, tag: String(tag || "").trim(), updateRoute: false });
}, { immediate: true });

function handleSearchInput(value) { lastTypedQuery.value = String(value ?? ""); }
function handleSelectedAccountsChange(nextIds = []) {
  const normalized = inboxSearch.normalizeAccountIdsParam(nextIds);
  const unchanged = inboxWs.areAccountIdListsEqual(normalized, selectedAccountIds.value);
  selectedAccountIds.value = normalized;
  if (alias.value) {
    const aliasAccId = Number(alias.value.account_id || alias.value.accountId || 0);
    if (normalized.length > 0 && aliasAccId > 0 && !normalized.includes(aliasAccId)) void switchToGlobalSearch();
    return;
  }
  if (unchanged && globalSearchedOnce.value) return;
  void loadGlobalInboxMessages({ resetOffset: true, scrollTop: true });
}
function handleMailSortChange(payload = {}) {
  const nextSort = normalizeSortFieldLocal(payload?.sort || mailSort.value);
  const nextOrder = String(payload?.order || mailOrder.value || "desc").trim().toLowerCase() === "asc" ? "asc" : "desc";
  if (mailSort.value === nextSort && mailOrder.value === nextOrder) return;
  mailSort.value = nextSort; mailOrder.value = nextOrder;
  if (alias.value?.id) void loadMailbox({ aliasId: alias.value.id, address: alias.value.address, tag: activeTag.value, updateRoute: false, preserveAliasOnError: true });
  else void loadGlobalInboxMessages({ resetOffset: true, scrollTop: true });
}
function toggleGlobalTimeOrder() { handleMailSortChange(isDefaultMailSort.value ? { sort: "received_at", order: "asc" } : { sort: "received_at", order: "desc" }); }
function focusAccountById(accountId) { const id = Math.trunc(Number(accountId || 0)); if (id > 0) handleSelectedAccountsChange([id]); }
async function switchToGlobalSearch() {
  alias.value = null; activeTag.value = ""; searchDraft.value = ""; remoteImages.value = false;
  await syncRouteQuery(null, "");
  await loadGlobalInboxMessages({ resetOffset: true, scrollTop: true });
}
function openMailboxFromMessage(msg) {
  if (!msg) return Promise.resolve();
  const aliasId = Number(msg.alias_id || msg.aliasId || 0);
  resetMailFilters(); remoteImages.value = false;
  return loadMailbox({ aliasId: aliasId > 0 ? aliasId : null, address: resolveMessageAliasAddress(msg) });
}
function submitLookup() {
  if (skipNextEnterLookup.value) { skipNextEnterLookup.value = false; return; }
  const trimmed = String(searchDraft.value || "").trim();
  if (!trimmed) { if (!alias.value) void loadGlobalInboxMessages({ resetOffset: true, scrollTop: true }); return; }
  if (!trimmed.includes("@")) {
    alias.value = null; activeTag.value = ""; void syncRouteQuery(null, "");
    handleMailKeywordUpdate(trimmed); handleMailSearchSubmit();
    return;
  }
  resetMailFilters(); remoteImages.value = false; loadMailbox({ address: trimmed });
}
function handleSuggestionSelect(item) {
  if (!item) return;
  skipNextEnterLookup.value = true; queueMicrotask(() => { skipNextEnterLookup.value = false; });
  const parsed = parsePlusTagAddress(lastTypedQuery.value || searchDraft.value);
  const tag = parsed.rootAddress && parsed.rootAddress === String(item.address || "").toLowerCase() ? parsed.tag : "";
  resetMailFilters(); remoteImages.value = false; loadMailbox({ aliasId: item.id, address: item.address, tag });
}
function selectRecentLookup(item) { resetMailFilters(); remoteImages.value = false; loadMailbox({ aliasId: item.id, address: item.address, tag: item.tag || "" }); }
function handleClearRecent() { recentLookups.value = clearRecentInboxLookups(undefined, { ...recentLookupScope(), clearLegacy: true }); }

async function handleSync() {
  if (!canAccessMailTab.value) return;
  const targetId = alias.value?.id;
  if (!targetId || syncing.value) return;
  abortSyncRequest();
  const currentSyncOpId = ++syncOpSeq;
  activeSyncOpId = currentSyncOpId;
  const controller = new AbortController();
  syncAbortController = controller;
  syncing.value = true; loadError.value = null;
  try {
    const data = await apiRequest(`/aliases/${encodeURIComponent(targetId)}/messages/sync`, {
      method: "POST", body: { limit: 5, tag: activeTag.value, remote_images: remoteImages.value },
      csrfToken: auth.state.csrfToken, signal: controller.signal,
    });
    if (activeSyncOpId !== currentSyncOpId || Number(alias.value?.id) !== Number(targetId)) return;
    abortMailboxRequest(); mailboxGate.invalidate(); loading.value = false;
    applyMessagesPayload(data);
    if (!data?.sync_warning) successMessage(t("inboxSec.header.syncedSuccess"));
  } catch (error) {
    if (error?.name !== "AbortError" && activeSyncOpId === currentSyncOpId) showRequestError(error, t("inboxSec.header.syncFailed"));
  } finally {
    if (activeSyncOpId === currentSyncOpId) {
      activeSyncOpId = 0;
      if (syncAbortController === controller) syncAbortController = null;
      syncing.value = false;
    }
  }
}

function handleClearTag() { if (alias.value?.id) loadMailbox({ aliasId: alias.value.id, address: alias.value.address, tag: "" }); }
function handleToggleRemoteImages() {
  if (!alias.value?.id) return;
  remoteImages.value = !remoteImages.value;
  loadMailbox({ aliasId: alias.value.id, address: alias.value.address, tag: activeTag.value, updateRoute: false, preserveAliasOnError: true });
}

async function revealAliasIfNeeded(targetAlias) {
  const targetId = targetAlias?.id || alias.value?.id;
  if (!targetId) return targetAlias || alias.value || null;
  const res = await adminApi.revealAliasCredentials(targetId, auth.state.csrfToken);
  const revealed = res?.alias || res || null;
  if (revealed && alias.value && Number(alias.value.id) === Number(targetId)) alias.value = { ...alias.value, ...revealed };
  return revealed ? { ...(targetAlias || {}), ...revealed } : targetAlias;
}

async function copyAliasLinkField(targetAlias, extractPath, buildFullUrl, okMsg) {
  try {
    let resolved = targetAlias || alias.value;
    let path = extractPath(resolved);
    if (!path && resolved?.id) { resolved = await revealAliasIfNeeded(resolved); path = extractPath(resolved); }
    if (!path) return;
    if (await copyText(buildFullUrl(path))) successMessage(okMsg);
    else showRequestError(new Error(t("inboxSec.header.copyManualErr")));
  } catch (error) { showRequestError(error); }
}

const handleCopyShare = (targetAlias) => copyAliasLinkField(targetAlias, (a) => a?.inbox_share_path || a?.inboxSharePath, buildInboxShareLink, t("inboxSec.header.shareCopied"));
const handleCopyOtpLink = (targetAlias) => copyAliasLinkField(targetAlias, (a) => a?.otp_url_path || a?.otpUrlPath || a?.direct_link_path || a?.directLinkPath, buildOTPDirectLink, t("inboxSec.header.otpLinkCopied"));

watch(() => route.query?.trace_id, (rawTraceId, prevTraceId) => {
  const normalized = String(rawTraceId || "").trim();
  if (normalized) { journeyTraceId.value = normalized; journeyMessageId.value = null; journeyDrawerVisible.value = true; }
  else if (String(prevTraceId || "").trim() && !syncingRouteQuery) { journeyTraceId.value = ""; journeyDrawerVisible.value = false; }
}, { immediate: true });

function openJourneyDrawer(targetMsg = null) {
  const candidate = targetMsg || sortedFilteredMessages.value[0] || messages.value[0];
  const explicitMsgId = Number(candidate?.archive_id || candidate?.message_id || candidate?.id || 0);
  if (!journeyTraceId.value && Number.isInteger(explicitMsgId) && explicitMsgId > 0) journeyMessageId.value = explicitMsgId;
  journeyDrawerVisible.value = true;
}

function handleJourneyDrawerVisibleChange(nextOpen, { syncRoute = true } = {}) {
  journeyDrawerVisible.value = Boolean(nextOpen);
  if (!nextOpen) {
    journeyTraceId.value = ""; journeyMessageId.value = null;
    if (syncRoute && route.query?.trace_id) {
      const nextQuery = { ...route.query }; delete nextQuery.trace_id;
      void router.replace({ name: "inbox", query: nextQuery });
    }
  }
}
function handleJourneyTraceChange(nextTraceId) {
  const normalized = String(nextTraceId || "").trim();
  if (!normalized) return;
  journeyTraceId.value = normalized;
  if (String(route.query?.trace_id || "") !== normalized) void router.replace({ name: "inbox", query: { ...route.query, trace_id: normalized } });
}
function handleOpenJourneyAccount(accountId) {
  if (!accountId) return;
  handleJourneyDrawerVisibleChange(false, { syncRoute: false });
  void router.push({ name: "account-detail", params: { id: accountId } });
}
function handleOpenAccount(targetAlias) {
  const accountId = targetAlias?.account_id || targetAlias?.accountId;
  if (accountId) router.push({ name: "account-detail", params: { id: accountId } });
}
</script>

<style scoped>
.inbox-header-actions { display: inline-flex; align-items: center; flex-wrap: wrap; gap: 8px 12px; }
.inbox-perm-note { font-size: 12px; }
.inbox-ondemand-note { padding: 10px 14px; border-radius: 12px; background: var(--lg-info-bg); color: var(--lg-info-fg); font-size: 13px; line-height: 1.5; }
.inbox-tab-badge { display: inline-grid; place-items: center; min-width: 18px; height: 18px; margin-left: 5px; padding: 0 5px; border-radius: 999px; background: var(--lg-warn-bg); color: var(--lg-warn-fg); font-size: 11px; font-weight: 700; font-variant-numeric: tabular-nums lining-nums; }
</style>
