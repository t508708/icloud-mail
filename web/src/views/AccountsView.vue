<template>
  <section
    ref="accountSelectionContainer"
    class="page-stack virtual-list-page"
    aria-labelledby="accounts-section-title"
    @pointerdown.capture="accountSelection.drag.pointerDown"
  >
    <SectionHeader
      id="accounts-section-title"
      :title="tt('账号列表', 'Accounts')"
      :description="tt('管理主号、子号与收信连接。', 'Manage primary accounts, members, and mail connections.')"
    >
      <template #actions>
        <el-tooltip v-if="activeTab === 'list'" :content="t('accountsSec.list.refreshAria', {}, '刷新账号列表')" placement="bottom">
          <el-button :icon="Refresh" circle :loading="loading" :aria-label="t('accountsSec.list.refreshAria', {}, '刷新账号列表')" @click="loadAccounts({ bypassCache: true, refreshHealth: true })" />
        </el-tooltip>
        <el-button v-if="canBatchCreate" plain :icon="Upload" @click="openBatchCreateDialog">{{ t("accountsSec.list.batchImportBtn", {}, "批量导入") }}</el-button>
        <el-button plain :icon="Operation" @click="openAccountBatchCenter">{{ t("accountsSec.list.batchBtn", {}, "批量任务") }}</el-button>
        <el-button plain :icon="Plus" @click="openNewMemberAccount">{{ t("accountsSec.list.addMemberBtn", {}, "添加子号") }}</el-button>
        <el-button type="primary" :icon="Plus" @click="openNewAccount">{{ t("accountsSec.list.addPrimaryBtn", {}, "添加主号") }}</el-button>
      </template>
    </SectionHeader>

    <div class="accounts-mode-bar">
      <div ref="tabTrackRef" class="lg-segmented" role="tablist" :aria-label="t('accountsSec.list.viewSwitchAria', {}, '账号管理视图切换')">
        <span class="lg-segmented__thumb" :style="thumbStyle" aria-hidden="true" />
        <button type="button" role="tab" class="lg-segmented__btn" :class="{ 'is-active': activeTab === 'list' }" :aria-selected="activeTab === 'list' ? 'true' : 'false'" :data-seg-active="activeTab === 'list' ? 'true' : 'false'" @click="selectTab('list')">
          {{ tt("账号列表", "Account List") }}
        </button>
        <button type="button" role="tab" class="lg-segmented__btn" :class="{ 'is-active': activeTab === 'roi' }" :aria-selected="activeTab === 'roi' ? 'true' : 'false'" :data-seg-active="activeTab === 'roi' ? 'true' : 'false'" @click="selectTab('roi')">
          {{ tt("产能统计", "Yield & ROI") }}
        </button>
      </div>
    </div>

    <Transition name="lg-swap" :duration="{ enter: 120, leave: 0 }">
      <AccountRoiPanel v-if="activeTab === 'roi'" key="roi" />

      <div v-else key="list" class="page-stack">
      <div class="accounts-search-bar list-sticky-toolbar lg-crystal-bar lg-conic-rim" role="search" :aria-label="t('accountsSec.list.searchAria', {}, '搜索账号')">
        <el-input
          v-model="queryDraft"
          clearable
          maxlength="200"
          :prefix-icon="Search"
          :placeholder="t('accountsSec.list.searchPlaceholder', {}, '搜索主号/子号邮箱或备注')"
          :aria-label="t('accountsSec.list.searchPlaceholder', {}, '搜索主号/子号邮箱或备注')"
          @keyup.enter="applyAccountSearch"
          @clear="applyAccountSearch"
        />
        <el-select v-model="roleFilter" style="width: 150px" :aria-label="t('accountsSec.list.roleFilterAria', {}, '按账号角色筛选')" @change="applyRoleFilter">
          <el-option :label="t('accountsSec.list.roleAll', {}, '全部角色')" value="all" />
          <el-option :label="t('accountsSec.list.rolePrimary', {}, '仅主号')" value="primary" />
          <el-option :label="t('accountsSec.list.roleMember', {}, '仅子号')" value="member" />
        </el-select>
        <el-button type="primary" :icon="Search" @click="applyAccountSearch">{{ t("common.search", {}, "搜索") }}</el-button>
        <el-button v-if="hasAccountFilter" @click="clearAccountSearch">{{ t("common.reset", {}, "重置") }}</el-button>
        <div class="list-sort-bar" role="group" :aria-label="t('accountsSec.list.sortAria', {}, '附加排序')">
          <SortableColumnHeader :label="t('accountsSec.list.sortCredentialExpires', {}, '凭据到期')" sort-key="credential_expires_at" :sort-by="sortBy" :sort-order="sortOrder" pill @sort-change="handleSortChange" />
          <SortableColumnHeader :label="t('accountsSec.list.sortCreatedAt', {}, '创建时间')" sort-key="created_at" :sort-by="sortBy" :sort-order="sortOrder" pill @sort-change="handleSortChange" />
        </div>
        <FamilyTreeModeBar :model-value="viewMode" :collapsible-count="collapsibleGroupKeys.length" :all-collapsed="allTreeCollapsed" @update:model-value="handleViewModeChange" @toggle-all="toggleAllTreeGroups" />
        <span v-if="(loading || !hasLoadedOnce) && total <= 0" class="accounts-count-pill is-loading" role="status" aria-live="polite">{{ t("common.loading", {}, "加载中…") }}</span>
        <span v-else-if="total > 0" class="accounts-count-pill" :aria-busy="loading ? 'true' : 'false'">{{ tt("共 {n} 个账号", "{n} accounts", { n: formatNum(total) }) }}<template v-if="loading"> · {{ tt("刷新中…", "Refreshing…") }}</template></span>
      </div>

      <AccountCapabilityFilterBanner
        v-if="capabilityFilter"
        :capability="capabilityFilter"
        :capability-state="capabilityStateFilter"
        :total="total"
        :single-account="singleFocusedAccount"
        @update:capability-state="handleCapabilityStateChange"
        @open-target="(to) => router.push(to)"
        @clear="clearCapabilityFilter"
      />

      <AccountPoolHealthBar v-model="healthFilter" :summary="localizedHealthSummary" @change="applyRoleFilter" />

      <div
        class="accounts-quick-filter-bar lg-crystal-bar lg-conic-rim"
        role="region"
        :aria-label="tt('家庭组与容量快捷筛选', 'Quick family and capacity filters')"
      >
        <div class="accounts-quick-presets" role="group" :aria-label="tt('快捷场景筛选', 'Quick scenario presets')">
          <button
            v-for="preset in quickFilterPresets"
            :key="preset.key"
            type="button"
            class="accounts-quick-pill"
            :class="{ 'is-active': activeQuickPreset === preset.key }"
            :data-quick-preset="preset.key"
            @click="applyQuickPreset(preset)"
          >
            {{ currentLocale().startsWith('zh') ? preset.labelZh : preset.labelEn }}
          </button>
        </div>

        <div class="accounts-quick-selects">
          <el-select
            v-model="aliasBucketFilter"
            size="small"
            class="accounts-quick-select"
            :aria-label="tt('按隐私邮箱容量筛选', 'Filter by alias capacity')"
            @change="applyRoleFilter"
          >
            <el-option :label="tt('全部容量', 'All Capacity')" value="all" />
            <el-option :label="tt('0 隐私邮箱 (新号)', '0 Aliases (Fresh)')" value="zero" />
            <el-option :label="tt('未满 (<740)', 'Under 740 (<740)')" value="under_740" />
            <el-option :label="tt('已满额 (≥740)', 'Full (≥740)')" value="full_740" />
          </el-select>

          <el-select
            v-model="familyStatusFilter"
            size="small"
            class="accounts-quick-select"
            :aria-label="tt('按家庭组状态筛选', 'Filter by family status')"
            @change="applyRoleFilter"
          >
            <el-option :label="tt('全部家庭状态', 'All Family States')" value="all" />
            <el-option :label="tt('未入组 (主号/子号)', 'Not in Family')" value="not_joined" />
            <el-option :label="tt('家庭组织者 (全部)', 'Family Organizer')" value="organizer" />
            <el-option :label="tt('有空位组织者 (<6/6)', 'Open Organizer (<6/6)')" value="organizer_open" />
            <el-option :label="tt('已满员组织者 (6/6)', 'Full Organizer (6/6)')" value="organizer_full" />
            <el-option :label="tt('家庭成员', 'Family Member')" value="member" />
          </el-select>

          <button
            type="button"
            class="accounts-quick-pill accounts-quick-pill--toggle"
            :class="{ 'is-active': isHidingFull740 }"
            data-toggle-hide-740="true"
            @click="toggleHideFull740"
          >
            {{ isHidingFull740 ? tt("已隐藏 ≥740", "Hiding ≥740") : tt("隐藏 ≥740", "Hide ≥740") }}
          </button>
        </div>
      </div>

      <div
        v-if="accounts.length > 0 || selectedCount > 0"
        class="account-selection-toolbar lg-crystal-bar lg-conic-rim"
        role="group"
        :aria-label="t('accountsSec.selection.toolbarAria', {}, '账号批量操作栏')"
      >
        <el-checkbox
          :model-value="isAllVisibleSelected"
          :indeterminate="isIndeterminate"
          :disabled="selectionBusy || displayedAccounts.length === 0"
          :aria-label="t('accountsSec.list.selectAllAria', {}, '全选当前页账号')"
          @change="toggleAllVisible"
        >
          {{ t("accountsSec.selection.selectPage", {}, "本页全选") }}
        </el-checkbox>

        <span v-if="selectedCount > 0" class="selection-count tabular-nums">
          {{
            t("accountsSec.selection.selectedSummary", {
              total: formatNum(selectedCount),
              primary: formatNum(selectedPrimaryCount),
              member: formatNum(selectedMemberCount),
            })
          }}
        </span>
        <span v-else class="account-selection-toolbar__hint">
          {{ t("accountsSec.selection.selectedCountZero", {}, "勾选账号可执行批量删除（支持按住复选框拖动连选）") }}
        </span>

        <el-tag
          v-if="hiddenSelectedCount > 0"
          size="small"
          type="warning"
          effect="plain"
          disable-transitions
        >
          {{ t("accountsSec.selection.hiddenSelectedHint", { count: formatNum(hiddenSelectedCount) }) }}
        </el-tag>

        <div class="account-selection-toolbar__quick">
          <el-button
            text
            size="small"
            :disabled="selectionBusy || displayedAccounts.length === 0"
            @click="handleSelectOnlyRole('primary')"
          >
            {{ t("accountsSec.selection.selectOnlyPrimary", {}, "仅选主号") }}
          </el-button>
          <el-button
            text
            size="small"
            :disabled="selectionBusy || displayedAccounts.length === 0"
            @click="handleSelectOnlyRole('member')"
          >
            {{ t("accountsSec.selection.selectOnlyMember", {}, "仅选子号") }}
          </el-button>
          <el-button
            v-if="selectedPrimaryCount > 0"
            text
            size="small"
            :type="attachedMemberCandidatesCount > 0 ? 'primary' : ''"
            :disabled="selectionBusy || attachedMemberCandidatesCount <= 0"
            @click="handleSelectAttachedMembers"
          >
            {{
              attachedMemberCandidatesCount > 0
                ? t("accountsSec.selection.selectAttachedMembersCount", { count: formatNum(attachedMemberCandidatesCount) })
                : t("accountsSec.selection.selectAttachedMembers", {}, "选中旗下子号")
            }}
          </el-button>
          <el-button
            v-if="selectedCount > 0"
            text
            size="small"
            :disabled="selectionBusy"
            @click="clearSelection"
          >
            {{ t("accountsSec.selection.clearSelection", {}, "清空") }}
          </el-button>
        </div>

        <span class="account-selection-toolbar__spacer" />

        <el-button
          v-if="canBatchFamilyJoin"
          type="primary"
          plain
          size="small"
          :disabled="selectionBusy || selectedCount <= 0"
          data-batch-join-family-btn="true"
          @click="openBatchJoinFamilyDialog"
        >
          {{
            selectedCount > 0
              ? t("accountsSec.selection.batchJoinFamilyCountBtn", { count: formatNum(selectedCount) })
              : t("accountsSec.selection.batchJoinFamilyBtn", {}, "批量入组")
          }}
        </el-button>

        <el-button
          v-if="canBatchDelete"
          type="danger"
          plain
          size="small"
          :icon="Delete"
          :disabled="selectionBusy || selectedCount <= 0"
          @click="openBatchDeleteDialog"
        >
          {{
            selectedCount > 0
              ? t("accountsSec.selection.batchDeleteCountBtn", { count: formatNum(selectedCount) })
              : t("accountsSec.selection.batchDeleteBtn", {}, "批量删除")
          }}
        </el-button>
      </div>

      <div v-if="loading && accounts.length === 0" class="data-panel loading-panel lg-crystal-panel lg-conic-rim">
        <GlassSkeleton variant="table" :rows="5" :label="t('accountsSec.list.loadingAria', {}, '正在加载账号列表')" />
      </div>

      <div v-else-if="loadError && accounts.length === 0" class="load-failed">
        <RequestAlert :error="loadError" />
        <el-button :icon="Refresh" @click="loadAccounts({ bypassCache: true, refreshHealth: true })">{{ t("accountsSec.common.reload", {}, "重新加载") }}</el-button>
      </div>

      <EmptyState
        v-else-if="accounts.length === 0"
        :title="hasAccountFilter ? t('accountsSec.list.emptyFilteredTitle', {}, '没有匹配的账号') : t('accountsSec.list.emptyTitle', {}, '暂无账号')"
        :description="hasAccountFilter ? t('accountsSec.list.emptyFilteredDesc', {}, '请尝试其他筛选条件或重置筛选。') : t('accountsSec.list.emptyDesc', {}, '支持通过 Apple 设备一键登录接入 iCloud 主号与子号，或添加自定义域名邮箱。')"
      >
        <el-button v-if="hasAccountFilter" @click="clearAccountSearch">{{ t("accountsSec.list.resetFilter", {}, "重置筛选") }}</el-button>
        <el-button v-else type="primary" :icon="Plus" @click="openNewAccount">{{ t("accountsSec.list.addFirstPrimaryBtn", {}, "添加第一个主号") }}</el-button>
      </EmptyState>

      <template v-else>
        <RequestAlert v-if="loadError" :error="loadError" closable @close="loadError = null" />

        <Transition name="lg-inline-expand">
          <div v-if="expandedAccount && (!isMobileViewport || pageSize > 100 || pageSize === ALL_PAGE_SIZE)" class="accounts-inline-expand-stage" :style="expandOriginStyle"><AccountInlineExpandCard :account="expandedAccount" mode="desktop" :keepalive-label="resolveRowKeepaliveLabel(expandedAccount)" :keepalive-next-text="resolveRowKeepaliveNextText(expandedAccount)" :readiness="expandedReadiness" :readiness-loading="expandedReadinessLoading" :readiness-error="expandedReadinessError" :can-prev="expandedAccountIndex > 0" :can-next="expandedAccountIndex >= 0 && expandedAccountIndex < displayedAccounts.length - 1" @close="closeInlineExpand" @navigate="navigateInlineExpand" @open-detail="openAccount" @open-repair="openAccountRepair" @open-doctor="openAccountDeviceDoctor" @open-family-quick="handleInlineFamilyQuick" /></div>
        </Transition>

        <div
          v-if="!isMobileViewport || pageSize > 100 || pageSize === ALL_PAGE_SIZE"
          class="data-panel desktop-data-table virtual-list-table lg-crystal-panel lg-conic-rim"
          :class="{ 'desktop-data-table--force': pageSize > 100 || pageSize === ALL_PAGE_SIZE }"
          :aria-busy="loading"
        >
          <VirtualDataTable
            :columns="localizedAccountColumns"
            :data="displayedAccounts"
            row-key="id"
            fill-height
            :row-height="accountRowHeight"
            :loading="loading"
            :sort-by="sortBy"
            :sort-order="sortOrder"
            @sort-change="handleSortChange"
          >
            <template #header-cell="{ column }">
              <el-checkbox
                v-if="column.key === 'selection'"
                :model-value="isAllVisibleSelected"
                :indeterminate="isIndeterminate"
                :disabled="selectionBusy || displayedAccounts.length === 0"
                :aria-label="t('accountsSec.list.selectAllAria', {}, '全选当前页账号')"
                @change="toggleAllVisible"
              />
              <SortableColumnHeader
                v-else-if="column.sortableKey"
                :label="column.title"
                :sort-key="column.sortableKey"
                :sort-by="sortBy"
                :sort-order="sortOrder"
                :align="column.align || 'left'"
                @sort-change="handleSortChange"
              />
              <template v-else>{{ column.title }}</template>
            </template>
            <template #cell="{ column, row }">
              <template v-if="column.key === 'selection'">
                <el-checkbox
                  :model-value="isSelected(row.id)"
                  :disabled="selectionBusy"
                  :data-selection-id="row.id"
                  :data-selection-disabled="selectionBusy"
                  :aria-label="t('accountsSec.list.selectRowAria', { email: formatRowIdentity(row) })"
                  @change="toggleRow(row, $event)"
                />
              </template>
              <template v-else-if="column.key === 'account'">
                <div class="primary-stack" :class="{ 'accounts-tree-child': row._treeDepth === 1, 'accounts-tree-child--last': row._treeIsLastChild }">
                  <div class="accounts-identity-row list-identity-row">
                    <button v-if="row._treeRole === 'organizer' && row._treeChildCount > 0" type="button" class="accounts-tree-toggle-btn" :aria-expanded="row._treeCollapsed ? 'false' : 'true'" :data-tree-toggle="row._treeGroupKey" @click.stop="toggleTreeGroup(row._treeGroupKey)">{{ row._treeCollapsed ? "▸" : "▾" }}</button>
                    <el-tag v-if="row.mailboxType !== 'custom' && isMemberRoleBadge(row)" size="small" type="warning" effect="plain" disable-transitions>{{ t("accountsSec.roles.member", {}, "子号") }}</el-tag>
                    <el-tag v-else-if="row.mailboxType !== 'custom'" size="small" type="info" effect="plain" disable-transitions>{{ t("accountsSec.roles.primary", {}, "主号") }}</el-tag>
                    <el-tag v-if="formatRegionBadge(row)" size="small" type="info" effect="plain" disable-transitions>{{ formatRegionBadge(row) }}</el-tag>
                    <button type="button" class="accounts-expand-name-btn" :title="row.mailboxType === 'custom' ? `@${row.emailSuffix}` : row.email" :aria-expanded="expandedAccountId === row.id ? 'true' : 'false'" :data-account-expand-row="row.id" @click="toggleInlineExpand(row, $event)"><span class="accounts-expand-chevron" :class="{ 'is-open': expandedAccountId === row.id }" aria-hidden="true">▸</span><strong>{{ row.mailboxType === "custom" ? `@${row.emailSuffix}` : row.email }}</strong></button>
                  </div>
                  <div class="list-identity-subline">
                    <el-tag v-if="row._treeRole === 'organizer' && row._treeChildCount > 0" size="small" :type="resolveRowFamilySeatTag(row).type" effect="plain" disable-transitions>{{ row._treeCollapsed ? tt("已收起 {n} 子号", "{n} hidden", { n: row._treeChildCount }) : resolveRowFamilySeatTag(row).label }}</el-tag>
                    <el-tag v-else-if="resolveRowFamilySeatTag(row)" size="small" :type="resolveRowFamilySeatTag(row).type" effect="plain" disable-transitions :title="resolveRowFamilySeatTag(row).title">{{ resolveRowFamilySeatTag(row).label }}</el-tag>
                    <el-tag v-if="row._treeStandaloneHint && !resolveRowFamilySeatTag(row)" size="small" type="info" effect="plain" disable-transitions>{{ row._treeStandaloneHint }}</el-tag>
                    <el-tag v-if="row.mailboxType !== 'custom' && row.receiveMode === 'apple_native'" size="small" type="success" effect="plain" disable-transitions>{{ t("accountsSec.badges.nativeMail", {}, "原生邮件") }}</el-tag>
                    <el-tag v-else-if="row.mailboxType !== 'custom' && row.receiveMode === 'none'" size="small" type="info" effect="plain" disable-transitions>{{ t("accountsSec.badges.deviceOnly", {}, "纯设备") }}</el-tag>
                    <el-tag v-else-if="row.mailboxType !== 'custom' && row.receiveMode === 'webmail'" size="small" type="info" effect="plain" disable-transitions>{{ t("accountsSec.badges.webmail", {}, "网页收件") }}</el-tag>
                    <el-tag v-if="row.proxy?.enabled" size="small" type="info" effect="plain" disable-transitions>{{ t("accountsSec.badges.dedicatedProxy", {}, "独立代理") }}</el-tag>
                    <el-tag v-if="isRowDisabled(row)" size="small" type="info" effect="plain" disable-transitions>{{ t("common.disabled", {}, "已停用") }}</el-tag>
                    <small>{{ row.name ? tt(`备注：${row.name}`, `Note: ${row.name}`) : t("accountsSec.common.noNote", {}, "未填写备注") }}</small>
                  </div>
                </div>
              </template>
              <template v-else-if="column.key === 'status'">
                <div class="list-status-cell" :title="rowStatusTooltip(row)">
                  <div class="list-badge-group">
                    <SyncStatus v-if="!isRowLocked(row)" :item="row" />
                    <span v-if="shouldShowHealthBucketPill(row)" class="list-status-pill" :class="`list-status-pill--${isRowLocked(row) ? 'locked' : (row.healthBucket || 'default')}`">{{ resolveHealthBucketText(row) }}</span>
                    <el-tag v-if="!isRowLocked(row) && !isRowDisabled(row) && row.capabilityFocus" :type="row.capabilityFocus.tagType" size="small" effect="plain">
                      {{ formatCapabilityFocusChip(row) }}
                    </el-tag>
                    <el-tag v-if="resolveRowKeepaliveLabel(row)" type="success" size="small" effect="plain" disable-transitions>
                      {{ resolveRowKeepaliveLabel(row) }}
                    </el-tag>
                    <el-tag v-if="isAutoCreateManuallyPaused(row)" type="info" size="small" effect="plain" disable-transitions>
                      {{ t("common.manualPaused", {}, "手动暂停中") }}
                    </el-tag>
                  </div>
                </div>
              </template>
              <template v-else-if="column.key === 'aliasCount'">
                <div class="accounts-alias-cell tabular-nums">
                  <span>{{ formatNum(row.aliasCount) }}</span>
                  <span v-if="isAliasCountFull(row)" class="accounts-alias-badge accounts-alias-badge--full">{{ tt("已满", "Full") }}</span>
                  <span v-else-if="row.mailboxType !== 'custom' && Number(row.aliasCount || 0) === 0" class="accounts-alias-badge accounts-alias-badge--fresh">{{ tt("新号", "New") }}</span>
                  <small v-if="row.disabledAliasCount > 0" class="accounts-alias-disabled-note">
                    {{ tt("（+{n} 停用）", " (+{n} off)", { n: formatNum(row.disabledAliasCount) }) }}
                  </small>
                </div>
              </template>
              <template v-else-if="column.key === 'lastSyncedAt'">
                {{ formatTime(row.lastSyncedAt || row.hmeDirectorySyncedAt, { seconds: true }) }}
              </template>
              <template v-else-if="column.key === 'actions'">
                <div class="accounts-row-actions list-row-actions">
                  <el-button link type="info" :data-account-expand-btn="row.id" @click="toggleInlineExpand(row, $event)">{{ expandedAccountId === row.id ? tt("收起", "Collapse") : tt("预览", "Preview") }}</el-button>
                  <el-button
                    v-if="resolveRowFamilyQuickAction(row)"
                    link
                    :type="resolveRowFamilyQuickAction(row).type"
                    :data-account-family-quick="row.id"
                    @click.stop="openFamilyQuickDialog(row, resolveRowFamilyQuickAction(row).mode)"
                  >
                    {{ resolveRowFamilyQuickAction(row).label }}
                  </el-button>
                  <el-button v-if="!isRowLocked(row) && !isRowDisabled(row) && row.mailboxType !== 'custom' && row.capabilityFocus" link :type="capabilityActionTarget(row).buttonType" @click="openCapabilityTarget(row)">{{ capabilityActionTarget(row).label }}</el-button>
                  <el-button v-if="!isRowLocked(row) && !isRowDisabled(row) && row.mailboxType !== 'custom' && (row.healthBucket === 'auth_invalid' || row.healthBucket === 'expiring')" link type="warning" @click="openAccountRepair(row.id)">{{ t("accountsSec.list.repairBtn", {}, "修复连接") }}</el-button>
                  <el-button v-if="!isRowLocked(row) && !isRowDisabled(row) && row.mailboxType !== 'custom' && (row.healthBucket === 'auth_invalid' || row.healthBucket === 'expiring')" link type="info" @click="openAccountDeviceDoctor(row.id)">{{ t("accountsSec.list.doctorBtn", {}, "设备诊断") }}</el-button>
                  <el-button link type="primary" :icon="Setting" @click="openAccount(row.id, $event)">{{ t("accountsSec.list.manageBtn", {}, "管理") }}</el-button>
                </div>
              </template>
            </template>
          </VirtualDataTable>
        </div>

        <div v-if="displayedAccounts.length > 0 && pageSize <= 100 && pageSize > ALL_PAGE_SIZE && isMobileViewport" class="mobile-record-list" :aria-busy="loading">
          <article
            v-for="account in displayedAccounts"
            :key="account.id"
            class="mobile-record lg-crystal-subrow"
            :class="{
              'accounts-tree-child-card': account._treeDepth === 1,
              'mobile-record--selected': isSelected(account.id),
            }"
          >
            <header class="mobile-record__header">
              <div class="mobile-account-head-left">
                <div class="mobile-account-selection">
                  <el-checkbox
                    :model-value="isSelected(account.id)"
                    :disabled="selectionBusy"
                    :data-selection-id="account.id"
                    :data-selection-disabled="selectionBusy"
                    :aria-label="t('accountsSec.list.selectRowAria', { email: formatRowIdentity(account) })"
                    @change="toggleRow(account, $event)"
                  />
                </div>
                <div class="primary-stack">
                  <div class="accounts-identity-row accounts-identity-row--mobile">
                    <button v-if="account._treeRole === 'organizer' && account._treeChildCount > 0" type="button" class="accounts-tree-toggle-btn" :aria-expanded="account._treeCollapsed ? 'false' : 'true'" @click.stop="toggleTreeGroup(account._treeGroupKey)">{{ account._treeCollapsed ? "▸" : "▾" }}</button>
                    <el-tag v-if="account.mailboxType !== 'custom' && isMemberRoleBadge(account)" size="small" type="warning" effect="plain" disable-transitions>{{ t("accountsSec.roles.member", {}, "子号") }}</el-tag>
                    <el-tag v-else-if="account.mailboxType !== 'custom'" size="small" type="info" effect="plain" disable-transitions>{{ t("accountsSec.roles.primary", {}, "主号") }}</el-tag>
                    <el-tag v-if="formatRegionBadge(account)" size="small" type="info" effect="plain" disable-transitions>{{ formatRegionBadge(account) }}</el-tag>
                    <strong>{{ account.mailboxType === "custom" ? `@${account.emailSuffix}` : account.email }}</strong>
                    <el-tag v-if="account._treeRole === 'organizer' && account._treeChildCount > 0" size="small" :type="resolveRowFamilySeatTag(account).type" effect="plain" disable-transitions>{{ account._treeCollapsed ? tt("已收起 {n} 子号", "{n} hidden", { n: account._treeChildCount }) : resolveRowFamilySeatTag(account).label }}</el-tag>
                    <el-tag v-else-if="resolveRowFamilySeatTag(account)" size="small" :type="resolveRowFamilySeatTag(account).type" effect="plain" disable-transitions>{{ resolveRowFamilySeatTag(account).label }}</el-tag>
                    <el-tag v-if="account._treeStandaloneHint && !resolveRowFamilySeatTag(account)" size="small" type="info" effect="plain" disable-transitions>{{ account._treeStandaloneHint }}</el-tag>
                    <el-tag v-if="isRowDisabled(account)" size="small" type="info" effect="plain" disable-transitions>{{ t("common.disabled", {}, "已停用") }}</el-tag>
                  </div>
                  <small>{{ account.name ? tt(`备注：${account.name}`, `Note: ${account.name}`) : t("accountsSec.common.noNote", {}, "未填写备注") }}</small>
                </div>
              </div>
              <div class="list-status-cell list-status-cell--end" :title="rowStatusTooltip(account)">
                <div class="list-badge-group">
                  <SyncStatus v-if="!isRowLocked(account)" :item="account" />
                  <span v-if="shouldShowHealthBucketPill(account)" class="list-status-pill" :class="`list-status-pill--${isRowLocked(account) ? 'locked' : (account.healthBucket || 'default')}`">{{ resolveHealthBucketText(account) }}</span>
                  <el-tag v-if="!isRowLocked(account) && !isRowDisabled(account) && account.capabilityFocus" :type="account.capabilityFocus.tagType" size="small" effect="plain">
                    {{ formatCapabilityFocusChip(account) }}
                  </el-tag>
                  <el-tag v-if="resolveRowKeepaliveLabel(account)" type="success" size="small" effect="plain" disable-transitions>
                    {{ resolveRowKeepaliveLabel(account) }}
                  </el-tag>
                  <el-tag v-if="isAutoCreateManuallyPaused(account)" type="info" size="small" effect="plain" disable-transitions>
                    {{ t("common.manualPaused", {}, "手动暂停中") }}
                  </el-tag>
                </div>
              </div>
            </header>
            <dl class="mobile-kv-list">
              <div>
                <dt>{{ t("accountsSec.list.colAliases", {}, "隐私邮箱") }}</dt>
                <dd>
                  {{ formatNum(account.aliasCount) }}
                  <span v-if="isAliasCountFull(account)" class="accounts-alias-badge accounts-alias-badge--full">{{ tt("已满", "Full") }}</span>
                  <span v-else-if="account.mailboxType !== 'custom' && Number(account.aliasCount || 0) === 0" class="accounts-alias-badge accounts-alias-badge--fresh">{{ tt("新号", "New") }}</span>
                  <small v-if="account.disabledAliasCount > 0" class="accounts-alias-disabled-note">
                    {{ tt("（+{n} 停用）", " (+{n} off)", { n: formatNum(account.disabledAliasCount) }) }}
                  </small>
                </dd>
              </div>
              <div>
                <dt>{{ t("accountsSec.list.colLastSync", {}, "最近同步") }}</dt>
                <dd>{{ formatTime(account.lastSyncedAt || account.hmeDirectorySyncedAt, { seconds: true }) }}</dd>
              </div>
            </dl>
            <footer class="mobile-record__actions">
              <el-button plain :data-account-expand-btn="account.id" @click="toggleInlineExpand(account, $event)">{{ expandedAccountId === account.id ? tt("收起预览", "Hide Preview") : tt("原地预览", "Inline Preview") }}</el-button>
              <el-button
                v-if="resolveRowFamilyQuickAction(account)"
                :type="resolveRowFamilyQuickAction(account).type"
                plain
                :data-account-family-quick="account.id"
                @click="openFamilyQuickDialog(account, resolveRowFamilyQuickAction(account).mode)"
              >
                {{ resolveRowFamilyQuickAction(account).mobileLabel || resolveRowFamilyQuickAction(account).label }}
              </el-button>
              <el-button v-if="!isRowLocked(account) && !isRowDisabled(account) && account.mailboxType !== 'custom' && account.capabilityFocus" :type="capabilityActionTarget(account).buttonType" plain @click="openCapabilityTarget(account)">{{ capabilityActionTarget(account).label }}</el-button>
              <el-button v-if="!isRowLocked(account) && !isRowDisabled(account) && account.mailboxType !== 'custom' && (account.healthBucket === 'auth_invalid' || account.healthBucket === 'expiring')" type="warning" plain @click="openAccountRepair(account.id)">{{ t("accountsSec.list.repairBtn", {}, "修复连接") }}</el-button>
              <el-button :icon="Setting" @click="openAccount(account.id, $event)">{{ t("accountsSec.list.manageAccountBtn", {}, "管理账号") }}</el-button>
            </footer>
            <Transition name="lg-inline-expand"><AccountInlineExpandCard v-if="expandedAccountId === account.id" :account="account" mode="mobile" :keepalive-label="resolveRowKeepaliveLabel(account)" :keepalive-next-text="resolveRowKeepaliveNextText(account)" :readiness="expandedReadiness" :readiness-loading="expandedReadinessLoading" :readiness-error="expandedReadinessError" :can-prev="false" :can-next="false" @close="closeInlineExpand" @open-detail="openAccount" @open-repair="openAccountRepair" @open-doctor="openAccountDeviceDoctor" @open-family-quick="handleInlineFamilyQuick" /></Transition>
          </article>
        </div>

        <ListPagination :page="currentPage" :page-size="pageSize" :total="paginationTotal" :loading="loading" :allow-all="false" :aria-label="t('accountsSec.list.paginationAria', {}, '账号列表分页')" @change="handlePageChange" @size-change="handlePageSizeChange" />
      </template>
      </div>
    </Transition>

    <AccountBatchCreateDialog
      v-model="batchCreateVisible"
      :default-role="batchCreateDefaultRole"
      @completed="handleBatchMutationCompleted"
    />

    <AccountBatchDeleteDialog
      v-model="batchDeleteVisible"
      :account-ids="batchDeleteAccountIds"
      @completed="handleBatchMutationCompleted"
    />

    <AccountFamilyQuickDialog
      v-model="familyQuickVisible"
      :mode="familyQuickMode"
      :account="familyQuickAccount"
      :batch-accounts="familyQuickBatchAccounts"
      :known-accounts="accounts"
      @completed="handleBatchMutationCompleted"
    />
  </section>
</template>

<script setup>
import { Delete, Operation, Plus, Refresh, Search, Setting, Upload } from "@element-plus/icons-vue";
import { ElMessage } from "element-plus";
import { computed, onActivated, onBeforeUnmount, onDeactivated, onMounted, ref, shallowRef, watch } from "vue";
import { useRoute, useRouter } from "vue-router";

import { getAccountPage, getAllAccounts } from "../api/admin.js";
import { invalidateApiCache, onSwrRevalidate } from "../api/client.js";
import { getAccountHealthSummary } from "../api/admin/accountHealth.js";
import AccountBatchCreateDialog from "../components/accounts/AccountBatchCreateDialog.vue";
import AccountBatchDeleteDialog from "../components/accounts/AccountBatchDeleteDialog.vue";
import AccountCapabilityFilterBanner from "../components/accounts/AccountCapabilityFilterBanner.vue";
import AccountFamilyQuickDialog from "../components/accounts/AccountFamilyQuickDialog.vue";
import AccountInlineExpandCard from "../components/accounts/AccountInlineExpandCard.vue";
import AccountPoolHealthBar from "../components/accounts/AccountPoolHealthBar.vue";
import AccountRoiPanel from "../components/accounts/AccountRoiPanel.vue";
import FamilyTreeModeBar from "../components/common/FamilyTreeModeBar.vue";
import { useAccountInlineExpand } from "../composables/accounts/useAccountInlineExpand.js";
import { useAccountSelection } from "../composables/accounts/useAccountSelection.js";
import { useAccountFamilyTreeState } from "../composables/useAccountFamilyTreeState.js";
import GlassSkeleton from "../components/common/GlassSkeleton.vue";
import { useAuth } from "../stores/auth.js";
import { beginAccountSharedTransition } from "../stores/sharedTransition.js";
import EmptyState from "../components/EmptyState.vue";
import ListPagination from "../components/ListPagination.vue";
import RequestAlert from "../components/RequestAlert.vue";
import SectionHeader from "../components/SectionHeader.vue";
import SortableColumnHeader from "../components/SortableColumnHeader.vue";
import SyncStatus from "../components/SyncStatus.vue";
import VirtualDataTable from "../components/VirtualDataTable.vue";
import { useLiquidSegmented } from "../composables/useLiquidMotion.js";
import { useI18n } from "../i18n/index.js";
import { openBatchCenter } from "../stores/batchCenter.js";
import {
  QUICK_FILTER_PRESETS,
  isAliasCountFull,
  normalizeAliasBucket,
  normalizeFamilyStatusFilter,
  resolveAccountFamilyStatus,
  resolveActiveQuickPreset,
  resolveFamilySeats,
} from "../utils/accountFamilyQuickFilter.js";
import * as healthPoolMod from "../utils/accountPoolHealth.js";
import { normalizeRoiDispositionFilter } from "../utils/accountRoi.js";
import { createLatestRequestGate } from "../utils/asyncState.js";
import * as capNav from "../utils/capabilityNavigation.js";
import { successMessage } from "../utils/feedback.js";
import { formatNumber as formatNum, formatTime } from "../utils/format.js";
import * as keepaliveScheduleMod from "../utils/keepaliveScheduleFormat.js";
import { createKeepaliveDueTracker } from "../utils/accountKeepaliveRefresh.js";
import { createLiveRefresh } from "../utils/liveRefresh.js";
import { emitApprovalChanged, useApprovalViewAutoRefresh } from "../composables/useApprovalRealtimeSync.js";
import { ALL_PAGE_SIZE, DEFAULT_PAGE_SIZE, MAX_PAGE_SIZE, normalizePageSize } from "../utils/pagination.js";

defineOptions({ name: "AccountsView" });

const { locale, t, tt } = useI18n();
const currentLocale = () => locale.value;

const route = useRoute();
const router = useRouter();
const auth = useAuth();
const canBatchCreate = computed(() => auth.canGlobal("manage_account"));
const canBatchDelete = computed(() => auth.canAnyAccount("manage_account"));
const canBatchFamilyJoin = computed(() => auth.canAnyAccount("manage_account"));

const BATCH_INVALIDATE_PATHS = [
  "/accounts",
  "/accounts/health-summary",
  "/accounts/roi",
  "/aliases",
  "/pool",
  "/family/overview",
  "/dashboard/summary",
];

const batchCreateVisible = ref(false);
const batchCreateDefaultRole = ref("primary");
const batchDeleteVisible = ref(false);
const batchDeleteAccountIds = ref([]);
const familyQuickVisible = ref(false);
const familyQuickMode = ref("invite");
const familyQuickAccount = ref(null);
const familyQuickBatchAccounts = ref([]);
const quickFilterPresets = QUICK_FILTER_PRESETS;
const tabTrackRef = ref(null);
function hasExplicitRoiDisposition(raw) {
  return normalizeRoiDispositionFilter(raw, "all") !== "all";
}
const resolveTab = (queryTab, queryDisposition = route.query?.disposition ?? route.query?.roi ?? route.query?.tier) => {
  if (queryTab === "roi") return "roi";
  if (queryTab === "list") return "list";
  return hasExplicitRoiDisposition(queryDisposition) ? "roi" : "list";
};
const activeTab = ref(resolveTab(route.query?.tab));
const { thumbStyle } = useLiquidSegmented(tabTrackRef, activeTab);
const pageSize = ref(DEFAULT_PAGE_SIZE);
const isMobileViewport = ref(typeof window !== "undefined" && typeof window.matchMedia === "function" ? window.matchMedia('(max-width: 960px)').matches : false);
const isCompactDesktop = ref(typeof window !== "undefined" && typeof window.matchMedia === "function" ? window.matchMedia("(max-width: 1180px)").matches : false);
let viewportMediaQuery = null;
let compactDesktopMediaQuery = null;
function handleViewportChange(event) { isMobileViewport.value = Boolean(event?.matches); }
function handleCompactDesktopChange(event) { isCompactDesktop.value = Boolean(event?.matches); }
function resolveAccountPageSize(value) {
  const normalized = normalizePageSize(value, DEFAULT_PAGE_SIZE);
  return normalized > 0 ? Math.min(normalized, MAX_PAGE_SIZE) : DEFAULT_PAGE_SIZE;
}
const localizedAccountColumns = computed(() => {
  void currentLocale();
  return [
    { key: "selection", title: "", width: 44, minWidth: 44, align: "center", fixed: "left" },
    { key: "account", title: t("accountsSec.list.colAccount", {}, "账号"), sortableKey: "email", width: 320, minWidth: 248, flexGrow: 5 },
    { key: "status", title: t("accountsSec.list.colStatus", {}, "状态"), sortableKey: "health_bucket", width: 148, minWidth: 120, flexGrow: 1 },
    { key: "aliasCount", title: t("accountsSec.list.colAliases", {}, "隐私邮箱"), sortableKey: "alias_count", width: 92, minWidth: 84, align: "center" },
    { key: "lastSyncedAt", title: t("accountsSec.list.colLastSync", {}, "最近同步"), sortableKey: "updated_at", width: 102, minWidth: 92 },
    { key: "actions", title: t("accountsSec.list.colActions", {}, "操作"), width: 212, minWidth: 204, align: "right", fixed: "right" },
  ];
});

function resolveRowFamilySeatTag(row) {
  if (!row || row.mailboxType === "custom") return null;
  const status = resolveAccountFamilyStatus(row);
  if (status === "organizer") {
    const seats = resolveFamilySeats(row);
    return seats.isFull
      ? { type: "warning", label: tt("家庭 6/6 已满", "Family 6/6 Full"), title: tt("家庭组已满员，点「家庭6/6」可移出成员腾位", "Family full; manage members to free seats") }
      : { type: "success", label: tt("家庭 {cur}/6 · 余{rem}位", "Family {cur}/6 · {rem} left", { cur: seats.current, rem: seats.remaining }), title: "" };
  }
  if (status === "member") {
    if (row._treeDepth === 1) return null;
    return {
      type: "info",
      label: tt("已入组", "In Family"),
      title: row.familyOrganizerEmail ? tt("所属组织者：{email}", "Organizer: {email}", { email: row.familyOrganizerEmail }) : "",
    };
  }
  return { type: "info", label: tt("未入组", "No Family"), title: "" };
}

function resolveRowFamilyQuickAction(row) {
  if (!row || isRowLocked(row) || isRowDisabled(row) || row.mailboxType === "custom") return null;
  const status = resolveAccountFamilyStatus(row);
  if (status === "organizer") {
    const seats = resolveFamilySeats(row);
    return seats.isFull
      ? { mode: "invite", type: "warning", label: tt("家庭6/6", "Family 6/6"), mobileLabel: tt("家庭管理 (6/6)", "Family (6/6)") }
      : { mode: "invite", type: "success", label: tt("拉人(余{n})", "Invite ({n})", { n: seats.remaining }), mobileLabel: tt("原地拉人 (余{n}位)", "Invite ({n} left)", { n: seats.remaining }) };
  }
  if (status === "member") {
    return { mode: "member", type: "info", label: tt("家庭", "Family"), mobileLabel: tt("家庭管理 / 换组", "Family / Leave") };
  }
  return { mode: "join", type: "primary", label: tt("入组", "Join"), mobileLabel: row.accountRole === "member" ? tt("原地入组", "Join Family") : tt("原地入组 / 建组", "Join / Create") };
}

function formatRowIdentity(row) {
  if (!row) return "";
  return row.mailboxType === "custom" ? `@${row.emailSuffix || ""}` : String(row.email || `#${row.id || ""}`);
}

function isRowLocked(row) {
  if (!row) return false;
  const riskState = String(row.riskState ?? row.risk_state ?? "").trim().toLowerCase();
  const bucket = String(row.healthBucket ?? row.health_bucket ?? "").trim().toLowerCase();
  return Boolean(row.accountLocked || row.account_locked || riskState === "frozen_locked" || bucket === "locked");
}

function isRowDisabled(row) {
  return Boolean(row && (row.enabled === false || row.enabled === 0));
}

function shouldShowHealthBucketPill(row) {
  if (isRowLocked(row)) return true;
  if (isRowDisabled(row)) return false;
  const bucket = String(row?.healthBucket || "").trim();
  if (!bucket || bucket === "healthy" || bucket === "disabled") return false;
  return true;
}

function resolveHealthBucketText(row) {
  void currentLocale();
  if (isRowLocked(row)) return healthPoolMod.accountHealthBucketLabel("locked");
  return healthPoolMod.accountHealthBucketLabel(row?.healthBucket);
}

function formatCapabilityFocusChip(row) {
  void currentLocale();
  const focus = row?.capabilityFocus;
  if (!focus) return "";
  const cap = focus.capability;
  let capLabel = capNav.CAPABILITY_META?.[cap]?.label ? capNav.CAPABILITY_META[cap].label : String(focus.label || "");
  capLabel = capLabel.replace(/热备/g, "网页会话");
  const stateLabel = focus.status
    ? capNav.capabilityStatusLabel(focus.status)
    : String(focus.statusLabel || "");
  return stateLabel ? `${capLabel} · ${stateLabel}` : capLabel;
}

function resolveRowKeepaliveMeta(row) {
  if (!row || isRowLocked(row) || isRowDisabled(row) || row.mailboxType === "custom") {
    return { enabled: false, isHealthyActive: false, lastAt: "", nextAt: "" };
  }
  return keepaliveScheduleMod.extractKeepaliveScheduleMeta(row);
}

function resolveRowKeepaliveNextText(row) {
  void currentLocale();
  if (isRowLocked(row) || isRowDisabled(row)) return "";
  const meta = resolveRowKeepaliveMeta(row);
  if (!meta?.enabled && !meta?.lastAt && !meta?.nextAt) return "";
  return keepaliveScheduleMod.resolveDisplayNextKeepalive(meta);
}

const hasKeepaliveBadge = (meta) => Boolean(meta?.enabled || meta?.lastAt);
function resolveRowKeepaliveLabel(row) {
  void currentLocale();
  if (isRowLocked(row) || isRowDisabled(row)) return "";
  const meta = resolveRowKeepaliveMeta(row);
  if (!hasKeepaliveBadge(meta)) return "";
  if (meta.lastAt) {
    const formatted = formatTime(meta.lastAt);
    if (formatted && formatted !== "-") return tt("自动保活 · 上次续期 {time}", "Auto-keepalive · Renewed {time}", { time: formatted });
  }
  return tt("网页会话自动保活中", "Web session auto-keepalive");
}

function isMemberRoleBadge(row) {
  const status = String(row?.familyMembershipStatus || "").trim().toLowerCase();
  if (status === "organizer") return false;
  if (status === "member") return true;
  return row?.accountRole === "member";
}

function isAutoCreateManuallyPaused(row) {
  if (!row || row.mailboxType === "custom" || isRowLocked(row) || isRowDisabled(row)) return false;
  return Boolean(row.autoCreatePaused || row.auto_create_paused || row.autoCreateAliasesEnabled === false || row.auto_create_enabled === false);
}

function rowStatusTooltip(row) {
  if (isRowLocked(row)) {
    const code = String(row?.riskReasonCode || row?.risk_reason_code || "").trim();
    const detail = String(row?.riskReasonDetail || row?.risk_reason_detail || "").trim();
    const base = tt(
      "Apple 账号已封禁或永久锁定，后台通道会话已失效，无需尝试恢复连接",
      "Apple account permanently locked or banned; all background channel sessions invalidated",
    );
    return [code, detail || base].filter(Boolean).join(" · ");
  }
  if (isRowDisabled(row)) {
    return tt("账号已停用，已暂停保活与异常检测", "Account disabled; keepalive and alerts paused");
  }
  const notes = [];
  if (row?.capabilityFocus?.lastErrorMessage) notes.push(row.capabilityFocus.lastErrorMessage);
  if (row?.credentialExpiresAt) notes.push(tt("凭据到期：{t}", "Credential expires: {t}", { t: formatTime(row.credentialExpiresAt) }));
  const nextText = resolveRowKeepaliveNextText(row);
  if (nextText) notes.push(tt("下次保活计划：{t}", "Next keepalive: {t}", { t: nextText }));
  return notes.length ? notes.join(" · ") : undefined;
}

const VALID_HEALTH_FILTERS = new Set(["all", "healthy", "expiring", "throttled", "auth_invalid", "locked", "disabled"]);
function resolveHealthFilter(raw) {
  const clean = String(raw ?? "").trim();
  if (clean === "rate_limited") return "throttled";
  return VALID_HEALTH_FILTERS.has(clean) ? clean : "all";
}
const resolveCapKey = capNav.normalizeCapabilityKey;
const resolveCapState = capNav.normalizeCapabilityStateFilter;

const accounts = shallowRef([]), sortBy = ref(""), sortOrder = ref(""), currentPage = ref(1), total = ref(0);
const queryDraft = ref(String(route.query?.q || "").trim()), appliedQuery = ref(String(route.query?.q || "").trim()), roleFilter = ref("all");
const aliasBucketFilter = ref(normalizeAliasBucket(route.query?.alias_bucket));
const familyStatusFilter = ref(normalizeFamilyStatusFilter(route.query?.family_status));
const healthFilter = ref(resolveHealthFilter(route.query?.health)), capabilityFilter = ref(resolveCapKey(route.query?.capability)), capabilityStateFilter = ref(resolveCapState(route.query?.capability_state, "all"));
const activeQuickPreset = computed(() => resolveActiveQuickPreset({ aliasBucket: aliasBucketFilter.value, familyStatus: familyStatusFilter.value }));
const isHidingFull740 = computed(() => aliasBucketFilter.value === "under_740" || aliasBucketFilter.value === "zero");
const healthSummary = shallowRef(null);
const localizedHealthSummary = computed(() => {
  void currentLocale();
  if (!healthSummary.value) return null;
  return healthPoolMod.normalizeAccountHealthSummary(healthSummary.value);
});
const treeState = useAccountFamilyTreeState({ rawItems: accounts, currentPage, pageSize, searchQuery: appliedQuery });
const { viewMode, isTreeMode, pagedTree, collapsibleGroupKeys, allCollapsed: allTreeCollapsed, toggleGroup: toggleTreeGroup, toggleAll: toggleAllTreeGroups, formatRegionBadge } = treeState;
const displayedAccounts = computed(() => (pagedTree.value ? pagedTree.value.visibleRows : accounts.value));
const paginationTotal = computed(() => (pagedTree.value ? pagedTree.value.totalGroups : total.value));
const { expandedAccountId, expandedAccountIndex, expandedAccount, expandedReadiness, expandedReadinessLoading, expandedReadinessError, expandOriginStyle, toggleInlineExpand, closeInlineExpand, navigateInlineExpand, invalidateReadinessCache } = useAccountInlineExpand(displayedAccounts);
const hasDenseBadgeRow = computed(() => displayedAccounts.value.some((row) => {
  if (isRowLocked(row) || isRowDisabled(row)) return false;
  const extraBadges = Number(shouldShowHealthBucketPill(row)) +
    Number(Boolean(row?.capabilityFocus)) + Number(isAutoCreateManuallyPaused(row));
  return extraBadges === 1 ? hasKeepaliveBadge(resolveRowKeepaliveMeta(row)) : extraBadges >= 2;
}));
const accountRowHeight = computed(() => {
  if (!hasDenseBadgeRow.value) return isCompactDesktop.value ? 72 : 58;
  return isCompactDesktop.value ? 86 : 72;
});
const singleFocusedAccount = computed(() => capabilityFilter.value && displayedAccounts.value.length === 1 && displayedAccounts.value[0]?.mailboxType !== "custom" ? displayedAccounts.value[0] : null);
const hasAccountFilter = computed(() => Boolean(appliedQuery.value || roleFilter.value !== "all" || healthFilter.value !== "all" || capabilityFilter.value || aliasBucketFilter.value !== "all" || familyStatusFilter.value !== "all"));
const loading = ref(activeTab.value === "list");
const hasLoadedOnce = ref(false);
const loadError = ref(null);
const selectionBusy = computed(() => loading.value || batchCreateVisible.value || batchDeleteVisible.value || familyQuickVisible.value);
const accountSelection = useAccountSelection({
  visibleRows: displayedAccounts,
  allLoadedRows: accounts,
  tree: treeState.tree,
  isDisabled: () => selectionBusy.value,
  filterResetDeps: () => [
    appliedQuery.value,
    roleFilter.value,
    aliasBucketFilter.value,
    familyStatusFilter.value,
    healthFilter.value,
    capabilityFilter.value,
    capabilityStateFilter.value,
  ],
});
const accountSelectionContainer = accountSelection.selectionContainer;
const {
  selectedIds,
  selectedRecords,
  selectedCount,
  selectedPrimaryCount,
  selectedMemberCount,
  hiddenSelectedCount,
  isAllVisibleSelected,
  isIndeterminate,
  attachedMemberCandidatesCount,
  isSelected,
  toggleRow,
  toggleAllVisible,
  selectOnlyRole,
  selectAttachedMembersOfSelected,
  clearSelection,
  pruneMissingIds,
  syncRecords,
} = accountSelection;
const loadGate = createLatestRequestGate();
const keepaliveDueTracker = createKeepaliveDueTracker();
let listAbortController = null;
let lastAccountsSig = "";
let viewActive = true;

function applyAccountSearch() {
  const next = queryDraft.value.trim();
  if (next === appliedQuery.value && accounts.value.length > 0) return;
  appliedQuery.value = next;
  syncHealthQuery();
  currentPage.value = 1;
  accounts.value = [];
  total.value = 0;
  void loadAccounts();
}

function syncHealthQuery() {
  const currentQueryHealth = resolveHealthFilter(route.query?.health);
  const currentQuerySearch = String(route.query?.q || "").trim();
  const currentQueryCap = resolveCapKey(route.query?.capability);
  const currentQueryCapState = resolveCapState(route.query?.capability_state, "all");
  const currentQueryAliasBucket = normalizeAliasBucket(route.query?.alias_bucket);
  const currentQueryFamilyStatus = normalizeFamilyStatusFilter(route.query?.family_status);
  if (
    currentQueryHealth === healthFilter.value &&
    currentQuerySearch === appliedQuery.value &&
    currentQueryCap === capabilityFilter.value &&
    currentQueryAliasBucket === aliasBucketFilter.value &&
    currentQueryFamilyStatus === familyStatusFilter.value &&
    (!capabilityFilter.value || currentQueryCapState === capabilityStateFilter.value)
  ) {
    return;
  }
  const query = { ...route.query };
  if (healthFilter.value === "all") delete query.health;
  else query.health = healthFilter.value;
  if (!appliedQuery.value) delete query.q;
  else query.q = appliedQuery.value;
  if (aliasBucketFilter.value === "all") delete query.alias_bucket;
  else query.alias_bucket = aliasBucketFilter.value;
  if (familyStatusFilter.value === "all") delete query.family_status;
  else query.family_status = familyStatusFilter.value;
  if (!capabilityFilter.value) {
    delete query.capability;
    delete query.capability_state;
  } else {
    query.capability = capabilityFilter.value;
    query.capability_state = capabilityStateFilter.value;
  }
  void router.replace({ name: "accounts", query });
}

function applyQuickPreset(preset) {
  if (!preset) return;
  aliasBucketFilter.value = normalizeAliasBucket(preset.aliasBucket);
  familyStatusFilter.value = normalizeFamilyStatusFilter(preset.familyStatus);
  applyRoleFilter();
}

function toggleHideFull740() {
  aliasBucketFilter.value = isHidingFull740.value ? "all" : "under_740";
  applyRoleFilter();
}

function handleCapabilityStateChange(nextState) {
  capabilityStateFilter.value = resolveCapState(nextState, "all");
  applyRoleFilter();
}
function clearCapabilityFilter() {
  capabilityFilter.value = "";
  capabilityStateFilter.value = "all";
  applyRoleFilter();
}
function applyRoleFilter() {
  syncHealthQuery();
  currentPage.value = 1;
  accounts.value = [];
  total.value = 0;
  void loadAccounts();
}
function clearAccountSearch() {
  queryDraft.value = "";
  appliedQuery.value = "";
  roleFilter.value = "all";
  aliasBucketFilter.value = "all";
  familyStatusFilter.value = "all";
  healthFilter.value = "all";
  capabilityFilter.value = "";
  capabilityStateFilter.value = "all";
  syncHealthQuery();
  currentPage.value = 1;
  accounts.value = [];
  total.value = 0;
  void loadAccounts();
}
function buildLoadKey() {
  return `${viewMode.value}\u0000${appliedQuery.value}\u0000${roleFilter.value}\u0000${aliasBucketFilter.value}\u0000${familyStatusFilter.value}\u0000${isTreeMode.value ? 1 : currentPage.value}\u0000${isTreeMode.value ? 0 : pageSize.value}\u0000${healthFilter.value}\u0000${capabilityFilter.value}\u0000${capabilityStateFilter.value}\u0000${sortBy.value}\u0000${sortOrder.value}`;
}

let healthRequest = null;
let healthRequestSeq = 0;
function readHealthSummary(refresh, bypassCache) {
  if (!refresh && !bypassCache && healthRequest) return healthRequest.promise;
  if (!refresh && !bypassCache && healthSummary.value) return Promise.resolve(healthSummary.value);
  if (healthRequest && (refresh || bypassCache)) {
    healthRequest.controller.abort();
    healthRequest = null;
  }
  const seq = ++healthRequestSeq;
  const controller = new AbortController();
  const promise = getAccountHealthSummary({ signal: controller.signal, bypassCache })
    .then((data) => {
      if (viewActive && seq === healthRequestSeq && data) {
        healthSummary.value = data;
      }
      return data;
    })
    .finally(() => {
      if (healthRequest?.controller === controller) healthRequest = null;
    });
  healthRequest = { controller, promise };
  return promise;
}

async function loadAccounts({ silent = false, bypassCache = false, refreshHealth = false } = {}) {
  if (!viewActive) return;
  const page = Math.max(1, Number(currentPage.value) || 1);
  const selectedPageSize = resolveAccountPageSize(pageSize.value);
  if (selectedPageSize !== pageSize.value) pageSize.value = selectedPageSize;
  const treeMode = isTreeMode.value;
  const query = appliedQuery.value, selectedRole = roleFilter.value, selectedHealth = healthFilter.value;
  const selectedAliasBucket = aliasBucketFilter.value, selectedFamilyStatus = familyStatusFilter.value;
  const selectedCap = capabilityFilter.value, selectedCapState = selectedCap ? capabilityStateFilter.value : "";
  const sort = sortBy.value, order = sortOrder.value;
  const requestKey = `${viewMode.value}\u0000${query}\u0000${selectedRole}\u0000${selectedAliasBucket}\u0000${selectedFamilyStatus}\u0000${treeMode ? 1 : page}\u0000${treeMode ? 0 : selectedPageSize}\u0000${selectedHealth}\u0000${selectedCap}\u0000${capabilityStateFilter.value}\u0000${sort}\u0000${order}`;
  const ticket = loadGate.begin(requestKey);
  listAbortController?.abort();
  const abortController = new AbortController();
  listAbortController = abortController;
  if (!silent) { loading.value = true; loadError.value = null; }
  try {
    const listParams = { query, accountRole: selectedRole, aliasBucket: selectedAliasBucket, familyStatus: selectedFamilyStatus, healthBucket: selectedHealth, capability: selectedCap, capabilityState: selectedCapState, sort, order, signal: abortController.signal, bypassCache };
    const [listRes] = await Promise.allSettled([
      (treeMode || selectedPageSize === ALL_PAGE_SIZE)
        ? getAllAccounts(listParams).then((items) => ({ items }))
        : getAccountPage({ limit: selectedPageSize, offset: (page - 1) * selectedPageSize, ...listParams }),
      readHealthSummary(refreshHealth, refreshHealth && bypassCache),
    ]);
    if (!viewActive || abortController.signal.aborted || !loadGate.isCurrent(ticket, buildLoadKey())) return true;
    if (listRes.status === "rejected") {
      throw listRes.reason;
    }
    const result = listRes.value;
    const nextTotal = Math.max(0, Number(result?.total) || 0);
    const nextItems = Array.isArray(result?.items) ? result.items : [];
    const allItems = treeMode || selectedPageSize === ALL_PAGE_SIZE;
    const resolvedTotal = allItems ? nextItems.length : nextTotal;
    const lastPage = allItems ? 1 : Math.max(1, Math.ceil(resolvedTotal / selectedPageSize));
    if (!allItems && page > lastPage) { currentPage.value = lastPage; accounts.value = []; total.value = resolvedTotal; void loadAccounts(); return true; }
    // 静默刷新且数据未变化时不替换 accounts，避免树视图整棵重建与全表重渲染
    let nextSig = "";
    if (silent) {
      try { nextSig = JSON.stringify(nextItems); } catch { nextSig = ""; }
    }
    if (!(silent && nextSig && nextSig === lastAccountsSig)) accounts.value = nextItems;
    lastAccountsSig = silent ? nextSig : "";
    if (treeMode && pagedTree.value && currentPage.value > pagedTree.value.totalPages) currentPage.value = pagedTree.value.totalPages;
    syncRecords(nextItems);
    if (allItems && !hasAccountFilter.value) {
      pruneMissingIds(new Set(nextItems.map((row) => row?.id)));
    }
    keepaliveDueTracker.syncRows(nextItems, resolveRowKeepaliveMeta);
    total.value = resolvedTotal;
    hasLoadedOnce.value = true;
    loadError.value = null;
    if (!silent && liveRefresh.isRunning()) { liveRefresh.stop(); liveRefresh.start({ immediate: false }); }
    return true;
  } catch (error) {
    if (error?.name === "AbortError" || abortController.signal.aborted) return true;
    if (viewActive && loadGate.isCurrent(ticket, buildLoadKey()) && !silent) { loadError.value = error; hasLoadedOnce.value = true; }
    if (silent) return false;
  } finally {
    if (listAbortController === abortController && loadGate.isCurrent(ticket, buildLoadKey())) { loading.value = false; hasLoadedOnce.value = true; }
    if (listAbortController === abortController) listAbortController = null;
  }
}

function handleViewModeChange(next) {
  if (next === viewMode.value) return;
  viewMode.value = next;
  currentPage.value = 1;
  accounts.value = [];
  total.value = 0;
  loadError.value = null;
  loadGate.invalidate();
  void loadAccounts();
}
function handlePageChange(page) {
  if (pageSize.value === ALL_PAGE_SIZE) return;
  const nextPage = Math.max(1, Number(page) || 1);
  if (nextPage === currentPage.value) return;
  currentPage.value = nextPage;
  if (isTreeMode.value) return;
  accounts.value = []; loadError.value = null; void loadAccounts();
}
function handlePageSizeChange(value) {
  const nextPageSize = resolveAccountPageSize(value);
  if (nextPageSize === pageSize.value) return;
  pageSize.value = nextPageSize; currentPage.value = 1;
  if (isTreeMode.value) return;
  accounts.value = []; total.value = 0; loadError.value = null; loadGate.invalidate(); void loadAccounts();
}
function handleSortChange({ sort = "", order = "" } = {}) {
  sortBy.value = sort;
  sortOrder.value = order;
  currentPage.value = 1;
  loadError.value = null;
  void loadAccounts();
}

let liveRefreshTick = 0;
const liveRefresh = createLiveRefresh(() => {
  liveRefreshTick += 1;
  const shouldRefreshHealth = !healthSummary.value || liveRefreshTick % 3 === 0;
  return loadAccounts({ silent: true, bypassCache: true, refreshHealth: shouldRefreshHealth });
}, {
  getIntervalMs: () => keepaliveDueTracker.computeIntervalMs(accounts.value),
});
useApprovalViewAutoRefresh(() => {
  if (viewActive && activeTab.value === "list" && !batchCreateVisible.value && !batchDeleteVisible.value && !familyQuickVisible.value) {
    if (expandedAccountId.value != null) invalidateReadinessCache(expandedAccountId.value);
    return loadAccounts({ silent: true, bypassCache: true, refreshHealth: true });
  }
}, { ignoreSources: ["accounts"] });
let stopSwrRevalidate = null;
function handleSwrRevalidate(payload) {
  if (!viewActive || activeTab.value !== "list" || batchCreateVisible.value || batchDeleteVisible.value || familyQuickVisible.value) return;
  if (/\/(?:accounts|family)(?:\/|\?|$)/i.test(String(payload?.path || ""))) {
    void loadAccounts({ silent: true, bypassCache: false, refreshHealth: false });
    if (expandedAccountId.value != null) invalidateReadinessCache(expandedAccountId.value);
  }
}

function openFamilyQuickDialog(row, mode = "invite") {
  if (!row || row.mailboxType === "custom") return;
  familyQuickAccount.value = row;
  familyQuickBatchAccounts.value = [];
  familyQuickMode.value = mode;
  familyQuickVisible.value = true;
}

function handleInlineFamilyQuick({ account, mode } = {}) {
  if (!account) return;
  openFamilyQuickDialog(account, mode || "invite");
}

function openBatchJoinFamilyDialog() {
  if (!canBatchFamilyJoin.value || selectedIds.value.length === 0) return;
  const rowsById = new Map();
  for (const row of accounts.value) {
    if (row?.id) rowsById.set(Number(row.id), row);
  }
  const targets = selectedIds.value
    .map((id) => rowsById.get(Number(id)) || selectedRecords.value.get(Number(id)))
    .filter(Boolean);
  if (!targets.length) return;
  familyQuickAccount.value = null;
  familyQuickBatchAccounts.value = targets;
  familyQuickMode.value = "batch-join";
  familyQuickVisible.value = true;
}

function openBatchCreateDialog() {
  if (!canBatchCreate.value) return;
  batchCreateDefaultRole.value = roleFilter.value === "member" ? "member" : "primary";
  batchCreateVisible.value = true;
}

function openBatchDeleteDialog() {
  if (!canBatchDelete.value || selectedIds.value.length === 0) return;
  batchDeleteAccountIds.value = [...selectedIds.value];
  batchDeleteVisible.value = true;
}

function handleSelectOnlyRole(role) {
  const count = selectOnlyRole(role);
  if (count === 0) {
    ElMessage.info(t("accountsSec.selection.roleSelectEmpty", {}, "当前页没有对应角色的账号"));
  }
}

function handleSelectAttachedMembers() {
  const added = selectAttachedMembersOfSelected();
  if (added > 0) {
    successMessage(t("accountsSec.selection.attachedMembersAdded", { count: formatNum(added) }));
  } else {
    ElMessage.info(t("accountsSec.selection.attachedMembersNone", {}, "已选主号名下暂无未勾选的本地子号"));
  }
}

function handleBatchMutationCompleted() {
  clearSelection();
  closeInlineExpand();
  lastAccountsSig = "";
  for (const path of BATCH_INVALIDATE_PATHS) {
    invalidateApiCache({ path, reason: "account-batch-mutation" });
  }
  emitApprovalChanged({ source: "accounts" });
  if (viewActive && activeTab.value === "list") {
    void loadAccounts({ bypassCache: true, refreshHealth: true });
  }
}

function openNewAccount() { router.push({ name: "account-new" }); }
function openNewMemberAccount() { router.push({ name: "account-new", query: { role: "member" } }); }
function openAccount(id, event = null) {
  const row = displayedAccounts.value.find((item) => Number(item?.id) === Number(id)) || null;
  const label = row ? (row.mailboxType === "custom" ? `@${row.emailSuffix}` : row.email) : `#${id}`;
  beginAccountSharedTransition({ accountId: id, label, role: row?.accountRole || "", sourceEl: event?.currentTarget || null });
  router.push({ name: "account-detail", params: { id } });
}
function capabilityActionTarget(row) {
  void currentLocale();
  return capNav.resolveAccountCapabilityTarget(
    row.id,
    row.capabilityFocus?.capability || capabilityFilter.value,
    row.capabilityFocus?.bucket || capabilityStateFilter.value,
  );
}
function openCapabilityTarget(row) { router.push(capabilityActionTarget(row).to); }
function openAccountRepair(id) { router.push({ name: "account-detail", params: { id }, query: { action: "connect_all" } }); }
function openAccountDeviceDoctor(id) { router.push({ name: "devices", query: { account: String(id), action: "open_doctor" } }); }
function openAccountBatchCenter() { openBatchCenter({ kind: "account_doctor" }); }

function selectTab(next) {
  activeTab.value = next;
  const query = { ...route.query };
  if (next === "roi") {
    query.tab = "roi";
    accountSelection.drag.stop();
    liveRefresh.stop();
  } else {
    delete query.tab;
    delete query.disposition;
    delete query.roi;
    delete query.tier;
    if (!accounts.value.length && !loading.value) void loadAccounts();
    liveRefresh.start({ immediate: false });
  }
  void router.replace({ name: "accounts", query });
}

function syncAccountRoute({ activated = false } = {}) {
  if (!viewActive || (route.name && route.name !== "accounts")) return;
  const { health, q, capability, capability_state: state, tab, alias_bucket: aliasBucket, family_status: familyStatus } = route.query;
  const nextTab = resolveTab(tab);
  const tabChanged = activeTab.value !== nextTab;
  activeTab.value = nextTab;
  const nextHealth = resolveHealthFilter(health);
  const nextQ = String(q || "").trim();
  const nextCap = resolveCapKey(capability);
  const nextState = resolveCapState(state, "all");
  const nextAliasBucket = normalizeAliasBucket(aliasBucket);
  const nextFamilyStatus = normalizeFamilyStatusFilter(familyStatus);
  const clearRole = (health !== undefined || capability !== undefined) && !nextQ && roleFilter.value !== "all";
  const changed = nextHealth !== healthFilter.value || nextQ !== appliedQuery.value ||
    nextCap !== capabilityFilter.value || nextState !== capabilityStateFilter.value ||
    nextAliasBucket !== aliasBucketFilter.value || nextFamilyStatus !== familyStatusFilter.value || clearRole;
  if (changed) {
    if (nextQ !== appliedQuery.value) queryDraft.value = nextQ;
    appliedQuery.value = nextQ;
    healthFilter.value = nextHealth;
    capabilityFilter.value = nextCap;
    capabilityStateFilter.value = nextState;
    aliasBucketFilter.value = nextAliasBucket;
    familyStatusFilter.value = nextFamilyStatus;
    if (clearRole) roleFilter.value = "all";
    currentPage.value = 1;
    accounts.value = [];
    total.value = 0;
  }
  if (nextTab !== "list") {
    liveRefresh.stop();
    return;
  }
  if (activated || changed || tabChanged) {
    void loadAccounts({ silent: activated && !changed && hasLoadedOnce.value, bypassCache: false, refreshHealth: false });
    if (activated && expandedAccountId.value != null) invalidateReadinessCache(expandedAccountId.value);
    liveRefresh.start({ immediate: false });
  }
}

watch(() => route.query, () => syncAccountRoute());

onMounted(() => {
  stopSwrRevalidate = onSwrRevalidate(handleSwrRevalidate);
  if (typeof window !== "undefined" && typeof window.matchMedia === "function") {
    viewportMediaQuery = window.matchMedia('(max-width: 960px)');
    isMobileViewport.value = viewportMediaQuery.matches;
    viewportMediaQuery.addEventListener?.("change", handleViewportChange);
    compactDesktopMediaQuery = window.matchMedia("(max-width: 1180px)");
    isCompactDesktop.value = compactDesktopMediaQuery.matches;
    compactDesktopMediaQuery.addEventListener?.("change", handleCompactDesktopChange);
  }
  if (activeTab.value === "list") {
    void loadAccounts();
    liveRefresh.start({ immediate: false });
  }
});

onActivated(() => {
  if (viewActive) return;
  viewActive = true;
  syncAccountRoute({ activated: true });
});

function pauseAccounts() {
  viewActive = false;
  accountSelection.drag.stop();
  listAbortController?.abort();
  healthRequest?.controller.abort();
  healthRequest = null;
  liveRefresh.stop();
}
onDeactivated(pauseAccounts);
onBeforeUnmount(() => {
  pauseAccounts();
  stopSwrRevalidate?.();
  stopSwrRevalidate = null;
  viewportMediaQuery?.removeEventListener?.("change", handleViewportChange); viewportMediaQuery = null;
  compactDesktopMediaQuery?.removeEventListener?.("change", handleCompactDesktopChange); compactDesktopMediaQuery = null;
  loadGate.deactivate();
});
</script>

<style scoped>
:deep(.section-header__actions) {
  display: flex;
  flex-wrap: wrap;
  align-items: center;
  gap: 8px;
}
.tabular-nums { font-variant-numeric: tabular-nums lining-nums; }
.virtual-list-page { min-width: 0; max-width: 100%; }
.accounts-mode-bar { display: flex; align-items: center; justify-content: flex-start; }
.accounts-search-bar { display: flex; align-items: center; flex-wrap: wrap; gap: 10px; padding: 16px; border-radius: 16px; min-width: 0; max-width: 100%; }
.accounts-search-bar .el-input { flex: 1 1 220px; min-width: 0; max-width: 420px; }
.accounts-quick-filter-bar {
  display: flex;
  align-items: center;
  justify-content: space-between;
  flex-wrap: wrap;
  gap: 8px 12px;
  padding: 10px 14px;
  border-radius: 14px;
  min-width: 0;
  max-width: 100%;
}
.accounts-quick-presets {
  display: flex;
  align-items: center;
  flex-wrap: wrap;
  gap: 6px;
  min-width: 0;
}
.accounts-quick-selects {
  display: flex;
  align-items: center;
  flex-wrap: wrap;
  gap: 8px;
  min-width: 0;
}
.accounts-quick-select {
  width: 152px;
  max-width: 100%;
}
.accounts-quick-pill {
  display: inline-flex;
  align-items: center;
  gap: 4px;
  padding: 4px 11px;
  border-radius: 999px;
  border: 1px solid var(--border);
  background: transparent;
  color: var(--text-secondary);
  font-size: 12px;
  line-height: 1.45;
  cursor: pointer;
  white-space: nowrap;
  transition: border-color 140ms ease, color 140ms ease, background-color 140ms ease;
}
.accounts-quick-pill:hover {
  border-color: var(--el-color-primary-light-3, var(--el-color-primary));
  color: var(--text-primary);
}
.accounts-quick-pill.is-active {
  border-color: var(--el-color-primary);
  background: color-mix(in srgb, var(--el-color-primary) 13%, transparent);
  color: var(--el-color-primary);
  font-weight: 600;
}
.accounts-quick-pill--toggle.is-active {
  border-color: var(--el-color-warning);
  background: color-mix(in srgb, var(--el-color-warning) 14%, transparent);
  color: var(--el-color-warning);
}
.accounts-alias-cell {
  display: inline-flex;
  align-items: center;
  justify-content: center;
  flex-wrap: wrap;
  gap: 4px;
}
.accounts-alias-badge {
  display: inline-flex;
  align-items: center;
  padding: 0 5px;
  border-radius: 999px;
  font-size: 10px;
  font-weight: 600;
  line-height: 1.6;
  white-space: nowrap;
}
.accounts-alias-badge--full {
  color: var(--el-color-warning);
  background: color-mix(in srgb, var(--el-color-warning) 14%, transparent);
  border: 1px solid color-mix(in srgb, var(--el-color-warning) 35%, transparent);
}
.accounts-alias-badge--fresh {
  color: var(--el-color-success);
  background: color-mix(in srgb, var(--el-color-success) 13%, transparent);
  border: 1px solid color-mix(in srgb, var(--el-color-success) 32%, transparent);
}
.account-selection-toolbar {
  display: flex;
  align-items: center;
  flex-wrap: wrap;
  gap: 8px 10px;
  padding: 10px 14px;
  border-radius: 14px;
}
.selection-count,
.account-selection-toolbar__hint {
  color: var(--text-secondary);
  font-size: 12px;
  line-height: 1.4;
}
.account-selection-toolbar__quick {
  display: inline-flex;
  align-items: center;
  flex-wrap: wrap;
  gap: 2px 4px;
}
.account-selection-toolbar__quick :deep(.el-button + .el-button) {
  margin-left: 0;
}
.account-selection-toolbar__spacer {
  flex: 1 1 auto;
}
.virtual-list-table.lg-crystal-panel :deep(.el-table-v2__left),
.virtual-list-table.lg-crystal-panel :deep(.el-table-v2__right) {
  background: var(--lg-table-fixed-glass-bg, var(--lg-table-fixed-cell-bg, transparent));
}
.mobile-account-head-left {
  display: flex;
  align-items: flex-start;
  gap: 10px;
  min-width: 0;
  flex: 1 1 0;
}
.mobile-account-head-left .primary-stack {
  min-width: 0;
  flex: 1 1 0;
}
.mobile-account-head-left strong {
  overflow-wrap: anywhere;
  word-break: break-word;
}
.mobile-account-selection {
  flex: 0 0 auto;
  padding-top: 2px;
}
.mobile-record--selected {
  border-color: var(--el-color-primary-light-3, var(--el-color-primary));
  box-shadow: 0 0 0 1px color-mix(in srgb, var(--el-color-primary) 28%, transparent);
}
.accounts-identity-row { display: flex; align-items: center; flex-wrap: nowrap; gap: 4px 6px; min-width: 0; max-width: 100%; }
.accounts-identity-row--mobile { flex-wrap: wrap; }
@media (max-width: 1180px) {
  .accounts-identity-row { flex-wrap: wrap; row-gap: 3px; }
  .accounts-identity-row .accounts-expand-name-btn { flex: 1 1 160px; }
}
.accounts-row-actions { display: flex; align-items: center; justify-content: flex-end; gap: 2px 8px; flex-wrap: nowrap; width: 100%; }
.accounts-row-actions :deep(.el-button + .el-button) { margin-left: 0; }
.accounts-row-actions :deep(.el-button.is-link) { padding: 2px 2px; }
.accounts-alias-disabled-note { display: inline-block; margin-left: 2px; font-size: 11px; color: var(--text-secondary); white-space: nowrap; }
.accounts-count-pill { margin-left: auto; display: inline-flex; align-items: center; min-width: 76px; justify-content: center; padding: 4px 10px; border-radius: 999px; border: 1px solid var(--border); background: var(--el-fill-color-light); color: var(--text-secondary); font-size: 12px; font-variant-numeric: tabular-nums; white-space: nowrap; }
.accounts-count-pill.is-loading { border-style: dashed; animation: accounts-pill-pulse 1.5s ease-in-out infinite; }
@keyframes accounts-pill-pulse { 0%, 100% { opacity: 0.92; } 50% { opacity: 0.52; } }
.accounts-expand-name-btn { display: inline-flex; align-items: center; gap: 6px; min-width: 0; max-width: 100%; flex: 0 1 auto; padding: 0; border: 0; background: transparent; color: inherit; font: inherit; text-align: left; cursor: pointer; }
.accounts-expand-name-btn:hover strong { color: var(--el-color-primary); }
.accounts-expand-chevron { display: inline-flex; align-items: center; justify-content: center; flex: 0 0 auto; width: 14px; font-size: 11px; color: var(--lg-text-muted, var(--el-text-color-secondary)); transition: transform 180ms cubic-bezier(0.22, 1, 0.36, 1), color 160ms ease; }
.accounts-expand-chevron.is-open { transform: rotate(90deg); color: var(--el-color-primary); }
.accounts-inline-expand-stage { transform-origin: top center; }
.accounts-tree-toggle-btn { display: inline-flex; align-items: center; justify-content: center; width: 20px; height: 20px; padding: 0; border: 1px solid var(--border); border-radius: 6px; background: transparent; color: var(--text-secondary); font-size: 11px; line-height: 1; cursor: pointer; flex: 0 0 auto; }
.accounts-tree-child { position: relative; padding-left: 22px; }
.accounts-tree-child::before { content: ""; position: absolute; left: 8px; top: -10px; bottom: -10px; width: 0; border-left: 1px solid var(--border); pointer-events: none; }
.accounts-tree-child--last::before { bottom: 50%; }
.accounts-tree-child::after { content: ""; position: absolute; left: 8px; top: 50%; width: 10px; height: 0; border-bottom: 1px solid var(--border); pointer-events: none; }
.accounts-tree-child-card { margin-left: 14px; border-left: 2px solid var(--border); }
.lg-inline-expand-enter-active { transition: opacity 220ms cubic-bezier(0.22, 1, 0.36, 1), transform 240ms cubic-bezier(0.22, 1, 0.36, 1); }
.lg-inline-expand-leave-active { transition: opacity 160ms ease-in, transform 180ms ease-in; }
.lg-inline-expand-enter-from, .lg-inline-expand-leave-to { opacity: 0; transform: translate3d(0, 8px, 0) scale(0.985); }
@media (max-width: 640px) {
  .accounts-quick-filter-bar {
    padding: 10px 12px;
  }
  .accounts-quick-select {
    flex: 1 1 140px;
    width: auto;
    min-width: 0;
  }
  .account-selection-toolbar {
    padding: 10px 12px;
    gap: 8px;
  }
  .account-selection-toolbar__spacer {
    display: none;
  }
  .account-selection-toolbar__quick {
    width: 100%;
  }
  .accounts-tree-child-card {
    margin-left: 10px;
  }
}
</style>
