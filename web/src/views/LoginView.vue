<template>
  <main class="login-page">
    <div class="login-ambient" aria-hidden="true" />
    <div class="login-appearance">
      <LocaleSwitch />
      <ThemeControl />
    </div>
    <div class="login-shell">
      <AppBrand :title="t('common.appName')" :subtitle="t('common.appTagline')" />

      <section
        v-liquid-specular
        v-liquid-lens="{ preset: 'panel', scale: 28, bezel: 20, specular: 0.32 }"
        class="login-panel lg-surface lg-tier-3 lg-sdf-lens lg-sdf-lens--panel lg-conic-rim"
        aria-labelledby="login-title"
      >
        <div class="login-panel__heading">
          <h1 id="login-title">{{ t("login.title") }}</h1>
          <p>{{ t("login.subtitle") }}</p>
        </div>

        <el-alert
          v-if="integrityBlocked"
          :title="t('community.integrityBlockedTitle')"
          :description="t('community.integrityBlockedDesc')"
          type="error"
          show-icon
          :closable="false"
          role="alert"
        />

        <el-alert
          v-if="noticeMessage"
          :title="noticeMessage"
          :type="noticeType"
          show-icon
          :closable="false"
          role="status"
        />

        <RequestAlert
          v-if="loginError"
          :error="loginError"
          closable
          @close="loginError = null"
        />

        <div v-if="initializing" class="login-initializing" aria-live="polite">
          <el-icon class="is-loading" :size="20" aria-hidden="true">
            <Loading />
          </el-icon>
          <span>{{ tt("正在验证登录状态…", "Checking session…") }}</span>
        </div>

        <div v-else-if="!csrfReady" class="login-retry">
          <el-button
            type="primary"
            :icon="Refresh"
            :loading="csrfLoading"
            @click="prepareLogin"
          >
            {{ tt("重新加载登录", "Reload sign-in") }}
          </el-button>
        </div>

        <el-form
          v-else
          ref="formRef"
          :model="form"
          :rules="rules"
          label-position="top"
          :disabled="submitting || integrityBlocked"
          @submit.prevent="submit"
        >
          <el-form-item :label="t('login.username')" prop="username">
            <el-input
              ref="usernameInput"
              v-model="form.username"
              autocomplete="username"
              maxlength="128"
              :placeholder="t('login.usernamePlaceholder')"
              :prefix-icon="User"
            />
          </el-form-item>
          <el-form-item :label="t('login.password')" prop="password">
            <el-input
              v-model="form.password"
              type="password"
              autocomplete="current-password"
              :placeholder="t('login.passwordPlaceholder')"
              :prefix-icon="Lock"
              show-password
            />
          </el-form-item>
          <el-button
            class="login-submit"
            native-type="submit"
            type="primary"
            :disabled="integrityBlocked"
            :loading="submitting"
          >
            {{ submitting ? t("login.submitting") : t("login.submit") }}
          </el-button>
        </el-form>
      </section>

      <aside
        class="login-community lg-surface lg-tier-2 lg-conic-rim"
        data-community-anchor="login-card"
        :aria-label="t('community.dialogTitle')"
      >
        <div class="login-community__head">
          <div class="login-community__titles">
            <span class="lg-badge lg-badge--info">{{ t("community.loginCardBadge") }}</span>
            <h2>{{ t("community.loginCardTitle") }}</h2>
          </div>
          <button
            type="button"
            class="login-community__qr-btn lg-motion-press"
            @click="openCommunityDialog({ source: 'login' })"
          >
            {{ t("community.loginScanBtn") }}
          </button>
        </div>

        <p class="login-community__desc">{{ t("community.loginCardDesc") }}</p>

        <div class="login-community__channels">
          <div class="login-community__qq-group">
            <a
              class="login-community__btn login-community__btn--qq lg-motion-press"
              :href="community.qq.url"
              target="_blank"
              rel="noopener noreferrer"
            >
              <span class="lg-tabular">QQ {{ community.qq.number }}</span>
              <span aria-hidden="true">↗</span>
            </a>
            <button
              type="button"
              class="login-community__copy lg-motion-press"
              :title="t('community.copyQqNumber')"
              :aria-label="t('community.copyQqNumber')"
              @click="copyQqGroupNumber"
            >
              {{ t("common.copy") }}
            </button>
          </div>
          <a
            class="login-community__btn login-community__btn--tg lg-motion-press"
            :href="community.telegram.url"
            target="_blank"
            rel="noopener noreferrer"
          >
            <span>Telegram</span>
            <span aria-hidden="true">↗</span>
          </a>
        </div>
      </aside>
    </div>

    <CommunityDialog />
  </main>
</template>

<script setup>
import { Loading, Lock, Refresh, User } from "@element-plus/icons-vue";
import { ElMessage } from "element-plus";
import { computed, nextTick, onBeforeUnmount, onMounted, reactive, ref } from "vue";
import { useRoute, useRouter } from "vue-router";

import AppBrand from "../components/AppBrand.vue";
import CommunityDialog from "../components/common/CommunityDialog.vue";
import LocaleSwitch from "../components/LocaleSwitch.vue";
import ThemeControl from "../components/ThemeControl.vue";
import RequestAlert from "../components/RequestAlert.vue";
import { useCommunityDialog } from "../composables/useCommunityDialog.js";
import { getCommunityConfig, installCommunityDomGuard } from "../config/community.js";
import { useI18n } from "../i18n/index.js";
import { useAuth } from "../stores/auth.js";
import { createActionLock } from "../utils/asyncState.js";
import { copyText } from "../utils/clipboard.js";
import {
  loginNoticeMessage,
  loginNoticeRequiresExplicitLogin,
  loginNoticeType,
} from "../utils/authFlow.js";
import {
  cancelTransitionSplash,
  getActiveTransitionSplash,
  notifyLoginReadyForSplash,
  triggerLoginTransitionSplash,
} from "../utils/splashPreference.js";

defineOptions({ name: "LoginView" });

const route = useRoute();
const router = useRouter();
const auth = useAuth();
const { locale, t, tt } = useI18n();
const { openCommunityDialog } = useCommunityDialog();
const community = getCommunityConfig();
const integrityBlocked = ref(false);
const formRef = ref(null);
const usernameInput = ref(null);
const initializing = ref(true);
const csrfLoading = ref(false);
const csrfReady = ref(false);
const submitting = ref(false);
const loginError = ref(null);
const sessionCheckFailed = ref(false);
const noticeDismissed = ref(false);
const submitLock = createActionLock();

const form = reactive({ username: "", password: "" });
const rules = computed(() => ({
  username: [{ required: true, message: tt("请输入用户名", "Username is required"), trigger: "blur" }],
  password: [{ required: true, message: tt("请输入密码", "Password is required"), trigger: "blur" }],
}));

const noticeMessage = computed(() => {
  void locale.value;
  return loginNoticeMessage({
    notice: String(route.query.notice || ""),
    sessionCheckFailed: sessionCheckFailed.value,
    dismissed: noticeDismissed.value,
  });
});

const noticeType = computed(() =>
  loginNoticeType(String(route.query.notice || "")),
);

function redirectTarget() {
  const target = String(route.query.redirect || "").trim();
  if (
    target.startsWith("/") &&
    !target.startsWith("/login") &&
    !target.startsWith("//") &&
    !target.includes("\\")
  ) {
    return target;
  }
  return { name: "cockpit" };
}

async function prepareLogin() {
  if (csrfLoading.value) return;
  csrfLoading.value = true;
  loginError.value = null;
  csrfReady.value = false;
  try {
    await auth.prepareLogin();
    csrfReady.value = true;
    await nextTick();
    usernameInput.value?.focus();
  } catch (error) {
    loginError.value = error;
  } finally {
    csrfLoading.value = false;
  }
}

async function initialize() {
  const notice = String(route.query.notice || "");
  if (loginNoticeRequiresExplicitLogin(notice)) {
    auth.clearSession({ checked: false });
  } else {
    try {
      if (await auth.ensureSession()) {
        const redirectSplash = triggerLoginTransitionSplash({ username: auth.state.username || "" });
        try {
          await router.replace(redirectTarget());
        } catch (navError) {
          cancelTransitionSplash("redirect-failed", { token: redirectSplash?.token });
          throw navError;
        }
        return;
      }
    } catch {
      sessionCheckFailed.value = true;
    }
  }

  await prepareLogin();
  initializing.value = false;
}

async function copyQqGroupNumber() {
  const ok = await copyText(community.qq.number);
  if (ok) ElMessage.success(t("community.qqCopied"));
  else ElMessage.warning(t("community.copyFailed"));
}

async function submit() {
  if (integrityBlocked.value) return;
  if (!submitLock.acquire()) return;
  submitting.value = true;
  let shouldClearPassword = true;
  let splashToken = 0;
  try {
    loginError.value = null;
    const valid = await formRef.value?.validate().catch(() => false);
    if (!valid) {
      shouldClearPassword = false;
      return;
    }

    noticeDismissed.value = true;
    const username = form.username.trim();
    const password = form.password;
    try {
      await auth.login(username, password);
    } catch (firstError) {
      if (firstError?.code !== "CSRF_INVALID") {
        throw firstError;
      }
      csrfReady.value = false;
      await auth.prepareLogin();
      csrfReady.value = true;
      await auth.login(username, password);
    }
    splashToken = triggerLoginTransitionSplash({ username })?.token || 0;
    try {
      await router.replace(redirectTarget());
    } catch (navError) {
      if (splashToken) {
        cancelTransitionSplash("login-failed", { token: splashToken });
        splashToken = 0;
      }
      throw navError;
    }
  } catch (error) {
    if (splashToken) {
      cancelTransitionSplash("login-failed", { token: splashToken });
      splashToken = 0;
    }
    formRef.value?.clearValidate("password");
    loginError.value = error;
    if (error?.code === "CSRF_INVALID") {
      shouldClearPassword = false;
      csrfReady.value = false;
      try {
        await auth.prepareLogin();
        csrfReady.value = true;
      } catch (refreshError) {
        loginError.value = refreshError;
      }
    }
  } finally {
    if (shouldClearPassword) {
      form.password = "";
    }
    submitting.value = false;
    submitLock.release();
  }
}

let csrfRefreshTimer = null;
let stopCommunityGuard = null;
let loginReadyRaf = 0;
let loginReadyRaf2 = 0;
let lastCsrfPreparedAt = Date.now();

async function silentRefreshLoginCsrf() {
  if (submitting.value || csrfLoading.value || initializing.value) return;
  try {
    await auth.prepareLogin();
    csrfReady.value = true;
    lastCsrfPreparedAt = Date.now();
  } catch {
    // Silent background refresh; next submit will re-prepare if needed.
  }
}

function handleVisibilityChange() {
  if (typeof document !== "undefined" && document.visibilityState === "visible") {
    if (Date.now() - lastCsrfPreparedAt > 180_000) {
      silentRefreshLoginCsrf();
    }
  }
}

onMounted(() => {
  const pendingLogoutSplash = getActiveTransitionSplash();
  const readyToken = pendingLogoutSplash?.mode === "logout" ? pendingLogoutSplash.token : 0;
  const readyDetail = readyToken ? { token: readyToken } : {};
  if (typeof window !== "undefined" && typeof window.requestAnimationFrame === "function") {
    loginReadyRaf = window.requestAnimationFrame(() => {
      loginReadyRaf = 0;
      loginReadyRaf2 = window.requestAnimationFrame(() => {
        loginReadyRaf2 = 0;
        notifyLoginReadyForSplash(readyDetail);
      });
    });
  } else {
    void nextTick(() => notifyLoginReadyForSplash(readyDetail));
  }
  initialize().finally(() => {
    lastCsrfPreparedAt = Date.now();
  });
  stopCommunityGuard = installCommunityDomGuard({
    selectors: ['[data-community-anchor="login-card"]'],
    expectedHrefs: [community.qq.url, community.telegram.url],
    onViolation: () => {
      integrityBlocked.value = true;
    },
    onRestore: () => {
      integrityBlocked.value = false;
    },
  });
  csrfRefreshTimer = setInterval(silentRefreshLoginCsrf, 420_000);
  if (typeof document !== "undefined") {
    document.addEventListener("visibilitychange", handleVisibilityChange);
  }
});

onBeforeUnmount(() => {
  if (typeof window !== "undefined" && typeof window.cancelAnimationFrame === "function") {
    if (loginReadyRaf) {
      window.cancelAnimationFrame(loginReadyRaf);
      loginReadyRaf = 0;
    }
    if (loginReadyRaf2) {
      window.cancelAnimationFrame(loginReadyRaf2);
      loginReadyRaf2 = 0;
    }
  }
  if (stopCommunityGuard) {
    stopCommunityGuard();
    stopCommunityGuard = null;
  }
  if (csrfRefreshTimer) {
    clearInterval(csrfRefreshTimer);
    csrfRefreshTimer = null;
  }
  if (typeof document !== "undefined") {
    document.removeEventListener("visibilitychange", handleVisibilityChange);
  }
});
</script>

<style scoped>
.login-page {
  position: relative;
  display: flex;
  flex-direction: column;
  align-items: center;
  justify-content: center;
  width: 100%;
  min-width: 100%;
  max-width: 100%;
  box-sizing: border-box;
}

.login-appearance {
  display: inline-flex;
  align-items: center;
  gap: 8px;
}

.login-ambient {
  display: none !important;
  background: none !important;
}

.login-shell {
  width: min(420px, 100%);
  max-width: min(420px, 100%);
  min-width: 0;
  margin-inline: auto;
}

.login-panel {
  width: 100%;
  max-width: 100%;
  min-width: 0;
  padding: 24px;
  border-radius: 20px;
}

.login-panel :deep(.el-input__wrapper) {
  min-height: 42px;
  padding: 2px 12px;
  border-radius: 10px;
  background: var(--lg-input-glass-bg);
  box-shadow: 0 0 0 1px var(--lg-input-glass-rim) inset, var(--lg-input-glass-shadow);
}

.login-panel :deep(.el-input__wrapper:hover) {
  background: var(--lg-input-glass-hover-bg);
  box-shadow: 0 0 0 1px var(--lg-input-glass-hover-rim) inset, var(--lg-input-glass-shadow);
}

.login-panel :deep(.el-input__wrapper.is-focus),
.login-panel :deep(.el-input__wrapper:focus-within) {
  background: var(--lg-input-glass-focus-bg);
  box-shadow: 0 0 0 1.5px var(--lg-input-glass-focus-rim) inset, var(--lg-input-glass-focus-shadow);
}

.login-submit {
  border-radius: 10px;
}

.login-community {
  width: 100%;
  margin-top: 14px;
  padding: 16px 18px;
  border-radius: 18px;
  display: flex;
  flex-direction: column;
  gap: 10px;
  box-sizing: border-box;
}

.login-community__head {
  display: flex;
  align-items: flex-start;
  justify-content: space-between;
  gap: 10px;
}

.login-community__titles {
  display: flex;
  flex-direction: column;
  align-items: flex-start;
  gap: 5px;
  min-width: 0;
}

.login-community__titles h2 {
  margin: 0;
  font-size: 14px;
  font-weight: 700;
  line-height: 1.35;
  color: var(--lg-text-strong, var(--text));
}

.login-community__qr-btn {
  flex: 0 0 auto;
  min-height: 30px;
  padding: 0 11px;
  border-radius: 999px;
  border: 1px solid var(--lg-chip-glass-rim, var(--lg-row-border));
  background: var(--lg-chip-glass-bg, var(--lg-row-bg));
  color: var(--lg-text-strong, var(--text));
  font-size: 12px;
  font-weight: 650;
  cursor: pointer;
  white-space: nowrap;
}

.login-community__qr-btn:hover {
  border-color: var(--lg-info-rim);
  color: var(--primary);
}

.login-community__desc {
  margin: 0;
  font-size: 12.5px;
  line-height: 1.45;
  color: var(--lg-text-subtle, var(--text-secondary));
}

.login-community__channels {
  display: grid;
  grid-template-columns: minmax(0, 1.35fr) minmax(0, 1fr);
  gap: 8px;
}

.login-community__qq-group {
  display: flex;
  align-items: stretch;
  gap: 6px;
  min-width: 0;
}

.login-community__btn {
  display: inline-flex;
  align-items: center;
  justify-content: center;
  gap: 5px;
  min-height: 36px;
  padding: 0 11px;
  border-radius: 10px;
  font-size: 12.5px;
  font-weight: 650;
  text-decoration: none;
  white-space: nowrap;
  color: #ffffff;
}

.login-community__btn--qq {
  flex: 1 1 auto;
  min-width: 0;
  background: linear-gradient(135deg, #007aff 0%, #0284c7 100%);
  box-shadow: 0 4px 12px rgba(2, 132, 199, 0.22);
}

.login-community__btn--tg {
  background: linear-gradient(135deg, #229ed9 0%, #0ea5e9 100%);
  box-shadow: 0 4px 12px rgba(14, 165, 233, 0.22);
}

.login-community__btn--qq:hover,
.login-community__btn--tg:hover {
  filter: brightness(1.06);
}

.login-community__copy {
  flex: 0 0 auto;
  min-height: 36px;
  padding: 0 10px;
  border-radius: 10px;
  border: 1px solid rgba(15, 23, 42, 0.15);
  background: rgba(255, 255, 255, 0.56);
  box-shadow: inset 0 1px 0 rgba(255, 255, 255, 0.72);
  color: var(--lg-text-strong, var(--text));
  font-size: 12px;
  font-weight: 600;
  cursor: pointer;
  white-space: nowrap;
  transition: background-color 140ms ease, border-color 140ms ease, color 140ms ease;
}

.login-community__copy:hover {
  background: rgba(255, 255, 255, 0.78);
  border-color: rgba(15, 23, 42, 0.24);
}

.login-community__copy:focus-visible {
  outline: 2px solid var(--focus-ring, #2563eb);
  outline-offset: 2px;
}

:global(html:is(.dark, [data-theme="dark"]) .login-community__copy) {
  background: rgba(148, 163, 184, 0.14);
  border-color: rgba(148, 197, 255, 0.24);
  box-shadow: inset 0 1px 0 rgba(255, 255, 255, 0.10);
  color: #eef5ff;
}

:global(html:is(.dark, [data-theme="dark"]) .login-community__copy:hover) {
  background: rgba(148, 163, 184, 0.24);
  border-color: rgba(148, 197, 255, 0.36);
  color: #ffffff;
}

:global(html:is([data-lg-intensity="tinted"], :not([data-lg-intensity])):not(.dark):not([data-theme="dark"]):not([data-lg-reduced-transparency="1"]) .login-community__copy) {
  background: linear-gradient(168deg, rgba(236, 245, 255, 0.46) 0%, rgba(224, 239, 255, 0.39) 100%);
  border-color: rgba(104, 142, 194, 0.24);
  box-shadow: 0 1px 2px rgba(15, 23, 42, 0.06), inset 0 1px 0 rgba(255, 255, 255, 0.68);
  color: #0f172a;
}

:global(html:is([data-lg-intensity="tinted"], :not([data-lg-intensity])):not(.dark):not([data-theme="dark"]):not([data-lg-reduced-transparency="1"]) .login-community__copy:hover) {
  background: linear-gradient(168deg, rgba(242, 248, 255, 0.66) 0%, rgba(230, 242, 255, 0.58) 100%);
  border-color: rgba(37, 99, 235, 0.36);
  color: #0052b8;
}

:global(html:is(.dark, [data-theme="dark"]):is([data-lg-intensity="tinted"], :not([data-lg-intensity])):not([data-lg-reduced-transparency="1"]) .login-community__copy) {
  background: rgba(30, 44, 70, 0.58);
  border-color: rgba(158, 192, 238, 0.30);
  box-shadow: inset 0 1px 0 rgba(255, 255, 255, 0.14);
  color: #eef5ff;
}

:global(html:is(.dark, [data-theme="dark"]):is([data-lg-intensity="tinted"], :not([data-lg-intensity])):not([data-lg-reduced-transparency="1"]) .login-community__copy:hover) {
  background: rgba(42, 62, 96, 0.76);
  border-color: rgba(147, 197, 253, 0.48);
  color: #ffffff;
}

:global(html[data-lg-intensity="solid"] .login-community__copy),
:global(html[data-lg-reduced-transparency="1"] .login-community__copy) {
  background: #ffffff;
  border-color: rgba(15, 23, 42, 0.22);
  box-shadow: 0 1px 2px rgba(15, 23, 42, 0.07);
  color: #0f172a;
}

:global(html[data-lg-intensity="solid"] .login-community__copy:hover),
:global(html[data-lg-reduced-transparency="1"] .login-community__copy:hover) {
  background: #f1f5f9;
  border-color: rgba(37, 99, 235, 0.42);
  color: #1d4ed8;
}

:global(html:is(.dark, [data-theme="dark"])[data-lg-intensity="solid"] .login-community__copy),
:global(html:is(.dark, [data-theme="dark"])[data-lg-reduced-transparency="1"] .login-community__copy) {
  background: #1f2b3d;
  border-color: rgba(148, 184, 232, 0.32);
  box-shadow: 0 1px 2px rgba(0, 0, 0, 0.28);
  color: #f1f5f9;
}

:global(html:is(.dark, [data-theme="dark"])[data-lg-intensity="solid"] .login-community__copy:hover),
:global(html:is(.dark, [data-theme="dark"])[data-lg-reduced-transparency="1"] .login-community__copy:hover) {
  background: #29384f;
  border-color: rgba(147, 197, 253, 0.48);
  color: #ffffff;
}

@media (max-width: 480px) {
  .login-community__channels {
    grid-template-columns: 1fr;
  }
}

@media (max-width: 480px) {
  .login-page {
    padding: 56px 14px 20px;
  }

  .login-appearance {
    right: 14px;
    top: 12px;
  }

  .login-panel {
    gap: 18px;
    padding: 20px 18px;
    border-radius: 20px;
  }

  .login-panel__heading h1 {
    font-size: 22px;
  }
}
</style>
