<template>
  <div class="account-not-found-wrap">
    <EmptyState
      :title="tt('账号 #{id} 不存在或已被移除', 'Account #{id} Not Found', { id: displayId })"
      :description="descriptionText"
    >
      <div class="account-not-found__actions">
        <el-button type="primary" :icon="Back" @click="emit('back')">
          {{ tt("返回账号资产列表", "Back to Accounts") }}
        </el-button>
        <el-button plain :icon="Refresh" @click="emit('retry')">
          {{ tt("重新尝试", "Retry") }}
        </el-button>
      </div>

      <nav
        v-if="availableAccounts.length > 0"
        class="account-not-found__shortcuts"
        :aria-label="tt('可用主号快捷跳转', 'Switch to available account')"
      >
        <span class="account-not-found__shortcuts-label">{{ tt("快速切换可用账号：", "Switch to an active account:") }}</span>
        <div class="account-not-found__chips">
          <button
            v-for="item in availableAccounts"
            :key="item.id"
            type="button"
            class="account-not-found__chip lg-crystal-pill lg-tabular"
            @click="emit('switch-account', item.id)"
          >
            <strong>#{{ item.id }}</strong>
            <span>{{ formatAccountLabel(item) }}</span>
          </button>
        </div>
      </nav>
    </EmptyState>
  </div>
</template>

<script setup>
import { Back, Refresh } from "@element-plus/icons-vue";
import { computed } from "vue";
import * as i18nMod from "../../i18n/index.js";
import EmptyState from "../EmptyState.vue";

const _i18n = typeof i18nMod !== "undefined" && typeof i18nMod.useI18n === "function" ? i18nMod.useI18n() : null;
const tt = (zh, en, params = {}) => (_i18n ? _i18n.tt(zh, en, params) : String(zh || "").replace(/\{(\w+)\}/g, (_, k) => params[k] ?? ""));

const props = defineProps({
  accountId: { type: [String, Number], default: "" },
  availableAccounts: { type: Array, default: () => [] },
});

const emit = defineEmits(["back", "retry", "switch-account"]);

const displayId = computed(() => String(props.accountId || "").trim() || tt("未知", "Unknown"));

const descriptionText = computed(() =>
  props.availableAccounts.length > 0
    ? tt("该账号不存在或已被移除。可返回列表或直接切换到下方可用账号。", "This account does not exist or was removed. Return to the list or switch to an account below.")
    : tt("该账号不存在或已被移除，请返回账号列表查看当前有效账号。", "This account does not exist or was removed. Return to the accounts list."),
);

function formatAccountLabel(item) {
  if (item?.mailboxType === "custom" && item?.emailSuffix) {
    return `@${item.emailSuffix}`;
  }
  return item?.email || item?.name || tt("主号 #{id}", "Account #{id}", { id: item?.id });
}
</script>

<style scoped>
.account-not-found-wrap {
  width: 100%;
  max-width: 100%;
  min-width: 0;
  box-sizing: border-box;
}
.account-not-found__actions {
  display: flex;
  align-items: center;
  justify-content: center;
  flex-wrap: wrap;
  gap: 10px;
}
.account-not-found__shortcuts {
  margin-top: 16px;
  padding-top: 14px;
  border-top: 1px dashed var(--border);
  display: flex;
  flex-direction: column;
  align-items: center;
  gap: 10px;
}
.account-not-found__shortcuts-label {
  font-size: 12px;
  color: var(--text-secondary);
}
.account-not-found__chips {
  display: flex;
  align-items: center;
  justify-content: center;
  flex-wrap: wrap;
  gap: 8px;
}
.account-not-found__chip {
  display: inline-flex;
  align-items: center;
  gap: 6px;
  padding: 5px 12px;
  border-radius: 999px;
  border: 1px solid color-mix(in srgb, var(--primary) 28%, var(--border));
  color: var(--text);
  font-size: 12px;
  line-height: 1.4;
  cursor: pointer;
}
.account-not-found__chip strong {
  color: var(--primary);
  font-weight: 600;
}
.account-not-found__chip:hover {
  background: var(--primary-soft);
  border-color: var(--primary);
}
</style>
