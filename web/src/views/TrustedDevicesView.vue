<template>
  <section class="page-stack td-page">
    <div class="td-ambient" aria-hidden="true" />
    <header class="td-page__toolbar lg-crystal-bar lg-conic-rim">
      <div class="td-page__intro">
        <span class="td-page__eyebrow">{{ t("accountsSec.devices.eyebrow", {}, "受信任设备") }}</span>
        <h2>{{ t("accountsSec.devices.heroTitle", {}, "受信任设备与登录验证码") }}</h2>
        <p>{{ t("accountsSec.devices.heroSubtitle", {}, "选择 Apple 账号，离线生成 6 位登录验证码并管理虚拟受信任设备与实时接收。") }}</p>
      </div>
      <div class="td-page__actions">
        <el-button plain :icon="Refresh" :loading="loading" @click="loadAccounts()">
          {{ tt("刷新列表", "Refresh") }}
        </el-button>
        <el-button type="primary" :icon="Plus" @click="router.push({ name: 'account-new' })">
          {{ t("accountsSec.devices.addVirtualMacBtn", {}, "接入新虚拟 Mac") }}
        </el-button>
      </div>
    </header>

    <RequestAlert v-if="error" :error="error" closable @close="error = null" />

    <div v-if="loading && !accounts.length && !appliedSearch" class="td-page__card lg-surface lg-crystal-panel lg-conic-rim">
      <el-skeleton :rows="4" animated />
    </div>

    <div v-else-if="!accounts.length && !appliedSearch && !accountsHasMore" class="td-page__card td-page__empty lg-surface lg-crystal-panel lg-conic-rim">
      <h3>{{ t("accountsSec.devices.emptyTitle", {}, "暂无已接入虚拟设备的 iCloud 账号") }}</h3>
      <p>{{ t("accountsSec.devices.emptyDesc", {}, "通过「Apple 设备一键登录」接入账号后，即可分配独立虚拟 Mac 并离线生成 6 位验证码。") }}</p>
      <el-button type="primary" @click="router.push({ name: 'account-new' })">
        {{ t("accountsSec.devices.emptyCta", {}, "接入第一个虚拟 Mac") }}
      </el-button>
    </div>

    <div v-else class="td-workspace">
      <button
        type="button"
        class="td-mobile-switcher-toggle lg-surface lg-crystal-bar lg-conic-rim"
        :aria-expanded="mobileSwitcherOpen ? 'true' : 'false'"
        @click="mobileSwitcherOpen = !mobileSwitcherOpen"
      >
        <span class="td-mobile-switcher-toggle__current">
          <strong>{{ selectedAccountDisplayName || t("accountsSec.devices.selectAccountPlaceholder", {}, "选择账号") }}</strong>
          <small>{{ selectedAccount?.appleLoginId || selectedAccount?.email || "" }}</small>
        </span>
        <span class="td-mobile-switcher-toggle__action">
          {{
            mobileSwitcherOpen
              ? t("accountsSec.devices.collapseList", {}, "收起列表 ▴")
              : t("accountsSec.devices.switchAccountFmt", { count: formatNumber(accountsTotal || filteredAccounts.length) }, "切换账号 ▾")
          }}
        </span>
      </button>

      <TrustedDeviceAccountSwitcher
        v-model:search-text="searchText"
        :class="{ 'is-mobile-collapsed': !mobileSwitcherOpen }"
        :accounts="filteredAccounts"
        :accounts-total="accountsTotal"
        :accounts-has-more="accountsHasMore"
        :loading="loading"
        :loading-more="loadingMore"
        :applied-search="appliedSearch"
        :selected-account-id="selectedAccountId"
        :load-more-label="t('accountsSec.devices.loadMoreFmt', { shown: formatNumber(filteredAccounts.length), total: formatNumber(accountsTotal) }, '加载更多')"
        @schedule-search="scheduleAccountSearch"
        @apply-search="applyAccountSearchNow"
        @select="selectAccount"
        @load-more="loadMoreAccounts"
      />

      <div v-if="selectedAccount" class="td-stage">
        <div class="td-stage__bar lg-surface lg-crystal-bar lg-conic-rim">
          <div class="td-stage__identity">
            <strong>{{ selectedAccountDisplayName }}</strong>
            <span class="td-stage__email">{{ selectedAccount.appleLoginId || selectedAccount.email }}</span>
            <el-tag v-if="selectedOsBadge" size="small" type="info" effect="plain" disable-transitions>{{ selectedOsBadge }}</el-tag>
            <el-tag v-if="nativeLoading && !nativeLoadedOnce" size="small" type="info" effect="plain" disable-transitions>
              {{ t("accountsSec.devices.statusLoading", {}, "状态加载中…") }}
            </el-tag>
            <el-tag v-else-if="selectedAccount.enabled === false" size="small" type="info" effect="plain" disable-transitions>
              {{ tt("已停用", "Disabled") }}
            </el-tag>
          </div>
          <div class="td-stage__links">
            <el-button size="small" plain @click="doctorDrawerVisible = true">
              {{ t("accountsSec.devices.doctorBtn", {}, "设备健康诊断") }}
            </el-button>
            <el-button size="small" plain @click="router.push({ name: 'account-detail', params: { id: selectedAccount.id } })">
              {{ t("accountsSec.devices.goDetailBtn", {}, "账号详情 ↗") }}
            </el-button>
            <el-button size="small" plain @click="router.push({ name: 'approvals', query: { account_id: String(selectedAccount.id) } })">
              {{ t("accountsSec.devices.goApprovalsBtn", {}, "待办验证 ↗") }}
            </el-button>
          </div>
        </div>

        <RequestAlert
          v-if="nativeError"
          :error="nativeError"
          closable
          @close="nativeError = null"
        />

        <AppleAPSPanel
          :key="selectedAccount.id"
          ref="apsPanelRef"
          :account-id="selectedAccount.id"
          :account-email="selectedAccount.appleLoginId || selectedAccount.email"
          :account-enabled="selectedAccount.enabled"
          :native-authenticated="nativeAuthenticated"
          :native-auth-loading="nativeLoading && !nativeLoadedOnce"
          :device-token-missing="Boolean(nativeLoadedOnce && nativeAuthenticated && nativeAuth && nativeAuth.hasDeviceToken === false)"
          :csrf-token="auth.state.csrfToken"
          @updated="loadNativeState"
          @request-native-login="openNativeLoginDialog"
        />

        <DevicePostureSummaryCard
          :key="`posture-${selectedAccountId}-${selectedAccount.id}`"
          ref="postureCardRef"
          :account-id="selectedAccount.id"
          @open-fidelity-drawer="doctorDrawerVisible = true"
          @navigate="(target) => router.push(target)"
        />

        <DeviceAppPasswordsCard
          :key="`app-passwords-${selectedAccountId}-${selectedAccount.id}`"
          ref="appPasswordsCardRef"
          :account-id="selectedAccount.id"
          :account-email="selectedAccount.appleLoginId || selectedAccount.email"
          :csrf-token="auth.state.csrfToken"
          @updated="loadNativeState"
        />

        <DeviceFidelityDrawer
          v-model="doctorDrawerVisible"
          :account-id="selectedAccount.id"
          :csrf-token="auth.state.csrfToken"
          @goal-triggered="handleDoctorGoalTriggered"
          @repair-action="handleDoctorRepairAction"
        />
      </div>
    </div>

    <TrustedDeviceNativeLoginDialog
      v-model="loginDialogVisible"
      v-model:login-password="loginPassword"
      v-model:use-saved-password-on-login="useSavedPasswordOnLogin"
      v-model:use-local-code-on-login="useLocalCodeOnLogin"
      v-model:verify-method="verifyMethod"
      v-model:selected-phone-id="selectedPhoneId"
      v-model:verify-code="verifyCode"
      :account-identifier="selectedAccount?.appleLoginId || selectedAccount?.email || ''"
      :has-aps-credential="Boolean(nativeAuth?.hasApsCredential)"
      :has-saved-password="Boolean(nativeAuth?.hasSavedPassword)"
      :login-mode="loginMode"
      :login-step="loginStep"
      :login-loading="loginLoading"
      :local-code-loading="localCodeLoading"
      :code-req-loading="codeReqLoading"
      :login-error="loginError"
      :challenge-id="challengeId"
      :verification-owner-banner="verificationOwnerBanner"
      :verify-hint="verifyHint"
      :local-code-eligible="localCodeEligible"
      :no-trusted-devices="noTrustedDevices"
      :trusted-device-names="sanitizedTrustedDeviceNames"
      :trusted-device-count="trustedDeviceCount"
      :trusted-phones="trustedPhones"
      :request-after="requestAfter"
      @clear-error="loginError = null"
      @closed="resetLoginDialog"
      @return-login="returnToLoginStep"
      @submit-login="submitNativeLogin"
      @submit-verify="submitNativeVerify"
      @fill-local-code="fillLocalCode"
      @request-remote-code="requestRemoteCode"
    />
  </section>
</template>

<script setup>
import { Plus, Refresh } from "@element-plus/icons-vue";
import { ElMessageBox } from "element-plus";
import { computed, onActivated, onBeforeUnmount, onDeactivated, onMounted, ref, shallowRef, watch } from "vue";
import { useRoute, useRouter } from "vue-router";

import { getAccount, getAccountNativeAuth, getAccountPage } from "../api/admin.js";
import { fetchAccountAPSStatus } from "../api/admin/apsStatus.js";
import AppleAPSPanel from "../components/AppleAPSPanel.vue";
import { warmCrossAccountDeviceSnapshots } from "../components/aps/apsDeviceHelpers.js";
import DeviceFidelityDrawer from "../components/DeviceFidelityDrawer.vue";
import RequestAlert from "../components/RequestAlert.vue";
import DeviceAppPasswordsCard from "../components/devices/DeviceAppPasswordsCard.vue";
import DevicePostureSummaryCard from "../components/devices/DevicePostureSummaryCard.vue";
import TrustedDeviceAccountSwitcher from "../components/devices/TrustedDeviceAccountSwitcher.vue";
import TrustedDeviceNativeLoginDialog from "../components/devices/TrustedDeviceNativeLoginDialog.vue";
import { useTrustedDeviceNativeLogin } from "../composables/devices/useTrustedDeviceNativeLogin.js";
import * as i18nMod from "../i18n/index.js";
import { useAuth } from "../stores/auth.js";
import { createLatestRequestGate } from "../utils/asyncState.js";
import { resolveDeviceFilterAccount, resolveEffectiveDeviceAction } from "../utils/capabilityNavigation.js";
import { normalizeAppleOsDisplay, sanitizeTrustedDeviceName } from "../utils/deviceDoctorSemantics.js";
import { formatNumber } from "../utils/format.js";

defineOptions({ name: "TrustedDevicesView" });

const _i18n = typeof i18nMod !== "undefined" && typeof i18nMod.useI18n === "function" ? i18nMod.useI18n() : null;
const t = (key, params = {}, fallback = "") =>
  _i18n ? _i18n.t(key, params, fallback) : String(fallback || key).replace(/\{(\w+)\}/g, (_, k) => params[k] ?? "");
const tt = (zh, en, params = {}) =>
  _i18n ? _i18n.tt(zh, en, params) : String(zh || "").replace(/\{(\w+)\}/g, (_, k) => params[k] ?? "");

const route = useRoute();
const router = useRouter();
const auth = useAuth();

const loading = ref(false);
const loadingMore = ref(false);
const error = ref(null);
const accounts = shallowRef([]);
const accountsTotal = ref(0);
const accountsHasMore = ref(false);
const accountsOffset = ref(0);
const searchText = ref("");
const appliedSearch = ref("");
const selectedAccountId = ref(0);
const mobileSwitcherOpen = ref(false);
const nativeAuth = shallowRef(null);
const nativeAuthAccountId = ref(0);
const nativeError = ref(null);
const nativeLoading = ref(false);
const nativeLoadedOnce = ref(false);
const apsPanelRef = ref(null);
const postureCardRef = ref(null);
const appPasswordsCardRef = ref(null);
const doctorDrawerVisible = ref(false);
const accountLoadGate = createLatestRequestGate();
const ACCOUNT_PAGE_LIMIT = 50;
const MAX_AUTO_SKIP_PAGES = 100;
let searchDebounceTimer = null;
let accountAbortController = null;
let filterAbortController = null;
let filterReqSeq = 0;
let filterSyncPending = false;
let pendingFilterTargetId = 0;
let pageActive = true;
let alive = true;
let nativeSeq = 0;
const prewarmedDeviceAccountIds = new Set();

const filteredAccounts = computed(() => accounts.value);
const selectedAccount = computed(
  () => accounts.value.find((item) => item.id === selectedAccountId.value) || null,
);
const selectedAccountDisplayName = computed(() =>
  sanitizeTrustedDeviceName(
    selectedAccount.value?.name,
    selectedAccount.value?.email || "",
  ),
);
const nativeAuthenticated = computed(() => nativeAuth.value?.status === "authenticated");
const selectedOsBadge = computed(() => {
  const rawDisplay =
    nativeAuth.value?.osDisplay ||
    nativeAuth.value?.os_display ||
    selectedAccount.value?.osDisplay ||
    selectedAccount.value?.os_display ||
    "";
  const rawVersion =
    nativeAuth.value?.osVersion ||
    nativeAuth.value?.os_version ||
    selectedAccount.value?.osVersion ||
    selectedAccount.value?.os_version ||
    "";
  return rawDisplay || rawVersion ? normalizeAppleOsDisplay(rawVersion, rawDisplay) : "";
});

async function loadNativeState() {
  const id = selectedAccount.value?.id;
  const currentSeq = ++nativeSeq;
  if (!id) {
    nativeAuth.value = null;
    nativeAuthAccountId.value = 0;
    nativeError.value = null;
    nativeLoading.value = false;
    nativeLoadedOnce.value = false;
    return;
  }
  nativeLoading.value = true;
  nativeError.value = null;
  try {
    const res = await getAccountNativeAuth(id);
    if (alive && currentSeq === nativeSeq) {
      nativeAuth.value = res;
      nativeAuthAccountId.value = id;
      nativeError.value = null;
      nativeLoadedOnce.value = true;
    }
  } catch (err) {
    if (alive && currentSeq === nativeSeq) {
      if (nativeAuthAccountId.value !== id) {
        nativeAuth.value = null;
      }
      nativeError.value = err;
    }
  } finally {
    if (alive && currentSeq === nativeSeq) {
      nativeLoading.value = false;
    }
  }
  if (alive && currentSeq === nativeSeq) {
    if (pendingFilterTargetId && pendingFilterTargetId === id) pendingFilterTargetId = 0;
    if (!loading.value && pageActive) applyRouteActionIfNeeded();
  }
}

async function refreshActivePanels() {
  await loadNativeState();
  apsPanelRef.value?.reload?.();
  postureCardRef.value?.reload?.();
  appPasswordsCardRef.value?.reload?.();
}

function handleDoctorGoalTriggered() {
  void refreshActivePanels();
}

function handleDoctorRepairAction(payload) {
  const action = typeof payload === "string" ? payload : payload?.action;
  if (!action || !selectedAccount.value?.id) return;
  doctorDrawerVisible.value = false;
  if (action === "refresh_device_credentials") openNativeLoginDialog({ mode: "refresh_device_credentials" });
  else if (action === "open_native_login") openNativeLoginDialog({ mode: "login" });
  else if (action === "register_device") void apsPanelRef.value?.registerDevice?.();
  else if (action === "generate_code") void apsPanelRef.value?.generateCode?.();
  else if (action === "sync_devices") void apsPanelRef.value?.syncDevices?.();
}

const {
  loginDialogVisible, loginMode, loginStep, loginLoading, localCodeLoading, codeReqLoading,
  loginError, loginPassword, useSavedPasswordOnLogin, useLocalCodeOnLogin, challengeId,
  verifyMethod, localCodeEligible, trustedDeviceCount, trustedDeviceNames, noTrustedDevices,
  trustedPhones, selectedPhoneId, requestAfter, verifyCode, verificationOwnerBanner, verifyHint,
  resetLoginDialog, returnToLoginStep, openNativeLoginDialog, submitNativeLogin,
  fillLocalCode, requestRemoteCode, submitNativeVerify,
} = useTrustedDeviceNativeLogin({
  selectedAccount, nativeAuth, getCsrfToken: () => auth.state.csrfToken,
  onAuthenticated: refreshActivePanels, isAlive: () => alive,
});
const sanitizedTrustedDeviceNames = computed(() =>
  (Array.isArray(trustedDeviceNames.value) ? trustedDeviceNames.value : [])
    .map((item) => sanitizeTrustedDeviceName(item))
    .filter(Boolean),
);

function selectAccount(id) {
  selectedAccountId.value = Number(id) || 0;
  mobileSwitcherOpen.value = false;
  if (Number(route.query.account) !== selectedAccountId.value) {
    router.replace({ query: { ...route.query, account: String(selectedAccountId.value) } });
  }
}

function scheduleAccountSearch() {
  if (searchDebounceTimer !== null) clearTimeout(searchDebounceTimer);
  searchDebounceTimer = setTimeout(() => {
    searchDebounceTimer = null;
    void loadAccounts({ query: searchText.value, append: false });
  }, 220);
}

function applyAccountSearchNow() {
  if (searchDebounceTimer !== null) {
    clearTimeout(searchDebounceTimer);
    searchDebounceTimer = null;
  }
  void loadAccounts({ query: searchText.value, append: false });
}

function loadMoreAccounts() {
  if (loading.value || loadingMore.value || !accountsHasMore.value) return;
  void loadAccounts({ query: appliedSearch.value, append: true });
}

async function loadAccounts({ query = searchText.value, append = false } = {}) {
  const normalizedQuery = String(query ?? "").trim();
  const requestOffset = append ? accountsOffset.value : 0;
  const ticketKey = `${normalizedQuery}\u0000${requestOffset}`;
  const ticket = accountLoadGate.begin(ticketKey);
  accountAbortController?.abort();
  const controller = new AbortController();
  accountAbortController = controller;

  if (append) loadingMore.value = true;
  else { loading.value = true; appliedSearch.value = normalizedQuery; }
  error.value = null;

  try {
    let currentOffset = requestOffset;
    const collectedIcloud = [];
    let skippedCustomCount = 0;
    let latestTotal = 0;
    let hasMorePages = false;
    let pageAttempts = 0;

    while (pageAttempts < MAX_AUTO_SKIP_PAGES) {
      pageAttempts += 1;
      const page = await getAccountPage({
        query: normalizedQuery, limit: ACCOUNT_PAGE_LIMIT, offset: currentOffset,
        mailboxType: "icloud", signal: controller.signal,
      });
      if (!alive || !accountLoadGate.isCurrent(ticket, ticketKey)) return;
      const rawItems = Array.isArray(page?.items) ? page.items : [];
      const icloudItems = rawItems.filter((item) => String(item?.mailboxType || "icloud").toLowerCase() !== "custom");
      skippedCustomCount += rawItems.length - icloudItems.length;
      collectedIcloud.push(...icloudItems);
      currentOffset += rawItems.length;
      latestTotal = Number(page?.total) || 0;
      hasMorePages = Boolean(page?.hasMore && rawItems.length > 0);
      if (collectedIcloud.length > 0 || !hasMorePages) break;
    }

    if (append) {
      const seen = new Set(accounts.value.map((item) => item.id));
      accounts.value = [...accounts.value, ...collectedIcloud.filter((item) => !seen.has(item.id))];
    } else {
      const seen = new Set();
      accounts.value = collectedIcloud.filter((item) => !seen.has(item.id) && seen.add(item.id));
    }

    accountsOffset.value = currentOffset;
    accountsTotal.value = !hasMorePages && !append
      ? accounts.value.length
      : Math.max(accounts.value.length, latestTotal - skippedCustomCount);
    accountsHasMore.value = hasMorePages;

    const queryId = Number(route.query.account || 0);
    const deferToFilter = Boolean(!append && !normalizedQuery && !queryId && route.query.filter);
    filterSyncPending = deferToFilter;
    pendingFilterTargetId = 0;
    if (!append && !normalizedQuery && queryId && !accounts.value.some((item) => item.id === queryId)) {
      try {
        const detail = await getAccount(queryId, { limit: 1, offset: 0, view: "summary", signal: controller.signal });
        if (alive && accountLoadGate.isCurrent(ticket, ticketKey) && detail?.account &&
          String(detail.account.mailboxType || "icloud").toLowerCase() !== "custom") {
          accounts.value = [detail.account, ...accounts.value];
          accountsTotal.value = Math.max(accountsTotal.value, accounts.value.length);
        }
      } catch {
        // Ignore missing/unauthorized query account fallback
      }
    }

    if (!alive || !accountLoadGate.isCurrent(ticket, ticketKey)) return;
    if (queryId && accounts.value.some((item) => item.id === queryId)) {
      selectedAccountId.value = queryId;
    } else if (!deferToFilter && !accounts.value.some((item) => item.id === selectedAccountId.value)) {
      selectedAccountId.value = accounts.value[0]?.id || 0;
    }

    if (deferToFilter) await applyRouteFilterSelection({ fallbackFirst: true });
    if (accounts.value.length > 1) {
      void warmCrossAccountDeviceSnapshots(accounts.value, fetchAccountAPSStatus, {
        prewarmedIds: prewarmedDeviceAccountIds,
        isAlive: () => alive && pageActive,
      });
    }
  } catch (err) {
    if (alive && err?.name !== "AbortError" && accountLoadGate.isCurrent(ticket, ticketKey)) error.value = err;
  } finally {
    if (alive && accountLoadGate.isCurrent(ticket, ticketKey)) {
      loading.value = false;
      loadingMore.value = false;
      if (!filterSyncPending && !pendingFilterTargetId && selectedAccount.value?.id && nativeAuth.value !== null) {
        applyRouteActionIfNeeded();
      }
    }
    if (accountAbortController === controller) accountAbortController = null;
  }
}

function clearRouteActionQuery() {
  if (!route.query?.action) return;
  const nextQuery = { ...route.query };
  delete nextQuery.action;
  void router.replace({ query: nextQuery });
}

async function confirmAndRunRouteDeviceAction(action, targetAccountId) {
  const accountLabel =
    selectedAccount.value?.appleLoginId ||
    selectedAccount.value?.email ||
    `#${targetAccountId}`;
  const isRegister = action === "register_device";
  const title = isRegister
    ? tt("确认注册虚拟受信任设备", "Confirm Trusted Device Registration")
    : tt("确认生成 6 位登录验证码", "Confirm 6-Digit Verification Code");
  const message = isRegister
    ? tt(
        `链接请求为账号 ${accountLabel} 注册虚拟受信任设备，该操作会向 Apple 发起写入请求。是否继续？`,
        `This link requests registering a virtual trusted device for ${accountLabel}, which sends a write request to Apple. Continue?`,
      )
    : tt(
        `链接请求为账号 ${accountLabel} 生成本机 6 位登录验证码。是否继续？`,
        `This link requests generating a local 6-digit verification code for ${accountLabel}. Continue?`,
      );
  clearRouteActionQuery();
  try {
    await ElMessageBox.confirm(message, title, {
      type: "warning",
      confirmButtonText: tt("确认执行", "Confirm"),
      cancelButtonText: tt("取消", "Cancel"),
    });
  } catch {
    return;
  }
  if (!alive || !pageActive || Number(selectedAccount.value?.id || 0) !== targetAccountId) {
    return;
  }
  if (isRegister) {
    void apsPanelRef.value?.registerDevice?.();
  } else {
    void apsPanelRef.value?.generateCode?.();
  }
}

let consumedRouteActionKey = "";
function applyRouteActionIfNeeded() {
  if (!alive || !pageActive || loading.value || filterSyncPending || (route.name && route.name !== "devices")) return;
  const action = resolveEffectiveDeviceAction(route.query);
  if (!action) { consumedRouteActionKey = ""; return; }
  const id = Number(selectedAccount.value?.id || 0);
  if (!id) return;
  const queryId = Number(route.query?.account || 0);
  if ((queryId && queryId !== id) || (pendingFilterTargetId && pendingFilterTargetId !== id)) return;
  const filterKey = String(route.query?.filter || "").trim().toLowerCase();
  const actionKey = `${id}:${action}:${filterKey}`;
  if (consumedRouteActionKey === actionKey) return;
  consumedRouteActionKey = actionKey;
  if (action === "open_doctor") doctorDrawerVisible.value = true;
  else if (action === "refresh_device_credentials") openNativeLoginDialog({ mode: "refresh_device_credentials" });
  else if (action === "open_native_login") openNativeLoginDialog({ mode: "login" });
  else if (action === "generate_code" || action === "register_device") {
    void confirmAndRunRouteDeviceAction(action, id);
  }
}

async function applyRouteFilterSelection({ fallbackFirst = false } = {}) {
  if (!alive || !pageActive || (route.name && route.name !== "devices")) { filterSyncPending = false; return; }
  const expectedFilter = String(route.query?.filter || "").trim().toLowerCase();
  filterAbortController?.abort();
  filterAbortController = null;
  const seq = ++filterReqSeq;
  if (!expectedFilter || route.query?.account) {
    filterSyncPending = false;
    pendingFilterTargetId = 0;
    if (fallbackFirst && !accounts.value.some((item) => item.id === selectedAccountId.value)) {
      const nextFallbackId = accounts.value[0]?.id || 0;
      if (nextFallbackId !== selectedAccountId.value) nativeAuth.value = null;
      selectedAccountId.value = nextFallbackId;
    }
    if (!loading.value && selectedAccount.value?.id && nativeAuth.value !== null) applyRouteActionIfNeeded();
    return;
  }
  filterSyncPending = true;
  const controller = new AbortController();
  filterAbortController = controller;
  const target = await resolveDeviceFilterAccount(getAccountPage, expectedFilter, controller.signal);
  if (filterAbortController === controller) filterAbortController = null;
  if (!alive || !pageActive || seq !== filterReqSeq || (route.name && route.name !== "devices")) return;
  if (String(route.query?.filter || "").trim().toLowerCase() !== expectedFilter || route.query?.account) return;
  filterSyncPending = false;
  if (!target?.id) {
    pendingFilterTargetId = 0;
    if (fallbackFirst && !accounts.value.some((item) => item.id === selectedAccountId.value)) {
      const nextFallbackId = accounts.value[0]?.id || 0;
      if (nextFallbackId !== selectedAccountId.value) nativeAuth.value = null;
      selectedAccountId.value = nextFallbackId;
    }
    return;
  }
  const nextId = Number(target.id);
  const prevSelectedId = Number(selectedAccount.value?.id || 0);
  if (!accounts.value.some((item) => item.id === nextId)) {
    accounts.value = [target, ...accounts.value];
    accountsTotal.value = Math.max(accountsTotal.value, accounts.value.length);
  }
  selectedAccountId.value = nextId;
  if (prevSelectedId !== nextId) {
    pendingFilterTargetId = nextId;
    nativeAuth.value = null;
    return;
  }
  pendingFilterTargetId = 0;
  if (!loading.value && selectedAccount.value?.id && nativeAuth.value !== null) applyRouteActionIfNeeded();
}

watch(
  () => selectedAccount.value?.id,
  () => {
    nativeAuth.value = null;
    nativeAuthAccountId.value = 0;
    nativeError.value = null;
    loginDialogVisible.value = false;
    resetLoginDialog();
    doctorDrawerVisible.value = false;
    nativeLoadedOnce.value = false;
    if (pageActive) void loadNativeState();
  },
);

async function syncDeviceRoute({ activated = false } = {}) {
  if (!alive || !pageActive || (route.name && route.name !== "devices")) return;
  const previousId = selectedAccount.value?.id;
  const queryId = Number(route.query.account || 0);
  if (queryId && !accounts.value.some((item) => item.id === queryId)) {
    if (!appliedSearch.value) await loadAccounts({ query: "", append: false });
    return;
  }
  if (queryId) {
    if (queryId !== selectedAccountId.value) nativeAuth.value = null;
    selectedAccountId.value = queryId;
  }
  await applyRouteFilterSelection({ fallbackFirst: !selectedAccount.value });
  if (!alive || !pageActive || selectedAccount.value?.id !== previousId) return;
  if (activated) await refreshActivePanels();
  else if (nativeAuth.value !== null) applyRouteActionIfNeeded();
}

watch(
  [() => route.query.account, () => route.query.filter, () => route.query.action],
  () => { void syncDeviceRoute(); },
);

onMounted(() => { void loadAccounts(); });
onActivated(() => {
  if (pageActive) return;
  pageActive = true;
  if (!accounts.value.length) void loadAccounts();
  else void syncDeviceRoute({ activated: true });
});

onDeactivated(() => {
  nativeSeq += 1;
  accountLoadGate.invalidate();
  accountAbortController?.abort();
  loading.value = false;
  loadingMore.value = false;
  pageActive = false; consumedRouteActionKey = ""; filterSyncPending = false; pendingFilterTargetId = 0;
  filterReqSeq += 1; filterAbortController?.abort(); filterAbortController = null;
});

onBeforeUnmount(() => {
  alive = false; pageActive = false; filterReqSeq += 1;
  filterAbortController?.abort(); filterAbortController = null;
  if (searchDebounceTimer !== null) { clearTimeout(searchDebounceTimer); searchDebounceTimer = null; }
  accountLoadGate.deactivate(); accountAbortController?.abort(); resetLoginDialog();
});
</script>

<style scoped>
.td-page { position: relative; gap: 18px; min-width: 0; }
.td-ambient { display: none !important; background: none !important; }
.td-page__toolbar { display: flex; justify-content: space-between; align-items: flex-end; gap: 16px; flex-wrap: wrap; padding: 14px 18px; border-radius: 16px; }
.td-page__intro { display: flex; flex-direction: column; align-items: flex-start; gap: 6px; min-width: 0; }
.td-page__eyebrow { display: block; font-size: 11px; font-weight: 700; letter-spacing: 0.06em; text-transform: uppercase; color: var(--el-color-primary); line-height: 1.35; }
.td-page__intro h2 { margin: 0; font-size: 22px; font-weight: 700; line-height: 1.3; color: var(--el-text-color-primary); }
.td-page__intro p { margin: 0; font-size: 13px; line-height: 1.55; color: var(--el-text-color-secondary); }
.td-stage :deep(.td-section-head > div:first-child),
.td-stage :deep(.td-card__head > div:first-child:not(.td-card__eyebrow-group)),
.td-stage :deep(.td-pairing-banner > div:first-child) { display: flex; flex-direction: column; align-items: flex-start; gap: 6px; }
.td-stage :deep(.td-kicker) { display: inline-block; line-height: 1.4; }
.td-stage :deep(.td-section-card h4) { margin: 0; line-height: 1.35; }
.td-stage :deep(.td-section-card > .td-muted-note) { margin-top: 2px; line-height: 1.6; }
.td-stage :deep(.td-dev-tile__info) { gap: 6px; line-height: 1.45; }
.td-page__actions { display: flex; align-items: center; gap: 8px; flex-wrap: wrap; }
.td-page__card { border-radius: 16px; padding: 20px; }
.td-page__empty { text-align: center; padding: 36px 24px; display: flex; flex-direction: column; align-items: center; gap: 10px; }
.td-page__empty h3, .td-page__empty p { margin: 0; max-width: 520px; }
.td-page__empty p { font-size: 13px; color: var(--el-text-color-secondary); }
.td-workspace { display: grid; grid-template-columns: minmax(220px, 260px) minmax(0, 1fr); gap: 18px; align-items: start; min-width: 0; }
.td-workspace :deep(.td-switcher) { min-width: 0; }
.td-mobile-switcher-toggle {
  display: none; width: 100%; align-items: center; justify-content: space-between; gap: 10px;
  padding: 12px 16px; border-radius: 16px;
  color: var(--lg-text-strong, var(--text)); text-align: left; cursor: pointer; min-width: 0;
}
.td-mobile-switcher-toggle__current { display: flex; flex-direction: column; gap: 2px; min-width: 0; flex: 1; }
.td-mobile-switcher-toggle__current strong, .td-mobile-switcher-toggle__current small { overflow: hidden; text-overflow: ellipsis; white-space: nowrap; }
.td-mobile-switcher-toggle__current strong { font-size: 13px; }
.td-mobile-switcher-toggle__current small { font-size: 11.5px; color: var(--el-text-color-secondary); }
.td-mobile-switcher-toggle__action { flex-shrink: 0; font-size: 12px; font-weight: 600; color: var(--el-color-primary); }
.td-stage { min-width: 0; display: flex; flex-direction: column; gap: 14px; }
.td-stage__bar {
  border-radius: 16px; padding: 16px;
  display: flex; justify-content: space-between; align-items: center; gap: 12px; flex-wrap: wrap;
}
.td-stage__identity { display: flex; align-items: center; gap: 10px; flex-wrap: wrap; min-width: 0; }
.td-stage__email { font-size: 13px; color: var(--el-text-color-secondary); word-break: break-all; }
.td-stage__links { display: flex; align-items: center; gap: 8px; flex-wrap: wrap; }
@media (max-width: 960px) { .td-workspace { grid-template-columns: minmax(0, 1fr); gap: 12px; } }
@media (max-width: 768px) {
  .td-mobile-switcher-toggle { display: flex; }
  .td-workspace :deep(.td-switcher.is-mobile-collapsed) { display: none; }
  .td-workspace :deep(.td-switcher__list) { flex-direction: column; max-height: 240px; overflow-y: auto; overflow-x: clip; }
  .td-workspace :deep(.td-account-pill) { width: 100%; min-width: 0; }
  .td-page__intro h2 { font-size: 18px; }
}
</style>
