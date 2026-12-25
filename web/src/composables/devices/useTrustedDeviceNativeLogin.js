import { ElMessage } from "element-plus";
import { computed, ref, watch } from "vue";

import {
  generateAccountDeviceCode,
  loginAccountNativeAuth,
  requestAccountNativeCode,
  verifyAccountNativeCode,
} from "../../api/admin.js";
import {
  normalizeNativeAuthError,
  resolveSmsUnavailableNote,
  resolveTwoFactorOwnerBanner,
  resolveTwoFactorVerifyHint,
} from "../../utils/twoFactorCopy.js";
import { tt } from "../../i18n/index.js";
import { emitApprovalChanged } from "../useApprovalRealtimeSync.js";

export function useTrustedDeviceNativeLogin({
  selectedAccount,
  nativeAuth,
  getCsrfToken,
  onAuthenticated,
  isAlive = () => true,
  notifySuccess = (message) => {
    if (typeof document !== "undefined") {
      ElMessage.success(message);
    }
  },
  notifyInfo = (message) => {
    if (typeof document !== "undefined") {
      ElMessage.info(message);
    }
  },
  notifyWarning = (message) => {
    if (typeof document !== "undefined") {
      ElMessage.warning({ message, duration: 8000, showClose: true });
    }
  },
}) {
  const loginDialogVisible = ref(false);
  const loginMode = ref("login");
  const forceReauth = ref(false);
  const loginStep = ref("login");
  const loginLoading = ref(false);
  const localCodeLoading = ref(false);
  const codeReqLoading = ref(false);
  const loginError = ref(null);
  const loginPassword = ref("");
  const useSavedPasswordOnLogin = ref(false);
  const useLocalCodeOnLogin = ref(true);
  const challengeId = ref("");
  const verifyMethod = ref("trusted_device");
  const verificationOwner = ref("");
  const localCodeEligible = ref(false);
  const trustedDeviceCount = ref(0);
  const trustedDeviceNames = ref([]);
  const noTrustedDevices = ref(false);
  const phoneDiscoveryDegraded = ref(false);
  const trustedPhones = ref([]);
  const selectedPhoneId = ref(null);
  const requestAfter = ref(null);
  const verifyCode = ref("");
  const mailboxBootstrapWarning = ref("");
  const sessionAccountId = ref(0);
  let loginSessionGen = 0;

  function resolveMailboxBootstrapWarning(res) {
    return String(
      res?.mailboxBootstrapWarning ||
        res?.mailbox_bootstrap_warning ||
        res?.verification?.mailboxBootstrapWarning ||
        res?.verification?.mailbox_bootstrap_warning ||
        "",
    ).trim();
  }

  function handleMailboxBootstrapWarning(res) {
    const warning = resolveMailboxBootstrapWarning(res);
    mailboxBootstrapWarning.value = warning;
    if (!warning) return;
    const hasGuidance =
      warning.includes("无需重") ||
      warning.includes("不需要重") ||
      warning.includes("邮箱开通");
    notifyWarning(
      hasGuidance
        ? warning
        : tt(
            `原生设备认证已成功保存，无需重新登录；首个 @icloud.com 邮箱可稍后在邮箱开通页一键完成（${warning}）。`,
            `Native device sign-in saved (no re-login needed). You can finish activating the first @icloud.com mailbox later in Mail Setup (${warning}).`,
          ),
    );
  }

  function clearLoadingFlags() {
    loginLoading.value = false;
    localCodeLoading.value = false;
    codeReqLoading.value = false;
  }

  function invalidateLoginSession() {
    loginSessionGen += 1;
    clearLoadingFlags();
  }

  function isSessionCurrent(expectedGen, expectedAccountId) {
    return (
      isAlive() &&
      expectedGen === loginSessionGen &&
      loginDialogVisible.value &&
      Number(selectedAccount.value?.id || 0) === expectedAccountId &&
      sessionAccountId.value === expectedAccountId
    );
  }

  const verificationOwnerBanner = computed(() =>
    resolveTwoFactorOwnerBanner({
      owner: verificationOwner.value,
      noTrustedDevices: noTrustedDevices.value,
      hasPhones: trustedPhones.value.length > 0,
      phoneDiscoveryDegraded: phoneDiscoveryDegraded.value,
      trustedDeviceNames: trustedDeviceNames.value,
      trustedDeviceCount: trustedDeviceCount.value,
      contextAction: tt("完成登录", "to sign in"),
    }),
  );

  const verifyHint = computed(() =>
    resolveTwoFactorVerifyHint({
      method: verifyMethod.value,
      hasPhones: trustedPhones.value.length > 0,
      phoneCount: trustedPhones.value.length,
      selectedPhoneId: selectedPhoneId.value,
      localCodeEligible: localCodeEligible.value,
      noTrustedDevices: noTrustedDevices.value,
      phoneDiscoveryDegraded: phoneDiscoveryDegraded.value,
    }),
  );

  const smsUnavailableNote = computed(() =>
    resolveSmsUnavailableNote({
      hasPhones: trustedPhones.value.length > 0,
      noTrustedDevices: noTrustedDevices.value,
      phoneDiscoveryDegraded: phoneDiscoveryDegraded.value,
    }),
  );

  function clearDialogFields() {
    loginPassword.value = "";
    useSavedPasswordOnLogin.value = Boolean(nativeAuth.value?.hasSavedPassword);
    useLocalCodeOnLogin.value = true;
    challengeId.value = "";
    verifyCode.value = "";
    verifyMethod.value = "trusted_device";
    verificationOwner.value = "";
    localCodeEligible.value = false;
    trustedDeviceCount.value = 0;
    trustedDeviceNames.value = [];
    noTrustedDevices.value = false;
    phoneDiscoveryDegraded.value = false;
    trustedPhones.value = [];
    selectedPhoneId.value = null;
    requestAfter.value = null;
    mailboxBootstrapWarning.value = "";
    loginError.value = null;
    loginStep.value = "login";
  }

  function resetLoginDialog() {
    invalidateLoginSession();
    sessionAccountId.value = Number(selectedAccount.value?.id || 0);
    loginMode.value = "login";
    forceReauth.value = false;
    clearDialogFields();
  }

  function returnToLoginStep() {
    invalidateLoginSession();
    challengeId.value = "";
    verifyCode.value = "";
    loginError.value = null;
    loginStep.value = "login";
  }

  function openNativeLoginDialog(options = {}) {
    const accountId = Number(selectedAccount.value?.id || 0);
    if (!accountId) return;
    invalidateLoginSession();
    sessionAccountId.value = accountId;
    const requestedMode = options && typeof options === "object" ? options.mode : "";
    const requestedForceReauth = Boolean(
      requestedMode === "force_reauth" || (options && typeof options === "object" && options.forceReauth),
    );
    forceReauth.value = requestedForceReauth;
    if (
      !requestedForceReauth &&
      (requestedMode === "refresh_device_credentials" ||
        (nativeAuth.value?.status === "authenticated" && nativeAuth.value?.hasDeviceToken === false))
    ) {
      loginMode.value = "refresh_device_credentials";
    } else {
      loginMode.value = "login";
    }
    clearDialogFields();
    loginDialogVisible.value = true;
  }

  watch(
    loginDialogVisible,
    (visible) => {
      if (!visible) {
        invalidateLoginSession();
      }
    },
    { flush: "sync" },
  );

  watch(
    () => Number(selectedAccount.value?.id || 0),
    (nextId, prevId) => {
      if (nextId !== prevId) {
        invalidateLoginSession();
        sessionAccountId.value = nextId;
        if (loginDialogVisible.value) {
          loginDialogVisible.value = false;
        }
        clearDialogFields();
      }
    },
    { flush: "sync" },
  );

  watch(
    verifyMethod,
    (nextMethod) => {
      if (nextMethod === "sms" && !selectedPhoneId.value && trustedPhones.value.length === 1) {
        selectedPhoneId.value = trustedPhones.value[0]?.id ?? null;
      }
    },
    { flush: "sync" },
  );

  function resolveBoundAccountId() {
    const currentId = Number(selectedAccount.value?.id || 0);
    if (!currentId) return 0;
    if (!sessionAccountId.value) {
      sessionAccountId.value = currentId;
    }
    if (sessionAccountId.value !== currentId) return 0;
    return currentId;
  }

  async function submitNativeLogin() {
    const targetAccountId = resolveBoundAccountId();
    if (!targetAccountId || !loginDialogVisible.value) return;
    const useSavedCredentials = Boolean(
      useSavedPasswordOnLogin.value && nativeAuth.value?.hasSavedPassword && !loginPassword.value,
    );
    if (!useSavedCredentials && !loginPassword.value) {
      loginError.value = { message: tt("请输入 Apple ID 密码", "Enter your Apple ID password") };
      return;
    }
    const sessionGen = loginSessionGen;
    const submittedPassword = loginPassword.value;
    const useLocalCode = Boolean(
      useLocalCodeOnLogin.value && nativeAuth.value?.hasApsCredential,
    );
    const syncDeviceRegistration = Boolean(
      loginMode.value === "refresh_device_credentials" || nativeAuth.value?.hasApsCredential,
    );
    loginLoading.value = true;
    loginError.value = null;
    try {
      const res = await loginAccountNativeAuth(
        targetAccountId,
        {
          password: submittedPassword,
          use_local_device_code: useLocalCode,
          ...(useSavedCredentials ? { use_saved_credentials: true } : {}),
          ...(syncDeviceRegistration ? { sync_device_registration: true } : {}),
          ...(forceReauth.value ? { force_reauth: true } : {}),
        },
        getCsrfToken(),
      );
      if (sessionGen === loginSessionGen) {
        loginPassword.value = "";
      }
      if (!isSessionCurrent(sessionGen, targetAccountId)) return;
      if (
        res.status === "two_factor_required" ||
        res.status === "verification_required" ||
        res.challengeId
      ) {
        challengeId.value = res.challengeId || "";
        trustedPhones.value = Array.isArray(res.trustedPhones) ? res.trustedPhones : [];
        noTrustedDevices.value = Boolean(res.noTrustedDevices);
        phoneDiscoveryDegraded.value = Boolean(res.phoneDiscoveryDegraded);
        localCodeEligible.value = Boolean(res.localCodeEligible);
        verificationOwner.value = res.verificationOwner || "";
        trustedDeviceCount.value = Number(res.trustedDeviceCount || 0);
        trustedDeviceNames.value = Array.isArray(res.trustedDeviceNames)
          ? res.trustedDeviceNames
          : [];
        requestAfter.value = res.requestAfter || null;
        if (res.method === "sms" && trustedPhones.value.length > 0) {
          verifyMethod.value = "sms";
        } else if (noTrustedDevices.value && trustedPhones.value.length > 0) {
          verifyMethod.value = "sms";
        } else {
          verifyMethod.value = "trusted_device";
        }
        if (res.selectedPhoneId) {
          selectedPhoneId.value = res.selectedPhoneId;
        } else if (trustedPhones.value.length === 1) {
          selectedPhoneId.value = trustedPhones.value[0]?.id ?? null;
        } else {
          selectedPhoneId.value = null;
        }
        loginStep.value = "verify";
        return;
      }
      loginDialogVisible.value = false;
      if (res.deviceCredentialsSynced) {
        notifySuccess(
          tt(
            "已补全当前虚拟设备凭据并刷新登记（未新增设备）",
            "Device credentials updated on existing virtual device (no new device added)",
          ),
        );
      } else {
        notifySuccess(
          res.autoVerified
            ? tt("已用本机虚拟设备自动完成登录", "Signed in automatically with local virtual device")
            : tt("登录状态已恢复", "Session restored"),
        );
      }
      handleMailboxBootstrapWarning(res);
      await onAuthenticated?.();
      emitApprovalChanged({ source: "trusted-device-native-login", accountId: targetAccountId });
    } catch (err) {
      if (isSessionCurrent(sessionGen, targetAccountId)) {
        if (err?.code === "SAVED_PASSWORD_UNAVAILABLE") {
          useSavedPasswordOnLogin.value = false;
        }
        loginError.value = normalizeNativeAuthError(err, {
          action: "login",
          localCodeEligible: Boolean(nativeAuth.value?.hasApsCredential),
        });
      }
    } finally {
      if (isAlive() && sessionGen === loginSessionGen) loginLoading.value = false;
    }
  }

  async function fillLocalCode() {
    const targetAccountId = resolveBoundAccountId();
    if (!targetAccountId || !loginDialogVisible.value) return;
    const sessionGen = loginSessionGen;
    localCodeLoading.value = true;
    loginError.value = null;
    try {
      const res = await generateAccountDeviceCode(targetAccountId, getCsrfToken());
      if (!isSessionCurrent(sessionGen, targetAccountId)) return;
      verifyMethod.value = "trusted_device";
      verifyCode.value = res.code || "";
      notifySuccess(tt("已填入本机 6 位验证码", "Local 6-digit code filled"));
    } catch (err) {
      if (isSessionCurrent(sessionGen, targetAccountId)) loginError.value = err;
    } finally {
      if (isAlive() && sessionGen === loginSessionGen) localCodeLoading.value = false;
    }
  }

  async function requestRemoteCode() {
    const targetAccountId = resolveBoundAccountId();
    const currentChallengeId = challengeId.value;
    if (!targetAccountId || !loginDialogVisible.value || !currentChallengeId) return;
    const sessionGen = loginSessionGen;
    const methodSnapshot = verifyMethod.value;
    const phoneSnapshot = selectedPhoneId.value;
    codeReqLoading.value = true;
    loginError.value = null;
    try {
      const res = await requestAccountNativeCode(
        targetAccountId,
        {
          challenge_id: currentChallengeId,
          method: methodSnapshot,
          ...(methodSnapshot === "sms" && phoneSnapshot
            ? { phone_id: phoneSnapshot }
            : {}),
        },
        getCsrfToken(),
      );
      if (!isSessionCurrent(sessionGen, targetAccountId)) return;
      if (res?.requestAfter) {
        requestAfter.value = res.requestAfter;
      }
      if (Array.isArray(res?.trustedPhones) && res.trustedPhones.length > 0) {
        trustedPhones.value = res.trustedPhones;
      }
      if (res?.verificationOwner) {
        verificationOwner.value = res.verificationOwner;
      }
      if (typeof res?.localCodeEligible === "boolean") {
        localCodeEligible.value = res.localCodeEligible;
      }
      if (typeof res?.noTrustedDevices === "boolean") {
        noTrustedDevices.value = res.noTrustedDevices;
      }
      if (typeof res?.phoneDiscoveryDegraded === "boolean") {
        phoneDiscoveryDegraded.value = res.phoneDiscoveryDegraded;
      }
      if (Array.isArray(res?.trustedDeviceNames)) {
        trustedDeviceNames.value = res.trustedDeviceNames;
      }
      if (typeof res?.trustedDeviceCount === "number") {
        trustedDeviceCount.value = res.trustedDeviceCount;
      }
      if (res?.selectedPhoneId) {
        selectedPhoneId.value = res.selectedPhoneId;
      }
      if (res?.method === "sms" || (noTrustedDevices.value && trustedPhones.value.length > 0)) {
        verifyMethod.value = "sms";
      }
      notifySuccess(
        verifyMethod.value === "sms"
          ? tt("已发送短信验证码", "SMS code requested")
          : tt("已发送设备验证码", "Device code requested"),
      );
    } catch (err) {
      if (isSessionCurrent(sessionGen, targetAccountId)) {
        if (
          err?.code === "APPLE_CODE_COOLDOWN" ||
          err?.code === "APPLE_RATE_LIMITED" ||
          err?.code === "HME_CONNECTION_RETRY_WAIT"
        ) {
          const waitSeconds =
            Number(err?.retryAfterSeconds) > 0
              ? Number(err.retryAfterSeconds)
              : 60;
          requestAfter.value = new Date(
            Date.now() + waitSeconds * 1000,
          ).toISOString();
        }
        loginError.value = normalizeNativeAuthError(err, {
          action: "request_code",
          method: methodSnapshot,
          localCodeEligible: Boolean(
            localCodeEligible.value || nativeAuth.value?.hasApsCredential,
          ),
          hasPhones: trustedPhones.value.length > 0,
        });
      }
    } finally {
      if (isAlive() && sessionGen === loginSessionGen) codeReqLoading.value = false;
    }
  }

  async function submitNativeVerify() {
    const targetAccountId = resolveBoundAccountId();
    const currentChallengeId = challengeId.value;
    if (!targetAccountId || !loginDialogVisible.value || !currentChallengeId) return;
    const code = verifyCode.value.trim();
    if (!/^\d{6}$/.test(code)) {
      loginError.value = { message: tt("请输入 6 位数字验证码", "Enter the 6-digit code") };
      return;
    }
    const sessionGen = loginSessionGen;
    const methodSnapshot = verifyMethod.value;
    const phoneSnapshot = selectedPhoneId.value;
    const syncDeviceRegistration = Boolean(
      loginMode.value === "refresh_device_credentials" || nativeAuth.value?.hasApsCredential,
    );
    loginLoading.value = true;
    loginError.value = null;
    try {
      const res = await verifyAccountNativeCode(
        targetAccountId,
        {
          challenge_id: currentChallengeId,
          code,
          method: methodSnapshot,
          ...(methodSnapshot === "sms" && phoneSnapshot
            ? { phone_id: phoneSnapshot }
            : {}),
          ...(syncDeviceRegistration ? { sync_device_registration: true } : {}),
        },
        getCsrfToken(),
      );
      if (!isSessionCurrent(sessionGen, targetAccountId)) return;
      if (
        res?.status === "verification_required" ||
        res?.status === "two_factor_required" ||
        (res?.challengeId && res?.status !== "authenticated")
      ) {
        if (res.challengeId) {
          challengeId.value = res.challengeId;
        }
        if (
          Array.isArray(res.trustedPhones) &&
          (res.trustedPhones.length > 0 || trustedPhones.value.length === 0)
        ) {
          trustedPhones.value = res.trustedPhones;
        }
        if (typeof res.noTrustedDevices === "boolean") {
          noTrustedDevices.value = res.noTrustedDevices;
        }
        if (typeof res.phoneDiscoveryDegraded === "boolean") {
          phoneDiscoveryDegraded.value = res.phoneDiscoveryDegraded;
        }
        if (typeof res.localCodeEligible === "boolean") {
          localCodeEligible.value = res.localCodeEligible;
        }
        if (res.verificationOwner) {
          verificationOwner.value = res.verificationOwner;
        }
        if (res.noTrustedDevices) {
          trustedDeviceCount.value = 0;
          trustedDeviceNames.value = [];
        } else {
          if (typeof res.trustedDeviceCount === "number" && res.trustedDeviceCount > 0) {
            trustedDeviceCount.value = res.trustedDeviceCount;
          }
          if (Array.isArray(res.trustedDeviceNames) && res.trustedDeviceNames.length > 0) {
            trustedDeviceNames.value = res.trustedDeviceNames;
          }
        }
        if (res.requestAfter) {
          requestAfter.value = res.requestAfter;
        }
        if (res.method === "sms" && trustedPhones.value.length > 0) {
          verifyMethod.value = "sms";
        } else if (noTrustedDevices.value && trustedPhones.value.length > 0) {
          verifyMethod.value = "sms";
        } else if (res.method === "trusted_device") {
          verifyMethod.value = "trusted_device";
        }
        if (res.selectedPhoneId) {
          selectedPhoneId.value = res.selectedPhoneId;
        } else if (trustedPhones.value.length === 1) {
          selectedPhoneId.value = trustedPhones.value[0]?.id ?? null;
        } else if (!trustedPhones.value.some((p) => p.id === selectedPhoneId.value)) {
          selectedPhoneId.value = null;
        }
        verifyCode.value = "";
        loginError.value = null;
        loginStep.value = "verify";
        loginDialogVisible.value = true;
        notifyInfo(
          tt(
            "设备已信任，请再输入 6 位码以确认 Apple 条款",
            "Device trusted. Enter another 6-digit code to accept Apple terms.",
          ),
        );
        return;
      }
      loginDialogVisible.value = false;
      if (res?.deviceCredentialsSynced) {
        notifySuccess(
          tt(
            "已补全当前虚拟设备凭据并刷新登记（未新增设备）",
            "Device credentials updated on existing virtual device (no new device added)",
          ),
        );
      } else {
        notifySuccess(
          tt(
            "验证成功，可点击「同步 Apple 全部设备」查看",
            "Verified. Click 'Sync All Apple Devices' to view the list.",
          ),
        );
      }
      handleMailboxBootstrapWarning(res);
      await onAuthenticated?.();
      emitApprovalChanged({ source: "trusted-device-native-verify", accountId: targetAccountId });
    } catch (err) {
      if (isSessionCurrent(sessionGen, targetAccountId)) {
        loginError.value = normalizeNativeAuthError(err, {
          action: "verify",
          method: methodSnapshot,
          localCodeEligible: Boolean(
            localCodeEligible.value || nativeAuth.value?.hasApsCredential,
          ),
          hasPhones: trustedPhones.value.length > 0,
        });
      }
    } finally {
      if (isAlive() && sessionGen === loginSessionGen) loginLoading.value = false;
    }
  }

  return {
    loginDialogVisible,
    loginMode,
    forceReauth,
    loginStep,
    loginLoading,
    localCodeLoading,
    codeReqLoading,
    loginError,
    loginPassword,
    useSavedPasswordOnLogin,
    useLocalCodeOnLogin,
    challengeId,
    verifyMethod,
    verificationOwner,
    localCodeEligible,
    trustedDeviceCount,
    trustedDeviceNames,
    noTrustedDevices,
    phoneDiscoveryDegraded,
    trustedPhones,
    selectedPhoneId,
    requestAfter,
    verifyCode,
    mailboxBootstrapWarning,
    verificationOwnerBanner,
    verifyHint,
    smsUnavailableNote,
    resetLoginDialog,
    returnToLoginStep,
    openNativeLoginDialog,
    submitNativeLogin,
    fillLocalCode,
    requestRemoteCode,
    submitNativeVerify,
  };
}
