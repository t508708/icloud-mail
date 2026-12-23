<template>
  <header class="account-detail-header data-panel lg-crystal-bar lg-conic-rim" :aria-label="tt('账号身份概览与快捷导航', 'Account overview and shortcuts')">
    <div class="account-detail-header__top">
      <div class="account-detail-header__identity">
        <div class="account-detail-header__title-row">
          <h2 class="account-detail-header__title">
            {{ isCustomMailbox ? `@${account.emailSuffix}` : account.email }}
          </h2>
          <span class="lg-badge" :class="roleBadgeClass">
            {{ roleLabel }}
          </span>
          <span
            class="lg-badge"
            :class="
              loading && account?.enabled === undefined
                ? 'lg-badge--info'
                : account.enabled
                  ? 'lg-badge--ok'
                  : 'lg-badge--info'
            "
          >
            <span v-if="account?.enabled" class="lg-pulse-dot" aria-hidden="true" />
            {{
              loading && account?.enabled === undefined
                ? tt("加载中…", "Loading…")
                : account.enabled
                  ? tt("运行中", "Active")
                  : tt("已停用", "Disabled")
            }}
          </span>
          <span v-if="regionBadgeLabel" class="lg-badge lg-badge--info" :title="tt('账号所属区域', 'Account region')">
            {{ regionBadgeLabel }}
          </span>
          <span v-if="receiveBadgeLabel" class="lg-badge lg-badge--info">
            {{ receiveBadgeLabel }}
          </span>
          <span v-if="nativeHMEManaged" class="lg-badge lg-badge--ok">
            {{ tt("受信设备托管", "Trusted Device Managed") }}
          </span>
          <span
            v-if="egressBadge"
            class="lg-badge"
            :class="egressBadge.className"
            :title="egressBadge.tooltip"
          >
            {{ egressBadge.label }}
          </span>
        </div>
        <p v-if="subtitleText" class="account-detail-header__subtitle">
          {{ subtitleText }}
        </p>
      </div>

      <div class="account-detail-header__actions">
        <el-button v-if="showInlineBack" size="small" :icon="Back" @click="emit('back')">
          {{ resolvedBackLabel }}
        </el-button>
        <el-button size="small" :icon="Refresh" :loading="loading" @click="emit('refresh')">
          {{ tt("刷新", "Refresh") }}
        </el-button>
        <el-button
          size="small"
          type="primary"
          plain
          :icon="EditPen"
          :disabled="manualAliasLoading"
          @click="emit('edit')"
        >
          {{ tt("账号设置 ↗", "Account Settings ↗") }}
        </el-button>
      </div>
    </div>

    <div class="account-detail-header__bar">
      <dl class="account-detail-header__metrics">
        <div class="account-detail-header__metric">
          <dt>{{ tt("启用隐私邮箱", "Active Aliases") }}</dt>
          <dd class="lg-tabular">
            {{ formatNumber(account.aliasCount ?? total) }}
            <small v-if="account.disabledAliasCount > 0" class="account-detail-header__subnote">
              {{
                tt(
                  "（总计 {sum}，含 {off} 停用）",
                  " ({sum} total, {off} disabled)",
                  {
                    sum: formatNumber((Number(account.aliasCount ?? total) || 0) + Number(account.disabledAliasCount)),
                    off: formatNumber(account.disabledAliasCount),
                  },
                )
              }}
            </small>
          </dd>
        </div>
        <div class="account-detail-header__metric">
          <dt>{{ tt("当前筛选", "Filtered") }}</dt>
          <dd class="lg-tabular">{{ formatNumber(total) }}</dd>
        </div>
        <div class="account-detail-header__metric">
          <dt>{{ tt("最近同步", "Last Sync") }}</dt>
          <dd class="lg-tabular">
            {{ formatTime(account.lastSyncedAt || account.hmeDirectorySyncedAt, { seconds: true }) }}
          </dd>
        </div>
      </dl>

      <nav class="account-detail-header__portals" :aria-label="tt('上下文快捷入口', 'Quick navigation')">
        <button
          type="button"
          class="account-detail-portal-link lg-crystal-subrow"
          :data-portal-href="`/aliases?account_id=${encodeURIComponent(account.id)}`"
          @click="navigatePortal('/aliases', 'aliases', { account_id: String(account.id) })"
        >
          {{ tt("查看全部隐私邮箱 ↗", "All Aliases ↗") }}
        </button>
        <template v-if="!isCustomMailbox">
          <button
            type="button"
            class="account-detail-portal-link lg-crystal-subrow"
            :data-portal-href="`/devices?account=${encodeURIComponent(account.id)}`"
            @click="navigatePortal('/devices', 'trusted-devices', { account: String(account.id) })"
          >
            {{ tt("受信设备与动态码 ↗", "Trusted Devices & 2FA ↗") }}
          </button>
          <button
            type="button"
            class="account-detail-portal-link lg-crystal-subrow"
            :data-portal-href="`/family?account_id=${encodeURIComponent(account.id)}`"
            @click="navigatePortal('/family', 'family', { account_id: String(account.id) })"
          >
            {{ tt("编排家庭成员 ↗", "Family Members ↗") }}
          </button>
          <button
            type="button"
            class="account-detail-portal-link lg-crystal-subrow"
            :data-portal-href="`/approvals?account_id=${encodeURIComponent(account.id)}`"
            @click="navigatePortal('/approvals', 'challenges', { account_id: String(account.id) })"
          >
            {{ tt("待办验证 ↗", "Pending Approvals ↗") }}
          </button>
        </template>
      </nav>
    </div>
  </header>
</template>

<script setup>
import { Back, EditPen, Refresh } from "@element-plus/icons-vue";
import { computed } from "vue";
import { useRouter } from "vue-router";

import * as i18nMod from "../../i18n/index.js";
import { formatNumber, formatTime } from "../../utils/format.js";
import { formatAccountRegionBadge } from "../../utils/accountFamilyTree.js";

const _i18n = typeof i18nMod !== "undefined" && typeof i18nMod.useI18n === "function" ? i18nMod.useI18n() : null;
const isEn = () => Boolean(_i18n && _i18n.isEn?.value);
const t = (key, params = {}, fallback = "") => (_i18n ? _i18n.t(key, params, fallback) : String(fallback || key).replace(/\{(\w+)\}/g, (_, k) => params[k] ?? ""));
const tt = (zh, en, params = {}) => (_i18n ? _i18n.tt(zh, en, params) : String(zh || "").replace(/\{(\w+)\}/g, (_, k) => params[k] ?? ""));

const props = defineProps({
  account: { type: Object, required: true },
  isCustomMailbox: { type: Boolean, default: false },
  total: { type: Number, default: 0 },
  loading: { type: Boolean, default: false },
  manualAliasLoading: { type: Boolean, default: false },
  receiveBadgeLabel: { type: String, default: "" },
  nativeHMEManaged: { type: Boolean, default: false },
  showInlineBack: { type: Boolean, default: false },
  backLabel: { type: String, default: "" },
});

const emit = defineEmits(["back", "refresh", "edit"]);
const router = useRouter();

const resolvedBackLabel = computed(() => {
  if (!props.backLabel) return tt("返回账号资产", "Back to Accounts");
  return isEn() && /[\u4e00-\u9fff]/.test(props.backLabel) ? "Back to Accounts" : props.backLabel;
});

const isFamilyMember = computed(() => {
  if (props.isCustomMailbox) return false;
  const status = String(props.account?.familyMembershipStatus || "").trim().toLowerCase();
  if (status === "organizer") return false;
  if (status === "member") return true;
  return props.account?.accountRole === "member";
});

const roleLabel = computed(() => {
  if (props.isCustomMailbox) return tt("自定义域名主号", "Custom Domain");
  return isFamilyMember.value ? tt("家庭子号", "Family Member") : tt("Apple 主号", "Apple Primary");
});

const regionBadgeLabel = computed(() => {
  if (props.isCustomMailbox) return "";
  const acct = props.account || {};
  return formatAccountRegionBadge(acct) || (acct.region === "cn" ? tt("中国大陆分区", "CN partition") : "");
});

const egressBadge = computed(() => {
  if (props.isCustomMailbox) return null;
  const p = props.account?.egressProfile || null;
  if (!p) return null;
  const country = p.countryCode || p.exitIp || "-";
  const typeLabel =
    p.ipType === "residential"
      ? t("accountsSec.form.proxyEgressTypeResidential", {}, "住宅 IP")
      : p.ipType === "isp"
        ? t("accountsSec.form.proxyEgressTypeIsp", {}, "ISP 宽带")
        : p.ipType === "datacenter"
          ? t("accountsSec.form.proxyEgressTypeDatacenter", {}, "机房 IP")
          : t("accountsSec.form.proxyEgressTypeUnknown", {}, "未识别");
  const tooltip = [p.exitIp, [p.countryCode, p.city].filter(Boolean).join(" "), p.timezone, p.asOrg]
    .filter(Boolean)
    .join(" · ");
  if (p.matchStatus === "datacenter_risk" || p.ipType === "datacenter") {
    return {
      className: "lg-badge--warn",
      label: t("accountsSec.detail.egressBadgeDatacenter", { country }, `机房出口 · ${country}`),
      tooltip,
    };
  }
  if (p.matchStatus === "region_mismatch") {
    return {
      className: "lg-badge--warn",
      label: t("accountsSec.detail.egressBadgeMismatch", { country }, `出口跨区 · ${country}`),
      tooltip,
    };
  }
  return {
    className: p.matchStatus === "matched" ? "lg-badge--ok" : "lg-badge--info",
    label: t("accountsSec.detail.egressBadgeMatched", { country, type: typeLabel }, `出口 ${country} · ${typeLabel}`),
    tooltip,
  };
});

const roleBadgeClass = computed(() => {
  if (props.isCustomMailbox) return "lg-badge--info";
  return isFamilyMember.value ? "lg-badge--warn" : "lg-badge--info";
});

const subtitleText = computed(() => {
  const parts = [];
  if (props.account?.name) {
    parts.push(tt("备注：{name}", "Note: {name}", { name: props.account.name }));
  }
  if (
    !props.isCustomMailbox &&
    props.account?.appleLoginId &&
    props.account.appleLoginId !== props.account.email
  ) {
    parts.push(tt("Apple 登录 ID：{id}", "Apple Login ID: {id}", { id: props.account.appleLoginId }));
  }
  return parts.join(" · ");
});

function navigatePortal(canonicalPath, fallbackName, query) {
  const resolved = router.resolve({ path: canonicalPath, query });
  if (resolved?.name && resolved.name !== "admin-not-found") {
    void router.push({ path: canonicalPath, query });
    return;
  }
  void router.push({ name: fallbackName, query });
}
</script>

<style scoped>
.account-detail-header {
  display: flex;
  flex-direction: column;
  gap: 12px;
  padding: 16px 18px;
  border-radius: 16px;
}

.account-detail-header__top {
  display: flex;
  align-items: flex-start;
  justify-content: space-between;
  flex-wrap: wrap;
  gap: 10px 16px;
}

.account-detail-header__identity {
  display: flex;
  flex: 1 1 280px;
  flex-direction: column;
  gap: 4px;
  min-width: 0;
}

.account-detail-header__title-row {
  display: flex;
  align-items: center;
  flex-wrap: wrap;
  gap: 8px;
}

.account-detail-header__title {
  margin: 0;
  font-size: 17px;
  font-weight: 700;
  color: var(--text);
  overflow-wrap: anywhere;
}

.account-detail-header__subtitle {
  margin: 0;
  font-size: 12px;
  line-height: 1.45;
  color: var(--text-secondary);
  overflow-wrap: anywhere;
}

.account-detail-header__actions {
  display: inline-flex;
  align-items: center;
  flex-wrap: wrap;
  gap: 8px;
}

.account-detail-header__actions :deep(.el-button + .el-button) {
  margin-left: 0;
}

.account-detail-header__bar {
  display: flex;
  align-items: center;
  justify-content: space-between;
  flex-wrap: wrap;
  gap: 10px 16px;
  padding-top: 10px;
  border-top: 1px solid var(--border);
}

.account-detail-header__metrics {
  display: flex;
  align-items: center;
  flex-wrap: wrap;
  gap: 8px 20px;
  margin: 0;
}

.account-detail-header__metric {
  display: inline-flex;
  align-items: baseline;
  gap: 6px;
}

.account-detail-header__metric dt {
  font-size: 12px;
  color: var(--text-secondary);
}

.account-detail-header__metric dd {
  margin: 0;
  font-size: 13px;
  font-weight: 600;
  color: var(--text);
  font-variant-numeric: tabular-nums lining-nums;
}

.account-detail-header__portals {
  display: flex;
  align-items: center;
  flex-wrap: wrap;
  gap: 6px;
}

.account-detail-portal-link {
  display: inline-flex;
  align-items: center;
  gap: 4px;
  padding: 4px 10px;
  border-radius: var(--lg-radius-pill);
  color: var(--primary);
  font-size: 12px;
  font-weight: 600;
  cursor: pointer;
  transition: background-color 160ms var(--lg-ease-out), border-color 160ms var(--lg-ease-out), color 160ms var(--lg-ease-out);
}

.account-detail-portal-link:hover {
  background: var(--primary-soft);
  border-color: var(--primary);
  color: var(--primary-dark);
}

.account-detail-portal-link:focus-visible {
  outline: 2px solid var(--focus-ring);
  outline-offset: 2px;
}
</style>
