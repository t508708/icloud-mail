<template>
  <el-form-item :label="t('accountsSec.form.imapUserLabel', {}, 'IMAP 用户名')" prop="imapUsername">
    <template #label>{{ t("accountsSec.form.imapUserLabel", {}, "IMAP 用户名") }}</template>
    <el-input
      v-model="form.imapUsername"
      :placeholder="isCustomMailbox ? tt('填写邮箱服务器登录用户名', 'Enter mail server login username') : tt('通常填写完整 iCloud 邮箱', 'Usually your full iCloud email')"
      autocomplete="username"
    />
    <p v-if="!isCustomMailbox" class="field-help">
      {{ tt("若转发到第三方邮箱，请填写第三方 IMAP 登录邮箱（如 mango@example.com）。", "If forwarding to an external mailbox, enter that IMAP login email (e.g. mango@example.com).") }}
    </p>
  </el-form-item>

  <el-form-item class="form-span imap-service-field" :label="t('accountsSec.form.imapEndpointLabel', {}, 'IMAP 服务')">
    <div class="imap-service-fields">
      <el-form-item prop="imapHost" :label="tt('主机', 'Host')" class="imap-service-field__host">
        <el-input
          v-model="form.imapHost"
          placeholder="imap.mail.me.com"
          autocomplete="off"
          :aria-label="tt('IMAP 主机', 'IMAP Host')"
        />
      </el-form-item>
      <el-form-item prop="imapPort" :label="tt('端口', 'Port')" class="imap-service-field__port">
        <el-input-number
          v-model="form.imapPort"
          :step="1"
          :controls="false"
          class="imap-port-input"
          :aria-label="tt('IMAP 端口', 'IMAP Port')"
        />
      </el-form-item>
    </div>
    <p class="field-help">
      {{ tt("iCloud 默认 imap.mail.me.com:993，强制启用 TLS 1.2+ 证书校验。", "Defaults to imap.mail.me.com:993 with mandatory TLS 1.2+ certificate verification.") }}
    </p>
  </el-form-item>

  <el-form-item
    class="form-span"
    :label="usesGenericIMAPPassword ? tt('IMAP 密码', 'IMAP Password') : t('accountsSec.form.imapPassLabel', {}, 'App 专用密码')"
    prop="imapPassword"
  >
    <template #label>{{ usesGenericIMAPPassword ? tt("IMAP 密码", "IMAP Password") : t("accountsSec.form.imapPassLabel", {}, "App 专用密码") }}</template>
    <el-input
      v-model="form.imapPassword"
      type="password"
      show-password
      :placeholder="isEdit ? t('accountsSec.form.imapPassPlaceholderEdit', {}, '留空则保留当前密码') : usesGenericIMAPPassword ? tt('填写邮箱服务器的 IMAP 密码', 'Enter mail server IMAP password') : tt('在 Apple 账户中生成的 16 位专用密码', '16-letter App-Specific Password from Apple Account')"
      autocomplete="new-password"
    />
    <p class="field-help">
      {{ tt("密码加密托管保存，提交后不会回显。", "Password is stored encrypted and never echoed back.") }}
    </p>
    <p v-if="appPasswordShapeUnusual" class="field-help" role="status">
      {{ tt("格式与常见 16 位字母专用密码不同；请勿填入 Apple ID 登录密码。", "Unusual format: expected a 16-letter App-Specific Password, not your Apple ID password.") }}
    </p>
  </el-form-item>
</template>

<script setup>
import * as i18nMod from "../../i18n/index.js";

const _i18n = typeof i18nMod !== "undefined" && typeof i18nMod.useI18n === "function" ? i18nMod.useI18n() : null;
const t = (key, params = {}, fallback = "") => (_i18n ? _i18n.t(key, params, fallback) : fallback || key);
const tt = (zh, en, params = {}) => (_i18n ? _i18n.tt(zh, en, params) : zh);

defineProps({
  form: { type: Object, required: true },
  isEdit: { type: Boolean, default: false },
  isCustomMailbox: { type: Boolean, default: false },
  usesGenericIMAPPassword: { type: Boolean, default: false },
  appPasswordShapeUnusual: { type: Boolean, default: false },
});
</script>

<style scoped>
.imap-port-input {
  font-variant-numeric: tabular-nums lining-nums;
}
</style>
