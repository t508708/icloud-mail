<template>
  <Transition name="lg-enter" mode="out-in">
    <section
      v-if="resolvedActionableCount > 0"
      key="priority-active"
      v-liquid-specular
      class="lg-surface lg-tier-3 lg-refract lg-conic-rim lg-crystal-panel cockpit-priority cockpit-priority--active"
      :aria-label="t('dashboard.priorityTitle')"
    >
      <div class="cockpit-priority__head">
        <div class="cockpit-priority__lead">
          <span class="cockpit-priority__icon" aria-hidden="true"><el-icon><WarningFilled /></el-icon></span>
          <div class="cockpit-priority__title-row">
            <h3>{{ t("dashboard.priorityTitle") }}</h3>
            <span class="lg-badge lg-badge--err lg-tabular">{{ resolvedBadgeText }}</span>
          </div>
        </div>
        <div class="cockpit-priority__pills lg-tabular">
          <button v-if="pendingChallengesCount > 0" type="button" class="priority-jump lg-motion-press" @click="$emit('navigate', { name: 'approvals' })">
            <span>{{ t("nav.challenges") }}</span><strong>{{ pendingChallengesText || pendingChallengesCount }}</strong><el-icon aria-hidden="true"><ArrowRight /></el-icon>
          </button>
          <button v-if="unattributedCount > 0" type="button" class="priority-jump lg-motion-press" @click="$emit('navigate', { name: 'inbox', query: { tab: 'unattributed' } })">
            <span>{{ tt("待归属邮件", "Unassigned Mail") }}</span><strong>{{ unattributedText || unattributedCount }}</strong><el-icon aria-hidden="true"><ArrowRight /></el-icon>
          </button>
        </div>
      </div>
      <p v-if="degradedNotice" class="cockpit-priority__subnotice" role="status">{{ degradedNotice }}</p>
      <ul class="cockpit-attention-list">
        <template v-if="attentionAccounts.length > 0">
          <li v-for="item in attentionAccounts" :key="`acc-${item.id}`" class="cockpit-attention-row lg-crystal-subrow">
            <div class="cockpit-attention-row__main">
              <div class="cockpit-attention-row__id">
                <strong>{{ formatAccountName(item.name) }}</strong>
                <code class="key-prefix">{{ item.email }}</code>
                <span class="lg-badge" :class="reasonMeta(item.reason).tone">{{ reasonMeta(item.reason).label }}</span>
              </div>
              <p>{{ formatDetailText(item.detail) }}</p>
            </div>
            <div class="cockpit-attention-row__actions">
              <el-button size="small" plain @click="$emit('navigate', { name: 'devices', query: { account: String(item.id), action: 'open_doctor' } })">
                {{ tt("设备诊断", "Diagnose") }}
              </el-button>
              <el-button type="primary" plain size="small" @click="$emit('navigate', { name: 'account-detail', params: { id: item.id }, query: { action: 'connect_all' } })">
                {{ tt("去处理", "Fix") }}
              </el-button>
            </div>
          </li>
        </template>
        <template v-else-if="coreBrokenCapabilities.length > 0">
          <li v-for="cap in coreBrokenCapabilities" :key="`cap-${cap.key}`" class="cockpit-attention-row lg-crystal-subrow">
            <div class="cockpit-attention-row__main">
              <div class="cockpit-attention-row__id">
                <strong>{{ formatCapabilityText(cap.text) }}</strong>
                <span class="lg-badge" :class="cap.severity === 'err' ? 'lg-badge--err' : 'lg-badge--warn'">
                  {{ cap.severity === "err" ? tt("待恢复", "Needs recovery") : tt("恢复中", "Recovering") }}
                </span>
              </div>
              <p>{{ tt("点击前往对应页面排查并恢复连接。", "Open the target page to diagnose and restore connection.") }}</p>
            </div>
            <div class="cockpit-attention-row__actions">
              <el-button type="primary" plain size="small" @click="$emit('navigate', cap.to)">
                {{ tt("去处理", "Open") }}
              </el-button>
            </div>
          </li>
        </template>
        <li
          v-for="(ch, idx) in normalizedChallengeCards"
          :key="`ch-${ch.id ?? idx}`"
          class="cockpit-attention-row lg-crystal-subrow"
        >
          <div class="cockpit-attention-row__main">
            <div class="cockpit-attention-row__id">
              <strong>{{ ch.title }}</strong>
              <span class="lg-badge lg-badge--warn">{{ t("nav.challenges") }}</span>
            </div>
            <p>{{ ch.detail }}</p>
          </div>
          <div class="cockpit-attention-row__actions">
            <el-button type="primary" plain size="small" @click="$emit('navigate', { name: 'approvals', query: { status: 'pending' } })">
              {{ tt("去验证", "Verify") }}
            </el-button>
          </div>
        </li>
        <li
          v-for="(msg, idx) in normalizedUnattributedCards"
          :key="`unattr-${msg.id ?? idx}`"
          class="cockpit-attention-row lg-crystal-subrow"
        >
          <div class="cockpit-attention-row__main">
            <div class="cockpit-attention-row__id">
              <strong>{{ msg.title }}</strong>
              <span class="lg-badge lg-badge--warn">{{ tt("待归属", "Unassigned") }}</span>
            </div>
            <p>{{ msg.detail }}</p>
          </div>
          <div class="cockpit-attention-row__actions">
            <el-button type="primary" plain size="small" @click="$emit('navigate', { name: 'inbox', query: { tab: 'unattributed' } })">
              {{ tt("去处理", "Assign") }}
            </el-button>
          </div>
        </li>
      </ul>
    </section>
    <section
      v-else-if="degradedNotice"
      key="priority-degraded"
      class="lg-surface lg-tier-3 lg-refract lg-conic-rim lg-crystal-panel cockpit-priority cockpit-priority--calm cockpit-priority--degraded"
      role="status"
    >
      <span class="cockpit-priority__warn-icon" aria-hidden="true"><el-icon><WarningFilled /></el-icon></span>
      <p class="cockpit-priority__calm-text">
        <strong>{{ tt("收信正常 · 部分状态暂未刷新", "Mail healthy · Partial status stale") }}</strong>
        <span>{{ degradedNotice }}</span>
      </p>
    </section>
    <section
      v-else
      key="priority-calm"
      class="lg-surface lg-tier-3 lg-refract lg-conic-rim lg-crystal-panel cockpit-priority cockpit-priority--calm"
      role="status"
    >
      <span class="cockpit-priority__ok-icon" aria-hidden="true"><el-icon><CircleCheckFilled /></el-icon></span>
      <p class="cockpit-priority__calm-text">
        <strong>{{ t("dashboard.priorityClearTitle") }}</strong>
        <span>{{ calmDetailText }}</span>
      </p>
    </section>
  </Transition>
</template>

<script setup>
import { ArrowRight, CircleCheckFilled, WarningFilled } from "@element-plus/icons-vue";
import { computed } from "vue";
import { vLiquidSpecular } from "../../composables/useLiquidMotion.js";
import { useI18n } from "../../i18n/index.js";
import { humanizeCockpitText, resolveCockpitReasonMeta } from "../../utils/cockpitAlertSemantics.js";
import { resolveUnattributedMessageFields } from "../../utils/inbox.js";

const props = defineProps({
  attentionAccounts: { type: Array, default: () => [] },
  abnormalCapabilities: { type: Array, default: () => [] },
  pendingChallenges: { type: Array, default: () => [] },
  unattributedMessages: { type: Array, default: () => [] },
  pendingChallengesCount: { type: Number, default: 0 },
  pendingChallengesText: { type: String, default: "" },
  unattributedCount: { type: Number, default: 0 },
  unattributedText: { type: String, default: "" },
  totalActionableCount: { type: Number, default: 0 },
  totalBadgeText: { type: String, default: "" },
  degradedNotice: { type: String, default: "" },
  standbySleepChannels: { type: Number, default: 0 },
  scheduledJobsCount: { type: Number, default: 0 },
});
defineEmits(["navigate"]);

const { locale, t, tt } = useI18n();
const reasonMeta = (r) => {
  void locale.value;
  return resolveCockpitReasonMeta(r);
};
const formatAccountName = (name) => humanizeCockpitText(name, tt("未命名账号", "Unnamed Account"));
const formatDetailText = (detail) => humanizeCockpitText(detail, tt("请检查账号连接或登录状态", "Check account connection or login session"));
const formatCapabilityText = (text) => humanizeCockpitText(text, tt("通道异常", "Channel issue"));

const coreBrokenCapabilities = computed(() =>
  (Array.isArray(props.abnormalCapabilities) ? props.abnormalCapabilities : []).filter(
    (cap) => cap && !cap.standby && cap.severity === "err",
  ),
);

const normalizedChallengeCards = computed(() => {
  void locale.value;
  const count = Math.max(0, Math.trunc(Number(props.pendingChallengesCount) || 0));
  if (count <= 0) return [];
  const rawItems = Array.isArray(props.pendingChallenges) ? props.pendingChallenges.slice(0, count) : [];
  if (rawItems.length > 0) {
    const cards = rawItems.map((item, i) => ({
      id: item?.id ?? `c-${i}`,
      title: humanizeCockpitText(
        item?.accountEmail || item?.email || `${tt("验证请求", "Verification")} #${item?.id ?? i + 1}`,
        tt("两步验证请求", "2FA Request"),
      ),
      detail: humanizeCockpitText(
        item?.prompt || item?.channel || tt("需填写验证码或确认设备登录", "Enter verification code or approve sign-in"),
        tt("前往待办验证完成确认", "Open Verifications to complete"),
      ),
    }));
    if (count > cards.length) {
      const rest = count - cards.length;
      cards.push({
        id: "c-more",
        title: tt(`另有 ${rest} 项待办验证`, `${rest} more pending verifications`),
        detail: tt("前往待办验证批量处理。", "Open Verifications to handle all."),
      });
    }
    return cards;
  }
  return [{
    id: "c-summary",
    title: tt(`待办验证 (${props.pendingChallengesText || count})`, `Pending Verifications (${props.pendingChallengesText || count})`),
    detail: tt("存在待确认的 Apple 登录验证。", "Apple sign-in verification requires attention."),
  }];
});

const normalizedUnattributedCards = computed(() => {
  void locale.value;
  const count = Math.max(0, Math.trunc(Number(props.unattributedCount) || 0));
  if (count <= 0) return [];
  const rawItems = Array.isArray(props.unattributedMessages) ? props.unattributedMessages.slice(0, count) : [];
  if (rawItems.length > 0) {
    const cards = rawItems.map((item, i) => {
      const fields = resolveUnattributedMessageFields(item, i);
      return {
        id: item?.id ?? `u-${i}`,
        title: fields.title || tt("待归属邮件", "Unassigned Mail"),
        detail: fields.detail || tt("前往收件箱手动指定归属", "Assign recipient in Inbox"),
      };
    });
    if (count > cards.length) {
      const rest = count - cards.length;
      cards.push({
        id: "u-more",
        title: tt(`另有 ${rest} 封待归属邮件`, `${rest} more unassigned messages`),
        detail: tt("前往收件箱批量处理。", "Open Inbox to assign."),
      });
    }
    return cards;
  }
  return [{
    id: "u-summary",
    title: tt(`待归属邮件 (${props.unattributedText || count})`, `Unassigned Mail (${props.unattributedText || count})`),
    detail: tt("收到未匹配隐私邮箱的邮件，请前往收件箱处理。", "Received mail without a matched alias."),
  }];
});

const renderedPrimaryCount = computed(() =>
  props.attentionAccounts.length > 0 ? props.attentionAccounts.length : coreBrokenCapabilities.value.length,
);

const resolvedActionableCount = computed(
  () =>
    renderedPrimaryCount.value +
    normalizedChallengeCards.value.length +
    normalizedUnattributedCards.value.length,
);

const resolvedBadgeText = computed(() =>
  t("dashboard.attentionSummary", { count: resolvedActionableCount.value }),
);
const calmDetailText = computed(() => {
  const standbyCount = Math.max(0, Math.trunc(Number(props.standbySleepChannels) || 0));
  if (standbyCount > 0) {
    return `${t("dashboard.priorityClearBody")} ${t("dashboard.priorityStandbyNote", { count: standbyCount })}`;
  }
  return t("dashboard.priorityClearBody");
});
</script>

<style scoped>
.cockpit-priority {
  border-radius: var(--lg-radius-lg, 16px);
}
.cockpit-priority--active {
  display: flex;
  flex-direction: column;
  gap: 14px;
  padding: 20px;
}
.cockpit-priority__head { display: flex; align-items: center; justify-content: space-between; flex-wrap: wrap; gap: 12px 16px; }
.cockpit-priority__lead { display: flex; align-items: center; gap: 12px; min-width: 0; }
.cockpit-priority__icon {
  display: grid;
  width: 34px;
  height: 34px;
  flex: 0 0 34px;
  place-items: center;
  border-radius: 10px;
  background: var(--lg-err-bg);
  border: 1px solid var(--lg-err-rim);
  color: var(--lg-err-fg);
  font-size: 17px;
}
.cockpit-priority__title-row { display: flex; align-items: center; flex-wrap: wrap; gap: 8px; }
.cockpit-priority__title-row h3 { font-size: 15px; font-weight: 680; color: var(--lg-text-strong); }
.cockpit-priority__pills { display: flex; align-items: center; flex-wrap: wrap; gap: 8px; }
.priority-jump {
  display: inline-flex;
  align-items: center;
  gap: 8px;
  padding: 6px 12px;
  border-radius: 10px;
  border: 1px solid var(--lg-warn-rim);
  background: var(--lg-warn-bg);
  color: var(--lg-warn-fg);
  font-size: 12.5px;
  font-weight: 640;
  cursor: pointer;
}
.priority-jump strong { font-size: 13.5px; font-weight: 740; }
.cockpit-priority__subnotice { padding: 8px 12px; border-radius: 8px; background: var(--lg-warn-bg); border: 1px solid var(--lg-warn-rim); color: var(--lg-warn-fg); font-size: 12px; }
.cockpit-attention-list { list-style: none; margin: 0; padding: 0; display: flex; flex-direction: column; gap: 8px; }
.cockpit-attention-row {
  display: flex;
  align-items: center;
  justify-content: space-between;
  flex-wrap: wrap;
  gap: 10px 14px;
  padding: 12px 14px;
  border-radius: 10px;
  background: var(--lg-row-bg);
  border: 1px solid var(--lg-row-border);
}
.cockpit-attention-row__main { display: flex; flex-direction: column; gap: 4px; min-width: 0; }
.cockpit-attention-row__id { display: flex; align-items: center; flex-wrap: wrap; gap: 8px; font-size: 13px; }
.cockpit-attention-row__main p { font-size: 12px; color: var(--lg-text-body); }
.cockpit-attention-row__actions { display: inline-flex; align-items: center; gap: 6px; flex-wrap: wrap; }
.cockpit-priority--calm { display: flex; align-items: center; gap: 12px; padding: 14px 18px; }
.cockpit-priority__ok-icon,
.cockpit-priority__warn-icon { display: grid; width: 28px; height: 28px; flex: 0 0 28px; place-items: center; border-radius: 8px; font-size: 16px; }
.cockpit-priority__ok-icon { background: var(--lg-ok-bg); color: var(--lg-ok-fg); }
.cockpit-priority__warn-icon { background: var(--lg-warn-bg); color: var(--lg-warn-fg); }
.cockpit-priority__calm-text { display: flex; flex-wrap: wrap; align-items: baseline; gap: 4px 10px; font-size: 12.8px; color: var(--lg-text-body); }
.cockpit-priority__calm-text strong { color: var(--lg-text-strong); font-weight: 660; }
</style>
