<template>
  <section
    class="account-inline-expand"
    :class="[
      mode === 'mobile' ? 'account-inline-expand--mobile' : 'account-inline-expand--desktop lg-crystal-panel lg-conic-rim',
    ]"
    :aria-label="tt('账号快速预览', 'Account quick preview')"
    data-account-inline-expand="true"
  >
    <header class="account-inline-expand__head">
      <div class="account-inline-expand__identity">
        <span class="account-inline-expand__eyebrow">{{ tt("快速预览", "Quick Preview") }}</span>
        <div class="account-inline-expand__title-row">
          <el-tag v-if="account.mailboxType !== 'custom' && account.accountRole === 'member'" size="small" type="warning" effect="plain" disable-transitions>
            {{ t("accountsSec.roles.member", {}, "子号") }}
          </el-tag>
          <el-tag v-else-if="account.mailboxType !== 'custom'" size="small" type="info" effect="plain" disable-transitions>
            {{ t("accountsSec.roles.primary", {}, "主号") }}
          </el-tag>
          <el-tag v-if="regionBadgeLabel" size="small" type="info" effect="plain" disable-transitions>{{ regionBadgeLabel }}</el-tag>
          <strong>{{ account.mailboxType === "custom" ? `@${account.emailSuffix}` : account.email }}</strong>
          <span v-if="isLocked" class="list-status-pill list-status-pill--locked">{{ tt("已封禁", "Locked") }}</span>
          <el-tag v-if="receiveModeLabel" size="small" type="success" effect="plain" disable-transitions>{{ receiveModeLabel }}</el-tag>
          <el-tag v-if="isDisabled" size="small" type="info" effect="plain" disable-transitions>{{ t("common.disabled", {}, "已停用") }}</el-tag>
        </div>
        <p class="account-inline-expand__note">
          {{ account.name ? tt(`备注：${account.name}`, `Note: ${account.name}`) : t("accountsSec.common.noNote", {}, "未填写备注") }}
        </p>
      </div>

      <div class="account-inline-expand__nav">
        <el-button
          v-if="canPrev"
          size="small"
          plain
          @click="$emit('navigate', -1)"
        >
          {{ tt("上一条", "Prev") }}
        </el-button>
        <el-button
          v-if="canNext"
          size="small"
          plain
          @click="$emit('navigate', 1)"
        >
          {{ tt("下一条", "Next") }}
        </el-button>
        <el-button
          size="small"
          plain
          data-inline-expand-close="true"
          @click="$emit('close')"
        >
          {{ tt("收起", "Collapse") }}
        </el-button>
      </div>
    </header>

    <div
      v-if="isLocked"
      class="account-inline-expand__locked-banner"
      role="alert"
      data-testid="inline-expand-locked-banner"
    >
      <div class="account-inline-expand__locked-head">
        <strong>{{ tt("Apple 账号已封禁", "Apple Account Locked") }}</strong>
        <code v-if="lockReasonCode" class="account-inline-expand__locked-code">{{ lockReasonCode }}</code>
      </div>
      <p class="account-inline-expand__locked-desc">
        {{
          tt(
            "该账号已被 Apple 永久封禁或锁定，后台全部通道会话已失效，无需尝试恢复连接。",
            "This account has been permanently locked or banned by Apple. All background channel sessions have been invalidated; do not attempt to recover or reconnect.",
          )
        }}
      </p>
      <p v-if="lockReasonDetail" class="account-inline-expand__locked-detail">{{ lockReasonDetail }}</p>
    </div>

    <div class="account-inline-expand__metrics lg-tabular">
      <div class="account-inline-expand__metric lg-crystal-subrow">
        <span>{{ tt("隐私邮箱", "Hide My Email") }}</span>
        <strong>
          {{ formatNum(account.aliasCount) }}
          <el-tag
            v-if="isFull740"
            size="small"
            type="warning"
            effect="plain"
            disable-transitions
            style="margin-left: 4px"
          >
            {{ tt("已满 ≥740", "Full ≥740") }}
          </el-tag>
          <el-tag
            v-else-if="account.mailboxType !== 'custom' && Number(account.aliasCount || 0) === 0"
            size="small"
            type="success"
            effect="plain"
            disable-transitions
            style="margin-left: 4px"
          >
            {{ tt("新号", "Fresh") }}
          </el-tag>
          <small v-if="account.disabledAliasCount > 0">
            {{ tt("（+{n} 停用）", " (+{n} off)", { n: formatNum(account.disabledAliasCount) }) }}
          </small>
        </strong>
      </div>
      <div v-if="account.mailboxType !== 'custom'" class="account-inline-expand__metric lg-crystal-subrow">
        <span>{{ tt("家庭共享", "Family Group") }}</span>
        <strong>{{ familySummaryText }}</strong>
        <small v-if="familySubText">{{ familySubText }}</small>
      </div>
      <div class="account-inline-expand__metric lg-crystal-subrow">
        <span>{{ tt("网页自动保活", "Web Keepalive") }}</span>
        <strong>{{ keepaliveSummary }}</strong>
        <small v-if="!isLocked && !isDisabled && keepaliveNextText">{{ tt("下次计划：{t}", "Next: {t}", { t: keepaliveNextText }) }}</small>
      </div>
      <div class="account-inline-expand__metric lg-crystal-subrow">
        <span>{{ tt("最近同步", "Last Sync") }}</span>
        <strong>{{ formatTime(account.lastSyncedAt || account.hmeDirectorySyncedAt, { seconds: true }) }}</strong>
        <small v-if="account.proxy?.enabled">{{ tt("独立代理已启用", "Dedicated proxy active") }}</small>
        <small v-else>{{ tt("默认直连网络", "Direct network") }}</small>
      </div>
    </div>

    <div class="account-inline-expand__readiness">
      <div class="account-inline-expand__readiness-head">
        <span>{{ tt("连接状态", "Connection Status") }}</span>
        <small v-if="isLocked" class="account-inline-expand__locked-status">{{ tt("账号已封禁，所有后台通道会话已失效（只读）", "Account locked; all background sessions invalidated (read-only)") }}</small>
        <small v-else-if="isDisabled">{{ tt("已停用，暂停自动保活与告警", "Disabled; keepalive & alerts paused") }}</small>
        <small v-else-if="readinessLoading">{{ t("common.loading", {}, "加载中…") }}</small>
        <small v-else-if="readinessError">{{ tt("暂无状态，可点详情查看", "Status unavailable; open details") }}</small>
      </div>
      <div v-if="!isLocked && !isDisabled && readinessItems.length > 0" class="account-inline-expand__chips">
        <span
          v-for="item in readinessItems"
          :key="item.key"
          class="account-inline-expand__chip"
          :class="`is-${item.tone}`"
        >
          <span class="account-inline-expand__dot" aria-hidden="true" />
          <span>{{ item.label }}</span>
          <em>{{ item.stateText }}</em>
        </span>
      </div>
    </div>

    <p v-if="!isLocked && !isDisabled && account.lastSyncError" class="account-inline-expand__error">
      {{ tt("最近异常：", "Last error: ") }}{{ account.lastSyncError }}
    </p>

    <footer class="account-inline-expand__actions">
      <el-button type="primary" size="small" @click="$emit('open-detail', account.id)">
        {{ tt("进入完整详情", "Open Full Detail") }}
      </el-button>
      <el-button
        v-if="!isLocked && !isDisabled && account.mailboxType !== 'custom' && familyQuickAction"
        :type="familyQuickAction.type"
        plain
        size="small"
        @click="$emit('open-family-quick', { account, mode: familyQuickAction.mode })"
      >
        {{ familyQuickAction.label }}
      </el-button>
      <el-button
        v-if="!isLocked && !isDisabled && account.mailboxType !== 'custom' && (account.healthBucket === 'auth_invalid' || account.healthBucket === 'expiring')"
        type="warning"
        plain
        size="small"
        @click="$emit('open-repair', account.id)"
      >
        {{ t("accountsSec.list.repairBtn", {}, "修复连接") }}
      </el-button>
      <el-button
        v-if="!isLocked && !isDisabled && account.mailboxType !== 'custom'"
        plain
        size="small"
        @click="$emit('open-doctor', account.id)"
      >
        {{ t("accountsSec.list.doctorBtn", {}, "设备诊断") }}
      </el-button>
    </footer>
  </section>
</template>

<script setup>
import { computed } from "vue";
import { useI18n } from "../../i18n/index.js";
import { isAliasCountFull, resolveAccountFamilyStatus, resolveFamilySeats } from "../../utils/accountFamilyQuickFilter.js";
import { formatAccountRegionBadge } from "../../utils/accountFamilyTree.js";
import { formatNumber as formatNum, formatTime } from "../../utils/format.js";

const props = defineProps({
  account: { type: Object, required: true },
  mode: { type: String, default: "desktop" },
  keepaliveLabel: { type: String, default: "" },
  keepaliveNextText: { type: String, default: "" },
  readiness: { type: Object, default: null },
  readinessLoading: { type: Boolean, default: false },
  readinessError: { type: Boolean, default: false },
  canPrev: { type: Boolean, default: false },
  canNext: { type: Boolean, default: false },
});

defineEmits(["close", "navigate", "open-detail", "open-repair", "open-doctor", "open-family-quick"]);

const { t, tt } = useI18n();

const isLocked = computed(() => {
  const acc = props.account;
  const rd = props.readiness;
  const accRisk = String(acc?.riskState ?? acc?.risk_state ?? "").trim().toLowerCase();
  const accBucket = String(acc?.healthBucket ?? acc?.health_bucket ?? "").trim().toLowerCase();
  const rdRisk = String(rd?.riskState ?? rd?.risk_state ?? "").trim().toLowerCase();
  const rdLifecycle = String(rd?.lifecycleState ?? rd?.lifecycle_state ?? "").trim().toLowerCase();
  return Boolean(
    acc?.accountLocked ||
    acc?.account_locked ||
    accRisk === "frozen_locked" ||
    accBucket === "locked" ||
    rd?.accountLocked ||
    rd?.account_locked ||
    rdRisk === "frozen_locked" ||
    rdLifecycle === "locked",
  );
});
const lockReasonCode = computed(() =>
  String(
    props.account?.riskReasonCode ||
      props.account?.risk_reason_code ||
      props.readiness?.riskReasonCode ||
      props.readiness?.risk_reason_code ||
      "APPLE_ACCOUNT_LOCKED",
  ).trim(),
);
const lockReasonDetail = computed(() =>
  String(
    props.account?.riskReasonDetail ||
      props.account?.risk_reason_detail ||
      props.readiness?.riskReasonDetail ||
      props.readiness?.risk_reason_detail ||
      "",
  ).trim(),
);
const isDisabled = computed(() => props.account?.enabled === false || props.account?.enabled === 0);
const isFull740 = computed(() => isAliasCountFull(props.account));
const regionBadgeLabel = computed(() => formatAccountRegionBadge(props.account));

const familyStatus = computed(() => resolveAccountFamilyStatus(props.account));
const familySeats = computed(() => resolveFamilySeats(props.account));

const familySummaryText = computed(() => {
  if (familyStatus.value === "organizer") {
    return familySeats.value.isFull
      ? tt("组织者 · 6/6 已满", "Organizer · 6/6 Full")
      : tt("组织者 · {cur}/6（余 {rem} 位）", "Organizer · {cur}/6 ({rem} left)", {
          cur: familySeats.value.current,
          rem: familySeats.value.remaining,
        });
  }
  if (familyStatus.value === "member") {
    return tt("家庭成员", "Family Member");
  }
  return tt("未入组", "Not in Family");
});

const familySubText = computed(() => {
  if (isLocked.value) {
    if (familyStatus.value === "member" && props.account?.familyOrganizerEmail) {
      return tt("组织者：{email}", "Organizer: {email}", { email: props.account.familyOrganizerEmail });
    }
    return "";
  }
  if (familyStatus.value === "member" && props.account?.familyOrganizerEmail) {
    return tt("组织者：{email}", "Organizer: {email}", { email: props.account.familyOrganizerEmail });
  }
  if (familyStatus.value === "not_joined") {
    return props.account?.accountRole === "member"
      ? tt("可原地拉入或加入家庭组", "Ready to join a family")
      : tt("可原地建组或加入他人家庭组", "Create or join a family inline");
  }
  return "";
});

const familyQuickAction = computed(() => {
  if (!props.account || isLocked.value || isDisabled.value || props.account.mailboxType === "custom") return null;
  if (familyStatus.value === "organizer") {
    return familySeats.value.isFull
      ? { mode: "invite", type: "warning", label: tt("家庭成员管理 (6/6)", "Manage Members (6/6)") }
      : { mode: "invite", type: "success", label: tt("原地拉人 (余{n}位)", "Invite ({n} left)", { n: familySeats.value.remaining }) };
  }
  if (familyStatus.value === "member") {
    return { mode: "member", type: "info", label: tt("家庭管理 / 换组", "Family / Leave") };
  }
  return {
    mode: "join",
    type: "primary",
    label: props.account.accountRole === "member" ? tt("原地加入家庭组", "Join Family") : tt("原地入组 / 建组", "Join / Create Family"),
  };
});

const receiveModeLabel = computed(() => {
  if (props.account?.mailboxType === "custom") return "";
  if (props.account?.receiveMode === "apple_native") return t("accountsSec.badges.nativeMail", {}, "原生邮件");
  if (props.account?.receiveMode === "none") return t("accountsSec.badges.deviceOnly", {}, "纯设备");
  if (props.account?.receiveMode === "webmail") return t("accountsSec.badges.webmail", {}, "网页收件");
  return "";
});

const keepaliveSummary = computed(() => {
  if (isLocked.value) return tt("已停止（已封禁）", "Stopped (Locked)");
  if (isDisabled.value) return tt("已停用", "Disabled");
  if (props.keepaliveLabel) return props.keepaliveLabel;
  if (props.account?.mailboxType === "custom") return tt("自定义域名无需保活", "Not required");
  return tt("按需待命", "On Demand");
});

const readinessItems = computed(() => {
  if (isLocked.value || isDisabled.value) return [];
  const raw = props.readiness;
  if (!raw || typeof raw !== "object") return [];
  const statusMap = {
    ready: ["ok", tt("已就绪", "Ready")],
    authenticated: ["ok", tt("已连接", "Connected")],
    healthy: ["ok", tt("正常", "Healthy")],
    online: ["ok", tt("在线", "Online")],
    refreshing: ["standby", tt("刷新中", "Refreshing")],
    backoff: ["standby", tt("重试等待", "Retrying")],
    connecting: ["standby", tt("连接中", "Connecting")],
    standby: ["standby", tt("待命", "Standby")],
    cold: ["standby", tt("按需待命", "On Demand")],
    not_configured: ["standby", tt("按需待命", "On Demand")],
    not_applicable: ["standby", tt("不适用", "N/A")],
    action_required: ["warn", tt("待处理", "Action Needed")],
    expired: ["warn", tt("已过期", "Expired")],
    degraded: ["warn", tt("降级", "Degraded")],
    revoked: ["warn", tt("已吊销", "Revoked")],
    login_required: ["warn", tt("待登录", "Sign-In Needed")],
    failed: ["warn", tt("异常", "Failed")],
    error: ["warn", tt("异常", "Error")],
  };
  const resolveCap = (statusRaw, explicitLabel) => {
    const status = String(statusRaw || "").toLowerCase();
    const mapped = statusMap[status];
    if (mapped) return { tone: mapped[0], stateText: explicitLabel || mapped[1] };
    return { tone: "standby", stateText: explicitLabel || status || tt("按需待命", "On Demand") };
  };

  if (raw.capabilities && typeof raw.capabilities === "object" && !Array.isArray(raw.capabilities)) {
    const defs = [
      ["device_aps", tt("虚拟设备", "Virtual Device")],
      ["gsa_native", tt("设备登录", "Device Login")],
      ["mail_receiver", tt("邮件收信", "Mail Reception")],
      ["icloud_web", tt("网页登录", "Web Login")],
      ["account_web", tt("隐私邮箱目录", "Alias Directory")],
      ["family", tt("家庭共享", "Family Sharing")],
      ["icloud_plus", tt("iCloud+ 权益", "iCloud+ Storage")],
      ["store", tt("商店连接", "Store Connection")],
    ];
    const items = [];
    const isMember = String(props.account?.accountRole || props.account?.account_role || "").trim().toLowerCase() === "member";
    for (const [key, label] of defs) {
      if (isMember && (key === "store" || key === "icloud_plus")) continue;
      const entry = raw.capabilities[key];
      if (!entry || typeof entry !== "object") continue;
      const status = String(entry.status || entry.state || "").trim().toLowerCase();
      const onDemandBusiness = !isMember && (key === "store" || key === "icloud_plus") && ["standby", "not_configured", "standby_unconfigured", "idle", "on_demand", "expired"].includes(status);
      const { tone, stateText } = onDemandBusiness
        ? { tone: "standby", stateText: tt("按需待命", "On Demand") }
        : resolveCap(status, entry.status_label || entry.statusLabel);
      items.push({ key, label, tone, stateText });
      if (items.length >= 6) break;
    }
    if (items.length > 0) return items;
  }

  const capabilities = Array.isArray(raw.capabilities)
    ? raw.capabilities
    : Array.isArray(raw.checks)
      ? raw.checks
      : [];
  if (capabilities.length > 0) {
    const isMember = String(props.account?.accountRole || props.account?.account_role || "").trim().toLowerCase() === "member";
    return capabilities
      .filter((item) => {
        const capKey = String(item?.key || item?.capability || "").trim().toLowerCase();
        return !(isMember && (capKey === "store" || capKey === "icloud_plus"));
      })
      .slice(0, 6)
      .map((item, idx) => {
        const capKey = String(item?.key || item?.capability || "").trim().toLowerCase();
        const status = String(item.status || item.state || "").trim().toLowerCase();
        const onDemandBusiness =
          !isMember &&
          (capKey === "store" || capKey === "icloud_plus") &&
          ["standby", "not_configured", "standby_unconfigured", "idle", "on_demand", "expired"].includes(status);
        const { tone, stateText } = onDemandBusiness
          ? { tone: "standby", stateText: tt("按需待命", "On Demand") }
          : resolveCap(status, item.status_label || item.statusLabel);
        return {
          key: item.key || item.capability || `cap-${idx}`,
          label: item.label || item.title || item.name || item.capability || `#${idx + 1}`,
          tone,
          stateText,
        };
      });
  }
  const fallback = [];
  if (typeof raw.native_authenticated === "boolean" || typeof raw.nativeAuthenticated === "boolean") {
    const ok = Boolean(raw.native_authenticated ?? raw.nativeAuthenticated);
    fallback.push({
      key: "native",
      label: tt("设备登录", "Device Login"),
      tone: ok ? "ok" : "warn",
      stateText: ok ? tt("正常", "Ready") : tt("待登录", "Pending"),
    });
  }
  if (typeof raw.mail_ready === "boolean" || typeof raw.mailReady === "boolean") {
    const ok = Boolean(raw.mail_ready ?? raw.mailReady);
    fallback.push({
      key: "mail",
      label: tt("邮件收信", "Mail Receive"),
      tone: ok ? "ok" : "standby",
      stateText: ok ? tt("正常", "Ready") : tt("待命", "Standby"),
    });
  }
  if (typeof raw.web_ready === "boolean" || typeof raw.webReady === "boolean") {
    const ok = Boolean(raw.web_ready ?? raw.webReady);
    fallback.push({
      key: "web",
      label: tt("网页登录", "Web Login"),
      tone: ok ? "ok" : "standby",
      stateText: ok ? tt("正常", "Ready") : tt("按需待命", "On Demand"),
    });
  }
  return fallback;
});
</script>

<style scoped>
.account-inline-expand {
  display: flex;
  flex-direction: column;
  gap: 12px;
  padding: 16px 18px;
  border-radius: var(--lg-r-card, 16px);
}

.account-inline-expand--mobile {
  margin-top: 10px;
  padding: 12px;
  border-radius: var(--lg-r-card-inner, 10px);
  border: 1px solid var(--lg-crystal-subrow-rim, rgba(148, 163, 184, 0.24));
  background: var(--lg-text-carrier-sub-bg);
}

.account-inline-expand__head {
  display: flex;
  align-items: flex-start;
  justify-content: space-between;
  gap: 12px;
  flex-wrap: wrap;
}

.account-inline-expand__identity {
  display: flex;
  flex-direction: column;
  gap: 4px;
  min-width: 0;
}

.account-inline-expand__eyebrow {
  font-size: 11px;
  font-weight: 600;
  letter-spacing: 0.04em;
  text-transform: uppercase;
  color: var(--el-color-primary);
}

.account-inline-expand__title-row {
  display: flex;
  align-items: center;
  flex-wrap: wrap;
  gap: 6px;
}

.account-inline-expand__title-row strong {
  font-size: 15px;
  font-weight: 700;
  color: var(--lg-text-strong, var(--el-text-color-primary));
  word-break: break-all;
}

.account-inline-expand__note {
  margin: 0;
  font-size: 12px;
  color: var(--lg-text-muted, var(--el-text-color-secondary));
}

.account-inline-expand__nav {
  display: inline-flex;
  align-items: center;
  gap: 6px;
  flex-shrink: 0;
}

.account-inline-expand__metrics {
  display: grid;
  grid-template-columns: repeat(auto-fit, minmax(170px, 1fr));
  gap: 10px;
}

.account-inline-expand__metric {
  display: flex;
  flex-direction: column;
  gap: 4px;
  padding: 10px 12px;
  border-radius: var(--lg-r-card-inner, 10px);
}

.account-inline-expand__metric > span {
  font-size: 11px;
  color: var(--lg-text-muted, var(--el-text-color-secondary));
}

.account-inline-expand__metric > strong {
  font-size: 13px;
  font-weight: 600;
  color: var(--lg-text-strong, var(--el-text-color-primary));
}

.account-inline-expand__metric > strong small,
.account-inline-expand__metric > small {
  font-size: 11px;
  font-weight: 400;
  color: var(--lg-text-muted, var(--el-text-color-secondary));
}

.account-inline-expand__readiness {
  display: flex;
  flex-direction: column;
  gap: 8px;
}

.account-inline-expand__readiness-head {
  display: flex;
  align-items: center;
  justify-content: space-between;
  gap: 8px;
  font-size: 12px;
  color: var(--lg-text-muted, var(--el-text-color-secondary));
}

.account-inline-expand__chips {
  display: flex;
  flex-wrap: wrap;
  gap: 8px;
}

.account-inline-expand__chip {
  display: inline-flex;
  align-items: center;
  gap: 6px;
  padding: 4px 10px;
  border-radius: 999px;
  font-size: 12px;
  border: 1px solid var(--lg-token-border, rgba(148, 163, 184, 0.28));
  background: var(--lg-text-carrier-sub-bg);
  color: var(--lg-text-strong, var(--el-text-color-primary));
}

.account-inline-expand__chip em {
  font-style: normal;
  font-size: 11px;
  color: var(--lg-text-muted, var(--el-text-color-secondary));
}

.account-inline-expand__dot {
  width: 7px;
  height: 7px;
  border-radius: 999px;
  background: #94a3b8;
}

.account-inline-expand__chip.is-ok .account-inline-expand__dot {
  background: #10b981;
}

.account-inline-expand__chip.is-standby .account-inline-expand__dot {
  background: #3b82f6;
}

.account-inline-expand__chip.is-warn .account-inline-expand__dot {
  background: #f59e0b;
}

.account-inline-expand__error {
  margin: 0;
  padding: 8px 10px;
  border-radius: 10px;
  font-size: 12px;
  color: var(--el-color-danger);
  background: rgba(239, 68, 68, 0.08);
}

.account-inline-expand__locked-banner {
  display: flex;
  flex-direction: column;
  gap: 5px;
  padding: 10px 12px;
  border-radius: 10px;
  border: 1px solid rgba(220, 38, 38, 0.48);
  background: rgba(220, 38, 38, 0.10);
  color: #991b1b;
}

.account-inline-expand__locked-head {
  display: flex;
  align-items: center;
  flex-wrap: wrap;
  gap: 8px;
  font-size: 13px;
}

.account-inline-expand__locked-code {
  padding: 1px 6px;
  border-radius: 6px;
  font-size: 11px;
  font-weight: 600;
  background: rgba(185, 28, 28, 0.16);
  color: #991b1b;
}

.account-inline-expand__locked-desc,
.account-inline-expand__locked-detail {
  margin: 0;
  font-size: 12px;
  line-height: 1.45;
}

.account-inline-expand__locked-detail {
  opacity: 0.9;
  word-break: break-word;
}

.account-inline-expand__locked-status {
  color: var(--el-color-danger);
  font-weight: 600;
}

.account-inline-expand__actions {
  display: flex;
  align-items: center;
  flex-wrap: wrap;
  gap: 8px;
}

@media (max-width: 768px) {
  .account-inline-expand__metrics {
    grid-template-columns: 1fr;
  }
}
</style>

<style>
html:is(.dark, [data-theme="dark"]) .account-inline-expand__locked-banner {
  border-color: rgba(248, 113, 113, 0.56);
  background: rgba(153, 27, 27, 0.34);
  color: #fecaca;
}

html:is(.dark, [data-theme="dark"]) .account-inline-expand__locked-code {
  background: rgba(248, 113, 113, 0.22);
  color: #fee2e2;
}
</style>
