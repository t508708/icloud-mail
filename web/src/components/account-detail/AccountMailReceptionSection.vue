<template>
  <section class="section-block section-block--compact lg-crystal-card lg-conic-rim" aria-labelledby="connection-section-heading">
    <SectionHeader
      id="connection-section-heading"
      data-title="邮件接收"
      :title="tt('邮件接收', 'Mail Reception')"
      :description="tt('访问取件地址或取件 API 时才读取对应邮箱正文与验证码。', 'Fetches mail bodies and verification codes on demand via pickup link or API.')"
    >
      <template #actions>
        <el-tag
          v-if="!isCustomMailbox && account.receiveMode === 'apple_native' && !account.receiverId"
          type="success"
          size="small"
          effect="plain"
        >
          {{ tt("Apple 原生邮件直连", "Apple Native Direct Mail") }}
        </el-tag>
        <el-radio-group
          v-if="canUseWebMail"
          size="small"
          :model-value="account.mailTransport"
          :disabled="!account.enabled || syncActive || mailTransportLoading || mutationPending"
          :aria-label="tt('邮件接收通道', 'Mail reception transport')"
          @change="emit('change-transport', $event)"
        >
          <el-radio-button value="imap">IMAP</el-radio-button>
          <el-radio-button value="webmail">{{ tt("网页收件", "Webmail") }}</el-radio-button>
        </el-radio-group>
        <el-button
          v-if="canSwitchToNativeMail"
          type="primary"
          plain
          size="small"
          :loading="mailTransportLoading"
          :disabled="!account.enabled || syncActive || mutationPending"
          @click="emit('change-transport', 'apple_native')"
        >
          {{ tt("启用原生收件", "Enable Native Mail") }}
        </el-button>
        <el-button
          v-if="isCustomMailbox || account.receiveMode !== 'apple_native'"
          size="small"
          :icon="EditPen"
          :disabled="manualAliasLoading"
          @click="emit('edit-account')"
        >
          {{ tt("配置收件凭据", "Mail Credentials") }}
        </el-button>
      </template>
    </SectionHeader>

    <div class="section-status-row">
      <div>
        <span class="section-status-row__label">{{ tt("收件状态", "Status") }}</span>
        <span
          v-if="!isCustomMailbox && account.receiveMode === 'apple_native' && !account.receiverId"
          class="section-status-row__inline"
        >
          <SyncStatus :item="account" />
          <span>{{ tt("本机受信任设备自动认证与保活（免专用密码）", "Auto-authenticated via local trusted device (no app password)") }}</span>
        </span>
        <span
          v-else-if="!isCustomMailbox && account.receiveMode === 'none' && !account.receiverId"
          class="section-status-row__inline"
        >
          <SyncStatus :item="account" />
          <span>{{ tt("纯设备模式（免收件，支持验证码 / 家庭 / iCloud+）", "Device-only mode (2FA, Family & iCloud+ enabled)") }}</span>
        </span>
        <span
          v-else-if="accountEnabled && account.mailTransport === 'webmail' && isIMAPAuthenticationFailure(account.lastSyncError)"
        >
          {{ tt("网页收件待首次取件", "Webmail ready for first fetch") }}
        </span>
        <SyncStatus v-else :item="account" />
      </div>
      <div>
        <span class="section-status-row__label">
          {{ !isCustomMailbox && account.receiveMode === 'none' && !account.receiverId ? tt("最近目录同步", "Last Directory Sync") : tt("最近邮件同步", "Last Mail Sync") }}
        </span>
        <strong class="section-status-row__time">
          {{ formatTime(account.lastSyncedAt || account.hmeDirectorySyncedAt, { seconds: true }) }}
        </strong>
      </div>
    </div>

    <div v-if="!account.enabled" class="account-paused-notice lg-crystal-subrow" role="status">
      <strong>{{ tt("主号已停用", "Account Disabled") }}</strong>
      <span>{{ tt("下属邮箱从隐藏邮箱列表和邮箱池入池候选中隐藏（邮箱与历史记录未删除）；重新启用后恢复邮箱列表显示，并按停用前快照恢复原启用及池成员状态（单独停用的邮箱仍保持停用）。", "Child aliases are hidden from lists and pool candidates without deleting records; re-enabling restores prior alias and pool states (individually disabled aliases stay disabled).") }}</span>
    </div>

    <details class="settings-disclosure">
      <summary>{{ tt("收件连接与高级操作", "Connection Details & Manual Sync") }}</summary>
      <dl class="detail-grid">
        <div>
          <dt>{{ tt("收件连接", "Endpoint") }}</dt>
          <dd v-if="account.receiveMode === 'apple_native'">
            {{ tt("本机受信任设备直连", "Native Trusted Device") }} · {{ formatIMAPEndpoint(account) }}
          </dd>
          <dd v-else>
            {{ account.receiveMode === 'none' ? tt("未配置（纯设备模式）", "Not configured (Device-only)") : `${account.imapUsername} · ${formatIMAPEndpoint(account)}` }}
          </dd>
        </div>
        <div>
          <dt>{{ tt("收件规则", "Routing Rule") }}</dt>
          <dd>{{ resolvedReceiveRuleLabel }}</dd>
        </div>
        <div v-if="!isCustomMailbox">
          <dt>{{ tt("账号邮箱", "Account Email") }}</dt>
          <dd>{{ account.email }}</dd>
        </div>
        <div v-else>
          <dt>{{ tt("邮箱类型", "Mailbox Type") }}</dt>
          <dd>{{ tt("自定义域名邮箱", "Custom Domain") }}</dd>
        </div>
        <div v-if="isCustomMailbox">
          <dt>{{ tt("邮箱后缀", "Domain Suffix") }}</dt>
          <dd>@{{ account.emailSuffix }}</dd>
        </div>
        <div>
          <dt>{{ tt("备注", "Note") }}</dt>
          <dd>{{ account.name || "-" }}</dd>
        </div>
      </dl>
      <p v-if="account.receiveMode === 'apple_native'" class="field-help">
        {{ tt("由本机受信任设备自动认证并续期保活，无需应用专用密码或网页会话。", "Authenticated and renewed automatically by the local trusted device without app passwords.") }}
      </p>
      <p v-else-if="account.receiveMode === 'none'" class="field-help">
        {{ tt("当前未启用邮件拉取；如需收信可切换为原生收件或绑定外部收件器。", "Mail fetching is off; switch to native mail or bind an external receiver to read mail.") }}
      </p>
      <p v-else-if="account.mailTransport === 'webmail'" class="field-help">
        {{ tt("通过 iCloud 网页会话按需取件，无后台轮询。", "Fetches mail on demand via iCloud web session without background polling.") }}
      </p>
      <p v-else class="field-help">
        {{ tt("通过标准 IMAP 协议与应用专用密码读取收件箱。", "Reads inbox via IMAP using an app-specific password.") }}
      </p>
      <el-button
        v-if="account.mailTransport !== 'webmail' && account.receiveMode !== 'none'"
        :icon="Refresh"
        :loading="syncLoading || syncActive"
        :disabled="!account.enabled || syncActive || randomAliasLoading || manualAliasLoading || account.receiveMode !== 'apple_native' && isIMAPAuthenticationFailure(account.lastSyncError)"
        @click="emit('sync-now')"
      >
        {{ syncActive ? tt("邮件同步中…", "Syncing Mail…") : tt("手动同步主号邮件", "Sync Mail Now") }}
      </el-button>
    </details>

    <div
      v-if="accountEnabled && account.mailTransport === 'webmail' && isIMAPAuthenticationFailure(account.lastSyncError)"
      class="field-help"
    >
      {{ tt("网页收件待首次取件；历史 IMAP 认证日志保留在下方。", "Webmail awaits first fetch; previous IMAP error log is archived below.") }}
    </div>

    <div
      v-if="accountEnabled && account.receiveMode !== 'none' && account.lastSyncError && !(account.mailTransport === 'webmail' && isIMAPAuthenticationFailure(account.lastSyncError))"
      class="inline-error"
      role="status"
    >
      <strong>
        {{
          isWebMailAuthRequired
            ? tt("iCloud 网页收件会话已过期", "iCloud Webmail Session Expired")
            : isIMAPAuthenticationFailure(account.lastSyncError)
              ? tt("收件认证未通过", "Mail Authentication Failed")
              : tt("最近收件异常", "Recent Mail Sync Error")
        }}
      </strong>
      <p v-if="isWebMailAuthRequired">
        {{ tt("网页收件会话已过期，可通过本机受信任设备一键重连或手动登录恢复。", "Webmail session expired. Reconnect in one click via local device or sign in manually.") }}
      </p>
      <p v-else-if="isIMAPAuthenticationFailure(account.lastSyncError) && account.receiveMode !== 'apple_native'">
        {{ tt("邮件正文与验证码读取已暂停，请在“配置收件凭据”中更新 IMAP App 专用密码（地址目录同步不代表收件恢复）。", "Mail reading paused. Update your IMAP app-specific password in Mail Credentials.") }}
      </p>
      <div v-if="isWebMailAuthRequired" class="inline-error__actions">
        <el-button
          size="small"
          type="primary"
          :loading="hmeAutoConnecting"
          @click="emit('reconnect-webmail')"
        >
          {{ tt("本机一键重连网页收件", "Reconnect Webmail") }}
        </el-button>
        <el-button
          size="small"
          plain
          :disabled="hmeAutoConnecting"
          @click="emit('open-apple-login')"
        >
          {{ tt("手动登录网页会话", "Manual Web Sign-In") }}
        </el-button>
      </div>
      <div class="inline-error__content">
        <span>{{ account.lastSyncError }}</span>
        <SyncErrorLogDialog
          :log="account.lastSyncErrorLog || account.lastSyncError"
          :account-id="account.id"
        />
      </div>
    </div>

    <details
      v-if="accountEnabled && account.mailTransport === 'webmail' && isIMAPAuthenticationFailure(account.lastSyncError)"
      class="settings-disclosure"
    >
      <summary>{{ tt("上次 IMAP 认证记录", "Previous IMAP Auth Log") }}</summary>
      <div class="inline-error__content">
        <span>{{ account.lastSyncError }}</span>
        <SyncErrorLogDialog
          :log="account.lastSyncErrorLog || account.lastSyncError"
          :account-id="account.id"
        />
      </div>
    </details>
  </section>
</template>

<script setup>
import { EditPen, Refresh } from "@element-plus/icons-vue";
import { computed } from "vue";

import { isIMAPAuthenticationFailure } from "../../composables/account-detail/useAccountMailSync.js";
import * as i18nMod from "../../i18n/index.js";
import { formatTime } from "../../utils/format.js";
import { formatIMAPEndpoint } from "../../utils/imap.js";
import SectionHeader from "../SectionHeader.vue";
import SyncErrorLogDialog from "../SyncErrorLogDialog.vue";
import SyncStatus from "../SyncStatus.vue";

const _i18n = typeof i18nMod !== "undefined" && typeof i18nMod.useI18n === "function" ? i18nMod.useI18n() : null;
const isEn = () => Boolean(_i18n && _i18n.isEn?.value);
const tt = (zh, en, params = {}) => (_i18n ? _i18n.tt(zh, en, params) : String(zh || "").replace(/\{(\w+)\}/g, (_, k) => params[k] ?? ""));

const props = defineProps({
  account: { type: Object, required: true },
  isCustomMailbox: { type: Boolean, default: false },
  canUseWebMail: { type: Boolean, default: false },
  canSwitchToNativeMail: { type: Boolean, default: false },
  receiveRuleLabel: { type: String, default: "" },
  isWebMailAuthRequired: { type: Boolean, default: false },
  syncLoading: { type: Boolean, default: false },
  syncActive: { type: Boolean, default: false },
  mailTransportLoading: { type: Boolean, default: false },
  randomAliasLoading: { type: Boolean, default: false },
  manualAliasLoading: { type: Boolean, default: false },
  hmeAutoConnecting: { type: Boolean, default: false },
  mutationPending: { type: Boolean, default: false },
});

const emit = defineEmits([
  "change-transport",
  "edit-account",
  "sync-now",
  "reconnect-webmail",
  "open-apple-login",
]);

const accountEnabled = computed(() => props.account?.enabled !== false && props.account?.enabled !== 0);

const resolvedReceiveRuleLabel = computed(() => {
  const val = String(props.receiveRuleLabel || "");
  if (!isEn() || !/[\u4e00-\u9fff]/.test(val)) return val || "-";
  if (val.includes("独立收件器")) return "External mail receiver";
  if (val.includes("原生")) return "Apple native direct mail";
  if (val.includes("纯设备") || val.includes("未配置")) return "Device-only (no mail sync)";
  if (val.includes("网页")) return "iCloud Webmail on-demand";
  if (val.includes("后缀") || val.includes("Catch-All")) return "Custom domain catch-all";
  return "Standard mailbox routing";
});
</script>

<style scoped>
.section-block--compact {
  padding: 16px;
  border-radius: 16px;
  gap: 8px;
}

.section-status-row {
  display: flex;
  flex-wrap: wrap;
  gap: 16px 28px;
  align-items: center;
  margin: 4px 0 12px;
  color: var(--text);
}

.section-status-row > div {
  display: inline-flex;
  align-items: center;
  gap: 8px;
}

.section-status-row__inline {
  display: inline-flex;
  align-items: center;
  gap: 8px;
  flex-wrap: wrap;
}

.section-status-row__label {
  color: var(--text-secondary);
  font-size: 12px;
}

.section-status-row__time {
  font-variant-numeric: tabular-nums lining-nums;
}

.account-paused-notice {
  display: flex;
  flex-wrap: wrap;
  gap: 6px 12px;
  margin: 0 0 12px;
  padding: 12px 14px;
  border-radius: 12px;
  color: var(--text-secondary);
  font-size: 13px;
}

.account-paused-notice strong {
  color: var(--text);
}

.inline-error__actions {
  display: flex;
  gap: 8px;
  flex-wrap: wrap;
  margin: 6px 0;
}

@media (max-width: 720px) {
  .section-status-row {
    gap: 8px 16px;
  }
}
</style>
