<template>
  <section class="aps-approvals lg-surface lg-surface--card lg-crystal-panel lg-conic-rim">
    <div class="aps-approvals__head">
      <div>
        <span class="aps-approvals__kicker">{{ tt("实时登录确认", "Live Sign-In Approvals") }}</span>
        <h4 class="aps-approvals__title">
          {{ tt("收到 {n} 条待确认请求", "{n} pending approval request(s)", { n: pendingEvents.length }) }}
        </h4>
      </div>
      <span v-if="!nativeAuthenticated" class="aps-approvals__auth-tip">
        {{ tt("需先完成原生设备登录后方可点击允许或拒绝", "Complete trusted device sign-in first to approve or deny") }}
      </span>
    </div>

    <div class="aps-approvals__list">
      <article
        v-for="ev in pendingEvents"
        :key="ev.txnid"
        class="aps-event-row is-pending lg-crystal-subrow"
      >
        <div class="aps-event-row__main">
          <div class="aps-event-row__title">
            <el-tag size="small" type="warning" effect="plain">
              {{ commandShortTag(ev) }}
            </el-tag>
            <strong>{{ localizeEventTitle(ev) }}</strong>
            <span v-if="ev.receivedAt" class="aps-event-row__time">
              {{ formatTime(ev.receivedAt, { seconds: true }) }}
            </span>
          </div>
          <p v-if="ev.body" class="aps-event-row__body">{{ ev.body }}</p>
        </div>

        <div class="aps-event-row__actions">
          <template v-if="ev.command === 100">
            <el-button
              type="primary"
              size="small"
              :loading="respondingTxn === ev.txnid"
              :disabled="actionBlocked || !nativeAuthenticated"
              @click="emit('respond-sign-in', ev.txnid, 'approve', true)"
            >
              {{ resolvedApproveLabel }}
            </el-button>
            <el-button
              type="danger"
              plain
              size="small"
              :loading="respondingTxn === ev.txnid"
              :disabled="actionBlocked || !nativeAuthenticated"
              @click="emit('respond-sign-in', ev.txnid, 'deny', false)"
            >
              {{ tt("拒绝", "Deny") }}
            </el-button>
          </template>
          <template v-else-if="ev.command === 700 && ev.circleStep === 1">
            <el-button
              type="primary"
              size="small"
              :loading="respondingTxn === ev.txnid"
              :disabled="actionBlocked || !nativeAuthenticated"
              @click="emit('approve-circle', ev.txnid)"
            >
              {{ tt("批准并生成配对码", "Approve & Generate Code") }}
            </el-button>
          </template>
        </div>
      </article>
    </div>

    <details v-if="processedEvents.length > 0" class="aps-history-fold">
      <summary class="aps-history-fold__summary">
        {{ tt("最近已处理记录 ({n})", "Recent Processed ({n})", { n: processedEvents.length }) }}
      </summary>
      <div class="aps-history-fold__list">
        <div
          v-for="ev in processedEvents"
          :key="`${ev.txnid}-${ev.respondedAction}`"
          class="aps-history-item"
        >
          <span class="aps-history-item__title">
            {{ localizeEventTitle(ev) }}
          </span>
          <div class="aps-history-item__meta">
            <el-tag size="small" effect="plain">
              {{ respondedLabel(ev.respondedAction) }}
            </el-tag>
            <span v-if="ev.receivedAt" class="aps-event-row__time">
              {{ formatTime(ev.receivedAt, { seconds: true }) }}
            </span>
          </div>
        </div>
      </div>
    </details>
  </section>
</template>

<script setup>
import { computed } from "vue";
import * as i18nMod from "../../i18n/index.js";
import { formatTime } from "../../utils/format.js";

defineOptions({ name: "APSSignInApprovalsSection" });

const _i18n = typeof i18nMod !== "undefined" && typeof i18nMod.useI18n === "function" ? i18nMod.useI18n() : null;
const tt = (zh, en, params = {}) =>
  _i18n ? _i18n.tt(zh, en, params) : String(zh || "").replace(/\{(\w+)\}/g, (_, k) => params[k] ?? "");
const isEn = () => Boolean(_i18n?.isEnglish?.value);

const props = defineProps({
  pendingEvents: { type: Array, default: () => [] },
  allEvents: { type: Array, default: () => [] },
  respondingTxn: { type: String, default: "" },
  actionBlocked: { type: Boolean, default: false },
  nativeAuthenticated: { type: Boolean, default: false },
  approveLabel: { type: String, default: "" },
});

const emit = defineEmits(["respond-sign-in", "approve-circle"]);

const resolvedApproveLabel = computed(() =>
  !props.approveLabel || props.approveLabel === "允许并显示验证码"
    ? tt("允许并显示验证码", "Allow & Show Code")
    : props.approveLabel,
);

const processedEvents = computed(() =>
  (props.allEvents || []).filter((ev) => Boolean(ev?.respondedAction)).slice(0, 8),
);

function commandShortTag(ev) {
  if (ev.command === 100) return tt("登录请求", "Sign-In");
  if (ev.command === 700) return tt("新设备配对 #{step}", "Device Pairing #{step}", { step: ev.circleStep || 1 });
  if (ev.command === 400) return tt("已取消", "Cancelled");
  if (ev.command === 1200) return tt("设备变更", "Device Change");
  return tt("事件 {cmd}", "Event {cmd}", { cmd: ev.command });
}

function commandLabel(cmd) {
  return (
    {
      100: tt("收到新的 Apple ID 登录请求", "Received new Apple ID sign-in request"),
      400: tt("登录请求已取消", "Sign-in request cancelled"),
      700: tt("收到新设备配对请求", "Received new device pairing request"),
      1200: tt("受信任设备状态变更", "Trusted device state changed"),
    }[cmd] || tt("推送事件 ({cmd})", "Push Event ({cmd})", { cmd })
  );
}

function localizeEventTitle(ev) {
  const raw = String(ev?.title || "").trim();
  if (!raw || (isEn() && /[\u4e00-\u9fff]/.test(raw))) return commandLabel(ev?.command);
  return raw;
}

function respondedLabel(action) {
  return (
    {
      approve: tt("已允许", "Approved"),
      deny: tt("已拒绝", "Denied"),
      circle_approved: tt("已批准配对", "Pairing Approved"),
    }[action] || action
  );
}
</script>

<style scoped>
.aps-approvals {
  padding: 16px 18px;
  border-radius: 16px;
  border: 1px solid color-mix(in srgb, var(--el-color-warning) 44%, var(--lg-border-2, var(--line-soft)));
  display: flex;
  flex-direction: column;
  gap: 12px;
}
.aps-approvals__head { display: flex; align-items: flex-start; justify-content: space-between; flex-wrap: wrap; gap: 8px; }
.aps-approvals__kicker { display: block; font-size: 11px; font-weight: 700; letter-spacing: 0.04em; color: var(--el-color-warning); }
.aps-approvals__title { margin: 4px 0 0; font-size: 15px; font-weight: 700; color: var(--lg-text-strong, var(--ink)); }
.aps-approvals__auth-tip { font-size: 12px; color: var(--el-color-warning); }
.aps-approvals__list { display: flex; flex-direction: column; gap: 10px; }
.aps-event-row {
  display: flex;
  align-items: center;
  justify-content: space-between;
  flex-wrap: wrap;
  gap: 12px;
  padding: 12px 14px;
  border-radius: 12px;
}
.aps-event-row__main { min-width: 0; flex: 1 1 220px; display: flex; flex-direction: column; gap: 4px; }
.aps-event-row__title { display: flex; align-items: center; flex-wrap: wrap; gap: 8px; font-size: 13.5px; color: var(--lg-text-strong, var(--ink)); }
.aps-event-row__time { font-size: 12px; color: var(--lg-text-subtle, var(--muted)); }
.aps-event-row__body { margin: 0; font-size: 12.5px; line-height: 1.5; color: var(--lg-text-body, var(--ink)); word-break: break-word; }
.aps-event-row__actions { display: flex; align-items: center; flex-wrap: wrap; gap: 8px; }
.aps-history-fold { border-top: 1px dashed var(--lg-row-divider, var(--line-soft)); padding-top: 10px; }
.aps-history-fold__summary { cursor: pointer; font-size: 12.5px; color: var(--lg-text-subtle, var(--muted)); }
.aps-history-fold__list { margin-top: 8px; display: flex; flex-direction: column; gap: 6px; }
.aps-history-item { display: flex; align-items: center; justify-content: space-between; flex-wrap: wrap; gap: 8px; font-size: 12.5px; color: var(--lg-text-body, var(--ink)); }
.aps-history-item__meta { display: inline-flex; align-items: center; gap: 8px; }
@media (max-width: 768px) {
  .aps-approvals { padding: 16px; }
  .aps-event-row { padding: 10px 12px; }
}
</style>
