<template>
  <div
    v-if="autoCreation && !isCustomMailbox"
    class="auto-creation-panel"
    :class="['lg-crystal-panel', 'lg-conic-rim']"
    aria-labelledby="auto-creation-title"
  >
    <div class="auto-creation-panel__header">
      <div class="auto-creation-panel__copy">
        <div class="auto-creation-panel__title-row">
          <h3 id="auto-creation-title">{{ tt("自动创建隐私邮箱", "Scheduled Auto Creation") }}</h3>
          <el-tag
            :type="resolvedAutoStatusType"
            effect="plain"
            size="small"
            disable-transitions
          >
            {{ resolvedAutoStatusLabel }}
          </el-tag>
          <el-tag
            v-if="showWarmupTag"
            :type="warmupTagType"
            size="small"
            disable-transitions
          >
            {{ warmupBadgeLabel }}
          </el-tag>
        </div>
        <div class="auto-creation-panel__status-line">
          <span v-if="!autoCreation.enabled" :class="autoCreationPausedOnError ? 'auto-creation-panel__status-error' : 'field-help'">
            {{ pausedAutoCreationDescription }}
          </span>
          <span v-else class="lg-tabular">
            {{ tt("最近尝试 {time}", "Last attempt {time}", { time: formatTime(autoCreation.lastAttemptedAt, { seconds: true }) }) }}
          </span>
          <span
            v-if="autoCreation.recentCreatedCount !== null || autoCreation.todayCreatedCount !== null"
            class="lg-tabular"
            :title="tt('含手动、批量和自动创建（按服务器时区）', 'Includes manual, batch, and auto runs (server time zone)')"
          >
            <span v-if="autoCreation.recentCreatedCount !== null">
              {{ tt("近 1 小时 {n} 个", "Last 1h: {n}", { n: formatNumber(autoCreation.recentCreatedCount) }) }}
            </span>
            <span v-if="autoCreation.recentCreatedCount !== null && autoCreation.todayCreatedCount !== null"> · </span>
            <span v-if="autoCreation.todayCreatedCount !== null">
              {{ tt("今日 {n} 个", "Today: {n}", { n: formatNumber(autoCreation.todayCreatedCount) }) }}
            </span>
          </span>
        </div>
      </div>
      <div class="auto-creation-panel__actions">
        <el-switch
          :model-value="Boolean(autoCreation.enabled)"
          :loading="autoCreationLoading"
          :disabled="autoCreationToggleDisabled"
          :active-text="tt('开启', 'On')"
          :inactive-text="tt('关闭', 'Off')"
          :aria-label="autoCreation.enabled ? tt('关闭自动创建隐私邮箱', 'Turn off auto creation') : tt('开启自动创建隐私邮箱', 'Turn on auto creation')"
          @change="emit('toggle-auto-creation', $event)"
        />
      </div>
    </div>

    <div v-if="showWarmupActionBar" class="auto-creation-warmup-bar lg-crystal-subrow" role="status">
      <div class="auto-creation-warmup-bar__copy">
        <span class="auto-creation-warmup-bar__note">
          {{ t("accountsSec.detail.warmupManualNote", {}, "新接入账号处于预热期，系统会自动放慢自动创建防风控（手动创建不受限）；确认是老号可豁免") }}
        </span>
        <span v-if="warmupAgeText" class="auto-creation-warmup-bar__meta lg-tabular">
          · {{ warmupAgeText }}
        </span>
        <span v-if="warmupExemptReasonText" class="auto-creation-warmup-bar__meta">
          · {{ warmupExemptReasonText }}
        </span>
      </div>
      <el-button
        v-if="canManageWarmup"
        size="small"
        :type="resolvedWarmup.exempt ? 'warning' : 'primary'"
        plain
        :loading="warmupExemptLoading"
        @click="emit('toggle-warmup-exempt')"
      >
        {{
          resolvedWarmup.exempt
            ? t("accountsSec.detail.warmupRestoreBtn", {}, "恢复预热")
            : t("accountsSec.detail.warmupExemptBtn", {}, "豁免预热")
        }}
      </el-button>
    </div>

    <div v-if="policyNoticeText" class="auto-creation-policy-note lg-crystal-subrow" role="status">
      <span>{{ policyNoticeText }}</span>
    </div>

    <details class="settings-disclosure">
      <summary>{{ tt("计划详情", "Schedule Details") }}</summary>
      <p class="lg-tabular">
        {{
          tt(
            "每小时最多自动尝试 {hourly} 次（至少间隔 {interval}），遇限流自动暂停退避；立即创建请用上方批量功能。",
            "Up to {hourly} auto attempts/hour (min {interval} apart); pauses and backs off on rate limits. Use batch creation above for immediate runs.",
            { hourly: formatNumber(effectiveHourlyLimit), interval: formattedMinInterval },
          )
        }}
      </p>
      <dl class="auto-creation-metrics">
        <div>
          <dt>{{ tt("当前隐私邮箱", "Active Aliases") }}</dt>
          <dd class="lg-tabular" aria-live="polite" aria-atomic="true">
            {{ formatNumber(account.aliasCount ?? 0) }}
          </dd>
        </div>
        <div>
          <dt>{{ tt("当前速率上限", "Effective Rate Limit") }}</dt>
          <dd class="lg-tabular">{{ effectiveCadenceSummary }}</dd>
        </div>
        <div>
          <dt>{{ tt("下次执行", "Next Run") }}</dt>
          <dd class="lg-tabular">{{ formatTime(autoCreation.nextRunAt, { seconds: true }) }}</dd>
        </div>
        <div>
          <dt>{{ tt("计划时间", "Planned Slots") }}</dt>
          <dd class="lg-tabular">
            {{
              localizedPlannedAt(
                autoCreation.plannedTimes?.length
                  ? autoCreation.plannedTimes
                  : autoCreation.plannedAt,
              )
            }}
          </dd>
        </div>
        <div>
          <dt>{{ tt("最近尝试", "Last Attempt") }}</dt>
          <dd class="lg-tabular">{{ formatTime(autoCreation.lastAttemptedAt, { seconds: true }) }}</dd>
        </div>
        <div>
          <dt>{{ tt("近 1 小时成功", "Created (1h)") }}</dt>
          <dd class="lg-tabular">
            {{ autoCreation.recentCreatedCount === null ? "—" : tt("{n} 个", "{n}", { n: formatNumber(autoCreation.recentCreatedCount) }) }}
          </dd>
        </div>
        <div>
          <dt>{{ tt("今日成功", "Created (Today)") }}</dt>
          <dd class="lg-tabular">
            {{ autoCreation.todayCreatedCount === null ? "—" : tt("{n} 个", "{n}", { n: formatNumber(autoCreation.todayCreatedCount) }) }}
          </dd>
        </div>
      </dl>
    </details>

    <div
      v-if="autoCreation.lastError && !isAutoCreationRateLimited(autoCreation)"
      class="auto-creation-error"
      role="status"
    >
      <strong>{{ autoCreation.enabled ? tt("最近异常", "Last Issue") : tt("暂停原因", "Pause Reason") }}</strong>
      <span>{{ localizedAutoError(autoCreation.lastError) }}</span>
    </div>
  </div>

  <div
    v-if="isCustomMailbox"
    class="auto-creation-panel custom-random-panel lg-crystal-panel lg-conic-rim"
    aria-labelledby="custom-random-title"
  >
    <div class="auto-creation-panel__header">
      <div class="auto-creation-panel__copy">
        <div class="auto-creation-panel__title-row">
          <h3 id="custom-random-title">{{ tt("自动生成随机邮箱", "Generate Random Addresses") }}</h3>
          <el-tag type="success" effect="plain" size="small">{{ tt("自定义规则", "Custom Domain") }}</el-tag>
        </div>
        <p>
          {{ tt("按 8–12 位随机英文数字 + @{suffix} 生成且自动去重。", "Generates unique 8–12 char alphanumeric addresses @{suffix}.", { suffix: account.emailSuffix || tt("后缀", "domain") }) }}
        </p>
      </div>
      <div class="auto-creation-panel__actions custom-random-panel__actions">
        <el-input-number
          v-model="randomAliasCount"
          :min="1"
          :max="1000"
          :step="1"
          :controls="false"
          :aria-label="tt('随机邮箱生成数量', 'Random address count')"
        />
        <el-button
          type="primary"
          :loading="randomAliasLoading"
          :disabled="randomAliasLoading || syncLoading || syncActive || !account.enabled || !account.emailSuffix"
          @click="emit('generate-random')"
        >
          {{ tt("生成邮箱", "Generate") }}
        </el-button>
      </div>
    </div>
    <RequestAlert
      v-if="randomAliasError"
      class="custom-random-panel__error"
      :error="randomAliasError"
      closable
      @close="randomAliasError = null"
    />
    <p class="field-help">
      {{ tt("单次最多 1000 个，不限总数量。", "Up to 1,000 per batch, with no total cap.") }}
    </p>
  </div>

  <div
    class="account-alias-search lg-crystal-bar lg-conic-rim"
    role="search"
    :aria-label="tt('搜索当前主号隐私邮箱', 'Search aliases of this account')"
  >
    <label class="account-alias-search__field">
      <span>{{ tt("关键词", "Search") }}</span>
      <el-input
        v-model="aliasQueryDraft"
        clearable
        maxlength="200"
        :prefix-icon="Search"
        :aria-label="tt('关键词：模糊搜索当前主号隐私邮箱', 'Search address or note')"
        :data-placeholder="tt('邮箱地址或用途备注', 'Address or note')"
        :placeholder="tt('邮箱地址或用途备注', 'Address or note')"
        @keyup.enter="applyAliasSearch"
        @clear="applyAliasSearch"
      />
    </label>
    <el-select
      v-model="aliasEnabledFilter"
      class="account-alias-search__status"
      :aria-label="tt('邮箱状态筛选', 'Filter by status')"
      :placeholder="tt('全部状态', 'All Statuses')"
      @change="applyAliasEnabledFilter"
    >
      <el-option :label="tt('全部状态', 'All Statuses')" value="" />
      <el-option :label="tt('启用', 'Enabled')" value="true" />
      <el-option :label="tt('停用', 'Disabled')" value="false" />
    </el-select>
    <div class="account-alias-search__actions">
      <el-button
        type="primary"
        :icon="Search"
        :loading="loading"
        @click="applyAliasSearch"
      >
        {{ tt("搜索", "Search") }}
      </el-button>
      <el-button
        :icon="RefreshLeft"
        :disabled="!hasAliasSearch"
        @click="emit('clear-search')"
      >
        {{ tt("清空", "Clear") }}
      </el-button>
    </div>
    <div v-if="!isCustomMailbox" class="account-alias-search__selection">
      <el-checkbox
        :model-value="allAliasesSelected"
        :indeterminate="someAliasesSelected"
        :disabled="!selectableCount || aliasSelectionBusy"
        @change="emit('select-all', $event)"
      >
        {{ tt("本页全选", "Select Page") }}
      </el-checkbox>
      <span class="account-alias-selected-count">{{ tt("已选 {n}", "{n} selected", { n: formatNumber(selectedAliasIds.length) }) }}</span>
      <el-button text :disabled="aliasSelectionBusy" @click="emit('invert-selection')">
        {{ tt("反选本页", "Invert") }}
      </el-button>
      <el-button
        text
        :disabled="!selectedAliasIds.length || aliasSelectionBusy"
        @click="emit('clear-selection')"
      >
        {{ tt("清空勾选", "Deselect") }}
      </el-button>
    </div>
    <el-button
      v-if="!isCustomMailbox"
      class="account-alias-delete-button"
      type="danger"
      :disabled="!selectedAliasIds.length || loading || mutationPending"
      :loading="batchDeleteConfirming || Boolean(deletionState?.submitting)"
      @click="emit('delete-selected')"
    >
      {{ tt("批量删除所选邮箱", "Delete Selected") }}
    </el-button>
  </div>

  <AliasDeletionProgress
    v-if="!isCustomMailbox"
    :state="deletionState"
    @refresh="emit('refresh-deletion')"
    @acknowledge="emit('acknowledge-deletion')"
  />
</template>

<script setup>
import { RefreshLeft, Search } from "@element-plus/icons-vue";
import { computed } from "vue";

import {
  autoCreationErrorMessage,
  isAutoCreationRateLimited,
} from "../../composables/account-detail/useAccountAutoCreation.js";
import * as i18nMod from "../../i18n/index.js";
import { formatNumber, formatTime } from "../../utils/format.js";
import AliasDeletionProgress from "../AliasDeletionProgress.vue";
import RequestAlert from "../RequestAlert.vue";

const _i18n = typeof i18nMod !== "undefined" && typeof i18nMod.useI18n === "function" ? i18nMod.useI18n() : null;
const t = (key, params = {}, fallback = "") => (_i18n ? _i18n.t(key, params, fallback) : String(fallback || key).replace(/\{(\w+)\}/g, (_, k) => params[k] ?? ""));
const tt = (zh, en, params = {}) => (_i18n ? _i18n.tt(zh, en, params) : String(zh || "").replace(/\{(\w+)\}/g, (_, k) => params[k] ?? ""));

const randomAliasCount = defineModel("randomAliasCount", { type: Number, default: 1 });
const randomAliasError = defineModel("randomAliasError", { default: null });
const aliasQueryDraft = defineModel("aliasQueryDraft", { type: String, default: "" });
const aliasEnabledFilter = defineModel("aliasEnabledFilter", { type: String, default: "" });

const props = defineProps({
  account: { type: Object, required: true },
  isCustomMailbox: { type: Boolean, default: false },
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
  hasAliasSearch: { type: Boolean, default: false },
  allAliasesSelected: { type: Boolean, default: false },
  someAliasesSelected: { type: Boolean, default: false },
  selectableCount: { type: Number, default: 0 },
  selectedAliasIds: { type: Array, default: () => [] },
  aliasSelectionBusy: { type: Boolean, default: false },
  mutationPending: { type: Boolean, default: false },
  batchDeleteConfirming: { type: Boolean, default: false },
  deletionState: { type: Object, required: true },
});

const emit = defineEmits([
  "toggle-auto-creation",
  "toggle-warmup-exempt",
  "generate-random",
  "apply-search",
  "apply-enabled-filter",
  "clear-search",
  "select-all",
  "invert-selection",
  "clear-selection",
  "delete-selected",
  "refresh-deletion",
  "acknowledge-deletion",
]);

const STATUS_ZH_TO_EN = Object.freeze({
  "加载中…": "Loading…",
  "主号已停用": "Account Disabled",
  "异常已暂停": "Paused on Error",
  "已达上限": "Capacity Full",
  "手动暂停中": "Manually Paused",
  "未开启": "Off",
  "已暂停": "Paused",
  "限流冷却中": "Rate-Limit Cooldown",
  "创建中": "Creating",
  "最近失败": "Last Failed",
  "等待本地额度": "Waiting for Quota",
  "等待本地主号共享预算": "Waiting for Quota",
  "等待中": "Queued",
  "创建等待中": "Queued",
  "需登录 Apple": "Sign-In Needed",
  "需要 Apple 登录": "Sign-In Needed",
  "等待执行": "Pending",
  "需验证 Apple": "Verify Needed",
  "已开启": "Enabled",
});

const autoCreationPausedOnError = computed(
  () => !props.autoCreation?.enabled && Boolean(String(props.autoCreation?.lastError || "").trim()),
);

const autoCreationAtCapacity = computed(
  () => !props.autoCreation?.enabled && !autoCreationPausedOnError.value && Number(props.account?.aliasCount ?? 0) >= 750,
);

const pausedAutoCreationDescription = computed(() => {
  if (autoCreationPausedOnError.value) {
    return tt(
      "自动创建因下方异常暂停，排查或重连后可重新开启。",
      "Auto creation paused due to the issue below. Resolve or reconnect, then turn it back on.",
    );
  }
  if (autoCreationAtCapacity.value) {
    return tt(
      "隐私邮箱已达到 750 个容量上限，自动创建已完成并停止。",
      "This account reached the 750 Hide My Email alias limit; auto creation has finished.",
    );
  }
  return tt(
    "自动创建当前已手动暂停，可随时按需开启。",
    "Auto creation is manually paused. Turn it on anytime when needed.",
  );
});

const resolvedAutoStatusType = computed(() => {
  if (props.account && !props.account.enabled) return "info";
  if (!props.autoCreation?.enabled) {
    if (autoCreationPausedOnError.value) return "danger";
    if (autoCreationAtCapacity.value) return "success";
    return "info";
  }
  return props.autoCreationStatusType(props.autoCreation);
});

const resolvedAutoStatusLabel = computed(() => {
  if (props.account && !props.account.enabled) {
    return tt("主号已停用", "Account Disabled");
  }
  if (!props.autoCreation?.enabled) {
    if (autoCreationPausedOnError.value) {
      return tt("异常已暂停", "Paused on Error");
    }
    if (autoCreationAtCapacity.value) {
      return tt("已达上限", "Capacity Full");
    }
    return t("common.manualPaused", {}, tt("手动暂停中", "Manually Paused"));
  }
  const raw = String(props.autoCreationStatusLabel(props.autoCreation) || "").trim();
  const en = STATUS_ZH_TO_EN[raw];
  return en ? tt(raw, en) : raw;
});

const effectiveHourlyLimit = computed(() => {
  const raw = Number(props.autoCreation?.hourlyLimit ?? props.autoCreation?.hourly_limit);
  return Number.isFinite(raw) && raw > 0 ? Math.trunc(raw) : 23;
});

const effectiveMinIntervalSeconds = computed(() => {
  const raw = Number(props.autoCreation?.minIntervalSeconds ?? props.autoCreation?.min_interval_seconds);
  return Number.isFinite(raw) && raw > 0 ? Math.trunc(raw) : 120;
});

const formattedMinInterval = computed(() => {
  const seconds = effectiveMinIntervalSeconds.value;
  if (seconds % 60 === 0) {
    return tt("{m} 分钟", "{m}m", { m: seconds / 60 });
  }
  return tt("{s} 秒", "{s}s", { s: seconds });
});

const effectiveChannelSplit = computed(() => {
  const accountRaw = Number(props.autoCreation?.accountHourlyLimit ?? props.autoCreation?.account_hourly_limit);
  const webRaw = Number(props.autoCreation?.webHourlyLimit ?? props.autoCreation?.web_hourly_limit);
  if (Number.isFinite(accountRaw) && accountRaw > 0 && Number.isFinite(webRaw) && webRaw > 0) {
    return `${Math.trunc(accountRaw)}+${Math.trunc(webRaw)}`;
  }
  return effectiveHourlyLimit.value === 23 ? "19+4" : "";
});

const effectiveCadenceSummary = computed(() => {
  const hourly = formatNumber(effectiveHourlyLimit.value);
  const interval = formattedMinInterval.value;
  const split = effectiveChannelSplit.value;
  if (split) {
    return tt(
      "{hourly} 次/小时 ({split} · 最小间隔 {interval})",
      "{hourly}/h ({split} · min {interval})",
      { hourly, split, interval },
    );
  }
  return tt(
    "{hourly} 次/小时 (最小间隔 {interval})",
    "{hourly}/h (min {interval})",
    { hourly, interval },
  );
});

const resolvedWarmup = computed(() => {
  const raw = props.warmup || props.account?.warmup || null;
  if (!raw || typeof raw !== "object") return null;
  const stageLabel = String(raw.stageLabel ?? raw.stage_label ?? "").trim().toLowerCase();
  const stage = raw.stage !== undefined && raw.stage !== null ? Number(raw.stage) : null;
  const exempt = Boolean(raw.exempt);
  const hourlyRaw = raw.hourlyLimit ?? raw.hourly_limit;
  const hourlyLimit = hourlyRaw !== undefined && hourlyRaw !== null && Number.isFinite(Number(hourlyRaw))
    ? Number(hourlyRaw)
    : null;
  const ageRaw = raw.ageHours ?? raw.age_hours;
  const ageHours = ageRaw !== undefined && ageRaw !== null && Number.isFinite(Number(ageRaw))
    ? Number(ageRaw)
    : null;
  const exemptReason = String(raw.exemptReason ?? raw.exempt_reason ?? "").trim();
  return { stageLabel, stage, exempt, hourlyLimit, ageHours, exemptReason };
});

// Respect backend warmup stage/label instead of hardcoding 72h so custom
// WarmupStage1Hours policies and active exemptions keep their badge & controls.
const warmupGraduated = computed(() => {
  const w = resolvedWarmup.value;
  if (!w) return false;
  if (w.exempt || w.stageLabel === "exempt") return false;
  if (w.stageLabel === "cold_start" || w.stageLabel === "ramping") return false;
  return w.stageLabel === "steady" || (w.stage !== null && w.stage >= 2);
});

const showWarmupTag = computed(() => Boolean(resolvedWarmup.value));

// Hide the warmup control bar once the backend reports the account has
// naturally graduated to steady state; keep it visible during onboarding
// stages and while an explicit exemption can still be revoked.
const showWarmupActionBar = computed(() => {
  const w = resolvedWarmup.value;
  if (!w) return false;
  return !warmupGraduated.value;
});

const warmupTagType = computed(() => {
  const w = resolvedWarmup.value;
  if (!w) return "info";
  if (warmupGraduated.value) {
    return effectiveHourlyLimit.value >= 30 ? "success" : "info";
  }
  if (w.exempt || w.stageLabel === "exempt") return "success";
  if (w.stageLabel === "cold_start" || w.stage === 0) return "warning";
  if (w.stageLabel === "ramping" || w.stage === 1) return "primary";
  return effectiveHourlyLimit.value >= 30 ? "success" : "info";
});

const warmupBadgeLabel = computed(() => {
  const w = resolvedWarmup.value;
  if (!w) return "";
  const steadyCap = effectiveHourlyLimit.value;
  if (warmupGraduated.value) {
    return t("accountsSec.detail.warmupSteadyBadge", { limit: steadyCap }, `稳态运行 · 限 ${steadyCap}/时`);
  }
  if (w.exempt || w.stageLabel === "exempt") {
    return steadyCap > 0
      ? t("accountsSec.detail.warmupExemptBadge", { limit: steadyCap }, `已豁免预热 · 限 ${steadyCap}/时`)
      : t("accountsSec.detail.warmupExemptBadgeNoLimit", {}, "已豁免预热");
  }
  const limit = w.hourlyLimit;
  if (w.stageLabel === "cold_start" || w.stage === 0) {
    const cap = limit !== null && limit > 0 ? limit : 4;
    return t("accountsSec.detail.warmupColdStartBadge", { limit: cap }, `冷启动预热中 · 限 ${cap}/时`);
  }
  if (w.stageLabel === "ramping" || w.stage === 1) {
    const cap = limit !== null && limit > 0 ? limit : 12;
    return t("accountsSec.detail.warmupRampingBadge", { limit: cap }, `爬坡预热中 · 限 ${cap}/时`);
  }
  return t("accountsSec.detail.warmupSteadyBadge", { limit: steadyCap }, `稳态运行 · 限 ${steadyCap}/时`);
});

const policyNoticeText = computed(() => {
  if (effectiveHourlyLimit.value >= 30) return "";
  const reason = String(props.autoCreation?.policyReason ?? props.autoCreation?.policy_reason ?? "").trim();
  if (!reason) return "";
  const recoverAtRaw = props.autoCreation?.policyRecoverAt ?? props.autoCreation?.policy_recover_at ?? null;
  const recoverFormatted = recoverAtRaw ? formatTime(recoverAtRaw, { seconds: false }) : "";
  const limit = formatNumber(effectiveHourlyLimit.value);
  switch (reason) {
    case "recent_cooldown":
      return recoverFormatted
        ? tt(
            "近 24 小时触发过限流保护，当前暂按 {limit}/时 保守运行，预计 {time} 自动恢复 30/时。",
            "Rate-limited within the last 24h; running conservatively at {limit}/h and expected to restore 30/h at {time}.",
            { limit, time: recoverFormatted },
          )
        : tt(
            "近 24 小时触发过限流保护，当前暂按 {limit}/时 保守运行，满 24 小时无新限流后自动恢复 30/时。",
            "Rate-limited within the last 24h; running conservatively at {limit}/h until 24h clear.",
            { limit },
          );
    case "pacing_cautious":
      return tt(
        "账号当前处于谨慎节流观察期（{limit}/时），持续稳定后自动恢复 30/时。",
        "Account is in cautious pacing mode ({limit}/h) and will restore 30/h automatically once stable.",
        { limit },
      );
    case "risk_blocked":
      return recoverFormatted
        ? tt(
            "账号处于风控静默保护期，当前暂按 {limit}/时 保守运行（观察至 {time}）。",
            "Account is under risk protection ({limit}/h) until {time}.",
            { limit, time: recoverFormatted },
          )
        : tt(
            "账号处于风控保护状态，当前暂按 {limit}/时 保守运行。",
            "Account is under risk protection and limited to {limit}/h.",
            { limit },
          );
    case "self_heal_isolated":
      return tt(
        "账号正处于异常自愈隔离观察期（{limit}/时），恢复健康后自动切回 30/时。",
        "Account is in self-heal isolation ({limit}/h) and will restore 30/h once healthy.",
        { limit },
      );
    case "young_account":
      if (showWarmupActionBar.value) return "";
      return recoverFormatted
        ? tt(
            "新接入不满 72 小时，当前暂按 {limit}/时 保守运行，预计 {time} 自动解锁 30/时。",
            "Account linked for under 72h; running at {limit}/h and unlocking 30/h at {time}.",
            { limit, time: recoverFormatted },
          )
        : "";
    default:
      return "";
  }
});

const warmupAgeText = computed(() => {
  const hours = resolvedWarmup.value?.ageHours;
  if (hours === null || hours === undefined || hours < 0) return "";
  const display = hours >= 10 ? Math.round(hours) : Number(hours.toFixed(1));
  return t("accountsSec.detail.warmupAgeHours", { hours: display }, `设备已稳定 ${display} 小时`);
});

const warmupExemptReasonText = computed(() => {
  const reason = resolvedWarmup.value?.exemptReason;
  if (!reason) return "";
  if (_i18n?.isEn?.value && /[\u4e00-\u9fff]/.test(reason)) return "";
  return t("accountsSec.detail.warmupExemptReason", { reason }, `豁免备注：${reason}`);
});

function localizedPlannedAt(value) {
  const planned = Array.isArray(value) ? value.filter(Boolean) : value ? [value] : [];
  if (!planned.length) return "-";
  const first = formatTime(planned[0], { seconds: true });
  return planned.length > 1
    ? tt("{first} 等 {n} 个", "{first} (+{more} more)", { first, n: planned.length, more: planned.length - 1 })
    : first;
}

const ERROR_CODE_EN = Object.freeze({
  APPLE_CREATION_BUDGET_WAIT: "Waiting for local creation quota (not an Apple rate limit).",
  APPLE_LOGIN_REQUIRED: "Not signed in to Apple. Click Sync Directory to sign in.",
  APPLE_SESSION_EXPIRED: "Apple sign-in expired. Click Sync Directory to sign in again.",
  APPLE_HME_AUTH_FAILED: "Signed in, but Hide My Email rejected this session. Check iCloud web status.",
  APPLE_CREDENTIALS_INVALID: "Invalid Apple credentials. Please sign in again.",
  APPLE_VERIFICATION_INVALID: "Invalid verification code. Sign in again and complete 2FA.",
  APPLE_PHONE_SELECTION_REQUIRED: "Select a trusted phone number to receive the SMS code.",
  APPLE_FLOW_EXPIRED: "Verification timed out. Sign in again and complete 2FA.",
  APPLE_ACCOUNT_ACTION_REQUIRED: "Action required on appleid.apple.com (terms or account check).",
  APPLE_RATE_LIMITED: "Rate-limited by Apple; paused for 1 hour (or Apple Retry-After).",
  APPLE_ALIAS_CAPACITY_REACHED: "Apple Hide My Email limit reached. Remove unused aliases first.",
  APPLE_CREATION_NOT_ALLOWED: "Apple disallowed creation (HTTP 412). See logs for details.",
  APPLE_UPSTREAM_ERROR: "Apple service unavailable. Will retry automatically.",
  APPLE_ALIAS_CONFIRMATION_PENDING: "Awaiting confirmation of the last creation before retrying.",
  APPLE_ACCOUNT_MISMATCH: "Signed-in Apple ID or forward-to address does not match this account.",
  APPLE_FORWARDING_TARGET_MISSING: "Default forward-to email not confirmed. Set it in iCloud first.",
  ACCOUNT_CHANGED: "Account changed during creation. Refresh and retry.",
  ALIAS_OWNERSHIP_CONFLICT: "This alias belongs to another account.",
  ACCOUNT_DISABLED: "Account is disabled. Enable it first.",
  AUTO_CREATION_UNAVAILABLE: "Auto creation unavailable. Please retry later.",
  ALIAS_LIMIT_REACHED: "Alias limit reached.",
  AUTO_CREATE_PLAN_CORRECTION_FAILED: "Failed to save next run time. Check database status.",
  AUTO_CREATE_SCHEDULE_ERROR: "Auto-creation schedule error. Check logs for details.",
  AUTO_CREATION_PERSISTENCE_ERROR: "Failed to save result. Check database status.",
  AUTO_CREATION_CRYPTO_ERROR: "Local encryption error. Check key configuration.",
});

function localizedAutoError(rawError) {
  const code = String(rawError ?? "").trim();
  const msg = autoCreationErrorMessage(rawError);
  if (ERROR_CODE_EN[code]) return tt(msg, ERROR_CODE_EN[code]);
  if (/[\u4e00-\u9fff]/.test(msg)) {
    if (msg.includes("预算") || msg.includes("额度")) return tt(msg, ERROR_CODE_EN.APPLE_CREATION_BUDGET_WAIT);
    if (msg.includes("限流")) return tt(msg, ERROR_CODE_EN.APPLE_RATE_LIMITED);
    if (msg.includes("上限")) return tt(msg, ERROR_CODE_EN.APPLE_ALIAS_CAPACITY_REACHED);
    return tt(msg, "Auto-creation encountered an error. Check logs for details.");
  }
  return msg;
}

function applyAliasSearch() {
  emit("apply-search");
}

function applyAliasEnabledFilter() {
  emit("apply-enabled-filter");
}
</script>

<style scoped>
.auto-creation-panel {
  padding: 14px 16px;
  border-radius: 16px;
}

.auto-creation-panel__status-line {
  display: flex;
  flex-wrap: wrap;
  gap: 6px 14px;
  margin-top: 4px;
  color: var(--text-secondary);
  font-size: 12px;
  font-variant-numeric: tabular-nums lining-nums;
}

.auto-creation-panel__status-error {
  color: var(--el-color-danger, #f56c6c);
  font-weight: 500;
}

.auto-creation-policy-note {
  margin-top: 8px;
  padding: 7px 12px;
  border-radius: 10px;
  border: 1px solid var(--lg-page-card-rim, var(--border));
  font-size: 12px;
  color: var(--text-secondary);
  font-variant-numeric: tabular-nums lining-nums;
}

.auto-creation-warmup-bar {
  display: flex;
  align-items: center;
  justify-content: space-between;
  flex-wrap: wrap;
  gap: 8px 12px;
  margin-top: 10px;
  padding: 8px 12px;
  border-radius: 10px;
  border: 1px solid var(--lg-page-card-rim, var(--border));
}

.auto-creation-warmup-bar__copy {
  display: flex;
  align-items: center;
  flex-wrap: wrap;
  gap: 4px 6px;
  font-size: 12px;
  color: var(--text-secondary);
}

.auto-creation-warmup-bar__note {
  color: var(--text);
  font-weight: 500;
}

.auto-creation-warmup-bar__meta {
  color: var(--text-secondary);
}

.auto-creation-metrics dd {
  font-variant-numeric: tabular-nums lining-nums;
}

.account-alias-search {
  display: flex;
  flex-wrap: wrap;
  align-items: center;
  gap: 10px;
  padding: 12px 16px;
  border-radius: 16px;
}

.account-alias-search__field {
  display: flex;
  align-items: center;
  min-width: 0;
  flex: 1 1 200px;
  gap: 8px;
}

.account-alias-search__field > span {
  color: var(--text-secondary);
  font-size: 12px;
  font-weight: 600;
  white-space: nowrap;
}

.account-alias-search__status {
  flex: 0 0 124px;
  width: 124px;
}

.account-alias-search__actions {
  display: flex;
  flex: 0 0 auto;
  gap: 8px;
}

.account-alias-search__selection {
  display: flex;
  align-items: center;
  gap: 8px;
}

.account-alias-selected-count {
  color: var(--text-secondary);
  font-size: 12px;
  white-space: nowrap;
  font-variant-numeric: tabular-nums lining-nums;
}

.account-alias-search :deep(.el-button + .el-button) {
  margin-left: 0;
}

.account-alias-delete-button {
  margin-left: auto;
}

@media (max-width: 720px) {
  .account-alias-search {
    padding: 16px;
  }

  .account-alias-search__field {
    flex-basis: 100%;
  }

  .account-alias-search__actions {
    flex: 1;
    justify-content: flex-end;
  }

  .account-alias-delete-button {
    flex-basis: 100%;
    margin-left: 0;
  }
}
</style>
