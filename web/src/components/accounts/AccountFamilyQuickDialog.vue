<template>
  <el-dialog
    append-to-body
    :model-value="modelValue"
    :title="dialogTitle"
    width="min(780px, calc(100vw - 20px))"
    class="account-family-quick-dialog lg-dialog-surface lg-tier-3 lg-crystal-panel"
    destroy-on-close
    :show-close="!isOperationLocked"
    :close-on-click-modal="!isOperationLocked"
    :close-on-press-escape="!isOperationLocked"
    @update:model-value="handleVisibleChange"
  >
    <div class="fq-body">
      <RequestAlert v-if="globalError" :error="globalError" closable @close="globalError = null" />

      <!-- ==================== 模式 1：组织者拉人 / 成员管理 ==================== -->
      <template v-if="activeMode === 'invite' && activeAccount">
        <div class="fq-hero lg-crystal-subrow">
          <div class="fq-hero__info">
            <div class="fq-hero__title-row">
              <el-tag size="small" type="success" effect="plain" disable-transitions>
                {{ tt("家庭组织者", "Organizer") }}
              </el-tag>
              <el-tag v-if="formatRegion(activeAccount)" size="small" type="info" effect="plain" disable-transitions>
                {{ formatRegion(activeAccount) }}
              </el-tag>
              <strong class="fq-email">{{ activeAccount.email }}</strong>
            </div>
            <div class="fq-hero__meta">
              <span v-if="activeAccount.name">{{ activeAccount.name }} · </span>
              <span class="tabular-nums">
                {{
                  organizerSeats.isFull
                    ? tt("成员 {cur}/6 · 已满员（可先移出满额成员腾位）", "Members {cur}/6 · Full (remove a member to free a seat)", { cur: organizerSeats.current })
                    : tt("成员 {cur}/6 · 剩余 {rem} 个空位", "Members {cur}/6 · {rem} seat(s) left", { cur: organizerSeats.current, rem: organizerSeats.remaining })
                }}
              </span>
              <el-tag
                v-if="!isNativeAuthenticated(activeAccount)"
                size="small"
                type="warning"
                effect="plain"
                disable-transitions
              >
                {{ tt("组织者未登录原生设备", "Organizer native login required") }}
              </el-tag>
            </div>
          </div>
          <div class="fq-hero__actions">
            <el-button size="small" plain :icon="Refresh" :loading="inviteLoading" :disabled="isOperationLocked || isChallengeFrozen" @click="loadOrganizerWorkspace">
              {{ tt("刷新", "Refresh") }}
            </el-button>
            <el-button size="small" link type="primary" :disabled="isOperationLocked" @click="goToAccountFamilyTab(activeAccount.id)">
              {{ tt("完整家庭页 ↗", "Full Family Page ↗") }}
            </el-button>
          </div>
        </div>

        <div class="fq-tabs" role="tablist">
          <button
            type="button"
            role="tab"
            class="fq-tab-btn"
            :class="{ 'is-active': inviteSubTab === 'invite' }"
            :aria-selected="inviteSubTab === 'invite' ? 'true' : 'false'"
            :disabled="isOperationLocked || isChallengeFrozen"
            @click="inviteSubTab = 'invite'"
          >
            {{ tt("拉入新成员", "Add Members") }}
            <span class="fq-tab-count tabular-nums">{{ filteredCandidatesResult.items.length }}</span>
          </button>
          <button
            type="button"
            role="tab"
            class="fq-tab-btn"
            :class="{ 'is-active': inviteSubTab === 'members' }"
            :aria-selected="inviteSubTab === 'members' ? 'true' : 'false'"
            :disabled="isOperationLocked || isChallengeFrozen"
            @click="inviteSubTab = 'members'"
          >
            {{ tt("当前成员 / 移出腾位", "Current Members") }}
            <span class="fq-tab-count tabular-nums">{{ organizerMembers.length }}</span>
          </button>
        </div>

        <!-- Tab 1A: 候选人筛选与批量拉入 -->
        <template v-if="inviteSubTab === 'invite'">
          <div class="fq-filter-bar">
            <el-input
              v-model="candidateSearch"
              size="small"
              clearable
              :prefix-icon="Search"
              :placeholder="tt('搜索候选邮箱或备注…', 'Search candidate email or note…')"
              class="fq-filter-bar__search"
              :disabled="isChallengeFrozen"
            />
            <div class="fq-pill-group" role="group" :aria-label="tt('按隐私邮箱数量筛选', 'Filter by alias count')">
              <button
                v-for="opt in candidateAliasOptions"
                :key="opt.value"
                type="button"
                class="fq-pill-btn"
                :class="{ 'is-active': candidateAliasFilter === opt.value }"
                :disabled="isChallengeFrozen"
                @click="candidateAliasFilter = opt.value"
              >
                {{ opt.label }}
              </button>
            </div>
            <el-select
              v-model="candidateRoleFilter"
              size="small"
              style="width: 112px"
              :disabled="isChallengeFrozen"
              :aria-label="tt('按角色筛选', 'Filter by role')"
            >
              <el-option :label="tt('全部角色', 'All Roles')" value="all" />
              <el-option :label="tt('仅子号', 'Members')" value="member" />
              <el-option :label="tt('仅主号', 'Primaries')" value="primary" />
            </el-select>
          </div>

          <div class="fq-toggle-row">
            <el-checkbox
              v-model="candidateHideFull740"
              size="small"
              :disabled="isChallengeFrozen || candidateAliasFilter === 'full_740' || candidateAliasFilter === 'zero'"
            >
              {{ tt("默认隐藏 ≥740 满额号", "Hide full (≥740)") }}
            </el-checkbox>
            <el-checkbox v-model="candidateOnlyEligible" size="small" :disabled="isChallengeFrozen">
              {{ tt("仅看可拉入账号", "Eligible only") }}
            </el-checkbox>
            <button
              v-if="filteredCandidatesResult.hiddenFullCount > 0 && candidateHideFull740 && candidateAliasFilter === 'all'"
              type="button"
              class="fq-inline-link"
              :disabled="isChallengeFrozen"
              @click="candidateHideFull740 = false"
            >
              {{ tt("已隐藏 {n} 个满额号 · 点此显示", "{n} full hidden · Show", { n: filteredCandidatesResult.hiddenFullCount }) }}
            </button>
            <span class="fq-spacer" />
            <el-button
              v-if="hiddenSelectedIds.length > 0 && !organizerSeats.isFull"
              size="small"
              link
              type="info"
              :disabled="isChallengeFrozen"
              @click="clearAllSelectedCandidates"
            >
              {{ tt("清空全部已选 ({n})", "Clear All ({n})", { n: selectedCandidateIds.length }) }}
            </el-button>
            <el-button
              v-if="selectableInviteCandidates.length > 0 && !organizerSeats.isFull"
              size="small"
              plain
              :disabled="isChallengeFrozen || (!isAllSelectableCandidatesChosen && maxVisibleSelectable <= 0)"
              @click="toggleSelectAllInviteCandidates"
            >
              {{
                isAllSelectableCandidatesChosen
                  ? tt("取消本筛全选", "Deselect Shown")
                  : tt("全选可拉 (最多 {n})", "Select Eligible (max {n})", { n: maxVisibleSelectable })
              }}
            </el-button>
          </div>

          <el-alert
            v-if="organizerSeats.isFull"
            type="warning"
            show-icon
            :closable="false"
            :title="tt('该家庭组已满 6/6，请先切到「当前成员」移出已满额或闲置成员腾出空位。', 'Family is full (6/6). Switch to Current Members to remove a member first.')"
          />

          <div v-if="inviteLoading && candidates.length === 0" class="fq-empty-box lg-crystal-subrow" role="status">
            <el-icon class="is-loading"><Loading /></el-icon>
            <span>{{ tt("正在加载可拉入候选账号…", "Loading eligible candidates…") }}</span>
          </div>

          <div v-else-if="filteredCandidatesResult.items.length === 0" class="fq-empty-box lg-crystal-subrow">
            <span>
              {{
                candidates.length === 0
                  ? tt("暂无可拉入的本地未入组账号。", "No unassigned local accounts found.")
                  : tt("当前筛选条件下无匹配账号，可放宽筛选条件查看。", "No candidates match current filters.")
              }}
            </span>
            <el-button
              v-if="candidates.length > 0 && (candidateSearch || candidateAliasFilter !== 'all' || candidateRoleFilter !== 'all' || candidateOnlyEligible || candidateHideFull740)"
              size="small"
              link
              type="primary"
              @click="resetCandidateFilters"
            >
              {{ tt("显示全部候选", "Show all candidates") }}
            </el-button>
          </div>

          <div v-else class="fq-list" role="list" :aria-label="tt('候选账号列表', 'Candidate list')">
            <label
              v-for="cand in filteredCandidatesResult.items"
              :key="`cand-${cand.accountId}`"
              class="fq-row lg-crystal-subrow"
              :class="{
                'is-selected': selectedCandidateIdSet.has(Number(cand.accountId)),
                'is-disabled': !canToggleCandidate(cand),
              }"
              role="listitem"
            >
              <el-checkbox
                :model-value="selectedCandidateIdSet.has(Number(cand.accountId))"
                :disabled="isChallengeFrozen || !canToggleCandidate(cand)"
                @change="toggleCandidateSelection(cand, $event)"
              />
              <div class="fq-row__body">
                <div class="fq-row__main">
                  <div class="fq-row__head">
                    <el-tag size="small" :type="cand.accountRole === 'member' ? 'warning' : 'info'" effect="plain" disable-transitions>
                      {{ cand.accountRole === "member" ? t("accountsSec.roles.member", {}, "子号") : t("accountsSec.roles.primary", {}, "主号") }}
                    </el-tag>
                    <el-tag v-if="formatRegion(cand)" size="small" type="info" effect="plain" disable-transitions>
                      {{ formatRegion(cand) }}
                    </el-tag>
                    <strong class="fq-email" :title="cand.email">{{ cand.email }}</strong>
                    <small v-if="cand.name" class="fq-note">{{ cand.name }}</small>
                  </div>
                  <div v-if="!cand.eligibleLocal" class="fq-row__sub fq-row__sub--warn">
                    {{ formatCandidateIneligibleReason(cand) }}
                  </div>
                </div>
                <div class="fq-row__badges tabular-nums">
                  <el-tag
                    v-if="cand.eligibleLocal"
                    size="small"
                    :type="cand.hasSavedPassword ? 'success' : 'warning'"
                    effect="plain"
                    disable-transitions
                  >
                    {{ cand.hasSavedPassword ? tt("已存密码", "Saved pwd") : tt("未存密码", "No pwd") }}
                  </el-tag>
                  <el-tag
                    size="small"
                    :type="cand.isFull740 ? 'warning' : cand.aliasCount === 0 ? 'success' : 'info'"
                    effect="plain"
                    disable-transitions
                  >
                    {{
                      cand.isFull740
                        ? tt("{n} 邮箱 · 已满", "{n} · Full", { n: formatNum(cand.aliasCount) })
                        : cand.aliasCount === 0
                          ? tt("0 邮箱 · 新号", "0 · Fresh")
                          : tt("{n} 邮箱", "{n} aliases", { n: formatNum(cand.aliasCount) })
                    }}
                  </el-tag>
                  <el-tag v-if="cand.eligibleLocal" size="small" type="success" effect="light" disable-transitions>
                    {{ tt("可拉入", "Ready") }}
                  </el-tag>
                  <el-tag v-else size="small" :type="cand.regionMismatch ? 'danger' : 'warning'" effect="plain" disable-transitions>
                    {{ tt("受限", "Blocked") }}
                  </el-tag>
                </div>
              </div>
            </label>
          </div>

          <div class="fq-options-bar lg-crystal-subrow">
            <el-checkbox v-model="autoJoinStorage" size="small" :disabled="isChallengeFrozen">
              {{ tt("入组后自动启用家庭共享空间", "Switch to family shared storage automatically") }}
            </el-checkbox>
            <div class="fq-options-bar__pwd-status">
              <template v-if="selectedCandidateIds.length === 0">
                <span class="fq-hint">
                  {{ tt("已存密码的账号将自动免输；勾选未存密码账号时可原地补填", "Saved passwords auto-fill; missing ones can be entered inline") }}
                </span>
              </template>
              <template v-else-if="selectedMissingPasswordCandidates.length === 0">
                <el-tag size="small" type="success" effect="plain" disable-transitions>
                  {{ tt("已存密码 · 免输", "Saved · Auto") }}
                </el-tag>
                <span class="fq-hint">
                  {{
                    selectedCandidateIds.length === 1
                      ? tt("将自动使用该账号已保存的 Apple 密码", "Will use this account's saved Apple password")
                      : tt("已选 {n} 个账号均已保存密码，将自动免输串行拉入", "All {n} selected accounts have saved passwords", { n: selectedCandidateIds.length })
                  }}
                </span>
                <el-button
                  v-if="selectedCandidateIds.length === 1"
                  size="small"
                  link
                  type="primary"
                  :disabled="isChallengeFrozen"
                  @click="toggleSinglePasswordOverride"
                >
                  {{ showSinglePasswordOverride ? tt("收起覆盖", "Hide") : tt("临时覆盖密码", "Override") }}
                </el-button>
              </template>
              <template v-else>
                <el-tag size="small" type="warning" effect="plain" disable-transitions>
                  {{ tt("需补填 {n} 个密码", "{n} password(s) needed", { n: selectedMissingPasswordCandidates.length }) }}
                </el-tag>
                <span class="fq-hint">
                  {{ tt("请在下方填写未存密码账号的临时登录密码", "Enter temporary passwords below for accounts without saved credentials") }}
                </span>
              </template>
            </div>
            <el-input
              v-if="selectedCandidateIds.length === 1 && selectedMissingPasswordCandidates.length === 0 && showSinglePasswordOverride"
              v-model="targetPasswordOverride"
              size="small"
              type="password"
              show-password
              autocomplete="off"
              class="fq-options-bar__pwd"
              :disabled="isChallengeFrozen"
              :placeholder="tt('临时覆盖密码（留空继续使用已存密码）', 'Temporary password override (leave blank for saved)')"
            />
          </div>

          <div v-if="selectedMissingPasswordCandidates.length > 0" class="fq-missing-pwd-box lg-crystal-subrow">
            <div class="fq-missing-pwd-box__head">
              <strong>{{ tt("待补填临时密码（仅未保存密码的已选账号）", "Temporary Passwords (Selected Accounts Without Saved Password)") }}</strong>
              <small class="fq-hint">{{ tt("仅用于本次拉入，不修改账号配置；如需永久免输请在账号编辑页保存密码", "Used for this join only; save in account settings to skip next time") }}</small>
            </div>
            <div v-for="cand in selectedMissingPasswordCandidates" :key="`mpwd-${cand.accountId}`" class="fq-missing-pwd-row">
              <strong class="fq-email">{{ cand.email }}</strong>
              <el-input
                :model-value="rowPasswords[Number(cand.accountId)] || ''"
                size="small"
                type="password"
                show-password
                autocomplete="off"
                class="fq-missing-pwd-row__input"
                :disabled="isChallengeFrozen"
                :placeholder="tt('填写该账号 Apple 登录密码', 'Enter Apple password for this account')"
                @update:model-value="setRowPassword(cand.accountId, $event)"
              />
            </div>
          </div>
        </template>

        <!-- Tab 1B: 组织者当前成员列表（原地移出腾位） -->
        <template v-else>
          <div v-if="inviteLoading && organizerMembers.length === 0" class="fq-empty-box lg-crystal-subrow" role="status">
            <el-icon class="is-loading"><Loading /></el-icon>
            <span>{{ tt("正在读取家庭成员名单…", "Loading family members…") }}</span>
          </div>
          <div v-else-if="organizerMembers.length === 0" class="fq-empty-box lg-crystal-subrow">
            <span>{{ tt("当前家庭组暂无其他成员，切回「拉入新成员」即可直接添加。", "No other members in this family yet.") }}</span>
          </div>
          <div v-else class="fq-list" role="list">
            <div
              v-for="mem in organizerMembers"
              :key="`mem-${mem.memberKey || mem.appleId || mem.dsid}`"
              class="fq-row lg-crystal-subrow"
              role="listitem"
            >
              <div class="fq-row__main">
                <div class="fq-row__head">
                  <el-tag size="small" :type="mem.isOrganizer ? 'success' : mem.isChild ? 'warning' : 'info'" effect="plain" disable-transitions>
                    {{ mem.isOrganizer ? tt("组织者", "Organizer") : mem.isChild ? tt("儿童", "Child") : tt("成员", "Member") }}
                  </el-tag>
                  <strong class="fq-email">{{ mem.localEmail || mem.appleId || mem.displayName }}</strong>
                  <small v-if="mem.localName || mem.displayName" class="fq-note">{{ mem.localName || mem.displayName }}</small>
                </div>
                <div class="fq-row__sub">
                  <span>{{ mem.storageSource === "family" ? tt("已用家庭共享空间", "Using shared storage") : tt("个人空间", "Personal storage") }}</span>
                  <span v-if="mem.localAccountId"> · #{{ mem.localAccountId }}</span>
                </div>
              </div>
              <div class="fq-row__badges tabular-nums">
                <el-tag
                  v-if="mem.localAliasCount !== null"
                  size="small"
                  :type="mem.localAliasCount >= ALIAS_FULL_THRESHOLD ? 'warning' : 'info'"
                  effect="plain"
                  disable-transitions
                >
                  {{
                    mem.localAliasCount >= ALIAS_FULL_THRESHOLD
                      ? tt("{n} 邮箱 · 已满可移出", "{n} · Full", { n: formatNum(mem.localAliasCount) })
                      : tt("{n} 邮箱", "{n} aliases", { n: formatNum(mem.localAliasCount) })
                  }}
                </el-tag>
                <el-popconfirm
                  v-if="!mem.isOrganizer && !mem.isChild"
                  :title="tt('确认将 {email} 移出该家庭组并腾出空位？', 'Remove {email} from this family?', { email: mem.localEmail || mem.appleId || mem.displayName })"
                  :confirm-button-text="tt('移出', 'Remove')"
                  :cancel-button-text="t('common.cancel', {}, '取消')"
                  confirm-button-type="danger"
                  @confirm="handleRemoveMember(mem)"
                >
                  <template #reference>
                    <el-button
                      size="small"
                      type="danger"
                      plain
                      :loading="removingMemberKey === resolveMemberActionKey(mem)"
                      :disabled="isOperationLocked || isChallengeFrozen"
                    >
                      {{ tt("移出", "Remove") }}
                    </el-button>
                  </template>
                </el-popconfirm>
              </div>
            </div>
          </div>
        </template>
      </template>

      <!-- ==================== 模式 2：未入组账号原地入组 / 主号建组 ==================== -->
      <template v-else-if="activeMode === 'join' && activeAccount">
        <div class="fq-hero lg-crystal-subrow">
          <div class="fq-hero__info">
            <div class="fq-hero__title-row">
              <el-tag size="small" :type="activeAccount.accountRole === 'member' ? 'warning' : 'info'" effect="plain" disable-transitions>
                {{ activeAccount.accountRole === "member" ? t("accountsSec.roles.member", {}, "子号") : t("accountsSec.roles.primary", {}, "主号") }}
              </el-tag>
              <el-tag v-if="formatRegion(activeAccount)" size="small" type="info" effect="plain" disable-transitions>
                {{ formatRegion(activeAccount) }}
              </el-tag>
              <strong class="fq-email">{{ activeAccount.email }}</strong>
              <el-tag
                size="small"
                :type="isAliasCountFull(activeAccount) ? 'warning' : Number(activeAccount.aliasCount || 0) === 0 ? 'success' : 'info'"
                effect="plain"
                disable-transitions
              >
                {{ tt("{n} 邮箱", "{n} aliases", { n: formatNum(activeAccount.aliasCount || 0) }) }}
              </el-tag>
            </div>
            <div class="fq-hero__meta">
              <span>{{ tt("当前未加入任何家庭组 · 主号与子号均可直接加入有空位家庭组", "Not in a family · Both primaries and members can join an open family") }}</span>
            </div>
          </div>
          <div class="fq-hero__actions">
            <el-button size="small" link type="primary" :disabled="isOperationLocked" @click="goToAccountFamilyTab(activeAccount.id)">
              {{ tt("完整家庭页 ↗", "Full Family Page ↗") }}
            </el-button>
          </div>
        </div>

        <el-alert
          v-if="!isNativeAuthenticated(activeAccount)"
          type="warning"
          show-icon
          :closable="false"
          :title="tt('该账号尚未完成原生设备登录，入组或建组前请先完成设备登录。', 'Native device login is required before joining or creating a family.')"
        >
          <template #default>
            <el-button size="small" type="warning" plain style="margin-top: 6px" :disabled="isOperationLocked" @click="goToAccountFamilyTab(activeAccount.id)">
              {{ tt("前往设备登录 ↗", "Go to Device Login ↗") }}
            </el-button>
          </template>
        </el-alert>

        <!-- 未入组主号：原地新建家庭组快捷卡 -->
        <div v-if="activeAccount.accountRole !== 'member'" class="fq-create-card lg-crystal-subrow">
          <div class="fq-create-card__copy">
            <strong>{{ tt("方式 A：由该主号原地新建家庭组", "Option A: Create a New Family Group") }}</strong>
            <small>{{ tt("创建成功后将自动切换到「拉人」视图，直接挑选未入组账号拉进组。", "After creation, this dialog switches straight to member invite mode.") }}</small>
          </div>
          <el-button
            type="success"
            plain
            size="small"
            :loading="creatingFamily"
            :disabled="isOperationLocked || isChallengeFrozen || !isNativeAuthenticated(activeAccount)"
            @click="handleCreateFamilyInPlace"
          >
            {{ tt("原地创建家庭组", "Create Family Now") }}
          </el-button>
        </div>

        <!-- 选择要加入的目标家庭组 -->
        <div class="fq-section-head">
          <strong>{{ activeAccount.accountRole !== "member" ? tt("方式 B：加入现有家庭组", "Option B: Join an Existing Family") : tt("选择要加入的目标家庭组", "Select Target Family Group") }}</strong>
          <div class="fq-section-head__tools">
            <el-input
              v-model="organizerSearch"
              size="small"
              clearable
              :prefix-icon="Search"
              :placeholder="tt('搜索组织者邮箱或备注…', 'Search organizer…')"
              class="fq-section-head__search"
              :disabled="isOperationLocked || isChallengeFrozen"
            />
            <el-checkbox v-model="showFullOrganizers" size="small" :disabled="isOperationLocked || isChallengeFrozen">
              {{ tt("显示已满 6/6", "Show full") }}
            </el-checkbox>
          </div>
        </div>

        <div v-if="organizersLoading && targetOrganizers.length === 0" class="fq-empty-box lg-crystal-subrow" role="status">
          <el-icon class="is-loading"><Loading /></el-icon>
          <span>{{ tt("正在加载可用家庭组…", "Loading open families…") }}</span>
        </div>
        <div v-else-if="targetOrganizers.length === 0" class="fq-empty-box lg-crystal-subrow">
          <span>{{ tt("暂无有空位的家庭组织者，可先由某个主号创建家庭组或清理满员组空位。", "No open family organizers found.") }}</span>
        </div>
        <div v-else class="fq-list" role="radiogroup" :aria-label="tt('目标家庭组列表', 'Target families')">
          <label
            v-for="org in targetOrganizers"
            :key="`org-${org.id}`"
            class="fq-row lg-crystal-subrow"
            :class="{
              'is-selected': Number(selectedOrganizerId) === Number(org.id),
              'is-disabled': org.seats.isFull || isChallengeFrozen,
            }"
          >
            <el-radio
              :model-value="selectedOrganizerId"
              :value="Number(org.id)"
              :disabled="isOperationLocked || isChallengeFrozen || org.seats.isFull"
              @update:model-value="selectedOrganizerId = Number($event)"
            >
              <span class="sr-only">{{ org.email }}</span>
            </el-radio>
            <div class="fq-row__body">
              <div class="fq-row__main">
                <div class="fq-row__head">
                  <el-tag v-if="formatRegion(org)" size="small" :type="org.marketMismatch ? 'danger' : 'info'" effect="plain" disable-transitions>
                    {{ formatRegion(org) }}
                  </el-tag>
                  <strong class="fq-email">{{ org.email }}</strong>
                  <small v-if="org.name" class="fq-note">{{ org.name }}</small>
                </div>
                <div v-if="org.marketMismatch || !org.nativeReady" class="fq-row__sub fq-row__sub--warn">
                  <span v-if="org.marketMismatch">{{ tt("与当前账号分区不一致，可能被 Apple 拒绝", "Region mismatch with target account") }}</span>
                  <span v-if="org.marketMismatch && !org.nativeReady"> · </span>
                  <span v-if="!org.nativeReady">{{ tt("组织者未完成原生登录", "Organizer native login missing") }}</span>
                </div>
              </div>
              <div class="fq-row__badges tabular-nums">
                <el-tag size="small" :type="org.seats.isFull ? 'warning' : 'success'" effect="plain" disable-transitions>
                  {{ org.seats.isFull ? tt("6/6 已满", "6/6 Full") : tt("{cur}/6 · 余{rem}位", "{cur}/6 · {rem} left", { cur: org.seats.current, rem: org.seats.remaining }) }}
                </el-tag>
              </div>
            </div>
          </label>
        </div>

        <div class="fq-options-bar lg-crystal-subrow">
          <el-checkbox v-model="autoJoinStorage" size="small" :disabled="isOperationLocked || isChallengeFrozen">
            {{ tt("入组后自动启用家庭共享空间", "Switch to family shared storage automatically") }}
          </el-checkbox>
          <div v-if="activeAccount.hasSavedPassword" class="fq-options-bar__pwd-status">
            <el-tag size="small" type="success" effect="plain" disable-transitions>
              {{ tt("已存密码 · 免输", "Saved · Auto") }}
            </el-tag>
            <span class="fq-hint">{{ tt("已保存 Apple 密码，入组自动免输", "Saved Apple password ready") }}</span>
            <el-button
              size="small"
              link
              type="primary"
              :disabled="isOperationLocked || isChallengeFrozen"
              @click="toggleSinglePasswordOverride"
            >
              {{ showSinglePasswordOverride ? tt("收起覆盖", "Hide") : tt("临时覆盖密码", "Override") }}
            </el-button>
          </div>
          <el-input
            v-if="!activeAccount.hasSavedPassword || showSinglePasswordOverride"
            v-model="targetPasswordOverride"
            size="small"
            type="password"
            show-password
            autocomplete="off"
            class="fq-options-bar__pwd"
            :disabled="isOperationLocked || isChallengeFrozen"
            :placeholder="
              activeAccount.hasSavedPassword
                ? tt('临时覆盖密码（留空继续用已存密码）', 'Temporary override (leave blank for saved)')
                : tt('本账号尚未保存密码，请填写本次密码', 'No saved password; enter password for this join')
            "
          />
        </div>
      </template>

      <!-- ==================== 模式 3：成员原地管理 / 退组换组 ==================== -->
      <template v-else-if="activeMode === 'member' && activeAccount">
        <div class="fq-hero lg-crystal-subrow">
          <div class="fq-hero__info">
            <div class="fq-hero__title-row">
              <el-tag size="small" type="warning" effect="plain" disable-transitions>
                {{ tt("家庭成员", "Family Member") }}
              </el-tag>
              <el-tag v-if="formatRegion(activeAccount)" size="small" type="info" effect="plain" disable-transitions>
                {{ formatRegion(activeAccount) }}
              </el-tag>
              <strong class="fq-email">{{ activeAccount.email }}</strong>
              <el-tag
                size="small"
                :type="isAliasCountFull(activeAccount) ? 'warning' : 'info'"
                effect="plain"
                disable-transitions
              >
                {{ tt("{n} 邮箱", "{n} aliases", { n: formatNum(activeAccount.aliasCount || 0) }) }}
              </el-tag>
            </div>
            <div class="fq-hero__meta">
              <span v-if="activeAccount.familyOrganizerEmail">
                {{ tt("所属家庭组织者：{email}", "Organizer: {email}", { email: activeAccount.familyOrganizerEmail }) }}
              </span>
              <span v-else>{{ tt("当前已在家庭组中", "Currently in a family group") }}</span>
            </div>
          </div>
          <div class="fq-hero__actions">
            <el-button size="small" link type="primary" :disabled="isOperationLocked" @click="goToAccountFamilyTab(activeAccount.id)">
              {{ tt("完整家庭页 ↗", "Full Family Page ↗") }}
            </el-button>
          </div>
        </div>

        <div v-if="memberLeftDone" class="fq-create-card lg-crystal-subrow">
          <div class="fq-create-card__copy">
            <strong>{{ tt("已退出原家庭组", "Left Previous Family Group") }}</strong>
            <small>{{ tt("现在可以直接原地将其加入另一个有空位的家庭组。", "You can now join another open family right here.") }}</small>
          </div>
          <el-button type="primary" size="small" :disabled="isOperationLocked" @click="switchLeftMemberToJoin">
            {{ tt("立即加入其他家庭组", "Join Another Family") }}
          </el-button>
        </div>

        <div v-else class="fq-member-panel lg-crystal-subrow">
          <div class="fq-member-panel__row">
            <span>{{ tt("家庭共享空间状态", "Shared Storage Status") }}</span>
            <strong v-if="memberStatusLoading">{{ t("common.loading", {}, "加载中…") }}</strong>
            <strong v-else>
              {{
                memberFamilyStatus?.storageSource === "family" || memberFamilyStatus?.snapshot?.storageParticipating
                  ? tt("已使用家庭共享空间", "Using Family Shared Storage")
                  : tt("使用个人空间", "Using Personal Storage")
              }}
            </strong>
          </div>
          <div class="fq-member-panel__actions">
            <el-button
              v-if="memberFamilyStatus?.snapshot && !memberFamilyStatus.snapshot.storageParticipating && memberFamilyStatus.snapshot.storageAvailable"
              size="small"
              type="primary"
              plain
              :loading="joiningStorage"
              :disabled="isOperationLocked"
              @click="handleJoinMemberStorage"
            >
              {{ tt("启用家庭共享空间", "Use Family Storage") }}
            </el-button>
            <el-popconfirm
              :title="tt('确认退出当前家庭组？退出后可立即在此弹窗加入其他家庭组。', 'Leave the current family group?')"
              :confirm-button-text="tt('确认退组', 'Leave Family')"
              :cancel-button-text="t('common.cancel', {}, '取消')"
              confirm-button-type="danger"
              @confirm="handleLeaveFamily"
            >
              <template #reference>
                <el-button size="small" type="danger" plain :loading="leavingFamily" :disabled="isOperationLocked">
                  {{ tt("原地退出家庭组", "Leave Family Group") }}
                </el-button>
              </template>
            </el-popconfirm>
          </div>
        </div>
      </template>

      <!-- ==================== 模式 4：批量拉入指定家庭组 ==================== -->
      <template v-else-if="activeMode === 'batch-join'">
        <div class="fq-section-head">
          <strong>{{ tt("步骤 1：选择目标家庭组（有空位组织者）", "Step 1: Choose Target Family Organizer") }}</strong>
          <el-input
            v-model="organizerSearch"
            size="small"
            clearable
            :prefix-icon="Search"
            :placeholder="tt('搜索组织者…', 'Search organizer…')"
            style="width: 210px"
            :disabled="isChallengeFrozen"
          />
        </div>

        <div v-if="organizersLoading && targetOrganizers.length === 0" class="fq-empty-box lg-crystal-subrow" role="status">
          <el-icon class="is-loading"><Loading /></el-icon>
          <span>{{ tt("正在加载有空位的家庭组织者…", "Loading open organizers…") }}</span>
        </div>
        <div v-else-if="targetOrganizers.length === 0" class="fq-empty-box lg-crystal-subrow">
          <span>{{ tt("当前没有剩余空位的家庭组织者，请先新建家庭组或移出满员组成员。", "No family organizers with available seats.") }}</span>
        </div>
        <div v-else class="fq-org-grid" role="radiogroup">
          <label
            v-for="org in targetOrganizers"
            :key="`borg-${org.id}`"
            class="fq-org-card lg-crystal-subrow"
            :class="{ 'is-selected': Number(selectedOrganizerId) === Number(org.id), 'is-disabled': isOperationLocked || isChallengeFrozen }"
          >
            <el-radio
              :model-value="selectedOrganizerId"
              :value="Number(org.id)"
              :disabled="isOperationLocked || isChallengeFrozen"
              @update:model-value="selectedOrganizerId = Number($event)"
            >
              <span class="sr-only">{{ org.email }}</span>
            </el-radio>
            <div class="fq-org-card__copy">
              <strong class="fq-email" :title="org.email">{{ org.email }}</strong>
              <div class="fq-org-card__meta">
                <el-tag v-if="formatRegion(org)" size="small" type="info" effect="plain" disable-transitions>{{ formatRegion(org) }}</el-tag>
                <el-tag size="small" type="success" effect="plain" disable-transitions>
                  {{ tt("{cur}/6 · 余{rem}位", "{cur}/6 · {rem} left", { cur: org.seats.current, rem: org.seats.remaining }) }}
                </el-tag>
              </div>
            </div>
          </label>
        </div>

        <div class="fq-section-head">
          <strong>
            {{
              tt("步骤 2：核对已选待拉入账号（可执行 {ready} / 共 {total}）", "Step 2: Review Selected Targets ({ready} ready / {total})", {
                ready: batchEvaluation.readyCount,
                total: batchEvaluation.items.length,
              })
            }}
          </strong>
          <div class="fq-section-head__tools">
            <el-button
              v-if="batchEvaluation.blockerCount > 0"
              size="small"
              type="warning"
              plain
              :disabled="isChallengeFrozen"
              @click="pruneBatchBlockers"
            >
              {{ tt("移除冲突项 ({n})", "Drop Blocked ({n})", { n: batchEvaluation.blockerCount }) }}
            </el-button>
            <el-button
              v-if="batchEvaluation.full740WarnCount > 0"
              size="small"
              plain
              :disabled="isChallengeFrozen"
              @click="pruneBatchFull740"
            >
              {{ tt("剔除 ≥740 满额 ({n})", "Drop ≥740 ({n})", { n: batchEvaluation.full740WarnCount }) }}
            </el-button>
          </div>
        </div>

        <el-alert
          v-if="batchEvaluation.exceedsSeats"
          type="warning"
          show-icon
          :closable="false"
          :title="
            tt(
              '可执行账号数 ({ready}) 超过该家庭组剩余空位 ({rem})，请先删减或仅拉入前 {rem} 个账号。',
              '{ready} ready accounts exceed {rem} remaining seat(s). Remove extra accounts or only the first {rem} will be processed.',
              { ready: batchEvaluation.readyCount, rem: batchEvaluation.remainingSeats },
            )
          "
        />

        <div class="fq-list fq-list--compact" role="list">
          <div
            v-for="item in batchEvaluation.items"
            :key="`bitem-${item.accountId}`"
            class="fq-row lg-crystal-subrow"
            :class="{ 'is-disabled': !item.canJoin }"
            role="listitem"
          >
            <div class="fq-row__main">
              <div class="fq-row__head">
                <el-tag size="small" :type="item.account.accountRole === 'member' ? 'warning' : 'info'" effect="plain" disable-transitions>
                  {{ item.account.accountRole === "member" ? t("accountsSec.roles.member", {}, "子号") : t("accountsSec.roles.primary", {}, "主号") }}
                </el-tag>
                <el-tag v-if="formatRegion(item.account)" size="small" type="info" effect="plain" disable-transitions>
                  {{ formatRegion(item.account) }}
                </el-tag>
                <strong class="fq-email">{{ item.account.email || `#${item.accountId}` }}</strong>
              </div>
              <div v-if="item.blockerCode" class="fq-row__sub fq-row__sub--warn">
                {{ formatBlockerCode(item.blockerCode) }}
              </div>
            </div>
            <div class="fq-row__badges tabular-nums">
              <el-tag
                v-if="item.canJoin"
                size="small"
                :type="item.account.hasSavedPassword ? 'success' : 'warning'"
                effect="plain"
                disable-transitions
              >
                {{ item.account.hasSavedPassword ? tt("已存密码", "Saved pwd") : tt("未存密码", "No pwd") }}
              </el-tag>
              <el-tag size="small" :type="item.isFull740 ? 'warning' : item.aliasCount === 0 ? 'success' : 'info'" effect="plain" disable-transitions>
                {{ item.isFull740 ? tt("{n} · 已满", "{n} · Full", { n: formatNum(item.aliasCount) }) : tt("{n} 邮箱", "{n} aliases", { n: formatNum(item.aliasCount) }) }}
              </el-tag>
              <el-tag size="small" :type="item.canJoin ? 'success' : 'danger'" effect="plain" disable-transitions>
                {{ item.canJoin ? tt("可拉入", "Ready") : tt("冲突", "Blocked") }}
              </el-tag>
              <el-button
                size="small"
                link
                type="info"
                :disabled="isChallengeFrozen"
                @click="removeBatchTarget(item.accountId)"
              >
                {{ tt("移除", "Drop") }}
              </el-button>
            </div>
            <div v-if="item.canJoin && !item.account.hasSavedPassword" class="fq-row__inline-pwd">
              <el-input
                :model-value="rowPasswords[item.accountId] || ''"
                size="small"
                type="password"
                show-password
                autocomplete="off"
                :disabled="isChallengeFrozen"
                :placeholder="tt('该号未保存密码，填写本次临时 Apple 密码', 'No saved password; enter temporary Apple password')"
                @update:model-value="setRowPassword(item.accountId, $event)"
              />
            </div>
          </div>
        </div>

        <div class="fq-options-bar lg-crystal-subrow">
          <el-checkbox v-model="autoJoinStorage" size="small" :disabled="isChallengeFrozen">
            {{ tt("入组后自动启用家庭共享空间", "Switch to family shared storage automatically") }}
          </el-checkbox>
          <span class="fq-hint">
            {{
              batchMissingPasswordCount > 0
                ? tt("有 {n} 个可执行账号未保存密码，请在上方对应行填写临时密码；遇 2FA 自动暂停原地校验。", "{n} ready account(s) have no saved password; fill them inline above.", { n: batchMissingPasswordCount })
                : tt("可执行账号均已保存密码，将自动免输串行拉入；遇 2FA 自动暂停原地校验。", "All ready accounts have saved passwords; runs sequentially and pauses inline for 2FA.")
            }}
          </span>
        </div>
      </template>

      <!-- ==================== 共用：原地 2FA 验证区 ==================== -->
      <div v-if="active2FA" class="fq-2fa-panel lg-crystal-subrow">
        <div class="fq-2fa-panel__head">
          <strong>{{ tt("需要完成目标账号双重认证", "Two-Factor Verification Required") }}</strong>
          <el-tag size="small" type="warning" effect="plain" disable-transitions>{{ active2FA.targetEmail || `#${active2FA.targetAccountId}` }}</el-tag>
        </div>
        <p class="fq-2fa-panel__desc">
          {{ tt("完成验证码核验后将自动入组（批量模式会自动继续队列中剩余账号）。", "Submitting the 6-digit code completes enrollment and resumes remaining targets.") }}
        </p>

        <div class="fq-2fa-panel__controls">
          <el-radio-group v-model="active2FA.method" size="small" :disabled="is2FABusy">
            <el-radio-button v-if="!active2FA.noTrustedDevices" value="trusted_device">
              {{ active2FA.localCodeEligible ? tt("本机虚拟设备", "Local Device") : tt("受信任设备", "Trusted Device") }}
            </el-radio-button>
            <el-radio-button v-if="active2FA.trustedPhones.length > 0" value="sms">
              {{ tt("短信验证码", "SMS") }}
            </el-radio-button>
          </el-radio-group>

          <el-select
            v-if="active2FA.method === 'sms' && active2FA.trustedPhones.length > 0"
            v-model="active2FA.selectedPhoneId"
            size="small"
            style="min-width: 180px; flex: 1 1 180px"
            :disabled="is2FABusy"
          >
            <el-option v-for="phone in active2FA.trustedPhones" :key="phone.id" :label="phone.label || phone.number || `#${phone.id}`" :value="phone.id" />
          </el-select>

          <el-button
            v-if="active2FA.method === 'trusted_device' && active2FA.localCodeEligible"
            size="small"
            type="success"
            plain
            :loading="fetchingLocalCode"
            :disabled="is2FABusy"
            @click="handleFillLocal2FACode"
          >
            {{ tt("一键填入本机 6 位码", "Fill Local 6-Digit Code") }}
          </el-button>

          <el-button
            size="small"
            plain
            :loading="requesting2FACode"
            :disabled="is2FABusy || (active2FA.method === 'sms' && !active2FA.selectedPhoneId)"
            @click="handleResend2FACode"
          >
            {{ active2FA.method === "sms" ? tt("发送短信码", "Send SMS") : tt("重发设备码", "Resend Code") }}
          </el-button>
        </div>

        <div class="fq-2fa-panel__submit">
          <el-input
            v-model="active2FA.code"
            maxlength="6"
            inputmode="numeric"
            autocomplete="one-time-code"
            placeholder="000000"
            style="max-width: 160px"
            :disabled="is2FABusy"
            @keyup.enter="handleSubmit2FA"
          />
          <el-button
            type="primary"
            size="small"
            :loading="verifying2FA"
            :disabled="is2FABusy || !/^\d{6}$/.test(String(active2FA.code || '').trim())"
            @click="handleSubmit2FA"
          >
            {{ tt("验证并继续", "Verify & Continue") }}
          </el-button>
          <el-button v-if="queueEntries.length > 1" size="small" plain :disabled="is2FABusy" @click="handleSkip2FAAndContinue">
            {{ tt("跳过此号继续", "Skip & Continue") }}
          </el-button>
          <el-button v-else size="small" plain :disabled="is2FABusy" @click="cancelActive2FA">
            {{ t("common.cancel", {}, "取消") }}
          </el-button>
        </div>
      </div>

      <!-- ==================== 共用：串行拉入进度回执 ==================== -->
      <div v-if="queueEntries.length > 0" class="fq-queue-panel">
        <div class="fq-queue-panel__head">
          <strong>
            {{
              tt("执行进度：成功 {ok} · 失败 {fail} · 共 {total}", "Progress: {ok} joined · {fail} failed · {total} total", {
                ok: queueSummary.done,
                fail: queueSummary.failed,
                total: queueSummary.total,
              })
            }}
          </strong>
          <el-button
            v-if="!queueRunning && !active2FA && retryableFailedEntries.length > 0"
            size="small"
            type="warning"
            plain
            :disabled="isOperationLocked || (activeMode === 'batch-join' && (!selectedOrganizerLiveObj || selectedOrganizerLiveObj.seats.isFull)) || (activeMode === 'invite' && organizerSeats.isFull)"
            @click="retryFailedQueueEntries"
          >
            {{ tt("仅重试失败项 ({n})", "Retry Failed ({n})", { n: retryableFailedEntries.length }) }}
          </el-button>
        </div>
        <div class="fq-queue-list">
          <div v-for="entry in queueEntries" :key="`q-${entry.targetAccountId}`" class="fq-queue-row lg-crystal-subrow">
            <div class="fq-queue-row__top">
              <strong class="fq-email">{{ entry.email }}</strong>
              <div class="fq-queue-row__status">
                <el-tag size="small" :type="queueEntryTone(entry.status)" effect="plain" disable-transitions>
                  {{ queueEntryLabel(entry.status) }}
                </el-tag>
                <el-button
                  v-if="entry.status === 'failed' && entry.needsMailSetup"
                  size="small"
                  link
                  type="primary"
                  :disabled="isOperationLocked"
                  @click="goToAccountMailSetup(entry.targetAccountId)"
                >
                  {{ tt("去激活 iCloud ↗", "Activate iCloud ↗") }}
                </el-button>
                <small v-if="entry.message" class="fq-queue-row__msg" :class="{ 'is-error': entry.status === 'failed' }">{{ entry.message }}</small>
              </div>
            </div>
            <div v-if="entry.status === 'failed' && entry.needsPassword && !queueRunning && !active2FA" class="fq-queue-row__fix">
              <el-input
                :model-value="rowPasswords[entry.targetAccountId] || ''"
                size="small"
                type="password"
                show-password
                autocomplete="off"
                :placeholder="tt('原地补填该账号 Apple 密码，然后点击「仅重试失败项」', 'Enter Apple password here, then click Retry Failed')"
                @update:model-value="setRowPassword(entry.targetAccountId, $event)"
              />
            </div>
          </div>
        </div>
      </div>
    </div>

    <template #footer>
      <div class="fq-footer">
        <el-button :disabled="isOperationLocked" @click="handleVisibleChange(false)">
          {{ hasMutated ? tt("完成并刷新列表", "Done & Refresh") : t("common.cancel", {}, "取消") }}
        </el-button>

        <el-button
          v-if="activeMode === 'invite' && inviteSubTab === 'invite'"
          type="primary"
          :loading="queueRunning"
          :disabled="isOperationLocked || isChallengeFrozen || selectedCandidateIds.length === 0 || organizerSeats.isFull"
          @click="startInviteQueue"
        >
          {{
            selectedCandidateIds.length > 0
              ? tt("拉入已选 ({n})", "Add Selected ({n})", { n: selectedCandidateIds.length })
              : tt("请先勾选候选账号", "Select Candidates First")
          }}
        </el-button>

        <el-button
          v-else-if="activeMode === 'join'"
          type="primary"
          :loading="(actionBusy && !creatingFamily) || seatConfirming"
          :disabled="isOperationLocked || isChallengeFrozen || !selectedOrganizerLiveObj || selectedOrganizerLiveObj.seats.isFull || !isNativeAuthenticated(activeAccount)"
          @click="handleJoinSelectedOrganizer"
        >
          {{ tt("立即加入此家庭组", "Join Selected Family") }}
        </el-button>

        <el-button
          v-else-if="activeMode === 'batch-join'"
          type="primary"
          :loading="queueRunning || seatConfirming"
          :disabled="isOperationLocked || isChallengeFrozen || !selectedOrganizerLiveObj || selectedOrganizerLiveObj.seats.isFull || batchEvaluation.readyCount === 0"
          @click="startBatchJoinQueue"
        >
          {{
            tt("开始顺序拉入 ({n})", "Start Sequential Join ({n})", {
              n: Math.min(batchEvaluation.readyCount, Math.max(0, batchEvaluation.remainingSeats)),
            })
          }}
        </el-button>
      </div>
    </template>
  </el-dialog>
</template>

<script setup>
import { Loading, Refresh, Search } from "@element-plus/icons-vue";
import { ElMessage } from "element-plus";
import { computed, ref, watch } from "vue";
import { useRouter } from "vue-router";

import {
  addAccountFamilyMember,
  createAccountFamily,
  generateAccountDeviceCode,
  getAccountFamilyCandidates,
  getAccountFamilyStatus,
  getAllAccounts,
  joinAccountFamilyStorage,
  joinOrganizerFamily,
  leaveAccountFamily,
  refreshAccountFamilyStatus,
  removeAccountFamilyMember,
  requestAddAccountFamilyMemberCode,
  verifyAddAccountFamilyMember,
} from "../../api/admin.js";
import RequestAlert from "../RequestAlert.vue";
import { useI18n } from "../../i18n/index.js";
import { useAuth } from "../../stores/auth.js";
import {
  ALIAS_FULL_THRESHOLD,
  evaluateBatchJoinTargets,
  filterAndSortInviteCandidates,
  filterAndSortTargetOrganizers,
  isAliasCountFull,
  isNativeAuthenticated,
  resolveFamilySeats,
} from "../../utils/accountFamilyQuickFilter.js";
import { formatAccountRegionBadge } from "../../utils/accountFamilyTree.js";
import { successMessage } from "../../utils/feedback.js";
import { formatNumber as formatNum } from "../../utils/format.js";
import { resolveFamilyPreconditionSetupTarget } from "../../utils/twoFactorCopy.js";

const props = defineProps({
  modelValue: { type: Boolean, default: false },
  mode: { type: String, default: "invite" }, // invite | join | member | batch-join
  account: { type: Object, default: null },
  batchAccounts: { type: Array, default: () => [] },
  knownAccounts: { type: Array, default: () => [] },
});

const emit = defineEmits(["update:modelValue", "completed"]);

const router = useRouter();
const auth = useAuth();
const { t, tt } = useI18n();

const activeMode = ref("invite");
const activeAccount = ref(null);
const hasMutated = ref(false);
const globalError = ref(null);

// 组织者拉人 / 成员管理状态
const inviteSubTab = ref("invite");
const inviteLoading = ref(false);
const candidates = ref([]);
const organizerFamilyStatus = ref(null);
const candidateSearch = ref("");
const candidateAliasFilter = ref("all"); // all | zero | under_740 | full_740
const candidateRoleFilter = ref("all"); // all | primary | member
const candidateHideFull740 = ref(true);
const candidateOnlyEligible = ref(true);
const selectedCandidateIds = ref([]);
const removingMemberKey = ref("");

// 入组 & 批量入组状态
const organizersLoading = ref(false);
const allOrganizerRows = ref([]);
const organizerSearch = ref("");
const showFullOrganizers = ref(false);
const selectedOrganizerId = ref(null);
const selectedOrganizerLiveStatus = ref(null);
const creatingFamily = ref(false);
const batchTargetRows = ref([]);

// 成员模式状态
const memberStatusLoading = ref(false);
const memberFamilyStatus = ref(null);
const leavingFamily = ref(false);
const joiningStorage = ref(false);
const memberLeftDone = ref(false);

// 共享选项与串行队列 / 2FA 状态
const autoJoinStorage = ref(true);
const targetPasswordOverride = ref("");
const showSinglePasswordOverride = ref(false);
const rowPasswords = ref({});
const actionBusy = ref(false);
const seatConfirming = ref(false);
const queueRunning = ref(false);
const queueEntries = ref([]);
const active2FA = ref(null);
const verifying2FA = ref(false);
const fetchingLocalCode = ref(false);
const requesting2FACode = ref(false);

let pendingQueueContext = null;
let lastQueueContext = null;
let dialogEpoch = 0;
let loadSeq = 0;
let liveOrganizerSeq = 0;
let liveOrganizerInflight = { accountId: 0, forceLive: false, promise: null };
const BATCH_JOIN_PACE_MS = 900;

const is2FABusy = computed(() => verifying2FA.value || fetchingLocalCode.value || requesting2FACode.value);
const isOperationLocked = computed(() => queueRunning.value || actionBusy.value || seatConfirming.value || is2FABusy.value);
const isChallengeFrozen = computed(() => queueRunning.value || Boolean(active2FA.value));

const dialogTitle = computed(() => {
  if (activeMode.value === "invite") return tt("原地管理家庭组与拉人", "Quick Family Invite & Members");
  if (activeMode.value === "join") return tt("原地加入家庭组 / 建组", "Quick Join or Create Family");
  if (activeMode.value === "member") return tt("家庭成员管理", "Family Member Actions");
  return tt("批量加入家庭组", "Batch Join Family Group");
});

const knownAccountById = computed(() => {
  const map = new Map();
  for (const row of props.knownAccounts || []) {
    if (row?.id) map.set(Number(row.id), row);
  }
  for (const row of allOrganizerRows.value || []) {
    if (row?.id && !map.has(Number(row.id))) map.set(Number(row.id), row);
  }
  return map;
});

const organizerSeats = computed(() => {
  if (organizerFamilyStatus.value?.snapshot) {
    const snap = organizerFamilyStatus.value.snapshot;
    const cur = Math.max(1, Number(snap.membersCount) || (Array.isArray(snap.members) ? snap.members.length : 1));
    const rem = Math.max(0, 6 - cur);
    return { status: "organizer", current: cur, max: 6, remaining: rem, isFull: rem <= 0 };
  }
  return resolveFamilySeats(activeAccount.value);
});

const organizerMembers = computed(() => {
  const members = organizerFamilyStatus.value?.snapshot?.members || [];
  const lookup = knownAccountById.value;
  return members.map((mem) => {
    const localId = Number(mem.localAccountId || 0);
    const localRow = localId > 0 ? lookup.get(localId) : null;
    return {
      ...mem,
      localAliasCount: localRow ? Number(localRow.aliasCount ?? 0) : null,
    };
  });
});

const candidateAliasOptions = computed(() => [
  { value: "zero", label: tt("0 邮箱", "0 Aliases") },
  { value: "under_740", label: tt("未满 (<740)", "<740") },
  { value: "all", label: tt("全部", "All") },
  { value: "full_740", label: tt("满额 (≥740)", "≥740") },
]);

const filteredCandidatesResult = computed(() =>
  filterAndSortInviteCandidates(candidates.value, {
    hideFull740: candidateHideFull740.value,
    aliasFilter: candidateAliasFilter.value,
    roleFilter: candidateRoleFilter.value,
    onlyEligible: candidateOnlyEligible.value,
    query: candidateSearch.value,
  }),
);

const selectedCandidateIdSet = computed(() => new Set(selectedCandidateIds.value.map((id) => Number(id))));

const selectableInviteCandidates = computed(() =>
  filteredCandidatesResult.value.items.filter((item) => item.eligibleLocal),
);

const visibleSelectableIdSet = computed(
  () => new Set(selectableInviteCandidates.value.map((item) => Number(item.accountId))),
);

const hiddenSelectedIds = computed(() =>
  selectedCandidateIds.value.filter((id) => !visibleSelectableIdSet.value.has(Number(id))),
);

const visibleSelectedCount = computed(() =>
  selectedCandidateIds.value.filter((id) => visibleSelectableIdSet.value.has(Number(id))).length,
);

const remainingSeatsForVisible = computed(() =>
  Math.max(0, organizerSeats.value.remaining - hiddenSelectedIds.value.length),
);

const maxVisibleSelectable = computed(() =>
  Math.min(selectableInviteCandidates.value.length, remainingSeatsForVisible.value),
);

const isAllSelectableCandidatesChosen = computed(() => {
  if (selectableInviteCandidates.value.length === 0 || visibleSelectedCount.value === 0) return false;
  return visibleSelectedCount.value >= maxVisibleSelectable.value;
});

const targetOrganizers = computed(() => {
  const excludeIds = [];
  if (activeMode.value === "join" && activeAccount.value?.id) excludeIds.push(Number(activeAccount.value.id));
  return filterAndSortTargetOrganizers(allOrganizerRows.value, {
    excludeAccountIds: excludeIds,
    referenceAccount: activeMode.value === "join" ? activeAccount.value : null,
    query: organizerSearch.value,
    onlyOpen: activeMode.value === "batch-join" ? true : !showFullOrganizers.value,
  });
});

// 仅从当前筛选可见组织者列表中解析选中项，避免隐藏的组织者被误提交
const selectedOrganizerObj = computed(
  () => targetOrganizers.value.find((row) => Number(row.id) === Number(selectedOrganizerId.value)) || null,
);

const selectedOrganizerLiveObj = computed(() => {
  const base = selectedOrganizerObj.value;
  if (!base) return null;
  const live = selectedOrganizerLiveStatus.value;
  if (live && Number(live.accountId) === Number(base.id) && live.snapshot) {
    const snap = live.snapshot;
    if (snap.organizer === false) {
      return null;
    }
    const cur = Math.max(1, Number(snap.membersCount) || (Array.isArray(snap.members) ? snap.members.length : base.seats.current));
    const rem = Math.max(0, 6 - cur);
    return {
      ...base,
      familyMembersCount: cur,
      seats: { status: "organizer", current: cur, max: 6, remaining: rem, isFull: rem <= 0 },
    };
  }
  return base;
});

watch(targetOrganizers, (list) => {
  if (isChallengeFrozen.value || !selectedOrganizerId.value) return;
  const visibleMatch = list.find((row) => Number(row.id) === Number(selectedOrganizerId.value));
  if (!visibleMatch || visibleMatch.seats.isFull) {
    selectedOrganizerId.value = null;
  }
});

watch(selectedOrganizerId, (nextId) => {
  selectedOrganizerLiveStatus.value = null;
  if (!nextId || (activeMode.value !== "join" && activeMode.value !== "batch-join")) return;
  void refreshSelectedOrganizerSeats(Number(nextId));
});

watch(
  selectedCandidateIds,
  (ids, prevIds = []) => {
    const prevSingle = prevIds.length === 1 ? Number(prevIds[0]) : 0;
    const nextSingle = ids.length === 1 ? Number(ids[0]) : 0;
    if (ids.length !== 1 || nextSingle !== prevSingle) {
      showSinglePasswordOverride.value = false;
      if (targetPasswordOverride.value) targetPasswordOverride.value = "";
    }
  },
);

const selectedMissingPasswordCandidates = computed(() => {
  if (selectedCandidateIds.value.length === 0) return [];
  const candMap = new Map(candidates.value.map((c) => [Number(c.accountId), c]));
  const missing = [];
  for (const id of selectedCandidateIds.value) {
    const c = candMap.get(Number(id));
    if (c && !c.hasSavedPassword) missing.push(c);
  }
  return missing;
});

const batchEvaluation = computed(() =>
  evaluateBatchJoinTargets(batchTargetRows.value, selectedOrganizerLiveObj.value),
);

const batchMissingPasswordCount = computed(
  () => batchEvaluation.value.items.filter((item) => item.canJoin && !item.account?.hasSavedPassword).length,
);

const retryableFailedEntries = computed(() => {
  const failed = queueEntries.value.filter((entry) => entry.status === "failed" || entry.status === "skipped");
  if (!failed.length) return [];
  if (lastQueueContext?.refreshAfter === "invite" || activeMode.value === "invite") {
    const selectedSet = selectedCandidateIdSet.value;
    return failed.filter((entry) => selectedSet.has(Number(entry.targetAccountId)));
  }
  if (lastQueueContext?.refreshAfter === "batch" || activeMode.value === "batch-join") {
    const allowedSet = new Set(
      batchEvaluation.value.items.filter((item) => item.canJoin).map((item) => Number(item.accountId)),
    );
    return failed.filter((entry) => allowedSet.has(Number(entry.targetAccountId)));
  }
  return failed;
});

const queueSummary = computed(() => {
  let done = 0;
  let failed = 0;
  for (const entry of queueEntries.value) {
    if (entry.status === "done") done += 1;
    else if (entry.status === "failed" || entry.status === "skipped") failed += 1;
  }
  return { done, failed, total: queueEntries.value.length };
});

function formatRegion(row) {
  return formatAccountRegionBadge(row);
}

function resolveMemberActionKey(mem) {
  return String(mem?.memberKey || mem?.appleId || mem?.localAccountId || "");
}

function formatCandidateIneligibleReason(cand) {
  if (cand.regionMismatch) return cand.regionMismatchReason || tt("分区与组织者不一致", "Region mismatch");
  if (cand.blockReason) return cand.blockReason;
  if (cand.ineligibleReason) return cand.ineligibleReason;
  if (cand.inFamily) return tt("已在其他家庭组中", "Already in another family");
  if (cand.nativeStatus !== "authenticated") return tt("尚未完成原生设备登录", "Native device login required");
  return tt("暂不可拉入", "Ineligible");
}

function formatBlockerCode(code) {
  const map = {
    custom_mailbox: tt("自定义域名邮箱不支持家庭组", "Custom mailbox not supported"),
    disabled: tt("账号已停用", "Account disabled"),
    same_as_organizer: tt("与目标组织者为同一账号", "Same as selected organizer"),
    already_organizer: tt("该账号已是家庭组织者", "Already a family organizer"),
    already_member: tt("该账号已在其他家庭组中", "Already in a family group"),
    native_login_required: tt("未完成原生设备登录", "Native device login required"),
    region_mismatch: tt("与目标组织者分区不一致", "Region mismatch with organizer"),
  };
  return map[code] || code;
}

function canToggleCandidate(cand) {
  if (!cand?.eligibleLocal || organizerSeats.value.isFull) return false;
  const id = Number(cand.accountId);
  if (selectedCandidateIdSet.value.has(id)) return true;
  return selectedCandidateIds.value.length < organizerSeats.value.remaining;
}

function toggleCandidateSelection(cand, checked) {
  const id = Number(cand.accountId);
  const next = new Set(selectedCandidateIds.value);
  if (checked) {
    if (next.size >= organizerSeats.value.remaining) {
      ElMessage.warning(tt("已达到该家庭组剩余空位上限 ({n})", "Reached remaining seat limit ({n})", { n: organizerSeats.value.remaining }));
      return;
    }
    next.add(id);
  } else {
    next.delete(id);
  }
  selectedCandidateIds.value = [...next];
}

function toggleSelectAllInviteCandidates() {
  if (isChallengeFrozen.value) return;
  if (isAllSelectableCandidatesChosen.value) {
    // 仅取消当前筛选结果中的已选项，保留其他筛选条件下的隐藏勾选
    selectedCandidateIds.value = [...hiddenSelectedIds.value];
    return;
  }
  const limit = maxVisibleSelectable.value;
  if (limit <= 0) {
    ElMessage.warning(tt("已达到该家庭组剩余空位上限 ({n})", "Reached remaining seat limit ({n})", { n: organizerSeats.value.remaining }));
    return;
  }
  const chosenVisible = selectableInviteCandidates.value.slice(0, limit).map((item) => Number(item.accountId));
  selectedCandidateIds.value = [...new Set([...hiddenSelectedIds.value, ...chosenVisible])];
}

function clearAllSelectedCandidates() {
  if (isChallengeFrozen.value) return;
  selectedCandidateIds.value = [];
}

function resetCandidateFilters() {
  candidateSearch.value = "";
  candidateAliasFilter.value = "all";
  candidateRoleFilter.value = "all";
  candidateHideFull740.value = false;
  candidateOnlyEligible.value = false;
}

function pruneRemovedBatchTargetState(remainingRows) {
  const keepIds = new Set(remainingRows.map((row) => Number(row.id)));
  const nextPwds = {};
  for (const [key, value] of Object.entries(rowPasswords.value)) {
    if (keepIds.has(Number(key))) nextPwds[key] = value;
  }
  rowPasswords.value = nextPwds;
  if (!queueRunning.value && !active2FA.value && queueEntries.value.length > 0) {
    queueEntries.value = queueEntries.value.filter(
      (entry) => entry.status === "done" || keepIds.has(Number(entry.targetAccountId)),
    );
  }
}

function removeBatchTarget(accountId) {
  const next = batchTargetRows.value.filter((row) => Number(row.id) !== Number(accountId));
  batchTargetRows.value = next;
  pruneRemovedBatchTargetState(next);
}

function pruneBatchBlockers() {
  const validIds = new Set(batchEvaluation.value.items.filter((i) => i.canJoin).map((i) => i.accountId));
  const next = batchTargetRows.value.filter((row) => validIds.has(Number(row.id)));
  batchTargetRows.value = next;
  pruneRemovedBatchTargetState(next);
}

function pruneBatchFull740() {
  const next = batchTargetRows.value.filter((row) => !isAliasCountFull(row));
  batchTargetRows.value = next;
  pruneRemovedBatchTargetState(next);
}

function queueEntryTone(status) {
  if (status === "done") return "success";
  if (status === "running" || status === "two_factor") return "warning";
  if (status === "failed") return "danger";
  return "info";
}

function queueEntryLabel(status) {
  const map = {
    pending: tt("等待中", "Pending"),
    running: tt("执行中…", "Running…"),
    two_factor: tt("等待 2FA 校验", "Waiting 2FA"),
    done: tt("已入组", "Joined"),
    failed: tt("失败", "Failed"),
    skipped: tt("已跳过", "Skipped"),
  };
  return map[status] || status;
}

function setRowPassword(accountId, value) {
  const id = Number(accountId);
  if (!id) return;
  const next = { ...rowPasswords.value };
  const text = String(value ?? "");
  if (text) next[id] = text;
  else delete next[id];
  rowPasswords.value = next;
}

function clearRowPassword(accountId) {
  const id = Number(accountId);
  if (!id || !(id in rowPasswords.value)) return;
  const next = { ...rowPasswords.value };
  delete next[id];
  rowPasswords.value = next;
}

function toggleSinglePasswordOverride() {
  showSinglePasswordOverride.value = !showSinglePasswordOverride.value;
  if (!showSinglePasswordOverride.value) {
    targetPasswordOverride.value = "";
  }
}

function goToAccountFamilyTab(accountId) {
  if (isOperationLocked.value) return;
  handleVisibleChange(false);
  void router.push({ name: "account-detail", params: { id: accountId }, query: { tab: "family" } });
}

function goToAccountMailSetup(accountId) {
  if (isOperationLocked.value) return;
  handleVisibleChange(false);
  void router.push({ name: "account-detail", params: { id: String(accountId) }, query: { section: "mail", focus: "icloud-mail-setup" } });
}

function resetDialogState() {
  globalError.value = null;
  hasMutated.value = false;
  inviteSubTab.value = "invite";
  inviteLoading.value = false;
  candidates.value = [];
  organizerFamilyStatus.value = null;
  candidateSearch.value = "";
  candidateAliasFilter.value = "all";
  candidateRoleFilter.value = "all";
  candidateHideFull740.value = true;
  candidateOnlyEligible.value = true;
  selectedCandidateIds.value = [];
  removingMemberKey.value = "";
  organizersLoading.value = false;
  allOrganizerRows.value = [];
  organizerSearch.value = "";
  showFullOrganizers.value = false;
  selectedOrganizerId.value = null;
  selectedOrganizerLiveStatus.value = null;
  creatingFamily.value = false;
  batchTargetRows.value = [];
  memberStatusLoading.value = false;
  memberFamilyStatus.value = null;
  leavingFamily.value = false;
  joiningStorage.value = false;
  memberLeftDone.value = false;
  autoJoinStorage.value = true;
  targetPasswordOverride.value = "";
  showSinglePasswordOverride.value = false;
  rowPasswords.value = {};
  actionBusy.value = false;
  seatConfirming.value = false;
  queueRunning.value = false;
  queueEntries.value = [];
  active2FA.value = null;
  verifying2FA.value = false;
  fetchingLocalCode.value = false;
  requesting2FACode.value = false;
  pendingQueueContext = null;
  lastQueueContext = null;
  liveOrganizerInflight = { accountId: 0, forceLive: false, promise: null };
}

function syncOrganizerRowFromSnapshot(organizerId, snapshot) {
  if (!snapshot) return true;
  const id = Number(organizerId);
  if (snapshot.organizer === false) {
    allOrganizerRows.value = allOrganizerRows.value.filter((row) => Number(row.id) !== id);
    if (Number(selectedOrganizerId.value) === id) {
      selectedOrganizerId.value = null;
      selectedOrganizerLiveStatus.value = null;
    }
    return false;
  }
  const count = Number(snapshot.membersCount) || (Array.isArray(snapshot.members) ? snapshot.members.length : 0);
  if (count <= 0) return true;
  const idx = allOrganizerRows.value.findIndex((row) => Number(row.id) === id);
  if (idx >= 0) {
    const prev = allOrganizerRows.value[idx];
    if (Number(prev.familyMembersCount) !== count) {
      const next = allOrganizerRows.value.slice();
      next[idx] = { ...prev, familyMembersCount: count };
      allOrganizerRows.value = next;
    }
  }
  return true;
}

async function refreshSelectedOrganizerSeats(organizerId, options = {}) {
  const id = Number(organizerId);
  if (!id) return null;
  const forceLive = Boolean(options?.forceLive);
  if (
    liveOrganizerInflight.promise &&
    liveOrganizerInflight.accountId === id &&
    (!forceLive || liveOrganizerInflight.forceLive)
  ) {
    return liveOrganizerInflight.promise;
  }
  const epoch = dialogEpoch;
  const seq = ++liveOrganizerSeq;
  const task = (async () => {
    try {
      let statusRes = null;
      if (forceLive) {
        try {
          statusRes = await refreshAccountFamilyStatus(id, auth.state.csrfToken);
        } catch {
          statusRes = await getAccountFamilyStatus(id, { bypassCache: true });
        }
      } else {
        statusRes = await getAccountFamilyStatus(id, { bypassCache: true });
      }
      if (epoch !== dialogEpoch || seq !== liveOrganizerSeq || Number(selectedOrganizerId.value) !== id) {
        return null;
      }
      const snapshot = statusRes?.snapshot || null;
      const stillOrganizer = syncOrganizerRowFromSnapshot(id, snapshot);
      if (!stillOrganizer) {
        if (forceLive) {
          ElMessage.warning(
            tt("所选账号已不再是家庭组织者（可能已解散或转为成员），已从可选列表中移除", "Selected account is no longer a family organizer and was removed from the list"),
          );
        }
        return null;
      }
      selectedOrganizerLiveStatus.value = { accountId: id, snapshot, live: forceLive };
      return snapshot;
    } catch {
      // 实时校准失败时不阻断弹窗操作，回退使用列表估算值
      return null;
    } finally {
      if (liveOrganizerInflight.promise === task) {
        liveOrganizerInflight = { accountId: 0, forceLive: false, promise: null };
      }
    }
  })();
  liveOrganizerInflight = { accountId: id, forceLive, promise: task };
  return task;
}

async function loadOrganizerWorkspace() {
  const targetId = Number(activeAccount.value?.id || 0);
  if (!targetId) return;
  const epoch = dialogEpoch;
  const seq = ++loadSeq;
  inviteLoading.value = true;
  globalError.value = null;
  try {
    const [candRes, statusRes] = await Promise.all([
      getAccountFamilyCandidates(targetId),
      getAccountFamilyStatus(targetId, { bypassCache: true }),
    ]);
    if (epoch !== dialogEpoch || seq !== loadSeq || Number(activeAccount.value?.id || 0) !== targetId) return;
    candidates.value = Array.isArray(candRes?.candidates) ? candRes.candidates : [];
    organizerFamilyStatus.value = statusRes || null;
    if (organizerSeats.value.isFull && inviteSubTab.value === "invite" && !hasMutated.value) {
      inviteSubTab.value = "members";
    }
  } catch (err) {
    if (epoch !== dialogEpoch || seq !== loadSeq) return;
    globalError.value = err;
  } finally {
    if (epoch === dialogEpoch && seq === loadSeq) {
      inviteLoading.value = false;
    }
  }
}

async function loadOrganizersList() {
  const epoch = dialogEpoch;
  const seq = ++loadSeq;
  organizersLoading.value = true;
  globalError.value = null;
  try {
    const items = await getAllAccounts({ familyStatus: "organizer", bypassCache: true });
    if (epoch !== dialogEpoch || seq !== loadSeq) return;
    allOrganizerRows.value = Array.isArray(items) ? items : [];
    const openSorted = targetOrganizers.value.filter((o) => !o.seats.isFull);
    if (!selectedOrganizerId.value && openSorted.length > 0) {
      const preferred = openSorted.find((o) => o.marketCompatible && o.nativeReady) || openSorted[0];
      selectedOrganizerId.value = Number(preferred.id);
    }
  } catch (err) {
    if (epoch !== dialogEpoch || seq !== loadSeq) return;
    globalError.value = err;
  } finally {
    if (epoch === dialogEpoch && seq === loadSeq) {
      organizersLoading.value = false;
    }
  }
}

async function loadMemberWorkspace() {
  const targetId = Number(activeAccount.value?.id || 0);
  if (!targetId) return;
  const epoch = dialogEpoch;
  const seq = ++loadSeq;
  memberStatusLoading.value = true;
  globalError.value = null;
  try {
    const statusRes = await getAccountFamilyStatus(targetId, { bypassCache: true });
    if (epoch !== dialogEpoch || seq !== loadSeq || Number(activeAccount.value?.id || 0) !== targetId) return;
    memberFamilyStatus.value = statusRes;
  } catch (err) {
    if (epoch !== dialogEpoch || seq !== loadSeq) return;
    globalError.value = err;
  } finally {
    if (epoch === dialogEpoch && seq === loadSeq) {
      memberStatusLoading.value = false;
    }
  }
}

async function initForOpen() {
  dialogEpoch += 1;
  loadSeq += 1;
  resetDialogState();
  activeMode.value = props.mode || "invite";
  activeAccount.value = props.account ? { ...props.account } : null;
  batchTargetRows.value = Array.isArray(props.batchAccounts) ? [...props.batchAccounts] : [];

  if (activeMode.value === "invite") {
    await loadOrganizerWorkspace();
  } else if (activeMode.value === "join" || activeMode.value === "batch-join") {
    await loadOrganizersList();
  } else if (activeMode.value === "member") {
    await loadMemberWorkspace();
  }
}

watch(
  () => props.modelValue,
  (visible) => {
    if (visible) {
      void initForOpen();
    } else {
      dialogEpoch += 1;
      loadSeq += 1;
      pendingQueueContext = null;
    }
  },
  { immediate: true },
);

function closeAfterSuccess() {
  dialogEpoch += 1;
  loadSeq += 1;
  pendingQueueContext = null;
  emit("completed");
  emit("update:modelValue", false);
}

function handleVisibleChange(visible) {
  if (!visible && isOperationLocked.value) return;
  if (!visible && hasMutated.value) {
    emit("completed");
  }
  emit("update:modelValue", visible);
}

// ==================== 组织者移出成员 ====================
async function handleRemoveMember(mem) {
  if (!activeAccount.value?.id || isOperationLocked.value || isChallengeFrozen.value) return;
  const epoch = dialogEpoch;
  const key = resolveMemberActionKey(mem);
  removingMemberKey.value = key;
  actionBusy.value = true;
  globalError.value = null;
  try {
    const payload = {};
    if (mem.memberKey) payload.member_key = mem.memberKey;
    else if (mem.appleId) payload.member_apple_id = mem.appleId;
    if (mem.localAccountId) payload.target_account_id = mem.localAccountId;
    await removeAccountFamilyMember(activeAccount.value.id, payload, auth.state.csrfToken);
    if (epoch !== dialogEpoch) return;
    hasMutated.value = true;
    successMessage(tt("已移出家庭成员并腾出空位", "Member removed; seat freed"));
    await loadOrganizerWorkspace();
  } catch (err) {
    if (epoch !== dialogEpoch) return;
    globalError.value = err;
  } finally {
    if (epoch === dialogEpoch) {
      removingMemberKey.value = "";
      actionBusy.value = false;
    }
  }
}

// ==================== 未入组主号原地建组 ====================
async function handleCreateFamilyInPlace() {
  if (!activeAccount.value?.id || isOperationLocked.value || isChallengeFrozen.value) return;
  const epoch = dialogEpoch;
  creatingFamily.value = true;
  actionBusy.value = true;
  globalError.value = null;
  try {
    const status = await createAccountFamily(activeAccount.value.id, auth.state.csrfToken);
    if (epoch !== dialogEpoch) return;
    hasMutated.value = true;
    organizerFamilyStatus.value = status;
    activeAccount.value = {
      ...activeAccount.value,
      familyMembershipStatus: "organizer",
      familyMembersCount: status?.snapshot?.membersCount || 1,
    };
    successMessage(tt("家庭组已创建，已直接切至拉人视图", "Family group created; switched to invite view"));
    targetPasswordOverride.value = "";
    showSinglePasswordOverride.value = false;
    activeMode.value = "invite";
    inviteSubTab.value = "invite";
    await loadOrganizerWorkspace();
  } catch (err) {
    if (epoch !== dialogEpoch) return;
    globalError.value = err;
  } finally {
    if (epoch === dialogEpoch) {
      creatingFamily.value = false;
      actionBusy.value = false;
    }
  }
}

// ==================== 成员原地退组 & 启用共享空间 ====================
async function handleJoinMemberStorage() {
  if (!activeAccount.value?.id || isOperationLocked.value) return;
  const epoch = dialogEpoch;
  joiningStorage.value = true;
  actionBusy.value = true;
  globalError.value = null;
  try {
    const res = await joinAccountFamilyStorage(activeAccount.value.id, auth.state.csrfToken);
    if (epoch !== dialogEpoch) return;
    memberFamilyStatus.value = res;
    hasMutated.value = true;
    successMessage(tt("已切换为家庭共享空间", "Switched to family shared storage"));
  } catch (err) {
    if (epoch !== dialogEpoch) return;
    globalError.value = err;
  } finally {
    if (epoch === dialogEpoch) {
      joiningStorage.value = false;
      actionBusy.value = false;
    }
  }
}

async function handleLeaveFamily() {
  if (!activeAccount.value?.id || isOperationLocked.value) return;
  const epoch = dialogEpoch;
  leavingFamily.value = true;
  actionBusy.value = true;
  globalError.value = null;
  try {
    await leaveAccountFamily(activeAccount.value.id, auth.state.csrfToken);
    if (epoch !== dialogEpoch) return;
    hasMutated.value = true;
    memberLeftDone.value = true;
    activeAccount.value = {
      ...activeAccount.value,
      familyMembershipStatus: "not_joined",
      familyOrganizerAccountId: 0,
      familyOrganizerEmail: "",
    };
    successMessage(tt("已退出原家庭组", "Left family group"));
  } catch (err) {
    if (epoch !== dialogEpoch) return;
    globalError.value = err;
  } finally {
    if (epoch === dialogEpoch) {
      leavingFamily.value = false;
      actionBusy.value = false;
    }
  }
}

async function switchLeftMemberToJoin() {
  if (isOperationLocked.value) return;
  targetPasswordOverride.value = "";
  showSinglePasswordOverride.value = false;
  activeMode.value = "join";
  memberLeftDone.value = false;
  await loadOrganizersList();
}

// ==================== 通用 2FA 构造与提交 ====================
function build2FAState(result, { organizerId, targetAccountId, targetEmail, queueIndex = -1 }) {
  const phones = Array.isArray(result?.trustedPhones) ? result.trustedPhones : [];
  const noTrusted = Boolean(result?.noTrustedDevices);
  const method = result?.method === "sms" || (noTrusted && phones.length > 0) ? "sms" : "trusted_device";
  const selectedPhoneId = result?.selectedPhoneId || phones[0]?.id || null;
  return {
    organizerId: Number(organizerId),
    targetAccountId: Number(targetAccountId),
    targetEmail: String(result?.targetEmail || targetEmail || ""),
    challengeId: String(result?.challengeId || ""),
    method,
    selectedPhoneId,
    trustedPhones: phones,
    noTrustedDevices: noTrusted,
    localCodeEligible: Boolean(result?.localCodeEligible),
    code: "",
    queueIndex,
  };
}

function markBatchTargetSucceeded(targetAccountId) {
  if (activeMode.value !== "batch-join") return;
  const id = Number(targetAccountId);
  batchTargetRows.value = batchTargetRows.value.filter((row) => Number(row.id) !== id);
}

async function handleFillLocal2FACode() {
  if (!active2FA.value?.targetAccountId || is2FABusy.value) return;
  const epoch = dialogEpoch;
  const challengeId = active2FA.value.challengeId;
  const targetAccountId = active2FA.value.targetAccountId;
  fetchingLocalCode.value = true;
  globalError.value = null;
  try {
    const res = await generateAccountDeviceCode(targetAccountId, auth.state.csrfToken);
    if (epoch !== dialogEpoch || !active2FA.value || active2FA.value.challengeId !== challengeId) return;
    if (res?.code) {
      active2FA.value.code = String(res.code).trim();
      successMessage(tt("已自动填入本机 6 位验证码", "Local 6-digit code filled"));
    } else {
      ElMessage.warning(tt("未能生成本机验证码，请手动输入或改用短信", "Failed to generate local code"));
    }
  } catch (err) {
    if (epoch !== dialogEpoch || !active2FA.value || active2FA.value.challengeId !== challengeId) return;
    globalError.value = err;
  } finally {
    if (epoch === dialogEpoch) {
      fetchingLocalCode.value = false;
    }
  }
}

async function handleResend2FACode() {
  if (!active2FA.value?.challengeId || is2FABusy.value) return;
  const epoch = dialogEpoch;
  const snap = { ...active2FA.value };
  requesting2FACode.value = true;
  globalError.value = null;
  try {
    const res = await requestAddAccountFamilyMemberCode(
      snap.organizerId,
      {
        challenge_id: snap.challengeId,
        method: snap.method,
        phone_id: snap.method === "sms" ? snap.selectedPhoneId : 0,
      },
      auth.state.csrfToken,
    );
    if (epoch !== dialogEpoch || !active2FA.value || active2FA.value.challengeId !== snap.challengeId) return;
    if (res?.challengeId) active2FA.value.challengeId = res.challengeId;
    if (Array.isArray(res?.trustedPhones)) {
      active2FA.value.trustedPhones = res.trustedPhones;
    }
    if (typeof res?.noTrustedDevices === "boolean") {
      active2FA.value.noTrustedDevices = res.noTrustedDevices;
    }
    if (typeof res?.localCodeEligible === "boolean") {
      active2FA.value.localCodeEligible = res.localCodeEligible;
    }
    if (res?.method === "sms" || (active2FA.value.noTrustedDevices && active2FA.value.trustedPhones.length > 0)) {
      active2FA.value.method = "sms";
    }
    if (res?.selectedPhoneId) {
      active2FA.value.selectedPhoneId = res.selectedPhoneId;
    } else if (active2FA.value.trustedPhones.length > 0 && !active2FA.value.trustedPhones.some((p) => p.id === active2FA.value.selectedPhoneId)) {
      active2FA.value.selectedPhoneId = active2FA.value.trustedPhones[0]?.id ?? null;
    }
    successMessage(tt("已重新发送验证码", "Verification code sent"));
  } catch (err) {
    if (epoch !== dialogEpoch || !active2FA.value || active2FA.value.challengeId !== snap.challengeId) return;
    globalError.value = err;
  } finally {
    if (epoch === dialogEpoch) {
      requesting2FACode.value = false;
    }
  }
}

async function handleSubmit2FA() {
  if (!active2FA.value || is2FABusy.value) return;
  const code = String(active2FA.value.code || "").trim();
  if (!/^\d{6}$/.test(code)) return;
  const epoch = dialogEpoch;
  verifying2FA.value = true;
  globalError.value = null;
  const snap = { ...active2FA.value };
  let shouldCloseSingle = false;
  let resumeNextIdx = -1;
  try {
    const res = await verifyAddAccountFamilyMember(
      snap.organizerId,
      {
        challenge_id: snap.challengeId,
        code,
        method: snap.method,
        phone_id: snap.method === "sms" ? snap.selectedPhoneId : 0,
      },
      auth.state.csrfToken,
    );
    if (epoch !== dialogEpoch || !active2FA.value || active2FA.value.challengeId !== snap.challengeId) return;
    if (res?.status === "two_factor_required" && res?.challengeId) {
      // Apple 二次条款/登录验证，原地衔接下一次 6 位码
      active2FA.value = build2FAState(res, {
        organizerId: snap.organizerId,
        targetAccountId: snap.targetAccountId,
        targetEmail: snap.targetEmail,
        queueIndex: snap.queueIndex,
      });
      ElMessage.info(tt("Apple 要求再次确认验证码以完成条款验证", "Apple requires a second verification code to finish"));
      return;
    }

    hasMutated.value = true;
    active2FA.value = null;
    if (snap.queueIndex >= 0 && queueEntries.value[snap.queueIndex]) {
      queueEntries.value[snap.queueIndex].status = "done";
      queueEntries.value[snap.queueIndex].needsPassword = false;
      queueEntries.value[snap.queueIndex].needsMailSetup = false;
      queueEntries.value[snap.queueIndex].message = res?.targetStorageError
        ? tt("已入组（共享空间提示：{e}）", "Joined (storage note: {e})", { e: res.targetStorageError })
        : tt("已入组", "Joined");
      clearRowPassword(snap.targetAccountId);
      markBatchTargetSucceeded(snap.targetAccountId);
      resumeNextIdx = snap.queueIndex + 1;
    } else {
      successMessage(tt("双重认证通过，已成功加入家庭组", "Verified and joined family group"));
      shouldCloseSingle = true;
    }
  } catch (err) {
    if (epoch !== dialogEpoch) return;
    const info = classifyQueueError(err, snap.targetAccountId);
    if (snap.queueIndex >= 0 && queueEntries.value[snap.queueIndex] && info.isFamilyFull) {
      queueEntries.value[snap.queueIndex].status = "failed";
      queueEntries.value[snap.queueIndex].errorCode = info.code;
      queueEntries.value[snap.queueIndex].message = info.message;
      markRemainingQueueFamilyFull(snap.queueIndex + 1);
      const succeededIds = new Set(
        queueEntries.value.filter((entry) => entry.status === "done").map((entry) => Number(entry.targetAccountId)),
      );
      if (succeededIds.size > 0) {
        selectedCandidateIds.value = selectedCandidateIds.value.filter((id) => !succeededIds.has(Number(id)));
      }
      const refreshAfter = pendingQueueContext?.refreshAfter || lastQueueContext?.refreshAfter || "";
      active2FA.value = null;
      pendingQueueContext = null;
      queueRunning.value = false;
      ElMessage.error(info.message);
      // 在 verifying2FA=true（isOperationLocked=true）保护内等待收尾刷新完成，防止旧席位期间被重复重试
      await runQueuePostRefresh(refreshAfter, epoch);
      return;
    }
    globalError.value = err;
  } finally {
    if (epoch === dialogEpoch) {
      verifying2FA.value = false;
    }
  }
  if (epoch !== dialogEpoch) return;
  if (shouldCloseSingle) {
    closeAfterSuccess();
  } else if (resumeNextIdx >= 0) {
    await continueQueueFrom(resumeNextIdx, epoch);
  }
}

function cancelActive2FA() {
  if (is2FABusy.value) return;
  if (active2FA.value?.queueIndex >= 0 && queueEntries.value[active2FA.value.queueIndex]) {
    queueEntries.value[active2FA.value.queueIndex].status = "skipped";
    queueEntries.value[active2FA.value.queueIndex].message = tt("已取消验证", "Verification cancelled");
  }
  active2FA.value = null;
  pendingQueueContext = null;
  queueRunning.value = false;
}

async function handleSkip2FAAndContinue() {
  if (!active2FA.value || is2FABusy.value) return;
  const epoch = dialogEpoch;
  const idx = active2FA.value.queueIndex;
  if (idx >= 0 && queueEntries.value[idx]) {
    queueEntries.value[idx].status = "skipped";
    queueEntries.value[idx].message = tt("已跳过 2FA 验证", "Skipped 2FA");
  }
  active2FA.value = null;
  await continueQueueFrom(idx + 1, epoch);
}

// ==================== 单号原地入组 ====================
async function handleJoinSelectedOrganizer() {
  if (!activeAccount.value?.id || isOperationLocked.value || isChallengeFrozen.value) {
    return;
  }
  const lockedOrgId = Number(selectedOrganizerId.value || 0);
  if (!lockedOrgId) return;
  const epoch = dialogEpoch;
  seatConfirming.value = true;
  let organizer = null;
  try {
    organizer = await ensureLiveSelectedOrganizer(epoch, lockedOrgId);
  } finally {
    if (epoch === dialogEpoch) {
      seatConfirming.value = false;
    }
  }
  if (
    epoch !== dialogEpoch ||
    !organizer ||
    Number(organizer.id) !== lockedOrgId ||
    Number(selectedOrganizerId.value || 0) !== lockedOrgId ||
    isOperationLocked.value ||
    isChallengeFrozen.value
  ) {
    return;
  }
  if (organizer.seats.isFull) {
    ElMessage.warning(tt("当前所选家庭组已满 6/6，请换选其他组织者", "Selected family group is full (6/6)"));
    return;
  }
  const organizerId = Number(organizer.id);
  const targetAccountId = Number(activeAccount.value.id);
  const targetEmail = activeAccount.value.email;
  const pwdOverride =
    !activeAccount.value.hasSavedPassword || showSinglePasswordOverride.value
      ? (targetPasswordOverride.value || "").trim()
      : "";
  actionBusy.value = true;
  globalError.value = null;
  let shouldClose = false;
  try {
    const res = await joinOrganizerFamily(
      targetAccountId,
      {
        organizer_account_id: organizerId,
        target_password: pwdOverride,
        auto_join_storage: autoJoinStorage.value,
        use_saved_credentials: !pwdOverride,
        use_local_device_code: true,
      },
      auth.state.csrfToken,
    );
    if (epoch !== dialogEpoch) return;
    if (res?.status === "two_factor_required" && res?.challengeId) {
      active2FA.value = build2FAState(res, {
        organizerId,
        targetAccountId,
        targetEmail,
        queueIndex: -1,
      });
      return;
    }
    hasMutated.value = true;
    successMessage(tt("已成功加入所选家庭组", "Joined selected family group"));
    shouldClose = true;
  } catch (err) {
    if (epoch !== dialogEpoch) return;
    globalError.value = err;
  } finally {
    if (epoch === dialogEpoch) {
      actionBusy.value = false;
    }
  }
  if (shouldClose && epoch === dialogEpoch) {
    closeAfterSuccess();
  }
}

// ==================== 串行队列拉入引擎（组织者多选 + 批量入组共用） ====================
function sleepWithEpoch(ms, expectedEpoch) {
  return new Promise((resolve) => {
    setTimeout(() => resolve(expectedEpoch === dialogEpoch), ms);
  });
}

function classifyQueueError(err, targetAccountId) {
  const code = String(err?.code || "").trim().toUpperCase();
  const details = err?.details && typeof err.details === "object" ? err.details : {};
  const checkCode = String(details.check_code || details.checkCode || "").trim().toLowerCase();
  const preconditionCheck = String(details.precondition_check || details.preconditionCheck || "").trim().toLowerCase();
  const reasonClass = String(details.reason_class || details.reasonClass || "").trim().toLowerCase();
  const message = String(err?.message || "").trim();
  const needsPassword =
    code === "STORE_CREDENTIALS_REQUIRED" ||
    message.includes("未保存 Apple 登录密码") ||
    message.includes("未保存可用于自动登录");
  const precond = resolveFamilyPreconditionSetupTarget(err, targetAccountId);
  const isFamilyFull =
    code === "FAMILY_FULL" ||
    checkCode === "family_full" ||
    preconditionCheck === "family_full" ||
    reasonClass === "family_full";
  return {
    code,
    needsPassword,
    needsMailSetup: Boolean(precond.matched),
    isFamilyFull,
    message: message || tt("拉入失败", "Failed"),
  };
}

function markRemainingQueueFamilyFull(startIndex) {
  for (let rest = startIndex; rest < queueEntries.value.length; rest += 1) {
    queueEntries.value[rest].status = "skipped";
    queueEntries.value[rest].message = tt("家庭组已满 6/6，已停止后续拉入", "Family full (6/6); remaining targets skipped");
  }
}

function resolveEntryPassword(targetAccountId, fallbackOverride = "") {
  const specific = String(rowPasswords.value[Number(targetAccountId)] || "");
  if (specific) return specific;
  return String(fallbackOverride || "");
}

function createQueueEntry(targetAccountId, email) {
  return {
    targetAccountId: Number(targetAccountId),
    email: String(email || `#${targetAccountId}`),
    status: "pending",
    message: "",
    errorCode: "",
    needsPassword: false,
    needsMailSetup: false,
  };
}

function startInviteQueue() {
  if (!activeAccount.value?.id || selectedCandidateIds.value.length === 0 || isOperationLocked.value || isChallengeFrozen.value) return;
  const remaining = Math.max(0, Number(organizerSeats.value.remaining) || 0);
  if (remaining <= 0) {
    ElMessage.warning(tt("当前家庭组已满 6/6，无法继续拉入", "Family group is already full (6/6)"));
    return;
  }
  const candMap = new Map(candidates.value.map((c) => [Number(c.accountId), c]));
  if (selectedCandidateIds.value.length > remaining) {
    ElMessage.warning(
      tt("当前家庭组仅剩 {n} 个空位，本次将先拉入前 {n} 个勾选账号", "Family has {n} seat(s) left; inviting the first {n} selected account(s)", {
        n: remaining,
      }),
    );
  }
  const targets = selectedCandidateIds.value
    .slice(0, remaining)
    .map((id) => {
      const c = candMap.get(Number(id));
      return createQueueEntry(id, c?.email || `#${id}`);
    });
  if (!targets.length) return;
  const singleOverride =
    targets.length === 1 && showSinglePasswordOverride.value ? (targetPasswordOverride.value || "").trim() : "";
  queueEntries.value = targets;
  pendingQueueContext = {
    organizerId: Number(activeAccount.value.id),
    passwordOverride: singleOverride,
    refreshAfter: "invite",
  };
  lastQueueContext = { ...pendingQueueContext };
  void continueQueueFrom(0, dialogEpoch);
}

async function ensureLiveSelectedOrganizer(expectedEpoch, expectedOrgId) {
  const curId = Number(expectedOrgId || selectedOrganizerId.value || 0);
  if (!curId) return null;
  await refreshSelectedOrganizerSeats(curId, { forceLive: true });
  if (expectedEpoch !== dialogEpoch || Number(selectedOrganizerId.value || 0) !== curId) {
    return null;
  }
  const liveObj = selectedOrganizerLiveObj.value;
  if (!liveObj || Number(liveObj.id) !== curId) return null;
  return liveObj;
}

async function startBatchJoinQueue() {
  if (isOperationLocked.value || isChallengeFrozen.value) return;
  const lockedOrgId = Number(selectedOrganizerId.value || 0);
  if (!lockedOrgId) return;
  const epoch = dialogEpoch;
  seatConfirming.value = true;
  let organizer = null;
  try {
    organizer = await ensureLiveSelectedOrganizer(epoch, lockedOrgId);
  } finally {
    if (epoch === dialogEpoch) {
      seatConfirming.value = false;
    }
  }
  if (
    epoch !== dialogEpoch ||
    !organizer ||
    Number(organizer.id) !== lockedOrgId ||
    Number(selectedOrganizerId.value || 0) !== lockedOrgId ||
    isOperationLocked.value ||
    isChallengeFrozen.value
  ) {
    return;
  }
  if (organizer.seats.isFull) {
    ElMessage.warning(tt("当前所选家庭组已满 6/6，请换选其他组织者", "Selected family group is full (6/6)"));
    return;
  }
  const limit = Math.max(0, batchEvaluation.value.remainingSeats);
  const targets = batchEvaluation.value.items
    .filter((item) => item.canJoin)
    .slice(0, limit)
    .map((item) => createQueueEntry(item.accountId, item.account.email || `#${item.accountId}`));
  if (!targets.length) return;
  queueEntries.value = targets;
  pendingQueueContext = {
    organizerId: Number(organizer.id),
    passwordOverride: "",
    refreshAfter: "batch",
    runLimit: targets.length,
  };
  lastQueueContext = { ...pendingQueueContext };
  void continueQueueFrom(0, epoch);
}

async function retryFailedQueueEntries() {
  if (isOperationLocked.value || isChallengeFrozen.value || !lastQueueContext) return;
  const epoch = dialogEpoch;
  let failed = retryableFailedEntries.value;
  if (!failed.length) return;

  let organizerId = lastQueueContext.organizerId;
  let passwordOverride = "";
  let toRun = failed;
  let deferred = [];

  if (lastQueueContext.refreshAfter === "batch") {
    const lockedOrgId = Number(selectedOrganizerId.value || 0);
    if (!lockedOrgId) {
      ElMessage.warning(
        tt("请先在上方选择一个仍有空位的家庭组织者后再重试失败项", "Please select a family organizer with available seats above before retrying"),
      );
      return;
    }
    seatConfirming.value = true;
    let organizer = null;
    try {
      organizer = await ensureLiveSelectedOrganizer(epoch, lockedOrgId);
    } finally {
      if (epoch === dialogEpoch) {
        seatConfirming.value = false;
      }
    }
    if (
      epoch !== dialogEpoch ||
      Number(selectedOrganizerId.value || 0) !== lockedOrgId ||
      isOperationLocked.value ||
      isChallengeFrozen.value
    ) {
      return;
    }
    if (!organizer || organizer.seats.isFull) {
      ElMessage.warning(
        tt("请先在上方选择一个仍有空位的家庭组织者后再重试失败项", "Please select a family organizer with available seats above before retrying"),
      );
      return;
    }
    organizerId = Number(organizer.id);
    // 重新核对最新批量评估交集，防止状态刚刷新后混入已不可入组项
    const allowedSet = new Set(
      batchEvaluation.value.items.filter((item) => item.canJoin).map((item) => Number(item.accountId)),
    );
    failed = retryableFailedEntries.value.filter((entry) => allowedSet.has(Number(entry.targetAccountId)));
    if (!failed.length) return;
    const remaining = Math.max(0, Number(organizer.seats.remaining) || 0);
    if (remaining <= 0) {
      ElMessage.warning(tt("当前所选家庭组已满，请换选其他组织者后重试", "Selected family group is full; choose another organizer to retry"));
      return;
    }
    if (failed.length > remaining) {
      ElMessage.warning(
        tt("当前所选家庭组仅剩 {n} 个空位，本次将优先重试前 {n} 个失败账号，其余保留待后续换组重试", "Selected family has {n} seat(s) left; retrying the first {n} failed account(s) and keeping the rest for later", {
          n: remaining,
        }),
      );
      toRun = failed.slice(0, remaining);
      deferred = failed.slice(remaining);
    } else {
      toRun = failed;
    }
  } else if (lastQueueContext.refreshAfter === "invite") {
    const remaining = Math.max(0, Number(organizerSeats.value.remaining) || 0);
    if (organizerSeats.value.isFull || remaining <= 0) {
      ElMessage.warning(tt("当前家庭组已满，无法继续重试拉入", "Family group is already full"));
      return;
    }
    if (failed.length > remaining) {
      ElMessage.warning(
        tt("当前家庭组仅剩 {n} 个空位，本次将优先重试前 {n} 个失败账号，其余保留待腾出空位后继续重试", "Family has {n} seat(s) left; retrying the first {n} failed account(s) and keeping the rest for later", {
          n: remaining,
        }),
      );
      toRun = failed.slice(0, remaining);
      deferred = failed.slice(remaining);
    } else {
      toRun = failed;
    }
    if (toRun.length === 1) {
      const onlyId = Number(toRun[0].targetAccountId);
      const hasRowPwd = Boolean((rowPasswords.value[onlyId] || "").trim());
      const matchesSingleSelection =
        selectedCandidateIds.value.length === 1 && Number(selectedCandidateIds.value[0]) === onlyId;
      if (!hasRowPwd && matchesSingleSelection && showSinglePasswordOverride.value) {
        passwordOverride = (targetPasswordOverride.value || "").trim();
      }
    }
  }

  const deferredEntries = deferred.map((entry) => ({
    ...createQueueEntry(entry.targetAccountId, entry.email),
    status: "skipped",
    message: tt("当前家庭组空位不足，待换组或腾出空位后继续重试", "Deferred due to seat limit; retry after switching organizer or freeing seats"),
  }));
  queueEntries.value = [
    ...toRun.map((entry) => createQueueEntry(entry.targetAccountId, entry.email)),
    ...deferredEntries,
  ];
  pendingQueueContext = {
    organizerId,
    passwordOverride,
    refreshAfter: lastQueueContext.refreshAfter,
    runLimit: toRun.length,
  };
  lastQueueContext = { ...pendingQueueContext };
  void continueQueueFrom(0, epoch);
}

async function runQueuePostRefresh(refreshAfter, expectedEpoch) {
  if (expectedEpoch !== dialogEpoch) return;
  if (refreshAfter === "invite") {
    await loadOrganizerWorkspace();
  } else if (refreshAfter === "batch") {
    await loadOrganizersList();
    if (expectedEpoch === dialogEpoch && selectedOrganizerId.value) {
      await refreshSelectedOrganizerSeats(Number(selectedOrganizerId.value), { forceLive: true });
    }
  }
}

async function continueQueueFrom(startIdx, expectedEpoch = dialogEpoch) {
  if (!pendingQueueContext || expectedEpoch !== dialogEpoch) return;
  queueRunning.value = true;
  globalError.value = null;
  const { organizerId, passwordOverride, refreshAfter, runLimit } = pendingQueueContext;
  const maxIdx = Number.isFinite(runLimit)
    ? Math.min(queueEntries.value.length, Math.max(0, runLimit))
    : queueEntries.value.length;
  let dispatchedCount = 0;
  let pausedFor2FA = false;

  try {
    for (let idx = startIdx; idx < maxIdx; idx += 1) {
      if (expectedEpoch !== dialogEpoch) return;
      if (dispatchedCount > 0) {
        const stillValid = await sleepWithEpoch(BATCH_JOIN_PACE_MS, expectedEpoch);
        if (!stillValid) return;
      }
      const entry = queueEntries.value[idx];
      entry.status = "running";
      entry.message = "";
      entry.errorCode = "";
      entry.needsPassword = false;
      entry.needsMailSetup = false;
      dispatchedCount += 1;
      const pwd = resolveEntryPassword(entry.targetAccountId, passwordOverride);
      try {
        const res = await addAccountFamilyMember(
          organizerId,
          {
            target_account_id: entry.targetAccountId,
            target_password: pwd,
            auto_join_storage: autoJoinStorage.value,
            use_saved_credentials: !pwd.trim(),
            use_local_device_code: true,
          },
          auth.state.csrfToken,
        );
        if (expectedEpoch !== dialogEpoch) return;
        if (res?.status === "two_factor_required" && res?.challengeId) {
          entry.status = "two_factor";
          entry.message = tt("等待原地输入 6 位验证码", "Waiting inline 2FA code");
          active2FA.value = build2FAState(res, {
            organizerId,
            targetAccountId: entry.targetAccountId,
            targetEmail: entry.email,
            queueIndex: idx,
          });
          pausedFor2FA = true;
          queueRunning.value = false;
          return;
        }
        hasMutated.value = true;
        entry.status = "done";
        entry.message = res?.targetStorageError
          ? tt("已入组（共享空间提示：{e}）", "Joined (storage note: {e})", { e: res.targetStorageError })
          : tt("已入组", "Joined");
        clearRowPassword(entry.targetAccountId);
        markBatchTargetSucceeded(entry.targetAccountId);
      } catch (err) {
        if (expectedEpoch !== dialogEpoch) return;
        const info = classifyQueueError(err, entry.targetAccountId);
        entry.status = "failed";
        entry.errorCode = info.code;
        entry.needsPassword = info.needsPassword;
        entry.needsMailSetup = info.needsMailSetup;
        entry.message = info.message;
        if (info.isFamilyFull) {
          markRemainingQueueFamilyFull(idx + 1);
          break;
        }
      }
    }

    if (expectedEpoch !== dialogEpoch) return;
    pendingQueueContext = null;

    // 仅从勾选集中移除已成功项，保留失败项方便用户原地补填或一键重试
    const succeededIds = new Set(
      queueEntries.value.filter((entry) => entry.status === "done").map((entry) => Number(entry.targetAccountId)),
    );
    if (succeededIds.size > 0) {
      selectedCandidateIds.value = selectedCandidateIds.value.filter((id) => !succeededIds.has(Number(id)));
    }

    const { done, failed } = queueSummary.value;
    if (done > 0 && failed === 0) {
      successMessage(tt("本轮入组完成：成功 {ok} 个", "Finished: {ok} joined", { ok: done }));
    } else if (done > 0 && failed > 0) {
      ElMessage.warning(
        tt("本轮部分完成：成功 {ok} 个，失败 {fail} 个，可在下方查看原因或仅重试失败项", "Partially completed: {ok} joined, {fail} failed. Review details or retry failed below.", {
          ok: done,
          fail: failed,
        }),
      );
    } else if (failed > 0) {
      const firstErr = queueEntries.value.find((entry) => entry.status === "failed")?.message || "";
      ElMessage.error(
        failed === 1 && firstErr
          ? firstErr
          : tt("本轮 {fail} 个账号均拉入失败：{msg}", "All {fail} account(s) failed: {msg}", { fail: failed, msg: firstErr }),
      );
    }

    await runQueuePostRefresh(refreshAfter, expectedEpoch);
  } finally {
    if (expectedEpoch === dialogEpoch && !pausedFor2FA) {
      queueRunning.value = false;
    }
  }
}
</script>

<style scoped>
.tabular-nums { font-variant-numeric: tabular-nums lining-nums; }
.sr-only {
  position: absolute;
  width: 1px;
  height: 1px;
  padding: 0;
  margin: -1px;
  overflow: hidden;
  clip: rect(0, 0, 0, 0);
  white-space: nowrap;
  border: 0;
}
.fq-body {
  display: flex;
  flex-direction: column;
  gap: 12px;
  min-width: 0;
}
.fq-hero {
  display: flex;
  align-items: flex-start;
  justify-content: space-between;
  flex-wrap: wrap;
  gap: 10px 14px;
  padding: 12px 14px;
  border-radius: 12px;
}
.fq-hero__info {
  display: flex;
  flex-direction: column;
  gap: 6px;
  min-width: 0;
  flex: 1 1 260px;
}
.fq-hero__title-row {
  display: flex;
  align-items: center;
  flex-wrap: wrap;
  gap: 6px;
}
.fq-hero__meta {
  display: flex;
  align-items: center;
  flex-wrap: wrap;
  gap: 6px;
  font-size: 12px;
  color: var(--text-secondary);
}
.fq-hero__actions {
  display: inline-flex;
  align-items: center;
  flex-wrap: wrap;
  gap: 6px;
}
.fq-email {
  font-size: 13px;
  font-weight: 600;
  color: var(--text-primary);
  word-break: break-all;
}
.fq-note {
  font-size: 12px;
  color: var(--text-secondary);
}
.fq-tabs {
  display: flex;
  align-items: center;
  flex-wrap: wrap;
  gap: 8px;
}
.fq-tab-btn {
  display: inline-flex;
  align-items: center;
  gap: 6px;
  padding: 6px 12px;
  border-radius: 999px;
  border: 1px solid var(--border);
  background: transparent;
  color: var(--text-secondary);
  font-size: 12px;
  font-weight: 500;
  cursor: pointer;
  transition: border-color 140ms ease, color 140ms ease, background-color 140ms ease;
}
.fq-tab-btn.is-active {
  border-color: var(--el-color-primary);
  background: color-mix(in srgb, var(--el-color-primary) 12%, transparent);
  color: var(--el-color-primary);
  font-weight: 600;
}
.fq-tab-count {
  padding: 0 6px;
  border-radius: 999px;
  background: var(--el-fill-color-light);
  font-size: 11px;
}
.fq-filter-bar {
  display: flex;
  align-items: center;
  flex-wrap: wrap;
  gap: 8px;
}
.fq-filter-bar__search {
  flex: 1 1 180px;
  min-width: 150px;
}
.fq-pill-group {
  display: inline-flex;
  align-items: center;
  flex-wrap: wrap;
  gap: 4px;
}
.fq-pill-btn {
  padding: 4px 10px;
  border-radius: 999px;
  border: 1px solid var(--border);
  background: transparent;
  color: var(--text-secondary);
  font-size: 12px;
  cursor: pointer;
}
.fq-pill-btn.is-active {
  border-color: var(--el-color-primary);
  background: color-mix(in srgb, var(--el-color-primary) 12%, transparent);
  color: var(--el-color-primary);
  font-weight: 600;
}
.fq-toggle-row {
  display: flex;
  align-items: center;
  flex-wrap: wrap;
  gap: 8px 12px;
}
.fq-inline-link {
  border: 0;
  background: transparent;
  padding: 0;
  color: var(--el-color-warning);
  font-size: 12px;
  cursor: pointer;
  text-decoration: underline;
  text-underline-offset: 2px;
}
.fq-spacer {
  flex: 1 1 auto;
}
.fq-list {
  display: flex;
  flex-direction: column;
  gap: 8px;
  max-height: 290px;
  overflow-y: auto;
  padding-right: 2px;
}
.fq-list--compact {
  max-height: 230px;
}
.fq-row {
  display: flex;
  align-items: center;
  flex-wrap: wrap;
  gap: 8px 10px;
  padding: 10px 12px;
  border-radius: 12px;
  cursor: pointer;
  transition: border-color 140ms ease, background-color 140ms ease;
}
.fq-row.is-selected {
  border-color: var(--el-color-primary-light-3, var(--el-color-primary));
  box-shadow: 0 0 0 1px color-mix(in srgb, var(--el-color-primary) 26%, transparent);
}
.fq-row.is-disabled {
  opacity: 0.72;
  cursor: default;
}
.fq-row__body {
  display: flex;
  align-items: center;
  justify-content: space-between;
  flex-wrap: wrap;
  gap: 6px 10px;
  flex: 1 1 0;
  min-width: 0;
}
.fq-row__main {
  display: flex;
  flex-direction: column;
  gap: 3px;
  flex: 1 1 220px;
  min-width: 0;
}
.fq-row__head {
  display: flex;
  align-items: center;
  flex-wrap: wrap;
  gap: 6px;
}
.fq-row__sub {
  font-size: 12px;
  color: var(--text-secondary);
}
.fq-row__sub--warn {
  color: var(--el-color-warning);
}
.fq-row__badges {
  display: inline-flex;
  align-items: center;
  flex-wrap: wrap;
  gap: 6px;
  margin-left: auto;
}
.fq-empty-box {
  display: flex;
  align-items: center;
  justify-content: center;
  flex-wrap: wrap;
  gap: 8px;
  padding: 20px 14px;
  border-radius: 12px;
  font-size: 13px;
  color: var(--text-secondary);
  text-align: center;
}
.fq-options-bar {
  display: flex;
  align-items: center;
  justify-content: space-between;
  flex-wrap: wrap;
  gap: 8px 12px;
  padding: 10px 12px;
  border-radius: 12px;
}
.fq-options-bar__pwd {
  flex: 1 1 210px;
  max-width: 280px;
}
.fq-options-bar__pwd-status {
  display: inline-flex;
  align-items: center;
  flex-wrap: wrap;
  gap: 6px;
}
.fq-missing-pwd-box {
  display: flex;
  flex-direction: column;
  gap: 8px;
  padding: 10px 12px;
  border-radius: 12px;
  border: 1px solid color-mix(in srgb, var(--el-color-warning) 35%, transparent);
}
.fq-missing-pwd-box__head {
  display: flex;
  flex-direction: column;
  gap: 2px;
  font-size: 12px;
}
.fq-missing-pwd-row {
  display: flex;
  align-items: center;
  justify-content: space-between;
  flex-wrap: wrap;
  gap: 8px;
}
.fq-missing-pwd-row__input {
  flex: 1 1 210px;
  max-width: 260px;
}
.fq-row__inline-pwd {
  flex: 1 0 100%;
  margin-top: 6px;
}
.fq-hint {
  font-size: 12px;
  color: var(--text-secondary);
}
.fq-create-card {
  display: flex;
  align-items: center;
  justify-content: space-between;
  flex-wrap: wrap;
  gap: 10px;
  padding: 12px 14px;
  border-radius: 12px;
}
.fq-create-card__copy {
  display: flex;
  flex-direction: column;
  gap: 2px;
  min-width: 0;
  flex: 1 1 240px;
}
.fq-create-card__copy strong {
  font-size: 13px;
}
.fq-create-card__copy small {
  font-size: 12px;
  color: var(--text-secondary);
}
.fq-section-head {
  display: flex;
  align-items: center;
  justify-content: space-between;
  flex-wrap: wrap;
  gap: 8px;
}
.fq-section-head strong {
  font-size: 13px;
}
.fq-section-head__tools {
  display: inline-flex;
  align-items: center;
  flex-wrap: wrap;
  gap: 8px;
}
.fq-section-head__search {
  width: 210px;
  max-width: 100%;
}
.fq-body {
  --el-checkbox-checked-text-color: var(--text-primary);
}
.fq-body :deep(.el-checkbox.is-checked .el-checkbox__label),
.fq-body :deep(.el-checkbox__input.is-checked + .el-checkbox__label) {
  color: var(--text-primary);
}
.fq-org-grid {
  display: grid;
  grid-template-columns: repeat(auto-fill, minmax(240px, 1fr));
  gap: 8px;
  max-height: 180px;
  overflow-y: auto;
}
.fq-org-card {
  display: flex;
  align-items: flex-start;
  gap: 8px;
  padding: 10px 12px;
  border-radius: 12px;
  cursor: pointer;
}
.fq-org-card.is-selected {
  border-color: var(--el-color-primary);
  box-shadow: 0 0 0 1px color-mix(in srgb, var(--el-color-primary) 28%, transparent);
}
.fq-org-card__copy {
  display: flex;
  flex-direction: column;
  gap: 4px;
  min-width: 0;
}
.fq-org-card__meta {
  display: flex;
  align-items: center;
  flex-wrap: wrap;
  gap: 6px;
}
.fq-member-panel {
  display: flex;
  flex-direction: column;
  gap: 12px;
  padding: 12px 14px;
  border-radius: 12px;
}
.fq-member-panel__row {
  display: flex;
  align-items: center;
  justify-content: space-between;
  flex-wrap: wrap;
  gap: 8px;
  font-size: 13px;
}
.fq-member-panel__actions {
  display: flex;
  align-items: center;
  flex-wrap: wrap;
  gap: 8px;
}
.fq-2fa-panel {
  display: flex;
  flex-direction: column;
  gap: 10px;
  padding: 12px 14px;
  border-radius: 12px;
  border: 1px solid color-mix(in srgb, var(--el-color-warning) 45%, transparent);
}
.fq-2fa-panel__head {
  display: flex;
  align-items: center;
  flex-wrap: wrap;
  gap: 8px;
}
.fq-2fa-panel__desc {
  margin: 0;
  font-size: 12px;
  color: var(--text-secondary);
}
.fq-2fa-panel__controls,
.fq-2fa-panel__submit {
  display: flex;
  align-items: center;
  flex-wrap: wrap;
  gap: 8px;
}
.fq-queue-panel {
  display: flex;
  flex-direction: column;
  gap: 8px;
}
.fq-queue-panel__head {
  display: flex;
  align-items: center;
  justify-content: space-between;
  flex-wrap: wrap;
  gap: 8px;
  font-size: 12px;
  color: var(--text-secondary);
}
.fq-queue-list {
  display: flex;
  flex-direction: column;
  gap: 6px;
  max-height: 210px;
  overflow-y: auto;
}
.fq-queue-row {
  display: flex;
  flex-direction: column;
  gap: 6px;
  padding: 8px 10px;
  border-radius: 10px;
}
.fq-queue-row__top {
  display: flex;
  align-items: center;
  justify-content: space-between;
  flex-wrap: wrap;
  gap: 8px;
}
.fq-queue-row__fix {
  width: 100%;
}
.fq-queue-row__status {
  display: inline-flex;
  align-items: center;
  flex-wrap: wrap;
  gap: 6px;
}
.fq-queue-row__msg {
  font-size: 12px;
  color: var(--text-secondary);
}
.fq-queue-row__msg.is-error {
  color: var(--el-color-danger);
}
.fq-footer {
  display: flex;
  align-items: center;
  justify-content: flex-end;
  flex-wrap: wrap;
  gap: 8px;
}
@media (max-width: 640px) {
  .fq-body {
    gap: 8px;
  }
  .fq-hero {
    padding: 8px 10px;
  }
  .fq-filter-bar,
  .fq-toggle-row {
    gap: 6px 8px;
  }
  .fq-row {
    flex-wrap: nowrap;
    align-items: flex-start;
    padding: 8px 10px;
  }
  .fq-row__body {
    flex-direction: column;
    align-items: flex-start;
    gap: 5px;
  }
  .fq-row__main {
    flex: 0 0 auto;
    width: 100%;
    min-width: 0;
  }
  .fq-row__badges {
    margin-left: 0;
    width: 100%;
  }
  .fq-section-head__tools {
    width: 100%;
  }
  .fq-section-head__search {
    width: 100%;
    flex: 1 1 100%;
  }
  .fq-options-bar__pwd {
    max-width: 100%;
  }
  .fq-org-grid {
    grid-template-columns: 1fr;
  }
}
</style>
