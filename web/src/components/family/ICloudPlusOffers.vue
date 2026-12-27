<template>
  <div class="plus-offers">
    <div class="plus-balance">
      <template v-if="storeAuthenticated">
        <strong>{{ tt("Apple 账户余额", "Apple Account balance") }}</strong>
        <span class="plus-balance__value" :class="`is-${balancePresentation.state}`" aria-live="polite">
          {{ balancePresentation.display || balancePresentation.detailLabel }}
          <el-tag v-if="balancePresentation.isZero" type="info" effect="plain" size="small" disable-transitions>{{ tt("无余额", "Zero balance") }}</el-tag>
        </span>
        <time v-if="balancePresentation.observedAt && formatSyncTime(balancePresentation.observedAt)" class="field-help" :datetime="balancePresentation.observedAt">
          {{ tt("余额更新于 ", "Balance updated ") }}{{ formatSyncTime(balancePresentation.observedAt) }}
        </time>
      </template>
      <a href="https://apps.apple.com/redeem" target="_blank" rel="noopener noreferrer" referrerpolicy="no-referrer">
        {{ tt("前往 Apple 兑换礼品卡", "Redeem a gift card at Apple") }} ↗
      </a>
      <el-button size="small" plain :loading="refreshing" :disabled="!canRefresh || refreshing" @click="$emit('refresh')">
        {{ tt("刷新订阅与报价", "Refresh subscription and prices") }}
      </el-button>
      <span v-if="observedAt && formatSyncTime(observedAt)" class="field-help">{{ tt("更新于 ", "Synced ") }}{{ formatSyncTime(observedAt) }}</span>
    </div>
    <div v-if="history?.length" class="field-help">
      <strong>{{ tt("最近的礼品卡记录", "Recent gift card activity") }}</strong>
      <div v-for="(item, index) in history" :key="index" class="plus-balance">
        <span>{{ item.hint }}</span>
        <span>{{ cardStatus(item.state) }}</span>
        <time v-if="item.updatedAt" :datetime="item.updatedAt">{{ new Date(item.updatedAt).toLocaleString() }}</time>
      </div>
    </div>
    <p v-if="notice" class="field-help" role="status">{{ notice }}</p>
    <div class="plus-tiers">
      <article v-for="offer in offers" :key="offer.action" class="plus-tier lg-crystal-subrow">
        <strong>iCloud+ {{ offer.label }}</strong>
        <span>{{ offer.plan ? monthlyPrice(offer.plan) : tt("暂无实时报价", "No live price") }}</span>
        <el-button type="primary" size="small" :disabled="blocked || !offer.allowed" @click="open(offer)">
          {{ offer.button }}
        </el-button>
      </article>
    </div>
    <el-dialog
      v-model="visible" append-to-body destroy-on-close
      :title="tt('确认开通 iCloud+', 'Confirm iCloud+ subscription')"
      width="min(480px, calc(100vw - 28px))"
      :show-close="!loading" :close-on-click-modal="false" :close-on-press-escape="!loading"
    >
      <div v-if="selection" class="plus-confirm">
        <RequestAlert v-if="dialogError" :error="dialogError" closable @close="dialogError = null" />
        <el-alert
          v-if="quoteStale"
          type="warning"
          :closable="false"
          show-icon
          :title="tt('当前报价已变化或暂不可用，请关闭弹窗后重新选择最新报价。', 'This price quote has changed or is no longer available. Close this dialog and select the latest offer.')"
        />
        <span>{{ accountEmail || accountId }}</span>
        <strong>iCloud+ {{ selection.label }} · {{ monthlyPrice(selection.plan) }}</strong>
        <p>{{ tt("Apple 将从账户余额或默认付款方式扣取首月费用，此后按月自动续费。", "Apple will charge your balance or default payment method for the first month and renew monthly.") }}</p>
        <el-checkbox v-model="recurring" :disabled="loading">
          {{ tt("已确认价格并同意按月自动续费", "I confirm the price and monthly renewal") }}
        </el-checkbox>
        <template v-if="termsVersion">
          <a href="https://www.apple.com/legal/internet-services/itunes/" target="_blank" rel="noopener noreferrer" referrerpolicy="no-referrer">
            {{ tt("查看 Apple 媒体服务条款", "Read Apple Media Services terms") }} ↗
          </a>
          <el-checkbox v-model="accepted" :disabled="loading">
            {{ tt("我已阅读并同意 Store 条款（版本 {v}）", "I agree to the Store terms (version {v})", { v: termsVersion }) }}
          </el-checkbox>
        </template>
      </div>
      <template #footer>
        <el-button :disabled="loading" @click="visible = false">{{ t("common.cancel") }}</el-button>
        <el-button type="primary" :loading="loading" :disabled="!ready" @click="confirm">
          {{ tt("确认开通", "Subscribe") }}
        </el-button>
      </template>
    </el-dialog>
  </div>
</template>

<script setup>
import { computed, ref, shallowRef, watch } from "vue";
import { useI18n } from "../../i18n/index.js";
import RequestAlert from "../RequestAlert.vue";
import { formatPlanPrice, resolveStoreBalancePresentation } from "./icloudPlusHelpers.js";

const props = defineProps({
  accountId: { type: [String, Number], required: true },
  accountEmail: String,
  offers: { type: Array, required: true },
  balance: String,
  storeAuthenticated: Boolean,
  balanceKnown: Boolean,
  balanceObservedAt: String,
  history: Array,
  notice: String,
  blocked: Boolean,
  loading: Boolean,
  refreshing: Boolean,
  observedAt: String,
  canRefresh: Boolean,
  submit: { type: Function, required: true },
});
defineEmits(["refresh"]);
const { t, tt } = useI18n();
const balancePresentation = computed(() => resolveStoreBalancePresentation({
  storeSession: { status: props.storeAuthenticated ? "authenticated" : "not_configured" },
  balanceDisplay: props.balance,
  balanceKnown: props.balanceKnown,
  balanceObservedAt: props.balanceObservedAt || null,
}));
const visible = ref(false);
const selection = shallowRef(null);
const recurring = ref(false);
const accepted = ref(false);
const termsVersion = ref("");
const dialogError = ref(null);
const quoteStale = ref(false);
const ready = computed(() => visible.value && !props.blocked && !props.loading && !quoteStale.value &&
  selection.value?.allowed && recurring.value && (!termsVersion.value || accepted.value));

watch(() => props.accountId, () => {
  visible.value = false;
  dialogError.value = null;
  quoteStale.value = false;
});

watch(() => props.offers, (list) => {
  const cur = selection.value;
  if (!visible.value || !cur?.plan || !Array.isArray(list)) return;
  const matched = list.find((o) =>
    o && o.action === cur.action && o.allowed && o.plan &&
    o.plan.id === cur.plan.id && o.plan.bytes === cur.plan.bytes &&
    o.plan.currency === cur.plan.currency && o.plan.priceMinor === cur.plan.priceMinor);
  if (matched) {
    if (matched !== cur) selection.value = matched;
    quoteStale.value = false;
  } else {
    quoteStale.value = true;
  }
}, { flush: "sync" });

function formatSyncTime(value) {
  if (!value) return "";
  const date = new Date(value);
  return Number.isNaN(date.getTime()) ? "" : date.toLocaleTimeString();
}

function monthlyPrice(plan) {
  return (plan.priceDisplay || formatPlanPrice(plan)) + tt(" / 月", " / mo");
}

function open(offer) {
  if (props.blocked || !offer.allowed) return;
  selection.value = offer;
  recurring.value = accepted.value = false;
  termsVersion.value = "";
  dialogError.value = null;
  quoteStale.value = false;
  visible.value = true;
}

async function confirm() {
  if (!ready.value) return;
  dialogError.value = null;
  const res = await props.submit(selection.value.plan, termsVersion.value);
  if (typeof res === "string" && res) {
    termsVersion.value = res;
    accepted.value = false;
    return;
  }
  if (res && typeof res === "object" && res.keepOpen) {
    dialogError.value = res.error || null;
    if (res.stale) quoteStale.value = true;
    return;
  }
  visible.value = false;
}
function cardStatus(state) {
  switch (state) {
    case "completed": return tt("已入账", "Credited");
    case "rejected": return tt("未获受理", "Rejected");
    case "failed": return tt("兑换失败", "Failed");
    case "confirmation_required": return tt("请在 Apple 确认，勿重复兑换", "Confirm at Apple before trying again");
    case "pending": return tt("处理中，请勿重复兑换", "Pending. Do not retry.");
    default: return tt("结果未明，请先在 Apple 查看余额", "Unconfirmed. Check your Apple balance first.");
  }
}

</script>

<style scoped>
.plus-offers, .plus-confirm { display: grid; gap: 12px; overflow-wrap: anywhere; }
.plus-balance { display: flex; flex-wrap: wrap; gap: 8px 12px; align-items: center; font-size: 13px; font-variant-numeric: tabular-nums; }
.plus-balance__value { display: inline-flex; flex-wrap: wrap; align-items: center; gap: 6px; min-width: 0; max-width: 100%; }
.plus-balance__value.is-positive { color: var(--el-color-success); font-weight: 650; }
.plus-balance__value.is-pending { color: var(--text-secondary); }
.plus-balance a, .plus-confirm a { color: var(--primary); }
.plus-tiers { display: grid; gap: 10px; grid-template-columns: repeat(auto-fit, minmax(min(155px, 100%), 1fr)); }
.plus-tier { display: grid; gap: 8px; padding: 14px; border-radius: 14px; font-size: 13px; }
.plus-tier span { font-variant-numeric: tabular-nums; color: var(--text-secondary); }
.plus-confirm p, .plus-offers p { margin: 0; }
.plus-confirm .el-checkbox { height: auto; white-space: normal; }
.plus-confirm :deep(.el-checkbox__label) { white-space: normal; line-height: 1.5; }
</style>
