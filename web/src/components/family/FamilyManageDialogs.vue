<template>
  <!-- 1. 从账号池拉入子号 -->
  <el-dialog
    append-to-body
    v-model="ctx.addMemberVisible.value"
    :title="ctx.addMemberStep.value === 'verify' ? tt('输入目标子号 6 位验证码', 'Verify Member 6-Digit Code') : t('accountsSec.family.addPoolMemberBtn')"
    width="min(520px, calc(100vw - 28px))"
    class="lg-dialog-surface lg-tier-3 lg-crystal-panel"
    :close-on-click-modal="false"
    destroy-on-close
    @closed="handleAddMemberClosed"
  >
    <RequestAlert v-if="ctx.addMemberError.value" :error="ctx.addMemberError.value" closable @close="ctx.addMemberError.value = null">
      <el-button
        v-if="addMemberPrecondition.matched && addMemberPrecondition.targetAccountId"
        type="primary"
        size="small"
        plain
        data-testid="goto-icloud-mail-setup"
        @click="navigateToICloudMailSetup(addMemberPrecondition.targetAccountId, () => { ctx.addMemberVisible.value = false; })"
      >
        {{ formatPreconditionJumpLabel(addMemberPrecondition.targetAccountId) }}
      </el-button>
    </RequestAlert>

    <el-form
      v-if="ctx.addMemberStep.value === 'select'"
      label-position="top"
      :disabled="ctx.addMemberLoading.value"
      @submit.prevent="ctx.submitAddMember"
    >
      <el-form-item :label="tt('选择待加入的账号池子号', 'Select Eligible Account')">
        <el-select
          :model-value="ctx.addTargetId.value"
          style="width: 100%"
          :loading="ctx.candidatesLoading.value"
          :placeholder="tt('请选择已完成设备登录且未入组的账号', 'Select an eligible account not in a family')"
          @update:model-value="ctx.onSelectCandidate"
        >
          <el-option
            v-for="cand in ctx.candidates.value"
            :key="cand.accountId"
            :label="candidateOptionLabel(cand)"
            :value="cand.accountId"
            :disabled="!cand.eligibleLocal"
          />
        </el-select>
      </el-form-item>

      <div v-if="addMemberFamilyFull" class="dialog-inline-row" data-testid="add-member-family-full">
        <el-tag type="warning" size="small" effect="plain" disable-transitions>{{ tt("家庭已满 6/6", "Family full 6/6") }}</el-tag>
      </div>

      <div v-else-if="selectedAddCandidateLocalBlocked" class="dialog-inline-row" data-testid="live-check-row">
        <el-tag :type="selectedAddCandidate?.regionMismatch ? 'danger' : 'warning'" size="small" effect="plain" disable-transitions>{{ tt("不可加入", "Ineligible") }}</el-tag>
        <span v-if="selectedAddCandidateBlockReason" class="field-help" style="margin: 0">{{ selectedAddCandidateBlockReason }}</span>
      </div>

      <div v-else-if="ctx.addTargetId.value && ctx.candidatesLoading.value && !ctx.candidateLiveCheck.value" class="dialog-inline-row" data-testid="live-check-loading">
        <el-tag type="info" size="small" effect="plain" disable-transitions>{{ tt("检测中…", "Checking…") }}</el-tag>
      </div>

      <div v-else-if="ctx.candidateLiveCheck.value" class="dialog-inline-row" data-testid="live-check-row">
        <el-tag :type="ctx.candidateLiveCheck.value.canAddDirect === true ? 'success' : (ctx.candidateLiveCheck.value.regionCompatible === false ? 'danger' : 'warning')" size="small" effect="plain" disable-transitions>{{ ctx.candidateLiveCheck.value.canAddDirect === true ? tt("可加入", "Eligible") : tt("不可加入", "Ineligible") }}</el-tag>
        <span v-if="ctx.candidateLiveCheck.value.canAddDirect !== true && ctx.candidateLiveCheck.value.reason" class="field-help" style="margin: 0">{{ ctx.candidateLiveCheck.value.reason }}</span>
        <el-button v-if="ctx.candidateLiveCheck.value.canAddDirect !== true && liveCheckNeedsMailSetup" type="primary" size="small" plain data-testid="live-check-goto-icloud-mail-setup" @click="navigateToICloudMailSetup(ctx.candidateLiveCheck.value.targetAccountId || ctx.addTargetId.value, () => { ctx.addMemberVisible.value = false; })">{{ tt("去激活 ↗", "Activate ↗") }}</el-button>
      </div>

      <div v-if="selectedAddCandidateHasSavedPassword" class="dialog-inline-row saved-pwd-row lg-crystal-subrow" data-testid="add-member-saved-password">
        <el-tag type="success" size="small" effect="plain" disable-transitions>{{ tt("已存密码", "Saved Password") }}</el-tag>
        <span class="field-help" style="margin: 0; flex: 1 1 auto">
          {{ tt("该子号已保存 Apple 登录密码，将自动免输拉入。", "Saved Apple password ready; will be used automatically.") }}
        </span>
        <el-button size="small" link type="primary" @click="toggleAddPasswordOverride">
          {{ showAddPasswordOverride ? tt("收起覆盖", "Hide Override") : tt("临时覆盖密码", "Override Password") }}
        </el-button>
      </div>

      <el-form-item
        v-if="!selectedAddCandidateHasSavedPassword || showAddPasswordOverride"
        :label="
          selectedAddCandidateHasSavedPassword
            ? tt('临时覆盖密码（可选）', 'Temporary Password Override (Optional)')
            : tt('目标子号登录密码（该号尚未保存密码）', 'Member Password (Not Saved Yet)')
        "
      >
        <el-input
          v-model="ctx.addTargetPassword.value"
          type="password"
          show-password
          autocomplete="off"
          :placeholder="
            selectedAddCandidateHasSavedPassword
              ? tt('留空继续使用该子号已保存密码', 'Leave blank to use saved password')
              : tt('填写本次登录密码，或先在子号编辑页保存密码', 'Enter password or save it in account settings first')
          "
        />
      </el-form-item>

      <el-checkbox v-model="ctx.addAutoJoinStorage.value">
        {{ tt("加入后立即切换使用家庭共享存储空间", "Switch member to shared family storage immediately") }}
      </el-checkbox>
    </el-form>

    <el-form v-else label-position="top" :disabled="ctx.addMemberLoading.value" @submit.prevent="ctx.submitAddMemberVerify">
      <el-alert
        v-if="addOwnerBanner"
        :title="addOwnerBanner.title"
        :description="addOwnerBanner.description"
        :type="addOwnerBanner.type"
        :closable="false"
        show-icon
        style="margin-bottom: 10px"
      />
      <p class="field-help">
        {{ tt("目标账号 {email} 需要完成双重认证：", "Account {email} requires two-factor verification:", { email: ctx.addChallengeTargetEmail.value }) }}
      </p>
      <el-form-item :label="tt('验证方式', 'Verification Method')">
        <el-radio-group v-model="ctx.addVerifyMethod.value">
          <el-radio-button v-if="!ctx.addNoTrustedDevices.value" value="trusted_device">
            {{ ctx.addLocalCodeEligible.value ? tt("目标本机设备", "Member Local Device") : tt("受信任设备", "Trusted Device") }}
          </el-radio-button>
          <el-radio-button v-if="ctx.addTrustedPhones.value.length > 0" value="sms">
            {{ tt("短信验证码", "SMS") }}
          </el-radio-button>
        </el-radio-group>
      </el-form-item>

      <el-form-item v-if="ctx.addVerifyMethod.value === 'trusted_device' && !ctx.addNoTrustedDevices.value" :label="tt('受信任设备', 'Trusted Devices')">
        <div class="dialog-inline-row" style="margin-bottom: 0">
          <el-tag v-if="ctx.addLocalCodeEligible.value" size="small" type="success" effect="light">
            {{ tt("本机虚拟设备可直取 6 位码", "Local virtual device ready") }}
          </el-tag>
          <el-tag v-for="(devName, idx) in ctx.addTrustedDeviceNames.value" :key="`${devName}-${idx}`" size="small" type="info" effect="plain">
            {{ devName }}
          </el-tag>
          <span v-if="!ctx.addLocalCodeEligible.value && ctx.addTrustedDeviceNames.value.length === 0" class="field-help" style="margin: 0">
            {{
              ctx.addTrustedDeviceCount.value > 0
                ? tt("共 {n} 台受信任设备", "{n} trusted devices", { n: ctx.addTrustedDeviceCount.value })
                : tt("验证码已广播至目标账号受信任设备", "Code sent to trusted devices on target account")
            }}
          </span>
        </div>
      </el-form-item>

      <el-form-item v-if="ctx.addVerifyMethod.value === 'sms' && ctx.addTrustedPhones.value.length > 0" :label="tt('受信任手机号', 'Trusted Phone')">
        <el-select v-model="ctx.addSelectedPhoneId.value" style="width: 100%" :placeholder="tt('选择接收短信的手机号', 'Select phone number')">
          <el-option v-for="phone in ctx.addTrustedPhones.value" :key="phone.id" :label="phone.label || phone.number || `#${phone.id}`" :value="phone.id" />
        </el-select>
      </el-form-item>

      <div class="dialog-inline-row">
        <el-button
          v-if="ctx.addVerifyMethod.value === 'trusted_device' && ctx.addLocalCodeEligible.value"
          size="small"
          type="success"
          plain
          :loading="addMemberCodeLoading"
          :disabled="ctx.addMemberLoading.value || addCodeReqLoading"
          @click="fillTargetCode"
        >
          {{ t("accountsSec.detail.authLocalCodeBtn") }}
        </el-button>
        <el-button
          size="small"
          plain
          :loading="addCodeReqLoading"
          :disabled="ctx.addMemberLoading.value || !ctx.addChallengeId.value || (ctx.addVerifyMethod.value === 'sms' && !ctx.addSelectedPhoneId.value)"
          @click="requestAddCode"
        >
          {{ ctx.addVerifyMethod.value === "sms" ? tt("发送短信码", "Send SMS") : tt("重发设备码", "Resend Device Code") }}
        </el-button>
        <span v-if="ctx.addRequestAfter.value" class="field-help" style="margin: 0">
          {{ tt("可重发：{time}", "Retry after: {time}", { time: formatTime(ctx.addRequestAfter.value, { seconds: true }) }) }}
        </span>
      </div>

      <el-form-item :label="tt('6 位验证码', '6-Digit Code')">
        <el-input v-model="ctx.addVerifyCode.value" maxlength="6" inputmode="numeric" autocomplete="one-time-code" placeholder="000000" />
      </el-form-item>
    </el-form>

    <template #footer>
      <div class="dialog-actions">
        <el-button :disabled="ctx.addMemberLoading.value" @click="ctx.addMemberVisible.value = false">{{ t("common.cancel") }}</el-button>
        <el-button
          type="primary"
          :loading="ctx.addMemberLoading.value"
          :disabled="addMemberSubmitDisabled"
          @click="ctx.addMemberStep.value === 'verify' ? ctx.submitAddMemberVerify() : ctx.submitAddMember()"
        >
          {{ ctx.addMemberStep.value === "verify" ? tt("验证并拉入", "Verify & Add") : tt("确认拉入家庭", "Add to Family") }}
        </el-button>
      </div>
    </template>
  </el-dialog>

  <!-- 2. 发送家庭邀请 -->
  <el-dialog
    append-to-body
    v-model="ctx.inviteDialogVisible.value"
    :title="t('accountsSec.family.inviteEmailBtn')"
    width="min(500px, calc(100vw - 28px))"
    class="lg-dialog-surface lg-tier-3 lg-crystal-panel"
    :close-on-click-modal="false"
    destroy-on-close
  >
    <RequestAlert v-if="inviteError" :error="inviteError" closable @close="inviteError = null">
      <el-button
        v-if="invitePrecondition.matched && invitePrecondition.targetAccountId"
        type="primary"
        size="small"
        plain
        data-testid="goto-icloud-mail-setup"
        @click="navigateToICloudMailSetup(invitePrecondition.targetAccountId, () => { ctx.inviteDialogVisible.value = false; })"
      >
        {{ formatPreconditionJumpLabel(invitePrecondition.targetAccountId) }}
      </el-button>
    </RequestAlert>
    <el-form label-position="top" :disabled="inviteLoading">
      <el-form-item :label="tt('选择被邀请账号', 'Select Target Account')">
        <el-select v-model="inviteTargetId" style="width: 100%" :loading="ctx.candidatesLoading.value" :placeholder="tt('请选择候选账号', 'Select candidate account')">
          <el-option
            v-for="cand in ctx.candidates.value"
            :key="cand.accountId"
            :label="candidateOptionLabel(cand)"
            :value="cand.accountId"
            :disabled="!cand.eligibleLocal"
          />
        </el-select>
      </el-form-item>
      <p class="field-help">
        {{ tt("生成有效期 15 分钟的加密家庭邀请，可在目标账号详情页一键接受；同池子号推荐优先使用「从账号池拉入子号」。", "Generates a 15-minute invitation for the target account. Prefer direct pool join when both accounts are hosted here.") }}
      </p>
    </el-form>
    <template #footer>
      <div class="dialog-actions">
        <el-button :disabled="inviteLoading" @click="ctx.inviteDialogVisible.value = false">{{ t("common.cancel") }}</el-button>
        <el-button type="primary" :loading="inviteLoading" @click="submitCreateInvitation">
          {{ tt("生成家庭邀请", "Create Invitation") }}
        </el-button>
      </div>
    </template>
  </el-dialog>

  <!-- 3. 手动接受邀请码 -->
  <el-dialog
    append-to-body
    v-model="ctx.acceptDialogVisible.value"
    :title="t('accountsSec.family.acceptInviteBtn')"
    width="min(480px, calc(100vw - 28px))"
    class="lg-dialog-surface lg-tier-3 lg-crystal-panel"
    :close-on-click-modal="false"
    destroy-on-close
    @closed="manualInvitationCode = ''"
  >
    <RequestAlert v-if="acceptError" :error="acceptError" closable @close="acceptError = null">
      <el-button
        v-if="acceptPrecondition.matched && acceptPrecondition.targetAccountId"
        type="primary"
        size="small"
        plain
        data-testid="goto-icloud-mail-setup"
        @click="navigateToICloudMailSetup(acceptPrecondition.targetAccountId, () => { ctx.acceptDialogVisible.value = false; })"
      >
        {{ formatPreconditionJumpLabel(acceptPrecondition.targetAccountId) }}
      </el-button>
    </RequestAlert>
    <el-form label-position="top" :disabled="acceptLoading" @submit.prevent="submitManualAccept">
      <el-form-item :label="tt('Apple 家庭邀请码', 'Family Invitation Code')">
        <el-input v-model="manualInvitationCode" :placeholder="tt('粘贴收到的邀请码', 'Paste invitation code')" autocomplete="off" />
      </el-form-item>
    </el-form>
    <template #footer>
      <div class="dialog-actions">
        <el-button :disabled="acceptLoading" @click="ctx.acceptDialogVisible.value = false">{{ t("common.cancel") }}</el-button>
        <el-button type="primary" :loading="acceptLoading" @click="submitManualAccept">
          {{ t("accountsSec.family.acceptInviteBtn") }}
        </el-button>
      </div>
    </template>
  </el-dialog>

  <!-- 4. 移出家庭成员 -->
  <el-dialog
    append-to-body
    v-model="ctx.removeDialogVisible.value"
    :title="tt('移出家庭成员', 'Remove Family Member')"
    width="min(480px, calc(100vw - 28px))"
    class="lg-dialog-surface lg-tier-3 lg-crystal-panel"
    :close-on-click-modal="false"
    destroy-on-close
  >
    <RequestAlert v-if="ctx.removeError.value" :error="ctx.removeError.value" closable @close="ctx.removeError.value = null" />
    <el-form label-position="top" :disabled="ctx.removeLoading.value" @submit.prevent>
      <div v-if="ctx.removeMemberKey.value || ctx.removeTargetAccountId.value" class="remove-target-box lg-crystal-subrow">
        <span>{{ tt("确认移出成员：", "Member to remove: ") }}<strong>{{ ctx.removeMemberLabel.value }}</strong></span>
        <el-tag v-if="ctx.removeTargetAccountId.value" size="small" effect="plain">#{{ ctx.removeTargetAccountId.value }}</el-tag>
      </div>
      <el-form-item v-else :label="tt('待移出成员的 Apple ID 邮箱', 'Member Apple ID Email')">
        <el-input v-model="ctx.removeMemberAppleId.value" :placeholder="tt('输入非组织者、非儿童成员的完整 Apple ID', 'Enter full Apple ID email of adult member')" />
      </el-form-item>
      <p class="field-help">
        {{ tt("仅支持移出非组织者且非儿童成员，提交后将自动回读成员名单确认。", "Only adult non-organizer members can be removed.") }}
      </p>
    </el-form>
    <template #footer>
      <div class="dialog-actions">
        <el-button :disabled="ctx.removeLoading.value" @click="ctx.removeDialogVisible.value = false">{{ t("common.cancel") }}</el-button>
        <HoldConfirmButton
          :label="tt('长按移出成员', 'Hold to Remove')"
          :holding-label="tt('持续按住以移出…', 'Keep holding…')"
          :loading-label="tt('移出中…', 'Removing…')"
          :loading="ctx.removeLoading.value"
          @confirm="ctx.submitRemoveMember"
        />
      </div>
    </template>
  </el-dialog>

  <!-- 5. 子号视角：选择主号加入家庭组 -->
  <el-dialog
    append-to-body
    v-model="ctx.joinOrganizerVisible.value"
    :title="ctx.joinOrganizerStep.value === 'verify' ? tt('完成子号双重认证', 'Verify Member 2FA') : t('accountsSec.family.joinOrganizerBtn')"
    width="min(540px, calc(100vw - 28px))"
    class="lg-dialog-surface lg-tier-3 lg-crystal-panel"
    :close-on-click-modal="false"
    :close-on-press-escape="!ctx.joinOrganizerLoading.value"
    :show-close="!ctx.joinOrganizerLoading.value"
    destroy-on-close
    @closed="handleJoinOrganizerClosed"
  >
    <RequestAlert v-if="ctx.joinOrganizerError.value" :error="ctx.joinOrganizerError.value" closable @close="ctx.joinOrganizerError.value = null">
      <el-button
        v-if="joinOrganizerPrecondition.matched && joinOrganizerPrecondition.targetAccountId"
        type="primary"
        size="small"
        plain
        data-testid="goto-icloud-mail-setup"
        @click="navigateToICloudMailSetup(joinOrganizerPrecondition.targetAccountId, () => { ctx.joinOrganizerVisible.value = false; })"
      >
        {{ formatPreconditionJumpLabel(joinOrganizerPrecondition.targetAccountId) }}
      </el-button>
    </RequestAlert>

    <el-form
      v-if="ctx.joinOrganizerStep.value === 'select'"
      label-position="top"
      :disabled="ctx.joinOrganizerLoading.value"
      @submit.prevent="ctx.submitJoinOrganizer"
    >
      <el-form-item :label="tt('选择目标主号（家庭组织者）', 'Select Organizer Primary Account')" required>
        <el-select
          v-model="ctx.selectedOrganizerId.value"
          style="width: 100%"
          :loading="ctx.organizerListLoading.value"
          :placeholder="tt('请选择已连接设备会话的主号', 'Select an online organizer account')"
        >
          <el-option
            v-for="org in ctx.organizerOptions.value"
            :key="org.accountId"
            :label="organizerOptionLabel(org)"
            :value="org.accountId"
            :disabled="Boolean(org.joinDisabled)"
          />
        </el-select>
      </el-form-item>

      <el-alert
        v-if="noEligibleOrganizersHint"
        :title="noEligibleOrganizersHint"
        type="warning"
        :closable="false"
        show-icon
        data-testid="no-eligible-organizers-alert"
        style="margin-bottom: 14px"
      />

      <div v-if="selfHasSavedPassword" class="dialog-inline-row saved-pwd-row lg-crystal-subrow" data-testid="join-organizer-saved-password">
        <el-tag type="success" size="small" effect="plain" disable-transitions>{{ tt("已存密码", "Saved Password") }}</el-tag>
        <span class="field-help" style="margin: 0; flex: 1 1 auto">
          {{ tt("当前账号已保存 Apple 登录密码，将自动免输加入。", "Saved Apple password ready; will be used automatically.") }}
        </span>
        <el-button size="small" link type="primary" @click="toggleJoinPasswordOverride">
          {{ showJoinPasswordOverride ? tt("收起覆盖", "Hide Override") : tt("临时覆盖密码", "Override Password") }}
        </el-button>
      </div>

      <el-form-item
        v-if="!selfHasSavedPassword || showJoinPasswordOverride"
        :label="
          selfHasSavedPassword
            ? tt('临时覆盖密码（可选）', 'Temporary Password Override (Optional)')
            : tt('当前子号登录密码（该号尚未保存密码）', 'Current Account Password (Not Saved Yet)')
        "
      >
        <el-input
          v-model="ctx.joinOrganizerPassword.value"
          type="password"
          show-password
          autocomplete="off"
          :placeholder="
            selfHasSavedPassword
              ? tt('留空继续使用已保存密码', 'Leave blank to use saved password')
              : tt('填写本次登录密码，或先在账号编辑页保存密码', 'Enter password or save it in account settings first')
          "
        />
      </el-form-item>

      <el-checkbox v-model="ctx.joinOrganizerAutoStorage.value">
        {{ tt("入组后立即切换使用主号家庭共享存储空间", "Use shared family storage immediately upon joining") }}
      </el-checkbox>
    </el-form>

    <el-form v-else label-position="top" :disabled="ctx.joinOrganizerLoading.value" @submit.prevent="ctx.submitJoinOrganizerVerify">
      <el-alert
        v-if="joinOwnerBanner"
        :title="joinOwnerBanner.title"
        :description="joinOwnerBanner.description"
        :type="joinOwnerBanner.type"
        :closable="false"
        show-icon
        style="margin-bottom: 10px"
      />
      <el-form-item :label="tt('验证方式', 'Verification Method')">
        <el-radio-group v-model="ctx.joinVerifyMethod.value">
          <el-radio-button v-if="!ctx.joinNoTrustedDevices.value" value="trusted_device">
            {{ ctx.joinLocalCodeEligible.value ? tt("本机受信任设备", "Local Trusted Device") : tt("受信任设备", "Trusted Device") }}
          </el-radio-button>
          <el-radio-button v-if="ctx.joinTrustedPhones.value.length > 0" value="sms">
            {{ tt("短信验证码", "SMS") }}
          </el-radio-button>
        </el-radio-group>
      </el-form-item>

      <el-form-item v-if="ctx.joinVerifyMethod.value === 'trusted_device' && !ctx.joinNoTrustedDevices.value" :label="tt('受信任设备', 'Trusted Devices')">
        <div class="dialog-inline-row" style="margin-bottom: 0">
          <el-tag v-if="ctx.joinLocalCodeEligible.value" size="small" type="success" effect="light">
            {{ tt("本机虚拟设备可直取 6 位码", "Local virtual device ready") }}
          </el-tag>
          <el-tag v-for="(devName, idx) in ctx.joinTrustedDeviceNames.value" :key="`${devName}-${idx}`" size="small" type="info" effect="plain">
            {{ devName }}
          </el-tag>
          <span v-if="!ctx.joinLocalCodeEligible.value && ctx.joinTrustedDeviceNames.value.length === 0" class="field-help" style="margin: 0">
            {{
              ctx.joinTrustedDeviceCount.value > 0
                ? tt("共 {n} 台受信任设备", "{n} trusted devices", { n: ctx.joinTrustedDeviceCount.value })
                : tt("验证码已推送至当前账号受信任设备", "Code sent to trusted devices on this account")
            }}
          </span>
        </div>
      </el-form-item>

      <el-form-item v-if="ctx.joinVerifyMethod.value === 'sms' && ctx.joinTrustedPhones.value.length > 0" :label="tt('受信任手机号', 'Trusted Phone')">
        <el-select v-model="ctx.joinSelectedPhoneId.value" style="width: 100%" :placeholder="tt('选择接收短信的手机号', 'Select phone number')">
          <el-option v-for="phone in ctx.joinTrustedPhones.value" :key="phone.id" :label="phone.label || phone.number || `#${phone.id}`" :value="phone.id" />
        </el-select>
      </el-form-item>

      <div class="dialog-inline-row">
        <el-button
          v-if="ctx.joinVerifyMethod.value === 'trusted_device' && ctx.joinLocalCodeEligible.value"
          size="small"
          type="success"
          plain
          :loading="ctx.joinLocalCodeLoading.value"
          :disabled="ctx.joinOrganizerLoading.value || joinCodeReqLoading"
          @click="ctx.fillSelfJoinDeviceCode"
        >
          {{ t("accountsSec.detail.authLocalCodeBtn") }}
        </el-button>
        <el-button
          size="small"
          plain
          :loading="joinCodeReqLoading"
          :disabled="ctx.joinOrganizerLoading.value || !ctx.joinOrganizerChallengeId.value || (ctx.joinVerifyMethod.value === 'sms' && !ctx.joinSelectedPhoneId.value)"
          @click="requestJoinCode"
        >
          {{ ctx.joinVerifyMethod.value === "sms" ? tt("发送短信码", "Send SMS") : tt("重发设备码", "Resend Device Code") }}
        </el-button>
        <span v-if="ctx.joinRequestAfter.value" class="field-help" style="margin: 0">
          {{ tt("可重发：{time}", "Retry after: {time}", { time: formatTime(ctx.joinRequestAfter.value, { seconds: true }) }) }}
        </span>
      </div>

      <el-form-item :label="tt('6 位验证码', '6-Digit Code')">
        <el-input v-model="ctx.joinOrganizerCode.value" maxlength="6" inputmode="numeric" autocomplete="one-time-code" placeholder="000000" />
      </el-form-item>
    </el-form>

    <template #footer>
      <div class="dialog-actions">
        <el-button :disabled="ctx.joinOrganizerLoading.value" @click="ctx.joinOrganizerVisible.value = false">{{ t("common.cancel") }}</el-button>
        <el-button
          type="primary"
          :loading="ctx.joinOrganizerLoading.value"
          @click="ctx.joinOrganizerStep.value === 'verify' ? ctx.submitJoinOrganizerVerify() : ctx.submitJoinOrganizer()"
        >
          {{ ctx.joinOrganizerStep.value === "verify" ? tt("验证并入组", "Verify & Join") : tt("确认加入家庭组", "Join Family Group") }}
        </el-button>
      </div>
    </template>
  </el-dialog>
</template>

<script setup>
import { ElMessage } from "element-plus";
import { computed, getCurrentInstance, ref, watch } from "vue";
import { useFamilyDialogOperations } from "./useFamilyDialogOperations.js";
import { useRouter } from "vue-router";
import {
  acceptAccountFamilyInvitation,
  createAccountFamilyInvitation,
  generateAccountDeviceCode,
  requestAddAccountFamilyMemberCode,
  requestAuthChallengeCode,
} from "../../api/admin.js";
import { useI18n } from "../../i18n/index.js";
import { formatTime } from "../../utils/format.js";
import {
  normalizeNativeAuthError,
  resolveFamilyPreconditionSetupTarget,
  resolveTwoFactorOwnerBanner,
} from "../../utils/twoFactorCopy.js";
import RequestAlert from "../RequestAlert.vue";
import HoldConfirmButton from "../common/HoldConfirmButton.vue";
import { formatAccountMarketTag } from "./familyOverviewHelpers.js";

const props = defineProps({
  accountId: { type: [Number, String], required: true },
  csrfToken: { type: String, default: "" },
  ctx: { type: Object, required: true },
});
const emit = defineEmits(["family-updated", "reload", "open-icloud-mail-setup"]);

const { t, tt } = useI18n();
const instance = getCurrentInstance();
const router = useRouter();
const {
  addMemberCodeLoading, addCodeReqLoading, joinCodeReqLoading,
  inviteLoading, inviteError, inviteTargetId, acceptLoading, acceptError, manualInvitationCode,
  captureAdd, captureJoin, captureInvite, captureAccept,
} = useFamilyDialogOperations(props);

const addMemberPrecondition = computed(() =>
  resolveFamilyPreconditionSetupTarget(props.ctx.addMemberError.value, props.ctx.addTargetId.value),
);
const invitePrecondition = computed(() =>
  resolveFamilyPreconditionSetupTarget(inviteError.value, inviteTargetId.value),
);
const acceptPrecondition = computed(() =>
  resolveFamilyPreconditionSetupTarget(acceptError.value, props.accountId),
);
const joinOrganizerPrecondition = computed(() =>
  resolveFamilyPreconditionSetupTarget(props.ctx.joinOrganizerError.value, props.accountId),
);

function formatPreconditionJumpLabel(targetAccountId) {
  if (String(targetAccountId) === String(props.accountId)) {
    return tt("前往激活并设置 iCloud 邮箱 ↗", "Activate & Set Up iCloud Mail ↗");
  }
  return tt(
    "前往子号 #{id} 激活并设置 iCloud 邮箱 ↗",
    "Go to Account #{id} to Set Up iCloud Mail ↗",
    { id: targetAccountId },
  );
}

function navigateToICloudMailSetup(targetAccountId, closeDialogFn) {
  if (typeof closeDialogFn === "function") {
    closeDialogFn();
  }
  const hasParentListener = Boolean(
    instance?.vnode?.props?.onOpenIcloudMailSetup ||
      instance?.vnode?.props?.["onOpen-icloud-mail-setup"],
  );
  emit("open-icloud-mail-setup", targetAccountId);
  if (!hasParentListener && router && typeof router.push === "function") {
    void router.push({
      name: "account-detail",
      params: { id: String(targetAccountId) },
      query: { section: "mail", focus: "icloud-mail-setup" },
    });
  }
}

const selectedAddCandidate = computed(() => {
  const list = Array.isArray(props.ctx.candidates?.value) ? props.ctx.candidates.value : [];
  const targetId = props.ctx.addTargetId?.value;
  if (targetId == null || targetId === "") return null;
  return list.find((c) => String(c?.accountId) === String(targetId)) || null;
});

const selectedAddCandidateHasSavedPassword = computed(() => Boolean(selectedAddCandidate.value?.hasSavedPassword));
const selfHasSavedPassword = computed(() => Boolean(props.ctx.nativeAuth?.value?.hasSavedPassword));
const showAddPasswordOverride = ref(false);
const showJoinPasswordOverride = ref(false);

watch(
  () => props.ctx.addTargetId?.value,
  () => {
    showAddPasswordOverride.value = false;
    if (props.ctx.addTargetPassword) props.ctx.addTargetPassword.value = "";
  },
);

function toggleAddPasswordOverride() {
  showAddPasswordOverride.value = !showAddPasswordOverride.value;
  if (!showAddPasswordOverride.value && props.ctx.addTargetPassword) {
    props.ctx.addTargetPassword.value = "";
  }
}

function toggleJoinPasswordOverride() {
  showJoinPasswordOverride.value = !showJoinPasswordOverride.value;
  if (!showJoinPasswordOverride.value && props.ctx.joinOrganizerPassword) {
    props.ctx.joinOrganizerPassword.value = "";
  }
}

function handleAddMemberClosed() {
  showAddPasswordOverride.value = false;
  props.ctx.resetAddMemberState();
}

function handleJoinOrganizerClosed() {
  showJoinPasswordOverride.value = false;
  props.ctx.resetJoinOrganizerState();
}

const addMemberFamilyFull = computed(() => {
  if (props.ctx.organizerFamilyFull?.value) return true;
  if (props.ctx.candidateLiveCheck?.value?.checkCode === "family_full") return true;
  const list = Array.isArray(props.ctx.candidates?.value) ? props.ctx.candidates.value : [];
  return list.length > 0 && list.every((c) => c?.checkCode === "family_full");
});
const selectedAddCandidateLocalBlocked = computed(() => Boolean(selectedAddCandidate.value && (selectedAddCandidate.value.eligibleLocal === false || selectedAddCandidate.value.checkCode === "family_full")));
const selectedAddCandidateBlockReason = computed(() => {
  const c = selectedAddCandidate.value;
  if (!c) return "";
  return String(c.ineligibleReason || c.regionMismatchReason || c.blockReason || (c.checkCode === "family_full" ? tt("家庭已满 6/6", "Family full 6/6") : "")).trim();
});
const addMemberSubmitDisabled = computed(() => {
  if (props.ctx.addMemberStep?.value !== "select") return false;
  if (addMemberFamilyFull.value) return true;
  const targetId = props.ctx.addTargetId?.value;
  if (targetId == null || targetId === "") return true;
  if (selectedAddCandidateLocalBlocked.value) return true;
  const live = props.ctx.candidateLiveCheck?.value;
  if (live && live.canAddDirect !== true) return true;
  return false;
});

const liveCheckNeedsMailSetup = computed(() => {
  const code = props.ctx.candidateLiveCheck?.value?.checkCode;
  return code === "invalid_icloud_account" || code === "terms_not_accepted";
});

function candidateOptionLabel(cand) {
  const parts = [cand.email || `#${cand.accountId}`];
  const area = formatAccountMarketTag(cand);
  if (area) parts.push(area);
  if (cand.eligibleLocal) {
    parts.push(cand.hasSavedPassword ? tt("已存密码", "Saved pwd") : tt("未存密码", "No pwd"));
  }
  const reason = String(cand.ineligibleReason || cand.regionMismatchReason || cand.blockReason || "").trim();
  if (!cand.eligibleLocal && reason) parts.push(reason);
  return parts.join(" · ");
}

function organizerOptionLabel(org) {
  const parts = [org.email || `#${org.accountId}`];
  const area = formatAccountMarketTag(org);
  if (area) parts.push(area);
  if (org.snapshot?.organizer) {
    const hint = org.snapshot.storageParticipating && org.snapshot.storageEnabled ? tt("共享池已开", "Pool Active") : t("accountsSec.family.roleOrganizer");
    parts.push(`${hint} (${org.snapshot.membersCount || 1}/6)`);
  }
  if (org.joinDisabledReason) {
    parts.push(org.joinDisabledReason);
  }
  return parts.join(" · ");
}

const noEligibleOrganizersHint = computed(() => {
  const opts = Array.isArray(props.ctx.organizerOptions?.value) ? props.ctx.organizerOptions.value : [];
  if (props.ctx.organizerListLoading?.value || opts.length === 0) return "";
  if (opts.some((org) => !org.joinDisabled)) return "";
  const hasMismatch = opts.some((org) => org.regionMismatch);
  const hasFull = opts.some((org) => !org.regionMismatch && org.familyFull);
  if (hasMismatch) {
    return tt("无同地区可用主号", "No organizer in the same region");
  }
  if (hasFull) {
    return tt("可用主号均已满员（6/6）", "All organizers are full (6/6)");
  }
  return "";
});

const addOwnerBanner = computed(() =>
  resolveTwoFactorOwnerBanner({
    owner: props.ctx.addVerificationOwner.value,
    noTrustedDevices: props.ctx.addNoTrustedDevices.value,
    hasPhones: props.ctx.addTrustedPhones.value.length > 0,
    trustedDeviceNames: props.ctx.addTrustedDeviceNames.value,
    trustedDeviceCount: props.ctx.addTrustedDeviceCount.value,
    labelPrefix: tt("目标账号 ", "Target "),
  }),
);

const joinOwnerBanner = computed(() =>
  resolveTwoFactorOwnerBanner({
    owner: props.ctx.joinVerificationOwner.value,
    noTrustedDevices: props.ctx.joinNoTrustedDevices.value,
    hasPhones: props.ctx.joinTrustedPhones.value.length > 0,
    trustedDeviceNames: props.ctx.joinTrustedDeviceNames.value,
    trustedDeviceCount: props.ctx.joinTrustedDeviceCount.value,
  }),
);

async function fillTargetCode() {
  if (addMemberCodeLoading.value || props.ctx.addMemberLoading.value || !props.ctx.addTargetId.value) return;
  if (addCodeReqLoading.value) return;
  const current = captureAdd();
  addMemberCodeLoading.value = true;
  props.ctx.addMemberError.value = null;
  try {
    const res = await generateAccountDeviceCode(props.ctx.addTargetId.value, props.csrfToken);
    if (!current()) return;
    if (res?.code) {
      props.ctx.addVerifyMethod.value = "trusted_device";
      props.ctx.addVerifyCode.value = res.code;
      ElMessage.success(tt("已填入目标本机 6 位码", "Filled member 6-digit code"));
    }
  } catch (err) {
    if (current()) props.ctx.addMemberError.value = err;
  } finally {
    if (current()) addMemberCodeLoading.value = false;
  }
}

async function requestAddCode() {
  if (addCodeReqLoading.value || props.ctx.addMemberLoading.value || !props.ctx.addChallengeId.value) return;
  if (props.ctx.addVerifyMethod.value === "sms" && !props.ctx.addSelectedPhoneId.value) {
    props.ctx.addMemberError.value = new Error(tt("请选择受信任手机号", "Select a trusted phone number"));
    return;
  }
  if (addMemberCodeLoading.value) return;
  const current = captureAdd();
  addCodeReqLoading.value = true;
  props.ctx.addMemberError.value = null;
  try {
    const res = await requestAddAccountFamilyMemberCode(
      props.accountId,
      {
        challenge_id: props.ctx.addChallengeId.value,
        method: props.ctx.addVerifyMethod.value,
        phone_id: props.ctx.addVerifyMethod.value === "sms" ? props.ctx.addSelectedPhoneId.value : 0,
      },
      props.csrfToken,
    );
    if (!current()) return;
    props.ctx.syncAddChallenge(res);
    ElMessage.success(tt("已请求发送验证码", "Verification code requested"));
  } catch (err) {
    if (!current()) return;
    props.ctx.addMemberError.value = normalizeNativeAuthError(err, {
      action: "request_code",
      method: props.ctx.addVerifyMethod.value,
      localCodeEligible: props.ctx.addLocalCodeEligible.value,
      hasPhones: props.ctx.addTrustedPhones.value.length > 0,
    });
  } finally {
    if (current()) addCodeReqLoading.value = false;
  }
}

async function requestJoinCode() {
  if (joinCodeReqLoading.value || props.ctx.joinOrganizerLoading.value || !props.ctx.joinOrganizerChallengeId.value) return;
  if (props.ctx.joinVerifyMethod.value === "sms" && !props.ctx.joinSelectedPhoneId.value) {
    props.ctx.joinOrganizerError.value = new Error(tt("请选择受信任手机号", "Select a trusted phone number"));
    return;
  }
  const current = captureJoin();
  joinCodeReqLoading.value = true;
  props.ctx.joinOrganizerError.value = null;
  try {
    const res = await requestAuthChallengeCode(
      props.ctx.joinOrganizerChallengeId.value,
      {
        method: props.ctx.joinVerifyMethod.value,
        phone_id: props.ctx.joinVerifyMethod.value === "sms" ? props.ctx.joinSelectedPhoneId.value : 0,
      },
      props.csrfToken,
    );
    if (!current()) return;
    props.ctx.syncJoinChallenge(res);
    ElMessage.success(tt("已请求发送验证码", "Verification code requested"));
  } catch (err) {
    if (!current()) return;
    props.ctx.joinOrganizerError.value = normalizeNativeAuthError(err, {
      action: "request_code",
      method: props.ctx.joinVerifyMethod.value,
      localCodeEligible: props.ctx.joinLocalCodeEligible.value,
      hasPhones: props.ctx.joinTrustedPhones.value.length > 0,
    });
  } finally {
    if (current()) joinCodeReqLoading.value = false;
  }
}

async function submitCreateInvitation() {
  if (inviteLoading.value) return;
  if (!inviteTargetId.value) {
    inviteError.value = new Error(tt("请选择被邀请账号", "Select an account to invite"));
    return;
  }
  const current = captureInvite();
  inviteLoading.value = true;
  inviteError.value = null;
  try {
    await createAccountFamilyInvitation(props.accountId, { target_account_id: inviteTargetId.value }, props.csrfToken);
    if (!current()) return;
    props.ctx.inviteDialogVisible.value = false;
    ElMessage.success(tt("家庭邀请已生成", "Family invitation created"));
    emit("reload");
  } catch (err) {
    if (current()) inviteError.value = err;
  } finally {
    if (current()) inviteLoading.value = false;
  }
}

async function submitManualAccept() {
  if (acceptLoading.value) return;
  const code = manualInvitationCode.value.trim();
  if (!code) {
    acceptError.value = new Error(tt("请输入邀请码", "Enter invitation code"));
    return;
  }
  const current = captureAccept();
  acceptLoading.value = true;
  acceptError.value = null;
  manualInvitationCode.value = "";
  try {
    const result = await acceptAccountFamilyInvitation(props.accountId, { invitation_code: code }, props.csrfToken);
    if (!current()) return;
    emit("family-updated", result);
    props.ctx.acceptDialogVisible.value = false;
    ElMessage.success(tt("已接受家庭邀请", "Family invitation accepted"));
  } catch (err) {
    if (current()) acceptError.value = err;
  } finally {
    if (current()) acceptLoading.value = false;
  }
}
</script>

<style scoped>
.dialog-inline-row {
  display: flex;
  flex-wrap: wrap;
  align-items: center;
  gap: 8px;
  margin-bottom: 12px;
}
.saved-pwd-row {
  padding: 8px 10px;
  border-radius: 10px;
}
.remove-target-box {
  display: flex;
  flex-wrap: wrap;
  align-items: center;
  gap: 8px;
  padding: 10px 12px;
  margin-bottom: 12px;
  border-radius: 12px;
}
</style>
