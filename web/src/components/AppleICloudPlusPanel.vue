<template>
  <div class="icloud-plus-panel lg-crystal-panel lg-conic-rim">
    <RequestAlert v-if="panelError" :error="panelError" closable @close="panelError = null" />
    <div v-if="isColdStartWarmup || activeFamilyObserve" class="icloud-plus-panel__risk-notices">
      <el-alert
        v-if="isColdStartWarmup"
        type="warning"
        :closable="false"
        show-icon
        :title="t('accountsSec.detail.warmupRiskTitle')"
      >
        <div class="icloud-plus-panel__notice-body">
          <span>{{ t("accountsSec.detail.warmupICloudPlusRiskDesc") }}</span>
          <el-button size="small" type="warning" plain :loading="warmupActionLoading" @click="emit('set-warmup-exempt')">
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
        <div class="icloud-plus-panel__notice-body">
          <span>{{ familyObserveDescription }}</span>
          <el-button size="small" type="warning" plain :loading="familyObserveLoading" @click="emit('clear-family-observe')">
            {{ t("accountsSec.detail.familyObserveClearBtn") }}
          </el-button>
        </div>
      </el-alert>
    </div>
    <div class="icloud-plus-panel__strip">
      <div class="icloud-plus-panel__tags">
        <el-tag v-if="effectiveTierBadge" :type="effectiveTierBadge.type" effect="plain" disable-transitions>{{ effectiveTierBadge.label }}</el-tag>
        <el-tag size="small" :type="isMemberRole ? 'warning' : 'primary'" effect="plain" disable-transitions>
          {{ isMemberRole ? tt("子号", "Member") : tt("主号", "Organizer") }}
        </el-tag>
        <el-tag v-if="!isMemberRole && friendlyStoreRegion" type="info" effect="plain" disable-transitions>{{ friendlyStoreRegion }}</el-tag>
        <el-tag v-if="!isMemberRole" :type="storeTagType" effect="plain" disable-transitions>{{ tt("商店：", "Store: ") }}{{ storeStatusLabel }}</el-tag>
        <el-tag v-if="!isMemberRole && storeAuthenticated" :type="balancePresentation.tagType" effect="plain" disable-transitions class="icloud-plus-panel__balance-tag">{{ balancePresentation.compactLabel }}</el-tag>
      </div>
      <div class="icloud-plus-panel__actions">
        <el-button v-if="!isMemberRole && !storeAuthenticated" type="primary" size="small" :aria-label="tt('一键连接商店', 'Connect Store')" :loading="dialogs?.quickStoreLoading" :disabled="actionBlocked || !accountEnabled" @click="dialogs.quickStoreLogin()">{{ tt("一键连接商店", "Connect Store") }}</el-button>
        <el-button v-if="!isMemberRole && storeAuthenticated" type="success" plain size="small" :disabled="actionBlocked || !accountEnabled" @click="dialogs.openGiftCardDialog()">{{ tt("兑换礼品卡", "Redeem Gift Card") }}</el-button>
        <el-button v-if="!isMemberRole" size="small" plain :disabled="actionBlocked || !accountEnabled" @click="dialogs.openStoreLoginDialog()">{{ storeAuthenticated ? tt("重验密码", "Re-verify Password") : tt("密码登录", "Password Sign-In") }}</el-button>
        <el-button type="primary" plain size="small" :icon="Refresh" :loading="loading" :disabled="actionBlocked || !accountEnabled" @click="manualRefreshOverview()">{{ t("accountsSec.icloudPlus.storeRefreshBtn") }}</el-button>
      </div>
    </div>
    <div v-if="loading && !overview" class="icloud-plus-panel__skeleton">
      <GlassSkeleton variant="detail" :rows="3" />
    </div>
    <template v-else-if="overview">
      <el-alert v-if="!nativeAuthenticated" type="info" :closable="false" show-icon :title="tt('请先完成设备登录，即可查看实时容量和套餐状态。', 'Sign in via device first to view live storage and plan status.')" />
      <div v-if="showSameSubscriptionNotice" class="icloud-plus-panel__non-additive-notice lg-crystal-subrow" role="note">
        <el-tag type="info" size="small" effect="plain" disable-transitions>{{ tt("共享同一空间", "Shared Pool") }}</el-tag>
        <span>{{ sameSubscriptionNoticeText }}</span>
      </div>
      <div class="icloud-plus-panel__grid">
        <section class="icloud-plus-panel__card lg-crystal-subrow">
          <div class="icloud-plus-panel__card-head">
            <h4>
              {{
                isPoolSharedCaliber
                  ? t("accountsSec.icloudPlus.storagePoolTitle", {}, "iCloud 存储空间（家庭共享池）")
                  : t("accountsSec.icloudPlus.storageSoloTitle", {}, "iCloud 存储空间（本号独立配额）")
              }}
            </h4>
            <span v-if="overview.storage.available" class="field-help" style="margin: 0">{{ storageUsagePercent }}%</span>
          </div>
          <template v-if="overview.storage.available">
            <el-alert
              v-if="storageQuotaAlert"
              class="icloud-plus-panel__quota-alert"
              :type="storageQuotaAlert.type"
              :title="storageQuotaAlert.title"
              :description="storageQuotaAlert.description"
              :closable="false"
              show-icon
              :role="storageQuotaAlert.type === 'error' ? 'alert' : 'status'"
            />
            <LiquidCapacityMeter
              :percentage="storageUsagePercent"
              tall
              tone="auto"
              :label="`${storageUsagePercent}%`"
            />
            <dl class="icloud-plus-panel__kv">
              <div>
                <dt>{{ isPoolSharedCaliber ? tt("家庭共享池总容量", "Shared Pool Capacity") : tt("本号独立总容量", "Personal Capacity") }}</dt>
                <dd><strong>{{ formatBytes(overview.storage.totalBytes) }}</strong></dd>
              </div>
              <div>
                <dt>
                  {{
                    isPoolSharedCaliber
                      ? t("accountsSec.icloudPlus.usedRemainPool", {}, "家庭共享池合计已用 / 剩余")
                      : t("accountsSec.icloudPlus.usedRemainSolo", {}, "本号独立已用 / 剩余")
                  }}
                </dt>
                <dd>{{ formatBytes(overview.storage.usedBytes) }} / {{ formatBytes(overview.storage.availableBytes) }}</dd>
              </div>
              <div>
                <dt>{{ tt("本号付费配额", "Paid Quota on Account") }}</dt>
                <dd>
                  {{
                    isUsingFamilySharedStorage && !overview.storage.paidBytes
                      ? tt("0 B（共用组织者套餐）", "0 B (Shared from Organizer)")
                      : formatBytes(overview.storage.paidBytes)
                  }}
                </dd>
              </div>
              <div>
                <dt>{{ tt("隐私邮箱权益", "Hide My Email") }}</dt>
                <dd>{{ hasActivePaidEntitlement ? tt("已解锁", "Available") : tt("需 iCloud+ 权益", "Requires iCloud+") }}</dd>
              </div>
            </dl>
          </template>
          <p v-else class="field-help">{{ overview.storage.error || tt("尚未读取实时容量，请点击右上角刷新。", "Live quota not loaded yet; click Refresh above.") }}</p>
        </section>

        <section class="icloud-plus-panel__card lg-crystal-subrow">
          <div class="icloud-plus-panel__card-head">
            <h4>{{ t("accountsSec.icloudPlus.billingCardTitle") }}</h4>
            <el-tag :type="billingStatusInfo.type" size="small" effect="plain" disable-transitions>{{ billingStatusInfo.label }}</el-tag>
          </div>
          <dl class="icloud-plus-panel__kv">
            <div><dt>{{ t("accountsSec.icloudPlus.planLabel") }}</dt><dd><strong>{{ currentPlanTitle }}</strong></dd></div>
            <div><dt>{{ t("accountsSec.icloudPlus.billingStatusLabel") }}</dt><dd><el-tag :type="billingStatusInfo.type" size="small" effect="plain" disable-transitions>{{ billingStatusInfo.label }}</el-tag></dd></div>
            <div><dt>{{ hasExplicitRenewalDate ? tt("续订 / 到期日", "Renewal / Expiry Date") : tt("账单日 / 续费周期", "Billing & Renewal") }}</dt><dd>{{ nextBillingDisplay }}</dd></div>
            <div><dt>{{ overview.subscription?.paidPrice ? tt("周期费用", "Billing Price") : t("accountsSec.icloudPlus.regionLabel") }}</dt><dd>{{ overview.subscription?.paidPrice || friendlyStoreRegion || "-" }}</dd></div>
            <div><dt>{{ tt("Apple 账户余额", "Apple Account balance") }}</dt><dd class="icloud-plus-panel__balance">{{ balancePresentation.detailLabel }}</dd></div>
          </dl>
        </section>
      </div>

      <el-alert
        v-if="capabilities.roleMismatch && roleNoticeText"
        type="warning"
        :closable="false"
        show-icon
        :title="roleNoticeText"
      />
      <section v-if="isMemberRole" class="icloud-plus-panel__section lg-crystal-subrow" data-saved-role="member">
        <div class="icloud-plus-panel__section-head">
          <h4>{{ tt("子号存储空间来源", "Member Storage Source") }}</h4>
          <span class="field-help">{{ tt("子号仅在个人免费 5 GB 与家庭组共享订阅之间选择；如需独立开通订阅，请先将账号角色保存为主号。", "Member accounts only choose between Personal Free 5 GB and Family Shared Subscription; switch saved role to Primary to purchase.") }}</span>
        </div>
        <div class="icloud-plus-panel__plans">
          <div
            v-for="item in capabilities.items"
            :key="item.key"
            class="icloud-plus-panel__plan-card lg-crystal-subrow"
            :class="{ 'is-active': item.state === 'active' }"
            :data-cap-key="item.key"
            :data-cap-state="item.state"
          >
            <div class="icloud-plus-panel__plan-info">
              <div class="icloud-plus-panel__plan-title-row">
                <strong>{{ pickCapabilityText(item.label, item.labelEn) }}</strong>
                <el-tag :type="capabilityTagType(item.state)" size="small" effect="plain" disable-transitions>
                  {{ pickCapabilityText(item.status, item.statusEn) }}
                </el-tag>
              </div>
              <p v-if="item.reason || item.reasonEn" class="field-help">{{ pickCapabilityText(item.reason, item.reasonEn) }}</p>
            </div>
            <div class="icloud-plus-panel__plan-cta">
              <template v-if="item.key === 'use_family_shared_storage'">
                <el-button v-if="item.allowed" type="success" size="small" :loading="familyActionLoading === 'join'" :disabled="actionBlocked || Boolean(familyActionLoading) || !accountEnabled || !nativeAuthenticated" @click="handleSwitchMemberStorageSource('family_shared')">{{ tt("切换使用家庭共享", "Switch to Family Shared") }}</el-button>
                <el-button v-else-if="item.state === 'disabled' || item.state === 'blocked'" size="small" plain disabled>{{ pickCapabilityText(item.status, item.statusEn) }}</el-button>
              </template>
              <template v-else-if="item.key === 'use_free_storage'">
                <el-button v-if="item.allowed" type="warning" plain size="small" :loading="familyActionLoading === 'leave'" :disabled="actionBlocked || Boolean(familyActionLoading) || !accountEnabled || !nativeAuthenticated" @click="handleSwitchMemberStorageSource('personal_free')">{{ tt("切回个人免费 5 GB", "Switch to Personal Free 5 GB") }}</el-button>
                <el-button v-else-if="item.state === 'disabled' || item.state === 'blocked' || item.state === 'unsupported'" size="small" plain disabled>{{ pickCapabilityText(item.status, item.statusEn) }}</el-button>
              </template>
            </div>
          </div>
        </div>
      </section>

      <section v-else class="icloud-plus-panel__section lg-crystal-subrow" data-saved-role="primary">
        <div class="icloud-plus-panel__section-head">
          <h4>{{ tt("套餐档位切换", "Plan Tier Switch") }}</h4>
          <span class="field-help">{{ tt("报价来自当前账号的 Apple 商店，按月续费。", "Monthly prices from this account’s Apple Store.") }}</span>
        </div>
        <div v-if="overview.subscription?.downgradeBlockedReason" class="icloud-plus-panel__warn-tip" role="status">{{ overview.subscription.downgradeBlockedReason }}</div>
        <div class="icloud-plus-panel__plan-card lg-crystal-subrow" :class="{ 'is-active': !hasActivePaidEntitlement && !overview.subscription.present && !isTierUnknown, 'is-scheduled': isScheduledDowngradeToFree }">
          <div class="icloud-plus-panel__plan-info">
            <div class="icloud-plus-panel__plan-title-row">
              <strong>{{ t("accountsSec.icloudPlus.freeTierName", {}, "免费 5 GB") }}</strong>
              <span class="icloud-plus-panel__plan-price">{{ freePlanPriceDisplay }}</span>
            </div>
            <p class="field-help">{{ tt("基础免费空间，停续后到期自动切回。", "Base free tier; activated at cycle end when auto-renew is off.") }}</p>
          </div>
          <div class="icloud-plus-panel__plan-cta">
            <el-tag v-if="!hasActivePaidEntitlement && !overview.subscription.present && !isTierUnknown" type="success" effect="plain">{{ tt("当前生效中", "Current Plan") }}</el-tag>
            <el-button v-else-if="canDowngradeToFree" type="warning" plain size="small" :loading="cancelLoading" :disabled="purchaseBlocked || !accountEnabled" @click="changeAutoRenew(false)">{{ t("accountsSec.icloudPlus.downgradeFreeBtn", {}, "切回免费 5 GB") }}</el-button>
            <el-tag v-else-if="isScheduledDowngradeToFree" type="warning" effect="plain">{{ tt("已设到期切回免费", "Downgrade Scheduled") }}</el-tag>
            <el-button v-else-if="!storeAuthenticated && hasActivePaidEntitlement && !isUsingFamilySharedStorage && !overview.subscription.isBundle" size="small" plain :loading="dialogs?.quickStoreLoading" :disabled="actionBlocked || !accountEnabled" @click="dialogs.quickStoreLogin()">{{ tt("连接商店以切回 5 GB", "Connect Store to Downgrade") }}</el-button>
            <el-tag v-else size="small" type="info" effect="plain">{{ overview.subscription.isBundle ? tt("Apple One 统一管理", "Managed by Apple One") : isUsingFamilySharedStorage ? tt("使用家庭共享中", "Using Family Pool") : tt("基础免费档", "Base Tier") }}</el-tag>
            <el-button v-if="canResume50GB" type="primary" size="small" :loading="resumeLoading" :disabled="purchaseBlocked || !accountEnabled" @click="changeAutoRenew(true)">{{ t("accountsSec.icloudPlus.resume50Btn", {}, "恢复 50 GB 自动续费") }}</el-button>
          </div>
        </div>
        <ICloudPlusOffers
          :account-id="accountId" :account-email="accountEmail"
          :offers="offers" :balance="overview.balanceDisplay" :notice="purchaseNotice"
          :store-authenticated="storeAuthenticated" :balance-known="Boolean(overview.balanceKnown)"
          :balance-observed-at="overview.balanceObservedAt || ''"
          :history="overview.giftCardHistory" :refreshing="loading" :observed-at="overview.observedAt || ''"
          :blocked="purchaseBlocked || !canStartPurchase" :loading="subscribeLoading"
          :can-refresh="accountEnabled && !actionBlocked" :submit="submitSubscribe"
          @refresh="manualRefreshOverview()"
        />
      </section>

      <section class="icloud-plus-panel__section icloud-plus-panel__section--family lg-crystal-subrow">
        <div class="icloud-plus-panel__section-head">
          <div class="icloud-plus-panel__tags">
            <h4>{{ isMemberRole ? t("accountsSec.family.overviewTitle") : tt("主号家庭与订阅能力", "Primary Family & Subscription Capabilities") }}</h4>
            <el-tag :type="familyStorageBadgeType" size="small" effect="plain">{{ familyStorageSummary }}</el-tag>
          </div>
          <div v-if="isMemberRole" class="icloud-plus-panel__actions">
            <el-button v-if="canSwitchToSharedStorage" type="success" size="small" :loading="familyActionLoading === 'join'" :disabled="actionBlocked || Boolean(familyActionLoading) || !accountEnabled || !nativeAuthenticated" @click="handleSwitchMemberStorageSource('family_shared')">{{ t("accountsSec.family.joinStorageBtn") }}</el-button>
            <el-button v-if="!effectiveFamilySnapshot?.member && !capabilities.roleMismatch" type="primary" size="small" :disabled="actionBlocked || !accountEnabled || !nativeAuthenticated || standaloneJoin.joinDisabled" :title="standaloneJoin.joinReason" @click="$emit('open-join-organizer')">{{ standaloneJoin.allFull ? tt("加入已有主号家庭组（已满 6/6）", "Join Primary Family (Full 6/6)") : t("accountsSec.family.joinOrganizerBtn") }}</el-button>
          </div>
        </div>
        <div v-if="!isMemberRole" class="icloud-plus-panel__cap-grid" data-saved-role="primary">
          <article
            v-for="item in capabilities.items"
            :key="item.key"
            class="icloud-plus-panel__cap-card lg-crystal-subrow"
            :class="[`is-${item.state}`, { 'lg-completed-item': item.state === 'completed', 'is-disabled': !item.allowed && item.state !== 'completed' && item.state !== 'active' }]"
            :data-cap-key="item.key"
            :data-cap-state="item.state"
          >
            <div class="icloud-plus-panel__cap-top">
              <strong>{{ pickCapabilityText(item.label, item.labelEn) }}</strong>
              <CompletionBadge
                v-if="item.state === 'completed'"
                :fallback-zh="item.status"
                :fallback-en="item.statusEn"
                :just-completed="capCompletionShimmer.isShining(item.key)"
              />
              <el-tag v-else :type="capabilityTagType(item.state)" size="small" effect="plain" disable-transitions>
                {{ pickCapabilityText(item.status, item.statusEn) }}
              </el-tag>
            </div>
            <p v-if="item.reason || item.reasonEn" class="field-help icloud-plus-panel__cap-reason">
              {{ pickCapabilityText(item.reason, item.reasonEn) }}
            </p>
            <div class="icloud-plus-panel__cap-cta">
              <template v-if="item.key === 'subscribe_50gb'">
                <el-button v-if="item.state !== 'completed' && !storeAuthenticated && !capabilities.roleMismatch" type="primary" plain size="small" :loading="dialogs?.quickStoreLoading" :disabled="actionBlocked || !accountEnabled" @click="dialogs.quickStoreLogin()">{{ tt("连接并读取报价", "Connect & Load Price") }}</el-button>
              </template>
              <template v-else-if="item.key === 'create_family'">
                <el-button v-if="item.allowed" type="primary" size="small" :disabled="actionBlocked || !accountEnabled || !nativeAuthenticated" @click="$emit('create-family')">{{ t("accountsSec.family.createFamilyBtn") }}</el-button>
              </template>
              <template v-else-if="item.key === 'share_storage'">
                <el-button v-if="item.allowed || canEnableOrganizerSharing" type="success" size="small" :loading="familyActionLoading === 'share'" :disabled="actionBlocked || !accountEnabled || !nativeAuthenticated" @click="handleEnableStorageSharing">{{ effectiveFamilySnapshot?.member ? t("accountsSec.family.shareStorageBtn") : tt("创建家庭并开启共享", "Create Family & Share") }}</el-button>
                <el-button v-else-if="isSharePendingSync(item)" type="primary" plain size="small" :loading="loading" :disabled="actionBlocked || !accountEnabled" @click="manualRefreshOverview()">{{ tt("刷新套餐状态", "Refresh iCloud+ Status") }}</el-button>
              </template>
              <template v-else-if="item.key === 'add_member'">
                <el-button v-if="item.allowed" type="primary" plain size="small" :disabled="actionBlocked || !accountEnabled || !nativeAuthenticated" @click="$emit('open-add-member')">{{ t("accountsSec.family.addPoolMemberBtn") }}</el-button>
                <el-button v-else-if="capabilities.familyFull" size="small" plain disabled>{{ tt("成员已满 {n}/{max}", "Full {n}/{max}", { n: capabilities.memberCount, max: capabilities.memberLimit }) }}</el-button>
              </template>
            </div>
          </article>
        </div>
      </section>

    </template>

    <ICloudPlusStoreDialogs
      :key="accountId" ref="dialogs" :account-id="accountId" :account-email="accountEmail"
      :overview="overview" :unresolved-attempts="unresolvedAttempts" :tiers="tiers"
      :review-label="t('accountsSec.icloudPlus.manualReviewBtn', {}, '人工核验处置')"
      :csrf-token="csrfToken" :blocked="actionBlocked || !accountEnabled"
      :fill-local-code-label="fillLocalCodeLabel" @changed="refreshAfterChange" @error="panelError = $event"
    />
  </div>
</template>

<script setup>
import { Refresh } from "@element-plus/icons-vue";
import { ElMessage, ElMessageBox } from "element-plus";
import { computed, onBeforeUnmount, ref, watch } from "vue";
import {
  cancelAccountICloudPlusAutoRenew, enableAccountFamilyStorageSharing, normalizeICloudPlusOverview,
  resumeAccountICloudPlusAutoRenew, subscribeAccountICloudPlus, updateAccountFamilyStorageSource,
} from "../api/admin.js";
import { useI18n } from "../i18n/index.js";
import { useCompletionShimmer } from "../utils/completionState.js";
import { confirmationCancelled } from "../utils/feedback.js";
import { formatTime } from "../utils/format.js";
import CompletionBadge from "./common/CompletionBadge.vue";
import GlassSkeleton from "./common/GlassSkeleton.vue";
import LiquidCapacityMeter from "./common/LiquidCapacityMeter.vue";
import { apiRequest } from "../api/client.js";
import { emitApprovalChanged } from "../composables/useApprovalRealtimeSync.js";
import {
  canPurchasePrimary50GB,
  capabilityTagType,
  findCapabilityItem,
  normalizeSavedRole,
  pickCapabilityText,
  resolveAccountFamilyCapabilities,
  resolveFamilyRolePresentation,
  resolveStandaloneJoinCapabilities,
} from "./family/familyCapabilities.js";
import ICloudPlusStoreDialogs from "./family/ICloudPlusStoreDialogs.vue";
import ICloudPlusOffers from "./family/ICloudPlusOffers.vue";
import {
  BYTES_50GB, formatBytes,
  resolveBillingStatusDisplay, resolveFriendlyStoreRegion, resolveManualRefreshFeedback,
  resolveStorageQuotaAlert, resolveStoreBalancePresentation,
} from "./family/icloudPlusHelpers.js";
import RequestAlert from "./RequestAlert.vue";
const props = defineProps({
  accountId: { type: [Number, String], required: true }, accountEmail: { type: String, default: "" }, accountRole: { type: String, default: "primary" },
  accountEnabled: { type: Boolean, default: true }, nativeAuthenticated: { type: Boolean, default: false }, familySnapshot: { type: Object, default: null },
  refreshSeq: { type: Number, default: 0 }, csrfToken: { type: String, default: "" }, busy: { type: Boolean, default: false },
  warmup: { type: Object, default: null }, familyObserve: { type: Object, default: null },
  warmupActionLoading: { type: Boolean, default: false }, familyObserveLoading: { type: Boolean, default: false },
});
const emit = defineEmits(["busy", "updated", "changed", "family-updated", "create-family", "open-add-member", "open-join-organizer", "set-warmup-exempt", "clear-family-observe"]);
const { locale, t, tt } = useI18n();
const fillLocalCodeLabel = computed(() => t("accountsSec.icloudPlus.fillLocalCodeBtn", {}, "填入本机 6 位码"));
const loading = ref(false), cancelLoading = ref(false), subscribeLoading = ref(false);
const resumeLoading = ref(false), familyActionLoading = ref(""), panelError = ref(null), overview = ref(null);
const dialogs = ref(null), quoteRevision = ref(0), live = ref(false);
const pendingKeys = ref(new Map());
const paidConflict = ref(null);
let accountEpoch = 0;
let alive = true;
let seq = 0;
let confirmModalLock = false;
let autoRefreshedAccountId = null;
let pendingRefresh = false;
let pendingFamilyUpdate = null;
const internalBusy = computed(() => loading.value || dialogs.value?.busy || cancelLoading.value ||
  resumeLoading.value || Boolean(familyActionLoading.value) || subscribeLoading.value);
const actionBlocked = computed(() => props.busy || internalBusy.value);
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
const storeAuthenticated = computed(() => overview.value?.storeSession?.status === "authenticated");
const balancePresentation = computed(() => resolveStoreBalancePresentation(overview.value));
const storeStatusLabel = computed(() => {
  const status = overview.value?.storeSession?.status || "not_configured";
  return ({ authenticated: tt("已就绪", "Connected"), expired: tt("待自动续期", "Expired"), error: tt("需验证", "Verify Needed"), not_configured: tt("未连接", "Offline") }[status] || status);
});
const storeTagType = computed(() => {
  const status = overview.value?.storeSession?.status || "not_configured";
  return status === "authenticated" ? "success" : status === "error" ? "warning" : "info";
});
const friendlyStoreRegion = computed(() => resolveFriendlyStoreRegion(overview.value));
const storageUsagePercent = computed(() => {
  const s = overview.value?.storage;
  return !s || !s.totalBytes ? 0 : Math.min(100, Math.round((s.usedBytes / s.totalBytes) * 100));
});
const storageQuotaAlert = computed(() =>
  resolveStorageQuotaAlert(overview.value?.storage, { isPoolSharedCaliber: isPoolSharedCaliber.value }),
);
const effectiveFamilySnapshot = computed(() => props.familySnapshot || overview.value?.familySnapshot || null);
const savedRole = computed(() => normalizeSavedRole(props.accountRole || overview.value?.accountRole));
const isMemberRole = computed(() => savedRole.value === "member");
const capabilities = computed(() =>
  resolveAccountFamilyCapabilities({
    serverCapabilities: overview.value?.capabilities,
    accountRole: savedRole.value,
    snapshot: effectiveFamilySnapshot.value,
    overview: overview.value,
    nativeAuthenticated: props.nativeAuthenticated,
  }),
);
const capCompletionShimmer = useCompletionShimmer();
watch(
  () => (capabilities.value?.items || []).map((item) => ({ key: item.key, completed: item.state === "completed" })),
  (entries) => capCompletionShimmer.observe(entries),
  { immediate: true },
);
const roleNoticeText = computed(() => pickCapabilityText(capabilities.value.roleNotice, capabilities.value.roleNoticeEn));
const isUsingFamilySharedStorage = computed(() => {
  const f = effectiveFamilySnapshot.value;
  return Boolean(overview.value?.effectiveSource === "family_shared" || (f?.member && !f?.organizer && f?.storageParticipating && f?.storageEnabled));
});
const isPoolSharedCaliber = computed(() => {
  if (isUsingFamilySharedStorage.value) return true;
  const f = effectiveFamilySnapshot.value;
  return Boolean(f?.member && f?.storageEnabled && f?.storageParticipating);
});
const isOrganizerPaidFromFamily = computed(() => {
  if (isMemberRole.value) return false;
  if (subscribeCapabilityItem.value?.state === "completed") return true;
  const f = effectiveFamilySnapshot.value;
  return Boolean(f?.organizer && (f?.storageEnabled || f?.storageSharedService || (Number(f?.storageBytes) || 0) >= BYTES_50GB));
});
const isTierUnknown = computed(() => {
  const ov = overview.value;
  if (!ov) return false;
  if (isOrganizerPaidFromFamily.value) return false;
  return ov.effectiveTier === "unknown" || (!ov.storage?.available && !ov.subscription?.checked && !isUsingFamilySharedStorage.value);
});
const hasActivePaidEntitlement = computed(() => {
  const ov = overview.value;
  if (!ov) return false;
  return Boolean(ov.subscription?.present || ov.effectiveTier?.startsWith("plus_") || ov.subscription?.isBundle || ov.effectiveSource === "apple_one" || ov.plans?.currentBytes >= BYTES_50GB || (Number(ov.storage?.paidBytes) || 0) >= BYTES_50GB || (Number(ov.storage?.totalBytes) || 0) >= BYTES_50GB || isUsingFamilySharedStorage.value || isOrganizerPaidFromFamily.value);
});
const isScheduledDowngradeToFree = computed(() => {
  const sub = overview.value?.subscription;
  if (!sub || !sub.present || sub.isBundle) return false;
  return Boolean((sub.autoRenewKnown && !sub.autoRenewEnabled) || sub.nextRenewalTier === "free_5gb" || sub.resumable50gb);
});
const billingStatusInfo = computed(() => resolveBillingStatusDisplay({ overview: overview.value, hasActivePaidEntitlement: hasActivePaidEntitlement.value, isUsingFamilySharedStorage: isUsingFamilySharedStorage.value, isScheduledDowngradeToFree: isScheduledDowngradeToFree.value }));
const rawRenewalDate = computed(() => {
  const ov = overview.value;
  return String(ov?.subscription?.expirationDate || ov?.subscription?.nextBillingAt || ov?.nextBillingAt || "").trim();
});
const hasExplicitRenewalDate = computed(() => Boolean(rawRenewalDate.value));
const nextBillingDisplay = computed(() => {
  void locale.value;
  const ov = overview.value;
  if (!ov) return "-";
  if (rawRenewalDate.value) {
    const formatted = /^\d{4}-\d{2}-\d{2}T/.test(rawRenewalDate.value) ? formatTime(rawRenewalDate.value, { seconds: false }) : rawRenewalDate.value;
    return tt("{date}（以 Apple 账单为准）", "{date} (see Apple receipt)", { date: formatted });
  }
  if (isUsingFamilySharedStorage.value && !ov.subscription?.present) {
    return tt("由主号统一续费", "Billed to Family Organizer");
  }
  if (!hasActivePaidEntitlement.value && !ov.subscription?.present && !isTierUnknown.value) {
    return tt("免费 5 GB，不扣费", "Free 5 GB (no charge)");
  }
  return tt("暂未提供（以账单邮件为准）", "Not provided (see receipt email)");
});
const showSameSubscriptionNotice = computed(() => isPoolSharedCaliber.value);
const sameSubscriptionNoticeText = computed(() => tt(
  "家庭成员共用同一份订阅容量，个人套餐和共享池容量不重复叠加。",
  "The plan and the family pool share one storage quota.",
));
const currentPlanTitle = computed(() => {
  const ov = overview.value;
  if (!ov) return "-";
  if (ov.effectiveSource === "apple_one" || ov.subscription?.isBundle) return "Apple One";
  if (!hasActivePaidEntitlement.value) return isTierUnknown.value ? t("accountsSec.icloudPlus.pendingSync") : t("accountsSec.icloudPlus.freeTierName");
  const bytes = ov.storage.paidBytes || effectiveFamilySnapshot.value?.storageBytes || ov.storage.totalBytes;
  const title = ov.subscription.displayName || ov.subscription.storageAmount || (bytes >= BYTES_50GB ? "iCloud+ " + formatBytes(bytes) : "iCloud+");
  return isUsingFamilySharedStorage.value ? title + " · " + t("accountsSec.icloudPlus.billingFamilyShared") : title;
});
const effectiveTierBadge = computed(() => !overview.value ? null : (isTierUnknown.value ? { type: "info", label: t("accountsSec.icloudPlus.pendingSync") } : { type: billingStatusInfo.value.type, label: `${currentPlanTitle.value} · ${billingStatusInfo.value.label}` }));
function isSubscription50GB(sub) {
  if (!sub || !sub.present || sub.isBundle || overview.value?.effectiveTier === "plus_higher") return false;
  const amt = String(sub.storageAmount || "").toUpperCase().replace(/\s+/g, "");
  if (amt) return amt === "50GB";
  const paid = Number(overview.value?.storage?.paidBytes) || 0;
  return paid === 0 || paid === BYTES_50GB;
}
const subscribeCapabilityItem = computed(() => findCapabilityItem(capabilities.value, "subscribe_50gb"));
const subscribeCapabilityBlocked = computed(() => (
  Boolean(
    capabilities.value.roleMismatch
    || !capabilities.value.canPurchasePlus
    || subscribeCapabilityItem.value?.state === "blocked",
  )
));
const canDowngradeToFree = computed(() => {
  if (isMemberRole.value || subscribeCapabilityBlocked.value) return false;
  const actions = overview.value?.availableActions || [];
  if (actions.includes("downgrade_free")) return true;
  if (overview.value?.hasServerAvailableActions) return false;
  const sub = overview.value?.subscription;
  return Boolean(isSubscription50GB(sub) && sub.autoRenewEnabled && sub.cancellable !== false && !sub.downgradeBlockedReason);
});
const canResume50GB = computed(() => {
  if (isMemberRole.value || subscribeCapabilityBlocked.value) return false;
  const actions = overview.value?.availableActions || [];
  if (actions.includes("resume_50gb")) return true;
  if (overview.value?.hasServerAvailableActions) return false;
  const sub = overview.value?.subscription;
  return Boolean(isSubscription50GB(sub) && (sub.resumable50gb || (!sub.autoRenewEnabled && sub.nextRenewalTier === "free_5gb")));
});
const unresolvedAttempts = computed(() => (overview.value?.recentAttempts || []).filter((item) => item.state === "unknown" || item.state === "verification_pending" || item.state === "pending"));
const pending = computed(() => unresolvedAttempts.value.length > 0 || pendingKeys.value.has(props.accountId));
const purchaseBlocked = computed(() => actionBlocked.value || pending.value || !props.accountEnabled);
const canStartPurchase = computed(() =>
  live.value && props.nativeAuthenticated && storeAuthenticated.value && !isMemberRole.value &&
  overview.value?.accountRole !== "member" && overview.value?.subscription.checked &&
  !subscribeCapabilityBlocked.value && !isTierUnknown.value && !canResume50GB.value &&
  !hasActivePaidEntitlement.value && paidConflict.value === null);
const purchaseNotice = computed(() => {
  if (pending.value) return tt("上次操作结果待核实，请刷新后查看。", "A previous change is awaiting verification. Refresh to check its status.");
  if (paidConflict.value !== null || hasActivePaidEntitlement.value) {
    const size = paidConflict.value ? formatBytes(paidConflict.value) : "";
    return tt("付费权益仍有效，到期前暂停新购。", "A paid plan is active. New purchases are paused until expiry.") + (size ? " · " + size : "");
  }
  if (!storeAuthenticated.value) return tt("连接商店后获取报价。", "Connect to the Store to load prices.");
  if (!live.value) return tt("请刷新余额与报价后选择套餐。", "Refresh the balance and prices to select a plan.");
  if (!canStartPurchase.value) return tt("请确认账号角色和订阅状态。", "Check the account role and subscription status.");
  return "";
});
const tiers = [
  { label: "50 GB", action: "subscribe_50gb", id: "com.apple.icloud50GB_monthly", bytes: BYTES_50GB },
  { label: "200 GB", action: "subscribe_200gb", id: "com.apple.icloud200GB_monthly", bytes: 200 * 1024 ** 3 },
  { label: "2 TB", action: "subscribe_2tb", id: "com.apple.icloud2TB_monthly", bytes: 2 * 1024 ** 4 },
];
const offers = computed(() => {
  const rev = quoteRevision.value;
  return tiers.map(({ label, action, id, bytes }) => {
    const ov = overview.value;
    const plan = live.value && !ov?.plans.error && ov?.plans.items.find(p =>
      (p._rev == null || p._rev === rev) && p.id === id && p.bytes === bytes && p.available && p.period === "month" &&
      /^[A-Z]{3}$/.test(p.currency) && Number.isSafeInteger(p.priceMinor) && p.priceMinor > 0);
    const allowed = Boolean(plan?.supportedForPurchase && ov.availableActions.includes(action) &&
      (action !== "subscribe_50gb" || canPurchasePrimary50GB({ capabilities: capabilities.value, overview: ov, plan50GB: plan })));
    const button = action === "subscribe_50gb" ? t("accountsSec.icloudPlus.buy50Btn", {}, "使用余额开通 50 GB")
      : tt("开通 {label}", "Subscribe to {label}", { label });
    return { label, action, plan, allowed, button };
  });
});
const standaloneJoin = computed(() =>
  resolveStandaloneJoinCapabilities({
    snapshot: effectiveFamilySnapshot.value,
    capabilities: capabilities.value,
  }),
);
const familyStorageSummary = computed(() => {
  const f = effectiveFamilySnapshot.value;
  if (!f) return t("accountsSec.icloudPlus.pendingSync");
  if (!f.member) {
    const pres = resolveFamilyRolePresentation({ snapshot: f, capabilities: capabilities.value });
    return pres.fullBlocked ? pres.overviewLabel : t("accountsSec.family.roleStandalone");
  }
  if (f.organizer) {
    return f.storageParticipating && f.storageEnabled
      ? tt("组织者 · 已共享 ({n}/6)", "Organizer · Sharing ({n}/6)", { n: f.membersCount || 1 })
      : tt("组织者 · 未共享 ({n}/6)", "Organizer · Not sharing ({n}/6)", { n: f.membersCount || 1 });
  }
  if (f.storageParticipating && f.storageEnabled) return t("accountsSec.family.storageSourceFamily");
  return f.storageAvailable ? tt("可切换家庭共享空间", "Shared Pool Available") : t("accountsSec.family.storageSourcePersonal");
});
const familyStorageBadgeType = computed(() => {
  const f = effectiveFamilySnapshot.value;
  if (!f) return "info";
  if (!f.member) return standaloneJoin.value.allFull ? "warning" : "info";
  if (f.storageParticipating && f.storageEnabled) return "success";
  return !f.organizer && f.storageAvailable ? "warning" : "info";
});
const canEnableOrganizerSharing = computed(() => {
  if (isMemberRole.value || !capabilities.value.canManageFamily || capabilities.value.roleMismatch) return false;
  const f = effectiveFamilySnapshot.value;
  if (f?.member && !f.organizer) return false;
  if (f?.member && f.organizer && f.storageParticipating && f.storageEnabled) return false;
  return hasActivePaidEntitlement.value && !isUsingFamilySharedStorage.value;
});
const canSwitchToSharedStorage = computed(() => {
  if (!isMemberRole.value) return false;
  const f = effectiveFamilySnapshot.value;
  if (!f || !f.member || f.organizer || !f.storageAvailable) return false;
  return !(f.storageParticipating && f.storageEnabled);
});
watch(internalBusy, (v) => emit("busy", v), { flush: "sync" });
function generateKey(prefix) {
  const rand = typeof crypto !== "undefined" && typeof crypto.randomUUID === "function" ? crypto.randomUUID() : `${Date.now()}-${Math.random().toString(16).slice(2, 10)}`;
  return `${prefix}-${props.accountId}-${rand}`;
}
const resolvedDisplayCurrency = computed(() => String(overview.value?.storefrontCurrency || overview.value?.storeSession?.currency || overview.value?.plans?.currency || "").trim().toUpperCase());
const freePlanPriceDisplay = computed(() => {
  const mo = tt("月", "mo");
  if (resolvedDisplayCurrency.value === "USD") return `$0.00 / ${mo}`;
  if (resolvedDisplayCurrency.value === "CNY") return `¥0.00 / ${mo}`;
  if (resolvedDisplayCurrency.value === "HKD") return `HK$0.00 / ${mo}`;
  return `0 / ${mo}`;
});
const DETERMINISTIC_PURCHASE_FAILURE_CODES = new Set(["APPLE_PURCHASE_REJECTED", "APPLE_STORE_REJECTED", "APPLE_SUBSCRIPTION_UNAVAILABLE", "APPLE_PLANS_UNAVAILABLE", "APPLE_UPSTREAM_UNAVAILABLE", "APPLE_STORE_EXPIRED", "NATIVE_SESSION_EXPIRED", "APPLE_PURCHASE_FAILED"]);
function isDeterministicPurchaseRejection(err) {
  const status = Number(err?.status || 0);
  const code = String(err?.code || "").toUpperCase();
  if (code.includes("UNKNOWN") || code.includes("PENDING") || code.includes("UNCONFIRMED")) return false;
  if (DETERMINISTIC_PURCHASE_FAILURE_CODES.has(code)) return true;
  return status === 400 || status === 401 || status === 403 || status === 409 || status === 422;
}
function retireFinishedIdempotencyKeys(attempts = []) {
  if (!Array.isArray(attempts) || attempts.length === 0) return;
  const terminalKeys = new Set(attempts.filter((a) => a && (a.state === "failed" || a.state === "completed")).map((a) => a.idempotencyKey).filter(Boolean));
  if (terminalKeys.has(pendingKeys.value.get(props.accountId))) pendingKeys.value.delete(props.accountId);
}
const isSharePendingSync = (item) => Boolean(item && !item.allowed && (item.status === "套餐状态待同步" || item.statusEn === "iCloud+ status pending sync" || item.statusEN === "iCloud+ status pending sync"));
const paidStateSig = (ov) => ov ? `${Boolean(ov.subscription?.present)}|${Number(ov.storage?.paidBytes) || 0}|${ov.effectiveTier || ""}` : "";
async function refreshAfterChange(refresh = true) {
  const epoch = accountEpoch;
  await loadOverview(refresh, false, true);
  if (alive && epoch === accountEpoch) pendingRefresh = true;
}
function flushPendingRefresh() {
  if (!alive || loading.value || cancelLoading.value || resumeLoading.value || subscribeLoading.value || familyActionLoading.value) return;
  if (pendingFamilyUpdate) {
    const update = pendingFamilyUpdate;
    pendingFamilyUpdate = null;
    emit("family-updated", update);
  }
  if (pendingRefresh) {
    pendingRefresh = false;
    emit("updated");
    emit("changed");
    emitApprovalChanged({ source: "icloud-plus", accountId: props.accountId });
  }
}
async function manualRefreshOverview() { await loadOverview(true, true, true); }
async function loadOverview(refresh = false, manual = false, notifyChanged = false) {
  const currentSeq = ++seq;
  live.value = false; quoteRevision.value++; loading.value = true; panelError.value = null;
  try {
    const suffix = refresh ? "?refresh=true" : "";
    const data = await apiRequest(`/accounts/${encodeURIComponent(props.accountId)}/icloud-plus/overview${suffix}`,
      { method: "GET", timeoutMs: 90_000, ...(refresh ? { bypassCache: true } : {}) });
    if (!alive || currentSeq !== seq) return;
    const raw = data?.data || data || {};
    const prevOv = overview.value;
    const res = normalizeICloudPlusOverview(raw);
    res.plans.items = (res.plans.items || []).map(p => ({ ...p, _rev: quoteRevision.value }));
    live.value = !res.cached;
    if (refresh && live.value && res.subscription.checked && (res.subscription.present || res.storage.paidBytes)) paidConflict.value = null;
    overview.value = res;
    retireFinishedIdempotencyKeys(res.recentAttempts);
    if ((refresh && (res.storage?.available || res.subscription?.checked || res.observedAt) && (manual || notifyChanged || (prevOv && paidStateSig(prevOv) !== paidStateSig(res)))) || (res.familySnapshot && props.familySnapshot && (res.familySnapshot.member !== props.familySnapshot.member || res.familySnapshot.storageAvailable !== props.familySnapshot.storageAvailable || res.familySnapshot.storageParticipating !== props.familySnapshot.storageParticipating))) pendingRefresh = true;
    if (manual) {
      const fb = resolveManualRefreshFeedback(res);
      if (fb.type === "error") ElMessage.error(fb.message);
      else if (fb.type === "warning") ElMessage.warning(fb.message);
      else if (fb.type === "info") ElMessage.info(fb.message);
      else ElMessage.success(fb.message);
    }
  } catch (err) {
    if (alive && currentSeq === seq) {
      panelError.value = err;
      if (manual) ElMessage.error(err?.message || tt("刷新套餐与存储失败", "Failed to refresh plan and storage"));
    }
  } finally {
    if (alive && currentSeq === seq) { loading.value = false; flushPendingRefresh(); }
  }
}
async function handleEnableStorageSharing() {
  const epoch = accountEpoch;
  if (familyActionLoading.value || actionBlocked.value) return;
  try {
    await ElMessageBox.confirm(tt("为当前主号开启 iCloud+ 家庭存储共享（未建组时自动创建，保持购买与位置共享关闭）？", "Enable iCloud+ Family Storage Sharing on this primary account?"), t("accountsSec.family.shareStorageBtn"), { type: "info" });
  } catch (err) {
    if (confirmationCancelled(err)) return;
    throw err;
  }
  if (!alive || epoch !== accountEpoch || actionBlocked.value) return;
  familyActionLoading.value = "share"; panelError.value = null;
  try {
    const familyStatus = await enableAccountFamilyStorageSharing(props.accountId, props.csrfToken);
    if (!alive || epoch !== accountEpoch) return;
    ElMessage.success(tt("已开启家庭存储共享", "Family storage sharing enabled"));
    pendingFamilyUpdate = familyStatus;
    await refreshAfterChange();
  } catch (err) {
    if (alive && epoch === accountEpoch) panelError.value = err;
  } finally {
    if (alive && epoch === accountEpoch) { familyActionLoading.value = ""; flushPendingRefresh(); }
  }
}
async function handleSwitchMemberStorageSource(targetSource) {
  const epoch = accountEpoch;
  if (familyActionLoading.value || actionBlocked.value || !props.accountEnabled || !props.nativeAuthenticated) return;
  const toFree = targetSource === "personal_free";
  try {
    await ElMessageBox.confirm(
      toFree
        ? tt(
            "将该子号切回个人免费 5 GB 空间（不会移出家庭组），确认吗？",
            "Switch this member back to Personal Free 5 GB (stays in the family group). Continue?",
          )
        : tt(
            "将该子号切换为使用家庭共享空间，确认吗？",
            "Switch this member to the family shared storage plan. Continue?",
          ),
      toFree ? tt("切回个人免费 5 GB", "Switch to Personal Free 5 GB") : tt("切换使用家庭共享", "Switch to Family Shared"),
      { type: toFree ? "warning" : "info" },
    );
  } catch (err) {
    if (confirmationCancelled(err)) return;
    throw err;
  }
  if (!alive || epoch !== accountEpoch || actionBlocked.value) return;
  familyActionLoading.value = toFree ? "leave" : "join"; panelError.value = null;
  try {
    const familyStatus = await updateAccountFamilyStorageSource(
      props.accountId,
      { storage_source: targetSource },
      props.csrfToken,
    );
    if (!alive || epoch !== accountEpoch) return;
    ElMessage.success(
      toFree
        ? tt("已切回个人免费 5 GB 存储", "Switched to Personal Free 5 GB")
        : t("accountsSec.family.storageSourceSaved"),
    );
    pendingFamilyUpdate = familyStatus;
    await refreshAfterChange();
  } catch (err) {
    if (alive && epoch === accountEpoch) panelError.value = err;
  } finally {
    if (alive && epoch === accountEpoch) { familyActionLoading.value = ""; flushPendingRefresh(); }
  }
}
async function submitSubscribe(plan, version) {
  if (!alive || purchaseBlocked.value || !canStartPurchase.value ||
      !offers.value.some(o => o.allowed && o.plan === plan)) return;
  const epoch = accountEpoch, id = props.accountId, key = generateKey("sub");
  subscribeLoading.value = true; panelError.value = null; pendingKeys.value.set(id, key);
  try {
    const attempt = await subscribeAccountICloudPlus(id, {
      idempotency_key: key, offer_name: plan.id, currency: plan.currency,
      price_minor: plan.priceMinor, confirm_recurring: true,
      ...(version ? { expected_terms_version: version } : {}),
    }, props.csrfToken);
    if (attempt.state === "failed" || attempt.state === "completed") pendingKeys.value.delete(id);
    if (!alive || epoch !== accountEpoch) return;
    if (attempt.state === "completed") {
      paidConflict.value = plan.bytes;
      ElMessage.success(tt("iCloud+ 已开通", "iCloud+ subscribed"));
    } else if (attempt.state === "failed") {
      const failErr = { message: attempt.errorMessage || tt("开通未成功", "Subscription failed"), code: attempt.errorCode || "APPLE_PURCHASE_FAILED" };
      ElMessage.error(failErr.message);
      await refreshAfterChange();
      if (!alive || epoch !== accountEpoch) return;
      if (!panelError.value) panelError.value = failErr; return { keepOpen: true, error: failErr };
    } else ElMessage.warning(tt("请求已提交，请刷新确认状态", "Request submitted. Refresh to verify."));
    await refreshAfterChange();
  } catch (err) {
    if (isDeterministicPurchaseRejection(err) && !["unknown", "verification_pending", "pending"].includes(err.details?.state)) pendingKeys.value.delete(id);
    if (!alive || epoch !== accountEpoch) return;
    if (err.status === 409 && err.details?.storage_bytes != null) { paidConflict.value = Number(err.details.storage_bytes) || 0; return; }
    const next = String(err.details?.terms_version ?? "");
    if (err.status === 409 && /^\d{1,16}$/.test(next)) return next;
    if (err?.code === "APPLE_PURCHASE_PRICE_CHANGED") {
      ElMessage.error(err?.message || tt("套餐价格已变化，请确认最新报价", "Plan price changed. Please review the latest price."));
      await refreshAfterChange();
      if (!alive || epoch !== accountEpoch) return;
      if (!panelError.value) panelError.value = err; return { keepOpen: true, error: err, stale: true };
    }
    if (dialogs.value?.shouldFallbackToManualPassword(err) || err.code === "STORE_SESSION_REQUIRED") { dialogs.value?.openStoreLoginDialog(); return; }
    panelError.value = err;
    ElMessage.error(err?.message || tt("开通请求未完成，请查看详情", "Subscription failed. Check details."));
    return { keepOpen: true, error: err };
  } finally {
    if (alive && epoch === accountEpoch) { subscribeLoading.value = false; flushPendingRefresh(); }
  }
}
async function changeAutoRenew(resume) {
  const epoch = accountEpoch;
  const id = props.accountId;
  const allowed = resume ? canResume50GB : canDowngradeToFree;
  if (confirmModalLock || purchaseBlocked.value || !allowed.value) return;
  confirmModalLock = true;
  try {
    await ElMessageBox.confirm(
      resume ? tt("确认恢复 iCloud+ 50 GB 按月自动续费？", "Resume iCloud+ 50 GB monthly auto-renewal?")
        : tt("关闭当前套餐自动续费，到期后恢复免费 5 GB。确认切换？", "Turn off auto-renewal and return to Free 5 GB at the end of this cycle?"),
      t(resume ? "accountsSec.icloudPlus.resume50Btn" : "accountsSec.icloudPlus.downgradeFreeBtn"),
      { type: resume ? "info" : "warning" },
    );
  } catch (err) {
    if (confirmationCancelled(err)) return;
    throw err;
  } finally {
    if (epoch === accountEpoch) confirmModalLock = false;
  }
  if (!alive || epoch !== accountEpoch || purchaseBlocked.value || !allowed.value) return;
  const busy = resume ? resumeLoading : cancelLoading;
  const key = generateKey(resume ? "resume" : "cancel");
  pendingKeys.value.set(id, key);
  busy.value = true;
  panelError.value = null;
  try {
    const res = resume
      ? await resumeAccountICloudPlusAutoRenew(id, { idempotency_key: key, confirm_recurring: true }, props.csrfToken)
      : await cancelAccountICloudPlusAutoRenew(id, { idempotency_key: key, confirm_cancel: true }, props.csrfToken);
    const completed = res.resumed || res.cancelled || res.state === "completed";
    if (completed || res.state === "failed") pendingKeys.value.delete(id);
    if (!alive || epoch !== accountEpoch) return;
    if (completed) ElMessage.success(resume ? tt("已恢复 50 GB 自动续费", "50 GB auto-renewal resumed")
      : tt("已设到期切回免费 5 GB", "Scheduled downgrade to Free 5 GB"));
    else if (res.state === "failed") ElMessage.error(res.errorMessage || tt("操作失败", "Operation failed"));
    else ElMessage.warning(tt("变更已提交，请刷新确认", "Change submitted. Refresh to verify."));
    await refreshAfterChange();
  } catch (err) {
    if (isDeterministicPurchaseRejection(err)) pendingKeys.value.delete(id);
    if (!alive || epoch !== accountEpoch) return;
    if (dialogs.value?.shouldFallbackToManualPassword(err) || err.code === "STORE_SESSION_REQUIRED") {
      dialogs.value?.openStoreLoginDialog();
    } else panelError.value = err;
  } finally {
    if (alive && epoch === accountEpoch) { busy.value = false; flushPendingRefresh(); }
  }
}
watch([() => props.accountId, () => props.accountRole], () => {
  accountEpoch++; overview.value = null; paidConflict.value = null;
  confirmModalLock = cancelLoading.value = resumeLoading.value = subscribeLoading.value = false;
  familyActionLoading.value = "";
  pendingRefresh = false; pendingFamilyUpdate = null;
  const forceRefresh = Boolean(props.refreshSeq > 0 && props.nativeAuthenticated);
  loadOverview(forceRefresh, false, forceRefresh);
}, { immediate: true, flush: "sync" });
watch(() => props.refreshSeq, (next, prev) => {
  if (next > 0 && next !== prev && props.accountId && props.nativeAuthenticated) void loadOverview(true, false, true);
});
onBeforeUnmount(() => { alive = false; });
</script>

<style scoped>
.icloud-plus-panel { display: grid; gap: 12px; padding: 16px; border-radius: 18px; }
.icloud-plus-panel__risk-notices { display: grid; gap: 8px; }
.icloud-plus-panel__notice-body { display: flex; align-items: center; justify-content: space-between; flex-wrap: wrap; gap: 8px 12px; }
.icloud-plus-panel__strip, .icloud-plus-panel__section-head, .icloud-plus-panel__card-head { display: flex; flex-wrap: wrap; align-items: center; justify-content: space-between; gap: 8px 12px; }
.icloud-plus-panel__tags, .icloud-plus-panel__actions { display: flex; flex-wrap: wrap; gap: 6px; align-items: center; }
.icloud-plus-panel__tags { min-width: 0; max-width: 100%; }
.icloud-plus-panel__balance-tag { max-width: 100%; height: auto; white-space: normal; line-height: 1.35; font-variant-numeric: tabular-nums; overflow-wrap: anywhere; }
.icloud-plus-panel__balance-tag :deep(.el-tag__content) { min-width: 0; white-space: normal; }
.icloud-plus-panel__balance { font-variant-numeric: tabular-nums; overflow-wrap: anywhere; }
.icloud-plus-panel__non-additive-notice { display: flex; flex-wrap: wrap; align-items: center; gap: 8px; padding: 12px 16px; border-radius: 16px; font-size: 12.5px; color: var(--text-secondary); }
.icloud-plus-panel__grid { display: grid; grid-template-columns: repeat(2, minmax(0, 1fr)); gap: 12px; }
.icloud-plus-panel__card, .icloud-plus-panel__section { border-radius: 16px; padding: 16px; display: grid; gap: 10px; }
.icloud-plus-panel__card h4, .icloud-plus-panel__section h4 { margin: 0; font-size: 14px; font-weight: 650; }
.icloud-plus-panel__kv { margin: 0; display: grid; grid-template-columns: repeat(2, minmax(0, 1fr)); gap: 8px 14px; }
.icloud-plus-panel__kv dt { font-size: 11.5px; color: var(--text-muted); }
.icloud-plus-panel__kv dd { margin: 2px 0 0; font-size: 13px; line-height: 1.4; }
.icloud-plus-panel__warn-tip { padding: 10px 12px; border-radius: 12px; font-size: 12px; color: var(--el-color-warning-dark-2); background: var(--el-color-warning-light-9); }
.icloud-plus-panel__plans { display: grid; grid-template-columns: repeat(2, minmax(0, 1fr)); gap: 12px; }
.icloud-plus-panel__plan-card { display: flex; flex-direction: column; justify-content: space-between; gap: 10px; padding: 16px; border-radius: 16px; }
.icloud-plus-panel__plan-card.is-active { border-color: var(--primary); background: var(--primary-soft); }
.icloud-plus-panel__plan-card.is-scheduled { border-color: var(--el-color-warning-light-5); }
.icloud-plus-panel__plan-title-row { display: flex; align-items: baseline; justify-content: space-between; gap: 8px; }
.icloud-plus-panel__plan-title-row strong { font-size: 14.5px; }
.icloud-plus-panel__plan-price { font-size: 13px; font-weight: 650; color: var(--primary); }
.icloud-plus-panel__plan-info p { margin-top: 4px; }
.icloud-plus-panel__plan-cta { display: flex; align-items: center; justify-content: flex-end; }
.icloud-plus-panel__cap-grid { display: grid; grid-template-columns: repeat(2, minmax(0, 1fr)); gap: 10px; }
.icloud-plus-panel__cap-card { display: flex; flex-direction: column; justify-content: space-between; gap: 8px; padding: 12px 14px; border-radius: 12px; }
.icloud-plus-panel__cap-card.is-disabled { opacity: 0.72; }
.icloud-plus-panel__cap-top { display: flex; flex-wrap: wrap; align-items: center; justify-content: space-between; gap: 6px 8px; }
.icloud-plus-panel__cap-reason { margin: 0; font-size: 12px; line-height: 1.45; }
.icloud-plus-panel__cap-cta { display: flex; flex-wrap: wrap; justify-content: flex-end; gap: 6px; }
@media (max-width: 820px) {
  .icloud-plus-panel__grid, .icloud-plus-panel__plans, .icloud-plus-panel__cap-grid { grid-template-columns: minmax(0, 1fr); }
}
@media (max-width: 560px) {
  .icloud-plus-panel__kv { grid-template-columns: minmax(0, 1fr); }
}
</style>
