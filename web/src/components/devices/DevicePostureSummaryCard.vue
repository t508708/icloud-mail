<template>
  <section class="td-posture-card td-tabular-nums lg-crystal-card lg-conic-rim" :aria-label="dcTt('订阅容量与设备身份状态', 'Storage & Device Posture')">
    <header class="td-posture-card__head">
      <div class="td-posture-card__title-group">
        <span class="td-posture-card__eyebrow">{{ dcTt("容量与身份姿态", "Storage & Identity Posture") }}</span>
        <h3>{{ dcTt("iCloud+ 存储容量与设备身份一致性", "iCloud+ Storage & Device Identity Posture") }}</h3>
      </div>
      <div class="td-posture-card__actions">
        <el-button size="small" plain :loading="loading" :disabled="!canViewAccount" @click="reload()">
          {{ dcTt("刷新体检", "Refresh") }}
        </el-button>
        <el-button size="small" type="primary" plain :disabled="!canViewAccount" @click="emit('open-fidelity-drawer')">
          {{ dcTt("设备健康诊断", "Diagnostics") }}
        </el-button>
      </div>
    </header>

    <RequestAlert v-if="error" :error="error" closable @close="error = null" />

    <div v-if="unsupported" class="td-posture-card__degraded lg-crystal-subrow" role="status">
      <strong>{{ dcTt("体检快照接口未启用", "Posture Snapshot Unavailable") }}</strong>
      <p>{{ dcTt("当前服务端未启用容量与身份快照接口，可点击右上角「设备健康诊断」查看实时详情。", "Posture snapshot endpoint is not enabled; open Diagnostics for live device checks.") }}</p>
    </div>

    <el-skeleton v-else-if="loading && !posture" :rows="3" animated />

    <div v-else-if="posture" class="td-posture-grid">
      <article class="td-posture-pane lg-crystal-subrow" data-optical-row="1">
        <div class="td-posture-pane__top">
          <div class="td-posture-pane__label">
            <span>{{ dcTt("Apple 云端订阅与存储", "Apple Cloud Storage") }}</span>
            <strong>{{ posture.icloud_plus.plan_label }}</strong>
          </div>
          <div class="td-posture-pane__tags">
            <el-tag size="small" :type="posture.icloud_plus.subscribed ? 'success' : 'info'" effect="plain" disable-transitions>
              {{ posture.icloud_plus.subscribed ? dcTt("iCloud+ 已生效", "iCloud+ Active") : dcTt("基础免费配额", "Free Tier") }}
            </el-tag>
            <el-tag size="small" :type="aliasQuotaSevere ? 'warning' : 'success'" effect="light" disable-transitions>
              {{ aliasQuotaSevere ? dcTt("别名接近上限", "Near Alias Limit") : (posture.icloud_plus.hme_quota_warn ? dcTt("别名存量平稳", "Alias Quota Moderate") : dcTt("别名配额充裕", "Alias Quota Healthy")) }}
            </el-tag>
          </div>
        </div>

        <div class="td-storage-meter">
          <div class="td-storage-meter__labels td-tabular-nums">
            <span>{{ storageCaliberLabel }}</span>
            <strong>{{ storageCaliberRightText }}</strong>
          </div>
          <div class="td-storage-meter__track" role="progressbar" :aria-valuenow="posture.icloud_plus.storage_usage_pct" aria-valuemin="0" aria-valuemax="100">
            <div class="td-storage-meter__fill" :class="storageToneClass" :style="{ width: `${posture.icloud_plus.storage_usage_pct}%` }" />
          </div>
        </div>

        <div class="td-posture-pane__foot td-tabular-nums">
          <span>{{ dcTt("活跃隐藏邮箱：", "Active Hide My Email: ") }}<strong>{{ posture.icloud_plus.hme_active_count }}</strong> / 750</span>
          <span v-if="aliasQuotaSevere" class="td-posture-warn-text">
            {{ dcTt("接近单号约 750 上限，建议分流至其他账号", "Approaching ~750 limit; allocate new aliases to other accounts") }}
          </span>
          <span v-else-if="posture.icloud_plus.hme_quota_warn">
            {{ dcTt("当前存量处于安全区间", "Current alias count is within safe limits") }}
          </span>
          <div class="td-posture-pane__links">
            <el-button v-if="!posture.icloud_plus.subscribed" link type="primary" size="small" @click="emit('navigate', { name: 'account-detail', params: { id: accountId }, query: { section: 'subscription', subtab: 'icloud', focus: 'icloud_plus' } })">{{ dcTt("管理 iCloud+ 套餐 ↗", "Manage iCloud+ ↗") }}</el-button>
            <el-button v-if="aliasQuotaSevere" link type="warning" size="small" @click="emit('navigate', { name: 'account-detail', params: { id: accountId }, query: { section: 'mail' } })">{{ dcTt("管理隐私邮箱 ↗", "Manage Aliases ↗") }}</el-button>
          </div>
        </div>
      </article>

      <article class="td-posture-pane lg-crystal-subrow" data-optical-row="1">
        <div class="td-posture-pane__top">
          <div class="td-posture-pane__label">
            <span>{{ dcTt("设备身份独立性评分", "Device Identity & Isolation Score") }}</span>
            <div class="td-score-line td-tabular-nums">
              <strong class="td-score-line__num">{{ displayedFidelityScore }}</strong>
              <span class="td-score-line__cap">/ 100</span>
            </div>
          </div>
          <el-tag size="small" :type="gradeMeta.tagType" effect="light" disable-transitions>
            {{ gradeMeta.label }}
          </el-tag>
        </div>

        <div class="td-identity-badges">
          <el-tag v-if="normalizedOsDisplay" size="small" type="info" effect="plain" disable-transitions>
            {{ normalizedOsDisplay }}
          </el-tag>
          <el-tag size="small" :type="posture.identity_check.persona_consistent ? 'success' : 'warning'" effect="plain" disable-transitions>
            {{ posture.identity_check.persona_consistent ? dcTt("设备画像一致", "Profile Consistent") : dcTt("设备画像偏差", "Profile Drift") }}
          </el-tag>
          <el-tag size="small" :type="posture.identity_check.locale_timezone_aligned ? 'success' : 'warning'" effect="plain" disable-transitions>
            {{ posture.identity_check.locale_timezone_aligned ? dcTt("区域 / 时区对齐", "Region & TZ Aligned") : dcTt("区域 / 时区偏移", "Region / TZ Mismatch") }}
          </el-tag>
          <el-tag size="small" :type="posture.identity_check.dual_channel_aligned ? 'success' : 'warning'" effect="plain" disable-transitions>
            {{ posture.identity_check.dual_channel_aligned ? dcTt("原生与网页通道一致", "Channels Aligned") : dcTt("通道待对齐", "Channels Unaligned") }}
          </el-tag>
          <el-tag v-if="virtualSharedAccounts > 1" size="small" type="warning" effect="plain" disable-transitions>
            {{ dcTt("虚拟指纹共用 ({n} 号)", "Virtual fingerprint shared ({n} accounts)", { n: virtualSharedAccounts }) }}
          </el-tag>
          <template v-else-if="externalSharedAccounts > 1">
            <el-tag size="small" type="success" effect="plain" disable-transitions>
              {{ dcTt("虚拟 Mac 指纹独立", "Virtual Mac Unique") }}
            </el-tag>
            <el-tag size="small" type="info" effect="plain" disable-transitions>
              {{ dcTt("外部真机跨 {n} 号", "External device on {n} accounts", { n: externalSharedAccounts }) }}
            </el-tag>
          </template>
        </div>

        <div v-if="passedChecksSummary" class="td-posture-checks-note">
          {{ dcTt("已核验：", "Verified: ") }}{{ passedChecksSummary }}
        </div>

        <div class="td-posture-pane__foot">
          <span v-if="virtualSharedAccounts > 1" class="td-posture-warn-text">
            {{ dcTt("同一虚拟 Mac 设备指纹被 {n} 个账号共用，请为各账号重置独立虚拟设备身份", "Same virtual Mac fingerprint is shared across {n} accounts; isolate each account's virtual device identity", { n: virtualSharedAccounts }) }}
          </span>
          <span v-else-if="externalSharedAccounts > 1" class="td-posture-info-text">
            {{ externalSharedNoticeText }}
          </span>
          <span v-else-if="failingChecksSummary" class="td-posture-warn-text">{{ failingChecksSummary }}</span>
          <span v-else>{{ dcTt("设备身份、区域路由与登录通道保持一致", "Device identity, region routing, and channels are aligned") }}</span>
          <div class="td-posture-pane__links">
            <el-button v-if="!posture.identity_check.persona_consistent || !posture.identity_check.locale_timezone_aligned" link type="warning" size="small" @click="emit('navigate', { name: 'account-edit', params: { id: accountId }, query: { focus: 'proxy' } })">{{ dcTt("对齐区域/代理 ↗", "Align Proxy ↗") }}</el-button>
            <el-button v-if="!posture.identity_check.dual_channel_aligned" link type="warning" size="small" @click="emit('navigate', { name: 'account-detail', params: { id: accountId }, query: { section: 'mail', focus: 'channels' } })">{{ dcTt("对齐登录通道 ↗", "Align Channels ↗") }}</el-button>
            <el-button link type="primary" size="small" @click="emit('open-fidelity-drawer')">{{ dcTt("诊断详情 ↗", "Details ↗") }}</el-button>
          </div>
        </div>
      </article>
    </div>
  </section>
</template>

<script setup>
import { computed, onBeforeUnmount, ref, watch } from "vue";
import {
  createAccountScopedResourceLoader,
  dcIsEnglish,
  dcTt,
  getDevicePosture,
  normalizeAppleOsDisplay,
  normalizeIdentityCheckItem,
  resolveDevicePostureIsolation,
  resolvePostureGradeMeta,
} from "../../api/admin.js";
import { useAuth } from "../../stores/auth.js";
import RequestAlert from "../RequestAlert.vue";
import { getAccountObservedSharedMaxCount, subscribeObservedAccountDevices } from "../aps/apsDeviceHelpers.js";

const props = defineProps({
  accountId: { type: [Number, String], required: true },
});
const emit = defineEmits(["open-fidelity-drawer", "navigate"]);

const auth = useAuth();
const canViewAccount = computed(() => !auth.state.sessionChecked || auth.canAccount(props.accountId, "view"));
const loading = ref(false);
const loadedOnce = ref(false);
const unsupported = ref(false);
const error = ref(null);
const posture = ref(null);
const observedTick = ref(0);
const unsubscribeObserved = subscribeObservedAccountDevices(() => { observedTick.value += 1; });

const loader = createAccountScopedResourceLoader(getDevicePosture, { getCurrentAccountId: () => props.accountId });
const isInitialLoading = computed(() => loading.value && !loadedOnce.value);
const aliasQuotaSevere = computed(() => (posture.value?.icloud_plus?.hme_active_count || 0) >= 700);
const observedSharedMeta = computed(() => {
  void observedTick.value;
  return getAccountObservedSharedMaxCount(props.accountId) || { maxSharedAccounts: 1, virtualSharedAccounts: 1, externalSharedAccounts: 1, externalSharedDevices: [] };
});
// Backend split fields (virtual_shared_account_count / external_shared_account_count) take precedence over legacy shared_account_count
const isolationMeta = computed(() => resolveDevicePostureIsolation(posture.value?.identity_check, observedSharedMeta.value));
const virtualSharedAccounts = computed(() => isolationMeta.value.virtualSharedAccounts);
const externalSharedAccounts = computed(() => isolationMeta.value.externalSharedAccounts);
const externalSharedNoticeText = computed(() => isolationMeta.value.externalSharedNoticeText);
const displayedFidelityScore = computed(() => isolationMeta.value.displayedFidelityScore);
const normalizedOsDisplay = computed(() => {
  const raw = posture.value?.identity_check?.os_display || observedSharedMeta.value?.osDisplay || "";
  return raw ? normalizeAppleOsDisplay(raw) : "";
});
const storageToneClass = computed(() => {
  if (isInitialLoading.value || !posture.value?.icloud_plus) return "is-normal";
  const pct = posture.value?.icloud_plus?.storage_usage_pct ?? 0;
  return pct >= 92 ? "is-danger" : pct >= 80 ? "is-warning" : "is-normal";
});
const gradeMeta = computed(() => {
  if (isInitialLoading.value || !posture.value?.identity_check) {
    return { label: dcTt("加载中…", "Loading…"), tagType: "info" };
  }
  if (virtualSharedAccounts.value > 1) {
    return { label: dcTt("虚拟指纹共用 ({n} 号)", "Virtual fingerprint shared ({n} accounts)", { n: virtualSharedAccounts.value }), tagType: "warning" };
  }
  return resolvePostureGradeMeta(posture.value?.identity_check?.grade);
});
const normalizedChecks = computed(() => {
  const rawChecks = posture.value?.identity_check?.checks;
  if (!Array.isArray(rawChecks)) return [];
  return rawChecks.map((item, idx) => (typeof item === "string" ? normalizeIdentityCheckItem(item, idx) : item));
});
const storageCaliberLabel = computed(() => {
  const plus = posture.value?.icloud_plus;
  if (!plus) return "-";
  if ((plus.storage_total_bytes || 0) > 0 && (plus.storage_used_bytes || 0) === 0) {
    return dcTt("配额上限 {total}（实时占用待刷新）", "Quota {total} (live usage pending)", { total: plus.storage_total_text });
  }
  const isFamily = /共享|family/i.test(String(plus.plan_label || ""));
  return `${isFamily ? dcTt("家庭共享池已用", "Family Pool Used") : dcTt("生效配额池已用", "Effective Quota Used")} ${plus.storage_used_text} / ${plus.storage_total_text}`;
});
const storageCaliberRightText = computed(() => {
  const plus = posture.value?.icloud_plus;
  if (!plus) return "-";
  if ((plus.storage_total_bytes || 0) > 0 && (plus.storage_used_bytes || 0) === 0) return dcTt("待刷新", "Pending");
  return `${plus.storage_usage_pct}%`;
});
function humanizeCheckLabel(label) {
  const str = String(label || "").trim();
  if (dcIsEnglish?.value) {
    return str.replace(/UDID\s*稳定/gi, "Stable UDID").replace(/核验项通过/g, "Verified").replace(/核验项待关注/g, "Attention").replace(/身份画像/g, "Device profile");
  }
  return str.replace(/\bPersona\b/gi, "身份画像");
}
const passedChecksSummary = computed(() => {
  const passed = normalizedChecks.value.filter((item) => item?.passed && item?.label);
  return passed.length ? passed.slice(0, 3).map((item) => humanizeCheckLabel(item.label)).join(" · ") : "";
});
const failingChecksSummary = computed(() => {
  const failed = normalizedChecks.value.filter((item) => item && !item.passed);
  if (!failed.length) return "";
  return `${dcTt("待关注：", "Attention: ")}${failed.slice(0, 2).map((item) => humanizeCheckLabel(item.label)).join(dcIsEnglish?.value ? ", " : "、")}`;
});

let activeAccountKey = "";
let dataOwnerKey = "";

function resetAccountScopedState(nextAccountKey = String(props.accountId ?? "").trim()) {
  activeAccountKey = nextAccountKey;
  dataOwnerKey = "";
  loader.cancel();
  posture.value = null;
  loadedOnce.value = false;
  unsupported.value = false;
  error.value = null;
  loading.value = false;
}

async function reload() {
  const currentKey = String(props.accountId ?? "").trim();
  if (currentKey !== activeAccountKey) resetAccountScopedState(currentKey);
  if (!canViewAccount.value) {
    loader.cancel(); dataOwnerKey = ""; posture.value = null; unsupported.value = false; error.value = null; loading.value = false;
    return;
  }
  await loader.load(props.accountId, {
    onReset: () => { dataOwnerKey = ""; posture.value = null; loadedOnce.value = false; unsupported.value = false; error.value = null; loading.value = false; },
    onStart: () => { if (dataOwnerKey !== currentKey) { posture.value = null; unsupported.value = false; } loading.value = true; error.value = null; },
    onSuccess: (data) => { dataOwnerKey = currentKey; loadedOnce.value = true; unsupported.value = false; posture.value = data; },
    onUnsupported: () => { dataOwnerKey = ""; loadedOnce.value = true; unsupported.value = true; posture.value = null; error.value = null; },
    onError: (err) => { if (dataOwnerKey !== currentKey) posture.value = null; loadedOnce.value = true; error.value = err; },
    onFinally: () => { loading.value = false; },
  });
}

watch(() => props.accountId, (nextId) => {
  resetAccountScopedState(String(nextId ?? "").trim());
  if (canViewAccount.value) void reload();
}, { immediate: true, flush: "sync" });

onBeforeUnmount(() => { unsubscribeObserved(); loader.dispose(); });
defineExpose({ reload });
</script>

<style scoped>
.td-tabular-nums { font-variant-numeric: tabular-nums; }
.td-posture-card { border-radius: 16px; padding: 16px 18px; display: flex; flex-direction: column; gap: 12px; }
.td-posture-card__head, .td-posture-pane__top { display: flex; justify-content: space-between; align-items: flex-start; gap: 10px; flex-wrap: wrap; }
.td-posture-card__title-group { display: flex; flex-direction: column; align-items: flex-start; gap: 6px; }
.td-posture-card__eyebrow { display: block; font-size: 11px; font-weight: 700; letter-spacing: 0.05em; text-transform: uppercase; color: var(--el-color-primary); line-height: 1.35; }
.td-posture-card__title-group h3 { margin: 0; font-size: 15px; font-weight: 700; line-height: 1.35; color: var(--el-text-color-primary); }
.td-posture-card__actions, .td-posture-pane__tags, .td-identity-badges, .td-posture-pane__links { display: flex; align-items: center; gap: 6px; flex-wrap: wrap; }
.td-posture-card__degraded { border: 1px dashed var(--el-border-color); border-radius: 12px; padding: 14px 16px; display: flex; flex-direction: column; gap: 6px; font-size: 12px; line-height: 1.55; color: var(--el-text-color-secondary); }
.td-posture-card__degraded strong { display: block; font-size: 13px; line-height: 1.4; color: var(--el-text-color-primary); }
.td-posture-card__degraded p { margin: 0; }
.td-posture-grid { display: grid; grid-template-columns: repeat(auto-fit, minmax(270px, 1fr)); gap: 12px; }
.td-posture-pane { border-radius: 12px; padding: 14px 16px; display: flex; flex-direction: column; justify-content: space-between; gap: 10px; }
.td-posture-pane__label { display: flex; flex-direction: column; gap: 5px; line-height: 1.4; }
.td-posture-pane__label > span { font-size: 12px; color: var(--el-text-color-secondary); }
.td-posture-pane__label > strong { font-size: 15px; color: var(--el-text-color-primary); }
.td-storage-meter { display: flex; flex-direction: column; gap: 6px; }
.td-storage-meter__labels { display: flex; justify-content: space-between; align-items: center; gap: 8px; font-size: 12px; color: var(--el-text-color-regular); }
.td-storage-meter__track { width: 100%; height: 8px; border-radius: 999px; background: var(--el-fill-color-dark); overflow: hidden; }
.td-storage-meter__fill { height: 100%; border-radius: 999px; transition: width 0.25s ease; background: var(--el-color-primary); }
.td-storage-meter__fill.is-warning { background: var(--el-color-warning); }
.td-storage-meter__fill.is-danger { background: var(--el-color-danger); }
.td-score-line { display: flex; align-items: baseline; gap: 4px; }
.td-score-line__num { font-size: 22px; font-weight: 800; line-height: 1.1; color: var(--el-text-color-primary); }
.td-score-line__cap { font-size: 12px; color: var(--el-text-color-secondary); }
.td-posture-checks-note { font-size: 11px; color: var(--el-text-color-secondary); }
.td-posture-pane__foot { display: flex; justify-content: space-between; align-items: center; gap: 8px; flex-wrap: wrap; font-size: 12px; color: var(--el-text-color-secondary); }
.td-posture-warn-text { color: var(--el-color-warning); }
.td-posture-info-text { color: var(--el-text-color-secondary); }
</style>
