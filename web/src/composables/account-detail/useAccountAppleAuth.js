import { ElMessage } from "element-plus";
import { nextTick, reactive, ref } from "vue";

import {
  generateAccountDeviceCode,
  getAccountHMEConnection,
  loginAppleSession,
  requestAccountHMEConnection,
  requestAppleVerificationCode,
  verifyAppleSession,
} from "../../api/admin.js";
import { tt } from "../../i18n/index.js";
import {
  showRequestError,
  successMessage,
} from "../../utils/feedback.js";
import { isAppleSessionInvalid } from "./useAccountMailSync.js";
import { emitApprovalChanged } from "../useApprovalRealtimeSync.js";
import { normalizeAutoLoginRegion } from "../../utils/autoLogin.js";

export const appleLoginRules = {
  appleId: [{ required: true, get message() { return tt("请填写 Apple ID", "Enter your Apple ID"); }, trigger: "blur" }],
  password: [{ required: true, get message() { return tt("请填写密码", "Enter your password"); }, trigger: "blur" }],
  region: [{ required: true, get message() { return tt("请选择服务区域", "Select a region"); }, trigger: "change" }],
};

export const appleVerificationRules = {
  code: [
    { required: true, get message() { return tt("请填写验证码", "Enter the verification code"); }, trigger: "blur" },
    {
      pattern: /^\d{6}$/,
      get message() { return tt("请输入 6 位数字验证码", "Enter a 6-digit code"); },
      trigger: ["blur", "change"],
    },
  ],
};

export function useAccountAppleAuth({
  account,
  auth,
  appleSession,
  hmeConnection,
  readinessCardRef,
  isViewActive,
  isCurrentAccount,
  beginDetailMutation,
  loadDetail,
  buildAppleLoginPayload,
  onResumeAutoCreation,
  onResumeAliasSync,
}) {
  const hmeAutoConnecting = ref(false);
  const appleAuthVisible = ref(false);
  const appleAuthStep = ref("login");
  const appleAuthLoading = ref(false);
  const appleAuthError = ref(null);
  const appleAuthDialogRef = ref(null);
  const appleLoginForm = reactive({
    appleId: "",
    password: "",
    region: "global",
    useLocalDeviceCode: true,
  });
  const appleVerificationForm = reactive({ code: "" });
  const appleAuthChallenge = reactive({ challengeId: "", flow: "" });
  const appleWebVerification = ref(null);
  const appleCodeMethod = ref("device");
  const appleCodePhoneId = ref(null);

  let resumeAliasSyncAfterAuth = false;
  let resumeAutoCreationAfterAuth = false;
  let authSeq = 0;
  let connectionSeq = 0;
  let readSeq = 0;

  function captureAuthOperation(accountId) {
    const ticket = ++authSeq;
    return () => ticket === authSeq && isViewActive() && isCurrentAccount(accountId);
  }

  function resetAccountAuth() {
    connectionSeq++;
    readSeq++;
    hmeAutoConnecting.value = false;
    appleAuthLoading.value = false;
    cancelAppleAuth();
    appleCodeMethod.value = "device";
    appleCodePhoneId.value = null;
  }

  function appleVerificationActionLabel() {
    if (resumeAutoCreationAfterAuth) return tt("验证并开启", "Verify & Enable");
    if (resumeAliasSyncAfterAuth) return tt("验证并同步", "Verify & Sync");
    return tt("验证", "Verify");
  }

  function appleVerificationHint() {
    const info = appleWebVerification.value;
    const hasPhones = Boolean(
      (Array.isArray(info?.phones) && info.phones.length > 0) ||
        (Array.isArray(info?.trusted_phones) && info.trusted_phones.length > 0) ||
        (Array.isArray(info?.trustedPhones) && info.trustedPhones.length > 0),
    );
    if (!info) return tt("请在受信任的 Apple 设备上查看验证码。", "Check your trusted Apple device for the code.");
    if (info.method === "sms" && info.sent) {
      return tt("已发送短信验证码，请查收。", "SMS code requested. Check your phone.");
    }
    if (info.method === "device" && info.sent) {
      return tt("已发送设备验证码，请查看 Apple 设备。", "Device code requested. Check your Apple device.");
    }
    if (info.sms_hidden) {
      return hasPhones
        ? tt(
          "暂不支持重发短信；若已收到，选好号码后直接填写。",
          "SMS resend unavailable. If received, pick the number and enter the code.",
        )
        : tt(
          "暂不支持短信验证，请查看 Apple 设备获取验证码。",
          "SMS unavailable. Check your trusted Apple device.",
        );
    }
    if (!info.method && hasPhones) {
      return tt(
        "请选择手机号；已收到可直接填，否则点击发送。",
        "Pick a phone number. Enter the code or click Send.",
      );
    }
    if (hasPhones) {
      return tt(
        "尚未确认发送。可查看设备验证码，或选手机号发送短信。",
        "Delivery not confirmed. Check your device or send an SMS.",
      );
    }
    return tt(
      "请查看 Apple 设备上的 6 位验证码。如需短信，请到 appleid.apple.com 添加手机号。",
      "Check your Apple device for the 6-digit code. Add a phone at appleid.apple.com for SMS.",
    );
  }

  function resetAppleAuthForm() {
    appleWebVerification.value = null;
    appleAuthError.value = null;
    appleLoginForm.password = "";
    appleVerificationForm.code = "";
    Object.assign(appleAuthChallenge, { challengeId: "", flow: "" });
  }

  function openAppleLogin({
    error = null,
    resumeSync = false,
    resumeAutoCreation = false,
  } = {}) {
    if (!account.value || !isViewActive()) return;
    authSeq++;
    appleAuthLoading.value = false;
    appleWebVerification.value = null;
    resumeAliasSyncAfterAuth = resumeSync;
    resumeAutoCreationAfterAuth = resumeAutoCreation;
    appleAuthStep.value = "login";
    appleAuthError.value = error;
    appleLoginForm.appleId = appleSession.value?.appleId || account.value.email || "";
    appleLoginForm.password = "";
    appleLoginForm.region = normalizeAutoLoginRegion(appleSession.value?.region || account.value?.region || "global");
    appleLoginForm.useLocalDeviceCode = Boolean(hmeConnection.value?.localDeviceReady);
    appleVerificationForm.code = "";
    Object.assign(appleAuthChallenge, { challengeId: "", flow: "" });
    appleAuthVisible.value = true;
    nextTick(() => appleAuthDialogRef.value?.clearValidateLogin?.());
  }

  function cancelAppleAuth() {
    if (appleAuthLoading.value) return;
    authSeq++;
    resumeAliasSyncAfterAuth = false;
    resumeAutoCreationAfterAuth = false;
    appleAuthVisible.value = false;
    resetAppleAuthForm();
  }

  function closeAppleAuthDialog(done) {
    if (appleAuthLoading.value) return;
    authSeq++;
    resumeAliasSyncAfterAuth = false;
    resumeAutoCreationAfterAuth = false;
    resetAppleAuthForm();
    done();
  }

  function returnToAppleLogin() {
    if (appleAuthLoading.value) return;
    authSeq++;
    appleAuthStep.value = "login";
    appleAuthError.value = null;
    appleLoginForm.password = "";
    appleVerificationForm.code = "";
    Object.assign(appleAuthChallenge, { challengeId: "", flow: "" });
    nextTick(() => appleAuthDialogRef.value?.clearValidateLogin?.());
  }

  function mergedAppleSession(result) {
    return {
      status: result.status,
      appleId: result.appleSession?.appleId || appleLoginForm.appleId.trim(),
      region: result.appleSession?.region || appleLoginForm.region,
      authenticatedAt: result.appleSession?.authenticatedAt || null,
      expiresAt: result.appleSession?.expiresAt || null,
    };
  }

  function applyAppleWebVerification(info) {
    appleWebVerification.value = info || null;
    appleCodeMethod.value = info?.method || (info?.phones?.length ? "sms" : "device");
    appleCodePhoneId.value = info?.method === "sms" ? info.phone_id : (info?.phones?.[0]?.id ?? null);
  }

  async function loadHMEConnection(targetAccountId) {
    const id = targetAccountId ?? account.value?.id;
    if (!id || !isViewActive() || !isCurrentAccount(id)) return;
    const ticket = ++readSeq;
    try {
      const prevState = hmeConnection.value?.state;
      const info = await getAccountHMEConnection(id, { bypassCache: true });
      if (ticket !== readSeq || !isViewActive() || !isCurrentAccount(id)) return;
      hmeConnection.value = info;
      if (prevState && prevState !== info?.state) {
        readinessCardRef.value?.reload();
      }
    } catch {
      // 兼容旧版或未初始化接口，不阻断页面加载
    }
  }

  async function triggerAutoHMEConnect(intent = "connect") {
    if (!account.value?.id || hmeAutoConnecting.value) return;
    const accountId = account.value.id;
    const ticket = ++connectionSeq;
    const current = () => ticket === connectionSeq && isViewActive() && isCurrentAccount(accountId);
    if (!current()) return;
    readSeq++;
    hmeAutoConnecting.value = true;
    try {
      const info = await requestAccountHMEConnection(accountId, intent, auth.state.csrfToken);
      if (!current()) return;
      readSeq++;
      hmeConnection.value = info;
      readinessCardRef.value?.reload();
      if (
        info.state === "ready" ||
        (intent === "create" && info.operations?.create) ||
        (intent === "webmail" && info.operations?.webmail)
      ) {
        successMessage(
          intent === "webmail"
            ? tt("iCloud 网页收件已就绪。", "iCloud web mail is ready.")
            : tt("隐私邮箱已通过本机虚拟 Mac 就绪。", "Hide My Email ready via local virtual Mac."),
        );
        await loadDetail({ silent: true });
        if (current()) emitApprovalChanged({ source: "apple-hme-auto-connect", accountId });
      } else if (info.state === "connecting") {
        ElMessage({
          type: "info",
          message: tt("正在通过本机虚拟 Mac 自动连接，请稍候…", "Connecting via local virtual Mac…"),
        });
      } else if (info.requiredAction?.message) {
        ElMessage({ type: "warning", message: info.requiredAction.message });
      }
    } catch (error) {
      if (!current()) return;
      showRequestError(
        error,
        tt(
          "自动连接失败，请检查虚拟 Mac 或改用手动登录。",
          "Auto-connect failed. Check virtual Mac or sign in manually.",
        ),
      );
      await loadHMEConnection(accountId);
      if (current()) readinessCardRef.value?.reload();
    } finally {
      if (current()) {
        hmeAutoConnecting.value = false;
      }
    }
  }

  async function finishAppleAuthentication(result, accountId, current) {
    if (!current()) return;
    appleSession.value = mergedAppleSession(result);
    const shouldResumeSync = resumeAliasSyncAfterAuth;
    const shouldResumeAutoCreation = resumeAutoCreationAfterAuth;
    resumeAliasSyncAfterAuth = false;
    resumeAutoCreationAfterAuth = false;
    appleAuthVisible.value = false;
    resetAppleAuthForm();
    successMessage(tt("Apple 登录成功。", "Signed in to Apple."));
    await loadHMEConnection(accountId);
    if (!current()) return;
    readinessCardRef.value?.reload();
    emitApprovalChanged({ source: "apple-session-auth", accountId });
    if (shouldResumeAutoCreation) {
      await nextTick();
      if (!current()) return;
      await onResumeAutoCreation?.();
    }
    if (shouldResumeSync) {
      await nextTick();
      if (!current()) return;
      await onResumeAliasSync?.();
    }
  }

  async function submitAppleLogin() {
    if (appleAuthLoading.value || !account.value) return;
    const accountId = account.value.id;
    const current = captureAuthOperation(accountId);
    if (!current()) return;
    appleAuthLoading.value = true;
    try {
      const valid = await Promise.resolve(appleAuthDialogRef.value?.validateLogin?.()).catch(() => false);
      if (!valid || !current()) return;
      beginDetailMutation();
      appleAuthError.value = null;
      const useLocalAuto = Boolean(
        appleLoginForm.useLocalDeviceCode && hmeConnection.value?.localDeviceReady,
      );
      const payload = buildAppleLoginPayload(appleLoginForm);
      const result = await loginAppleSession(accountId, payload, auth.state.csrfToken);
      if (!current()) return;
      appleSession.value = mergedAppleSession(result);
      appleLoginForm.password = "";
      if (result.status === "verification_required") {
        if (!result.challengeId) {
          throw new Error(tt("未返回验证标识，请重新登录。", "Missing verification challenge. Please sign in again."));
        }
        Object.assign(appleAuthChallenge, {
          challengeId: result.challengeId,
          flow: result.flow,
        });
        applyAppleWebVerification(result.verification);
        appleAuthStep.value = "verification";
        await nextTick();
        if (!current()) return;
        appleAuthDialogRef.value?.clearValidateVerification?.();
        if (useLocalAuto) {
          try {
            const generatedRes = await generateAccountDeviceCode(accountId, auth.state.csrfToken);
            if (!current()) return;
            const generated = String(generatedRes?.code || "").trim();
            if (/^\d{6}$/.test(generated)) {
              appleCodeMethod.value = "device";
              appleVerificationForm.code = generated;
              const verificationPayload = {
                challenge_id: result.challengeId,
                code: generated,
                verification_method: "device",
              };
              if (result.flow) {
                verificationPayload.flow = result.flow;
              }
              const verified = await verifyAppleSession(accountId, verificationPayload, auth.state.csrfToken);
              if (!current()) return;
              if (verified.status === "authenticated") {
                await finishAppleAuthentication(verified, accountId, current);
                return;
              }
            }
          } catch (autoErr) {
            if (!current()) return;
            appleAuthError.value = autoErr;
          }
        }
        return;
      }
      if (result.status === "authenticated") {
        await finishAppleAuthentication(result, accountId, current);
        return;
      }
      throw new Error(tt("Apple 登录返回未知状态，请重试。", "Unexpected Apple sign-in status. Please retry."));
    } catch (error) {
      if (!current()) return;
      appleAuthError.value = error;
    } finally {
      if (current()) appleAuthLoading.value = false;
    }
  }

  async function requestAppleVerificationCodeNow() {
    if (appleAuthLoading.value || !account.value || !appleAuthChallenge.challengeId) return;
    const accountId = account.value.id;
    const current = captureAuthOperation(accountId);
    if (!current()) return;
    appleAuthLoading.value = true;
    appleAuthError.value = null;
    appleVerificationForm.code = "";
    if (appleWebVerification.value) {
      appleWebVerification.value = { ...appleWebVerification.value, sent: false };
    }
    try {
      const result = await requestAppleVerificationCode(
        accountId,
        {
          challenge_id: appleAuthChallenge.challengeId,
          method: appleCodeMethod.value,
          phone_id: appleCodeMethod.value === "sms" ? appleCodePhoneId.value : 0,
        },
        auth.state.csrfToken,
      );
      if (!current()) return;
      applyAppleWebVerification(result.verification);
    } catch (error) {
      if (!current()) return;
      appleAuthError.value = error;
    } finally {
      if (current()) appleAuthLoading.value = false;
    }
  }

  async function submitAppleVerification() {
    if (appleAuthLoading.value || !account.value) return;
    const accountId = account.value.id;
    const current = captureAuthOperation(accountId);
    if (!current()) return;
    appleAuthLoading.value = true;
    try {
      const valid = await Promise.resolve(appleAuthDialogRef.value?.validateVerification?.()).catch(() => false);
      if (!valid || !current()) return;
      beginDetailMutation();
      appleAuthError.value = null;
      const verificationPayload = {
        challenge_id: appleAuthChallenge.challengeId,
        code: appleVerificationForm.code.trim(),
      };
      if (appleWebVerification.value) {
        verificationPayload.verification_method = appleCodeMethod.value;
        if (appleCodeMethod.value === "sms") {
          verificationPayload.phone_id = appleCodePhoneId.value;
        }
      }
      if (appleAuthChallenge.flow) {
        verificationPayload.flow = appleAuthChallenge.flow;
      }
      const result = await verifyAppleSession(accountId, verificationPayload, auth.state.csrfToken);
      if (!current()) return;
      if (result.status !== "authenticated") {
        throw new Error(
          tt(
            "验证码已提交，但登录未完成，请重试。",
            "Code submitted, but sign-in did not finish. Please retry.",
          ),
        );
      }
      await finishAppleAuthentication(result, accountId, current);
    } catch (error) {
      if (!current()) return;
      if (isAppleSessionInvalid(error)) {
        openAppleLogin({
          error,
          resumeSync: resumeAliasSyncAfterAuth,
          resumeAutoCreation: resumeAutoCreationAfterAuth,
        });
        return;
      }
      appleAuthError.value = error;
    } finally {
      if (current()) appleAuthLoading.value = false;
    }
  }

  return {
    resetAccountAuth,
    hmeAutoConnecting,
    appleAuthVisible,
    appleAuthStep,
    appleAuthLoading,
    appleAuthError,
    appleAuthDialogRef,
    appleLoginForm,
    appleVerificationForm,
    appleWebVerification,
    appleCodeMethod,
    appleCodePhoneId,
    appleVerificationActionLabel,
    appleVerificationHint,
    openAppleLogin,
    cancelAppleAuth,
    closeAppleAuthDialog,
    returnToAppleLogin,
    loadHMEConnection,
    triggerAutoHMEConnect,
    submitAppleLogin,
    requestAppleVerificationCodeNow,
    submitAppleVerification,
  };
}
