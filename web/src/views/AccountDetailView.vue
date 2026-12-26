<template>
  <section ref="aliasSelectionContainer" class="page-stack account-detail-page" @pointerdown.capture="aliasDrag.pointerDown">
    <div class="account-detail-ambient" aria-hidden="true" />
    <div v-if="loading && !account" class="data-panel loading-panel lg-surface lg-crystal-panel lg-conic-rim" role="status" aria-live="polite" aria-busy="true" :aria-label="tt('正在加载账号详情', 'Loading account details')">
      <GlassSkeleton variant="detail" :rows="7" :label="tt('正在加载账号详情', 'Loading account details')" />
    </div>

    <AccountNotFoundCard
      v-else-if="isAccountNotFound && !account"
      :account-id="route.params.id" :available-accounts="availableAccounts"
      @back="goAccountsList" @retry="loadDetail" @switch-account="switchToAvailableAccount"
    />

    <div v-else-if="loadError && !account" class="load-failed">
      <RequestAlert :error="loadError" />
      <div class="button-row">
        <el-button :icon="Back" @click="handleBack">{{ backButtonLabel }}</el-button>
        <el-button type="primary" :icon="Refresh" @click="loadDetail">{{ tt("重新加载", "Reload") }}</el-button>
      </div>
    </div>

    <template v-else-if="account">
      <RequestAlert v-if="loadError && aliases.length" :error="loadError" closable @close="loadError = null" />
      <RequestAlert v-if="groupsError" :error="groupsError" closable @close="groupsError = null" />

      <div ref="detailHeaderWrapRef" class="account-detail-header-wrap">
        <AccountDetailHeaderBar
          :account="account" :is-custom-mailbox="isCustomMailbox" :total="total" :loading="loading"
          :manual-alias-loading="manualAliasLoading" :receive-badge-label="receiveBadgeLabel"
          :native-h-m-e-managed="nativeHMEManaged" :back-label="backButtonLabel"
          @back="handleBack" @refresh="loadDetail" @edit="editAccount"
        />
      </div>

      <AccountReadinessCard
        v-if="!isCustomMailbox" ref="readinessCardRef" :account-id="account.id"
        :account-enabled="account.enabled !== false && account.enabled !== 0"
        :account-role="account.accountRole || ''"
        :csrf-token="auth.state.csrfToken" :connecting="hmeAutoConnecting" :connecting-all="connectAllLoading"
        @repair-action="handleReadinessRepair" @connect-all="connectAllAppleServices"
        @open-codes="navigatePortal('/devices', 'trusted-devices', { account: String(account.id) })"
      />

      <div v-if="!isCustomMailbox" class="detail-workspace-bar lg-crystal-bar lg-conic-rim">
        <nav ref="detailNavTrackRef" class="detail-workspace-nav lg-segmented" role="tablist" :aria-label="tt('账号功能分区', 'Account workspace sections')">
          <span class="lg-segmented__thumb" :style="detailNavThumbStyle" aria-hidden="true" />
          <button type="button" role="tab" class="detail-workspace-nav__tab lg-segmented__btn" :class="{ 'is-active': detailSection === 'mail' }" :aria-selected="detailSection === 'mail' ? 'true' : 'false'" :data-seg-active="detailSection === 'mail' ? 'true' : 'false'" @click="selectDetailSection('mail')">
            {{ tt("隐私邮箱与收件", "Mail & Hide My Email") }} (<span class="detail-workspace-nav__count">{{ mailTabCountText }}</span>)
          </button>
          <button type="button" role="tab" class="detail-workspace-nav__tab lg-segmented__btn" :class="{ 'is-active': detailSection === 'icloud-plus' }" :aria-selected="detailSection === 'icloud-plus' ? 'true' : 'false'" :data-seg-active="detailSection === 'icloud-plus' ? 'true' : 'false'" @click="selectDetailSection('icloud-plus')">
            {{ tt("iCloud+ 存储与套餐", "iCloud+ & Storage") }}
          </button>
          <button type="button" role="tab" class="detail-workspace-nav__tab lg-segmented__btn" :class="{ 'is-active': detailSection === 'family' }" :aria-selected="detailSection === 'family' ? 'true' : 'false'" :data-seg-active="detailSection === 'family' ? 'true' : 'false'" @click="selectDetailSection('family')">
            {{ tt("家庭共享", "Family Sharing") }}
          </button>
          <button type="button" role="tab" class="detail-workspace-nav__tab lg-segmented__btn" :class="{ 'is-active': detailSection === 'aps' }" :aria-selected="detailSection === 'aps' ? 'true' : 'false'" :data-seg-active="detailSection === 'aps' ? 'true' : 'false'" @click="selectDetailSection('aps')">
            {{ tt("受信设备与验证码", "Trusted Device & 2FA") }}
          </button>
        </nav>
        <el-button size="small" plain :icon="EditPen" :disabled="manualAliasLoading" @click="editAccount">{{ tt("账号设置 ↗", "Account Settings ↗") }}</el-button>
      </div>

      <AppleICloudMailSetupPanel
        v-if="!isCustomMailbox" id="icloud-mail-setup-panel" ref="icloudMailSetupRef"
        v-show="detailSection !== 'aps'"
        :class="{ 'is-focus-highlighted': highlightedAnchor === 'icloud-mail-setup-panel' }"
        :account-id="account.id" :account-email="account.email" :csrf-token="auth.state.csrfToken"
        @updated="onICloudMailSetupUpdated"
      />

      <section
        v-if="!isCustomMailbox" v-show="detailSection !== 'mail'" id="family-section-title" class="section-block lg-surface"
        :class="[detailSection === 'family' ? ['lg-crystal-panel', 'lg-conic-rim'] : 'lg-crystal-tray', { 'is-focus-highlighted': highlightedAnchor === 'family-section-title' }]"
        aria-labelledby="family-section-title"
      >
        <AppleFamilyPanel
          v-if="!isCustomMailbox && hasVisitedFamilySection" v-show="detailSection !== 'mail'"
          :panel-visible="detailSection !== 'mail'" :account-id="account.id" :account-email="account.email"
          :account-role="account.accountRole || 'primary'" :account-enabled="account.enabled"
          :warmup="accountWarmup || account.warmup || null" :family-observe="account.familyObserve || null"
          :csrf-token="auth.state.csrfToken" :busy="loading" :hide-internal-tabs="true" :requested-tab="familyRequestedTab"
          @busy="(busy) => (appleFamilyLoading = busy)" @family-change="handleFamilyChange"
          @open-icloud-plus="selectDetailSection('icloud-plus')" @open-icloud-mail-setup="handleOpenICloudMailSetup"
        />
      </section>

      <details
        v-if="!isCustomMailbox" v-show="detailSection === 'mail'" :key="`fwd-${account.id}`" :open="forwardingExpanded"
        class="advanced-collapse lg-crystal-tray" :class="{ 'is-focus-highlighted': highlightedAnchor === 'forwarding-section-title' }" @toggle="onForwardingToggle"
      >
        <summary id="forwarding-section-title" class="advanced-collapse__summary lg-crystal-bar lg-conic-rim">
          <span>{{ tt("邮件转发（可选，直连收件无需设置）", "Mail Forwarding (Optional)") }}</span>
        </summary>
        <div class="advanced-collapse__body">
          <AccountForwardingPanel v-if="forwardingMounted" v-show="forwardingExpanded" ref="accountForwardingRef"
            :account-id="account.id" :account-email="account.email" :csrf-token="auth.state.csrfToken"
            @updated="onAccountForwardingUpdated" />
        </div>
      </details>

      <AccountMailReceptionSection
        v-show="isCustomMailbox || detailSection === 'mail'" id="connection-title"
        :class="{ 'is-focus-highlighted': highlightedAnchor === 'connection-title' }" v-bind="receptionProps" v-on="receptionEvents"
      />

      <AccountAliasesWorkspace
        v-show="isCustomMailbox || detailSection === 'mail'" ref="aliasFormRef"
        v-model:random-alias-count="randomAliasCount" v-model:random-alias-error="randomAliasError"
        v-model:alias-query-draft="aliasQueryDraft" v-model:alias-enabled-filter="aliasEnabledFilter"
        v-model:alias-form-error="aliasFormError" :web-authenticated="aliasCreationReady"
        v-bind="workspaceProps" v-on="workspaceEvents"
        @operation-busy="(busy) => (batchOperationLoading = busy)" @toggle-auto-creation="toggleAutoCreation"
      >
        <template #connection>
          <AppleConnectionPanel
            v-if="!isCustomMailbox" :class="{ 'is-focus-highlighted': highlightedAnchor === 'apple-connection-panel' }"
            :account-id="account.id" :account="connectionAccountProp" :web-session="connectionWebSessionProp"
            :focus-request="channelFocusRequest" :apple-id-hint="appleSession?.appleId || account.appleLoginId || account.email"
            :web-authenticated="appleSessionAuthenticated" :hme-connection="connectionHmeProp"
            :webmail-auth-required="isWebMailAuthRequired" :auto-connecting="hmeAutoConnecting"
            :csrf-token="auth.state.csrfToken" :busy="appleConnectionBlocked"
            @busy="(busy) => (appleConnectionLoading = busy)" @session-change="(next) => (appleAccountSession = next)"
            @auto-connect="(intent) => triggerAutoHMEConnect(intent || 'connect')"
            @open-web-login="openAppleLogin()" @disconnect-web="disconnectAppleSession"
          />
        </template>
      </AccountAliasesWorkspace>

      <details
        v-show="isCustomMailbox || detailSection === 'mail'"
        class="settings-disclosure danger-disclosure lg-crystal-panel lg-conic-rim"
      >
        <summary>{{ tt("删除账号与本地数据", "Delete Account & Local Data") }}</summary>
        <section class="danger-zone lg-crystal-subrow" aria-labelledby="delete-account-title">
          <div>
            <h2 id="delete-account-title">{{ tt("删除账号", "Delete Account") }}</h2>
            <p>{{ tt("移除本系统内的隐私邮箱记录、托管凭证与本地邮件归档（不影响 Apple 云端账户本身）。", "Removes local alias records, stored credentials, and mail archives without affecting Apple servers.") }}</p>
          </div>
          <HoldConfirmButton size="small" :label="tt('长按确认删除账号', 'Hold to Delete Account')" :holding-label="tt('持续按住以删除…', 'Keep holding to delete…')" :loading-label="tt('删除中…', 'Deleting…')" :loading="accountDeleteLoading" :aria-label="tt('长按 1 秒确认删除账号', 'Hold 1 second to delete account')" @confirm="removeAccount({ skipConfirm: true })" />
        </section>
      </details>
    </template>

    <AccountDialogsHost
      ref="appleAuthDialogRef" v-model:apple-auth-visible="appleAuthVisible"
      v-model:apple-code-method="appleCodeMethod" v-model:apple-code-phone-id="appleCodePhoneId"
      v-model:inbox-open="inboxDrawer.open" v-bind="dialogsProps" v-on="dialogsEvents"
      @fill-local-code="fillAppleLocalDeviceCode"
    />
  </section>
</template>

<script setup>
import { Back, EditPen, Refresh } from "@element-plus/icons-vue";
import { ElMessage, ElMessageBox } from "element-plus";
import { computed, defineAsyncComponent, h, nextTick, onActivated, onBeforeUnmount, onMounted, ref, watch } from "vue";
import { useRoute, useRouter } from "vue-router";
import GlassSkeleton from "../components/common/GlassSkeleton.vue";
import HoldConfirmButton from "../components/common/HoldConfirmButton.vue";
import { consumeAccountSharedTransition, playSharedFlightGhost } from "../stores/sharedTransition.js";

import {
  connectAccountAPS, generateAccountDeviceCode, getAccountNativeAuth, getAccountReadiness,
  loginAccountStoreSession, refreshAccountFamilyStatus, requestAccountHMEConnection,
} from "../api/admin.js";
import AccountReadinessCard from "../components/AccountReadinessCard.vue";
import AppleConnectionPanel from "../components/AppleConnectionPanel.vue";
import AppleICloudMailSetupPanel from "../components/AppleICloudMailSetupPanel.vue";
import RequestAlert from "../components/RequestAlert.vue";
import AccountAliasesWorkspace from "../components/account-detail/AccountAliasesWorkspace.vue";
import AccountDetailHeaderBar from "../components/account-detail/AccountDetailHeaderBar.vue";
import AccountDialogsHost from "../components/account-detail/AccountDialogsHost.vue";
import AccountMailReceptionSection from "../components/account-detail/AccountMailReceptionSection.vue";
import AccountNotFoundCard from "../components/account-detail/AccountNotFoundCard.vue";
import { useAccountDetailWorkspace } from "../composables/account-detail/useAccountDetailWorkspace.js";
import { emitApprovalChanged } from "../composables/useApprovalRealtimeSync.js";
import { useLiquidSegmented } from "../composables/useLiquidMotion.js";
import { useI18n } from "../i18n/index.js";
import { useAuth } from "../stores/auth.js";
import { successMessage } from "../utils/feedback.js";
import { formatNumber } from "../utils/format.js";
import * as keepaliveScheduleMod from "../utils/keepaliveScheduleFormat.js";
import { buildBreadcrumbModel, navigateBackWithContext } from "../utils/navigationContext.js";

defineOptions({ name: "AccountDetailView" });

const route = useRoute();
const router = useRouter();
const auth = useAuth();
const { isEn, tt } = useI18n();
const lazyPanel = (loader) => defineAsyncComponent({
  loader, loadingComponent: GlassSkeleton,
  errorComponent: () => h("p", { role: "alert" }, tt("面板加载失败，请刷新页面。", "Panel failed to load. Reload the page.")),
});
const AccountForwardingPanel = lazyPanel(() => import("../components/AccountForwardingPanel.vue"));
const AppleFamilyPanel = lazyPanel(() => import("../components/AppleFamilyPanel.vue"));

const backButtonLabel = computed(() => {
  const raw = buildBreadcrumbModel(route).backLabel || "";
  if (!raw || (isEn.value && /[\u4e00-\u9fff]/.test(raw))) return tt("返回账号列表", "Back to Accounts");
  return raw;
});
function handleBack() { void navigateBackWithContext(router, route); }
function goAccountsList() { void router.push({ name: "accounts" }); }
function switchToAvailableAccount(id) { void router.push({ name: "account-detail", params: { id: String(id) } }); }

const detailSection = ref("mail");
const detailNavTrackRef = ref(null);
const { thumbStyle: detailNavThumbStyle, syncThumb: syncDetailNavThumb } = useLiquidSegmented(detailNavTrackRef, detailSection);
const hasVisitedFamilySection = ref(false);
const forwardingExpanded = ref(false);
const forwardingMounted = ref(false);
const readinessCardRef = ref(null);
const icloudMailSetupRef = ref(null);
const accountForwardingRef = ref(null);
const channelFocusRequest = ref(null);
const familyRequestedTab = ref(null);
const highlightedAnchor = ref("");
let channelFocusSeq = 0;
const connectAllLoading = ref(false);
const appleLocalCodeFilling = ref(false);
const appleFamilyLoading = ref(false);
let familyTabSeq = 0;
let sectionScrollTimer = null;
let highlightClearTimer = null;
let detailScrollFrame = null;

function clearDetailScroll() {
  if (detailScrollFrame !== null) globalThis.cancelAnimationFrame?.(detailScrollFrame);
  if (sectionScrollTimer !== null) clearTimeout(sectionScrollTimer);
  if (highlightClearTimer !== null) clearTimeout(highlightClearTimer);
  detailScrollFrame = sectionScrollTimer = highlightClearTimer = null;
  highlightedAnchor.value = "";
}

function buildAppleLoginPayload(loginForm, hmeConnRef) {
  return {
    apple_id: loginForm.appleId.trim(), password: loginForm.password, region: loginForm.region,
    use_local_device_code: Boolean(hmeConnRef.value?.localDeviceReady && loginForm.useLocalDeviceCode),
  };
}

const {
  account, aliases, total, aliasQueryDraft, aliasEnabledFilter, aliasSelectionContainer,
  appleSession, appleAccountSession, hmeConnection, autoCreation, accountWarmup,
  accountDeleteLoading, appleConnectionLoading, inboxDrawer,
  isCustomMailbox, appleSessionAuthenticated, appleAccountAuthenticated,
  isWebMailAuthRequired, appleConnectionBlocked,
  loading, loadError, isAccountNotFound, availableAccounts, isViewActive, isCurrentAccount, loadDetail,
  groupsError, aliasFormRef, aliasFormError, manualAliasLoading, batchOperationLoading, aliasDrag,
  hmeAutoConnecting, appleAuthVisible, appleAuthError, appleAuthDialogRef,
  appleVerificationForm, appleCodeMethod, appleCodePhoneId,
  openAppleLogin, triggerAutoHMEConnect, disconnectAppleSession,
  randomAliasCount, randomAliasError, autoCreationControlDisabled, performSetAutoCreation,
  editAccount, removeAccount,
  receptionProps, receptionEvents, workspaceProps, workspaceEvents, dialogsProps, dialogsEvents,
} = useAccountDetailWorkspace({
  route, router, auth, readinessCardRef,
  detailSection, hasVisitedFamilySection, forwardingExpanded,
  appleFamilyLoading, appleLocalCodeFilling, buildAppleLoginPayload,
});

const sanitizeKeepaliveCarrier = (val) =>
  typeof keepaliveScheduleMod !== "undefined" && typeof keepaliveScheduleMod.sanitizeKeepaliveScheduleCarrier === "function"
    ? keepaliveScheduleMod.sanitizeKeepaliveScheduleCarrier(val)
    : val;
const connectionAccountProp = computed(() => sanitizeKeepaliveCarrier(account.value));
const connectionWebSessionProp = computed(() => sanitizeKeepaliveCarrier(appleSession.value));
const connectionHmeProp = computed(() => sanitizeKeepaliveCarrier(hmeConnection.value));
const detailNextKeepaliveDisplay = computed(() =>
  typeof keepaliveScheduleMod !== "undefined" && typeof keepaliveScheduleMod.resolveDisplayNextKeepalive === "function"
    ? keepaliveScheduleMod.resolveDisplayNextKeepalive([account.value, hmeConnection.value, appleAccountSession.value, appleSession.value])
    : "",
);
void detailNextKeepaliveDisplay;

const mailTabCountText = computed(() => {
  if (!aliasQueryDraft.value && (!aliasEnabledFilter.value || aliasEnabledFilter.value === "all")) {
    const activeCount = formatNumber(account.value?.aliasCount ?? total.value);
    if (account.value?.disabledAliasCount > 0) {
      return tt("{active} 启用 / +{off} 停用", "{active} active / +{off} off", {
        active: activeCount,
        off: formatNumber(account.value.disabledAliasCount),
      });
    }
    return activeCount;
  }
  return formatNumber(total.value);
});
watch([account, mailTabCountText], () => void nextTick(() => syncDetailNavThumb({ animateDroplet: false })), { flush: "post" });

const receiveBadgeLabel = computed(() =>
  !isCustomMailbox.value && account.value?.receiveMode === "apple_native" && !account.value?.receiverId
    ? tt("Apple 原生邮件直连", "Apple Native Direct Mail") : "",
);
const nativeHMEManaged = computed(() =>
  !isCustomMailbox.value &&
  (hmeConnection.value?.channels?.appleNative?.status === "authenticated" ||
    (Boolean(hmeConnection.value?.localDeviceReady) &&
      (hmeConnection.value?.state === "ready" ||
        Boolean(hmeConnection.value?.operations?.sync && hmeConnection.value?.operations?.create) ||
        Boolean(hmeConnection.value?.autoConnectCapable)))) &&
  !hmeConnection.value?.requiredAction,
);
const aliasCreationReady = computed(() =>
  appleSessionAuthenticated.value || appleAccountAuthenticated.value ||
  Boolean(hmeConnection.value?.operations?.create) ||
  (Boolean(hmeConnection.value?.localDeviceReady) && Boolean(hmeConnection.value?.autoConnectCapable) && !hmeConnection.value?.requiredAction),
);

function handleFamilyChange() {
  readinessCardRef.value?.reload();
  void loadDetail({ silent: true });
}

function navigatePortal(canonicalPath, fallbackName, query) {
  const resolved = router.resolve({ path: canonicalPath, query });
  if (resolved?.name && resolved.name !== "admin-not-found") {
    void router.push({ path: canonicalPath, query });
    return;
  }
  void router.push({ name: fallbackName, query });
}

watch([() => account.value?.id, forwardingExpanded], ([id, expanded], [previousId]) => {
  if (id !== previousId) forwardingMounted.value = false;
  if (id && expanded) forwardingMounted.value = true;
});

function onForwardingToggle(event) {
  forwardingExpanded.value = Boolean(event?.target?.open);
}

function selectDetailSection(section) {
  if (section !== "mail") hasVisitedFamilySection.value = true;
  detailSection.value = section;
  if (["aps", "family", "icloud-plus"].includes(section)) {
    familyRequestedTab.value = { tab: section, seq: ++familyTabSeq };
  }
  if (detailScrollFrame === null && typeof requestAnimationFrame === "function" && detailNavTrackRef.value) {
    detailScrollFrame = requestAnimationFrame(() => {
      detailScrollFrame = null;
      detailNavTrackRef.value?.querySelector?.('[data-seg-active="true"]')?.scrollIntoView?.({ behavior: "smooth", inline: "center", block: "nearest" });
    });
  }
}

function scrollToSection(id, highlight = false) {
  if (typeof document !== "undefined") {
    const el = document.getElementById(id);
    if (el) el.scrollIntoView({ behavior: "smooth", block: "start" });
  }
  if (highlight) {
    highlightedAnchor.value = id;
    if (highlightClearTimer !== null) clearTimeout(highlightClearTimer);
    highlightClearTimer = setTimeout(() => { highlightedAnchor.value = ""; }, 2600);
  }
}

function focusICloudMailSetupPanel() {
  if (detailSection.value === "aps") detailSection.value = "mail";
  nextTick(() => scrollToSection("icloud-mail-setup-panel", true));
}
function onICloudMailSetupUpdated() {
  void loadDetail({ silent: true });
  readinessCardRef.value?.reload?.();
  void accountForwardingRef.value?.reload?.();
}
async function onAccountForwardingUpdated() {
  const id = account.value?.id;
  readinessCardRef.value?.reload?.();
  await loadDetail({ silent: true });
  if (id && isCurrentAccount(id)) await icloudMailSetupRef.value?.refreshHmeState?.();
}
function handleOpenICloudMailSetup(targetId) {
  if (!targetId || String(targetId) === String(account.value?.id)) {
    focusICloudMailSetupPanel();
    return;
  }
  void router.push({ name: "account-detail", params: { id: String(targetId) }, query: { section: "mail", focus: "icloud-mail-setup" } });
}

function handleReadinessRepair(step) {
  if (!step || !account.value?.id) return;
  if (step.actionKey === "focus_icloud_mail_setup" || step.actionKey === "setup_icloud_mail" || step.capability === "icloud_mail_setup" || String(step.lastErrorCode || "").toUpperCase() === "ICLOUD_MAIL_SETUP_REQUIRED") {
    focusICloudMailSetupPanel();
    return;
  }
  if (step.actionKey === "focus_channel") {
    detailSection.value = "mail";
    channelFocusRequest.value = { channel: step.capability || "channels", seq: ++channelFocusSeq };
    nextTick(() => scrollToSection("apple-connection-panel"));
    return;
  }
  if (step.actionKey === "focus_section" && step.section) {
    if (step.section === "mail") {
      detailSection.value = "mail";
      nextTick(() => scrollToSection(step.anchor || "connection-title"));
    } else {
      selectDetailSection(step.section);
      nextTick(() => scrollToSection("family-section-title"));
    }
    return;
  }
  if (step.actionKey === "open_doctor") {
    readinessCardRef.value?.openDoctor?.();
    return;
  }
  if (step.actionKey === "edit_account") {
    editAccount();
    return;
  }
  if (step.actionKey === "refresh_device_credentials") {
    hasVisitedFamilySection.value = true;
    detailSection.value = "aps";
    familyRequestedTab.value = { tab: "aps", action: "refresh_device_credentials", seq: ++familyTabSeq };
    nextTick(() => scrollToSection("family-section-title"));
    return;
  }
  if (step.actionKey === "connect_hme" || step.capability === "hme") {
    detailSection.value = "mail";
    void triggerAutoHMEConnect();
    return;
  }
  if (step.actionKey === "configure_receive_mode" || step.capability === "mail_receiver") {
    detailSection.value = "mail";
    nextTick(() => scrollToSection("connection-title"));
    return;
  }
  if (step.actionKey === "login_icloud_web" || step.capability === "icloud_web" || step.capability === "account_web") {
    detailSection.value = "mail";
    if (hmeConnection.value?.autoConnectCapable || hmeConnection.value?.localDeviceReady) {
      void triggerAutoHMEConnect(step.capability === "icloud_web" ? "webmail" : "connect");
    } else {
      openAppleLogin();
    }
    return;
  }
  if (step.actionKey === "login_native" || step.actionKey === "repair_native" || step.capability === "gsa_native" || step.capability === "family") {
    hasVisitedFamilySection.value = true;
    detailSection.value = step.capability === "family" ? "family" : "aps";
    familyRequestedTab.value = { tab: step.capability === "family" ? "family" : "aps", action: "open_native_login", seq: ++familyTabSeq };
    nextTick(() => scrollToSection("family-section-title"));
    return;
  }
  if (step.actionKey === "open_challenges") {
    navigatePortal("/approvals", "challenges", { account_id: String(account.value.id) });
    return;
  }
  if (step.actionKey === "login_store" || step.actionKey === "repair_plus" || step.capability === "store" || step.capability === "icloud_plus") {
    selectDetailSection("icloud-plus");
    nextTick(() => scrollToSection("family-section-title"));
    return;
  }
  selectDetailSection("aps");
  nextTick(() => scrollToSection("family-section-title"));
}

async function toggleAutoCreation(enabled) {
  const desiredEnabled = Boolean(enabled);
  if (!account.value || autoCreationControlDisabled.value || Boolean(autoCreation.value?.enabled) === desiredEnabled) return;
  if (desiredEnabled && !account.value.enabled) {
    ElMessage.warning(tt("主号已停用，不能开启自动创建。", "Primary account is disabled; cannot enable auto creation."));
    return;
  }
  if (desiredEnabled && !aliasCreationReady.value) {
    openAppleLogin({ resumeAutoCreation: true });
    return;
  }
  await performSetAutoCreation(desiredEnabled);
}

async function fillAppleLocalDeviceCode() {
  if (!account.value?.id || appleLocalCodeFilling.value) return;
  const accountId = account.value.id;
  appleLocalCodeFilling.value = true;
  appleAuthError.value = null;
  try {
    const res = await generateAccountDeviceCode(accountId, auth.state.csrfToken);
    if (!isViewActive() || !isCurrentAccount(accountId)) return;
    const code = String(res?.code || "").trim();
    if (!/^\d{6}$/.test(code)) {
      throw new Error(tt("本机受信任设备未返回有效 6 位验证码。", "Local trusted device did not return a valid 6-digit code."));
    }
    appleVerificationForm.code = code;
    successMessage(tt("已填入本机受信任设备生成的 6 位验证码。", "Filled 6-digit code from local trusted device."));
  } catch (error) {
    if (isViewActive() && isCurrentAccount(accountId)) appleAuthError.value = error;
  } finally {
    if (isViewActive() && isCurrentAccount(accountId)) appleLocalCodeFilling.value = false;
  }
}

// Invalidate pending work even if the user switches back to the same account.
let connectAllRun = 0;
watch([() => route.name, () => route.params.id, () => account.value?.id], () => {
  connectAllRun++;
  connectAllLoading.value = false;
  appleLocalCodeFilling.value = false;
}, { flush: "sync" });

async function connectAllAppleServices(readinessSnapshot = null) {
  const accountId = account.value?.id;
  if (!accountId || connectAllLoading.value || !isCurrentAccount(accountId) || isCustomMailbox.value) return;
  const matchesAccount = (data) => data?.accountId == null || String(data.accountId) === String(accountId);
  if (!matchesAccount(readinessSnapshot)) return;
  const run = ++connectAllRun;
  const current = () => run === connectAllRun && isViewActive() && isCurrentAccount(accountId);
  connectAllLoading.value = true;
  const readyNotes = [];
  const inProgressNotes = [];
  const stepNotices = [];
  const warnings = [];
  const sep = isEn.value ? "; " : "；";
  try {
    const snapshot = readinessSnapshot?.capabilities ? readinessSnapshot : await getAccountReadiness(accountId);
    if (!current() || !matchesAccount(snapshot)) return;
    const caps = snapshot.capabilities;
    const apsStatus = caps.device_aps?.status || "";
    if (apsStatus && !["ready", "not_applicable", "refreshing", "connecting"].includes(apsStatus)) {
      try {
        await connectAccountAPS(accountId, auth.state.csrfToken);
        readyNotes.push(tt("设备推送已恢复", "Device push restored"));
      } catch (err) {
        warnings.push(`${tt("推送通道：", "Push: ")}${err?.message || tt("恢复失败", "failed")}`);
      }
    }

    if (!current()) return;
    const familyStatus = caps.family?.status || "";
    if (!["ready", "not_applicable", "refreshing", "connecting"].includes(familyStatus)) {
      try {
        await refreshAccountFamilyStatus(accountId, auth.state.csrfToken);
        readyNotes.push(tt("家庭共享已同步", "Family sharing synced"));
      } catch (err) {
        const familyMsg = `${tt("家庭共享：", "Family: ")}${err?.message || tt("暂不可刷新", "refresh unavailable")}`;
        const isNonFatalFamily = [403, 404, 409, 422].includes(Number(err?.status)) ||
          /FAMILY|PERMISSION|FORBIDDEN|NOT_FOUND|UNAVAILABLE|RESTRICTED/i.test(err?.code);
        if (isNonFatalFamily) stepNotices.push(familyMsg);
        else warnings.push(familyMsg);
      }
    }

    if (!current()) return;
    const { receiveMode, mailTransport, receiverId } = account.value;
    const usesNativeMail = !receiverId && (receiveMode === "apple_native" || mailTransport === "apple_native");
    const usesDeviceOnlyMode = !receiverId && receiveMode === "none";
    const nativeGsaReady = caps.gsa_native?.status === "ready";
    if (usesNativeMail) {
      const mailStatus = caps.mail_receiver?.status || "";
      if (mailStatus === "ready" || mailStatus === "refreshing") {
        readyNotes.push(tt("Apple 原生邮件收件已就绪", "Apple native mail ready"));
      } else if (mailStatus && mailStatus !== "not_applicable") {
        warnings.push(tt("原生邮件收件待恢复", "Native mail pending recovery"));
      }
    }

    const webStatus = caps.icloud_web?.status || "";
    const webIntent =
      !usesNativeMail &&
      !usesDeviceOnlyMode &&
      (isWebMailAuthRequired.value ||
        (mailTransport === "webmail" &&
          ["expired", "not_configured", "failed", "action_required", "revoked"].includes(webStatus)))
        ? "webmail"
        : "connect";
    const snapshotHme = snapshot?.hmeConnection || hmeConnection.value;
    const hmeAlreadyReady = webIntent === "webmail"
      ? webStatus === "ready" && Boolean(snapshotHme?.operations?.webmail)
      : snapshotHme?.state === "ready" &&
        !snapshotHme?.requiredAction &&
        Boolean(snapshotHme?.operations?.sync && snapshotHme?.operations?.create);
    if (hmeAlreadyReady) {
      readyNotes.push(tt("隐私邮箱目录通道已就绪", "Hide My Email & web session ready"));
    } else if (snapshotHme?.state === "connecting") {
      if (snapshot?.hmeConnection) hmeConnection.value = snapshot.hmeConnection;
      inProgressNotes.push(tt("本机设备自动连接进行中", "Auto-connect via local device in progress"));
    } else {
      try {
        const info = await requestAccountHMEConnection(accountId, webIntent, auth.state.csrfToken);
        if (!current()) return;
        hmeConnection.value = info;
        const reqCode = String(info?.requiredAction?.code || "");
        if (info?.state === "connecting") {
          inProgressNotes.push(tt("已发起本机设备自动连接", "Initiated auto-connect via local device"));
        } else if (info?.state === "ready" || (webIntent === "webmail" && info?.operations?.webmail)) {
          readyNotes.push(tt("隐私邮箱目录通道已就绪", "Hide My Email & web session ready"));
        } else if (reqCode === "hme_unavailable" && (usesNativeMail || usesDeviceOnlyMode || nativeGsaReady)) {
          // Free-tier native accounts without iCloud+ legitimately lack Hide My Email directory
        } else if (info?.requiredAction?.message && !(isEn.value && /[\u4e00-\u9fff]/.test(info.requiredAction.message))) {
          warnings.push(info.requiredAction.message);
        } else {
          inProgressNotes.push(tt("已提交隐私邮箱连接请求", "Submitted Hide My Email connection request"));
        }
      } catch (err) {
        if (!(err?.code === "APPLE_HME_UNAVAILABLE" && (usesNativeMail || usesDeviceOnlyMode || nativeGsaReady))) {
          warnings.push(`${tt("隐私邮箱：", "Aliases: ")}${err?.message || tt("连接失败", "connection failed")}`);
        }
      }
    }

    if (!current()) return;
    const storeStatus = caps.store?.status || "";
    const hmeConnectingNow = hmeConnection.value?.state === "connecting" || snapshotHme?.state === "connecting";
    if (["expired", "failed", "action_required", "revoked"].includes(storeStatus)) {
      if (hmeConnectingNow) {
        inProgressNotes.push(tt("等待隐私邮箱登录完成后再按需连接商店会话", "Store sign-in deferred until HME login settles"));
      } else if (hmeConnection.value?.autoConnectCapable && hmeConnection.value?.localDeviceReady) {
        try {
          const storeRes = await loginAccountStoreSession(
            accountId,
            { use_saved_credentials: true, use_local_device_code: true },
            auth.state.csrfToken,
          );
          if (storeRes?.status === "authenticated") readyNotes.push(tt("商店订阅会话已恢复", "Store session restored"));
        } catch {
          // On-demand store session
        }
      }
    }

    if (!current()) return;
    const latestNativeAuth = await getAccountNativeAuth(accountId, { bypassCache: true }).catch(() => null);
    if (!current()) return;
    // loadDetail already refreshes HME. Refresh readiness last so the card reads the fresh snapshot.
    const refreshed = await loadDetail({ silent: true });
    if (!current()) return;
    const latestReadiness = await getAccountReadiness(accountId, { bypassCache: true });
    if (!current() || !matchesAccount(latestReadiness)) return;
    await readinessCardRef.value?.reload?.(latestReadiness);
    if (!current()) return;
    emitApprovalChanged({ source: "account-detail-connect-all", accountId });
    if (refreshed === false) warnings.push(tt("账号详情未刷新", "Account details not refreshed"));

    const finalGsaStatus = latestReadiness?.capabilities?.gsa_native?.status || caps.gsa_native?.status || "";
    const nativeAuthVerified = Boolean(latestNativeAuth?.authenticated) || finalGsaStatus === "ready";
    if (!nativeAuthVerified && finalGsaStatus && finalGsaStatus !== "not_applicable") {
      warnings.push(tt("原生设备登录会话待恢复", "Trusted device sign-in required"));
    }

    if (latestReadiness?.lifecycleState !== "operational" && !inProgressNotes.length && !warnings.length) {
      warnings.push(tt("部分通道仍待恢复，请展开全部通道查看。", "Some channels still need attention."));
    }
    if (!inProgressNotes.length && !warnings.length) {
      const baseSuccess = readyNotes.length
        ? tt("一键连通完成：{notes}", "Connected: {notes}", { notes: readyNotes.join(sep) })
        : tt("全部通道均已在线。", "All channels are online.");
      successMessage(stepNotices.length ? `${baseSuccess}${sep}${stepNotices.join(sep)}` : baseSuccess);
    } else if (inProgressNotes.length > 0 && warnings.length === 0) {
      const all = [...readyNotes, ...inProgressNotes, ...stepNotices].join(sep);
      ElMessage({ type: "info", message: tt("已发起连接：{notes}", "Connecting: {notes}", { notes: all }) });
    } else {
      const parts = [];
      if (readyNotes.length) parts.push(`${tt("已就绪：", "Ready: ")}${readyNotes.join(sep)}`);
      if (inProgressNotes.length) parts.push(`${tt("进行中：", "In progress: ")}${inProgressNotes.join(sep)}`);
      if (stepNotices.length) parts.push(`${tt("提示：", "Note: ")}${stepNotices.join(sep)}`);
      if (warnings.length) parts.push(`${tt("待处理：", "Pending: ")}${warnings.join(sep)}`);
      ElMessage({ type: "warning", message: parts.join(sep) });
    }
  } catch {
    if (current()) ElMessage.warning(tt("未能刷新通道状态，请稍后刷新详情。", "Could not refresh channel status. Refresh account details later."));
  } finally {
    if (run === connectAllRun) connectAllLoading.value = false;
  }
}

watch(detailSection, (section) => {
  if (section !== "mail") hasVisitedFamilySection.value = true;
}, { immediate: true });

let consumedDetailActionKey = "";
let consumedDetailFocusKey = "";
watch(
  () => [account.value?.id, route.query.section, route.query.action, route.query.focus],
  ([id, rawSection, action, rawFocus], previous) => {
    if (previous?.[0] !== id) clearDetailScroll();
    if (!id) return;
    const section = rawSection === "subscription" ? "icloud-plus" : rawSection;
    if (section) {
      if (sectionScrollTimer !== null) { clearTimeout(sectionScrollTimer); sectionScrollTimer = null; }
      if (section === "family" || section === "icloud-plus" || section === "aps") {
        selectDetailSection(section);
        sectionScrollTimer = setTimeout(() => scrollToSection("family-section-title"), 80);
      } else if (section === "forwarding") {
        detailSection.value = "mail";
        forwardingExpanded.value = true;
        sectionScrollTimer = setTimeout(() => scrollToSection("forwarding-section-title"), 80);
      } else if (section === "mail") {
        detailSection.value = "mail";
        sectionScrollTimer = setTimeout(() => scrollToSection("connection-title"), 80);
      }
    }
    const focus = String(rawFocus || "").trim();
    if (focus) {
      const focusKey = `${id}:${focus}`;
      if (consumedDetailFocusKey !== focusKey) {
        consumedDetailFocusKey = focusKey;
        if (sectionScrollTimer !== null) clearTimeout(sectionScrollTimer);
        if (focus === "web" || focus === "account_web" || focus === "icloud_web" || focus === "channels") {
          detailSection.value = "mail";
          sectionScrollTimer = setTimeout(() => {
            scrollToSection("apple-connection-panel", true);
            channelFocusRequest.value = { channel: focus, seq: ++channelFocusSeq };
          }, 90);
        } else if (focus === "store" || focus === "icloud_plus" || focus === "subscription") {
          selectDetailSection("icloud-plus");
          sectionScrollTimer = setTimeout(() => scrollToSection("family-section-title", true), 80);
        } else if (focus === "aps" || focus === "gsa_native" || focus === "device_aps") {
          selectDetailSection("aps");
          sectionScrollTimer = setTimeout(() => scrollToSection("family-section-title", true), 80);
        } else if (focus === "family") {
          selectDetailSection("family");
          sectionScrollTimer = setTimeout(() => scrollToSection("family-section-title", true), 80);
        } else if (focus === "connection" || focus === "mail_receiver") {
          detailSection.value = "mail";
          sectionScrollTimer = setTimeout(() => scrollToSection("connection-title", true), 80);
        } else if (focus === "forwarding") {
          detailSection.value = "mail";
          forwardingExpanded.value = true;
          sectionScrollTimer = setTimeout(() => scrollToSection("forwarding-section-title", true), 80);
        } else if (focus === "icloud-mail-setup" || focus === "icloud_mail_setup") {
          detailSection.value = "mail";
          sectionScrollTimer = setTimeout(() => scrollToSection("icloud-mail-setup-panel", true), 80);
        }
      }
    }
    const act = String(action || "").trim();
    if (!act) return;
    const key = `${id}:${act}`;
    if (consumedDetailActionKey === key) return;
    consumedDetailActionKey = key;
    const stripActionQuery = () => {
      if (!route.query?.action) return;
      const nextQuery = { ...route.query };
      delete nextQuery.action;
      void router.replace({ name: route.name || "account-detail", params: route.params, query: nextQuery }).catch(() => {});
    };
    if (act === "connect_all") {
      stripActionQuery();
      nextTick(() => {
        if (!isCurrentAccount(id)) return;
        void ElMessageBox.confirm(
          tt(
            "链接请求一键连接该账号的 Apple 通道（推送、家庭共享、隐藏邮箱与商店会话）。确认立即执行吗？",
            "This link requests connecting all Apple channels (Push, Family, HME, and Store) for this account. Continue?",
          ),
          tt("确认一键连接 Apple 通道", "Confirm Connect All Apple Channels"),
          {
            type: "warning",
            confirmButtonText: tt("确认连接", "Connect"),
            cancelButtonText: tt("取消", "Cancel"),
          },
        )
          .then(() => {
            if (isCurrentAccount(id)) void connectAllAppleServices();
          })
          .catch(() => {});
      });
    }
    else if (act === "open_doctor") nextTick(() => readinessCardRef.value?.openDoctor?.());
    else if (act === "refresh_device_credentials") {
      stripActionQuery();
      nextTick(() => {
        if (!isCurrentAccount(id)) return;
        void ElMessageBox.confirm(
          tt(
            "链接请求刷新该账号的虚拟设备凭据。确认继续执行吗？",
            "This link requests refreshing virtual device credentials for this account. Continue?",
          ),
          tt("确认刷新设备凭据", "Confirm Refresh Device Credentials"),
          {
            type: "warning",
            confirmButtonText: tt("确认刷新", "Refresh"),
            cancelButtonText: tt("取消", "Cancel"),
          },
        )
          .then(() => {
            if (isCurrentAccount(id)) handleReadinessRepair({ actionKey: "refresh_device_credentials" });
          })
          .catch(() => {});
      });
    }
    else if (act === "open_native_login") handleReadinessRepair({ actionKey: "login_native", capability: section === "family" ? "family" : "gsa_native" });
    else if (act === "open_web_login") { detailSection.value = "mail"; nextTick(() => openAppleLogin()); }
  },
  { immediate: true, flush: "post" },
);

const detailHeaderWrapRef = ref(null);
watch(() => account.value?.id, (id) => {
  if (!id) return;
  nextTick(() => {
    const h = consumeAccountSharedTransition(id);
    if (h?.sourceRect && detailHeaderWrapRef.value) playSharedFlightGhost(h.sourceRect, detailHeaderWrapRef.value, h.label || `#${h.accountId}`);
  });
}, { immediate: true, flush: "post" });

let detailMountedOnce = false;
onMounted(() => { detailMountedOnce = true; });

onActivated(() => {
  if (!detailMountedOnce || loading.value || !account.value?.id) return;
  void loadDetail({ silent: true });
  readinessCardRef.value?.reload?.();
});

onBeforeUnmount(clearDetailScroll);
</script>

<style scoped>
.account-detail-page { position: relative; min-width: 0; max-width: 100%; }
.account-detail-ambient { display: none !important; background: none !important; }
.is-focus-highlighted { outline: 2px solid var(--primary); outline-offset: 3px; border-radius: 16px; box-shadow: 0 0 0 4px var(--primary-soft); transition: outline-color 0.22s ease; }
.detail-workspace-bar { display: flex; align-items: center; justify-content: space-between; flex-wrap: wrap; gap: 8px 12px; padding: 8px 12px; border-radius: 16px; min-width: 0; max-width: 100%; }
.detail-workspace-nav { display: inline-flex; align-items: center; gap: 2px; flex-wrap: nowrap; overflow-x: auto; scrollbar-width: none; padding: 3px; width: fit-content; max-width: 100%; min-width: 0; }
.detail-workspace-nav::-webkit-scrollbar { display: none; }
.detail-workspace-nav__tab { border: 0; padding: 6px 12px; font-size: 13px; font-weight: 600; background: transparent; color: var(--lg-text-body, var(--text-secondary)); cursor: pointer; min-width: 0; flex: 0 0 auto; white-space: nowrap; transition: color 0.16s ease; }
.detail-workspace-nav__tab:hover { color: var(--lg-text-strong, var(--text)); }
.detail-workspace-nav__tab.is-active { background: transparent; color: var(--primary); box-shadow: none; }
.detail-workspace-nav__count { font-variant-numeric: tabular-nums lining-nums; }
.section-block.lg-crystal-tray { background: transparent; border-color: transparent; box-shadow: none; padding: 0; }
.danger-disclosure { padding: 12px 16px; border-radius: 16px; }
.danger-disclosure .danger-zone { margin-top: 10px; padding: 12px 14px; border-radius: 12px; border-top: 0; }
.advanced-collapse { border: 0; background: transparent; box-shadow: none; padding: 0; min-width: 0; max-width: 100%; }
.advanced-collapse__summary { cursor: pointer; font-size: 13px; font-weight: 600; color: var(--lg-text-body, var(--text-secondary)); list-style: none; display: flex; align-items: center; gap: 8px; padding: 12px 16px; border-radius: 14px; min-width: 0; }
.advanced-collapse__summary::-webkit-details-marker { display: none; }
.advanced-collapse__summary::before { content: "▸"; font-size: 12px; flex-shrink: 0; transition: transform 0.15s ease; }
.advanced-collapse[open] .advanced-collapse__summary::before { transform: rotate(90deg); }
.advanced-collapse__body { margin-top: 12px; min-width: 0; }
@media (max-width: 480px) { .detail-workspace-nav { width: 100%; } .detail-workspace-nav__tab { flex: 0 0 auto; padding: 6px 10px; font-size: 12px; } .advanced-collapse__summary { padding: 10px 14px; } }
</style>
