<template>
  <section
    class="form-span auto-login-card lg-crystal-subrow"
    aria-labelledby="auto-login-heading"
    :aria-busy="autoLoginLoading"
  >
    <div class="switch-field lg-crystal-subrow">
      <div>
        <h2 id="auto-login-heading">{{ t("accountsSec.form.autoLoginTitle", {}, "自动保活服务") }}</h2>
        <p>{{ t("accountsSec.form.autoLoginDesc", {}, "首次登录且受信任设备就绪后生效，会话过期时自动无感续期。") }}</p>
      </div>
      <el-switch
        v-model="form.autoLoginEnabled"
        :disabled="!autoLoginReady || autoLoginLoading"
        inline-prompt
        :active-text="tt('开启', 'On')"
        :inactive-text="tt('关闭', 'Off')"
        :aria-label="t('accountsSec.form.autoLoginTitle', {}, '自动保活服务')"
      />
    </div>

    <p v-if="autoLoginLoading" class="field-help" role="status">
      {{ tt("正在读取自动保活配置…", "Loading auto-keepalive settings…") }}
    </p>

    <div v-else-if="autoLoginLoadError" class="auto-login-load-error" role="alert">
      <p>{{ tt("保活配置读取失败，请重新读取后再保存。", "Failed to load keepalive settings; reload before saving.") }}</p>
      <el-button :icon="Refresh" @click="emit('reload')">{{ tt("重新读取保活配置", "Reload Keepalive Settings") }}</el-button>
    </div>

    <template v-else-if="autoLoginReady && form.autoLoginEnabled">
      <div class="auto-login-fields">
        <el-form-item
          class="form-span"
          :label="t('accountsSec.form.autoLoginPassLabel', {}, 'Apple 账户登录密码')"
          prop="autoLoginPassword"
          :required="!savedAutoLogin.passwordConfigured"
        >
          <el-input
            v-model="form.autoLoginPassword"
            type="password"
            :placeholder="savedAutoLogin.passwordConfigured ? tt('已设置，留空保留，可覆盖', 'Saved; leave blank to keep or enter to overwrite') : tt('填写 Apple 账户登录密码', 'Enter Apple Account password')"
            autocomplete="new-password"
            :spellcheck="false"
            autocapitalize="off"
          />
          <p class="field-help">
            {{ tt("此为 Apple 登录密码（与上方收件用的 App 专用密码不同），加密保存后不回显。", "Your Apple sign-in password (distinct from the IMAP App-Specific Password); stored encrypted.") }}
          </p>
        </el-form-item>
      </div>

      <details
        class="legacy-settings-collapse lg-crystal-subrow"
        :open="form.autoLoginCodeSource !== 'trusted_device_local' || Boolean(form.autoLoginFallbackCodeURL)"
      >
        <summary class="legacy-settings-collapse__summary">
          {{ tt("高级保活选项（默认优先本机受信任设备自动取码）", "Advanced Keepalive Options (Local trusted device preferred)") }}
        </summary>

        <div class="auto-login-fields auto-login-fields--advanced">
          <el-form-item :label="tt('Apple 账户区域', 'Account Region')" prop="autoLoginRegion" required>
            <el-select
              v-model="form.autoLoginRegion"
              :placeholder="tt('请选择账户区域', 'Select region')"
              class="full-width-select"
            >
              <el-option :label="tt('全球 / 自动识别', 'Global / Auto-detect')" value="global" />
              <el-option :label="tt('中国大陆', 'Mainland China (21Vianet)')" value="cn" />
            </el-select>
          </el-form-item>

          <el-form-item :label="tt('双重验证接码来源', '2FA Code Source')">
            <el-select v-model="form.autoLoginCodeSource" class="full-width-select">
              <el-option :label="tt('本机受信任设备优先（推荐）', 'Local Trusted Device (Recommended)')" value="trusted_device_local" />
              <el-option :label="tt('外部接码链接（兼容模式）', 'External Code Webhook URL')" value="external_url" />
            </el-select>
          </el-form-item>

          <el-form-item
            v-if="form.autoLoginCodeSource !== 'trusted_device_local'"
            class="form-span"
            :label="tt('保活双重验证接码链接', '2FA Code Webhook URL')"
            prop="autoLoginCodeURL"
            :required="!savedAutoLogin.codeURLConfigured"
          >
            <el-input
              v-model="form.autoLoginCodeURL"
              type="password"
              :placeholder="savedAutoLogin.codeURLConfigured ? tt('已设置，留空保留，可覆盖', 'Saved; leave blank to keep or enter to overwrite') : tt('填写完整的 http 或 https 接码链接', 'Enter full http/https code webhook URL')"
              autocomplete="new-password"
              :spellcheck="false"
              autocapitalize="off"
            />
          </el-form-item>

          <template v-else>
            <el-form-item :label="tt('降级验证方式', 'Fallback 2FA Method')">
              <el-select v-model="form.autoLoginFallbackMethod" class="full-width-select">
                <el-option :label="tt('自动跟随 Apple 通道（推荐）', 'Auto-follow Apple Channel (Recommended)')" value="auto" />
                <el-option :label="tt('优先其他受信任设备', 'Other Trusted Devices')" value="trusted_device" />
                <el-option :label="tt('短信验证码', 'SMS Code')" value="sms" />
              </el-select>
            </el-form-item>

            <el-form-item
              class="form-span"
              :label="tt('备用接码链接（可选）', 'Fallback Code URL (Optional)')"
              prop="autoLoginFallbackCodeURL"
            >
              <el-input
                v-model="form.autoLoginFallbackCodeURL"
                type="password"
                :disabled="form.autoLoginClearFallbackCodeURL"
                :placeholder="savedAutoLogin.fallbackCodeURLConfigured ? tt('已配置备用链接，留空保留', 'Configured; leave blank to keep') : tt('可选；留空则仅在必要时交由人工审批', 'Optional; leave blank for manual approval fallback')"
                autocomplete="new-password"
                :spellcheck="false"
                autocapitalize="off"
              />
              <el-checkbox
                v-if="isEdit && savedAutoLogin.fallbackCodeURLConfigured"
                v-model="form.autoLoginClearFallbackCodeURL"
                class="clear-fallback-checkbox"
                @change="onClearFallbackChange"
              >
                {{ tt("清除已保存的备用接码链接", "Clear saved fallback code URL") }}
              </el-checkbox>
            </el-form-item>
          </template>
        </div>
      </details>
    </template>

    <div
      v-if="autoLoginReady && savedAutoLogin.channels.length"
      class="auto-login-channels"
      :aria-label="tt('自动保活状态', 'Auto-Keepalive Status')"
    >
      <div
        v-for="(channel, index) in savedAutoLogin.channels"
        :key="`${channel.channel}:${index}`"
        class="auto-login-channel"
      >
        <strong>{{ channelNameLabel(channel.channel) }}</strong>
        <span>{{ autoLoginStatusLabel(channel.status) }}</span>
        <span v-if="channel.lastSuccessAt" class="tabular-time">
          {{ tt("最近成功 {time}", "Last OK {time}", { time: formatTime(channel.lastSuccessAt) }) }}
        </span>
        <span v-else-if="channel.lastAttemptAt" class="tabular-time">
          {{ tt("最近检查 {time}", "Last checked {time}", { time: formatTime(channel.lastAttemptAt) }) }}
        </span>
      </div>
    </div>
  </section>
</template>

<script setup>
import { Refresh } from "@element-plus/icons-vue";
import * as i18nMod from "../../i18n/index.js";
import { autoLoginStatusLabel } from "../../utils/autoLogin.js";
import { formatTime } from "../../utils/format.js";

const _i18n = typeof i18nMod !== "undefined" && typeof i18nMod.useI18n === "function" ? i18nMod.useI18n() : null;
const t = (key, params = {}, fallback = "") => (_i18n ? _i18n.t(key, params, fallback) : fallback || key);
const tt = (zh, en, params = {}) => (_i18n ? _i18n.tt(zh, en, params) : zh);

const props = defineProps({
  form: { type: Object, required: true },
  isEdit: { type: Boolean, default: false },
  autoLoginReady: { type: Boolean, default: false },
  autoLoginLoading: { type: Boolean, default: false },
  autoLoginLoadError: { type: Boolean, default: false },
  savedAutoLogin: { type: Object, required: true },
});

const emit = defineEmits(["reload"]);

function onClearFallbackChange(checked) {
  if (checked) props.form.autoLoginFallbackCodeURL = "";
}

function channelNameLabel(channel) {
  if (channel === "new") return tt("邮箱创建服务", "Alias Creation");
  if (channel === "legacy") return tt("邮箱目录服务", "Alias Directory");
  return tt("原生托管服务", "Native Device");
}
</script>

<style scoped>
.auto-login-card {
  display: grid;
  gap: 16px;
  min-width: 0;
  padding: 20px;
  border-radius: 16px;
}
.auto-login-card h2 {
  margin: 0;
  font-size: 15px;
  font-weight: 650;
}
.auto-login-fields {
  display: grid;
  grid-template-columns: repeat(2, minmax(0, 1fr));
  gap: 20px;
}
.auto-login-fields--advanced {
  margin-top: 12px;
}
.auto-login-fields :deep(.el-form-item) {
  min-width: 0;
  margin-bottom: 0;
}
.auto-login-fields :deep(.el-form-item__error) {
  position: static;
}
.full-width-select {
  width: 100%;
}
.clear-fallback-checkbox {
  margin-top: 6px;
}
.auto-login-channels {
  display: grid;
  gap: 10px;
}
.auto-login-channel {
  display: flex;
  flex-wrap: wrap;
  gap: 6px 14px;
  font-size: 12px;
}
.tabular-time {
  font-variant-numeric: tabular-nums lining-nums;
}
.auto-login-load-error p {
  margin-top: 0;
}
.legacy-settings-collapse {
  border-radius: 10px;
  padding: 10px 14px;
}
.legacy-settings-collapse__summary {
  display: flex;
  align-items: center;
  justify-content: space-between;
  flex-wrap: wrap;
  gap: 8px;
  cursor: pointer;
  font-size: 13px;
  font-weight: 600;
  color: var(--text);
}
@media (max-width: 720px) {
  .auto-login-fields {
    grid-template-columns: minmax(0, 1fr);
  }
}
</style>
