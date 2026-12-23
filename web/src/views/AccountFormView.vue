<template>
  <section class="content-narrow page-stack account-form-page">
    <div class="account-form-ambient" aria-hidden="true" />
    <div
      v-if="loading"
      class="form-panel loading-panel lg-surface lg-crystal-panel lg-conic-rim"
      role="status"
      aria-live="polite"
      aria-busy="true"
      :aria-label="tt('正在加载账号表单', 'Loading account form')"
    >
      <el-skeleton :rows="7" animated />
    </div>

    <div v-else-if="loadError" class="load-failed">
      <RequestAlert :error="loadError" />
      <div class="button-row">
        <el-button :icon="Back" @click="cancel">{{ tt("返回", "Back") }}</el-button>
        <el-button type="primary" :icon="Refresh" @click="loadAccount">{{ tt("重新加载", "Reload") }}</el-button>
      </div>
    </div>

    <div v-else-if="!isEdit" class="form-panel page-stack lg-surface lg-crystal-panel lg-conic-rim">
      <el-segmented
        v-model="createMode"
        :options="[
          { label: tt('Apple 设备一键登录（推荐）', 'Apple Device Quick Sign-In (Recommended)'), value: 'device' },
          { label: tt('高级兼容接入（自定义域名 / 手动 IMAP）', 'Advanced Setup (Custom Domain / Manual IMAP)'), value: 'manual' },
        ]"
        block
      />
      <DeviceOnboardForm
        v-if="createMode === 'device'"
        :csrf-token="auth.state.csrfToken"
        :initial-role="requestedInitialRole"
        @cancel="cancel"
      />
    </div>

    <el-form
      v-if="!loading && !loadError && (isEdit || createMode === 'manual')"
      ref="formRef"
      class="form-panel lg-surface lg-crystal-panel lg-conic-rim"
      :model="form"
      :rules="localizedRules"
      label-position="top"
      :disabled="submitting"
      status-icon
      @submit.prevent="submit"
    >
      <div
        v-if="isEdit && !isCustomMailbox"
        class="device-first-edit-banner lg-crystal-subrow"
        role="region"
        :aria-label="tt('快捷操作入口', 'Quick Shortcuts')"
      >
        <div class="device-first-edit-banner__text">
          <strong>{{ tt("当前收件：", "Mail Mode: ") }}{{ displayReceiveModeLabel }}</strong>
          <span class="field-help banner-inline-help">
            {{ t("accountsSec.form.editJumpBanner", {}, "设备、家庭组与转发请在账号详情中管理：") }}
          </span>
        </div>
        <div class="device-first-edit-banner__actions">
          <el-button size="small" type="primary" plain @click="goDetailSection('aps')">{{ tt("虚拟设备与登录 ↗", "Virtual Device & Sign-In ↗") }}</el-button>
          <el-button size="small" plain @click="goDetailSection('family')">{{ tt("家庭共享 ↗", "Family Sharing ↗") }}</el-button>
          <el-button size="small" plain @click="goDetailSection('forwarding')">{{ tt("独立收件器与转发 ↗", "Receivers & Forwarding ↗") }}</el-button>
        </div>
      </div>

      <RequestAlert v-if="submitError" :error="submitError" closable @close="submitError = null" />

      <div class="form-grid">
        <AccountIdentityFields
          :form="form"
          :is-custom-mailbox="isCustomMailbox"
          :email-locked="emailLocked"
        />

        <details
          class="form-span legacy-settings-collapse lg-crystal-subrow"
          :open="forceExpandAdvanced || !isEdit || isCustomMailbox || form.receiveMode === 'imap' || form.proxyEnabled"
        >
          <summary class="legacy-settings-collapse__summary">
            {{ tt("高级收件方式、自定义类型与独立代理", "Mail Delivery Mode, Mailbox Type & Proxy") }}
            <span class="legacy-settings-collapse__meta">
              {{ displayReceiveModeLabel }}{{ form.proxyEnabled ? tt(" · 已开启代理", " · Proxy On") : tt(" · 直连", " · Direct") }}
            </span>
          </summary>

          <div class="form-grid legacy-settings-collapse__body">
            <el-form-item data-label="邮箱类型" :label="t('accountsSec.form.mailboxTypeLabel', {}, '邮箱类型')" prop="mailboxType">
              <el-select v-model="form.mailboxType" class="full-width-select" :disabled="emailLocked">
                <el-option :label="t('accountsSec.form.typeIcloud', {}, 'iCloud 隐私邮箱')" value="icloud" />
                <el-option :label="t('accountsSec.form.typeCustom', {}, '自定义邮箱')" value="custom" />
              </el-select>
              <p class="field-help">
                {{ tt("自定义邮箱可按域名后缀批量生成地址。", "Custom domains generate aliases under your domain suffix.") }}
              </p>
            </el-form-item>

            <el-form-item
              v-if="!isCustomMailbox"
              class="form-span"
              :label="t('accountsSec.form.receiveModeLabel', {}, '收件方式')"
              prop="receiveMode"
            >
              <el-segmented
                v-model="form.receiveMode"
                :options="[
                  { label: tt('Apple 原生设备收件（推荐）', 'Apple Native Device Mail (Recommended)'), value: 'apple_native' },
                  { label: tt('iCloud 网页收件（免 App 密码）', 'iCloud Web Mail (No App Password)'), value: 'webmail' },
                  { label: tt('仅托管设备与目录（不收件）', 'Device & Directory Only (No Mail)'), value: 'none' },
                  { label: tt('外部 / 手动 IMAP 收件', 'External / Manual IMAP'), value: 'imap' },
                ]"
                block
              />
            </el-form-item>

            <div class="form-span mailbox-route-summary lg-crystal-subrow" role="status">
              <strong>{{ tt("收件规则：", "Routing Rule: ") }}{{ displayReceiveRuleLabel }}</strong>
              <p class="field-help">{{ displayReceiveRuleHelp }}</p>
            </div>

            <div v-show="needsIMAPCredentials" class="form-span imap-credentials-group">
              <AccountImapFields
                :form="form"
                :is-edit="isEdit"
                :is-custom-mailbox="isCustomMailbox"
                :uses-generic-i-m-a-p-password="usesGenericIMAPPassword"
                :app-password-shape-unusual="appPasswordShapeUnusual"
              />
            </div>

            <AccountProxySection
              :form="form"
              :is-edit="isEdit"
              :proxy="proxy"
              :proxy-testing="proxyTesting"
              :proxy-test-result="proxyTestResult"
              :highlighted="proxyHighlighted"
              @test-proxy="testProxy"
            />
          </div>
        </details>

        <AccountAutoLoginSection
          v-if="!isCustomMailbox"
          :form="form"
          :is-edit="isEdit"
          :auto-login-ready="autoLoginReady"
          :auto-login-loading="autoLoginLoading"
          :auto-login-load-error="autoLoginLoadError"
          :saved-auto-login="savedAutoLogin"
          @reload="loadAutoLogin"
        />

        <el-form-item v-if="isEdit" class="form-span account-enabled-field">
          <div class="switch-field lg-crystal-subrow">
            <div>
              <strong>{{ t("accountsSec.form.enabledLabel", {}, "启用主号同步") }}</strong>
              <p>
                {{ tt("停用后隐藏邮箱列表不显示下属邮箱，邮箱池入池候选也隐藏；重新启用后恢复原状态，不删除历史。", "Pauses mail sync and hides child aliases from lists and pool candidates; re-enabling restores prior states without deleting history.") }}
              </p>
            </div>
            <el-switch
              v-model="form.enabled"
              inline-prompt
              :active-text="tt('启用', 'On')"
              :inactive-text="tt('停用', 'Off')"
              :aria-label="t('accountsSec.form.enabledLabel', {}, '启用主号同步')"
            />
          </div>
        </el-form-item>
      </div>

      <div class="form-actions">
        <el-button :icon="Close" @click="cancel">{{ tt("取消", "Cancel") }}</el-button>
        <el-button
          native-type="submit"
          type="primary"
          :icon="Check"
          :loading="submitting"
          :disabled="!isCustomMailbox && (!autoLoginReady || autoLoginLoading)"
        >
          {{ t("accountsSec.form.saveBtn", {}, "保存") }}
        </el-button>
      </div>
    </el-form>
  </section>
</template>

<script setup>
import { Back, Check, Close, Refresh } from "@element-plus/icons-vue";
import { ElMessageBox } from "element-plus";
import { computed, nextTick, onActivated, onBeforeUnmount, onMounted, reactive, ref, watch } from "vue";
import { useRoute, useRouter } from "vue-router";

import { createAccount, getAccount, updateAccount } from "../api/admin.js";
import { invalidateApiCache } from "../api/client.js";
import { emitApprovalChanged } from "../composables/useApprovalRealtimeSync.js";
import DeviceOnboardForm from "../components/DeviceOnboardForm.vue";
import RequestAlert from "../components/RequestAlert.vue";
import AccountAutoLoginSection from "../components/account-form/AccountAutoLoginSection.vue";
import AccountIdentityFields from "../components/account-form/AccountIdentityFields.vue";
import AccountImapFields from "../components/account-form/AccountImapFields.vue";
import AccountProxySection from "../components/account-form/AccountProxySection.vue";
import { useAccountFormAuxState } from "../composables/account-form/useAccountFormAuxState.js";
import {
  applyLoadedAccountToForm,
  createAccountFormRules,
  createInitialAccountFormState,
  normalizeSuffix,
  useAccountFormDerived,
} from "../composables/account-form/useAccountFormValidation.js";
import * as i18nMod from "../i18n/index.js";
import { useAuth } from "../stores/auth.js";
import { createActionLock, createLatestRequestGate } from "../utils/asyncState.js";
import { autoLoginPayload, clearAutoLoginSecrets } from "../utils/autoLogin.js";
import { confirmationCancelled, successMessage } from "../utils/feedback.js";
import {
  DEFAULT_IMAP_HOST,
  DEFAULT_IMAP_PORT,
  normalizeIMAPEndpoint,
} from "../utils/imap.js";
import { navigateBackWithContext } from "../utils/navigationContext.js";

defineOptions({ name: "AccountFormView" });

const _i18n = typeof i18nMod !== "undefined" && typeof i18nMod.useI18n === "function" ? i18nMod.useI18n() : null;
const t = (key, params = {}, fallback = "") => (_i18n ? _i18n.t(key, params, fallback) : fallback || key);
const tt = (zh, en, params = {}) => (_i18n ? _i18n.tt(zh, en, params) : zh);

const DEFAULT_AUTO_LOGIN_CODE_SOURCE = "trusted_device_local";

const route = useRoute();
const router = useRouter();
const auth = useAuth();
const createMode = ref("device");
const formRef = ref(null);
const loading = ref(false);
const submitting = ref(false);
const loadError = ref(null);
const submitError = ref(null);
const aliasCount = ref(0);
const storedEnabled = ref(true);
const forceExpandAdvanced = ref(route.query?.focus === "proxy");
const proxyHighlighted = ref(route.query?.focus === "proxy");
let proxyFocusTimer = null;

function applyFormFocusIfNeeded() {
  if (route.query?.focus !== "proxy") return;
  forceExpandAdvanced.value = true;
  proxyHighlighted.value = true;
  if (proxyFocusTimer) clearTimeout(proxyFocusTimer);
  nextTick(() => {
    proxyFocusTimer = setTimeout(() => {
      document.getElementById("account-proxy-section")?.scrollIntoView?.({ behavior: "smooth", block: "center" });
    }, 90);
  });
}

const loadGate = createLatestRequestGate();
const submitLock = createActionLock();
let viewActive = true;

const isEdit = computed(() => route.name === "account-edit");
const requestedInitialRole = computed(() => (route.query?.role === "member" ? "member" : "primary"));

const form = reactive({
  ...createInitialAccountFormState(requestedInitialRole.value),
  autoLoginCodeSource: DEFAULT_AUTO_LOGIN_CODE_SOURCE,
});

function routeKey(name = route.name, id = route.params.id) {
  return `${String(name || "")}:${String(id || "")}`;
}

const {
  isCustomMailbox,
  needsIMAPCredentials,
  receiveModeLabel,
  emailLocked,
  receiveRule,
  usesGenericIMAPPassword,
  appPasswordShapeUnusual,
} = useAccountFormDerived(form, isEdit, aliasCount);

const displayReceiveModeLabel = computed(() => {
  if (isCustomMailbox.value) return tt("自定义 IMAP 收件", "Custom IMAP");
  const modeMap = {
    apple_native: tt("Apple 原生设备收件", "Apple Native Device Mail"),
    none: tt("仅托管设备与目录", "Device & Directory Only"),
    imap: tt("IMAP 收件", "IMAP Mail"),
    webmail: tt("iCloud 网页收件", "iCloud Web Mail"),
  };
  return modeMap[form.receiveMode] || receiveModeLabel.value;
});

const displayReceiveRuleLabel = computed(() => {
  if (!isCustomMailbox.value && form.receiveMode === "apple_native") {
    return tt("Apple 原生邮件直连（受信任设备自动续期）", "Apple Native Mail Direct (Trusted device auto-renewal)");
  }
  if (!isCustomMailbox.value && form.receiveMode === "none") {
    return tt("仅托管设备与目录（免 App 专用密码）", "Device & Directory Only (No App-Specific Password)");
  }
  if (!isCustomMailbox.value && form.receiveMode === "webmail") {
    return tt("iCloud 网页按需收件", "iCloud Web On-Demand Mail");
  }
  if (receiveRule.value === "custom") return tt("自定义域名邮箱", "Custom Domain Mailbox");
  if (receiveRule.value === "icloud-forwarded") return tt("iCloud 隐私邮箱 + 转发第三方 IMAP", "iCloud Hide My Email + External Forwarded IMAP");
  return tt("iCloud 隐私邮箱 + iCloud IMAP", "iCloud Hide My Email + iCloud IMAP");
});

const displayReceiveRuleHelp = computed(() => {
  if (!isCustomMailbox.value && form.receiveMode === "apple_native") {
    return tt("通过本机受信任设备直连 Apple 邮件服务，支持实时取码与会话无感保活。", "Connects directly via local trusted device for live verification codes and seamless keepalive.");
  }
  if (!isCustomMailbox.value && form.receiveMode === "none") {
    return tt("仅保持受信任设备在线用于接码、家庭共享与套餐管理；收信可在详情绑定独立收件器。", "Keeps trusted device online for 2FA, Family Sharing, and iCloud+; bind a receiver in details if mail is needed.");
  }
  if (!isCustomMailbox.value && form.receiveMode === "webmail") {
    return tt("通过 iCloud 网页会话按需读信，无需配置 App 专用密码。", "Reads mail on demand via iCloud web session without an App-Specific Password.");
  }
  if (receiveRule.value === "custom") return tt("按投递收件人标头匹配自定义域名地址。", "Matches custom domain aliases by recipient headers.");
  if (receiveRule.value === "icloud-forwarded") return tt("结合转发投递标头匹配 iCloud 隐私邮箱地址。", "Matches iCloud aliases using forwarded delivery headers.");
  return tt("通过 iCloud IMAP 投递标头匹配下属隐私邮箱。", "Matches child aliases via iCloud IMAP delivery headers.");
});

const {
  proxy,
  proxyTesting,
  proxyTestResult,
  autoLoginReady,
  autoLoginLoading,
  autoLoginLoadError,
  savedAutoLogin,
  testProxy,
  loadAutoLogin,
  resetAuxState,
  deactivateAuxGates,
} = useAccountFormAuxState({
  form,
  isEdit,
  isCustomMailbox,
  route,
  routeKey,
  getCsrfToken: () => auth.state.csrfToken,
});

const rules = createAccountFormRules({
  form,
  isEdit,
  isCustomMailbox,
  needsIMAPCredentials,
  usesGenericIMAPPassword,
  proxy,
  savedAutoLogin,
});

const RULE_ERR_EN = {
  "请填写 iCloud 主号邮箱": "Enter the primary iCloud email",
  "邮箱地址格式不正确": "Invalid email address format",
  "请选择邮箱类型": "Select a mailbox type",
  "请填写邮箱后缀": "Enter an email domain suffix",
  "邮箱后缀格式不正确": "Invalid email domain suffix",
  "备注不能超过 80 个字符": "Note cannot exceed 80 characters",
  "请填写 IMAP 密码": "Enter the IMAP password",
  "请填写 App 专用密码": "Enter the App-Specific Password",
  "请填写 IMAP 用户名": "Enter the IMAP username",
  "请填写代理地址": "Enter the proxy URL",
  "代理地址仅支持 http、https 或 socks5": "Proxy URL must use http, https, or socks5",
  "前置代理仅支持 http、https 或 socks5": "Upstream proxy must use http, https, or socks5",
};

const localizedRules = computed(() => {
  if (!(_i18n && _i18n.isEn?.value)) return rules;
  const wrapped = {};
  for (const [field, items] of Object.entries(rules)) {
    wrapped[field] = (items || []).map((rule) =>
      typeof rule.validator === "function"
        ? {
            ...rule,
            validator(r, val, cb) {
              rule.validator(r, val, (err) => {
                if (err instanceof Error && RULE_ERR_EN[err.message]) {
                  cb(new Error(RULE_ERR_EN[err.message]));
                } else {
                  cb(err);
                }
              });
            },
          }
        : rule,
    );
  }
  return wrapped;
});

function resetForm() {
  Object.assign(form, {
    ...createInitialAccountFormState(requestedInitialRole.value),
    autoLoginCodeSource: DEFAULT_AUTO_LOGIN_CODE_SOURCE,
  });
  resetAuxState();
  aliasCount.value = 0;
  storedEnabled.value = true;
  loadError.value = null;
  submitError.value = null;
  formRef.value?.clearValidate();
}

async function loadAccount() {
  if (!isEdit.value) return;
  const accountId = String(route.params.id || "");
  const ticket = loadGate.begin(routeKey());
  loading.value = true;
  loadError.value = null;
  try {
    const { account } = await getAccount(accountId);
    if (!loadGate.isCurrent(ticket, routeKey())) return;
    applyLoadedAccountToForm(account, form, proxy);
    storedEnabled.value = Boolean(account.enabled);
    aliasCount.value = (Number(account.aliasCount) || 0) + (Number(account.disabledAliasCount) || 0);
    if (!isCustomMailbox.value) loadAutoLogin();
    applyFormFocusIfNeeded();
  } catch (error) {
    if (!loadGate.isCurrent(ticket, routeKey())) return;
    loadError.value = error;
  } finally {
    if (loadGate.isCurrent(ticket, routeKey())) loading.value = false;
  }
}

async function submit() {
  if (!submitLock.acquire()) return;
  const submittedRouteKey = routeKey();
  const submittedAccountId = String(route.params.id || "");
  submitting.value = true;
  try {
    submitError.value = null;
    if (!isCustomMailbox.value && (!autoLoginReady.value || autoLoginLoading.value)) return;
    const valid = await formRef.value?.validate().catch(() => false);
    if (!valid || submittedRouteKey !== routeKey()) return;

    if (isEdit.value && storedEnabled.value && !form.enabled) {
      await ElMessageBox.confirm(
        tt(
          "停用会暂停此主号的收件连接，并从隐藏邮箱列表和邮箱池入池候选中隐藏下属邮箱。重新启用后，恢复邮箱列表显示，并按停用前快照恢复原启用及池成员状态；原本单独停用的邮箱仍保持停用。不会删除邮箱、邮件或领取历史。",
          "Disabling pauses mail connections and hides child aliases from alias lists and pool candidates. Re-enabling restores prior alias and pool states without deleting aliases, mail, or claim history.",
        ),
        t("accountsSec.form.disableConfirmTitle", {}, "确认停用主号"),
        {
          type: "warning",
          confirmButtonText: tt("停用主号", "Disable Account"),
          cancelButtonText: tt("取消", "Cancel"),
        },
      );
    }
    if (!viewActive || submittedRouteKey !== routeKey()) return;

    const imapEndpoint = normalizeIMAPEndpoint(form.imapHost, form.imapPort);
    const effectiveReceiveMode = isCustomMailbox.value ? "imap" : form.receiveMode || "imap";
    const payload = {
      name: form.name.trim(),
      mailbox_type: form.mailboxType,
      account_role: isCustomMailbox.value ? "primary" : form.accountRole || "primary",
      receive_mode: effectiveReceiveMode,
      imap_host: imapEndpoint.host,
      imap_port: imapEndpoint.port,
      imap_username: form.imapUsername.trim(),
      imap_password: usesGenericIMAPPassword.value ? form.imapPassword : form.imapPassword.trim(),
      auto_login: autoLoginPayload(form),
      proxy: {
        enabled: Boolean(form.proxyEnabled),
        ...(form.proxyEndpoint.trim() ? { endpoint: form.proxyEndpoint.trim() } : {}),
        ...(form.proxyUpstream.trim() ? { upstream: form.proxyUpstream.trim() } : {}),
        ...(form.clearProxyUpstream ? { clear_upstream: true } : {}),
      },
    };
    if (!needsIMAPCredentials.value) {
      payload.imap_host = DEFAULT_IMAP_HOST;
      payload.imap_port = DEFAULT_IMAP_PORT;
      payload.imap_username = "";
      payload.imap_password = "";
    }
    if (isCustomMailbox.value) {
      payload.email_suffix = normalizeSuffix(form.emailSuffix);
    } else {
      payload.email = form.email.trim();
    }
    const account = isEdit.value
      ? await updateAccount(submittedAccountId, { ...payload, enabled: Boolean(form.enabled) }, auth.state.csrfToken)
      : await createAccount(payload, auth.state.csrfToken);
    if (!viewActive || submittedRouteKey !== routeKey()) return;
    invalidateApiCache({ path: "/accounts" });
    emitApprovalChanged({ source: isEdit.value ? "account-update" : "account-create", accountId: account?.id ?? submittedAccountId });
    form.imapPassword = "";
    clearAutoLoginSecrets(form);
    successMessage(
      isEdit.value && !form.enabled
        ? tt("主号已停用；收件已暂停，下属邮箱已从隐藏邮箱列表和入池候选中隐藏，原状态及历史记录保留。", "Account disabled; mail sync paused and child aliases hidden while preserving history.")
        : isEdit.value
          ? tt("主号设置已保存。", "Account settings saved.")
          : tt("主号已添加。", "Account created."),
    );
    await router.replace({ name: "account-detail", params: { id: account.id } });
  } catch (error) {
    if (!viewActive || submittedRouteKey !== routeKey()) return;
    if (confirmationCancelled(error)) return;
    form.imapPassword = "";
    clearAutoLoginSecrets(form);
    submitError.value = error;
    formRef.value?.clearValidate("imapPassword");
  } finally {
    submitting.value = false;
    submitLock.release();
  }
}

function goDetailSection(section) {
  if (!isEdit.value || !route.params.id) return;
  clearAutoLoginSecrets(form);
  router.push({
    name: "account-detail",
    params: { id: route.params.id },
    query: section ? { section } : undefined,
  });
}

function cancel() {
  clearAutoLoginSecrets(form);
  void navigateBackWithContext(router, route);
}

watch(
  () => form.receiveMode,
  () => formRef.value?.clearValidate(["imapUsername", "imapHost", "imapPort", "imapPassword"]),
);

watch(
  () => [route.name, route.params.id],
  () => {
    loadGate.invalidate();
    loading.value = false;
    resetForm();
    if (isEdit.value) loadAccount();
  },
);

watch(
  () => form.autoLoginEnabled,
  (enabled) => {
    if (!enabled) clearAutoLoginSecrets(form);
    formRef.value?.clearValidate(["autoLoginRegion", "autoLoginPassword", "autoLoginCodeURL"]);
  },
);

watch(
  () => form.mailboxType,
  (mailboxType) => {
    if (mailboxType !== "custom") {
      if (isEdit.value && !autoLoginReady.value && !autoLoginLoading.value && !loading.value) {
        loadAutoLogin();
      }
      return;
    }
    form.autoLoginEnabled = false;
    clearAutoLoginSecrets(form);
  },
);

watch(() => route.query?.focus, () => applyFormFocusIfNeeded());

let formMountedOnce = false;
onMounted(() => {
  formMountedOnce = true;
  autoLoginReady.value = !isEdit.value;
  if (isEdit.value) loadAccount();
  else applyFormFocusIfNeeded();
});

onActivated(() => {
  if (!formMountedOnce || !isEdit.value || loading.value || submitting.value) return;
  if (loadError.value) void loadAccount();
});

onBeforeUnmount(() => {
  viewActive = false;
  if (proxyFocusTimer) clearTimeout(proxyFocusTimer);
  loadGate.deactivate();
  deactivateAuxGates();
  form.imapPassword = "";
  clearAutoLoginSecrets(form);
});
</script>

<style scoped>
.account-form-page { position: relative; width: 100%; max-width: 960px; min-width: 0; margin-inline: auto; }
.account-form-ambient {
  position: fixed; inset: -80px; z-index: -1; pointer-events: none;
  background-color: var(--lg-canvas-bg); background-image: var(--lg-cockpit-aurora), var(--lg-canvas-ambient);
}
@media screen and (max-width: 1100px) { .account-form-ambient { display: none !important; background: none !important; } }
.account-form-page .form-panel { border-radius: 16px; }
.account-form-page :deep(.form-grid) { align-items: start; row-gap: 20px; min-width: 0; }
.account-form-page :deep(.form-grid > .el-form-item) { min-width: 0; margin-bottom: 0; }
.account-form-page :deep(.el-input__wrapper),
.account-form-page :deep(.el-select .el-select__wrapper),
.account-form-page :deep(.el-button) { min-height: 38px; }
.account-form-page :deep(.imap-service-fields) { grid-template-columns: minmax(0, 1fr) 112px; min-width: 0; }
.account-form-page .form-actions { margin-top: 20px; flex-wrap: wrap; }
.account-form-page :deep(.imap-service-fields .el-form-item) { margin-bottom: 0; min-width: 0; }
.account-form-page :deep(.imap-service-fields .el-form-item__error) { position: static; flex: 0 0 100%; width: 100%; }
.device-first-edit-banner {
  display: flex; flex-wrap: wrap; align-items: center; justify-content: space-between;
  gap: 12px 16px; margin-bottom: 18px; padding: 16px; min-width: 0; border-radius: 16px;
  color: var(--lg-text-strong, var(--text));
}
.device-first-edit-banner__text { flex: 1 1 260px; min-width: 0; }
.device-first-edit-banner__text strong { color: var(--lg-text-strong, var(--text)); }
.banner-inline-help { margin-left: 8px; }
.device-first-edit-banner__actions { display: flex; flex-wrap: wrap; gap: 8px; min-width: 0; }
.full-width-select { width: 100%; }
.imap-credentials-group { display: grid; gap: 20px; min-width: 0; }
.account-form-page :deep(.mailbox-route-summary) {
  padding: 12px 14px; min-width: 0; border-radius: 12px;
}
.legacy-settings-collapse {
  border-radius: 16px; padding: 14px 16px; min-width: 0;
}
.legacy-settings-collapse__summary {
  display: flex; align-items: center; justify-content: space-between; flex-wrap: wrap;
  gap: 8px; cursor: pointer; font-size: 13px; font-weight: 600; color: var(--lg-text-strong, var(--text));
}
.legacy-settings-collapse__meta { font-size: 12px; font-weight: 500; color: var(--lg-text-body, var(--text-secondary)); }
.legacy-settings-collapse__body { margin-top: 14px; padding-top: 14px; border-top: 1px solid var(--lg-row-border, var(--border)); }
@media (max-width: 768px) {
  .account-form-page :deep(.form-grid) { grid-template-columns: minmax(0, 1fr); row-gap: 14px; }
  .account-form-page :deep(.imap-service-fields) { grid-template-columns: minmax(0, 1fr) 92px; }
}
@media (max-width: 480px) {
  .account-form-page :deep(.imap-service-fields) { grid-template-columns: minmax(0, 1fr); row-gap: 12px; }
  .banner-inline-help { display: block; margin-left: 0; margin-top: 4px; }
  .device-first-edit-banner { padding: 12px; }
  .account-form-page .form-actions > .el-button { flex: 1 1 auto; }
}
</style>
