<template>
  <section class="page-stack virtual-list-page family-overview-page" aria-labelledby="family-overview-title">
    <SectionHeader id="family-overview-title" :title="t('accountsSec.familyOverview.title', {}, '家庭共享')" :description="t('accountsSec.familyOverview.desc', {}, '查看全部账号的原生设备连接态、家庭角色与共享存储构成。')">
      <template #actions>
        <el-button :icon="Refresh" :loading="loading" :aria-label="t('accountsSec.familyOverview.refreshAria', {}, '重新读取本地汇总')" @click="loadOverview({ refreshPools: true })">{{ t("accountsSec.familyOverview.refreshBtn", {}, "刷新汇总") }}</el-button>
        <el-button @click="router.push({ name: 'accounts' })">{{ t("accountsSec.familyOverview.accountsBtn", {}, "账号管理") }}</el-button>
      </template>
    </SectionHeader>

    <dl class="family-summary-strip" :aria-label="t('accountsSec.familyOverview.summaryAria', {}, '家庭共享汇总')">
      <div
        v-for="card in localizedSummaryCards"
        :key="card.key"
        class="family-summary-card family-summary-card--interactive lg-crystal-card lg-conic-rim"
        :class="{ 'is-active': roleFilter === card.filter }"
        role="button"
        tabindex="0"
        :aria-pressed="roleFilter === card.filter ? 'true' : 'false'"
        :aria-label="cardAriaLabel(card)"
        @click="toggleSummaryFilter(card.filter)"
        @keydown.enter.prevent="toggleSummaryFilter(card.filter)"
        @keydown.space.prevent="toggleSummaryFilter(card.filter)"
      >
        <dt>{{ card.label }}</dt>
        <dd>{{ formatNum(summary[card.key]) }}</dd>
      </div>
    </dl>

    <p v-if="poolSummaryUnavailable" class="family-pool-caliber-bar lg-crystal-bar lg-conic-rim">{{ t("accountsSec.familyOverview.poolUnavailable", {}, "共享池去重口径：跨页完整汇总暂不可用，请点击右上角「刷新汇总」重试。") }}</p>
    <div v-else-if="dedupedPools.poolCount > 0" class="family-pool-caliber-bar family-pool-caliber-bar--meter lg-crystal-bar lg-conic-rim">
      <p class="family-pool-caliber-bar__text">
        {{
          dedupedPools.usedBytesKnown && dedupedPools.totalUsedBytes > 0
            ? tt("共享池去重汇总：共 {count} 个独立家庭池 · 共享池总额度 {quota}（已用 {used}），同组成员不重复累加。", "Deduplicated pools: {count} independent family pools · {quota} total ({used} used); shared within each group without double counting.", { count: formatNum(dedupedPools.poolCount), quota: formatCapacity(dedupedPools.totalQuotaBytes), used: formatCapacity(dedupedPools.totalUsedBytes) })
            : tt("共享池去重汇总：共 {count} 个独立家庭池 · 共享池总额度 {quota}，同组成员不重复累加。", "Deduplicated pools: {count} independent family pools · {quota} total; shared within each group without double counting.", { count: formatNum(dedupedPools.poolCount), quota: formatCapacity(dedupedPools.totalQuotaBytes) })
        }}
      </p>
      <LiquidCapacityMeter
        v-if="dedupedPools.totalQuotaBytes > 0 && dedupedPools.usedBytesKnown"
        class="family-pool-caliber-bar__meter"
        :percentage="dedupedPoolUsedPercent"
        tone="auto"
        :label="tt('家庭共享池容量水位', 'Family shared storage level')"
      />
    </div>

    <div class="family-filter-bar list-sticky-toolbar lg-crystal-bar lg-conic-rim" role="search" :aria-label="t('accountsSec.familyOverview.filterAria', {}, '筛选家庭账号')">
      <el-input v-model="queryDraft" clearable maxlength="200" :prefix-icon="Search" :placeholder="t('accountsSec.familyOverview.searchPlaceholder', {}, '搜索账号邮箱或备注')" :aria-label="t('accountsSec.familyOverview.searchPlaceholder', {}, '搜索账号邮箱或备注')" @keyup.enter="applyFilters" @clear="applyFilters" />
      <el-select v-model="roleFilter" class="family-filter-bar__role" :aria-label="t('accountsSec.familyOverview.roleFilterAria', {}, '按家庭角色筛选')" @change="applyRoleChange">
        <el-option :label="t('accountsSec.familyOverview.roles.all', {}, '全部角色')" value="all" />
        <el-option :label="t('accountsSec.familyOverview.roles.organizer', {}, '组织者')" value="organizer" />
        <el-option :label="t('accountsSec.familyOverview.roles.member', {}, '家庭成员')" value="member" />
        <el-option :label="t('accountsSec.familyOverview.roles.in_family', {}, '已在家庭中')" value="in_family" />
        <el-option :label="t('accountsSec.familyOverview.roles.none', {}, '未加入家庭')" value="none" />
        <el-option :label="t('accountsSec.familyOverview.roles.authenticated', {}, '原生设备已连接')" value="authenticated" />
        <el-option :label="t('accountsSec.familyOverview.roles.unconnected', {}, '原生设备未连接')" value="unconnected" />
        <el-option :label="t('accountsSec.familyOverview.roles.shared_storage', {}, '共享 iCloud+ 已启用')" value="shared_storage" />
        <!-- <el-option label="缓存待刷新" value="stale" /> -->
        <el-option :label="t('accountsSec.familyOverview.roles.stale', {}, '缓存待刷新')" value="stale" />
      </el-select>
      <el-button type="primary" :icon="Search" @click="applyFilters">{{ t("common.search", {}, "搜索") }}</el-button>
      <el-button v-if="hasActiveFilter" @click="resetFilters">{{ t("common.reset", {}, "重置") }}</el-button>
      <el-checkbox v-model="includeDisabled" @change="handleIncludeDisabledChange">{{ tt("显示已停用账号", "Show disabled accounts") }}</el-checkbox>
      <div class="list-sort-bar" role="group" :aria-label="t('accountsSec.familyOverview.sortAria', {}, '家庭账号排序')">
        <span class="list-sort-bar__label">{{ t("accountsSec.common.sort", {}, "排序") }}</span>
        <SortableColumnHeader v-for="col in localizedSortOptions" :key="col.key" :label="col.label" :sort-key="col.key" :active-sort="sortBy" :active-order="sortOrder" pill @sort-change="handleSortChange" />
      </div>
      <FamilyTreeModeBar v-model="viewMode" :collapsible-count="collapsibleGroupKeys.length" :all-collapsed="allTreeCollapsed" @update:model-value="handleViewModeChange" @toggle-all="toggleAllTreeGroups" />
    </div>

    <div v-if="(loading || !hasLoadedOnce) && items.length === 0 && !loadError" class="data-panel loading-panel lg-crystal-panel lg-conic-rim">
      <GlassSkeleton variant="table" :rows="6" :label="t('accountsSec.familyOverview.loadingAria', {}, '正在加载家庭共享汇总')" />
    </div>
    <div v-else-if="loadError && items.length === 0" class="load-failed">
      <RequestAlert :error="loadError" />
      <el-button :icon="Refresh" @click="loadOverview()">{{ t("accountsSec.common.reload", {}, "重新加载") }}</el-button>
    </div>
    <EmptyState
      v-else-if="items.length === 0"
      :title="hasActiveFilter ? t('accountsSec.familyOverview.emptyFilteredTitle', {}, '没有匹配的 iCloud 账号') : t('accountsSec.familyOverview.emptyTitle', {}, '暂无可展示的 iCloud 账号')"
      :description="hasActiveFilter ? t('accountsSec.familyOverview.emptyFilteredDesc', {}, '请调整搜索关键词或角色筛选条件。') : t('accountsSec.familyOverview.emptyDesc', {}, '请先在账号管理中添加并启用 iCloud 账号，再完成原生设备登录。')"
    >
      <el-button v-if="hasActiveFilter" @click="resetFilters">{{ t("accountsSec.familyOverview.resetFilter", {}, "重置筛选") }}</el-button>
      <el-button v-else type="primary" @click="router.push({ name: 'accounts' })">{{ t("accountsSec.familyOverview.goAccounts", {}, "前往账号管理") }}</el-button>
    </EmptyState>

    <template v-else>
      <RequestAlert v-if="loadError" :error="loadError" closable @close="loadError = null" />
      <RequestAlert v-if="actionError" :error="actionError" closable @close="actionError = null" />

      <div
        v-if="!isMobileViewport || pageSize > 100"
        class="data-panel desktop-data-table lg-crystal-panel lg-conic-rim"
        :class="{
          'family-compact-table-panel': useCompactNativeTable,
          'virtual-list-table': !useCompactNativeTable,
          'desktop-data-table--force': pageSize > 100,
        }"
        :data-table-mode="useCompactNativeTable ? 'adaptive-compact' : 'virtual'"
        :aria-busy="loading"
      >
        <component
          :is="useCompactNativeTable ? FamilyAdaptiveTable : VirtualDataTable"
          :columns="localizedColumns"
          :data="items"
          row-key="accountId"
          :fill-height="!useCompactNativeTable"
          :row-height="overviewRowHeight"
          :loading="loading"
          :sort-by="sortBy"
          :sort-order="sortOrder"
          @sort-change="handleSortChange"
        >
          <template #cell="{ column, row }">
            <template v-if="column.key === 'account'">
              <div class="primary-stack" :class="{ 'family-tree-child': row._treeDepth === 1, 'family-tree-child--last': row._treeIsLastChild, 'family-overview-row--disabled': row.enabled === false }">
                <div class="family-identity-row list-identity-row">
                  <button v-if="row._treeRole === 'organizer' && row._treeChildCount > 0" type="button" class="family-tree-toggle-btn" :aria-expanded="row._treeCollapsed ? 'false' : 'true'" :data-tree-toggle="row._treeGroupKey" @click.stop="toggleTreeGroup(row._treeGroupKey)">{{ row._treeCollapsed ? "▸" : "▾" }}</button>
                  <el-tag size="small" :type="row.accountRole === 'member' ? 'warning' : 'info'" effect="plain" disable-transitions>{{ row.accountRole === "member" ? t("accountsSec.roles.member", {}, "子号") : t("accountsSec.roles.primary", {}, "主号") }}</el-tag>
                  <el-tag v-if="formatRegionBadge(row)" size="small" type="info" effect="plain" disable-transitions>{{ formatRegionBadge(row) }}</el-tag>
                  <strong :title="row.email">{{ row.email }}</strong>
                </div>
                <div class="list-identity-subline">
                  <el-tag v-if="row._treeRole === 'organizer' && row._treeChildCount > 0" size="small" type="success" effect="plain" disable-transitions>{{ row._treeCollapsed ? tt("已收起 {n} 子号", "{n} hidden", { n: row._treeChildCount }) : (row._treeTotalMembers > 0 ? `${row._treeTotalMembers}/6` : tt("{n} 子号", "{n} members", { n: row._treeChildCount })) }}</el-tag>
                  <el-tag v-if="row._treeStandaloneHint" size="small" type="info" effect="plain" disable-transitions>{{ row._treeStandaloneHint }}</el-tag>
                  <el-tag v-if="row.proxyEnabled" size="small" type="info" effect="plain" disable-transitions>{{ t("accountsSec.badges.dedicatedProxy", {}, "独立代理") }}</el-tag>
                  <el-tag v-if="!row.enabled" size="small" type="info" effect="plain" disable-transitions>{{ t("common.disabled", {}, "已停用") }}</el-tag>
                  <small>{{ row.name || t("accountsSec.common.noNote", {}, "未填写备注") }}</small>
                </div>
              </div>
            </template>

            <template v-else-if="column.key === 'nativeStatus'">
              <el-tag :type="nativeStatusTagType(row.nativeStatus)" size="small" effect="plain" disable-transitions>{{ nativeStatusLabel(row.nativeStatus) }}</el-tag>
            </template>

            <template v-else-if="column.key === 'role'">
              <el-tag :type="roleTagType(row.snapshot, row.capabilities, row)" size="small" effect="plain" disable-transitions>{{ roleLabel(row.snapshot, row.capabilities, row) }}</el-tag>
            </template>

            <template v-else-if="column.key === 'members'">
              <div v-if="isPrimaryRow(row)" class="family-members-cell" data-member-scope="primary">
                <span class="family-members-cell__head">
                  {{ tt("{n}/6 人", "{n}/6 members", { n: formatNum(row.snapshot?.membersCount) }) }}
                  <el-tag v-if="(row.snapshot?.membersCount || 0) >= 6" size="small" type="warning" effect="plain" disable-transitions style="margin-left: 4px">{{ tt("已满", "Full") }}</el-tag>
                  <small v-if="(row.snapshot?.invitationsCount || 0) > 0 || (row.snapshot?.pendingCount || 0) > 0" class="family-cell-muted">{{ tt("（待处理 {n}）", " ({n} pending)", { n: formatNum((row.snapshot?.invitationsCount || 0) + (row.snapshot?.pendingCount || 0)) }) }}</small>
                </span>
                <ul v-if="formatRowCompactMembers(row).length > 0" class="family-compact-member-list" data-member-list="compact">
                  <li v-for="entry in formatRowCompactMembers(row)" :key="entry.key" class="family-compact-member-row">
                    <span class="family-compact-member-row__email" :title="entry.email">{{ entry.email }}</span>
                    <span class="family-compact-member-row__source" :class="entry.storageMode === 'shared' ? 'is-shared' : 'is-personal'">{{ entry.storageLabel }}</span>
                    <span class="family-compact-member-row__remain">{{ entry.remainingText }}</span>
                  </li>
                </ul>
              </div>
              <div v-else-if="isInFamilyRow(row)" class="family-members-cell family-members-cell--compact-member" data-member-scope="member">
                <span class="family-cell-muted">
                  {{ tt("已加入家庭（{n}/6 人）", "In family ({n}/6)", { n: formatNum(row.snapshot?.membersCount) }) }}
                  <el-tag v-if="(row.snapshot?.membersCount || 0) >= 6" size="small" type="warning" effect="plain" disable-transitions style="margin-left: 4px">{{ tt("已满", "Full") }}</el-tag>
                </span>
              </div>
              <span v-else class="family-cell-muted">{{ standaloneMembersNote(row.snapshot, row.capabilities, row) }}</span>
            </template>

            <template v-else-if="column.key === 'storage'">
              <div class="family-storage-cell">
                <el-tag v-if="isInFamilyRow(row)" :type="storageTagType(row.snapshot, row)" size="small" effect="plain" disable-transitions>{{ storageLabel(row.snapshot, row) }}</el-tag>
                <span v-else class="family-cell-muted">{{ storageLabel(row.snapshot, row) }}</span>
                <small v-if="rowRemainingSummary(row.snapshot, row)" class="family-cell-muted">{{ rowRemainingSummary(row.snapshot, row) }}</small>
              </div>
            </template>

            <template v-else-if="column.key === 'checkedAt'">
              <div class="family-checked-cell">
                <span>{{ row.snapshot ? formatTime(row.snapshot.checkedAt, { seconds: true }) : tt("未核验", "Unverified") }}</span>
                <el-tag v-if="isFamilyRowStale(row)" size="small" type="info" effect="plain" disable-transitions class="family-stale-tag" :title="tt('快照超过刷新周期，可按需刷新', 'Cached snapshot can be refreshed on demand')">{{ tt("待刷新", "Needs Refresh") }}</el-tag>
              </div>
            </template>

            <template v-else-if="column.key === 'actions'">
              <div class="family-row-actions list-row-actions">
                <el-button v-if="canJoinSharedStorageRow(row) && canManageFamilyStorageRow(row)" link type="success" :loading="Boolean(mutatingRows[row.accountId])" :disabled="isRowBusy(row.accountId)" @click="joinSharedStorageForRow(row)">{{ t("accountsSec.familyOverview.switchSharedBtn", {}, "切换共享订阅") }}</el-button>
                <el-button v-else-if="canEnableStorageSharingRow(row) && canManageFamilyStorageRow(row)" link type="success" :loading="Boolean(mutatingRows[row.accountId])" :disabled="isRowBusy(row.accountId)" @click="enableStorageSharingForRow(row)">{{ t("accountsSec.familyOverview.enableShareBtn", {}, "开启共享") }}</el-button>
                <el-button link type="primary" :loading="Boolean(refreshingRows[row.accountId])" :disabled="!canRefreshRow(row) || isRowBusy(row.accountId)" @click="refreshSingleAccount(row)">{{ t("common.refresh", {}, "刷新") }}</el-button>
                <el-button link type="primary" :icon="Setting" @click="openAccountDetail(row.accountId)">{{ t("accountsSec.familyOverview.detailBtn", {}, "账号详情") }}</el-button>
              </div>
            </template>
          </template>
        </component>
      </div>

      <div v-if="pageSize <= 100 && isMobileViewport" class="mobile-record-list" :aria-busy="loading">
        <article v-for="item in items" :key="item.accountId" class="mobile-record lg-crystal-subrow" :class="{ 'family-tree-child-card': item._treeDepth === 1, 'family-overview-row--disabled': item.enabled === false }">
          <header class="mobile-record__header">
            <div class="primary-stack">
              <div class="family-identity-row family-identity-row--mobile">
                <button v-if="item._treeRole === 'organizer' && item._treeChildCount > 0" type="button" class="family-tree-toggle-btn" :aria-expanded="item._treeCollapsed ? 'false' : 'true'" @click.stop="toggleTreeGroup(item._treeGroupKey)">{{ item._treeCollapsed ? "▸" : "▾" }}</button>
                <el-tag size="small" :type="item.accountRole === 'member' ? 'warning' : 'info'" effect="plain" disable-transitions>{{ item.accountRole === "member" ? t("accountsSec.roles.member", {}, "子号") : t("accountsSec.roles.primary", {}, "主号") }}</el-tag>
                <el-tag v-if="formatRegionBadge(item)" size="small" type="info" effect="plain" disable-transitions>{{ formatRegionBadge(item) }}</el-tag>
                <strong>{{ item.email }}</strong>
                <el-tag v-if="item._treeRole === 'organizer' && item._treeChildCount > 0" size="small" type="success" effect="plain" disable-transitions>{{ item._treeCollapsed ? tt("已收起 {n} 子号", "{n} hidden", { n: item._treeChildCount }) : (item._treeTotalMembers > 0 ? `${item._treeTotalMembers}/6` : tt("{n} 子号", "{n} members", { n: item._treeChildCount })) }}</el-tag>
                <el-tag v-if="item._treeStandaloneHint" size="small" type="info" effect="plain" disable-transitions>{{ item._treeStandaloneHint }}</el-tag>
                <el-tag v-if="!item.enabled" size="small" type="info" effect="plain" disable-transitions>{{ t("common.disabled", {}, "已停用") }}</el-tag>
              </div>
              <small>{{ item.name ? tt(`备注：${item.name}`, `Note: ${item.name}`) : t("accountsSec.common.noNote", {}, "未填写备注") }}</small>
            </div>
            <el-tag :type="roleTagType(item.snapshot, item.capabilities, item)" size="small" effect="plain" disable-transitions>{{ roleLabel(item.snapshot, item.capabilities, item) }}</el-tag>
          </header>
          <dl class="mobile-kv-list">
            <div><dt>{{ t("accountsSec.familyOverview.mobileNative", {}, "原生设备登录") }}</dt><dd>{{ nativeStatusLabel(item.nativeStatus) }}</dd></div>
            <div>
              <dt>{{ isPrimaryRow(item) ? t("accountsSec.familyOverview.mobileMembers", {}, "家庭成员") : tt("家庭状态", "Family Status") }}</dt>
              <dd class="family-mobile-members-dd">
                <template v-if="isPrimaryRow(item)">
                  <span>
                    {{ tt("{n}/6 人", "{n}/6 members", { n: formatNum(item.snapshot?.membersCount) }) }}
                    <el-tag v-if="(item.snapshot?.membersCount || 0) >= 6" size="small" type="warning" effect="plain" disable-transitions style="margin-left: 4px">{{ tt("已满", "Full") }}</el-tag>
                  </span>
                  <ul v-if="formatRowCompactMembers(item).length > 0" class="family-compact-member-list family-compact-member-list--mobile" data-member-list="compact">
                    <li v-for="entry in formatRowCompactMembers(item)" :key="entry.key" class="family-compact-member-row">
                      <span class="family-compact-member-row__email">{{ entry.email }}</span>
                      <span class="family-compact-member-row__meta">
                        <span class="family-compact-member-row__source" :class="entry.storageMode === 'shared' ? 'is-shared' : 'is-personal'">{{ entry.storageLabel }}</span>
                        <span class="family-compact-member-row__remain">{{ entry.remainingText }}</span>
                      </span>
                    </li>
                  </ul>
                </template>
                <span v-else-if="isInFamilyRow(item)">
                  {{ tt("已加入家庭（{n}/6 人）", "In family ({n}/6)", { n: formatNum(item.snapshot?.membersCount) }) }}
                  <el-tag v-if="(item.snapshot?.membersCount || 0) >= 6" size="small" type="warning" effect="plain" disable-transitions style="margin-left: 4px">{{ tt("已满", "Full") }}</el-tag>
                </span>
                <span v-else>{{ standaloneMembersNote(item.snapshot, item.capabilities, item) }}</span>
              </dd>
            </div>
            <div>
              <dt>{{ t("accountsSec.familyOverview.mobileStorage", {}, "存储空间") }}</dt>
              <dd>
                {{ storageLabel(item.snapshot, item) }}
                <template v-if="rowRemainingSummary(item.snapshot, item)"> · {{ rowRemainingSummary(item.snapshot, item) }}</template>
              </dd>
            </div>
            <div>
              <dt>{{ t("accountsSec.familyOverview.mobileChecked", {}, "最近核验") }}</dt>
              <dd class="family-checked-cell">
                <span>{{ item.snapshot ? formatTime(item.snapshot.checkedAt, { seconds: true }) : tt("未核验", "Unverified") }}</span>
                <el-tag v-if="isFamilyRowStale(item)" size="small" type="info" effect="plain" disable-transitions class="family-stale-tag">{{ tt("待刷新", "Needs Refresh") }}</el-tag>
              </dd>
            </div>
          </dl>
          <footer class="mobile-record__actions">
            <el-button v-if="canJoinSharedStorageRow(item) && canManageFamilyStorageRow(item)" type="success" plain :loading="Boolean(mutatingRows[item.accountId])" :disabled="isRowBusy(item.accountId)" @click="joinSharedStorageForRow(item)">{{ t("accountsSec.familyOverview.switchSharedBtn", {}, "切换共享订阅") }}</el-button>
            <el-button v-else-if="canEnableStorageSharingRow(item) && canManageFamilyStorageRow(item)" type="success" plain :loading="Boolean(mutatingRows[item.accountId])" :disabled="isRowBusy(item.accountId)" @click="enableStorageSharingForRow(item)">{{ t("accountsSec.familyOverview.enableShareBtn", {}, "开启共享") }}</el-button>
            <el-button plain :icon="Refresh" :loading="Boolean(refreshingRows[item.accountId])" :disabled="!canRefreshRow(item) || isRowBusy(item.accountId)" @click="refreshSingleAccount(item)">{{ t("accountsSec.familyOverview.refreshStatusBtn", {}, "刷新状态") }}</el-button>
            <el-button :icon="Setting" @click="openAccountDetail(item.accountId)">{{ t("accountsSec.familyOverview.detailBtn", {}, "账号详情") }}</el-button>
          </footer>
        </article>
      </div>

      <ListPagination :page="currentPage" :page-size="pageSize" :total="paginationTotal" :loading="loading" :allow-all="false" :capped="totalCapped" :aria-label="t('accountsSec.familyOverview.paginationAria', {}, '家庭共享账号分页')" @change="handlePageChange" @size-change="handlePageSizeChange" />
    </template>
  </section>
</template>

<script setup>
import { Refresh, Search, Setting } from "@element-plus/icons-vue";
import { ElMessage, ElMessageBox } from "element-plus";
import { computed, onActivated, onBeforeUnmount, onDeactivated, onMounted, reactive, ref } from "vue";
import { useRouter } from "vue-router";
import {
  enableAccountFamilyStorageSharing,
  joinAccountFamilyStorage,
  listFamilyOverview,
  refreshAccountFamilyStatus,
} from "../api/admin.js";
import { apiRequest } from "../api/client.js";
import { firstDefined, listQuery, normalizeListPage } from "../api/helpers.js";
import { normalizeFamilyOverviewItem } from "../api/admin/nativeFamilyNormalizers.js";
import { normalizeFamilyOverviewSummary } from "../api/admin/shared.js";
import EmptyState from "../components/EmptyState.vue";
import GlassSkeleton from "../components/common/GlassSkeleton.vue";
import LiquidCapacityMeter from "../components/common/LiquidCapacityMeter.vue";
import ListPagination from "../components/ListPagination.vue";
import RequestAlert from "../components/RequestAlert.vue";
import SectionHeader from "../components/SectionHeader.vue";
import SortableColumnHeader from "../components/SortableColumnHeader.vue";
import VirtualDataTable from "../components/VirtualDataTable.vue";
import FamilyAdaptiveTable from "../components/family/FamilyAdaptiveTable.vue";
import FamilyTreeModeBar from "../components/common/FamilyTreeModeBar.vue";
import * as treeStateMod from "../composables/useAccountFamilyTreeState.js";
import { emitApprovalChanged } from "../composables/useApprovalRealtimeSync.js";
import {
  FAMILY_COLUMNS as familyColumns,
  FAMILY_SORT_OPTIONS,
  FAMILY_SUMMARY_CARDS,
  canEnableStorageSharingRow,
  canJoinSharedStorageRow,
  canRefreshRow,
  collectFilteredFamilyOverview,
  createEmptyFamilySummary,
  formatCapacity,
  formatCompactFamilyMembers,
  getLocalizedFamilyColumns,
  getLocalizedFamilySortOptions,
  getLocalizedFamilySummaryCards,
  isClientSideFamilyFilter,
  isFamilyInGroupRow,
  isFamilyRowStale,
  isPrimaryFamilyOverviewRow,
  nativeStatusLabel,
  nativeStatusTagType,
  nextSummaryCardFilter,
  reconcileFamilyOverviewItems,
  resolveBackendFamilyRole,
  resolveFamilyMembershipStatus,
  resolveSnapshotRemainingText,
  roleLabel,
  roleTagType,
  standaloneMembersNote,
  storageLabel,
  storageTagType,
  summarizeDeduplicatedFamilyPools,
} from "../components/family/familyOverviewHelpers.js";
import * as i18nMod from "../i18n/index.js";
import { useAuth } from "../stores/auth.js";
import { createLatestRequestGate } from "../utils/asyncState.js";
import { formatNumber, formatTime } from "../utils/format.js";
import { FAMILY_SORT_KEYS, resolveSortQuery } from "../utils/listSort.js";
import {
  DEFAULT_PAGE_SIZE,
  MAX_PAGE_SIZE,
  normalizePageSize,
} from "../utils/pagination.js";
defineOptions({ name: "FamilyOverviewView" });
const router = useRouter();
const auth = useAuth();
const _i18n = typeof i18nMod !== "undefined" && typeof i18nMod.useI18n === "function" ? i18nMod.useI18n() : null;
const t = (key, params = {}, fallback = "") => (_i18n ? _i18n.t(key, params, fallback) : fallback || key);
const tt = (zh, en, params = {}) => (_i18n ? _i18n.tt(zh, en, params) : zh);
const isEnLocale = computed(() => Boolean(_i18n && String(_i18n.locale?.value || "").toLowerCase().startsWith("en")));
const formatNum = (val) => (typeof formatNumber === "function" ? formatNumber(val) : String(Number(val) || 0));
const localizedColumns = computed(() => (typeof getLocalizedFamilyColumns === "function" ? getLocalizedFamilyColumns() : familyColumns));
const localizedSortOptions = computed(() => (typeof getLocalizedFamilySortOptions === "function" ? getLocalizedFamilySortOptions() : FAMILY_SORT_OPTIONS));
const localizedSummaryCards = computed(() => (typeof getLocalizedFamilySummaryCards === "function" ? getLocalizedFamilySummaryCards() : FAMILY_SUMMARY_CARDS));
const summary = ref(createEmptyFamilySummary()), items = ref([]), treeRawItems = ref([]), currentPage = ref(1), pageSize = ref(DEFAULT_PAGE_SIZE);
const isMobileViewport = ref(
  typeof window !== "undefined" && typeof window.matchMedia === "function"
    ? window.matchMedia('(max-width: 960px)').matches
    : false,
);
let viewportMediaQuery = null;
function handleViewportChange(event) {
  isMobileViewport.value = Boolean(event?.matches);
}
const total = ref(0), queryDraft = ref(""), appliedQuery = ref(""), roleFilter = ref("all"), includeDisabled = ref(false);
const sortBy = ref(""), sortOrder = ref(""), loading = ref(false), hasLoadedOnce = ref(false);
const loadError = ref(null), actionError = ref(null);
const refreshingRows = reactive({});
const mutatingRows = reactive({});
const loadGate = createLatestRequestGate();
let listAbortController = null;
let viewActive = true;
function isRowBusy(accountId) {
  return Boolean(accountId && (refreshingRows[accountId] || mutatingRows[accountId]));
}

async function fetchFamilyOverview(options = {}) {
  if (!options.includeDisabled) return listFamilyOverview(options);
  const query = listQuery(options, {
    q: options.query ?? options.q,
    role: options.role && options.role !== "all" ? options.role : "",
    sort: options.sort,
    order: options.order,
    include_disabled: "true",
  });
  const data = await apiRequest(`/family/overview?${query}`, {
    method: "GET",
    signal: options.signal,
  });
  const payload = data?.data || data || {};
  const page = normalizeListPage(payload, normalizeFamilyOverviewItem, ["items"], options);
  return {
    summary: normalizeFamilyOverviewSummary(firstDefined(payload, "summary", "Summary") || {}),
    ...page,
  };
}
const hasActiveFilter = computed(
  () => Boolean(appliedQuery.value) || roleFilter.value !== "all",
);
const treeState =
  typeof treeStateMod !== "undefined" &&
  typeof treeStateMod.useAccountFamilyTreeState === "function" &&
  typeof collectFilteredFamilyOverview === "function"
    ? treeStateMod.useAccountFamilyTreeState({ rawItems: treeRawItems, currentPage, pageSize, searchQuery: appliedQuery })
    : { viewMode: ref("flat"), isTreeMode: computed(() => false), pagedTree: computed(() => null), collapsibleGroupKeys: computed(() => []), allCollapsed: computed(() => false), toggleGroup() {}, toggleAll() {}, formatRegionBadge: () => "" };
const { viewMode, isTreeMode, pagedTree, collapsibleGroupKeys, allCollapsed: allTreeCollapsed, formatRegionBadge } = treeState;
const paginationTotal = computed(() => (isTreeMode.value && pagedTree.value ? pagedTree.value.totalGroups : total.value));
function syncTreeVisibleItems() {
  if (!isTreeMode.value || !pagedTree.value) return;
  if (currentPage.value > pagedTree.value.totalPages) currentPage.value = pagedTree.value.totalPages;
  items.value = pagedTree.value.visibleRows;
}
function toggleTreeGroup(key) {
  treeState.toggleGroup(key);
  syncTreeVisibleItems();
}
function toggleAllTreeGroups() {
  treeState.toggleAll();
  syncTreeVisibleItems();
}
const poolSummaryState = ref({ key: "", pools: null, unavailable: false, capped: false });
const currentPoolFilterKey = computed(() => `${appliedQuery.value}\u0000${roleFilter.value}`);
const poolSummaryUnavailable = computed(() => poolSummaryState.value.key === currentPoolFilterKey.value && poolSummaryState.value.unavailable);
const totalCapped = computed(() => poolSummaryState.value.key === currentPoolFilterKey.value && Boolean(poolSummaryState.value.capped));
const dedupedPools = computed(() => (poolSummaryState.value.key === currentPoolFilterKey.value && poolSummaryState.value.pools) ? poolSummaryState.value.pools : { poolCount: 0, totalQuotaBytes: 0, totalUsedBytes: 0, usedBytesKnown: false });
const dedupedPoolUsedPercent = computed(() => {
  const quota = Number(dedupedPools.value.totalQuotaBytes || 0);
  const used = Number(dedupedPools.value.totalUsedBytes || 0);
  if (quota <= 0) return 0;
  return Math.min(100, Math.max(0, Math.round((used / quota) * 1000) / 10));
});
function cardAriaLabel(card) {
  const count = summary.value[card.key];
  if (isEnLocale.value) {
    return `Filter by ${card.label} (${count})`;
  }
  return `${/^[A-Za-z0-9]/.test(card.label) ? `按 ${card.label}` : `按${card.label}`}筛选（${count}）`;
}
function isPrimaryRow(row) {
  if (typeof isPrimaryFamilyOverviewRow === "function") return isPrimaryFamilyOverviewRow(row);
  if (row?.accountRole === "member") return false;
  if (typeof resolveFamilyMembershipStatus === "function") return resolveFamilyMembershipStatus(row) === "organizer";
  return Boolean(row?.snapshot?.organizer);
}
function isInFamilyRow(row) {
  if (typeof isFamilyInGroupRow === "function") return isFamilyInGroupRow(row);
  const status = String(row?.familyMembershipStatus || row?.membershipStatus || "").trim().toLowerCase();
  if (status) return status === "organizer" || status === "member";
  return Boolean(row?.snapshot?.member || row?.snapshot?.organizer);
}
const useCompactNativeTable = computed(() => pageSize.value <= 100 && items.value.length <= 100);
const overviewRowHeight = computed(() => {
  let maxMembers = 0;
  for (const row of items.value) {
    if (!isPrimaryRow(row)) continue;
    const count = Array.isArray(row?.snapshot?.members) ? row.snapshot.members.length : Number(row?.snapshot?.membersCount) || 0;
    if (count > maxMembers) maxMembers = count;
  }
  if (maxMembers >= 5) return 192;
  if (maxMembers >= 3) return 142;
  if (maxMembers >= 1) return 102;
  return 78;
});
function formatRowCompactMembers(row) {
  if (!isPrimaryRow(row)) return [];
  const members = Array.isArray(row?.snapshot?.members) ? row.snapshot.members : [];
  if (!members.length || typeof formatCompactFamilyMembers !== "function") return [];
  return formatCompactFamilyMembers(row.snapshot, { selfEmail: row?.email || "" });
}
function rowRemainingSummary(snapshot, row = null) {
  if (row ? !isInFamilyRow(row) : !snapshot?.member) return "";
  if (!snapshot) return "";
  if (typeof resolveSnapshotRemainingText === "function") {
    const remain = resolveSnapshotRemainingText(snapshot);
    if (remain && remain !== "-") {
      const isOrg = row ? isPrimaryRow(row) : Boolean(snapshot.organizer);
      return isOrg && snapshot.storageBytes > 0
        ? `${remain} / ${formatCapacity(snapshot.storageBytes)}`
        : remain;
    }
  }
  return snapshot.storageBytes > 0 ? formatCapacity(snapshot.storageBytes) : "";
}
function buildRequestKey() {
  return `${viewMode.value}\u0000${appliedQuery.value}\u0000${roleFilter.value}\u0000${includeDisabled.value ? 1 : 0}\u0000${sortBy.value}\u0000${sortOrder.value}\u0000${isTreeMode.value ? 1 : currentPage.value}\u0000${isTreeMode.value ? 0 : pageSize.value}`;
}
function handleSortChange(payload = {}) {
  const resolved = resolveSortQuery(payload, FAMILY_SORT_KEYS);
  const nextSort = resolved.sort || "";
  const nextOrder = nextSort ? resolved.order : "";
  if (nextSort === sortBy.value && nextOrder === sortOrder.value && currentPage.value === 1) { return; }
  sortBy.value = nextSort; sortOrder.value = nextOrder; currentPage.value = 1;
  loadError.value = null;
  void loadOverview();
}
function resolveOverviewPageSize(value) {
  const normalized = normalizePageSize(value, DEFAULT_PAGE_SIZE);
  return normalized > 0 ? Math.min(normalized, MAX_PAGE_SIZE) : DEFAULT_PAGE_SIZE;
}
async function loadOverview({ silent = false, refreshPools = false } = {}) {
  if (!viewActive) return;
  const page = Math.max(1, Number(currentPage.value) || 1);
  const selectedPageSize = resolveOverviewPageSize(pageSize.value);
  if (selectedPageSize !== pageSize.value) { pageSize.value = selectedPageSize; }
  const treeMode = isTreeMode.value;
  const query = appliedQuery.value;
  const role = roleFilter.value;
  const sortQuery = resolveSortQuery({ sort: sortBy.value, order: sortOrder.value }, FAMILY_SORT_KEYS);
  const requestKey = `${viewMode.value}\u0000${query}\u0000${role}\u0000${includeDisabled.value ? 1 : 0}\u0000${sortBy.value}\u0000${sortOrder.value}\u0000${treeMode ? 1 : page}\u0000${treeMode ? 0 : selectedPageSize}`;
  const ticket = loadGate.begin(requestKey);
  listAbortController?.abort();
  const abortController = new AbortController();
  listAbortController = abortController;
  if (!silent) {
    loading.value = true; loadError.value = null;
  }
  try {
    const clientFiltered = treeMode || isClientSideFamilyFilter(role);
    const result = clientFiltered
      ? await collectFilteredFamilyOverview(fetchFamilyOverview, { query, role, sortQuery, signal: abortController.signal, includeDisabled: includeDisabled.value })
      : await fetchFamilyOverview({
          query,
          role: resolveBackendFamilyRole(role),
          ...sortQuery,
          limit: selectedPageSize,
          offset: (page - 1) * selectedPageSize,
          includeDisabled: includeDisabled.value,
          signal: abortController.signal,
        });
    if (!viewActive || !loadGate.isCurrent(ticket, buildRequestKey())) return;
    const rawItems = typeof reconcileFamilyOverviewItems === "function"
      ? reconcileFamilyOverviewItems(Array.isArray(result?.items) ? result.items : [])
      : (Array.isArray(result?.items) ? result.items : []);
    const resolvedTotal = clientFiltered
      ? rawItems.length
      : Math.max(rawItems.length, Number(result?.total) || 0);
    if (result?.summary) { summary.value = result.summary; }
    if (treeMode) {
      treeRawItems.value = rawItems;
      total.value = resolvedTotal;
      syncTreeVisibleItems();
    } else {
      const lastPage = Math.max(1, Math.ceil(resolvedTotal / selectedPageSize));
      if (page > lastPage) {
        currentPage.value = lastPage;
        items.value = [];
        total.value = resolvedTotal;
        void loadOverview({ refreshPools });
        return;
      }
      const pageStart = (page - 1) * selectedPageSize;
      items.value = clientFiltered ? rawItems.slice(pageStart, pageStart + selectedPageSize) : rawItems;
      total.value = resolvedTotal;
    }
    const filterKey = `${query}\u0000${role}`;
    if (clientFiltered || resolvedTotal <= rawItems.length) {
      poolSummaryState.value = result?.truncated ? { key: filterKey, pools: null, unavailable: true, capped: clientFiltered } : { key: filterKey, pools: summarizeDeduplicatedFamilyPools(rawItems), unavailable: false, capped: false };
    } else if (refreshPools) {
      const fullSet = await collectFilteredFamilyOverview(fetchFamilyOverview, { query, role, sortQuery, signal: abortController.signal, includeDisabled: includeDisabled.value }).catch(() => null);
      if (!viewActive || !loadGate.isCurrent(ticket, buildRequestKey())) return;
      poolSummaryState.value = fullSet?.items && !fullSet.truncated
        ? { key: filterKey, pools: summarizeDeduplicatedFamilyPools(fullSet.items), unavailable: false, capped: false }
        : { key: filterKey, pools: null, unavailable: true, capped: false };
    } else if (poolSummaryState.value.key !== filterKey || poolSummaryState.value.capped) {
      poolSummaryState.value = { key: filterKey, pools: null, unavailable: false, capped: false };
    }
    loadError.value = null;
  } catch (error) {
    if (
      error?.name !== "AbortError" &&
      viewActive &&
      loadGate.isCurrent(ticket, buildRequestKey())
    ) {
      loadError.value = error;
    }
  } finally {
    if (
      listAbortController === abortController &&
      loadGate.isCurrent(ticket, buildRequestKey())
    ) {
      loading.value = false;
      hasLoadedOnce.value = true;
    }
    if (listAbortController === abortController) { listAbortController = null; }
  }
}
function handleViewModeChange(next) {
  viewMode.value = next;
  currentPage.value = 1;
  items.value = [];
  treeRawItems.value = [];
  total.value = 0;
  loadError.value = null;
  loadGate.invalidate();
  void loadOverview();
}
function applyFilters() {
  const nextQuery = queryDraft.value.trim();
  if (nextQuery === appliedQuery.value && items.value.length > 0) return;
  appliedQuery.value = nextQuery; currentPage.value = 1; items.value = []; treeRawItems.value = [];
  total.value = 0;
  void loadOverview();
}
function handleIncludeDisabledChange() {
  currentPage.value = 1;
  items.value = [];
  treeRawItems.value = [];
  total.value = 0;
  loadError.value = null;
  void loadOverview();
}
function applyRoleChange() {
  currentPage.value = 1; items.value = []; treeRawItems.value = []; total.value = 0;
  void loadOverview();
}
function toggleSummaryFilter(cardFilter) {
  const nextRole = nextSummaryCardFilter(roleFilter.value, cardFilter);
  if (nextRole === roleFilter.value && currentPage.value === 1 && hasLoadedOnce.value) { return; }
  roleFilter.value = nextRole;
  applyRoleChange();
}
function resetFilters() {
  queryDraft.value = ""; appliedQuery.value = ""; roleFilter.value = "all";
  currentPage.value = 1; items.value = []; treeRawItems.value = []; total.value = 0;
  void loadOverview();
}
function handlePageChange(page) {
  const nextPage = Math.max(1, Number(page) || 1);
  if (nextPage === currentPage.value) return;
  currentPage.value = nextPage;
  if (isTreeMode.value) { syncTreeVisibleItems(); return; }
  items.value = []; loadError.value = null;
  void loadOverview();
}
function handlePageSizeChange(value) {
  const nextPageSize = resolveOverviewPageSize(value);
  if (nextPageSize === pageSize.value) return;
  pageSize.value = nextPageSize; currentPage.value = 1;
  if (isTreeMode.value) { syncTreeVisibleItems(); return; }
  items.value = [];
  total.value = 0; loadError.value = null;
  loadGate.invalidate();
  void loadOverview();
}
function applyFamilySnapshot(accountId, result) {
  poolSummaryState.value = { key: "", pools: null, unavailable: false, capped: false };
  const allRows = [];
  for (const row of [...items.value, ...treeRawItems.value]) {
    if (row && !allRows.some((entry) => entry === row)) allRows.push(row);
  }
  const target = allRows.find((item) => String(item.accountId) === String(accountId));
  if (!target) return;
  const previousStatus = resolveFamilyMembershipStatus(target);
  const previousOrganizerId = Number(target.familyOrganizerAccountId) || 0;
  const previousGroupKey = String(target.familyGroupKey || target.snapshot?.familyGroupKey || "").trim();
  const nextSnapshot = Object.prototype.hasOwnProperty.call(result || {}, "snapshot") ? result.snapshot : target.snapshot;
  target.snapshot = nextSnapshot;
  if (result?.nativeStatus) target.nativeStatus = result.nativeStatus;
  const resultStatus = String(result?.familyMembershipStatus || result?.membershipStatus || "").trim().toLowerCase();
  const snapshotStatus = nextSnapshot?.organizer ? "organizer" : (nextSnapshot?.member ? "member" : "not_joined");
  const nextStatus = ["organizer", "member", "not_joined"].includes(resultStatus)
    ? resultStatus
    : (resultStatus === "none" || resultStatus === "standalone" ? "not_joined" : snapshotStatus);
  target.familyMembershipStatus = nextStatus;
  target.membershipStatus = nextStatus;
  target.familyGroupKey = String(result?.familyGroupKey || nextSnapshot?.familyGroupKey || (nextStatus === "not_joined" ? "" : target.familyGroupKey) || "").trim();
  target.familyOrganizerAccountId = Number(result?.familyOrganizerAccountId ?? result?.organizerAccountId ?? target.familyOrganizerAccountId) || 0;
  target.familyMembersCount = Number(result?.familyMembersCount ?? nextSnapshot?.membersCount ?? target.familyMembersCount) || 0;

  const targetId = Number(accountId) || 0;
  const targetEmail = String(target.email || "").trim().toLowerCase();
  const belongsToTarget = (row) => {
    if (!row || row === target) return false;
    const rowOrganizerId = Number(row.familyOrganizerAccountId) || 0;
    const rowGroupKey = String(row.familyGroupKey || row.snapshot?.familyGroupKey || "").trim();
    return (targetId > 0 && rowOrganizerId === targetId) || (previousGroupKey && rowGroupKey === previousGroupKey);
  };
  if (nextStatus === "not_joined") {
    if (previousStatus === "organizer") {
      for (const row of allRows) {
        if (!belongsToTarget(row)) continue;
        row.familyMembershipStatus = "not_joined";
        row.membershipStatus = "not_joined";
        row.familyOrganizerAccountId = 0;
        row.familyOrganizerEmail = "";
        row.familyGroupKey = "";
        if (row.snapshot) {
          row.snapshot = { ...row.snapshot, member: false, organizer: false, membersCount: 0, members: [] };
        }
      }
    }
    if (previousStatus === "member") {
      const parent = allRows.find((row) =>
        row !== target &&
        (Number(row.accountId) === previousOrganizerId || (previousGroupKey && String(row.familyGroupKey || row.snapshot?.familyGroupKey || "") === previousGroupKey)) &&
        resolveFamilyMembershipStatus(row) === "organizer",
      );
      if (parent) {
        const members = Array.isArray(parent.snapshot?.members) ? parent.snapshot.members : [];
        const remaining = members.filter((member) => {
          const memberId = Number(member?.localAccountId ?? member?.local_account_id) || 0;
          const memberEmail = String(member?.localEmail || member?.local_email || member?.appleId || member?.apple_id || member?.email || "").trim().toLowerCase();
          return !(targetId > 0 && memberId === targetId) && !(targetEmail && memberEmail && memberEmail === targetEmail);
        });
        if (parent.snapshot) {
          parent.snapshot = { ...parent.snapshot, members: remaining, membersCount: remaining.length || Math.max(0, Number(parent.snapshot.membersCount || 0) - 1) };
        }
        parent.familyMembersCount = remaining.length || Math.max(0, Number(parent.familyMembersCount || 0) - 1);
      }
    }
  }
  if (treeRawItems.value.length > 0) {
    treeRawItems.value = [...treeRawItems.value];
    syncTreeVisibleItems();
  }
}
async function refreshSingleAccount(row) {
  const accountId = row?.accountId;
  if (!accountId || !canRefreshRow(row) || isRowBusy(accountId)) return;
  refreshingRows[accountId] = true;
  actionError.value = null;
  try {
    const result = await refreshAccountFamilyStatus(accountId, auth.state.csrfToken);
    if (!viewActive) return;
    applyFamilySnapshot(accountId, result);
    emitApprovalChanged({ source: "family-overview-refresh", accountId });
    ElMessage.success(tt("已刷新 {email} 的家庭共享状态", "Refreshed Family Sharing for {email}", { email: row.email }));
  } catch (error) {
    if (viewActive) { actionError.value = error; }
  } finally {
    delete refreshingRows[accountId];
    if (viewActive) void loadOverview({ silent: true });
  }
}
function canManageFamilyStorageRow(row) {
  const accountId = row?.accountId;
  if (!accountId) return false;
  return Boolean(
    auth.canAccount(accountId, "write_hme_family") ||
      auth.canAccount(accountId, "manage_account"),
  );
}
async function joinSharedStorageForRow(row) {
  const accountId = row?.accountId;
  if (!accountId || !canJoinSharedStorageRow(row) || !canManageFamilyStorageRow(row) || isRowBusy(accountId)) return;
  try {
    await ElMessageBox.confirm(
      tt(
        `确认将 ${row.email || `#${accountId}`} 切换为使用家庭共享 iCloud+ 存储空间吗？该操作会变更 Apple 账户的存储订阅来源。`,
        `Switch ${row.email || `#${accountId}`} to shared Family iCloud+ storage? This changes the Apple account storage source.`,
      ),
      tt("确认切换共享订阅", "Confirm Switch to Shared Storage"),
      {
        type: "warning",
        confirmButtonText: tt("确认切换", "Switch"),
        cancelButtonText: tt("取消", "Cancel"),
      },
    );
  } catch {
    return;
  }
  if (!viewActive || !canManageFamilyStorageRow(row) || isRowBusy(accountId)) return;
  mutatingRows[accountId] = true;
  actionError.value = null;
  try {
    const result = await joinAccountFamilyStorage(accountId, auth.state.csrfToken);
    if (!viewActive) return;
    applyFamilySnapshot(accountId, result);
    emitApprovalChanged({ source: "family-overview-join-shared", accountId });
    ElMessage.success(tt("{email} 已切换使用家庭共享订阅", "{email} switched to shared family storage", { email: row.email }));
  } catch (error) {
    if (viewActive) { actionError.value = error; }
  } finally {
    delete mutatingRows[accountId];
    if (viewActive) void loadOverview({ silent: true });
  }
}
async function enableStorageSharingForRow(row) {
  const accountId = row?.accountId;
  if (!accountId || !canEnableStorageSharingRow(row) || !canManageFamilyStorageRow(row) || isRowBusy(accountId)) return;
  try {
    await ElMessageBox.confirm(
      tt(
        `确认为组织者 ${row.email || `#${accountId}`} 开启家庭 iCloud+ 存储共享吗？开启后家庭成员将共享该主号的 iCloud+ 存储配额。`,
        `Enable family iCloud+ storage sharing for organizer ${row.email || `#${accountId}`}? Family members will share this account's iCloud+ storage quota.`,
      ),
      tt("确认开启存储共享", "Confirm Enable Storage Sharing"),
      {
        type: "warning",
        confirmButtonText: tt("确认开启", "Enable"),
        cancelButtonText: tt("取消", "Cancel"),
      },
    );
  } catch {
    return;
  }
  if (!viewActive || !canManageFamilyStorageRow(row) || isRowBusy(accountId)) return;
  mutatingRows[accountId] = true;
  actionError.value = null;
  try {
    const result = await enableAccountFamilyStorageSharing(accountId, auth.state.csrfToken);
    if (!viewActive) return;
    applyFamilySnapshot(accountId, result);
    emitApprovalChanged({ source: "family-overview-enable-share", accountId });
    ElMessage.success(tt("{email} 已开启家庭 iCloud+ 存储共享", "{email} enabled family iCloud+ storage sharing", { email: row.email }));
  } catch (error) {
    if (viewActive) actionError.value = error;
  } finally {
    delete mutatingRows[accountId];
    if (viewActive) void loadOverview({ silent: true });
  }
}
function openAccountDetail(accountId) { router.push({ name: "account-detail", params: { id: accountId } }); }
function bindViewport() {
  if (typeof window !== "undefined" && typeof window.matchMedia === "function") {
    viewportMediaQuery = window.matchMedia('(max-width: 960px)');
    isMobileViewport.value = viewportMediaQuery.matches;
    viewportMediaQuery.addEventListener?.("change", handleViewportChange);
  }
}
function pauseOverview() {
  viewActive = false;
  viewportMediaQuery?.removeEventListener?.("change", handleViewportChange);
  viewportMediaQuery = null;
  loadGate.invalidate();
  listAbortController?.abort();
  listAbortController = null;
  loading.value = false;
}
onMounted(() => {
  bindViewport();
  void loadOverview();
});
onActivated(() => {
  if (viewActive) return;
  viewActive = true;
  bindViewport();
  void loadOverview({ silent: hasLoadedOnce.value });
});
if (typeof onDeactivated === "function") onDeactivated(pauseOverview);
onBeforeUnmount(() => {
  pauseOverview();
  loadGate.deactivate();
});
</script>

<style scoped>
.family-overview-page { gap: 10px; }
.family-summary-strip { display: grid; grid-template-columns: repeat(auto-fit, minmax(128px, 1fr)); gap: 8px; margin: 0; }
.family-summary-card { padding: 12px 14px; border-radius: 14px; }
.family-summary-card--interactive { cursor: pointer; user-select: none; transition: border-color 0.16s ease, background-color 0.16s ease; }
.family-summary-card--interactive:hover { border-color: color-mix(in srgb, var(--primary) 45%, transparent); }
.family-summary-card--interactive:focus-visible { outline: 2px solid var(--primary); outline-offset: 2px; }
.family-summary-card--interactive.is-active { border-color: var(--primary); background: color-mix(in srgb, var(--primary) 12%, transparent); box-shadow: 0 0 0 1px color-mix(in srgb, var(--primary) 28%, transparent); }
.family-summary-card--interactive.is-active dt { color: var(--primary); font-weight: 600; }
.family-summary-card dt { margin: 0 0 2px; font-size: 12px; color: var(--text-muted); }
.family-summary-card dd { margin: 0; font-size: 17px; font-weight: 700; line-height: 1.25; color: var(--text); }
.family-pool-caliber-bar { margin: 0; padding: 10px 14px; border-radius: 14px; font-size: 12.5px; color: var(--text-muted); }
.family-pool-caliber-bar--meter { display: grid; gap: 6px; }
.family-pool-caliber-bar__text { margin: 0; }
.family-pool-caliber-bar__meter { max-width: 420px; }
.family-filter-bar { display: flex; align-items: center; flex-wrap: wrap; gap: 8px; padding: 11px 14px; border-radius: 14px; }
.family-filter-bar .el-input { flex: 1 1 240px; max-width: 380px; }
.family-filter-bar__role { width: 186px; }
.family-compact-table-panel { height: auto; min-height: 0; flex: 0 0 auto; overflow: hidden; }
.family-identity-row { display: flex; align-items: center; flex-wrap: nowrap; gap: 6px; min-width: 0; max-width: 100%; }
.family-overview-row--disabled { opacity: 0.56; }
.family-identity-row--mobile { flex-wrap: wrap; }
.family-tree-toggle-btn { display: inline-flex; align-items: center; justify-content: center; width: 20px; height: 20px; padding: 0; border: 1px solid var(--border); border-radius: 6px; background: transparent; color: var(--text-secondary); font-size: 11px; line-height: 1; cursor: pointer; flex: 0 0 auto; }
.family-tree-child { position: relative; padding-left: 22px; }
.family-tree-child::before { content: ""; position: absolute; left: 8px; top: -12px; bottom: -12px; width: 0; border-left: 1px solid var(--border); pointer-events: none; }
.family-tree-child--last::before { bottom: 50%; }
.family-tree-child::after { content: ""; position: absolute; left: 8px; top: 50%; width: 10px; height: 0; border-bottom: 1px solid var(--border); pointer-events: none; }
.family-tree-child-card { margin-left: 14px; border-left: 2px solid var(--border); }
.family-members-cell { display: flex; flex-direction: column; gap: 3px; min-width: 0; width: 100%; }
.family-members-cell__head { display: inline-flex; align-items: center; flex-wrap: wrap; gap: 4px; font-size: 12px; line-height: 1.3; }
.family-compact-member-list { list-style: none; margin: 0; padding: 0; display: flex; flex-direction: column; gap: 2px; min-width: 0; width: 100%; }
.family-compact-member-row { display: flex; align-items: center; gap: 6px; padding: 2px 6px; border-radius: 6px; font-size: 11.5px; line-height: 1.28; min-width: 0; max-width: 100%; box-sizing: border-box; background: color-mix(in srgb, var(--text) 5%, transparent); color: var(--text); }
.family-compact-member-row__email { flex: 1 1 auto; min-width: 0; overflow: hidden; text-overflow: ellipsis; white-space: nowrap; font-weight: 500; }
.family-compact-member-row__meta { display: inline-flex; align-items: center; gap: 6px; flex: 0 0 auto; }
.family-compact-member-row__source { flex: 0 0 auto; white-space: nowrap; padding: 1px 5px; border-radius: 4px; font-size: 10.5px; font-weight: 600; }
.family-compact-member-row__source.is-shared { color: var(--el-color-success, #16a34a); background: color-mix(in srgb, var(--el-color-success, #16a34a) 12%, transparent); }
.family-compact-member-row__source.is-personal { color: var(--text-muted); background: color-mix(in srgb, var(--text) 8%, transparent); }
.family-compact-member-row__remain { flex: 0 0 auto; white-space: nowrap; font-variant-numeric: tabular-nums; font-size: 11px; color: var(--text-muted); }
.family-mobile-members-dd { min-width: 0; width: 100%; display: flex; flex-direction: column; gap: 4px; }
.family-compact-member-list--mobile .family-compact-member-row { flex-wrap: wrap; justify-content: space-between; gap: 4px 8px; padding: 5px 8px; }
.family-compact-member-list--mobile .family-compact-member-row__email { flex: 1 1 100%; white-space: normal; overflow-wrap: anywhere; text-overflow: clip; }
.family-storage-cell, .family-checked-cell { display: flex; align-items: center; flex-wrap: wrap; gap: 6px; }
.family-stale-tag { font-weight: 500; }
.family-cell-muted { color: var(--text-muted); }
.family-row-actions { display: inline-flex; align-items: center; gap: 8px; }
.family-overview-page :deep(.mobile-record__actions) { padding-right: 48px; }
@media (max-width: 640px) {
  .family-filter-bar__role { width: 100%; }
  .family-overview-page :deep(.mobile-kv-list > div) { min-width: 0; }
  .family-overview-page :deep(.mobile-kv-list dd) { min-width: 0; overflow-wrap: anywhere; }
}
</style>
