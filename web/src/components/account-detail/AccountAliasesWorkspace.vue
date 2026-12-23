<template>
  <div class="page-stack">
    <section class="section-block lg-crystal-tray" aria-labelledby="aliases-title">
      <SectionHeader
        id="aliases-title"
        data-title="隐私邮箱"
        :title="tt('隐私邮箱', 'Hide My Email')"
        :description="isCustomMailbox
          ? tt('按后缀批量生成或手动登记邮箱地址。', 'Batch-generate or manually register custom domain addresses.')
          : tt('以 Apple 目录为准，导入和核对隐藏邮箱地址，清理远端已不存在的地址，不下载邮件正文或验证码。', 'Syncs Hide My Email addresses with Apple directory without polling mail bodies.')"
      >
        <template #actions>
          <el-button
            v-if="!isCustomMailbox"
            type="primary"
            :icon="Refresh"
            :loading="aliasesSyncLoading"
            :disabled="appleAliasControlsDisabled || appleDisconnectLoading"
            @click="emit('sync-directory')"
          >
            {{ tt("同步地址目录", "Sync Directory") }}
          </el-button>
        </template>
      </SectionHeader>

      <slot name="connection" />

      <div v-if="!isCustomMailbox && aliasSyncSummary" class="apple-session-strip lg-crystal-bar lg-conic-rim">
        <div class="apple-session-strip__summary lg-tabular">
          {{
            tt(
              "上次同步：共 {total}，新建 {created}，已存在 {existing}，Apple 已停用 {inactive}，暂未启用 {disabled}，冲突 {conflict}",
              "Last sync: {total} total · {created} new · {existing} existing · {inactive} Apple-inactive · {disabled} unactivated · {conflict} conflicts",
              {
                total: formatNumber(aliasSyncSummary.total ?? 0),
                created: formatNumber(aliasSyncSummary.createdCount ?? 0),
                existing: formatNumber(aliasSyncSummary.existingCount ?? 0),
                inactive: formatNumber(aliasSyncSummary.inactiveCount ?? 0),
                disabled: formatNumber(aliasSyncSummary.importedDisabledCount ?? 0),
                conflict: formatNumber(aliasSyncSummary.conflictCount ?? 0),
              },
            )
          }}
          <span v-if="aliasSyncSummary.removedCount !== undefined" data-sync-removed="清理 {{ aliasSyncSummary.removedCount }} 个">{{ tt("；清理 {count} 个（本次未读取邮件）", " · {count} cleaned", { count: formatNumber(aliasSyncSummary.removedCount) }) }}</span>
          <span v-if="aliasSyncSummary.directoryWarning">{{ tt("；部分目录核对未完成，未清理缺失地址", " · partial check, skipped cleanup") }}</span>
        </div>
      </div>
    </section>

    <section v-if="!isCustomMailbox" class="section-block alias-creation-row" :class="['lg-crystal-tray']" aria-labelledby="batch-creation-title">
      <AliasCreationPanel
        :account-id="account.id"
        :account-enabled="account.enabled"
        :web-authenticated="webAuthenticated"
        :connection-busy="connectionBusy"
        :csrf-token="csrfToken"
        @busy="(busy) => emit('manual-busy', busy)"
        @operation-busy="(busy) => emit('operation-busy', busy)"
        @change="(job) => emit('creation-change', job)"
      />
    </section>

    <section class="section-block lg-crystal-tray">
      <AccountAliasBatchBar
        v-model:random-alias-count="randomAliasCount"
        v-model:random-alias-error="randomAliasError"
        v-model:alias-query-draft="aliasQueryDraft"
        v-model:alias-enabled-filter="aliasEnabledFilter"
        :account="account"
        :is-custom-mailbox="isCustomMailbox"
        :auto-creation="autoCreation"
        :warmup="warmup"
        :warmup-exempt-loading="warmupExemptLoading"
        :can-manage-warmup="canManageWarmup"
        :auto-creation-loading="autoCreationLoading"
        :auto-creation-toggle-disabled="autoCreationToggleDisabled"
        :auto-creation-status-label="autoCreationStatusLabel"
        :auto-creation-status-type="autoCreationStatusType"
        :random-alias-loading="randomAliasLoading"
        :sync-loading="syncLoading"
        :sync-active="syncActive"
        :loading="loading"
        :has-alias-search="hasAliasSearch"
        :all-aliases-selected="allAliasesSelected"
        :some-aliases-selected="someAliasesSelected"
        :selectable-count="selectableAliases.length"
        :selected-alias-ids="selectedAliasIds"
        :alias-selection-busy="aliasSelectionBusy"
        :mutation-pending="mutationPending"
        :batch-delete-confirming="batchDeleteConfirming"
        :deletion-state="deletionState"
        @toggle-auto-creation="emit('toggle-auto-creation', $event)"
        @toggle-warmup-exempt="emit('toggle-warmup-exempt')"
        @generate-random="emit('generate-random')"
        @apply-search="emit('apply-search')"
        @apply-enabled-filter="emit('apply-enabled-filter')"
        @clear-search="emit('clear-search')"
        @select-all="emit('select-all', $event)"
        @invert-selection="emit('invert-selection')"
        @clear-selection="emit('clear-selection')"
        @delete-selected="emit('delete-selected')"
        @refresh-deletion="emit('refresh-deletion')"
        @acknowledge-deletion="emit('acknowledge-deletion')"
      />

      <div v-if="loading && aliases.length === 0" class="data-panel loading-panel lg-crystal-panel lg-conic-rim">
        <GlassSkeleton variant="table" :rows="6" />
      </div>

      <div v-if="!loading && loadError && aliases.length === 0" class="load-failed">
        <RequestAlert :error="loadError" />
        <el-button :icon="Refresh" @click="emit('reload')">
          {{ tt("重新加载邮箱列表", "Reload Aliases") }}
        </el-button>
      </div>

      <div
        v-if="aliases.length && (!isMobileViewport || pageSize > 100 || pageSize === ALL_PAGE_SIZE)"
        class="data-panel desktop-data-table account-alias-table"
        :class="['lg-crystal-panel', 'lg-conic-rim', { 'desktop-data-table--force': pageSize > 100 || pageSize === ALL_PAGE_SIZE }]"
        :aria-busy="loading"
      >
        <VirtualDataTable
          :columns="localizedColumns"
          :data="aliases"
          row-key="id"
          fill-height
          :row-height="64"
          :loading="loading"
        >
          <template #header-cell="{ column }">
            <el-checkbox
              v-if="column.key === 'selection'"
              :model-value="allAliasesSelected"
              :indeterminate="someAliasesSelected"
              :disabled="!selectableAliases.length || aliasSelectionBusy"
              :aria-label="tt('勾选本页隐私邮箱', 'Select aliases on page')"
              @change="emit('select-all', $event)"
            />
            <template v-else>{{ column.title }}</template>
          </template>
          <template #cell="{ column, rowData: row }">
            <el-checkbox
              v-if="column.key === 'selection'"
              :model-value="selectedAliasIds.includes(row.id)"
              :data-selection-id="row.id"
              :data-selection-disabled="isAliasConfirmationPending(row) || aliasSelectionBusy"
              :disabled="isAliasConfirmationPending(row) || aliasSelectionBusy"
              :aria-label="tt('勾选 {addr}', 'Select {addr}', { addr: row.address })"
              @change="emit('select-row', row, $event)"
            />
            <template v-else-if="column.key === 'address'">
              <div class="primary-stack">
                <div class="alias-address-line">
                  <strong class="alias-address-text" :title="row.address">{{ row.address }}</strong>
                  <CopyFeedbackButton
                    :text="row.address"
                    :label="tt('复制', 'Copy')"
                    :copied-label="tt('已复制', 'Copied')"
                    :aria-label="`${tt('复制', 'Copy')} ${row.address}`"
                  />
                </div>
                <small :class="row.label ? 'alias-note-text' : 'alias-note-placeholder'" :title="row.label || undefined">
                  {{ row.label || tt("未填写用途备注", "No note") }}
                </small>
              </div>
            </template>
            <template v-else-if="column.key === 'group'">
              <el-select
                class="alias-group-select"
                :model-value="row.groupId == null ? '' : String(row.groupId)"
                :loading="groupsLoading || Boolean(groupMoveLoading[row.id])"
                :disabled="groupsLoading || isAliasActionBusy(row)"
                :placeholder="tt('未分组', 'Ungrouped')"
                :aria-label="tt('选择隐私邮箱分组', 'Select alias group')"
                @change="emit('move-group', row, $event)"
              >
                <el-option :label="tt('未分组', 'Ungrouped')" value="" />
                <el-option v-for="group in groups" :key="group.id" :label="group.name" :value="String(group.id)" />
              </el-select>
            </template>
            <template v-else-if="column.key === 'latestReceivedAt'">
              <span v-if="row.latestReceivedAt" class="lg-tabular" style="white-space: nowrap">{{ formatTime(row.latestReceivedAt) }}</span>
              <span v-else class="muted-text" style="white-space: nowrap">{{ tt("暂无收件", "No mail yet") }}</span>
            </template>
            <template v-else-if="column.key === 'syncStatus'">
              <el-tag v-if="isAliasConfirmationPending(row)" type="warning" effect="plain" size="small" disable-transitions>
                {{ tt("等待目录确认", "Confirming") }}
              </el-tag>
              <el-tag v-else-if="!row.accountEnabled && row.configuredEnabled" type="info" effect="plain" size="small" disable-transitions>
                {{ tt("随主号暂停", "Paused with Account") }}
              </el-tag>
              <SyncStatus v-else :item="row" details />
            </template>
            <template v-else-if="column.key === 'enabled'">
              <el-switch
                v-if="row.accountEnabled && !isAliasConfirmationPending(row)"
                :model-value="row.configuredEnabled"
                :loading="Boolean(toggleLoading[row.id])"
                :disabled="isAliasActionBusy(row)"
                :aria-label="tt('启用隐私邮箱 {addr}', 'Toggle alias {addr}', { addr: row.address })"
                @change="(enabled) => emit('toggle-alias', row, enabled)"
              />
              <span v-else-if="!row.configuredEnabled" class="muted-text">{{ tt("已停用", "Disabled") }}</span>
            </template>
            <template v-else-if="column.key === 'actions'">
              <div class="icon-action-row">
                <template v-if="!isAliasConfirmationPending(row)">
                  <el-button size="small" type="primary" plain :icon="Message" :disabled="isAliasActionBusy(row)" @click="emit('open-inbox', row)">
                    {{ tt("邮件", "Mail") }}
                  </el-button>
                  <el-button size="small" :icon="CopyDocument" :loading="Boolean(copyLoading[`${row.id}:otp`])" :disabled="isAliasActionBusy(row)" @click="copyAliasCredentials(row, ALIAS_EXPORT_OTP)">
                    {{ tt("取码", "OTP") }}
                  </el-button>
                  <el-button v-if="isAliasV2(row)" size="small" :icon="CopyDocument" :loading="Boolean(copyLoading[`${row.id}:imap`])" :disabled="isAliasActionBusy(row)" @click="copyAliasCredentials(row, ALIAS_EXPORT_IMAP)">
                    IMAP
                  </el-button>
                  <el-button v-else-if="isLegacyDirectLinkAvailable(row)" size="small" :icon="CopyDocument" :loading="Boolean(copyLoading[`${row.id}:legacy-link`])" :disabled="isAliasActionBusy(row)" @click="emit('copy-legacy-link', row)">
                    {{ tt("旧直达", "Link") }}
                  </el-button>
                  <el-tooltip :content="localizedRotationLabel(row)" placement="top">
                    <el-button
                      :icon="Key"
                      circle
                      :loading="Boolean(rotateLoading[row.id])"
                      :disabled="isAliasActionBusy(row)"
                      :aria-label="`${localizedRotationLabel(row)}: ${row.address}`"
                      @click="emit('rotate-key', row)"
                    />
                  </el-tooltip>
                  <el-tooltip :content="deleteTooltipText" placement="top">
                    <el-button
                      type="danger"
                      plain
                      :icon="Delete"
                      circle
                      :loading="Boolean(deleteLoading[row.id])"
                      :disabled="isAliasActionBusy(row)"
                      :aria-label="`${deleteTooltipText} ${row.address}`"
                      @click="emit('remove-alias', row)"
                    />
                  </el-tooltip>
                </template>
                <el-dropdown v-if="canEditAliasNote(row)" trigger="click">
                  <el-button size="small" link type="primary" :icon="MoreFilled" :disabled="isAliasActionBusy(row) || noteSaving">
                    {{ tt("更多", "More") }}
                  </el-button>
                  <template #dropdown>
                    <el-dropdown-menu>
                      <el-dropdown-item :icon="EditPen" :disabled="isAliasActionBusy(row) || noteSaving" @click="openEditNoteDialog(row)">
                        {{ tt("编辑备注", "Edit Note") }}
                      </el-dropdown-item>
                    </el-dropdown-menu>
                  </template>
                </el-dropdown>
              </div>
            </template>
          </template>
        </VirtualDataTable>
      </div>

      <template v-if="isMobileViewport">
        <div v-if="aliases.length && pageSize > ALL_PAGE_SIZE && pageSize <= 100" class="mobile-record-list" :aria-busy="loading">
          <article v-for="alias in aliases" :key="alias.id" class="mobile-record lg-crystal-subrow">
            <header class="mobile-record__header">
              <el-checkbox
                v-if="!isCustomMailbox"
                :model-value="selectedAliasIds.includes(alias.id)"
                :data-selection-id="alias.id"
                :data-selection-disabled="isAliasConfirmationPending(alias) || aliasSelectionBusy"
                :disabled="isAliasConfirmationPending(alias) || aliasSelectionBusy"
                :aria-label="tt('勾选 {addr}', 'Select {addr}', { addr: alias.address })"
                @change="emit('select-row', alias, $event)"
              />
              <div class="primary-stack">
                <strong>{{ alias.address }}</strong>
                <small :class="alias.label ? 'alias-note-text' : 'alias-note-placeholder'" :title="alias.label || undefined">
                  {{ alias.label || tt("未填写用途备注", "No note") }}
                </small>
              </div>
              <el-tag v-if="isAliasConfirmationPending(alias)" type="warning" effect="plain" size="small">{{ tt("等待目录确认", "Confirming") }}</el-tag>
              <el-tag v-else-if="!alias.accountEnabled && alias.configuredEnabled" type="info" effect="plain" size="small">{{ tt("随主号暂停", "Paused with Account") }}</el-tag>
              <SyncStatus v-else :item="alias" details />
            </header>
            <dl class="mobile-kv-list">
              <div>
                <dt>{{ tt("最新邮件", "Latest Mail") }}</dt>
                <dd class="lg-tabular">{{ alias.latestReceivedAt ? formatTime(alias.latestReceivedAt) : tt("暂无收件", "No mail yet") }}</dd>
              </div>
              <div>
                <dt>{{ tt("分组", "Group") }}</dt>
                <dd>
                  <el-select
                    class="mobile-alias-group-select"
                    :model-value="alias.groupId == null ? '' : String(alias.groupId)"
                    :loading="groupsLoading || Boolean(groupMoveLoading[alias.id])"
                    :disabled="groupsLoading || isAliasActionBusy(alias)"
                    :placeholder="tt('未分组', 'Ungrouped')"
                    :aria-label="tt('选择隐私邮箱分组', 'Select alias group')"
                    @change="emit('move-group', alias, $event)"
                  >
                    <el-option :label="tt('未分组', 'Ungrouped')" value="" />
                    <el-option v-for="group in groups" :key="group.id" :label="group.name" :value="String(group.id)" />
                  </el-select>
                </dd>
              </div>
              <div v-if="!alias.accountEnabled || !isAliasConfirmationPending(alias)">
                <dt>{{ tt("启用", "Enabled") }}</dt>
                <dd>
                  <el-switch
                    v-if="alias.accountEnabled && !isAliasConfirmationPending(alias)"
                    :model-value="alias.configuredEnabled"
                    :loading="Boolean(toggleLoading[alias.id])"
                    :disabled="isAliasActionBusy(alias)"
                    :aria-label="tt('启用隐私邮箱 {addr}', 'Toggle alias {addr}', { addr: alias.address })"
                    @change="(enabled) => emit('toggle-alias', alias, enabled)"
                  />
                  <span v-else>{{ alias.configuredEnabled ? tt("随主号暂停", "Paused with Account") : tt("已停用", "Disabled") }}</span>
                </dd>
              </div>
            </dl>
            <footer v-if="!isAliasConfirmationPending(alias)" class="mobile-record__actions mobile-record__actions--three">
              <el-button type="primary" plain :icon="Message" :disabled="isAliasActionBusy(alias)" @click="emit('open-inbox', alias)">
                {{ tt("查看邮件", "View Mail") }}
              </el-button>
              <el-button :icon="CopyDocument" :loading="Boolean(copyLoading[`${alias.id}:otp`])" :disabled="isAliasActionBusy(alias)" @click="copyAliasCredentials(alias, ALIAS_EXPORT_OTP)">
                {{ tt("复制取码格式", "Copy OTP Format") }}
              </el-button>
              <el-button v-if="isAliasV2(alias)" :icon="CopyDocument" :loading="Boolean(copyLoading[`${alias.id}:imap`])" :disabled="isAliasActionBusy(alias)" @click="copyAliasCredentials(alias, ALIAS_EXPORT_IMAP)">
                {{ tt("复制 IMAP", "Copy IMAP") }}
              </el-button>
              <el-button v-else-if="isLegacyDirectLinkAvailable(alias)" :icon="CopyDocument" :loading="Boolean(copyLoading[`${alias.id}:legacy-link`])" :disabled="isAliasActionBusy(alias)" @click="emit('copy-legacy-link', alias)">
                {{ tt("复制直达链接", "Copy Direct Link") }}
              </el-button>
              <el-button v-if="canEditAliasNote(alias)" :icon="EditPen" :disabled="isAliasActionBusy(alias) || noteSaving" @click="openEditNoteDialog(alias)">
                {{ tt("编辑备注", "Edit Note") }}
              </el-button>
              <el-button :icon="Key" :loading="Boolean(rotateLoading[alias.id])" :disabled="isAliasActionBusy(alias)" @click="emit('rotate-key', alias)">
                {{ localizedRotationLabel(alias) }}
              </el-button>
              <el-button type="danger" plain :icon="Delete" :loading="Boolean(deleteLoading[alias.id])" :disabled="isAliasActionBusy(alias)" @click="emit('remove-alias', alias)">
                {{ tt("永久删除", "Delete") }}
              </el-button>
            </footer>
          </article>
        </div>
      </template>

      <EmptyState
        v-if="!loading && !loadError && aliases.length === 0"
        class="empty-state--compact"
        level="h3"
        :title="appliedAliasQuery
          ? tt('没有匹配的隐私邮箱', 'No matching aliases')
          : isCustomMailbox
            ? tt('尚未生成邮箱', 'No addresses generated yet')
            : tt('尚未登记隐私邮箱', 'No Hide My Email aliases yet')"
        :description="appliedAliasQuery
          ? tt('请尝试其他关键词，或清空搜索查看全部。', 'Try another keyword or clear filters.')
          : isCustomMailbox
            ? tt('输入生成数量批量创建，或在下方手动登记地址。', 'Generate a batch above or register an address manually below.')
            : tt('点击上方同步目录或开始创建隐私邮箱。', 'Sync the Apple directory or create new aliases above.')"
      >
        <el-button v-if="appliedAliasQuery" :icon="RefreshLeft" @click="emit('clear-search')">
          {{ tt("清空搜索", "Clear Search") }}
        </el-button>
      </EmptyState>

      <ListPagination
        :page="currentPage"
        :page-size="pageSize"
        :total="total"
        :loading="loading"
        :aria-label="tt('主号隐私邮箱列表分页', 'Account aliases pagination')"
        @change="handlePageChange"
        @size-change="handlePageSizeChange"
      />

      <component :is="isCustomMailbox ? 'div' : 'details'" :class="['lg-crystal-panel', 'lg-conic-rim', isCustomMailbox ? 'manual-alias-panel' : 'settings-disclosure manual-alias-panel']">
        <summary v-if="!isCustomMailbox">{{ tt("手动登记已有转发地址（兼容模式）", "Register Existing Forwarded Address (Legacy)") }}</summary>
        <el-form
          ref="innerAliasFormRef"
          class="inline-alias-form"
          :model="aliasForm"
          :rules="localizedAliasRules"
          label-position="top"
          :disabled="createLoading"
          @submit.prevent="emit('add-alias')"
        >
          <RequestAlert v-if="aliasFormError" class="form-span" :error="aliasFormError" closable @close="aliasFormError = null" />
          <el-form-item :label="isCustomMailbox ? tt('邮箱地址', 'Email Address') : tt('已存在的隐私邮箱地址', 'Existing Hide My Email Address')" prop="address">
            <el-input
              v-model="aliasForm.address"
              type="email"
              :placeholder="isCustomMailbox ? 'user@example.com' : 'random@icloud.com'"
              autocomplete="off"
            />
          </el-form-item>
          <el-form-item :label="tt('用途备注', 'Note')" prop="label">
            <el-input
              v-model="aliasForm.label"
              maxlength="120"
              show-word-limit
              :placeholder="tt('例如：登录验证码', 'e.g. Sign-in OTP')"
              autocomplete="off"
            />
          </el-form-item>
          <el-button class="inline-alias-form__submit" native-type="submit" type="primary" :icon="Plus" :loading="createLoading">
            {{ isCustomMailbox ? tt("添加并签发凭证", "Add & Issue Credentials") : tt("登记并签发凭证", "Register & Issue Credentials") }}
          </el-button>
        </el-form>
      </component>
    </section>

    <AliasNoteEditDialog
      v-model="noteDialogVisible"
      v-model:draft="noteDraft"
      :alias="editingNoteAlias"
      :saving="noteSaving"
      :error="noteError"
      @save="saveAliasNote"
    />
  </div>
</template>

<script setup>
import {
  CopyDocument,
  Delete,
  EditPen,
  Key,
  Message,
  MoreFilled,
  Plus,
  Refresh,
  RefreshLeft,
} from "@element-plus/icons-vue";
import { computed, ref } from "vue";

import {
  aliasRotationLabel,
  isAliasConfirmationPending,
  isAliasV2,
  isLegacyDirectLinkAvailable,
  useAliasNoteEditor,
} from "../../composables/account-detail/useAccountAliases.js";
import * as i18nMod from "../../i18n/index.js";
import { useAuth } from "../../stores/auth.js";
import { ALIAS_EXPORT_IMAP, ALIAS_EXPORT_OTP } from "../../utils/aliasExport.js";
import { formatNumber, formatTime } from "../../utils/format.js";
import { ALL_PAGE_SIZE } from "../../utils/pagination.js";
import AliasCreationPanel from "../AliasCreationPanel.vue";
import EmptyState from "../EmptyState.vue";
import CopyFeedbackButton from "../common/CopyFeedbackButton.vue";
import GlassSkeleton from "../common/GlassSkeleton.vue";
import ListPagination from "../ListPagination.vue";
import RequestAlert from "../RequestAlert.vue";
import SectionHeader from "../SectionHeader.vue";
import SyncStatus from "../SyncStatus.vue";
import VirtualDataTable from "../VirtualDataTable.vue";
import AliasNoteEditDialog from "../aliases/AliasNoteEditDialog.vue";
import AccountAliasBatchBar from "./AccountAliasBatchBar.vue";

const _i18n = typeof i18nMod !== "undefined" && typeof i18nMod.useI18n === "function" ? i18nMod.useI18n() : null;
const isEn = computed(() => Boolean(_i18n?.isEn?.value ?? _i18n?.isEnglish?.value));
const tt = (zh, en, params = {}) => (_i18n ? _i18n.tt(zh, en, params) : String(zh || "").replace(/\{(\w+)\}/g, (_, k) => params[k] ?? ""));

const randomAliasCount = defineModel("randomAliasCount", { type: Number, default: 1 });
const randomAliasError = defineModel("randomAliasError", { default: null });
const aliasQueryDraft = defineModel("aliasQueryDraft", { type: String, default: "" });
const aliasEnabledFilter = defineModel("aliasEnabledFilter", { type: String, default: "" });
const aliasFormError = defineModel("aliasFormError", { default: null });

const workspaceComponentProps = defineProps({
  account: { type: Object, required: true },
  isCustomMailbox: { type: Boolean, default: false },
  csrfToken: { type: String, default: "" },
  webAuthenticated: { type: Boolean, default: false },
  connectionBusy: { type: Boolean, default: false },
  aliasesSyncLoading: { type: Boolean, default: false },
  appleAliasControlsDisabled: { type: Boolean, default: false },
  appleDisconnectLoading: { type: Boolean, default: false },
  aliasSyncSummary: { type: Object, default: null },
  autoCreation: { type: Object, default: null },
  warmup: { type: Object, default: null },
  warmupExemptLoading: { type: Boolean, default: false },
  canManageWarmup: { type: Boolean, default: false },
  autoCreationLoading: { type: Boolean, default: false },
  autoCreationToggleDisabled: { type: Boolean, default: false },
  autoCreationStatusLabel: { type: Function, required: true },
  autoCreationStatusType: { type: Function, required: true },
  randomAliasLoading: { type: Boolean, default: false },
  syncLoading: { type: Boolean, default: false },
  syncActive: { type: Boolean, default: false },
  loading: { type: Boolean, default: false },
  loadError: { default: null },
  isMobileViewport: { type: Boolean, default: false },
  aliases: { type: Array, default: () => [] },
  visibleAliasColumns: { type: Array, default: () => [] },
  currentPage: { type: Number, default: 1 },
  pageSize: { type: Number, default: 50 },
  total: { type: Number, default: 0 },
  appliedAliasQuery: { type: String, default: "" },
  hasAliasSearch: { type: Boolean, default: false },
  selectableAliases: { type: Array, default: () => [] },
  selectedAliasIds: { type: Array, default: () => [] },
  allAliasesSelected: { type: Boolean, default: false },
  someAliasesSelected: { type: Boolean, default: false },
  aliasSelectionBusy: { type: Boolean, default: false },
  mutationPending: { type: Boolean, default: false },
  batchDeleteConfirming: { type: Boolean, default: false },
  deletionState: { type: Object, required: true },
  groups: { type: Array, default: () => [] },
  groupsLoading: { type: Boolean, default: false },
  groupMoveLoading: { type: Object, required: true },
  copyLoading: { type: Object, required: true },
  toggleLoading: { type: Object, required: true },
  rotateLoading: { type: Object, required: true },
  deleteLoading: { type: Object, required: true },
  isAliasActionBusy: { type: Function, required: true },
  aliasForm: { type: Object, required: true },
  createLoading: { type: Boolean, default: false },
});

const emit = defineEmits([
  "sync-directory", "manual-busy", "operation-busy", "creation-change", "toggle-auto-creation",
  "toggle-warmup-exempt", "generate-random", "apply-search", "apply-enabled-filter", "clear-search", "select-all",
  "select-row", "invert-selection", "clear-selection", "delete-selected", "refresh-deletion",
  "acknowledge-deletion", "reload", "page-change", "page-size-change", "move-group",
  "toggle-alias", "open-inbox", "copy-credentials", "copy-legacy-link", "rotate-key",
  "remove-alias", "add-alias", "alias-updated",
]);

const workspaceAuth = useAuth();
const innerAliasFormRef = ref(null);

const COLUMN_TITLES = computed(() => ({
  selection: "",
  address: tt("隐私邮箱", "Hide My Email"),
  group: tt("分组", "Group"),
  latestReceivedAt: tt("最新邮件", "Latest Mail"),
  syncStatus: tt("同步状态", "Sync Status"),
  enabled: tt("启用", "Enabled"),
  actions: tt("复制 / 操作", "Copy / Actions"),
}));

const localizedColumns = computed(() =>
  workspaceComponentProps.visibleAliasColumns.map((col) => ({
    ...col,
    title: Object.prototype.hasOwnProperty.call(COLUMN_TITLES.value, col.key)
      ? COLUMN_TITLES.value[col.key]
      : col.title,
  })),
);

const deleteTooltipText = computed(() =>
  workspaceComponentProps.isCustomMailbox
    ? tt("从本地永久删除邮箱", "Delete address permanently")
    : tt("从 iCloud 永久删除隐私邮箱", "Delete permanently from iCloud"),
);

function localizedRotationLabel(row) {
  const raw = aliasRotationLabel(row);
  return row?.credentialMode === "v2"
    ? tt("轮换整套凭证", "Rotate All Credentials")
    : tt(raw || "轮换 API Key", "Rotate API Key");
}

const localizedAliasRules = computed(() => ({
  address: [
    {
      validator: (_, value, callback) => {
        const normalized = String(value || "").trim();
        if (!normalized) {
          callback(new Error(tt("请填写隐私邮箱地址", "Please enter an email address")));
          return;
        }
        if (!/^[^\s@]+@[^\s@]+\.[^\s@]+$/.test(normalized)) {
          callback(new Error(tt("邮箱地址格式不正确", "Invalid email address format")));
          return;
        }
        callback();
      },
      trigger: ["blur", "change"],
    },
  ],
  label: [
    {
      validator: (_, value, callback) => {
        if (Array.from(String(value || "")).length > 120) {
          callback(new Error(tt("用途备注不能超过 120 个字符", "Note cannot exceed 120 characters")));
          return;
        }
        callback();
      },
      trigger: "blur",
    },
  ],
}));

function canEditAliasNote(alias) {
  if (!alias?.id) return false;
  const targetAccountId = alias.accountId ?? workspaceComponentProps.account?.id;
  if (!workspaceAuth.state.username || !workspaceAuth.state.csrfToken) {
    return Boolean(workspaceComponentProps.csrfToken);
  }
  return (
    workspaceAuth.canAccount(targetAccountId, "manage_account") ||
    workspaceAuth.canAccount(targetAccountId, "write_hme_family")
  );
}

const {
  noteDialogVisible,
  editingNoteAlias,
  noteDraft,
  noteSaving,
  noteError,
  openEditNoteDialog,
  saveAliasNote,
} = useAliasNoteEditor({
  getCsrfToken: () => workspaceComponentProps.csrfToken || workspaceAuth.state.csrfToken,
  canEditAlias: canEditAliasNote,
  onUpdated: (updated, target) => {
    const row = workspaceComponentProps.aliases.find((item) => item.id === updated.id) || target;
    if (row && typeof row === "object") Object.assign(row, updated);
    emit("alias-updated", updated);
  },
});

function copyAliasCredentials(alias, format) { emit("copy-credentials", alias, format); }
function handlePageChange(page) { emit("page-change", page); }
function handlePageSizeChange(size) { emit("page-size-change", size); }

defineExpose({
  validate: () => innerAliasFormRef.value?.validate?.(),
  resetFields: () => innerAliasFormRef.value?.resetFields?.(),
});
</script>

<style scoped>
.section-block.lg-crystal-tray { background: transparent; border-color: transparent; box-shadow: none; padding: 0; }
.apple-session-strip { padding: 10px 14px; border-radius: 12px; }
.manual-alias-panel { padding: 14px 16px; border-radius: 16px; }
.alias-creation-row { min-width: 0; }
.apple-session-strip__summary { font-variant-numeric: tabular-nums lining-nums; }
.alias-group-select { width: 132px; }
.primary-stack { width: 100%; flex: 1 1 auto; min-width: 0; }
.alias-address-line { display: flex; align-items: center; justify-content: space-between; gap: 8px; width: 100%; min-width: 0; }
.alias-address-text { flex: 1 1 auto; min-width: 0; overflow: hidden; text-overflow: ellipsis; white-space: nowrap; }
.alias-address-line :deep(.lg-copy-btn) { flex-shrink: 0; }
.alias-note-text { color: var(--text-secondary); font-weight: 500; }
.alias-note-placeholder { color: var(--text-muted); }
.mobile-alias-group-select { min-width: 150px; }
@media (max-width: 720px) {
  .alias-creation-row :deep(.creation-job-panel__controls) { justify-content: flex-start; }
}
</style>
