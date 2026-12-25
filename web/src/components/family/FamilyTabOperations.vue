<template>
  <div>
    <el-alert
      v-if="capabilities.roleMismatch && roleNoticeText"
      class="family-ops-role-alert"
      type="warning"
      :closable="false"
      show-icon
      :title="roleNoticeText"
    />

    <!-- 按保存角色分流的能力矩阵（primary: 四项完整能力与完成态；member: 仅免费/家庭共享两项） -->
    <section
      class="family-ops-card family-ops-capabilities lg-crystal-subrow"
      :data-saved-role="capabilities.savedRole"
      :aria-label="isMemberRole ? tt('子号存储空间来源', 'Member Storage Source') : tt('主号家庭与订阅能力', 'Primary Account Family Capabilities')"
    >
      <div class="family-ops-capabilities__head">
        <strong class="family-ops-capabilities__title">
          {{
            isMemberRole
              ? t("accountsSec.family.storageSourceTitle", {}, "存储空间来源")
              : tt("主号家庭与共享能力", "Primary Family & Sharing Capabilities")
          }}
        </strong>
        <div class="family-ops-capabilities__meta">
          <el-tag size="small" :type="isMemberRole ? 'warning' : 'primary'" effect="plain" disable-transitions>
            {{ isMemberRole ? tt("保存角色：子号", "Role: Member") : tt("保存角色：主号", "Role: Primary") }}
          </el-tag>
          <el-tag
            v-if="!isMemberRole && capabilities.appleRole === 'organizer'"
            size="small"
            :type="capabilities.familyFull ? 'warning' : 'success'"
            effect="plain"
            disable-transitions
          >
            {{
              capabilities.familyFull
                ? tt("家庭成员已满 {n}/{max}", "Family Full ({n}/{max})", { n: capabilities.memberCount, max: capabilities.memberLimit })
                : tt("家庭成员 {n}/{max}", "Members {n}/{max}", { n: capabilities.memberCount, max: capabilities.memberLimit })
            }}
          </el-tag>
          <el-tag
            v-else-if="standaloneJoin.allFull"
            size="small"
            type="warning"
            effect="plain"
            disable-transitions
          >
            {{ tt("现有家庭组已满 6/6", "Family Groups Full (6/6)") }}
          </el-tag>
        </div>
      </div>

      <div class="family-ops-cap-grid family-ops-cap-grid--compact" :class="isMemberRole ? 'family-ops-cap-grid--member' : 'family-ops-cap-grid--primary'">
        <article
          v-for="item in capabilities.items"
          :key="item.key"
          class="family-ops-cap-item family-ops-cap-item--compact lg-crystal-subrow"
          :class="[`is-${item.state}`, { 'lg-completed-item': item.state === 'completed', 'is-disabled': !item.allowed && item.state !== 'completed' && item.state !== 'active' }]"
          :data-cap-key="item.key"
          :data-cap-state="item.state"
        >
          <div class="family-ops-cap-item__main">
            <div class="family-ops-cap-item__top">
              <strong class="family-ops-cap-item__label">{{ pickCapabilityText(item.label, item.labelEn) }}</strong>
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
            <div class="family-ops-cap-item__cta">
              <template v-if="item.key === 'subscribe_50gb'">
                <el-button
                  v-if="item.allowed"
                  type="primary"
                  size="small"
                  :disabled="actionsBlocked || !accountEnabled"
                  @click="$emit('open-icloud-plus')"
                >
                  {{ tt("前往 iCloud+ 开通", "Open iCloud+ Plan") }}
                </el-button>
              </template>
              <template v-else-if="item.key === 'create_family'">
                <el-button
                  v-if="item.allowed"
                  type="primary"
                  size="small"
                  :loading="mutationLoading === 'create'"
                  :disabled="actionsBlocked || !accountEnabled || !nativeAuthenticated"
                  @click="$emit('create-family')"
                >
                  {{ t("accountsSec.family.createFamilyBtn") }}
                </el-button>
              </template>
              <template v-else-if="item.key === 'share_storage'">
                <el-button
                  v-if="item.allowed"
                  type="success"
                  size="small"
                  :loading="mutationLoading === 'share'"
                  :disabled="actionsBlocked || !accountEnabled || !nativeAuthenticated"
                  @click="$emit('share-storage')"
                >
                  {{ snapshot?.member ? t("accountsSec.family.shareStorageBtn") : tt("创建家庭并开启共享", "Create & Share Storage") }}
                </el-button>
                <el-button
                  v-else-if="isShareStoragePendingSync(item)"
                  type="primary"
                  plain
                  size="small"
                  :disabled="actionsBlocked || !accountEnabled"
                  @click="$emit('open-icloud-plus', { refresh: true })"
                >
                  {{ tt("刷新套餐状态", "Refresh iCloud+ Status") }}
                </el-button>
                <el-button
                  v-else-if="isShareStorageNeedsPlan(item)"
                  type="primary"
                  plain
                  size="small"
                  :disabled="actionsBlocked || !accountEnabled"
                  @click="$emit('open-icloud-plus')"
                >
                  {{ tt("前往开通", "Go to Subscribe") }}
                </el-button>
              </template>
              <template v-else-if="item.key === 'add_member'">
                <el-button
                  v-if="item.allowed"
                  type="primary"
                  plain
                  size="small"
                  :disabled="actionsBlocked || !accountEnabled || !nativeAuthenticated"
                  @click="$emit('open-add-member')"
                >
                  {{ t("accountsSec.family.addPoolMemberBtn") }}
                </el-button>
                <el-button
                  v-else-if="capabilities.familyFull"
                  size="small"
                  plain
                  disabled
                >
                  {{ tt("成员已满 {n}/{max}", "Full {n}/{max}", { n: capabilities.memberCount, max: capabilities.memberLimit }) }}
                </el-button>
              </template>
              <template v-else-if="item.key === 'use_family_shared_storage'">
                <el-button
                  v-if="item.allowed"
                  type="success"
                  size="small"
                  :loading="storageSourceSavingTarget === 'family_shared' || mutationLoading === 'join'"
                  :disabled="actionsBlocked || Boolean(storageSourceSavingTarget) || !accountEnabled || !nativeAuthenticated"
                  @click="handleUseFamilyShared"
                >
                  {{ tt("切换使用家庭共享", "Switch to Family Shared") }}
                </el-button>
                <el-button
                  v-else-if="item.state === 'disabled' || item.state === 'blocked'"
                  size="small"
                  plain
                  disabled
                >
                  {{ pickCapabilityText(item.status, item.statusEn) }}
                </el-button>
              </template>
              <template v-else-if="item.key === 'use_free_storage'">
                <el-button
                  v-if="item.allowed"
                  type="warning"
                  plain
                  size="small"
                  :loading="storageSourceSavingTarget === 'personal_free'"
                  :disabled="actionsBlocked || Boolean(storageSourceSavingTarget) || !accountEnabled || !nativeAuthenticated"
                  @click="handleUsePersonalFree"
                >
                  {{ tt("切回个人免费 5 GB", "Switch to Personal Free 5 GB") }}
                </el-button>
                <el-button
                  v-else-if="item.state === 'disabled' || item.state === 'blocked' || item.state === 'unsupported'"
                  size="small"
                  plain
                  disabled
                >
                  {{ pickCapabilityText(item.status, item.statusEn) }}
                </el-button>
              </template>
            </div>
          </div>
          <p v-if="item.reason || item.reasonEn" class="field-help family-ops-cap-item__reason">
            {{ pickCapabilityText(item.reason, item.reasonEn) }}
          </p>
        </article>
      </div>
    </section>

    <!-- 角色化附加运维操作栏 -->
    <div v-if="showSecondaryMutations" class="family-ops-card family-ops-mutations lg-crystal-subrow">
      <template v-if="!isMemberRole && isOrganizer && !capabilities.roleMismatch">
        <el-button
          size="small"
          plain
          :disabled="actionsBlocked || capabilities.familyFull"
          :title="capabilities.familyFull ? tt('家庭成员已满 6/6，请先移出成员腾位', 'Family is full (6/6); remove a member first') : ''"
          @click="$emit('open-invite')"
        >
          {{ t("accountsSec.family.inviteEmailBtn") }}
        </el-button>
        <el-button
          type="danger"
          plain
          size="small"
          :disabled="actionsBlocked || !accountEnabled || !nativeAuthenticated"
          :title="!accountEnabled ? tt('账号已停用，无法移出成员', 'Account is disabled; members cannot be removed') : (!nativeAuthenticated ? tt('请先登录原生设备后再移出成员', 'Sign in on the native device before removing members') : '')"
          @click="$emit('open-remove')"
        >
          {{ tt("按邮箱移出成员", "Remove by Email") }}
        </el-button>
      </template>
      <template v-if="isMemberRole && !snapshot?.member && !capabilities.roleMismatch">
        <el-button
          type="primary"
          size="small"
          :disabled="actionsBlocked || standaloneJoin.joinDisabled"
          :title="standaloneJoin.joinReason"
          @click="$emit('open-join-organizer')"
        >
          {{
            standaloneJoin.allFull
              ? tt("加入已有主号家庭组（已满 6/6）", "Join Primary Family (Full 6/6)")
              : t("accountsSec.family.joinOrganizerBtn")
          }}
        </el-button>
        <el-button
          size="small"
          plain
          :disabled="actionsBlocked || standaloneJoin.acceptDisabled"
          :title="standaloneJoin.acceptReason"
          @click="$emit('open-accept-invite')"
        >
          {{
            standaloneJoin.acceptExternalOnly
              ? tt("接受外部家庭邀请", "Accept External Invite")
              : t("accountsSec.family.acceptInviteBtn")
          }}
        </el-button>
        <p v-if="standaloneJoin.joinDisabled && standaloneJoin.joinReason" class="field-help family-ops-mutations__note">
          {{ standaloneJoin.joinReason }}
          <template v-if="standaloneJoin.acceptExternalOnly">
            {{ tt("（若持有其他外部家庭邀请码，仍可手动输入接受。）", " (External Apple family invite codes can still be entered manually.)") }}
          </template>
        </p>
      </template>
      <template v-if="isMemberRole && snapshot?.member && !isOrganizer && !capabilities.roleMismatch">
        <el-button
          type="danger"
          plain
          size="small"
          :loading="mutationLoading === 'leave'"
          :disabled="actionsBlocked || !accountEnabled || !nativeAuthenticated"
          :title="!accountEnabled ? tt('账号已停用，无法退出家庭组', 'Account is disabled; it cannot leave the family') : (!nativeAuthenticated ? tt('请先登录原生设备后再退出家庭组', 'Sign in on the native device before leaving the family') : '')"
          @click="$emit('leave-family')"
        >
          {{ tt("退出家庭组", "Leave Family Group") }}
        </el-button>
        <p class="field-help family-ops-mutations__note">
          {{
            tt(
              "退出整个 Apple 家庭共享组并停止使用家庭共享 iCloud+ 存储（12 个月内最多切换两次）；如仅需改用 5 GB 免费空间请使用上方「切回个人免费 5 GB」。",
              "Leaves the entire Apple Family Sharing group and stops shared iCloud+ storage (at most twice per 12 months). To keep membership and switch storage only, use \"Switch to Personal Free 5 GB\" above.",
            )
          }}
        </p>
      </template>
    </div>

    <slot />

    <!-- 待处理站内邀请 -->
    <section v-if="invitations.length > 0" class="family-ops-card family-ops-invitations lg-crystal-subrow">
      <strong>{{ tt("待处理家庭邀请（15 分钟有效）", "Pending Family Invitations (15 min TTL)") }}</strong>
      <div v-for="inv in invitations" :key="inv.invitationId" class="family-ops-inv-row lg-crystal-subrow">
        <div>
          <span>{{ inv.organizerEmail || `#${inv.organizerAccountId}` }}</span>
          <span> → </span>
          <strong>{{ inv.targetEmail || `#${inv.targetAccountId}` }}</strong>
          <span class="field-help" style="margin-left: 8px">{{ formatTime(inv.expiresAt, { seconds: true }) }}</span>
        </div>
        <div>
          <el-button
            v-if="String(inv.targetAccountId) === String(accountId) && inv.status === 'pending'"
            type="primary"
            size="small"
            :loading="acceptingId === inv.invitationId"
            :disabled="actionsBlocked || !nativeAuthenticated"
            @click="acceptStoredInvitation(inv)"
          >
            {{ t("accountsSec.family.acceptInviteBtn") }}
          </el-button>
          <el-tag v-else size="small" type="info" effect="plain">{{ inv.status }}</el-tag>
        </div>
      </div>
    </section>

    <details class="settings-disclosure">
      <summary>{{ tt("家庭共享属性与会话选项", "Sharing Options & Device Session") }}</summary>
      <dl class="detail-grid" style="margin-bottom: 10px">
        <div v-if="snapshot">
          <dt>{{ tt("购买项目共享", "Purchase Sharing") }}</dt>
          <dd>{{ formatTriState(snapshot.purchaseSharingKnown, snapshot.purchaseSharingEnabled) }}</dd>
        </div>
        <div v-if="snapshot">
          <dt>{{ tt("位置共享", "Location Sharing") }}</dt>
          <dd>{{ formatTriState(snapshot.locationSharingKnown, snapshot.locationSharingEnabled) }}</dd>
        </div>
        <div>
          <dt>{{ tt("最近会话校验", "Last Session Check") }}</dt>
          <dd>{{ formatTime(nativeAuth?.lastValidatedAt || nativeAuth?.authenticatedAt, { seconds: true }) }}</dd>
        </div>
        <div v-if="snapshot?.lastErrorCode || nativeAuth?.lastErrorCode">
          <dt>{{ tt("状态码", "Status Code") }}</dt>
          <dd><code>{{ snapshot?.lastErrorCode || nativeAuth?.lastErrorCode }}</code></dd>
        </div>
      </dl>
      <div v-if="canLogoutNative">
        <el-button size="small" plain :loading="logoutLoading" :disabled="actionsBlocked" @click="$emit('logout-native')">
          {{ t("accountsSec.family.nativeLogoutBtn") }}
        </el-button>
      </div>
    </details>
  </div>
</template>

<script setup>
import { ElMessage, ElMessageBox } from "element-plus";
import { computed, ref, watch } from "vue";
import { acceptAccountFamilyInvitation, updateAccountFamilyStorageSource } from "../../api/admin.js";
import { useI18n } from "../../i18n/index.js";
import { useCompletionShimmer } from "../../utils/completionState.js";
import { confirmationCancelled } from "../../utils/feedback.js";
import { formatTime } from "../../utils/format.js";
import CompletionBadge from "../common/CompletionBadge.vue";
import {
  capabilityTagType,
  normalizeSavedRole,
  pickCapabilityText,
  resolveAccountFamilyCapabilities,
  resolveStandaloneJoinCapabilities,
} from "./familyCapabilities.js";

const props = defineProps({
  accountId: { type: [Number, String], required: true },
  accountRole: { type: String, default: "primary" },
  accountEnabled: { type: Boolean, default: true },
  csrfToken: { type: String, default: "" },
  nativeAuthenticated: { type: Boolean, default: false },
  nativeAuth: { type: Object, default: null },
  familyState: { type: Object, default: null },
  snapshot: { type: Object, default: null },
  invitations: { type: Array, default: () => [] },
  actionsBlocked: { type: Boolean, default: false },
  mutationLoading: { type: String, default: "" },
  logoutLoading: { type: Boolean, default: false },
  canLogoutNative: { type: Boolean, default: false },
  isOrganizer: { type: Boolean, default: false },
  canCreateFamily: { type: Boolean, default: false },
  canShareStorage: { type: Boolean, default: false },
  canJoinStorage: { type: Boolean, default: false },
});

const emit = defineEmits([
  "create-family",
  "share-storage",
  "join-storage",
  "open-icloud-plus",
  "open-add-member",
  "open-invite",
  "open-remove",
  "open-join-organizer",
  "open-accept-invite",
  "leave-family",
  "logout-native",
  "family-updated",
  "reload",
  "error",
]);

const { t, tt } = useI18n();
const storageSourceSavingTarget = ref("");
const acceptingId = ref("");

const capabilities = computed(() =>
  resolveAccountFamilyCapabilities({
    accountRole: props.accountRole,
    snapshot: props.snapshot,
    nativeAuthenticated: props.nativeAuthenticated,
    serverCapabilities: props.familyState?.capabilities || null,
  }),
);
const capCompletionShimmer = useCompletionShimmer();
watch(
  () => (capabilities.value?.items || []).map((item) => ({ key: item.key, completed: item.state === "completed" })),
  (entries) => capCompletionShimmer.observe(entries),
  { immediate: true },
);

const isMemberRole = computed(() => normalizeSavedRole(capabilities.value.savedRole) === "member");
const standaloneJoin = computed(() =>
  resolveStandaloneJoinCapabilities({
    snapshot: props.snapshot,
    capabilities: capabilities.value,
    invitations: props.invitations,
  }),
);
const roleNoticeText = computed(() =>
  pickCapabilityText(capabilities.value.roleNotice, capabilities.value.roleNoticeEn),
);

const showSecondaryMutations = computed(() => {
  if (!props.nativeAuthenticated || !props.accountEnabled || capabilities.value.roleMismatch) return false;
  if (!isMemberRole.value) return Boolean(props.isOrganizer);
  return Boolean(!props.snapshot?.member || !props.isOrganizer);
});

function formatTriState(known, enabled) {
  if (!known) return tt("未知", "Unknown");
  return enabled ? tt("已开启", "Enabled") : tt("已关闭", "Disabled");
}

function isShareStoragePendingSync(item) {
  return Boolean(
    item &&
      !item.allowed &&
      (item.status === "套餐状态待同步" ||
        item.statusEn === "iCloud+ status pending sync" ||
        item.statusEN === "iCloud+ status pending sync"),
  );
}

function isShareStorageNeedsPlan(item) {
  return Boolean(
    item &&
      !item.allowed &&
      item.state === "disabled" &&
      !isShareStoragePendingSync(item) &&
      /开通\s*50\s*GB|50\s*GB/i.test(`${item.status || ""} ${item.statusEn || ""}`),
  );
}

async function switchStorageSource(targetSource) {
  if (storageSourceSavingTarget.value || props.actionsBlocked || !props.accountEnabled || !props.nativeAuthenticated) return;
  const targetAccountId = Number(props.accountId);
  if (!Number.isFinite(targetAccountId) || targetAccountId <= 0) return;
  const toFree = targetSource === "personal_free";
  try {
    await ElMessageBox.confirm(
      toFree
        ? tt(
            "将向 Apple 发送退出家庭共享存储请求，把该子号切回账号自带的个人免费 5 GB 空间（不会移出家庭组）。确认切换？",
            "This sends Apple's LEAVE_FAMILY_SHARING request to switch this member back to Personal Free 5 GB (without leaving the family group). Continue?",
          )
        : tt(
            "将向 Apple 发送加入家庭共享存储请求，把该子号切换至家庭组 50 GB 共享订阅。确认切换？",
            "This sends Apple's JOIN_FAMILY request to switch this member to the family 50 GB shared storage plan. Continue?",
          ),
      toFree ? tt("切回个人免费 5 GB", "Switch to Personal Free 5 GB") : tt("切换使用家庭共享", "Switch to Family Shared"),
      { type: toFree ? "warning" : "info" },
    );
  } catch (err) {
    if (confirmationCancelled(err)) return;
    throw err;
  }
  if (Number(props.accountId) !== targetAccountId || props.actionsBlocked || !props.accountEnabled || !props.nativeAuthenticated) {
    return;
  }
  storageSourceSavingTarget.value = targetSource;
  try {
    const result = await updateAccountFamilyStorageSource(
      targetAccountId,
      { storage_source: targetSource },
      props.csrfToken,
    );
    if (Number(props.accountId) !== targetAccountId) return;
    if (result?.snapshot) emit("family-updated", result);
    else emit("reload");
    ElMessage.success(
      toFree
        ? tt("已切回个人免费 5 GB 存储", "Switched to Personal Free 5 GB")
        : t("accountsSec.family.storageSourceSaved"),
    );
  } catch (err) {
    if (Number(props.accountId) === targetAccountId) emit("error", err);
  } finally {
    storageSourceSavingTarget.value = "";
  }
}

async function handleUseFamilyShared() {
  return switchStorageSource("family_shared");
}

async function handleUsePersonalFree() {
  return switchStorageSource("personal_free");
}

async function acceptStoredInvitation(inv) {
  if (acceptingId.value) return;
  const targetAccountId = Number(props.accountId);
  if (!Number.isFinite(targetAccountId) || targetAccountId <= 0) return;
  acceptingId.value = inv.invitationId;
  try {
    const result = await acceptAccountFamilyInvitation(
      targetAccountId,
      { invitation_id: inv.invitationId },
      props.csrfToken,
    );
    if (Number(props.accountId) !== targetAccountId) return;
    emit("family-updated", result);
    emit("reload");
    ElMessage.success(tt("已接受家庭邀请", "Family invitation accepted"));
  } catch (err) {
    if (Number(props.accountId) === targetAccountId) emit("error", err);
  } finally {
    acceptingId.value = "";
  }
}
</script>

<style scoped>
.family-ops-role-alert {
  margin-top: 8px;
}
.family-ops-card {
  margin-top: 8px;
  padding: 10px 12px;
  border-radius: 14px;
}
.family-ops-capabilities {
  display: grid;
  gap: 8px;
}
.family-ops-capabilities__head {
  display: flex;
  flex-wrap: wrap;
  align-items: center;
  justify-content: space-between;
  gap: 6px 10px;
}
.family-ops-capabilities__title {
  font-size: 13.5px;
  color: var(--text);
}
.family-ops-capabilities__meta {
  display: flex;
  flex-wrap: wrap;
  align-items: center;
  gap: 6px;
}
.family-ops-cap-grid {
  display: grid;
  gap: 6px;
}
.family-ops-cap-grid--primary,
.family-ops-cap-grid--member {
  grid-template-columns: repeat(2, minmax(0, 1fr));
}
.family-ops-cap-item {
  display: flex;
  flex-direction: column;
  gap: 4px;
  padding: 8px 10px;
  border-radius: 10px;
  min-width: 0;
}
.family-ops-cap-item.is-disabled {
  opacity: 0.72;
}
.family-ops-cap-item__main {
  display: flex;
  flex-wrap: wrap;
  align-items: center;
  justify-content: space-between;
  gap: 6px 8px;
  min-width: 0;
}
.family-ops-cap-item__top {
  display: flex;
  flex-wrap: wrap;
  align-items: center;
  gap: 6px;
  min-width: 0;
}
.family-ops-cap-item__label {
  font-size: 13px;
  color: var(--text);
}
.family-ops-cap-item__reason {
  margin: 0;
  font-size: 11.5px;
  line-height: 1.38;
  overflow-wrap: anywhere;
}
.family-ops-cap-item__cta {
  display: inline-flex;
  flex-wrap: wrap;
  justify-content: flex-end;
  gap: 6px;
  flex: 0 0 auto;
}
.family-ops-mutations {
  display: flex;
  flex-wrap: wrap;
  align-items: center;
  gap: 6px 8px;
}
.family-ops-mutations__note {
  flex: 1 1 100%;
  margin: 2px 0 0;
  font-size: 11.5px;
  line-height: 1.4;
}
.family-ops-mutations :deep(.el-button + .el-button) {
  margin-left: 0;
}
.family-ops-invitations {
  display: grid;
  gap: 6px;
}
.family-ops-inv-row {
  display: flex;
  flex-wrap: wrap;
  align-items: center;
  justify-content: space-between;
  gap: 6px 10px;
  padding: 8px 12px;
  border-radius: 10px;
}
@media (max-width: 760px) {
  .family-ops-cap-grid--primary,
  .family-ops-cap-grid--member {
    grid-template-columns: minmax(0, 1fr);
  }
}
</style>
