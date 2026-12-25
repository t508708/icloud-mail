<template>
  <section class="page-stack challenges-inbox-view">
    <div class="challenges-inbox-view__toolbar list-sticky-toolbar lg-crystal-bar lg-conic-rim">
      <div class="challenges-inbox-view__filters">
        <el-radio-group v-model="statusFilter" :aria-label="t('challengesSec.filterStatusAria')" @change="() => load()">
          <el-radio-button value="pending">{{ t("challengesSec.statusPending") }}</el-radio-button>
          <el-radio-button value="all">{{ t("challengesSec.statusAll") }}</el-radio-button>
        </el-radio-group>
        <el-select v-model="purposeFilter" :placeholder="t('challengesSec.allPurposes')" clearable style="width: 190px" @change="() => load()">
          <el-option :label="t('challengesSec.purposeDeviceOnboard')" value="device_onboard" />
          <el-option :label="t('challengesSec.purposeNativeLogin')" value="native_login" />
          <el-option :label="t('challengesSec.purposeAccountWeb')" value="account_web" />
          <el-option :label="t('challengesSec.purposeIcloudWeb')" value="icloud_web" />
          <el-option :label="t('challengesSec.purposeStoreLogin')" value="store_login" />
          <el-option :label="t('challengesSec.purposeApsApproval')" value="aps_approval" />
          <el-option :label="t('challengesSec.purposeCirclePairing')" value="circle_pairing" />
        </el-select>
        <el-tag v-if="accountIdFilter" closable effect="plain" type="info" @close="clearAccountFilter">
          {{ t("challengesSec.accountTag", { id: accountIdFilter }) }}
        </el-tag>
      </div>
      <el-button :loading="loading" @click="() => load()">{{ t("challengesSec.refreshBtn") }}</el-button>
    </div>

    <RequestAlert v-if="error" :error="localizedError(error)" closable @close="error = null" />

    <el-alert class="lg-crystal-bar lg-conic-rim" type="info" :closable="false" show-icon :title="t('challengesSec.ownerBannerShort')" />

    <div v-if="(loading || !hasLoadedOnce) && items.length === 0 && !error" class="lg-crystal-panel lg-conic-rim loading-panel">
      <el-skeleton :rows="3" animated role="status" :aria-label="t('challengesSec.loadingAria')" />
    </div>

    <ChallengesEmptyOverview
      v-else-if="!loading && items.length === 0"
      :status-filter="statusFilter"
      :recent-history-total="recentHistoryTotal"
      :recent-history-items="recentHistoryItems"
      :is-narrow-viewport="isNarrowViewport"
      :strip-claim-token="stripClaimToken"
      :purpose-label="purposeLabel"
      :status-tag="statusTag"
      :status-label="statusLabel"
      :format-summary="formatSummary"
      @switch-all="switchToAllHistory"
    />

    <div v-else class="lg-crystal-panel lg-conic-rim pool-table-viewport">
      <el-alert
        v-if="totalCount > items.length"
        type="warning"
        :closable="false"
        show-icon
        style="margin-bottom: 10px"
        :title="tt(`共 ${formatNumber(totalCount)} 条记录，当前第 ${currentPage} 页展示 ${formatNumber(items.length)} 条，请翻页查看其余项。`, `Showing ${formatNumber(items.length)} of ${formatNumber(totalCount)} challenges (page ${currentPage}). Use pagination to view remaining items.`)"
      />
      <p v-if="isNarrowViewport && items.length > 0" class="pool-swipe-hint">{{ tt("↔ 左右滑动可查看全部列", "↔ Swipe horizontally for all columns") }}</p>
      <el-table v-loading="loading" :data="items" :row-class-name="challengeRowClassName" stripe border style="width: 100%">
        <el-table-column :label="t('challengesSec.colAccount')" :width="isNarrowViewport ? 172 : undefined" :min-width="isNarrowViewport ? 172 : 196" :fixed="isNarrowViewport ? 'left' : false">
          <template #header>
            <SortableColumnHeader :label="t('challengesSec.colAccount')" sort-key="account_email" :active-sort="sortBy" :active-order="sortOrder" @sort-change="handleSortChange" />
          </template>
          <template #default="{ row }">
            <div class="challenges-account-cell">
              <strong class="challenges-account-cell__name">{{ stripClaimToken(row.accountName, row) || t("challengesSec.accountTag", { id: row.accountId }) }}</strong>
              <div class="field-help challenges-account-cell__email">{{ stripClaimToken(row.appleLoginId, row) || "-" }}</div>
            </div>
          </template>
        </el-table-column>
        <el-table-column :label="t('challengesSec.colPurpose')" width="150">
          <template #default="{ row }"><el-tag size="small" effect="plain" disable-transitions>{{ purposeLabel(row.purpose) }}</el-tag></template>
        </el-table-column>
        <el-table-column :label="t('challengesSec.colStatus')" width="114">
          <template #header>
            <SortableColumnHeader :label="t('challengesSec.colStatus')" sort-key="status" :active-sort="sortBy" :active-order="sortOrder" @sort-change="handleSortChange" />
          </template>
          <template #default="{ row }">
            <CompletionBadge v-if="isCompletedStatus(row.status)" :timestamp="row.resolvedAt || row.updatedAt" :fallback-zh="statusLabel(row.status)" :fallback-en="statusLabel(row.status)" :just-completed="challengeShimmer.isShining(row.challengeId)" />
            <el-tag v-else :type="statusTag(row.status)" size="small" disable-transitions>{{ statusLabel(row.status) }}</el-tag>
          </template>
        </el-table-column>
        <el-table-column :label="t('challengesSec.colClaimedBy')" width="124">
          <template #default="{ row }"><span class="challenges-handler-tag">{{ formatClaimedDisplay(row) }}</span></template>
        </el-table-column>
        <el-table-column :label="t('challengesSec.colSummary')" min-width="220">
          <template #default="{ row }"><span class="field-help">{{ formatSummary(row) }}</span></template>
        </el-table-column>
        <el-table-column :label="t('challengesSec.colCreatedAt')" width="168">
          <template #header>
            <SortableColumnHeader :label="t('challengesSec.colCreatedAt')" sort-key="created_at" :active-sort="sortBy" :active-order="sortOrder" @sort-change="handleSortChange" />
          </template>
          <template #default="{ row }">{{ row.createdAt ? formatTime(row.createdAt, { seconds: true }) : "-" }}</template>
        </el-table-column>
        <el-table-column :label="t('challengesSec.colExpiresAt')" width="168">
          <template #header>
            <SortableColumnHeader :label="t('challengesSec.colExpiresAt')" sort-key="expires_at" :active-sort="sortBy" :active-order="sortOrder" @sort-change="handleSortChange" />
          </template>
          <template #default="{ row }">{{ row.expiresAt ? formatTime(row.expiresAt, { seconds: true }) : "-" }}</template>
        </el-table-column>
        <el-table-column :label="t('challengesSec.colActions')" :width="isNarrowViewport ? 210 : 250" :fixed="isNarrowViewport ? false : 'right'">
          <template #default="{ row }">
            <div v-if="row.status === 'pending'" class="list-row-actions list-row-actions--start">
              <template v-if="row.purpose === 'aps_approval' || row.purpose === 'circle_pairing'">
                <el-button type="success" size="small" :loading="busyId === row.challengeId" @click="handleApprove(row)">{{ t("challengesSec.approveBtn") }}</el-button>
                <el-button type="danger" plain size="small" :loading="busyId === row.challengeId" @click="handleDeny(row)">{{ t("challengesSec.denyBtn") }}</el-button>
              </template>
              <template v-else>
                <el-button v-if="row.canUseLocalCode" type="primary" size="small" :loading="busyId === row.challengeId" @click="handleSubmitLocalCode(row)">
                  {{ tt("用本机设备自动提交", t("challengesSec.autoSubmitLocalBtn")) }}
                </el-button>
                <el-button size="small" plain :disabled="busyId === row.challengeId" @click="openManualSubmit(row)">{{ t("challengesSec.manualCodeBtn") }}</el-button>
              </template>
            </div>
            <span v-else class="field-help">{{ t("challengesSec.endedText") }}</span>
          </template>
        </el-table-column>
      </el-table>
      <div v-if="totalCount > pageSize" class="pagination-row" style="margin-top: 12px; display: flex; justify-content: flex-end">
        <el-pagination
          v-model:current-page="currentPage"
          :page-size="pageSize"
          :total="totalCount"
          layout="total, prev, pager, next"
          background
          @current-change="() => load()"
        />
      </div>
    </div>

    <el-dialog append-to-body v-model="manualDialogVisible" :title="t('challengesSec.manualDialogTitle')" width="min(500px, calc(100vw - 28px))" destroy-on-close>
      <RequestAlert v-if="manualError" :error="localizedError(manualError)" closable @close="manualError = null" />
      <el-alert v-if="manualOwnerBanner" :title="manualOwnerBanner.title" :description="manualOwnerBanner.description" :type="manualOwnerBanner.type" :closable="false" show-icon style="margin-bottom: 10px" />
      <el-form label-position="top" @submit.prevent="submitManual">
        <el-form-item :label="t('challengesSec.manualMethodLabel')">
          <el-radio-group v-model="manualMethod">
            <el-radio-button v-if="!manualNoTrustedDevices" value="trusted_device">
              {{ manualLocalCodeEligible ? t("challengesSec.manualMethodLocalOrDevice") : t("challengesSec.manualMethodAppleDevice") }}
            </el-radio-button>
            <el-radio-button v-if="manualTrustedPhones.length > 0" value="sms">{{ t("challengesSec.manualMethodSms") }}</el-radio-button>
          </el-radio-group>
        </el-form-item>
        <el-form-item v-if="manualMethod === 'trusted_device' && !manualNoTrustedDevices" :label="t('challengesSec.manualTargetDeviceLabel')">
          <div style="display: flex; flex-wrap: wrap; align-items: center; gap: 6px">
            <el-tag v-if="manualLocalCodeEligible" size="small" type="success" effect="light">{{ t("challengesSec.manualLocalDeviceTag") }}</el-tag>
            <el-tag v-for="(devName, idx) in manualTrustedDeviceNames" :key="`${devName}-${idx}`" size="small" type="info" effect="plain">{{ devName }}</el-tag>
            <span v-if="!manualLocalCodeEligible && manualTrustedDeviceNames.length === 0" class="field-help" style="margin: 0">
              {{ manualTrustedDeviceCount > 0 ? t("challengesSec.manualDeviceCountHint", { n: formatNumber(manualTrustedDeviceCount) }) : t("challengesSec.manualBroadcastHint") }}
            </span>
          </div>
        </el-form-item>
        <el-form-item v-if="manualMethod === 'sms' && manualTrustedPhones.length > 0" :label="t('challengesSec.manualPhoneLabel')">
          <el-select v-model="manualPhoneId" style="width: 100%" :placeholder="t('challengesSec.manualPhonePlaceholder')">
            <el-option v-for="phone in manualTrustedPhones" :key="phone.id" :label="phone.label || phone.number || t('challengesSec.manualPhoneFallback', { id: phone.id })" :value="phone.id" />
          </el-select>
        </el-form-item>
        <div style="display: flex; align-items: center; gap: 8px; flex-wrap: wrap; margin-bottom: 10px">
          <el-button v-if="manualMethod === 'trusted_device' && manualLocalCodeEligible && activeChallenge?.accountId" size="small" type="success" plain :loading="manualLocalCodeLoading" :disabled="manualCodeReqLoading" @click="fillManualLocalCode">
            {{ t("challengesSec.manualFillLocalBtn") }}
          </el-button>
          <el-button size="small" plain :loading="manualCodeReqLoading" :disabled="!activeChallenge || (manualMethod === 'sms' && !manualPhoneId)" @click="requestManualChallengeCode">
            {{ manualMethod === "sms" ? t("challengesSec.manualSendSmsBtn") : t("challengesSec.manualReqDeviceCodeBtn") }}
          </el-button>
          <span v-if="manualRequestAfter" class="field-help" style="margin: 0">{{ t("challengesSec.manualResendAfter", { time: formatTime(manualRequestAfter, { seconds: true }) }) }}</span>
        </div>
        <el-form-item :label="t('challengesSec.codePlaceholder')" required>
          <el-input v-model="manualCode" maxlength="6" inputmode="numeric" placeholder="000000" />
        </el-form-item>
      </el-form>
      <template #footer>
        <el-button @click="manualDialogVisible = false">{{ t("common.cancel") }}</el-button>
        <el-button type="primary" :loading="manualSubmitting || busyId === activeChallenge?.challengeId" :disabled="manualSubmitting || manualCodeReqLoading" @click="submitManual">{{ t("challengesSec.submitCodeBtn") }}</el-button>
      </template>
    </el-dialog>

    <el-dialog append-to-body v-model="pairingDialogVisible" :title="pairingDialogKind === 'aps' ? t('challengesSec.pairingTitleAps') : t('challengesSec.pairingTitleCircle')" width="min(420px, calc(100vw - 28px))" destroy-on-close @closed="clearPairingCode">
      <div style="text-align: center; padding: 10px 0">
        <div style="font-size: 32px; letter-spacing: 6px; font-weight: 700">{{ pairingCodeDisplay }}</div>
        <p class="field-help" style="margin-top: 8px">
          {{ pairingDialogKind === "aps" ? t("challengesSec.pairingHintAps", { sec: pairingRemainingSec }) : t("challengesSec.pairingHintCircle", { sec: pairingRemainingSec }) }}
        </p>
        <el-button v-if="pairingCodeDisplay" size="small" type="primary" plain style="margin-top: 8px" @click="copyDialogCode">{{ t("challengesSec.copySixCodeBtn") }}</el-button>
      </div>
    </el-dialog>
  </section>
</template>

<script setup>
import { computed, onActivated, onBeforeUnmount, onDeactivated, onMounted, ref, shallowRef, watch } from "vue";
import { useRoute, useRouter } from "vue-router";
import { ElMessage } from "element-plus";
import RequestAlert from "../components/RequestAlert.vue";
import SortableColumnHeader from "../components/SortableColumnHeader.vue";
import ChallengesEmptyOverview from "../components/challenges/ChallengesEmptyOverview.vue";
import CompletionBadge from "../components/common/CompletionBadge.vue";
import { useI18n } from "../i18n/index.js";
import { useAuth } from "../stores/auth.js";
import { emitApprovalChanged, syncApprovalBadgeFromList, useApprovalViewAutoRefresh } from "../composables/useApprovalRealtimeSync.js";
import { isCompletedStatus, useCompletionShimmer } from "../utils/completionState.js";
import { formatNumber, formatTime } from "../utils/format.js";
import { copyText } from "../utils/clipboard.js";
import { CHALLENGES_SORT_KEYS, resolveSortQuery } from "../utils/listSort.js";
import { normalizeNativeAuthError, resolveTwoFactorOwnerBanner } from "../utils/twoFactorCopy.js";
import { approveAuthChallenge, denyAuthChallenge, generateAccountDeviceCode, listAuthChallenges, requestAuthChallengeCode, submitAuthChallenge } from "../api/admin.js";

defineOptions({ name: "ChallengesInboxView" });

const { t, tt, isEnglish } = useI18n();
const auth = useAuth();
const route = useRoute();
const router = useRouter();
const loading = ref(false);
const hasLoadedOnce = ref(false);
const error = ref(null);
const statusFilter = ref(route.query?.status === "all" ? "all" : "pending");
const purposeFilter = ref("");
const challengeShimmer = useCompletionShimmer();
const challengeRowClassName = ({ row }) => (isCompletedStatus(row?.status) ? "lg-completed-item" : "");
const accountIdFilter = ref(String(route.query?.account_id || "").trim());
const sortBy = ref("");
const sortOrder = ref("");
const items = shallowRef([]);
const totalCount = ref(0);
const currentPage = ref(1);
const pageSize = 100;
watch(items, (list) => challengeShimmer.observe((list || []).map((row) => ({ key: row.challengeId, completed: isCompletedStatus(row?.status) }))), { immediate: true });
const recentHistoryItems = shallowRef([]);
const recentHistoryTotal = ref(0);
const busyId = ref("");
const manualSubmitting = ref(false);
const isNarrowViewport = ref(typeof window !== "undefined" ? window.innerWidth <= 900 : false);

function syncViewportMode() { if (typeof window !== "undefined") isNarrowViewport.value = window.innerWidth <= 900; }
function switchToAllHistory() { statusFilter.value = "all"; void load(); }

const CLAIM_TOKEN_RE = /\bclaim_[A-Za-z0-9_-]{3,}\b/gi;
function isOpaqueClaimToken(value) {
  const str = String(value ?? "").trim();
  return Boolean(str) && (/^claim_[A-Za-z0-9_-]{3,}$/i.test(str) || (/^[A-Za-z0-9_-]{40,}$/.test(str) && !str.includes("@")));
}

function extractCleanOperatorName(row) {
  if (!row || typeof row !== "object") return "";
  const candidates = [row.claimedByUsername, row.claimed_by_username, row.operatorName, row.operator_name, row.handlerName, row.handler_name, row.claimedBy, row.claimed_by];
  for (const cand of candidates) {
    const clean = String(cand ?? "").trim();
    if (!clean || isOpaqueClaimToken(clean)) continue;
    const stripped = clean.replace(CLAIM_TOKEN_RE, "").trim();
    if (stripped && !isOpaqueClaimToken(stripped)) return stripped;
  }
  return "";
}

function stripClaimToken(value, row = null) {
  const str = String(value ?? "").trim();
  if (!str) return "";
  if (isOpaqueClaimToken(str)) {
    return extractCleanOperatorName(row) || t("challengesSec.claimedTag");
  }
  const replacement = extractCleanOperatorName(row) || t("challengesSec.claimedTag");
  return str.replace(CLAIM_TOKEN_RE, replacement);
}

function formatClaimedDisplay(row) {
  const operator = extractCleanOperatorName(row);
  if (operator) return operator;
  const rawClaim = String(row?.claimedBy ?? row?.claimed_by ?? row?.claimToken ?? row?.claim_token ?? "").trim();
  if (rawClaim || row?.claimedAt || row?.claimed_at) {
    return t("challengesSec.claimedTag");
  }
  return row?.status === "pending" ? t("challengesSec.unclaimedTag") : "-";
}

function clearAccountFilter() {
  accountIdFilter.value = "";
  const query = { ...route.query };
  delete query.account_id;
  void router.replace({ name: "approvals", query });
  void load();
}
watch(() => route.query?.account_id, (nextId) => {
  const normalized = String(nextId || "").trim();
  if (normalized !== accountIdFilter.value) { accountIdFilter.value = normalized; void load(); }
});

const manualDialogVisible = ref(false);
const activeChallenge = shallowRef(null);
const manualCode = ref("");
const manualMethod = ref("trusted_device");
const manualPhoneId = ref(null);
const manualTrustedPhones = shallowRef([]);
const manualVerificationOwner = ref("");
const manualLocalCodeEligible = ref(false);
const manualTrustedDeviceCount = ref(0);
const manualTrustedDeviceNames = shallowRef([]);
const manualNoTrustedDevices = ref(false);
const manualRequestAfter = ref(null);
const manualCodeReqLoading = ref(false);
const manualLocalCodeLoading = ref(false);

const pairingDialogVisible = ref(false);
const pairingDialogKind = ref("pairing");
const pairingCodeDisplay = ref("");
const pairingRemainingSec = ref(0);
let pairingExpiresAtMs = 0;
let pairingTimer = null;

const CHALLENGE_CODE_LABELS = {
  device: ["受信任设备", "Trusted Device"], devices: ["受信任设备", "Trusted Devices"], code: ["设备验证码", "Device Code"],
  web: ["网页验证", "Web Verification"], browser: ["浏览器会话", "Browser Session"], none: ["免交互续期", "Silent Renewal"],
  silent: ["静默续期", "Silent Renewal"], auto: ["自动验证码", "Automated Code"], trusted_device: ["受信任设备", "Trusted Device"],
  trusted_devices: ["受信任设备", "Trusted Devices"], local_device: ["本机受信任设备", "Local Trusted Device"], local_virtual_device: ["本机虚拟设备", "Local Virtual Device"],
  virtual_device: ["虚拟受信任设备", "Virtual Trusted Device"], auto_device: ["设备自动验证码", "Automated Device Code"], device_code: ["受信任设备验证码", "Trusted Device Code"],
  external_device: ["外部苹果设备", "External Apple Device"], apple_device: ["苹果受信任设备", "Apple Trusted Device"], sms: ["短信验证码", "SMS Code"],
  phone_sms: ["短信验证码", "SMS Code"], trusted_phone: ["受信任手机号", "Trusted Phone"], phone: ["手机验证", "Phone Verification"],
  voice: ["语音验证码", "Voice Call"], voice_call: ["语音验证码", "Voice Call"], phone_call: ["语音电话验证", "Voice Call"],
  totp: ["动态口令", "Authenticator Code"], app_totp: ["动态口令应用", "Authenticator App"], authenticator: ["动态口令", "Authenticator"],
  aps: ["设备推送审批", "Device Push"], apple_push: ["苹果设备推送", "Apple Device Push"], aps_push: ["设备推送审批", "Device Push"],
  aps_approval: ["推送登录审批", "Push Sign-In Approval"], push: ["设备推送", "Push Notification"], push_notification: ["设备推送通知", "Push Notification"],
  circle_pairing: ["跨设备安全圈配对", "Security Circle Pairing"], security_key: ["硬件安全密钥", "Security Key"], hardware_key: ["硬件安全密钥", "Hardware Security Key"],
  fido2: ["FIDO2 安全密钥", "FIDO2 Security Key"], webauthn: ["通行密钥验证", "WebAuthn Passkey"], passkey: ["通行密钥", "Passkey"],
  email: ["邮箱验证码", "Email Code"], recovery_key: ["恢复密钥", "Recovery Key"], manual: ["人工输入验证码", "Manual Verification Code"],
  manual_code: ["人工输入验证码", "Manual Verification Code"], cookie: ["网页会话续期", "Session Cookie"], token: ["安全令牌续期", "Security Token"],
  password: ["账号口令验证", "Account Password"], app_password: ["应用专用密码", "App-Specific Password"],
};

function humanizeSnakeToken(token) {
  const key = String(token ?? "").trim().toLowerCase().replace(/-/g, "_");
  if (!key) return "";
  if (CHALLENGE_CODE_LABELS[key]) {
    return tt(CHALLENGE_CODE_LABELS[key][0], CHALLENGE_CODE_LABELS[key][1]);
  }
  const words = key.split("_").filter(Boolean);
  if (isEnglish.value) {
    return words.map((w) => (w === "sms" || w === "aps" || w === "totp" || w === "id" ? w.toUpperCase() : `${w.charAt(0).toUpperCase()}${w.slice(1)}`)).join(" ");
  }
  const zhWordMap = {
    trusted: "受信任", device: "设备", devices: "设备", local: "本机", virtual: "虚拟", external: "外部",
    sms: "短信", voice: "语音", call: "通话", phone: "手机", code: "验证码", push: "推送",
    approval: "审批", pairing: "配对", security: "安全", key: "密钥", login: "登录", signin: "登录",
    refresh: "续期", verify: "验证", verification: "验证", auto: "自动", manual: "人工",
  };
  if (words.every((w) => zhWordMap[w])) return words.map((w) => zhWordMap[w]).join("");
  return words.map((w) => zhWordMap[w] || `${w.charAt(0).toUpperCase()}${w.slice(1)}`).join(" ");
}

function formatChallengeMethod(rawMethod, row = null) {
  const cleaned = stripClaimToken(rawMethod, row);
  if (!cleaned) return "";
  const parts = cleaned.split(/\s*[,|/]\s*/).filter(Boolean);
  if (parts.length > 1) {
    return parts.map((p) => formatChallengeMethod(p, row)).join(isEnglish.value ? " / " : " / ");
  }
  const normalized = cleaned.trim().toLowerCase().replace(/[\s-]+/g, "_");
  if (CHALLENGE_CODE_LABELS[normalized]) {
    return tt(CHALLENGE_CODE_LABELS[normalized][0], CHALLENGE_CODE_LABELS[normalized][1]);
  }
  if (/^[a-z0-9]+(?:_[a-z0-9]+)*$/i.test(cleaned)) {
    return humanizeSnakeToken(cleaned);
  }
  return localizeFreeText(cleaned, row);
}

function purposeLabel(p) {
  const key = String(p || "").trim();
  const exact = {
    device_onboard: t("challengesSec.purposeDeviceOnboard"), native_login: t("challengesSec.purposeNativeLogin"), gsa_native: t("challengesSec.purposeNativeLogin"),
    account_web: t("challengesSec.purposeAccountWeb"), account_web_signin: t("challengesSec.purposeAccountWeb"), account_web_refresh: t("challengesSec.purposeAccountWebStandby"),
    icloud_web: t("challengesSec.purposeIcloudWeb"), icloud_web_signin: t("challengesSec.purposeIcloudWebStandby"), icloud_web_refresh: t("challengesSec.purposeIcloudWebStandby"),
    store_login: t("challengesSec.purposeStoreLogin"), apple_store_login: t("challengesSec.purposeStoreLogin"), family_member_add: t("challengesSec.purposeFamilyAdd"),
    aps_approval: t("challengesSec.purposeApsApproval"), circle_pairing: t("challengesSec.purposeCirclePairing"),
  }[key];
  if (exact) return exact;
  if (key.startsWith("account_web")) return t("challengesSec.purposeAccountWebStandby");
  if (key.startsWith("icloud_web")) return t("challengesSec.purposeIcloudWebStandby");
  if (key.includes("store")) return t("challengesSec.purposeStoreLogin");
  return key ? humanizeSnakeToken(key) : "-";
}

function statusTag(s) {
  return { pending: "warning", consumed: "success", approved: "success", denied: "info", expired: "info", failed: "danger" }[s] || "info";
}

function statusLabel(s) {
  return {
    pending: t("challengesSec.statusPending"), consumed: t("challengesSec.statusConsumed"), approved: t("challengesSec.statusApproved"),
    denied: t("challengesSec.statusDenied"), expired: t("challengesSec.statusExpired"), failed: t("challengesSec.statusFailed"),
  }[s] || (s ? humanizeSnakeToken(s) : "-");
}

function localizeFreeText(text, row) {
  let clean = stripClaimToken(text, row);
  if (!clean) return "";
  clean = clean.replace(/\b[a-z][a-z0-9]*(?:_[a-z0-9]+)+\b/gi, (match, offset, full) => {
    if (full[offset - 1] === "@" || full[offset + match.length] === "@") return match;
    return humanizeSnakeToken(match);
  });
  if (isEnglish.value && /[\u4e00-\u9fff]/.test(clean)) {
    if (/登录|验证|审批/.test(clean)) return "Apple verification prompt";
    if (/配对/.test(clean)) return "Cross-device pairing request";
    return "Verification event";
  }
  return clean;
}

const EN_METHOD_STEMS = {
  device: "Trusted-device", devices: "Trusted-device", trusted_device: "Trusted-device", trusted_devices: "Trusted-device",
  local_device: "Local trusted-device", local_virtual_device: "Local virtual-device", sms: "SMS code", phone_sms: "SMS code",
  voice: "Voice call", voice_call: "Voice call", phone_call: "Voice call", aps: "Device push", aps_approval: "Push approval",
};

function formatNaturalMethodClause(rawMethod, sysInit, row) {
  const norm = String(rawMethod || "").trim().toLowerCase().replace(/[\s-]+/g, "_");
  const baseLabel = formatChallengeMethod(rawMethod, row);
  if (!baseLabel) return "";
  const stem = isEnglish.value
    ? (EN_METHOD_STEMS[norm] || baseLabel.replace(/\s+(?:Verification|Check)$/i, ""))
    : baseLabel.replace(/验证$/, "");
  if (sysInit === true) return t("challengesSec.summaryMethodAuto", { method: stem });
  if (sysInit === false) return t("challengesSec.summaryMethodManual", { method: stem });
  return t("challengesSec.summaryMethod", { method: stem });
}

function resolveSystemInitiated(row, s) {
  for (const flag of [s?.system_initiated, s?.systemInitiated, row?.system_initiated, row?.systemInitiated]) {
    if (typeof flag === "boolean") return flag;
  }
  const src = String(s?.triggered_by ?? s?.triggeredBy ?? s?.trigger_source ?? s?.source ?? row?.triggered_by ?? row?.triggeredBy ?? row?.trigger_source ?? row?.source ?? "").trim().toLowerCase();
  if (/^(?:system|auto|daemon|keepalive|background|scheduler)$/.test(src)) return true;
  if (/^(?:manual|admin|operator|user|external)$/.test(src)) return false;
  return undefined;
}

function formatSummary(row) {
  const s = row?.summary || {};
  const v = row?.verification || {};
  const parts = [];
  const rawMethod = s.method || s.delivery_method || row?.method || row?.delivery_method || "";
  const sysInit = resolveSystemInitiated(row, s);
  const normMethod = String(rawMethod || "").trim().toLowerCase().replace(/[\s-]+/g, "_");
  if (rawMethod) {
    parts.push(formatNaturalMethodClause(rawMethod, sysInit, row));
  } else if (sysInit === true) {
    parts.push(t("challengesSec.summarySysInit"));
  } else if (sysInit === false) {
    parts.push(t("challengesSec.summaryExtReq"));
  }
  if (v.verificationOwner === "local_virtual_device" && normMethod !== "local_virtual_device") parts.push(t("challengesSec.summaryOwnerLocal"));
  else if (v.verificationOwner === "external_device" && !rawMethod) parts.push(t("challengesSec.summaryOwnerExternal"));
  else if (v.verificationOwner === "sms" && normMethod !== "sms" && normMethod !== "phone_sms") parts.push(t("challengesSec.summaryOwnerSms"));
  else if (v.verificationOwner && !["local_virtual_device", "external_device", "sms"].includes(v.verificationOwner) && v.verificationOwner !== rawMethod) {
    parts.push(formatNaturalMethodClause(v.verificationOwner, undefined, row));
  }
  if (v.trustedDeviceNames?.length) {
    const joiner = isEnglish.value ? ", " : "、";
    parts.push(t("challengesSec.summaryTrustedDevices", { names: v.trustedDeviceNames.map((n) => stripClaimToken(n, row)).join(joiner) }));
  } else if (v.trustedDeviceCount > 0) {
    parts.push(t("challengesSec.summaryTrustedCount", { n: formatNumber(v.trustedDeviceCount) }));
  }
  if (v.noTrustedDevices) parts.push(t("challengesSec.summaryNoTrusted"));
  if (s.device_name) parts.push(t("challengesSec.summaryDevice", { name: stripClaimToken(s.device_name, row) }));
  if (s.title) parts.push(localizeFreeText(s.title, row));
  if (s.location) parts.push(localizeFreeText(s.location, row));
  if (s.message) parts.push(localizeFreeText(s.message, row));
  if (s.txnid) parts.push(t("challengesSec.summaryTxn", { id: String(s.txnid).slice(0, 8) }));
  return parts.filter(Boolean).join(" · ") || (row?.channel ? formatNaturalMethodClause(row.channel, s.system_initiated, row) : "-");
}

function localizedError(err) {
  if (!err || !isEnglish.value) return err;
  const msg = String(err?.message ?? err ?? "");
  if (!/[\u4e00-\u9fff]/.test(msg)) return err;
  if (/验证码错误|无效|过期/.test(msg)) return new Error("Verification code rejected or expired. Request a fresh 6-digit code.");
  if (/频繁|限流|稍后/.test(msg)) return new Error("Too many verification attempts. Wait before requesting another code.");
  return new Error("Verification request failed. Check challenge status and retry.");
}

function handleSortChange(payload = {}) {
  const resolved = resolveSortQuery(payload, CHALLENGES_SORT_KEYS);
  sortBy.value = resolved.sort || "";
  sortOrder.value = resolved.sort ? resolved.order : "";
  void load();
}

let loadRequestSeq = 0;
async function load({ silent = false } = {}) {
  const seq = ++loadRequestSeq;
  const querySnap = {
    status: statusFilter.value,
    purpose: purposeFilter.value,
    accountId: accountIdFilter.value,
    sort: sortBy.value,
    order: sortOrder.value,
  };
  if (!silent) { loading.value = true; error.value = null; }
  const offset = Math.max(0, (currentPage.value - 1) * pageSize);
  try {
    const res = await listAuthChallenges({
      status: querySnap.status,
      purpose: querySnap.purpose,
      accountId: querySnap.accountId || undefined,
      limit: pageSize,
      offset,
      ...resolveSortQuery({ sort: querySnap.sort, order: querySnap.order }, CHALLENGES_SORT_KEYS),
    }, { bypassCache: true });
    if (seq !== loadRequestSeq) return;
    items.value = res.items || [];
    totalCount.value = Math.max(items.value.length, Number(res.total ?? items.value.length) || 0);
    if (currentPage.value > 1 && items.value.length === 0 && totalCount.value > 0) {
      currentPage.value = Math.max(1, Math.ceil(totalCount.value / pageSize));
      void load({ silent });
      return;
    }
    if (typeof syncApprovalBadgeFromList === "function") {
      syncApprovalBadgeFromList(res, {
        accountId: querySnap.accountId, purpose: querySnap.purpose, status: querySnap.status,
        formatHeadline: (count) => (count > 0 ? tt(`待办验证 ${count} 项`, `${count} pending verification(s)`) : ""),
      });
    }
    if (querySnap.status === "all") {
      recentHistoryTotal.value = Number(res.total ?? items.value.length) || items.value.length;
      recentHistoryItems.value = items.value.slice(0, 8);
    } else if (items.value.length === 0) {
      try {
        const hist = await listAuthChallenges({ status: "all", purpose: querySnap.purpose, accountId: querySnap.accountId || undefined, limit: 8, offset: 0 }, { bypassCache: true });
        if (seq !== loadRequestSeq) return;
        const histList = Array.isArray(hist?.items) ? hist.items : [];
        recentHistoryItems.value = histList;
        recentHistoryTotal.value = Number(hist?.total ?? histList.length) || histList.length;
      } catch { /* Ignore non-critical summary history fetch errors */ }
    }
  } catch (e) { if (!silent && seq === loadRequestSeq) error.value = e; } finally { if (seq === loadRequestSeq) { loading.value = false; hasLoadedOnce.value = true; } }
}

async function handleSubmitLocalCode(row) {
  busyId.value = row.challengeId;
  error.value = null;
  try {
    await submitAuthChallenge(row.challengeId, { use_local_device_code: true, method: "trusted_device" }, auth.state.csrfToken);
    ElMessage.success(t("challengesSec.autoSubmittedToast"));
    await load();
    emitApprovalChanged({ source: "inbox-action" });
  } catch (e) { error.value = normalizeNativeAuthError(e, { action: "verify", method: "trusted_device", localCodeEligible: true }); } finally { busyId.value = ""; }
}

const manualError = ref(null);

const manualOwnerBanner = computed(() => {
  const raw = resolveTwoFactorOwnerBanner({
    owner: manualVerificationOwner.value,
    noTrustedDevices: manualNoTrustedDevices.value,
    hasPhones: manualTrustedPhones.value.length > 0,
    trustedDeviceNames: manualTrustedDeviceNames.value,
    trustedDeviceCount: manualTrustedDeviceCount.value,
    localDescription: t("challengesSec.manualLocalBannerDesc"),
  });
  if (!raw || !isEnglish.value) return raw;
  const owner = manualVerificationOwner.value;
  if (owner === "local_virtual_device") {
    return { ...raw, title: "Local virtual trusted device ready", description: t("challengesSec.manualLocalBannerDesc") };
  }
  if (manualNoTrustedDevices.value) {
    return { ...raw, title: "No trusted Apple devices available", description: "Use a trusted phone number via SMS to receive the 6-digit code." };
  }
  if (owner === "sms") {
    return { ...raw, title: "SMS verification active", description: "Request and enter the 6-digit code sent to the trusted phone number." };
  }
  return { ...raw, title: "External trusted Apple device required", description: "Check the prompt on the account's trusted Apple device or switch to SMS." };
});

function applyManualVerificationMeta(v, fallbackRow = null) {
  manualTrustedPhones.value = Array.isArray(v?.trustedPhones) ? v.trustedPhones : [];
  manualVerificationOwner.value = v?.verificationOwner || "";
  manualLocalCodeEligible.value = Boolean(v?.localCodeEligible || fallbackRow?.canUseLocalCode);
  manualTrustedDeviceCount.value = Number(v?.trustedDeviceCount || 0);
  manualTrustedDeviceNames.value = Array.isArray(v?.trustedDeviceNames) ? v.trustedDeviceNames : [];
  manualNoTrustedDevices.value = Boolean(v?.noTrustedDevices);
  manualRequestAfter.value = v?.requestAfter || null;
  const rawMethod = v?.method || (fallbackRow?.channel === "sms" ? "sms" : "trusted_device");
  manualMethod.value = rawMethod === "sms" || (manualNoTrustedDevices.value && manualTrustedPhones.value.length > 0) ? "sms" : "trusted_device";
  if (v?.selectedPhoneId) {
    manualPhoneId.value = v.selectedPhoneId;
  } else if (manualTrustedPhones.value.length === 1) {
    manualPhoneId.value = manualTrustedPhones.value[0]?.id ?? null;
  } else if (!manualTrustedPhones.value.some((p) => p.id === manualPhoneId.value)) {
    manualPhoneId.value = null;
  }
}

function openManualSubmit(row) {
  activeChallenge.value = row;
  manualCode.value = "";
  manualError.value = null;
  manualCodeReqLoading.value = false;
  manualLocalCodeLoading.value = false;
  applyManualVerificationMeta(row.verification || {}, row);
  manualDialogVisible.value = true;
}

async function fillManualLocalCode() {
  const targetChallengeId = activeChallenge.value?.challengeId;
  const targetAccountId = activeChallenge.value?.accountId;
  if (!targetChallengeId || !targetAccountId || manualLocalCodeLoading.value) return;
  manualLocalCodeLoading.value = true;
  manualError.value = null;
  try {
    const res = await generateAccountDeviceCode(targetAccountId, auth.state.csrfToken);
    if (!manualDialogVisible.value || activeChallenge.value?.challengeId !== targetChallengeId) return;
    if (res?.code) {
      manualMethod.value = "trusted_device";
      manualCode.value = res.code;
      ElMessage.success(t("challengesSec.filledLocalCodeToast"));
    }
  } catch (e) {
    if (manualDialogVisible.value && activeChallenge.value?.challengeId === targetChallengeId) {
      manualError.value = e;
    }
  } finally {
    manualLocalCodeLoading.value = false;
  }
}

async function requestManualChallengeCode() {
  const targetChallenge = activeChallenge.value;
  const targetChallengeId = targetChallenge?.challengeId;
  if (!targetChallengeId || manualCodeReqLoading.value) return;
  if (manualMethod.value === "sms" && !manualPhoneId.value) {
    manualError.value = new Error(t("challengesSec.errPickPhone"));
    return;
  }
  const requestedMethod = manualMethod.value;
  const requestedPhoneId = requestedMethod === "sms" ? manualPhoneId.value : 0;
  manualCodeReqLoading.value = true;
  manualError.value = null;
  try {
    const res = await requestAuthChallengeCode(
      targetChallengeId,
      { method: requestedMethod, phone_id: requestedPhoneId },
      auth.state.csrfToken,
    );
    if (!manualDialogVisible.value || activeChallenge.value?.challengeId !== targetChallengeId) return;
    applyManualVerificationMeta(res, targetChallenge);
    ElMessage.success(requestedMethod === "sms" ? t("challengesSec.requestedSmsToast") : t("challengesSec.requestedDeviceCodeToast"));
  } catch (e) {
    if (manualDialogVisible.value && activeChallenge.value?.challengeId === targetChallengeId) {
      manualError.value = normalizeNativeAuthError(e, {
        action: "request_code",
        method: requestedMethod,
        localCodeEligible: manualLocalCodeEligible.value,
        hasPhones: manualTrustedPhones.value.length > 0,
      });
    }
  } finally {
    manualCodeReqLoading.value = false;
  }
}

async function submitManual() {
  if (manualSubmitting.value) return;
  const targetChallengeId = activeChallenge.value?.challengeId;
  if (!targetChallengeId || !/^\d{6}$/.test(manualCode.value.trim())) {
    manualError.value = new Error(t("challengesSec.errInvalidSixDigits"));
    return;
  }
  if (busyId.value === targetChallengeId) return;
  manualSubmitting.value = true;
  busyId.value = targetChallengeId;
  manualError.value = null;
  error.value = null;
  try {
    await submitAuthChallenge(
      targetChallengeId,
      {
        code: manualCode.value.trim(),
        use_local_device_code: false,
        method: manualMethod.value,
        ...(manualMethod.value === "sms" && manualPhoneId.value ? { phone_id: manualPhoneId.value } : {}),
      },
      auth.state.csrfToken,
    );
    if (activeChallenge.value?.challengeId === targetChallengeId) {
      manualDialogVisible.value = false;
      manualCode.value = "";
    }
    ElMessage.success(t("challengesSec.submittedToast"));
    await load();
    emitApprovalChanged({ source: "inbox-action" });
  } catch (e) {
    if (activeChallenge.value?.challengeId === targetChallengeId) {
      manualError.value = normalizeNativeAuthError(e, {
        action: "verify",
        method: manualMethod.value,
        localCodeEligible: manualLocalCodeEligible.value,
        hasPhones: manualTrustedPhones.value.length > 0,
      });
    }
    if ([404, 409, 410].includes(Number(e?.status))) {
      await load();
    }
  } finally {
    manualSubmitting.value = false;
    if (busyId.value === targetChallengeId) busyId.value = "";
  }
}

function clearPairingCode() {
  pairingCodeDisplay.value = "";
  pairingRemainingSec.value = 0;
  pairingExpiresAtMs = 0;
  if (pairingTimer) {
    clearInterval(pairingTimer);
    pairingTimer = null;
  }
}

function syncPairingCountdown() {
  if (!pairingExpiresAtMs) return;
  const remaining = Math.max(0, Math.ceil((pairingExpiresAtMs - Date.now()) / 1000));
  pairingRemainingSec.value = remaining;
  if (remaining <= 0) {
    pairingDialogVisible.value = false;
    clearPairingCode();
  }
}

function handlePairingVisibilityChange() {
  if (typeof document !== "undefined" && !document.hidden && pairingExpiresAtMs > 0) {
    syncPairingCountdown();
  }
}

function startPairingCountdown(seconds = 60) {
  if (pairingTimer) clearInterval(pairingTimer);
  const total = Math.max(1, Number(seconds) || 60);
  const expiresAtMs = Date.now() + total * 1000;
  pairingExpiresAtMs = expiresAtMs;
  pairingRemainingSec.value = Math.max(0, Math.ceil((expiresAtMs - Date.now()) / 1000));
  pairingTimer = setInterval(syncPairingCountdown, 1000);
}

async function copyDialogCode() {
  if (!pairingCodeDisplay.value) return;
  try {
    await copyText(pairingCodeDisplay.value);
    ElMessage.success(t("challengesSec.copiedCodeToast"));
  } catch {
    ElMessage.error(t("challengesSec.copyFailedToast"));
  }
}

async function handleApprove(row) {
  busyId.value = row.challengeId;
  error.value = null;
  try {
    const res = await approveAuthChallenge(row.challengeId, auth.state.csrfToken);
    if (res?.pairing_code) {
      pairingDialogKind.value = "pairing";
      clearPairingCode();
      pairingCodeDisplay.value = String(res.pairing_code);
      pairingDialogVisible.value = true;
      startPairingCountdown(60);
    } else if (row.purpose === "aps_approval") {
      let code = String(res?.verification_code || res?.verificationCode || "").trim();
      let ttl = Number(res?.expires_in || res?.expiresIn) || 60;
      if (!/^\d{6}$/.test(code) && row.accountId) {
        try {
          const generated = await generateAccountDeviceCode(row.accountId, auth.state.csrfToken);
          code = String(generated?.code || "").trim();
          ttl = Number(generated?.expiresIn) || ttl;
        } catch {
          // keep approval state
        }
      }
      if (/^\d{6}$/.test(code)) {
        pairingDialogKind.value = "aps";
        clearPairingCode();
        pairingCodeDisplay.value = code;
        pairingDialogVisible.value = true;
        startPairingCountdown(ttl);
      }
    }
    ElMessage.success(
      pairingDialogVisible.value && pairingDialogKind.value === "aps"
        ? t("challengesSec.approvedWithCodeToast")
        : t("challengesSec.approvedToast"),
    );
    await load();
    emitApprovalChanged({ source: "inbox-action" });
  } catch (e) { error.value = e; } finally { busyId.value = ""; }
}

async function handleDeny(row) {
  busyId.value = row.challengeId;
  error.value = null;
  try {
    await denyAuthChallenge(row.challengeId, auth.state.csrfToken);
    ElMessage.success(t("challengesSec.deniedToast"));
    await load();
    emitApprovalChanged({ source: "inbox-action" });
  } catch (e) { error.value = e; } finally { busyId.value = ""; }
}
if (typeof useApprovalViewAutoRefresh === "function") useApprovalViewAutoRefresh(() => load({ silent: true }), { approvalOnly: true, ignoreSources: ["inbox-action", "inbox-load"] });
let listenersBound = false;
const bindChallengesListeners = () => { if (listenersBound) return; if (typeof window !== "undefined") window.addEventListener("resize", syncViewportMode, { passive: true }); if (typeof document !== "undefined") document.addEventListener("visibilitychange", handlePairingVisibilityChange); listenersBound = true; };
const unbindChallengesListeners = () => { if (!listenersBound) return; if (typeof window !== "undefined") window.removeEventListener("resize", syncViewportMode); if (typeof document !== "undefined") document.removeEventListener("visibilitychange", handlePairingVisibilityChange); listenersBound = false; };
onMounted(() => { syncViewportMode(); bindChallengesListeners(); void load(); });
onActivated(() => {
  syncViewportMode(); bindChallengesListeners();
  if (pairingDialogVisible.value && pairingExpiresAtMs > Date.now()) {
    syncPairingCountdown();
    if (!pairingTimer && pairingDialogVisible.value && pairingExpiresAtMs > Date.now()) pairingTimer = setInterval(syncPairingCountdown, 1000);
  } else if (pairingDialogVisible.value) { pairingDialogVisible.value = false; clearPairingCode(); }
  if (hasLoadedOnce.value) void load({ silent: true });
});
if (typeof onDeactivated === "function") onDeactivated(() => { unbindChallengesListeners(); if (pairingTimer) { clearInterval(pairingTimer); pairingTimer = null; } });
onBeforeUnmount(() => { unbindChallengesListeners(); clearPairingCode(); });
</script>

<style scoped>
.challenges-inbox-view { height: auto !important; min-height: 0 !important; flex: 0 0 auto !important; align-self: start; width: 100%; }
.challenges-inbox-view__toolbar { display: flex; justify-content: space-between; align-items: center; flex-wrap: wrap; gap: 10px; padding: 10px 14px; border-radius: 14px; }
.challenges-inbox-view__filters { display: flex; align-items: center; gap: 10px; flex-wrap: wrap; }
.challenges-inbox-view .loading-panel, .challenges-inbox-view .pool-table-viewport { height: auto !important; min-height: 0 !important; flex: 0 0 auto !important; }
.challenges-account-cell { min-width: 0; }
.challenges-account-cell__name { display: block; white-space: normal; word-break: keep-all; overflow-wrap: break-word; line-height: 1.35; }
.challenges-account-cell__email { margin-top: 2px; white-space: normal; overflow-wrap: anywhere; word-break: break-all; line-height: 1.3; font-size: 11.5px; }
.challenges-handler-tag { display: inline-block; font-size: 12.5px; white-space: nowrap; }
</style>
