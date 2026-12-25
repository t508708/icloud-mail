<template>
  <section class="page-stack unattributed-panel lg-tabular lg-tabular-nums" :aria-label="t('inboxSec.unattributed.regionAria', {}, '待归属邮件分拣队列')">
    <div class="unattributed-panel__toolbar lg-crystal-bar lg-conic-rim">
      <div class="unattributed-panel__copy">
        <h3>{{ t("inboxSec.unattributed.title", {}, "待归属邮件分拣") }}</h3>
        <p class="field-help">
          {{ t("inboxSec.unattributed.desc", {}, "转发头缺失未能自动匹配隐私邮箱的邮件，可下载原信核对后人工归属或丢弃。") }}
        </p>
      </div>
      <div class="unattributed-panel__actions lg-tabular tabular-nums">
        <el-select
          v-model="statusFilter"
          size="small"
          class="unattributed-panel__status-select"
          :aria-label="t('inboxSec.unattributed.statusFilterAria', {}, '筛选状态')"
          @change="loadUnattributed"
        >
          <el-option :label="t('inboxSec.unattributed.statusPending', {}, '待处理')" value="pending" />
          <el-option :label="t('inboxSec.unattributed.statusAssigned', {}, '已归属')" value="assigned" />
          <el-option :label="t('inboxSec.unattributed.statusDiscarded', {}, '已丢弃')" value="discarded" />
          <el-option :label="t('inboxSec.unattributed.statusAll', {}, '全部状态')" value="all" />
        </el-select>

        <el-select
          v-model="sortField"
          size="small"
          class="unattributed-panel__sort-select"
          :aria-label="t('inboxSec.unattributed.sortFieldAria', {}, '排序字段')"
          @change="handleSortChange"
        >
          <el-option :label="t('inboxSec.unattributed.sortReceivedAt', {}, '按收件时间')" value="received_at" />
          <el-option :label="t('inboxSec.unattributed.sortId', {}, '按 ID')" value="id" />
          <el-option :label="t('inboxSec.unattributed.sortStatus', {}, '按状态')" value="status" />
        </el-select>

        <el-button
          size="small"
          plain
          :aria-label="t('inboxSec.unattributed.toggleOrderAria', {}, '切换升降序')"
          @click="toggleSortOrder"
        >
          {{ sortOrder === "asc" ? t("inboxSec.unattributed.orderAsc", {}, "升序 ↑") : t("inboxSec.unattributed.orderDesc", {}, "降序 ↓") }}
        </el-button>

        <el-tag v-if="!canManageAnyUnattributed" type="info" effect="plain">
          {{ t("inboxSec.unattributed.readOnlyMode", {}, "只读模式") }}
        </el-tag>
        <el-tag :type="pendingCount > 0 ? 'warning' : 'success'" effect="plain">
          {{ t("inboxSec.unattributed.pendingBadge", { count: formatNum(pendingCount) }, `待处理 ${pendingCount} 封`) }}
        </el-tag>
        <el-button size="small" :icon="Refresh" :loading="loading" @click="loadUnattributed">
          {{ t("inboxSec.unattributed.refreshBtn", {}, "刷新") }}
        </el-button>
      </div>
    </div>

    <RequestAlert v-if="error" :error="error" closable @close="error = null" />

    <div v-if="loading && sortedMessages.length === 0" class="data-panel loading-panel lg-crystal-panel lg-conic-rim">
      <el-skeleton :rows="5" animated role="status" :aria-label="t('inboxSec.unattributed.loadingAria', {}, '正在加载待归属邮件')" />
    </div>

    <div v-else-if="sortedMessages.length === 0" class="unattributed-empty-workspace lg-crystal-tray">
      <EmptyState
        class="empty-state--compact unattributed-empty-compact lg-crystal-card lg-conic-rim"
        :title="t('inboxSec.unattributed.emptyTitle', {}, tt('暂无待归属邮件', 'No Pending Unattributed Mail'))"
        :description="t('inboxSec.unattributed.emptyDesc', {}, tt('所有入站邮件均已自动匹配至对应隐私邮箱。', 'All inbound emails matched their privacy aliases automatically.'))"
      />

      <div class="unattributed-posture-grid" role="region" :aria-label="tt('入站自动归属分拣态势', 'Inbound Auto-Attribution Posture')">
        <article class="data-panel unattributed-posture-card lg-crystal-card lg-conic-rim">
          <span class="unattributed-posture-card__eyebrow">{{ tt("当前待人工分拣", "Pending Manual Triage") }}</span>
          <strong class="unattributed-posture-card__value">{{ tt(`${formatNum(pendingCount)} 封 · 自动路由正常`, `${formatNum(pendingCount)} Pending · Auto-Routing Healthy`) }}</strong>
          <p class="unattributed-posture-card__desc">{{ tt("入站投递队列无积压，已匹配邮件均实时写入对应隐私邮箱。", "Zero queue backlog; matched inbound mail routes to target aliases in real time.") }}</p>
        </article>
        <article class="data-panel unattributed-posture-card lg-crystal-card lg-conic-rim">
          <span class="unattributed-posture-card__eyebrow">{{ tt("信头匹配链路", "Header Matching Chain") }}</span>
          <strong class="unattributed-posture-card__value">{{ tt("To / Delivered-To / X-Original-To 实时生效", "To / Delivered-To / X-Original-To Active") }}</strong>
          <p class="unattributed-posture-card__desc">{{ tt("自动解析多级转发信头与 +tag 子地址标签并关联主号。", "Automatically resolves multi-hop forwarding headers and +tag subaddresses.") }}</p>
        </article>
        <article class="data-panel unattributed-posture-card lg-crystal-card lg-conic-rim">
          <span class="unattributed-posture-card__eyebrow">{{ tt("人工兜底流程", "Manual Fallback Flow") }}</span>
          <strong class="unattributed-posture-card__value">{{ tt("原信核对 → 指定隐私邮箱或丢弃", "Inspect Raw .eml → Assign Alias or Discard") }}</strong>
          <p class="unattributed-posture-card__desc">{{ tt("仅转发头缺失的异常入站信件进入本队列供下载核对。", "Only messages missing forwarding headers land here for .eml inspection.") }}</p>
        </article>
      </div>

      <section class="data-panel unattributed-history-panel lg-crystal-panel lg-conic-rim" :aria-label="tt('最近分拣记录', 'Recent Triage History')">
        <header class="unattributed-history-panel__head">
          <div class="unattributed-history-panel__title-wrap">
            <h4>{{ tt("最近分拣记录", "Recent Triage History") }}</h4>
            <span class="field-help">{{ tt("最近已归属 / 已丢弃处理流水（最多 5 条）", "Latest 5 assigned or discarded triage records") }}</span>
          </div>
          <el-button v-if="statusFilter !== 'all'" size="small" plain @click="viewAllStatuses">
            {{ tt("查看全部状态", "View All Statuses") }}
          </el-button>
        </header>

        <el-table v-if="recentHistory.length > 0" :data="recentHistory" size="small" border style="width: 100%">
          <el-table-column prop="id" :label="t('inboxSec.unattributed.colId', {}, 'ID')" width="76" />
          <el-table-column :label="t('inboxSec.unattributed.colSender', {}, '发件人')" min-width="170">
            <template #default="{ row }">{{ safeDecodeAddr(row.from_addr) || "-" }}</template>
          </el-table-column>
          <el-table-column prop="subject" :label="t('inboxSec.unattributed.colSubject', {}, '主题')" min-width="200">
            <template #default="{ row }">{{ row.subject || t("inboxSec.unattributed.noSubject", {}, "（无主题）") }}</template>
          </el-table-column>
          <el-table-column :label="t('inboxSec.unattributed.colStatus', {}, '状态')" width="100">
            <template #default="{ row }">
              <el-tag size="small" :type="statusTagType(row.status)" effect="plain">{{ statusLabel(row.status) }}</el-tag>
            </template>
          </el-table-column>
          <el-table-column :label="t('inboxSec.unattributed.colReceivedAt', {}, '收件时间')" width="175">
            <template #default="{ row }">{{ row.received_at ? formatTime(row.received_at, { seconds: true }) : "-" }}</template>
          </el-table-column>
        </el-table>

        <div v-else class="unattributed-triage-guide">
          <ol class="unattributed-triage-steps">
            <li class="lg-crystal-subrow">
              <strong>{{ tt("1. 下载原信核对信头", "1. Download Raw .eml & Check Headers") }}</strong>
              <span>{{ tt("查看 Received / To / X-Original-To 确认原始收件地址。", "Inspect Received / To / X-Original-To to confirm intended recipient.") }}</span>
            </li>
            <li class="lg-crystal-subrow">
              <strong>{{ tt("2. 指定隐私邮箱人工归属", "2. Assign to Target Privacy Alias") }}</strong>
              <span>{{ tt("检索有权限的目标主号与隐私邮箱完成补录投递。", "Select the managed parent account and privacy alias to deliver.") }}</span>
            </li>
            <li class="lg-crystal-subrow">
              <strong>{{ tt("3. 无效信件一键丢弃", "3. Discard Invalid or Spam Mail") }}</strong>
              <span>{{ tt("确认无需归档的扫描或误投信件可直接丢弃清理。", "Purge noise probes or misrouted spam to keep the queue clean.") }}</span>
            </li>
          </ol>
          <div v-if="statusFilter !== 'all'" class="unattributed-triage-guide__cta">
            <el-button size="small" type="primary" plain @click="viewAllStatuses">
              {{ tt("查看全部状态", "View All Statuses") }}
            </el-button>
          </div>
        </div>
      </section>
    </div>

    <div v-else class="data-panel unattributed-panel__table-wrap lg-crystal-panel lg-conic-rim">
      <el-table :data="sortedMessages" size="small" border style="width: 100%">
        <el-table-column prop="id" :label="t('inboxSec.unattributed.colId', {}, 'ID')" width="76" />
        <el-table-column :label="t('inboxSec.unattributed.colSender', {}, '发件人')" min-width="180">
          <template #default="{ row }">{{ safeDecodeAddr(row.from_addr) || "-" }}</template>
        </el-table-column>
        <el-table-column prop="subject" :label="t('inboxSec.unattributed.colSubject', {}, '主题')" min-width="210">
          <template #default="{ row }">{{ row.subject || t("inboxSec.unattributed.noSubject", {}, "（无主题）") }}</template>
        </el-table-column>
        <el-table-column :label="t('inboxSec.unattributed.colStatus', {}, '状态')" width="96">
          <template #default="{ row }">
            <el-tag size="small" :type="statusTagType(row.status)" effect="plain">
              {{ statusLabel(row.status) }}
            </el-tag>
          </template>
        </el-table-column>
        <el-table-column :label="t('inboxSec.unattributed.colReceivedAt', {}, '收件时间')" width="175">
          <template #default="{ row }">
            {{ row.received_at ? formatTime(row.received_at, { seconds: true }) : "-" }}
          </template>
        </el-table-column>
        <el-table-column :label="t('inboxSec.unattributed.colActions', {}, '操作')" width="270" :fixed="isNarrowViewport ? false : 'right'">
          <template #default="{ row }">
            <template v-if="canOperateMessage(row)">
              <el-button
                v-if="row.raw_content_bytes > 0"
                tag="a"
                size="small"
                plain
                :href="buildUnattributedRawUrl(row.id)"
                target="_blank"
                rel="noopener"
              >
                {{ t("inboxSec.unattributed.downloadRawBtn", {}, "原信") }}
              </el-button>
              <el-button
                v-if="(row.status || 'pending') === 'pending'"
                size="small"
                type="primary"
                plain
                @click="openAssign(row)"
              >
                {{ t("inboxSec.unattributed.assignBtn", {}, "归属") }}
              </el-button>
              <el-button
                v-if="(row.status || 'pending') === 'pending'"
                size="small"
                type="danger"
                plain
                :loading="discardingId === row.id"
                @click="discardMessage(row)"
              >
                {{ t("inboxSec.unattributed.discardBtn", {}, "丢弃") }}
              </el-button>
            </template>
            <el-tag v-else size="small" type="info" effect="plain">{{ t("inboxSec.unattributed.readOnlyView", {}, "只读查看") }}</el-tag>
          </template>
        </el-table-column>
      </el-table>
    </div>

    <el-dialog
      append-to-body
      v-model="assignVisible"
      :title="t('inboxSec.unattributed.dialogTitle', {}, '人工归属邮件')"
      width="min(480px, calc(100vw - 28px))"
      destroy-on-close
    >
      <p v-if="assignTarget" class="field-help" style="margin-bottom: 12px">
        {{ t("inboxSec.unattributed.dialogSenderPrefix", {}, "发件人：") }}<code>{{ safeDecodeAddr(assignTarget.from_addr) || "-" }}</code> ·
        {{ t("inboxSec.unattributed.dialogSubjectPrefix", {}, "主题：") }}<strong>{{ assignTarget.subject || t("inboxSec.unattributed.noSubject", {}, "（无主题）") }}</strong>
      </p>
      <el-form label-position="top">
        <el-form-item :label="t('inboxSec.unattributed.targetAccountLabel', {}, '目标主号')" required>
          <el-select
            v-model="assignAccountId"
            filterable
            remote
            reserve-keyword
            :placeholder="t('inboxSec.unattributed.targetAccountPlaceholder', {}, '搜索并选择有权限的主号或子号…')"
            :remote-method="searchAssignAccounts"
            :loading="assignAccountSearching"
            style="width: 100%"
            @change="handleAssignAccountChange"
          >
            <el-option
              v-for="acc in assignAccountOptions"
              :key="acc.id"
              :label="`${acc.mailboxType === 'custom' ? '@' + acc.emailSuffix : acc.email}${acc.name ? ' (' + acc.name + ')' : ''} [#${acc.id}]`"
              :value="acc.id"
            />
          </el-select>
          <p v-if="!assignAccountSearching && assignAccountOptions.length === 0" class="field-help unattributed-panel__form-hint">
            {{ t("inboxSec.unattributed.noManagedAccounts", {}, "未找到有管理权限的目标主号。") }}
          </p>
        </el-form-item>

        <el-form-item :label="t('inboxSec.unattributed.targetAliasLabel', {}, '目标隐私邮箱（必选）')" required>
          <template #label>{{ t("inboxSec.unattributed.targetAliasLabel", {}, "目标隐私邮箱（必选）") }}</template>
          <el-select
            v-model="assignAliasId"
            filterable
            remote
            clearable
            reserve-keyword
            :placeholder="t('inboxSec.unattributed.targetAliasPlaceholder', {}, '搜索并选择目标隐私邮箱…')"
            :remote-method="searchAssignAliases"
            :loading="assignAliasSearching"
            :disabled="!assignAccountId"
            style="width: 100%"
          >
            <el-option
              v-for="item in assignAliasOptions"
              :key="item.id"
              :label="`${item.address || item.email || ('#' + item.id)}${item.label ? ' · ' + item.label : ''}`"
              :value="item.id"
            />
          </el-select>
          <p v-if="assignAccountId && !assignAliasSearching && assignAliasOptions.length === 0" class="field-help unattributed-panel__warn-hint">
            {{ t("inboxSec.unattributed.noAliasesForAccount", {}, "所选主号下暂无可选隐私邮箱，请先创建或同步后再归属。") }}
          </p>
        </el-form-item>
      </el-form>
      <template #footer>
        <el-button @click="assignVisible = false">{{ t("inboxSec.unattributed.cancelBtn", {}, "取消") }}</el-button>
        <el-button type="primary" :disabled="!canSubmitAssign" :loading="assignLoading" @click="confirmAssign">
          {{ t("inboxSec.unattributed.confirmAssignBtn", {}, "确认归属") }}
        </el-button>
      </template>
    </el-dialog>
  </section>
</template>

<script setup>
import { Refresh } from "@element-plus/icons-vue";
import { ElMessage, ElMessageBox } from "element-plus";
import { computed, onBeforeUnmount, onMounted, ref, watch } from "vue";

import { assignUnattributedMessage, deleteUnattributedMessage, getAccountPage, getAliasPage } from "../../api/admin.js";
import { listUnattributedMessagesSorted, sortInboxMessagesClient } from "../../api/admin/inboxSearch.js";
import EmptyState from "../EmptyState.vue";
import RequestAlert from "../RequestAlert.vue";
import * as i18nMod from "../../i18n/index.js";
import { useAuth } from "../../stores/auth.js";
import { createLatestRequestGate } from "../../utils/asyncState.js";
import * as fmtMod from "../../utils/format.js";
import { formatTime } from "../../utils/format.js";
import { decodeAtEncodedAddress } from "../../utils/inbox.js";
import { ADMIN_API_PREFIX } from "../../utils/runtimePath.js";

const i18n = typeof i18nMod !== "undefined" && typeof i18nMod.useI18n === "function" ? i18nMod.useI18n() : null;
const isEnglish = i18n?.isEnglish ?? { value: false };
const t = (key, params = {}, fallback = "") => (i18n ? i18n.t(key, params, fallback) : fallback || key);
const tt = i18n && typeof i18n.tt === "function" ? i18n.tt : (zh, en) => (isEnglish.value ? en : zh);
const formatNum = (val) => (typeof fmtMod !== "undefined" && typeof fmtMod.formatNumber === "function" ? fmtMod.formatNumber(val) : String(val ?? 0));
const safeDecodeAddr = (raw) => (typeof decodeAtEncodedAddress === "function" ? decodeAtEncodedAddress(raw) : String(raw ?? ""));

const emit = defineEmits(["count-change", "sort-change"]);
const auth = useAuth();

let isAlive = true;
let assignSubmitSeq = 0;
let discardSeq = 0;

const loading = ref(false);
const error = ref(null);
const messages = ref([]);
const statusFilter = ref("pending");
const sortField = ref("received_at");
const sortOrder = ref("desc");
const discardingId = ref(null);
const loadGate = createLatestRequestGate();
let loadAbort = null;
const recentHistory = ref([]);
const historyGate = createLatestRequestGate();
let historyAbort = null;
const NARROW_VIEWPORT_MAX_WIDTH = 900;
const isNarrowViewport = ref(typeof window !== "undefined" ? window.innerWidth <= NARROW_VIEWPORT_MAX_WIDTH : false);
function syncViewportMode() {
  if (typeof window !== "undefined") isNarrowViewport.value = window.innerWidth <= NARROW_VIEWPORT_MAX_WIDTH;
}

const assignVisible = ref(false);
const assignLoading = ref(false);
const assignTarget = ref(null);
const assignAccountId = ref(null);
const assignAliasId = ref(null);
const assignAccountOptions = ref([]);
const assignAliasOptions = ref([]);
const assignAccountSearching = ref(false);
const assignAliasSearching = ref(false);
const assignAccountGate = createLatestRequestGate();
const assignAliasGate = createLatestRequestGate();
const ASSIGN_SEARCH_DEBOUNCE_MS = 220;
let assignAccountTimer = null;
let assignAliasTimer = null;
let assignAccountAbort = null;
let assignAliasAbort = null;

const sortedMessages = computed(() =>
  sortInboxMessagesClient(messages.value, { sort: sortField.value, order: sortOrder.value }),
);

const pendingCount = computed(() =>
  statusFilter.value === "pending"
    ? messages.value.length
    : messages.value.filter((item) => (item?.status || "pending") === "pending").length,
);

function statusLabel(raw) {
  const s = String(raw || "pending").toLowerCase();
  if (s === "assigned") return t("inboxSec.unattributed.statusAssigned", {}, "已归属");
  if (s === "discarded") return t("inboxSec.unattributed.statusDiscarded", {}, "已丢弃");
  return t("inboxSec.unattributed.statusPending", {}, "待处理");
}

function statusTagType(raw) {
  const s = String(raw || "pending").toLowerCase();
  if (s === "assigned") return "success";
  if (s === "discarded") return "info";
  return "warning";
}

function handleSortChange() {
  emit("sort-change", { sort: sortField.value, order: sortOrder.value });
  void loadUnattributed();
}

function toggleSortOrder() {
  sortOrder.value = sortOrder.value === "asc" ? "desc" : "asc";
  emit("sort-change", { sort: sortField.value, order: sortOrder.value });
  void loadUnattributed();
}

const canManageAnyUnattributed = computed(() =>
  Boolean(auth.can("manage_account") || auth.canAnyAccount?.("manage_account")),
);

function canOperateMessage(row) {
  if (!canManageAnyUnattributed.value || !row || typeof row !== "object") return false;
  if (typeof row.can_manage === "boolean") return row.can_manage;
  if (typeof row.canManage === "boolean") return row.canManage;
  const receiverAccounts = Array.isArray(row.receiver_account_ids)
    ? row.receiver_account_ids
    : Array.isArray(row.account_ids)
      ? row.account_ids
      : null;
  if (receiverAccounts && receiverAccounts.length > 0) {
    return receiverAccounts.every((id) => auth.canAccount(Number(id), "manage_account"));
  }
  return Boolean(auth.can("manage_account"));
}

function validateAssignSelection(accountId = assignAccountId.value, aliasId = assignAliasId.value) {
  const normalizedAccountId = Math.trunc(Number(accountId));
  const normalizedAliasId = Math.trunc(Number(aliasId));
  if (!Number.isFinite(normalizedAccountId) || normalizedAccountId < 1) {
    return { ok: false, message: t("inboxSec.unattributed.errSelectAccount", {}, "请选择目标托管账号") };
  }
  if (!auth.canAccount(normalizedAccountId, "manage_account")) {
    return { ok: false, message: t("inboxSec.unattributed.errNoAccountPerm", {}, "当前角色缺少所选目标账号的管理权限") };
  }
  if (!Number.isFinite(normalizedAliasId) || normalizedAliasId < 1) {
    return { ok: false, message: t("inboxSec.unattributed.errSelectAlias", {}, "目标隐私邮箱为必选项，请先选择隐私邮箱地址") };
  }
  return { ok: true, accountId: normalizedAccountId, aliasId: normalizedAliasId };
}

const canSubmitAssign = computed(() => Boolean(assignTarget.value?.id) && validateAssignSelection().ok);
const buildUnattributedRawUrl = (id) => `${ADMIN_API_PREFIX}/inbox/unattributed/${encodeURIComponent(id)}/raw`;

async function loadRecentHistorySilent() {
  if (!isAlive) return;
  historyAbort?.abort();
  const controller = new AbortController();
  historyAbort = controller;
  const ticket = historyGate.begin("unattributed:history:all");
  try {
    const items = await listUnattributedMessagesSorted({
      status: "all", sort: "received_at", order: "desc", limit: 20, signal: controller.signal,
    });
    if (!isAlive || !historyGate.isCurrent(ticket)) return;
    const sorted = sortInboxMessagesClient(Array.isArray(items) ? items : [], { sort: "received_at", order: "desc" });
    recentHistory.value = sorted.filter((item) => String(item?.status || "pending").toLowerCase() !== "pending").slice(0, 5);
  } catch {
    if (isAlive && historyGate.isCurrent(ticket)) recentHistory.value = [];
  } finally {
    if (historyAbort === controller) historyAbort = null;
  }
}

function viewAllStatuses() {
  statusFilter.value = "all";
  void loadUnattributed();
}

async function loadUnattributed() {
  if (!isAlive) return;
  loadAbort?.abort();
  const controller = new AbortController();
  loadAbort = controller;
  const ticket = loadGate.begin(`unattributed:${statusFilter.value}:${sortField.value}:${sortOrder.value}`);
  loading.value = true;
  error.value = null;
  try {
    const items = await listUnattributedMessagesSorted({
      status: statusFilter.value,
      sort: sortField.value,
      order: sortOrder.value,
      limit: 100,
      signal: controller.signal,
    });
    if (!isAlive || !loadGate.isCurrent(ticket)) return;
    messages.value = Array.isArray(items) ? items : [];
    if (statusFilter.value === "pending" || statusFilter.value === "all") {
      emit("count-change", pendingCount.value);
    }
    if (statusFilter.value === "pending" && messages.value.length === 0) {
      void loadRecentHistorySilent();
    } else if (statusFilter.value === "all") {
      const sorted = sortInboxMessagesClient(messages.value, { sort: "received_at", order: "desc" });
      recentHistory.value = sorted.filter((item) => String(item?.status || "pending").toLowerCase() !== "pending").slice(0, 5);
    }
  } catch (err) {
    if (isAlive && err?.name !== "AbortError" && loadGate.isCurrent(ticket)) error.value = err;
  } finally {
    if (isAlive && loadGate.isCurrent(ticket)) loading.value = false;
    if (loadAbort === controller) loadAbort = null;
  }
}

function clearAssignSearchTimers() {
  if (assignAccountTimer !== null) { clearTimeout(assignAccountTimer); assignAccountTimer = null; }
  if (assignAliasTimer !== null) { clearTimeout(assignAliasTimer); assignAliasTimer = null; }
  assignAccountAbort?.abort(); assignAccountAbort = null;
  assignAliasAbort?.abort(); assignAliasAbort = null;
  assignAccountGate.invalidate(); assignAliasGate.invalidate();
  assignAccountSearching.value = false; assignAliasSearching.value = false;
}

watch(assignVisible, (open) => { if (!open) clearAssignSearchTimers(); });

async function executeSearchAssignAccounts(normalizedQuery, ticket) {
  if (!isAlive) return;
  assignAccountAbort?.abort();
  const controller = new AbortController();
  assignAccountAbort = controller;
  assignAccountSearching.value = true;
  try {
    const page = await getAccountPage({ query: normalizedQuery, limit: 30, offset: 0, signal: controller.signal });
    if (!isAlive || !assignAccountGate.isCurrent(ticket, normalizedQuery)) return;
    const rawItems = Array.isArray(page?.items) ? page.items : [];
    assignAccountOptions.value = rawItems.filter((acc) => auth.canAccount(acc.id, "manage_account"));
    if (!assignAccountId.value && assignAccountOptions.value.length > 0 && !normalizedQuery) {
      assignAccountId.value = assignAccountOptions.value[0].id;
      await searchAssignAliases("", { immediate: true });
    }
  } catch (err) {
    if (isAlive && err?.name !== "AbortError" && assignAccountGate.isCurrent(ticket, normalizedQuery)) assignAccountOptions.value = [];
  } finally {
    if (isAlive && assignAccountGate.isCurrent(ticket, normalizedQuery)) assignAccountSearching.value = false;
    if (assignAccountAbort === controller) assignAccountAbort = null;
  }
}

function searchAssignAccounts(query = "", { immediate = false } = {}) {
  if (!isAlive) return Promise.resolve();
  if (assignAccountTimer !== null) { clearTimeout(assignAccountTimer); assignAccountTimer = null; }
  assignAccountAbort?.abort();
  const normalizedQuery = String(query ?? "").trim();
  const ticket = assignAccountGate.begin(normalizedQuery);
  if (immediate) return executeSearchAssignAccounts(normalizedQuery, ticket);
  assignAccountSearching.value = true;
  return new Promise((resolve) => {
    assignAccountTimer = setTimeout(() => {
      assignAccountTimer = null;
      void executeSearchAssignAccounts(normalizedQuery, ticket).finally(resolve);
    }, ASSIGN_SEARCH_DEBOUNCE_MS);
  });
}

async function executeSearchAssignAliases(targetAccountId, normalizedQuery, ticket) {
  if (!isAlive) return;
  const key = `${targetAccountId}:${normalizedQuery}`;
  assignAliasAbort?.abort();
  const controller = new AbortController();
  assignAliasAbort = controller;
  assignAliasSearching.value = true;
  try {
    const page = await getAliasPage(targetAccountId, { query: normalizedQuery, limit: 30, offset: 0, view: "summary", signal: controller.signal });
    if (!isAlive || !assignAliasGate.isCurrent(ticket, `${assignAccountId.value || ""}:${normalizedQuery}`)) return;
    assignAliasOptions.value = Array.isArray(page?.items) ? page.items : [];
  } catch (err) {
    if (isAlive && err?.name !== "AbortError" && assignAliasGate.isCurrent(ticket, `${assignAccountId.value || ""}:${normalizedQuery}`)) assignAliasOptions.value = [];
  } finally {
    if (isAlive && assignAliasGate.isCurrent(ticket, key)) assignAliasSearching.value = false;
    if (assignAliasAbort === controller) assignAliasAbort = null;
  }
}

function searchAssignAliases(query = "", { immediate = false } = {}) {
  if (!isAlive) return Promise.resolve();
  if (assignAliasTimer !== null) { clearTimeout(assignAliasTimer); assignAliasTimer = null; }
  assignAliasAbort?.abort();
  if (!assignAccountId.value) {
    assignAliasGate.invalidate(); assignAliasSearching.value = false; assignAliasOptions.value = [];
    return Promise.resolve();
  }
  const targetAccountId = assignAccountId.value;
  const normalizedQuery = String(query ?? "").trim();
  const ticket = assignAliasGate.begin(`${targetAccountId}:${normalizedQuery}`);
  if (immediate) return executeSearchAssignAliases(targetAccountId, normalizedQuery, ticket);
  assignAliasSearching.value = true;
  return new Promise((resolve) => {
    assignAliasTimer = setTimeout(() => {
      assignAliasTimer = null;
      void executeSearchAssignAliases(targetAccountId, normalizedQuery, ticket).finally(resolve);
    }, ASSIGN_SEARCH_DEBOUNCE_MS);
  });
}

function handleAssignAccountChange() {
  assignAliasId.value = null;
  void searchAssignAliases("", { immediate: true });
}

function openAssign(row) {
  if (!isAlive || !canOperateMessage(row)) return;
  assignTarget.value = row;
  assignAccountId.value = null; assignAliasId.value = null;
  assignAccountOptions.value = []; assignAliasOptions.value = [];
  assignLoading.value = false; assignVisible.value = true;
  void searchAssignAccounts("", { immediate: true });
}

async function confirmAssign() {
  if (!isAlive || !assignTarget.value?.id) return false;
  const check = validateAssignSelection();
  if (!check.ok) { error.value = new Error(check.message); return false; }
  const submittedMsgId = Number(assignTarget.value.id);
  const reqSeq = ++assignSubmitSeq;
  assignLoading.value = true; error.value = null;
  try {
    await assignUnattributedMessage(submittedMsgId, { account_id: check.accountId, alias_id: check.aliasId }, auth.state.csrfToken);
    if (!isAlive) return false;
    if (assignVisible.value && Number(assignTarget.value?.id) === submittedMsgId && reqSeq === assignSubmitSeq) {
      assignVisible.value = false; assignTarget.value = null; assignAccountId.value = null; assignAliasId.value = null;
    }
    ElMessage.success(t("inboxSec.unattributed.assignedSuccess", {}, "邮件已人工归属"));
    await loadUnattributed();
    return true;
  } catch (err) {
    if (!isAlive) return false;
    error.value = err;
    return false;
  } finally {
    if (isAlive && reqSeq === assignSubmitSeq && Number(assignTarget.value?.id) === submittedMsgId) assignLoading.value = false;
  }
}

async function discardMessage(row) {
  if (!isAlive || !row?.id || !canOperateMessage(row)) return false;
  const senderLabel = safeDecodeAddr(row.from_addr) || "-";
  const subjectLabel = String(row.subject || "").trim() || t("inboxSec.unattributed.noSubject", {}, "（无主题）");
  try {
    await ElMessageBox.confirm(
      tt(
        `确认永久丢弃该待归属邮件？此操作不可撤销。\n发件人：${senderLabel}\n主题：${subjectLabel}`,
        `Permanently discard this unmatched email? This cannot be undone.\nFrom: ${senderLabel}\nSubject: ${subjectLabel}`,
      ),
      tt("确认丢弃待归属邮件", "Confirm Discard Unmatched Mail"),
      {
        type: "warning",
        confirmButtonText: t("inboxSec.unattributed.discardBtn", {}, "丢弃"),
        cancelButtonText: t("inboxSec.unattributed.cancelBtn", {}, "取消"),
      },
    );
  } catch {
    return false;
  }
  if (!isAlive || !canOperateMessage(row)) return false;
  const targetId = row.id;
  const reqSeq = ++discardSeq;
  discardingId.value = targetId; error.value = null;
  try {
    await deleteUnattributedMessage(targetId, auth.state.csrfToken);
    if (!isAlive) return false;
    ElMessage.success(t("inboxSec.unattributed.discardedSuccess", {}, "已丢弃该待归属邮件"));
    await loadUnattributed();
    return true;
  } catch (err) {
    if (!isAlive) return false;
    error.value = err;
    return false;
  } finally {
    if (isAlive && reqSeq === discardSeq && discardingId.value === targetId) discardingId.value = null;
  }
}

onMounted(() => {
  syncViewportMode();
  if (typeof window !== "undefined") window.addEventListener("resize", syncViewportMode, { passive: true });
  void loadUnattributed();
});
onBeforeUnmount(() => {
  isAlive = false; assignSubmitSeq += 1; discardSeq += 1;
  if (typeof window !== "undefined") window.removeEventListener("resize", syncViewportMode);
  loadAbort?.abort(); historyAbort?.abort(); clearAssignSearchTimers();
  loadGate.deactivate(); historyGate.deactivate(); assignAccountGate.deactivate(); assignAliasGate.deactivate();
});

defineExpose({ sortField, sortOrder, statusFilter, sortedMessages, recentHistory, isNarrowViewport, loadUnattributed, toggleSortOrder, viewAllStatuses });
</script>

<style scoped>
.unattributed-panel {
  height: auto;
  min-height: 0;
  flex: 0 0 auto;
  align-self: start;
  width: 100%;
}
.unattributed-panel :deep(.empty-state),
.unattributed-panel .loading-panel {
  height: auto;
  min-height: 0;
  flex: 0 0 auto;
  padding: 20px 18px;
}
.unattributed-panel__toolbar {
  display: flex; align-items: flex-start; justify-content: space-between; flex-wrap: wrap;
  gap: 12px 16px; padding: 14px 16px; border-radius: 14px;
}
.unattributed-panel__copy h3 { margin: 0 0 4px; font-size: 15px; font-weight: 660; }
.unattributed-panel__actions { display: inline-flex; align-items: center; flex-wrap: wrap; gap: 8px; }
.unattributed-panel__status-select { width: 108px; }
.unattributed-panel__sort-select { width: 124px; }
.unattributed-panel__table-wrap { padding: 12px; }
.unattributed-panel :deep(.el-table) { --el-bg-color: transparent; --el-fill-color-blank: transparent; --el-table-bg-color: transparent; --el-table-tr-bg-color: transparent; --el-table-header-bg-color: transparent; background-color: transparent; }
.unattributed-panel :deep(.el-table tr), .unattributed-panel :deep(.el-table th.el-table__cell:not(.el-table-fixed-column--right)), .unattributed-panel :deep(.el-table td.el-table__cell:not(.el-table-fixed-column--right)) { background-color: transparent; }
.unattributed-panel :deep(.el-table th.el-table-fixed-column--right), .unattributed-panel :deep(.el-table td.el-table-fixed-column--right) { background-color: var(--lg-table-fixed-glass-bg, var(--lg-table-fixed-cell-bg, var(--surface))); }
.unattributed-empty-workspace { display: flex; flex-direction: column; gap: 12px; width: 100%; padding: 12px; border-radius: var(--lg-radius-lg, 18px); }
.unattributed-posture-grid { display: grid; grid-template-columns: repeat(3, minmax(0, 1fr)); gap: 12px; }
.unattributed-posture-card { display: flex; flex-direction: column; gap: 6px; padding: 14px 16px; }
.unattributed-posture-card__eyebrow { font-size: 12px; font-weight: 600; color: var(--text-muted, var(--text-secondary)); }
.unattributed-posture-card__value { font-size: 13.5px; font-weight: 660; color: var(--text); line-height: 1.4; }
.unattributed-posture-card__desc { margin: 0; font-size: 12px; line-height: 1.5; color: var(--text-secondary); }
.unattributed-history-panel { display: flex; flex-direction: column; gap: 12px; padding: 14px 16px; }
.unattributed-history-panel__head { display: flex; align-items: center; justify-content: space-between; flex-wrap: wrap; gap: 8px 12px; }
.unattributed-history-panel__title-wrap { display: flex; align-items: baseline; flex-wrap: wrap; gap: 6px 10px; }
.unattributed-history-panel__title-wrap h4 { margin: 0; font-size: 14px; font-weight: 660; color: var(--text); }
.unattributed-triage-guide { display: flex; flex-direction: column; gap: 12px; }
.unattributed-triage-steps { display: grid; grid-template-columns: repeat(3, minmax(0, 1fr)); gap: 10px; margin: 0; padding: 0; list-style: none; }
.unattributed-triage-steps > li { display: flex; flex-direction: column; gap: 4px; padding: 10px 12px; border-radius: 12px; }
.unattributed-triage-steps > li > strong { font-size: 12.5px; font-weight: 650; color: var(--text); }
.unattributed-triage-steps > li > span { font-size: 12px; line-height: 1.45; color: var(--text-secondary); }
.unattributed-triage-guide__cta { display: flex; justify-content: flex-end; }
@media (max-width: 900px) {
  .unattributed-posture-grid, .unattributed-triage-steps { grid-template-columns: minmax(0, 1fr); }
  .unattributed-triage-guide__cta { justify-content: stretch; }
  .unattributed-triage-guide__cta > .el-button { width: 100%; }
}
.unattributed-panel__form-hint { margin: 6px 0 0; }
.unattributed-panel__warn-hint { margin: 6px 0 0; color: var(--el-color-warning); }
</style>
