<template>
  <div class="apple-family-panel" :class="hideInternalTabs ? 'apple-family-panel--flat' : (activeTab === 'family' ? ['lg-crystal-panel', 'lg-conic-rim'] : 'lg-crystal-tray')">
    <el-alert
      v-if="isLocked"
      data-testid="family-account-locked-banner"
      type="error"
      :closable="false"
      show-icon
      :title="tt('该 Apple ID 已被永久封禁，家庭共享 / APS / iCloud+ 入口已全部止损锁定', 'This Apple ID is permanently locked; Family Sharing, APS, and iCloud+ actions are disabled')"
      :description="tt('账号已处于永久封禁终态，不可再发起原生登录、APS 注册、家庭共享操作或刷新探测。', 'Account is permanently locked. Native sign-in, APS registration, Family Sharing mutations, and refresh probes are blocked.')"
    />
    <el-alert v-if="storageNotice && !isLocked && activeTab !== 'aps'" data-testid="family-storage-notice" :type="storageNotice.skipped ? 'info' : 'warning'" :title="storageNotice.title" show-icon @close="storageNotice = null">
      <div class="apple-family-panel__actions">
        <span>{{ storageNotice.reason }}</span>
        <el-button size="small" plain :icon="Refresh" :loading="refreshLoading" :disabled="refreshDisabled" @click="refreshFamilyFromApple">{{ tt("刷新共享存储状态", "Refresh shared storage status") }}</el-button>
      </div>
    </el-alert>
    <el-tabs v-model="activeTab" class="apple-family-tabs">
      <el-tab-pane :label="t('accountsSec.detail.tabAps')" name="aps" lazy>
        <AppleAPSPanel :key="accountId" :account-id="accountId" :account-email="accountEmail" :account-enabled="accountEnabled && !isLocked" :panel-visible="panelVisible && activeTab === 'aps'" :native-authenticated="nativeAuthenticated" :csrf-token="csrfToken" :busy="actionsBlocked" @busy="childAPSBusy = $event" @updated="loadLocalState" @request-native-login="openLoginDialog($event)" />
      </el-tab-pane>
      <el-tab-pane :label="t('accountsSec.detail.tabFamily')" name="family" lazy>
        <RequestAlert v-if="panelError" :error="panelError" closable @close="panelError = null">
          <el-button v-if="panelPrecondition.matched && panelPrecondition.targetAccountId" type="primary" size="small" plain data-testid="goto-icloud-mail-setup" @click="handleOpenICloudMailSetup(panelPrecondition.targetAccountId)">
            {{ String(panelPrecondition.targetAccountId) === String(accountId) ? tt("前往激活并设置 iCloud 邮箱 ↗", "Activate & Set Up iCloud Mail ↗") : tt("前往子号 #{id} 激活并设置 iCloud 邮箱 ↗", "Go to Account #{id} to Set Up iCloud Mail ↗", { id: panelPrecondition.targetAccountId }) }}
          </el-button>
        </RequestAlert>
        <div v-if="(isColdStartWarmup || activeFamilyObserve) && !isLocked" class="apple-family-panel__risk-notices">
          <el-alert
            v-if="isColdStartWarmup"
            type="warning"
            :closable="false"
            show-icon
            :title="t('accountsSec.detail.warmupRiskTitle')"
          >
            <div class="apple-family-panel__notice-body">
              <span>{{ t("accountsSec.detail.warmupFamilyRiskDesc") }}</span>
              <el-button size="small" type="warning" plain :loading="warmupActionLoading" @click="setWarmupExempt">
                {{ t("accountsSec.detail.warmupQuickExemptBtn") }}
              </el-button>
            </div>
          </el-alert>
          <el-alert
            v-if="activeFamilyObserve"
            type="warning"
            :closable="false"
            show-icon
            :title="t('accountsSec.detail.familyObserveTitle')"
          >
            <div class="apple-family-panel__notice-body">
              <span>{{ familyObserveDescription }}</span>
              <el-button size="small" type="warning" plain :loading="familyObserveLoading" @click="clearFamilyObserve">
                {{ t("accountsSec.detail.familyObserveClearBtn") }}
              </el-button>
            </div>
          </el-alert>
        </div>
        <div v-if="initialLoading" class="apple-family-panel__skeleton">
          <GlassSkeleton variant="detail" :rows="3" />
        </div>
        <template v-else>
          <AppleFamilyStorageBanner mode="strip" :snapshot="snapshot" :account-locked="isLocked" :native-authenticated="nativeAuthenticated" :native-status-label="nativeStatusLabel" :native-status-tag-type="nativeStatusTagType" :role-summary-label="roleSummaryLabel" :role-tag-type="roleTagType" :storage-status-label="storageStatusLabel" :storage-tag-type="storageTagType" :over-quota="isStorageOverQuota(snapshot)" :native-login-disabled="nativeLoginDisabled" :refresh-loading="refreshLoading" :refresh-disabled="refreshDisabled" :login-label="t('accountsSec.family.nativeLoginBtn')" :reauth-label="t('accountsSec.family.nativeReauthBtn')" :refresh-label="t('accountsSec.family.refreshAppleBtn')" @open-login="openLoginDialog()" @open-reauth="openLoginDialog({ forceReauth: true })" @refresh="refreshFamilyFromApple" />
          <FamilyTabOperations :account-id="accountId" :account-role="accountRole" :account-enabled="accountEnabled && !isLocked" :csrf-token="csrfToken" :native-authenticated="nativeAuthenticated" :native-auth="nativeAuth" :family-state="familyState" :snapshot="snapshot" :invitations="invitations" :actions-blocked="actionsBlocked" :mutation-loading="mutationLoading" :logout-loading="logoutLoading" :can-logout-native="canLogoutNative" :is-organizer="isOrganizer" :can-create-family="canCreateFamily" :can-share-storage="canShareStorage" :can-join-storage="canJoinStorage" @create-family="confirmCreateFamily" @share-storage="confirmShareStorage" @join-storage="confirmJoinStorage" @open-icloud-plus="openIcloudPlusTab" @open-add-member="openAddMemberDialog" @open-invite="openInviteDialog" @open-remove="openRemoveMemberDialog" @open-join-organizer="openJoinOrganizerDialog" @open-accept-invite="openAcceptInviteDialog" @leave-family="confirmLeaveFamily" @logout-native="confirmLogoutNative" @family-updated="applyFamilyUpdate" @reload="loadLocalState" @error="panelError = $event">
            <div v-if="snapshot && isPrimaryAccount" class="apple-family-panel__snapshot lg-crystal-subrow" data-member-scope="primary">
              <AppleFamilyStorageBanner mode="primary-summary" :snapshot="snapshot" :pool-total-label="t('accountsSec.family.poolTotalLabel', {}, '家庭共享池总额度：')" :formatted-storage-capacity="formatStorageCapacity(snapshot.storageBytes)" :self-remaining-text="selfRemainingText" :family-member-count="familyMemberCount" :checked-at-text="formatTime(snapshot.checkedAt, { seconds: true })" />
              <div v-if="showFamilyPoolMeter" class="apple-family-panel__pool-meter">
                <LiquidCapacityMeter :percentage="familyPoolUsagePercent" tone="auto" :label="tt('家庭共享池容量水位', 'Family shared storage level')" />
              </div>
              <div v-if="showCompactMemberList" class="apple-family-panel__member-list apple-family-panel__member-list--compact" data-member-list="compact">
                <div v-for="(m, idx) in snapshot.members" :key="m.memberKey || m.dsid || m.localAccountId || m.appleId || idx" class="apple-family-panel__member-row apple-family-panel__member-row--compact lg-crystal-subrow">
                  <span class="apple-family-panel__compact-email" :title="memberEmailLabel(m)">{{ memberEmailLabel(m) }}</span>
                  <div class="apple-family-panel__compact-meta">
                    <el-tag size="small" :type="memberStorageMode(m).tagType" effect="plain" disable-transitions>{{ memberStorageMode(m).label }}</el-tag>
                    <span class="apple-family-panel__compact-remain">{{ memberRemainingText(m) }}</span>
                    <el-button v-if="isOrganizer && !m.isOrganizer && !m.isSelf && !m.isChild && (m.memberKey || m.localAccountId || m.appleId)" type="danger" link size="small" :disabled="actionsBlocked" @click="promptRemoveSpecificMember(m)">{{ t("accountsSec.family.removeMemberBtn") }}</el-button>
                  </div>
                </div>
              </div>
              <p v-else-if="snapshot.member && isOrganizer" class="field-help" style="margin: 0">{{ tt("共 {n} 名成员，点击刷新同步成员列表。", "{n} family members; refresh to load member list.", { n: snapshot.membersCount || 1 }) }}</p>
              <p v-else-if="!snapshot.member" class="field-help" style="margin: 0">{{ tt("当前未加入家庭组（资格：{elig}）。", "Not in a family group (Eligibility: {elig}).", { elig: eligibilityLabel }) }}</p>
            </div>
            <div v-else-if="snapshot" class="apple-family-panel__snapshot apple-family-panel__snapshot--member lg-crystal-subrow" data-member-scope="member">
              <AppleFamilyStorageBanner mode="member-summary" :snapshot="snapshot" :storage-status-label="storageStatusLabel" :self-remaining-text="selfRemainingText" :family-member-count="familyMemberCount" :checked-at-text="formatTime(snapshot.checkedAt, { seconds: true })" :eligibility-label="eligibilityLabel" />
            </div>
            <div v-else class="apple-family-panel__empty lg-crystal-subrow">
              <p class="field-help" style="margin: 0">{{ t("accountsSec.family.noSnapshotHint") }}</p>
            </div>
          </FamilyTabOperations>
        </template>
      </el-tab-pane>
      <el-tab-pane :label="t('accountsSec.detail.tabIcloudPlus')" name="icloud-plus" lazy>
        <AppleICloudPlusPanel :account-id="accountId" :account-email="accountEmail" :account-role="accountRole" :account-enabled="accountEnabled && !isLocked" :native-authenticated="nativeAuthenticated" :family-snapshot="snapshot" :refresh-seq="plusRefreshSeq" :csrf-token="csrfToken" :busy="actionsBlocked" :warmup="warmup" :family-observe="familyObserve" :warmup-action-loading="warmupActionLoading" :family-observe-loading="familyObserveLoading" @busy="childICloudPlusBusy = $event" @updated="loadLocalState" @changed="syncFamilyStatusAfterPlusChange" @family-updated="applyFamilyUpdate" @create-family="confirmCreateFamily" @open-add-member="openAddMemberDialog" @open-join-organizer="openJoinOrganizerDialog" @set-warmup-exempt="setWarmupExempt" @clear-family-observe="clearFamilyObserve" />
      </el-tab-pane>
    </el-tabs>
    <FamilyNativeLoginDialog :account-id="accountId" :account-email="accountEmail" :csrf-token="csrfToken" :ctx="loginDialogCtx" />
    <FamilyManageDialogs :account-id="accountId" :csrf-token="csrfToken" :ctx="manageDialogsCtx" @family-updated="applyFamilyUpdate" @reload="loadLocalState" @open-icloud-mail-setup="handleOpenICloudMailSetup" />
  </div>
</template>

<script setup>
import { Refresh } from "@element-plus/icons-vue";
import { ElMessage, ElMessageBox } from "element-plus";
import { computed, onActivated, onBeforeUnmount, ref, watch } from "vue";
import {
  addAccountFamilyMember, createAccountFamily, enableAccountFamilyStorageSharing, generateAccountDeviceCode, getAccountFamilyCandidates, getAccountFamilyStatus,
  getAccountNativeAuth, joinAccountFamilyStorage, joinOrganizerFamily, listAccountFamilyInvitations, listFamilyOverview,
  loginAccountNativeAuth, logoutAccountNativeAuth, refreshAccountFamilyStatus, removeAccountFamilyMember, requestAccountNativeCode,
  shareAccountFamilyStorage, verifyAccountNativeCode, verifyAddAccountFamilyMember,
  clearAccountFamilyRiskObservation, setAccountWarmupExemption,
} from "../api/admin.js";
import { leaveAccountFamily } from "../api/admin/family.js";
import * as i18nMod from "../i18n/index.js";
import AppleAPSPanel from "./AppleAPSPanel.vue";
import AppleFamilyStorageBanner from "./AppleFamilyStorageBanner.vue";
import AppleICloudPlusPanel from "./AppleICloudPlusPanel.vue";
import GlassSkeleton from "./common/GlassSkeleton.vue";
import LiquidCapacityMeter from "./common/LiquidCapacityMeter.vue";
import FamilyManageDialogs from "./family/FamilyManageDialogs.vue";
import FamilyNativeLoginDialog from "./family/FamilyNativeLoginDialog.vue";
import FamilyTabOperations from "./family/FamilyTabOperations.vue";
import {
  normalizeSavedRole,
  resolveAccountFamilyCapabilities,
  resolveFamilyRolePresentation,
} from "./family/familyCapabilities.js";
import * as famHelpers from "./family/familyOverviewHelpers.js";
import RequestAlert from "./RequestAlert.vue";
import { confirmationCancelled } from "../utils/feedback.js";
import { formatTime } from "../utils/format.js";
import * as twoFactorMod from "../utils/twoFactorCopy.js";
const t = (k, p = {}, fb = "") => (typeof i18nMod !== "undefined" ? i18nMod.t(k, p, fb) : fb || k);
const tt = (zh, en, p = {}) => (typeof i18nMod !== "undefined" ? i18nMod.tt(zh, en, p) : zh);
const wrapAuthErr = (err, ctx) => (typeof twoFactorMod !== "undefined" && twoFactorMod.normalizeNativeAuthError ? twoFactorMod.normalizeNativeAuthError(err, ctx) : err);
const props = defineProps({
  accountId: { type: [Number, String], required: true }, accountEmail: { type: String, default: "" }, accountRole: { type: String, default: "primary" },
  accountEnabled: { type: Boolean, default: true }, accountLocked: { type: Boolean, default: false }, csrfToken: { type: String, default: "" }, busy: { type: Boolean, default: false },
  hideInternalTabs: { type: Boolean, default: false }, requestedTab: { type: Object, default: null }, panelVisible: { type: Boolean, default: true },
  warmup: { type: Object, default: null }, familyObserve: { type: Object, default: null },
});
const emit = defineEmits(["busy", "family-change", "open-icloud-plus", "open-icloud-mail-setup"]);
const activeTab = ref("aps"), pendingRequestedAction = ref(null), childICloudPlusBusy = ref(false), childAPSBusy = ref(false), plusRefreshSeq = ref(0);
const initialLoading = ref(false), refreshLoading = ref(false), logoutLoading = ref(false), mutationLoading = ref("");
const dialogVisible = ref(false), dialogLoginMode = ref("login"), dialogForceReauth = ref(false), dialogStep = ref("login");
const dialogLoading = ref(false), codeRequestLoading = ref(false), panelError = ref(null), dialogError = ref(null);
const nativeAuth = ref(null), familyState = ref(null), invitations = ref([]), password = ref("");
const storageNotice = ref(null);
const warmupActionLoading = ref(false), familyObserveLoading = ref(false);
const useSavedPasswordOnNativeLogin = ref(false), useLocalCodeOnNativeLogin = ref(true), challengeId = ref(""), verificationCode = ref("");
const verificationMethod = ref("trusted_device"), verificationOwner = ref(""), localCodeEligible = ref(false), trustedDeviceCount = ref(0);
const trustedDeviceNames = ref([]), noTrustedDevices = ref(false), phoneDiscoveryDegraded = ref(false), selectedPhoneId = ref(null);
const trustedPhones = ref([]), requestAfter = ref(null), candidates = ref([]), candidatesLoading = ref(false);
const candidateLiveCheck = ref(null), addMemberVisible = ref(false), addMemberStep = ref("select"), addMemberLoading = ref(false);
const addMemberError = ref(null), addTargetId = ref(null), addTargetPassword = ref(""), addAutoJoinStorage = ref(true);
const addChallengeId = ref(""), addChallengeTargetEmail = ref(""), addVerifyCode = ref(""), addVerifyMethod = ref("trusted_device");
const addVerificationOwner = ref(""), addLocalCodeEligible = ref(false), addTrustedDeviceCount = ref(0), addTrustedDeviceNames = ref([]);
const addNoTrustedDevices = ref(false), addTrustedPhones = ref([]), addSelectedPhoneId = ref(null), addRequestAfter = ref(null);
const inviteDialogVisible = ref(false), acceptDialogVisible = ref(false), removeDialogVisible = ref(false), removeLoading = ref(false);
const removeError = ref(null), removeMemberAppleId = ref(""), removeMemberKey = ref(""), removeTargetAccountId = ref(null);
const removeMemberLabel = ref(""), joinOrganizerVisible = ref(false), joinOrganizerStep = ref("select"), joinOrganizerLoading = ref(false);
const joinLocalCodeLoading = ref(false), joinOrganizerError = ref(null), organizerOptions = ref([]), organizerListLoading = ref(false);
const selectedOrganizerId = ref(null), joinChallengeOrganizerId = ref(null), joinOrganizerPassword = ref(""), joinOrganizerAutoStorage = ref(true);
const joinOrganizerChallengeId = ref(""), joinOrganizerCode = ref(""), joinVerifyMethod = ref("trusted_device"), joinVerificationOwner = ref("");
const joinLocalCodeEligible = ref(false), joinTrustedDeviceCount = ref(0), joinTrustedDeviceNames = ref([]), joinNoTrustedDevices = ref(false);
const joinTrustedPhones = ref([]), joinSelectedPhoneId = ref(null), joinRequestAfter = ref(null);
let alive = true, generation = 0, loadSeq = 0, addMemberSeq = 0, joinOrganizerSeq = 0, candidateCheckSeq = 0;
let deferFamilyPublish = false;
let pendingFamilyPublish = false;
const createGuard = () => { const g = generation, id = props.accountId; return () => alive && g === generation && id === props.accountId; };
function clearAuthSecrets() {
  password.value = ""; verificationCode.value = ""; challengeId.value = "";
  trustedPhones.value = []; selectedPhoneId.value = null; verificationMethod.value = "trusted_device";
  verificationOwner.value = ""; localCodeEligible.value = false; trustedDeviceCount.value = 0;
  trustedDeviceNames.value = []; noTrustedDevices.value = false; requestAfter.value = null;
}
function resetAddMemberState() {
  addMemberSeq += 1;
  addMemberStep.value = "select"; addMemberError.value = null; addTargetId.value = null;
  addTargetPassword.value = ""; addAutoJoinStorage.value = true; addChallengeId.value = "";
  addChallengeTargetEmail.value = ""; addVerifyCode.value = ""; candidateLiveCheck.value = null;
}
const snapshot = computed(() => familyState.value?.snapshot || null);
const resolvedNativeStatus = computed(() => nativeAuth.value?.status || familyState.value?.nativeStatus || "login_required");
const isLocked = computed(() => Boolean(props.accountLocked || String(resolvedNativeStatus.value || "").trim().toLowerCase() === "locked"));
const nativeAuthenticated = computed(() => !isLocked.value && resolvedNativeStatus.value === "authenticated");
const canLogoutNative = computed(() => !isLocked.value && resolvedNativeStatus.value !== "login_required");
const savedAccountRole = computed(() => normalizeSavedRole(props.accountRole));
const isPrimaryAccount = computed(() => savedAccountRole.value === "primary");
const isOrganizer = computed(() => Boolean(snapshot.value?.member && snapshot.value?.organizer));
const showCompactMemberList = computed(() => Boolean(isPrimaryAccount.value && isOrganizer.value && Array.isArray(snapshot.value?.members) && snapshot.value.members.length > 0));
const familyMemberCount = computed(() => {
  if (!snapshot.value?.member) return 0;
  return Math.max(Number(snapshot.value.membersCount) || 0, Array.isArray(snapshot.value.members) ? snapshot.value.members.length : 0, 1);
});
const organizerFamilyFull = computed(() => Boolean(panelCapabilities.value?.familyFull || (isOrganizer.value && familyMemberCount.value >= 6)));
const canCreateFamily = computed(() => Boolean(savedAccountRole.value === "primary" && snapshot.value && !snapshot.value.member && (!snapshot.value.eligibilityKnown || snapshot.value.eligible)));
const canShareStorage = computed(() => Boolean(savedAccountRole.value === "primary" && isOrganizer.value && !(snapshot.value?.storageParticipating && snapshot.value?.storageEnabled)));
const canJoinStorage = computed(() => Boolean(snapshot.value?.member && !snapshot.value?.organizer && snapshot.value?.storageAvailable && !snapshot.value?.storageParticipating));
const isColdStartWarmup = computed(() => Boolean(
  props.warmup &&
  !props.warmup.exempt &&
  (Number(props.warmup.stage) === 0 || String(props.warmup.stageLabel || "").toLowerCase() === "cold_start"),
));
const activeFamilyObserve = computed(() => {
  if (!props.familyObserve) return null;
  const until = props.familyObserve.observeUntil;
  if (!until) return props.familyObserve;
  const expiresAt = Date.parse(until);
  return !Number.isFinite(expiresAt) || expiresAt > Date.now() ? props.familyObserve : null;
});
const familyObserveDescription = computed(() => {
  const until = activeFamilyObserve.value?.observeUntil;
  const timeText = until ? formatTime(until, { seconds: true }) : tt("待风险解除", "Until risk review is complete");
  return t("accountsSec.detail.familyObserveDesc", { time: timeText });
});
const internalBusy = computed(() =>
  refreshLoading.value || logoutLoading.value || Boolean(mutationLoading.value) || dialogLoading.value ||
  codeRequestLoading.value || addMemberLoading.value || joinOrganizerLoading.value || removeLoading.value ||
  childICloudPlusBusy.value || childAPSBusy.value || warmupActionLoading.value || familyObserveLoading.value,
);
const actionsBlocked = computed(() => props.busy || internalBusy.value || isLocked.value);
const nativeLoginDisabled = computed(() => actionsBlocked.value || !props.accountEnabled || isLocked.value || (nativeAuth.value !== null && !nativeAuth.value.configured));
const refreshDisabled = computed(() => actionsBlocked.value || !props.accountEnabled || isLocked.value || !nativeAuthenticated.value || (nativeAuth.value !== null && !nativeAuth.value.configured));
const nativeStatusLabel = computed(() => (isLocked.value ? tt("已封禁", "Locked") : ({
  authenticated: tt("已连接", "Connected"),
  delegate_failed: tt("需重新校验", "Verify Needed"),
  expired: tt("会话已过期", "Expired"),
  locked: tt("已封禁", "Locked"),
  login_required: tt("未连接", "Offline"),
}[resolvedNativeStatus.value] || tt("未连接", "Offline"))));
const nativeStatusTagType = computed(() => (isLocked.value ? "danger" : (resolvedNativeStatus.value === "authenticated" ? "success" : (resolvedNativeStatus.value === "delegate_failed" || resolvedNativeStatus.value === "expired" ? "warning" : "info"))));
const panelCapabilities = computed(() => resolveAccountFamilyCapabilities({ accountRole: props.accountRole, snapshot: snapshot.value, nativeAuthenticated: nativeAuthenticated.value, serverCapabilities: familyState.value?.capabilities || null }));
const rolePresentation = computed(() => resolveFamilyRolePresentation({ snapshot: snapshot.value, capabilities: panelCapabilities.value }));
const roleSummaryLabel = computed(() => rolePresentation.value.label);
const roleTagType = computed(() => rolePresentation.value.tagType);
const eligibilityLabel = computed(() => rolePresentation.value.eligibilityLabel);
const storageStatusLabel = computed(() => {
  const s = snapshot.value;
  if (!s || !s.member) return tt("未加入家庭", "Not in a Family");
  if (!s.storageKnown) return tt("待确认", "Pending");
  if (s.storageSource === "personal") return t("accountsSec.family.storageSourcePersonal", {}, "使用个人免费 5 GB");
  if (s.storageParticipating && s.storageEnabled) return tt("共享 iCloud+ 已启用", "Shared iCloud+ Active");
  if (s.storageAvailable && !s.storageParticipating) return tt("共享池可用（当前用个人空间）", "Pool Ready (Using Personal)");
  if (s.storageParticipating && !s.storageEnabled) return tt("已加入但未启用", "Joined, Inactive");
  return tt("未启用共享存储", "Sharing Off");
});
const storageTagType = computed(() => !snapshot.value?.member || !snapshot.value?.storageKnown ? "info" : (snapshot.value.storageParticipating && snapshot.value.storageEnabled ? "success" : (snapshot.value.storageAvailable && !snapshot.value.storageParticipating ? "warning" : "info")));
watch(verificationMethod, (next) => {
  if (next === "sms" && !selectedPhoneId.value && trustedPhones.value.length === 1) selectedPhoneId.value = trustedPhones.value[0]?.id ?? null;
}, { flush: "sync" });
watch(internalBusy, (value) => emit("busy", value), { flush: "sync" });
watch(isLocked, (locked) => {
  if (!locked) return;
  dialogVisible.value = false;
  addMemberVisible.value = false;
  inviteDialogVisible.value = false;
  acceptDialogVisible.value = false;
  removeDialogVisible.value = false;
  joinOrganizerVisible.value = false;
  dialogStep.value = "login";
  dialogError.value = null;
  clearAuthSecrets();
  resetAddMemberState();
  resetJoinOrganizerState();
}, { flush: "sync" });
const formatStorageCapacity = (b) => (typeof famHelpers !== "undefined" ? famHelpers.formatCapacity(b) : `${b || 0} B`);
const isStorageOverQuota = (snap) => (typeof famHelpers !== "undefined" ? famHelpers.isStorageOverQuota(snap) : false);
const familyPoolQuotaState = computed(() => (
  typeof famHelpers !== "undefined" && typeof famHelpers.resolveQuotaAndPoolUsed === "function"
    ? famHelpers.resolveQuotaAndPoolUsed(snapshot.value)
    : { quotaBytes: Number(snapshot.value?.storageBytes || 0), poolUsedBytes: Number(snapshot.value?.storageUsedBytes || 0), poolUsedKnown: Boolean(snapshot.value?.storageUsedKnown || Number(snapshot.value?.storageUsedBytes || 0) > 0) }
));
const showFamilyPoolMeter = computed(() => familyPoolQuotaState.value.quotaBytes > 0 && familyPoolQuotaState.value.poolUsedKnown);
const familyPoolUsagePercent = computed(() => {
  const { quotaBytes: total, poolUsedBytes: used, poolUsedKnown } = familyPoolQuotaState.value;
  return total <= 0 || !poolUsedKnown ? 0 : Math.min(100, Math.max(0, Math.round((used / total) * 1000) / 10));
});
const selfRemainingText = computed(() => (typeof famHelpers !== "undefined" && typeof famHelpers.resolveSnapshotRemainingText === "function" ? famHelpers.resolveSnapshotRemainingText(snapshot.value) : "-"));
const memberEmailLabel = (m) => (typeof famHelpers !== "undefined" && typeof famHelpers.resolveMemberEmailLabel === "function" ? famHelpers.resolveMemberEmailLabel(m, (m?.isSelf || m?.self) ? props.accountEmail : "") : String(m?.localEmail || m?.appleId || m?.appleIdMasked || m?.displayName || "-"));
const memberStorageMode = (m) => (typeof famHelpers !== "undefined" && typeof famHelpers.resolveMemberStorageMode === "function" ? famHelpers.resolveMemberStorageMode(m, snapshot.value) : { mode: m?.storageParticipating ? "shared" : "personal", label: m?.storageParticipating ? tt("共享空间", "Shared") : tt("个人空间", "Personal"), tagType: m?.storageParticipating ? "success" : "info" });
const memberRemainingText = (m) => (typeof famHelpers !== "undefined" && typeof famHelpers.resolveMemberRemainingCapacity === "function" ? famHelpers.resolveMemberRemainingCapacity(m, snapshot.value).text : "-");
function publishFamilyChange() {
  if (deferFamilyPublish) { pendingFamilyPublish = true; return; }
  emit("family-change", { accountId: props.accountId, nativeAuth: nativeAuth.value, family: familyState.value });
}

async function setWarmupExempt() {
  const targetAccountId = props.accountId;
  if (!targetAccountId || warmupActionLoading.value) return;
  const valid = createGuard();
  warmupActionLoading.value = true;
  panelError.value = null;
  try {
    await setAccountWarmupExemption(targetAccountId, { exempt: true }, props.csrfToken);
    if (!valid()) return;
    ElMessage.success(t("accountsSec.detail.warmupExemptedToast"));
    emit("family-change");
  } catch (error) {
    if (valid()) panelError.value = error;
  } finally {
    if (valid()) warmupActionLoading.value = false;
  }
}

async function clearFamilyObserve() {
  const targetAccountId = props.accountId;
  if (!targetAccountId || familyObserveLoading.value) return;
  const valid = createGuard();
  try {
    await ElMessageBox.confirm(
      t("accountsSec.detail.familyObserveClearConfirm"),
      t("accountsSec.detail.familyObserveClearTitle"),
      {
        type: "warning",
        confirmButtonText: t("accountsSec.detail.familyObserveClearBtn"),
        cancelButtonText: tt("取消", "Cancel"),
      },
    );
  } catch (error) {
    if (!valid() || confirmationCancelled(error)) return;
    panelError.value = error;
    return;
  }
  if (!valid()) return;
  familyObserveLoading.value = true;
  panelError.value = null;
  try {
    await clearAccountFamilyRiskObservation(targetAccountId, props.csrfToken);
    if (!valid()) return;
    ElMessage.success(t("accountsSec.detail.familyObserveClearedToast"));
    emit("family-change");
  } catch (error) {
    if (valid()) panelError.value = error;
  } finally {
    if (valid()) familyObserveLoading.value = false;
  }
}
function flushFamilyPublish() {
  if (!deferFamilyPublish && pendingFamilyPublish) {
    pendingFamilyPublish = false;
    publishFamilyChange();
  }
}
async function loadInvitationsSafe(valid) {
  if (typeof listAccountFamilyInvitations !== "function") return;
  try { const list = await listAccountFamilyInvitations(props.accountId); if (valid()) invitations.value = Array.isArray(list) ? list : []; } catch { /* optional */ }
}
async function loadLocalState() {
  const valid = createGuard(), seq = ++loadSeq;
  initialLoading.value = nativeAuth.value === null && familyState.value === null; panelError.value = null;
  try {
    const [authResult, familyResult] = await Promise.all([getAccountNativeAuth(props.accountId), getAccountFamilyStatus(props.accountId)]);
    if (!valid() || seq !== loadSeq) return;
    nativeAuth.value = authResult; familyState.value = familyResult; publishFamilyChange(); void loadInvitationsSafe(valid);
    if (pendingRequestedAction.value) { const nextAct = pendingRequestedAction.value; pendingRequestedAction.value = null; openLoginDialog({ mode: nextAct }); }
  } catch (error) { if (valid() && seq === loadSeq) panelError.value = error; } finally { if (valid() && seq === loadSeq) initialLoading.value = false; }
}
async function syncFamilyStatusAfterPlusChange() {
  const valid = createGuard();
  try {
    const familyResult = await getAccountFamilyStatus(props.accountId, { bypassCache: true });
    if (valid() && familyResult) applyFamilyUpdate(familyResult);
  } catch { /* silent sync fallback */ }
}
function applyFamilyUpdate(result) {
  familyState.value = result;
  const notice = storageNotice.value;
  const current = result?.snapshot;
  if (notice && current?.member && !current.stale && current.storageBytes >= 50 * 1024 ** 3) {
    const confirmed = notice.self
      ? current.storageAvailable && current.storageParticipating && current.storageEnabled
      : current.members?.some(member => member.localAccountId && String(member.localAccountId) === String(notice.targetId) && member.storageParticipating);
    if (confirmed) storageNotice.value = null;
  }
  if (nativeAuth.value && result?.nativeStatus) nativeAuth.value = { ...nativeAuth.value, status: result.nativeStatus };
  publishFamilyChange();
}
function applyChallenge(result) {
  challengeId.value = result.challengeId || challengeId.value;
  if (Array.isArray(result.trustedPhones) && (result.trustedPhones.length > 0 || trustedPhones.value.length === 0)) trustedPhones.value = result.trustedPhones;
  noTrustedDevices.value = Boolean(result.noTrustedDevices);
  if (typeof result.phoneDiscoveryDegraded === "boolean") phoneDiscoveryDegraded.value = result.phoneDiscoveryDegraded;
  verificationMethod.value = (result.method === "sms" || (result.method !== "trusted_device" && noTrustedDevices.value)) && trustedPhones.value.length > 0 ? "sms" : "trusted_device";
  if (result.selectedPhoneId) selectedPhoneId.value = result.selectedPhoneId;
  else if (trustedPhones.value.length === 1) selectedPhoneId.value = trustedPhones.value[0].id;
  if (result.requestAfter) requestAfter.value = result.requestAfter;
  verificationOwner.value = result.verificationOwner || ""; localCodeEligible.value = Boolean(result.localCodeEligible); trustedDeviceCount.value = Number(result.trustedDeviceCount) || 0;
  trustedDeviceNames.value = Array.isArray(result.trustedDeviceNames) ? result.trustedDeviceNames : [];
}
function openLoginDialog(options = {}) {
  if (isLocked.value || nativeLoginDisabled.value) return;
  clearAuthSecrets();
  const mode = options && typeof options === "object" ? options.mode : "";
  const force = Boolean(mode === "force_reauth" || (options && typeof options === "object" && options.forceReauth));
  dialogForceReauth.value = force; dialogLoginMode.value = !force && (mode === "refresh_device_credentials" || (nativeAuth.value?.status === "authenticated" && nativeAuth.value?.hasDeviceToken === false)) ? "refresh_device_credentials" : "login";
  useSavedPasswordOnNativeLogin.value = Boolean(nativeAuth.value?.hasSavedPassword); useLocalCodeOnNativeLogin.value = Boolean(nativeAuth.value?.hasApsCredential);
  dialogError.value = null; dialogStep.value = "login"; dialogVisible.value = true;
}
watch(() => props.requestedTab, (req) => {
  if (["aps", "family", "icloud-plus"].includes(req?.tab)) activeTab.value = req.tab;
  if (["open_native_login", "refresh_device_credentials", "force_reauth"].includes(req?.action)) {
    const targetMode = req.action === "open_native_login" ? "login" : req.action;
    if (nativeAuth.value === null && initialLoading.value) pendingRequestedAction.value = targetMode; else openLoginDialog({ mode: targetMode });
  }
}, { immediate: true });
function closeDialog(done) { if (dialogLoading.value || codeRequestLoading.value) return; clearAuthSecrets(); dialogError.value = null; dialogStep.value = "login"; done(); }
function cancelDialog() { if (dialogLoading.value || codeRequestLoading.value) return; clearAuthSecrets(); dialogError.value = null; dialogStep.value = "login"; dialogVisible.value = false; }
async function submitNativeLogin() {
  if (dialogLoading.value || nativeLoginDisabled.value) return;
  const useSaved = Boolean(useSavedPasswordOnNativeLogin.value && nativeAuth.value?.hasSavedPassword && !password.value);
  if (!useSaved && !password.value) { dialogError.value = new Error(tt("请输入 Apple ID 登录密码", "Please enter Apple ID password")); return; }
  const valid = createGuard(); ++loadSeq; dialogLoading.value = true; dialogError.value = null;
  const submittedPassword = password.value, syncReg = Boolean(dialogLoginMode.value === "refresh_device_credentials" || nativeAuth.value?.hasApsCredential);
  password.value = "";
  try {
    const payload = { password: submittedPassword, use_local_device_code: Boolean(nativeAuth.value?.hasApsCredential && useLocalCodeOnNativeLogin.value), ...(useSaved ? { use_saved_credentials: true } : {}), ...(syncReg ? { sync_device_registration: true } : {}), ...(dialogForceReauth.value ? { force_reauth: true } : {}) };
    const result = await loginAccountNativeAuth(props.accountId, payload, props.csrfToken);
    if (!valid()) return;
    if (result.status === "verification_required" || result.status === "two_factor_required") {
      if (!result.challengeId) throw new Error(tt("未返回验证会话，请重试。", "Missing challenge ID; please retry."));
      applyChallenge(result); dialogStep.value = "verification"; return;
    }
    if (result.status === "authenticated") {
      if (result.session) nativeAuth.value = result.session;
      else {
        await loadLocalState();
        if (!valid()) return;
      }
      clearAuthSecrets(); dialogVisible.value = false; dialogStep.value = "login"; publishFamilyChange();
      ElMessage.success(tt("原生设备会话已连接", "Trusted device session connected")); return;
    }
    throw new Error(tt("登录状态未确认，请重试。", "Sign-in status unconfirmed; please retry."));
  } catch (error) {
    if (valid()) { if (error?.code === "SAVED_PASSWORD_UNAVAILABLE") useSavedPasswordOnNativeLogin.value = false; dialogError.value = wrapAuthErr(error, { action: "login", localCodeEligible: Boolean(nativeAuth.value?.hasApsCredential) }); }
  } finally { password.value = ""; if (valid()) dialogLoading.value = false; }
}
async function requestNativeVerificationCode() {
  if (isLocked.value || dialogLoading.value || codeRequestLoading.value || !challengeId.value) return;
  if (verificationMethod.value === "sms" && !selectedPhoneId.value) { dialogError.value = new Error(tt("请先选择受信任手机号", "Select a trusted phone number first")); return; }
  const valid = createGuard();
  codeRequestLoading.value = true; dialogError.value = null; verificationCode.value = "";
  try {
    const payload = { challenge_id: challengeId.value, method: verificationMethod.value, ...(verificationMethod.value === "sms" ? { phone_id: selectedPhoneId.value } : {}) };
    const result = await requestAccountNativeCode(props.accountId, payload, props.csrfToken);
    if (!valid()) return;
    applyChallenge(result); ElMessage.success(tt("已请求发送验证码", "Verification code requested"));
  } catch (error) {
    if (valid()) dialogError.value = wrapAuthErr(error, { action: "request_code", method: verificationMethod.value, localCodeEligible: Boolean(localCodeEligible.value || nativeAuth.value?.hasApsCredential), hasPhones: trustedPhones.value.length > 0 });
  } finally { if (valid()) codeRequestLoading.value = false; }
}
async function submitNativeVerification() {
  if (isLocked.value || dialogLoading.value || codeRequestLoading.value || !challengeId.value) return;
  if (verificationMethod.value === "sms" && !selectedPhoneId.value) { dialogError.value = new Error(tt("请先选择受信任手机号", "Select a trusted phone number first")); return; }
  const code = verificationCode.value.trim();
  if (!/^\d{6}$/.test(code)) { dialogError.value = new Error(tt("请输入 6 位数字验证码", "Enter a 6-digit verification code")); return; }
  const valid = createGuard(); ++loadSeq;
  dialogLoading.value = true; dialogError.value = null; verificationCode.value = "";
  try {
    const syncReg = Boolean(dialogLoginMode.value === "refresh_device_credentials" || nativeAuth.value?.hasApsCredential);
    const payload = { challenge_id: challengeId.value, code, method: verificationMethod.value, ...(verificationMethod.value === "sms" && selectedPhoneId.value ? { phone_id: selectedPhoneId.value } : {}), ...(syncReg ? { sync_device_registration: true } : {}) };
    const result = await verifyAccountNativeCode(props.accountId, payload, props.csrfToken);
    if (!valid()) return;
    if (result?.status === "verification_required" || result?.status === "two_factor_required" || (result?.challengeId && result?.status !== "authenticated")) {
      applyChallenge(result); verificationCode.value = ""; dialogError.value = null; dialogVisible.value = true; dialogStep.value = "verification";
      ElMessage.info(tt("已完成设备信任，请继续输入用于自动签署 Apple 隐私协议与条款的 6 位验证码", "Device trust established; enter the new 6-digit code to complete Apple privacy & terms repair"));
      return;
    }
    if (result.status !== "authenticated") throw new Error(tt("双重认证未完成，请重试。", "Verification incomplete; please retry."));
    if (result.session) nativeAuth.value = result.session;
    else {
      await loadLocalState();
      if (!valid()) return;
    }
    clearAuthSecrets(); dialogVisible.value = false; dialogStep.value = "login"; publishFamilyChange();
    ElMessage.success(tt("设备会话已完成验证", "Device session verified"));
  } catch (error) {
    if (valid()) dialogError.value = wrapAuthErr(error, { action: "verify", method: verificationMethod.value, localCodeEligible: Boolean(localCodeEligible.value || nativeAuth.value?.hasApsCredential), hasPhones: trustedPhones.value.length > 0 });
  } finally { verificationCode.value = ""; if (valid()) dialogLoading.value = false; }
}
async function confirmLogoutNative() {
  if (actionsBlocked.value || !canLogoutNative.value) return;
  try { await ElMessageBox.confirm(tt("将清除本地设备会话，不影响隐私邮箱和收信。", "Clears local device session without affecting Hide My Email or mail sync."), t("accountsSec.family.nativeLogoutBtn"), { type: "warning" }); }
  catch (error) { if (!confirmationCancelled(error)) panelError.value = error; return; }
  const valid = createGuard(); ++loadSeq; logoutLoading.value = true; panelError.value = null;
  try {
    await logoutAccountNativeAuth(props.accountId, props.csrfToken);
    if (!valid()) return;
    if (nativeAuth.value) nativeAuth.value = { ...nativeAuth.value, status: "login_required", hasMmeToken: false, hasFamilyToken: false, lastErrorCode: "" };
    if (familyState.value) familyState.value = { ...familyState.value, nativeStatus: "login_required" };
    publishFamilyChange(); ElMessage.success(tt("已退出设备会话", "Device session signed out"));
  } catch (error) { if (valid()) panelError.value = error; } finally { if (valid()) logoutLoading.value = false; }
}
async function refreshFamilyFromApple() {
  if (refreshDisabled.value) return;
  const valid = createGuard(); ++loadSeq; refreshLoading.value = true; panelError.value = null;
  try {
    const result = await refreshAccountFamilyStatus(props.accountId, props.csrfToken);
    if (!valid()) return;
    applyFamilyUpdate(result); void loadInvitationsSafe(valid); ElMessage.success(tt("已刷新家庭共享状态", "Family status refreshed"));
  } catch (error) {
    if (valid()) { panelError.value = error; if (error?.code === "NATIVE_SESSION_EXPIRED" && nativeAuth.value) nativeAuth.value = { ...nativeAuth.value, status: "expired" }; }
  } finally { if (valid()) refreshLoading.value = false; }
}
async function runConfirmedMutation(kind, body, title, apiFn, okMsg) {
  try { await ElMessageBox.confirm(body, title, { type: "warning" }); } catch (err) { if (confirmationCancelled(err)) return; return; }
  const valid = createGuard(); mutationLoading.value = kind; panelError.value = null;
  deferFamilyPublish = true;
  try {
    const result = await apiFn(props.accountId, props.csrfToken);
    if (!valid()) return;
    applyFamilyUpdate(result); plusRefreshSeq.value += 1; ElMessage.success(okMsg);
  } catch (err) { if (valid()) panelError.value = err; } finally { if (valid()) { mutationLoading.value = ""; deferFamilyPublish = false; flushFamilyPublish(); } }
}
const confirmCreateFamily = () => runConfirmedMutation("create", tt("以当前主号作为组织者创建新家庭组？", "Create a new Family Sharing group with this account as organizer?"), t("accountsSec.family.createFamilyBtn"), createAccountFamily, tt("家庭组已创建", "Family group created"));
const confirmShareStorage = () => {
  const apiFn = snapshot.value?.member ? shareAccountFamilyStorage : enableAccountFamilyStorageSharing;
  const prompt = snapshot.value?.member
    ? tt("开启当前组织者的 iCloud+ 家庭存储共享？", "Share this organizer's iCloud+ storage pool with family members?")
    : tt("以当前主号创建家庭组并开启 iCloud+ 家庭存储共享？", "Create a Family Sharing group and enable iCloud+ storage sharing?");
  return runConfirmedMutation("share", prompt, t("accountsSec.family.shareStorageBtn"), apiFn, tt("已开启家庭存储共享", "Family storage sharing enabled"));
};
const confirmJoinStorage = () => runConfirmedMutation("join", tt("切换为使用家庭共享存储空间？", "Switch to the shared family storage pool?"), t("accountsSec.family.joinStorageBtn"), joinAccountFamilyStorage, tt("已接入家庭共享空间", "Switched to shared family storage"));
async function confirmLeaveFamily() {
  try {
    await ElMessageBox.confirm(
      tt(
        "确定退出整个 Apple 家庭共享组吗？退出后将同时停止使用家庭共享 iCloud+ 存储；且 Apple 规定每个账号 12 个月内最多切换家庭组两次。这与「切回个人免费 5 GB（仅退共享存储）」不同。",
        "Leave the entire Apple Family Sharing group? This also stops using shared iCloud+ storage, and Apple allows switching families at most twice in 12 months. This is different from switching to Personal Free 5 GB (leaving shared storage only).",
      ),
      tt("退出家庭组", "Leave Family Group"),
      { type: "warning" },
    );
  } catch (err) {
    if (confirmationCancelled(err)) return;
    return;
  }
  const valid = createGuard();
  mutationLoading.value = "leave";
  deferFamilyPublish = true;
  panelError.value = null;
  try {
    const result = await leaveAccountFamily(props.accountId, props.csrfToken);
    if (!valid()) return;
    applyFamilyUpdate(result);
    plusRefreshSeq.value += 1;
    void loadInvitationsSafe(valid);
    ElMessage.success(tt("已退出家庭组", "Left family group"));
  } catch (err) {
    if (valid()) panelError.value = err;
  } finally {
    if (valid()) { mutationLoading.value = ""; deferFamilyPublish = false; flushFamilyPublish(); }
  }
}
function openIcloudPlusTab(opts) {
  activeTab.value = "icloud-plus";
  if (opts?.refresh) plusRefreshSeq.value += 1;
  emit("open-icloud-plus");
}
const panelPrecondition = computed(() => (
  typeof twoFactorMod !== "undefined" && typeof twoFactorMod.resolveFamilyPreconditionSetupTarget === "function"
    ? twoFactorMod.resolveFamilyPreconditionSetupTarget(panelError.value, props.accountId)
    : { matched: false, targetAccountId: null }
));
function handleOpenICloudMailSetup(targetAccountId) {
  emit("open-icloud-mail-setup", targetAccountId || props.accountId);
}
async function fetchCandidates(checkTargetId = null) {
  const valid = createGuard();
  const reqSeq = ++candidateCheckSeq;
  candidatesLoading.value = true;
  try {
    const res = await getAccountFamilyCandidates(props.accountId, { checkTargetId });
    if (!valid() || reqSeq !== candidateCheckSeq) return;
    candidates.value = res.candidates;
    if (checkTargetId && String(addTargetId.value) === String(checkTargetId)) candidateLiveCheck.value = res.liveCheck;
  } catch (err) {
    if (valid() && reqSeq === candidateCheckSeq) addMemberError.value = err;
  } finally {
    if (valid() && reqSeq === candidateCheckSeq) candidatesLoading.value = false;
  }
}
function openAddMemberDialog() {
  if (organizerFamilyFull.value) {
    ElMessage.warning?.(tt("家庭已满 6/6", "Family full 6/6"));
    return;
  }
  resetAddMemberState(); addMemberVisible.value = true; void fetchCandidates();
}
function openInviteDialog() { inviteDialogVisible.value = true; void fetchCandidates(); }
function openAcceptInviteDialog() { acceptDialogVisible.value = true; }
function onSelectCandidate(targetId) {
  addTargetId.value = targetId; candidateLiveCheck.value = null; addTargetPassword.value = "";
  addVerifyCode.value = ""; addChallengeId.value = ""; addMemberStep.value = "select";
  addMemberError.value = null;
  if (!targetId) return;
  const cand = candidates.value.find((item) => String(item?.accountId) === String(targetId));
  if (cand && (cand.eligibleLocal === false || cand.checkCode === "family_full")) {
    candidateCheckSeq += 1; candidatesLoading.value = false; return;
  }
  if (organizerFamilyFull.value) return;
  void fetchCandidates(targetId);
}
function storageFailureReason(error) {
  // Only render local copy. Upstream diagnostics may contain account or request details.
  if (/timeout|timed out|超时/i.test(error)) return tt("查询共享存储状态超时。", "The shared storage check timed out.");
  if (/unavailable|not available|不可用|未开启/i.test(error)) return tt("家庭共享存储暂不可用。", "Shared family storage is unavailable.");
  if (!error) return tt("成员尚未切换到家庭共享存储。", "The member has not switched to shared storage.");
  return tt("暂未确认成员是否已使用家庭共享存储。", "The member's shared storage status is unconfirmed.");
}
function showFamilyJoinResult(result, self, successMessage) {
  if (result.status !== "added") {
    ElMessage.warning(tt("尚未确认入组结果，请刷新家庭状态。", "Family membership is unconfirmed. Refresh family status."));
    return;
  }
  const error = result.targetStorageError?.trim();
  if (result.targetStorageJoined !== false && !error) {
    storageNotice.value = null;
    ElMessage.success(successMessage);
    return;
  }
  const skipped = !error && !(self ? joinOrganizerAutoStorage.value : addAutoJoinStorage.value);
  storageNotice.value = {
    self, skipped, targetId: self ? props.accountId : result.targetAccountId ?? addTargetId.value,
    title: skipped ? successMessage : tt("部分成功：已加入家庭组，共享存储待确认", "Joined the family, but shared storage is unconfirmed"),
    reason: skipped ? tt("本次未选择立即切换到共享存储。", "Switching to shared storage was not selected.") : storageFailureReason(error),
  };
}
function syncMemberChallengeRefs(res, refs) {
  if (!res) return;
  if (res.challengeId) refs.challengeId.value = res.challengeId;
  if (refs.targetEmail && res.targetEmail) refs.targetEmail.value = res.targetEmail;
  if (Array.isArray(res.trustedPhones)) refs.phones.value = res.trustedPhones;
  refs.owner.value = res.verificationOwner || ""; refs.localEligible.value = Boolean(res.localCodeEligible); refs.devCount.value = Number(res.trustedDeviceCount || 0);
  refs.devNames.value = Array.isArray(res.trustedDeviceNames) ? res.trustedDeviceNames : []; refs.noDevices.value = Boolean(res.noTrustedDevices); refs.reqAfter.value = res.requestAfter || null;
  if (res.method === "sms" || (refs.noDevices.value && refs.phones.value.length > 0)) refs.method.value = "sms";
  else if (res.method === "trusted_device" || !refs.noDevices.value) refs.method.value = "trusted_device";
  if (res.selectedPhoneId) refs.phoneId.value = res.selectedPhoneId;
  else if (refs.phones.value.length === 1) refs.phoneId.value = refs.phones.value[0]?.id ?? null;
  else if (!refs.phones.value.some((p) => p.id === refs.phoneId.value)) refs.phoneId.value = null;
}
const addRefs = { challengeId: addChallengeId, targetEmail: addChallengeTargetEmail, phones: addTrustedPhones, owner: addVerificationOwner, localEligible: addLocalCodeEligible, devCount: addTrustedDeviceCount, devNames: addTrustedDeviceNames, noDevices: addNoTrustedDevices, reqAfter: addRequestAfter, method: addVerifyMethod, phoneId: addSelectedPhoneId };
const joinRefs = { challengeId: joinOrganizerChallengeId, targetEmail: null, phones: joinTrustedPhones, owner: joinVerificationOwner, localEligible: joinLocalCodeEligible, devCount: joinTrustedDeviceCount, devNames: joinTrustedDeviceNames, noDevices: joinNoTrustedDevices, reqAfter: joinRequestAfter, method: joinVerifyMethod, phoneId: joinSelectedPhoneId };
async function submitAddMember() {
  if (isLocked.value || addMemberLoading.value) return;
  if (!addTargetId.value) { addMemberError.value = new Error(tt("请选择待加入的子号", "Select an account to add")); return; }
  const valid = createGuard(); addMemberLoading.value = true; addMemberError.value = null; deferFamilyPublish = true;
  const pwd = addTargetPassword.value; addTargetPassword.value = "";
  try {
    const res = await addAccountFamilyMember(props.accountId, { target_account_id: addTargetId.value, target_password: pwd, auto_join_storage: addAutoJoinStorage.value, use_local_device_code: true, ...(!pwd ? { use_saved_credentials: true } : {}) }, props.csrfToken);
    if (!valid()) return;
    if (res.status === "two_factor_required") { addChallengeTargetEmail.value = res.targetEmail || `#${addTargetId.value}`; syncMemberChallengeRefs(res, addRefs); addMemberStep.value = "verify"; return; }
    if (res.organizerFamily) applyFamilyUpdate(res.organizerFamily);
    addMemberVisible.value = false;
    showFamilyJoinResult(res, false, tt("成员已加入家庭组", "Member added to family group"));
  } catch (err) { if (valid()) addMemberError.value = wrapAuthErr(err, { action: "family_add", method: addVerifyMethod.value, localCodeEligible: addLocalCodeEligible.value, hasPhones: addTrustedPhones.value.length > 0 }); }
  finally { addTargetPassword.value = ""; if (valid()) { addMemberLoading.value = false; deferFamilyPublish = false; flushFamilyPublish(); } }
}
async function submitAddMemberVerify() {
  if (isLocked.value || addMemberLoading.value) return;
  const code = addVerifyCode.value.trim();
  if (!/^\d{6}$/.test(code)) { addMemberError.value = new Error(tt("请输入 6 位数字验证码", "Enter a 6-digit verification code")); return; }
  const valid = createGuard(); addMemberLoading.value = true; addMemberError.value = null; addVerifyCode.value = ""; deferFamilyPublish = true;
  try {
    const res = await verifyAddAccountFamilyMember(props.accountId, { challenge_id: addChallengeId.value, code, method: addVerifyMethod.value, ...(addVerifyMethod.value === "sms" && addSelectedPhoneId.value ? { phone_id: addSelectedPhoneId.value } : {}) }, props.csrfToken);
    if (!valid()) return;
    if (res?.status === "two_factor_required" && res?.challengeId) { syncMemberChallengeRefs(res, addRefs); addMemberStep.value = "verify"; ElMessage.info(tt("需要完成 Apple 账号隐私协议与条款验证，请输入新的 6 位验证码", "Apple terms and privacy verification required; enter the new 6-digit code")); return; }
    if (res.organizerFamily) applyFamilyUpdate(res.organizerFamily);
    addMemberVisible.value = false;
    showFamilyJoinResult(res, false, tt("验证通过，成员已加入家庭组", "Member verified and added to family"));
  } catch (err) { if (valid()) addMemberError.value = wrapAuthErr(err, { action: "verify", method: addVerifyMethod.value, localCodeEligible: addLocalCodeEligible.value, hasPhones: addTrustedPhones.value.length > 0 }); }
  finally { if (valid()) { addMemberLoading.value = false; deferFamilyPublish = false; flushFamilyPublish(); } }
}
function resetJoinOrganizerState() {
  joinOrganizerSeq += 1;
  joinOrganizerStep.value = "select"; joinOrganizerLoading.value = false; joinLocalCodeLoading.value = false;
  organizerListLoading.value = false; organizerOptions.value = []; joinOrganizerError.value = null;
  selectedOrganizerId.value = null; joinChallengeOrganizerId.value = null; joinOrganizerPassword.value = "";
  joinOrganizerAutoStorage.value = true; joinOrganizerChallengeId.value = ""; joinOrganizerCode.value = "";
  joinVerifyMethod.value = "trusted_device"; joinVerificationOwner.value = ""; joinLocalCodeEligible.value = false;
  joinTrustedDeviceCount.value = 0; joinTrustedDeviceNames.value = []; joinNoTrustedDevices.value = false;
  joinTrustedPhones.value = []; joinSelectedPhoneId.value = null; joinRequestAfter.value = null;
}
async function openJoinOrganizerDialog() {
  if (isLocked.value || actionsBlocked.value) return;
  resetJoinOrganizerState();
  joinOrganizerVisible.value = true;
  const dialogSeq = joinOrganizerSeq;
  const valid = createGuard();
  const isCurrent = () => valid() && dialogSeq === joinOrganizerSeq && joinOrganizerVisible.value;
  organizerListLoading.value = true;
  try {
    const pageLimit = 200;
    const collected = [];
    let offset = 0;
    for (let pageIndex = 0; pageIndex < 50; pageIndex += 1) {
      const res = await listFamilyOverview({ limit: pageLimit, offset });
      if (!isCurrent()) return;
      const batch = Array.isArray(res?.items) ? res.items : [];
      collected.push(...batch);
      const total = Number(res?.total) || 0;
      offset += batch.length;
      if ((!res?.hasMore && (batch.length < pageLimit || (total > 0 && offset >= total))) || batch.length === 0) break;
    }
    const { options, preferredAccountId } = typeof famHelpers !== "undefined" && famHelpers.buildJoinOrganizerSelection ? famHelpers.buildJoinOrganizerSelection(collected, props.accountId) : (() => { const list = collected.filter((item) => String(item.accountId) !== String(props.accountId) && item.enabled && item.nativeStatus === "authenticated" && Boolean(item.snapshot?.organizer || item.membershipStatus === "organizer")); const pref = list.find((item) => item.snapshot?.storageParticipating) || list[0]; return { options: list, preferredAccountId: pref ? pref.accountId : null }; })();
    organizerOptions.value = options;
    if (preferredAccountId && !selectedOrganizerId.value) selectedOrganizerId.value = preferredAccountId;
  } catch (err) {
    if (isCurrent()) joinOrganizerError.value = err;
  } finally {
    if (isCurrent()) organizerListLoading.value = false;
  }
}
async function submitJoinOrganizer() {
  if (isLocked.value || joinOrganizerLoading.value) return;
  const targetOrganizerId = selectedOrganizerId.value;
  if (!targetOrganizerId) {
    joinOrganizerError.value = new Error(tt("请选择目标主号", "Select an organizer account"));
    return;
  }
  const dialogSeq = joinOrganizerSeq;
  const valid = createGuard();
  const isCurrent = () => valid() && dialogSeq === joinOrganizerSeq && joinOrganizerVisible.value;
  joinOrganizerLoading.value = true; joinOrganizerError.value = null; deferFamilyPublish = true;
  const pwd = joinOrganizerPassword.value;
  joinOrganizerPassword.value = "";
  try {
    const res = await joinOrganizerFamily(props.accountId, { organizer_account_id: targetOrganizerId, target_password: pwd, auto_join_storage: joinOrganizerAutoStorage.value, use_saved_credentials: !pwd, use_local_device_code: true }, props.csrfToken);
    if (!isCurrent()) return;
    if (res.status === "two_factor_required") {
      joinChallengeOrganizerId.value = targetOrganizerId;
      syncMemberChallengeRefs(res, joinRefs);
      joinOrganizerStep.value = "verify";
      return;
    }
    joinOrganizerVisible.value = false;
    showFamilyJoinResult(res, true, tt("已加入家庭组", "Joined family group"));
    await loadLocalState();
  } catch (err) {
    if (isCurrent()) joinOrganizerError.value = wrapAuthErr(err, { action: "family_add", method: joinVerifyMethod.value, localCodeEligible: joinLocalCodeEligible.value, hasPhones: joinTrustedPhones.value.length > 0 });
  } finally {
    joinOrganizerPassword.value = "";
    if (valid() && dialogSeq === joinOrganizerSeq) { joinOrganizerLoading.value = false; deferFamilyPublish = false; flushFamilyPublish(); }
  }
}
async function fillSelfJoinDeviceCode() {
  if (isLocked.value || joinLocalCodeLoading.value || joinOrganizerLoading.value) return;
  const dialogSeq = joinOrganizerSeq;
  const valid = createGuard();
  const isCurrent = () => valid() && dialogSeq === joinOrganizerSeq && joinOrganizerVisible.value;
  joinLocalCodeLoading.value = true; joinOrganizerError.value = null;
  try {
    const res = await generateAccountDeviceCode(props.accountId, props.csrfToken);
    if (!isCurrent()) return;
    if (res?.code) {
      joinVerifyMethod.value = "trusted_device";
      joinOrganizerCode.value = res.code;
      ElMessage.success(tt("已填入本机 6 位验证码", "Filled local 6-digit code"));
    }
  } catch (err) {
    if (isCurrent()) joinOrganizerError.value = err;
  } finally {
    if (valid() && dialogSeq === joinOrganizerSeq) joinLocalCodeLoading.value = false;
  }
}
async function submitJoinOrganizerVerify() {
  if (isLocked.value || joinOrganizerLoading.value) return;
  const targetOrganizerId = joinChallengeOrganizerId.value;
  if (!targetOrganizerId || !joinOrganizerChallengeId.value) {
    joinOrganizerError.value = new Error(tt("验证会话已失效，请重试", "Verification session expired; please retry"));
    return;
  }
  const code = joinOrganizerCode.value.trim();
  if (!/^\d{6}$/.test(code)) {
    joinOrganizerError.value = new Error(tt("请输入 6 位数字验证码", "Enter a 6-digit verification code"));
    return;
  }
  const dialogSeq = joinOrganizerSeq;
  const valid = createGuard();
  const isCurrent = () => valid() && dialogSeq === joinOrganizerSeq && joinOrganizerVisible.value;
  joinOrganizerLoading.value = true; joinOrganizerError.value = null; joinOrganizerCode.value = ""; deferFamilyPublish = true;
  try {
    const res = await verifyAddAccountFamilyMember(targetOrganizerId, { challenge_id: joinOrganizerChallengeId.value, code, method: joinVerifyMethod.value, ...(joinVerifyMethod.value === "sms" && joinSelectedPhoneId.value ? { phone_id: joinSelectedPhoneId.value } : {}) }, props.csrfToken);
    if (!isCurrent()) return;
    if (res?.status === "two_factor_required" && res?.challengeId) {
      syncMemberChallengeRefs(res, joinRefs);
      joinOrganizerStep.value = "verify";
      ElMessage.info(tt("需要完成 Apple 账号隐私协议与条款验证，请输入新的 6 位验证码", "Apple terms and privacy verification required; enter the new 6-digit code"));
      return;
    }
    joinOrganizerVisible.value = false;
    showFamilyJoinResult(res, true, tt("验证通过，已加入主号家庭组", "Verified and joined family group"));
    await loadLocalState();
  } catch (err) {
    if (isCurrent()) joinOrganizerError.value = wrapAuthErr(err, { action: "verify", method: joinVerifyMethod.value, localCodeEligible: joinLocalCodeEligible.value, hasPhones: joinTrustedPhones.value.length > 0 });
  } finally {
    if (valid() && dialogSeq === joinOrganizerSeq) { joinOrganizerLoading.value = false; deferFamilyPublish = false; flushFamilyPublish(); }
  }
}
function openRemoveMemberDialog() {
  removeMemberAppleId.value = ""; removeMemberKey.value = ""; removeTargetAccountId.value = null;
  removeMemberLabel.value = ""; removeError.value = null; removeDialogVisible.value = true;
}
function promptRemoveSpecificMember(memberOrEmail) {
  removeError.value = null;
  if (memberOrEmail && typeof memberOrEmail === "object") {
    const key = String(memberOrEmail.memberKey || "").trim();
    const localId = Number(memberOrEmail.localAccountId) > 0 ? Number(memberOrEmail.localAccountId) : null;
    const rawEmail = String(memberOrEmail.appleId || "").trim();
    removeMemberKey.value = key; removeTargetAccountId.value = localId; removeMemberLabel.value = rawEmail || memberOrEmail.displayName || (localId ? `#${localId}` : tt("该成员", "Member"));
    removeMemberAppleId.value = !key && !localId && !rawEmail.includes("*") ? rawEmail : "";
  } else {
    removeMemberKey.value = ""; removeTargetAccountId.value = null; removeMemberLabel.value = "";
    removeMemberAppleId.value = String(memberOrEmail || "").trim();
  }
  removeDialogVisible.value = true;
}
async function submitRemoveMember() {
  if (removeLoading.value) return;
  const key = removeMemberKey.value.trim();
  const targetId = Number(removeTargetAccountId.value) > 0 ? Number(removeTargetAccountId.value) : 0;
  const targetEmail = removeMemberAppleId.value.trim();
  if (!key && !targetId && !targetEmail) {
    removeError.value = new Error(tt("请输入待移出成员的 Apple ID", "Enter member Apple ID"));
    return;
  }
  const payload = {};
  if (key) payload.member_key = key;
  else if (targetEmail) payload.member_apple_id = targetEmail;
  if (targetId > 0) payload.target_account_id = targetId;
  const valid = createGuard();
  removeLoading.value = true; removeError.value = null; deferFamilyPublish = true;
  try {
    const result = await removeAccountFamilyMember(props.accountId, payload, props.csrfToken);
    if (!valid()) return;
    applyFamilyUpdate(result);
    plusRefreshSeq.value += 1;
    void loadInvitationsSafe(valid);
    removeDialogVisible.value = false;
    ElMessage.success(tt("成员已移出家庭组", "Member removed from family"));
  } catch (err) {
    if (valid()) removeError.value = err;
  } finally {
    if (valid()) { removeLoading.value = false; deferFamilyPublish = false; flushFamilyPublish(); }
  }
}
const loginDialogCtx = {
  dialogVisible, dialogStep, dialogLoginMode, dialogLoading, codeRequestLoading, dialogError, nativeAuth,
  password, useSavedPasswordOnNativeLogin, useLocalCodeOnNativeLogin, challengeId, verificationCode,
  verificationMethod, verificationOwner, localCodeEligible, trustedDeviceCount, trustedDeviceNames,
  noTrustedDevices, phoneDiscoveryDegraded, selectedPhoneId, trustedPhones, requestAfter,
  closeDialog, cancelDialog, clearAuthSecrets, submitNativeLogin, requestNativeVerificationCode, submitNativeVerification,
};
const manageDialogsCtx = {
  candidates, candidatesLoading, candidateLiveCheck, organizerFamilyFull, addMemberVisible, addMemberStep, addMemberLoading,
  addMemberError, addTargetId, addTargetPassword, addAutoJoinStorage, addChallengeId, addChallengeTargetEmail,
  addVerifyCode, addVerifyMethod, addVerificationOwner, addLocalCodeEligible, addTrustedDeviceCount,
  addTrustedDeviceNames, addNoTrustedDevices, addTrustedPhones, addSelectedPhoneId, addRequestAfter,
  onSelectCandidate, resetAddMemberState, submitAddMember, submitAddMemberVerify,
  syncAddChallenge: (res) => syncMemberChallengeRefs(res, addRefs),
  inviteDialogVisible, acceptDialogVisible, removeDialogVisible, removeLoading, removeError,
  removeMemberAppleId, removeMemberKey, removeTargetAccountId, removeMemberLabel, submitRemoveMember,
  joinOrganizerVisible, joinOrganizerStep, joinOrganizerLoading, joinLocalCodeLoading, joinOrganizerError,
  organizerOptions, organizerListLoading, selectedOrganizerId, joinOrganizerPassword, joinOrganizerAutoStorage,
  joinOrganizerChallengeId, joinOrganizerCode, joinVerifyMethod, joinVerificationOwner, joinLocalCodeEligible,
  joinTrustedDeviceCount, joinTrustedDeviceNames, joinNoTrustedDevices, joinTrustedPhones, joinSelectedPhoneId,
  joinRequestAfter, resetJoinOrganizerState, submitJoinOrganizer, submitJoinOrganizerVerify, fillSelfJoinDeviceCode,
  syncJoinChallenge: (res) => syncMemberChallengeRefs(res, joinRefs),
};
watch(() => props.accountId, () => {
  generation++;
  storageNotice.value = null;
  ++loadSeq;
  clearAuthSecrets();
  resetAddMemberState();
  resetJoinOrganizerState();
  pendingRequestedAction.value = null; dialogVisible.value = false; dialogLoginMode.value = "login";
  dialogForceReauth.value = false; dialogStep.value = "login"; dialogLoading.value = false;
  codeRequestLoading.value = false; refreshLoading.value = false; logoutLoading.value = false;
  warmupActionLoading.value = false; familyObserveLoading.value = false;
  mutationLoading.value = ""; panelError.value = null; dialogError.value = null;
  addMemberLoading.value = false; joinOrganizerLoading.value = false; removeLoading.value = false; candidatesLoading.value = false;
  addMemberVisible.value = false; inviteDialogVisible.value = false; acceptDialogVisible.value = false; removeDialogVisible.value = false; joinOrganizerVisible.value = false;
  deferFamilyPublish = false; pendingFamilyPublish = false;
  nativeAuth.value = null; familyState.value = null; invitations.value = []; plusRefreshSeq.value = 0;
  void loadLocalState();
}, { immediate: true });
watch(() => props.accountRole, (next, prev) => { if (prev !== undefined && next !== prev && !internalBusy.value && !initialLoading.value) void loadLocalState(); });
watch(() => [props.panelVisible, activeTab.value], ([visible, tab], [prevVisible, prevTab] = []) => {
  if (!visible || internalBusy.value || initialLoading.value) return;
  if ((visible && !prevVisible) || (tab === "family" && prevTab && prevTab !== "family")) void loadLocalState();
});
onActivated(() => { if (props.panelVisible && !internalBusy.value && !initialLoading.value) void loadLocalState(); });
onBeforeUnmount(() => { alive = false; generation++; clearAuthSecrets(); resetAddMemberState(); emit("busy", false); });
defineExpose({ openLoginDialog, loadLocalState });
</script>

<style scoped>
.apple-family-panel { display: flex; flex-direction: column; gap: 12px; min-width: 0; }
.apple-family-panel.lg-crystal-panel { padding: 16px; border-radius: 18px; }
.apple-family-panel__strip { display: flex; flex-wrap: wrap; align-items: center; justify-content: space-between; gap: 10px; }
.apple-family-panel__status-group, .apple-family-panel__actions, .apple-family-panel__member-info, .apple-family-panel__member-actions { display: flex; flex-wrap: wrap; align-items: center; gap: 8px; }
.apple-family-panel__actions :deep(.el-button + .el-button) { margin-left: 0; }
.apple-family-panel__risk-notices { display: grid; gap: 8px; margin-bottom: 10px; }
.apple-family-panel__notice-body { display: flex; align-items: center; justify-content: space-between; flex-wrap: wrap; gap: 8px 12px; }
.apple-family-panel__snapshot, .apple-family-panel__empty { margin-top: 8px; padding: 12px 14px; border-radius: 14px; }
.apple-family-panel__snapshot { display: flex; flex-direction: column; gap: 8px; }
.apple-family-panel__snapshot--member { padding: 10px 14px; }
.apple-family-panel__summary-bar { display: flex; flex-wrap: wrap; align-items: center; gap: 6px 14px; font-size: 12.5px; color: var(--text-secondary); }
.apple-family-panel__member-list { display: flex; flex-direction: column; gap: 5px; min-width: 0; }
.apple-family-panel__member-row--compact { display: flex; align-items: center; justify-content: space-between; gap: 8px 12px; padding: 7px 12px; border-radius: 10px; min-width: 0; }
.apple-family-panel__compact-email { flex: 1 1 auto; min-width: 0; overflow: hidden; text-overflow: ellipsis; white-space: nowrap; font-size: 13px; font-weight: 500; color: var(--text); }
.apple-family-panel__compact-meta { display: inline-flex; align-items: center; gap: 8px; flex: 0 0 auto; }
.apple-family-panel__compact-remain { font-size: 12px; font-variant-numeric: tabular-nums; color: var(--text-secondary); white-space: nowrap; }
.apple-family-panel__empty { border-style: dashed; }
.apple-family-panel__skeleton { padding: 16px; }
@media (max-width: 640px) {
  .apple-family-panel__member-row--compact { flex-wrap: wrap; padding: 8px 10px; gap: 6px 8px; }
  .apple-family-panel__compact-email { flex: 1 1 100%; white-space: normal; overflow-wrap: anywhere; text-overflow: clip; }
  .apple-family-panel__compact-meta { width: 100%; flex-wrap: wrap; justify-content: flex-start; gap: 6px 10px; }
}
.apple-family-panel--flat :deep(.el-tabs__header) { display: none; }
.apple-family-panel--flat :deep(.el-tabs__content) { padding-top: 0; }
</style>
