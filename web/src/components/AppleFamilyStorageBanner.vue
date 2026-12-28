<template>
  <div v-if="mode === 'strip'" class="apple-family-panel__strip">
    <div class="apple-family-panel__status-group">
      <el-tag :type="nativeStatusTagType" size="small" effect="plain" disable-transitions>{{ nativeStatusLabel }}</el-tag>
      <el-tag :type="roleTagType" size="small" effect="plain" disable-transitions>{{ roleSummaryLabel }}</el-tag>
      <el-tag v-if="snapshot?.member" :type="storageTagType" size="small" effect="plain" disable-transitions>{{ storageStatusLabel }}</el-tag>
      <el-tag v-if="overQuota" type="danger" size="small" effect="plain" disable-transitions>{{ tt("已超套餐容量", "Over Quota") }}</el-tag>
    </div>
    <div v-if="!accountLocked" class="apple-family-panel__actions">
      <el-button v-if="!nativeAuthenticated" type="primary" size="small" :disabled="nativeLoginDisabled" @click="$emit('open-login')">{{ loginLabel }}</el-button>
      <el-button v-else size="small" plain :disabled="nativeLoginDisabled" @click="$emit('open-reauth')">{{ reauthLabel }}</el-button>
      <el-button size="small" :icon="Refresh" :loading="refreshLoading" :disabled="refreshDisabled" @click="$emit('refresh')">{{ refreshLabel }}</el-button>
    </div>
  </div>
  <div v-else-if="mode === 'primary-summary'" class="apple-family-panel__summary-bar">
    <span v-if="snapshot?.storageBytes > 0">
      {{ poolTotalLabel }}<strong>{{ formattedStorageCapacity }}</strong>
      <template v-if="selfRemainingText !== '-'"> · {{ selfRemainingText }}</template>
    </span>
    <span v-if="snapshot?.member">
      {{ tt("成员：{n}/6", "Members: {n}/6", { n: familyMemberCount }) }}
      <el-tag v-if="familyMemberCount >= 6" size="small" type="warning" effect="plain" disable-transitions class="apple-family-storage-banner__full-tag">{{ tt("已满员", "Full") }}</el-tag>
    </span>
    <span>{{ tt("最近刷新：", "Last checked: ") }}{{ checkedAtText }}</span>
  </div>
  <div v-else-if="mode === 'member-summary'">
    <div v-if="snapshot?.member" class="apple-family-panel__summary-bar apple-family-panel__member-self-summary">
      <span>{{ tt("空间来源：", "Storage: ") }}<strong>{{ storageStatusLabel }}</strong></span>
      <span v-if="selfRemainingText !== '-'"><strong>{{ selfRemainingText }}</strong></span>
      <span v-else>{{ tt("剩余容量：-", "Remaining: -") }}</span>
      <span>
        {{ tt("家庭组：{n}/6", "Family: {n}/6", { n: familyMemberCount }) }}
        <el-tag v-if="familyMemberCount >= 6" size="small" type="warning" effect="plain" disable-transitions class="apple-family-storage-banner__full-tag">{{ tt("已满员", "Full") }}</el-tag>
      </span>
      <span>{{ tt("最近刷新：", "Last checked: ") }}{{ checkedAtText }}</span>
    </div>
    <p v-else class="field-help apple-family-storage-banner__note">{{ tt("当前未加入家庭组（{elig}）。", "Not in a family group ({elig}).", { elig: eligibilityLabel }) }}</p>
  </div>
</template>

<script setup>
import { Refresh } from "@element-plus/icons-vue";
import * as i18nMod from "../i18n/index.js";

const tt = (zh, en, p = {}) => (typeof i18nMod !== "undefined" ? i18nMod.tt(zh, en, p) : zh);

defineProps({
  mode: { type: String, required: true },
  snapshot: { type: Object, default: null },
  nativeAuthenticated: { type: Boolean, default: false },
  accountLocked: { type: Boolean, default: false },
  nativeStatusLabel: { type: String, default: "" },
  nativeStatusTagType: { type: String, default: "info" },
  roleSummaryLabel: { type: String, default: "" },
  roleTagType: { type: String, default: "info" },
  storageStatusLabel: { type: String, default: "" },
  storageTagType: { type: String, default: "info" },
  overQuota: { type: Boolean, default: false },
  nativeLoginDisabled: { type: Boolean, default: false },
  refreshLoading: { type: Boolean, default: false },
  refreshDisabled: { type: Boolean, default: false },
  loginLabel: { type: String, default: "" },
  reauthLabel: { type: String, default: "" },
  refreshLabel: { type: String, default: "" },
  poolTotalLabel: { type: String, default: "" },
  formattedStorageCapacity: { type: String, default: "" },
  selfRemainingText: { type: String, default: "-" },
  familyMemberCount: { type: Number, default: 0 },
  checkedAtText: { type: String, default: "" },
  eligibilityLabel: { type: String, default: "" },
});

defineEmits(["open-login", "open-reauth", "refresh"]);
</script>

<style scoped>
.apple-family-storage-banner__full-tag { margin-left: 4px; }
.apple-family-storage-banner__note { margin: 0; }
</style>
