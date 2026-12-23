import { ElMessage } from "element-plus";
import { computed, ref } from "vue";

import {
  createRandomAliases,
  setAliasAutoCreation,
} from "../../api/admin.js";
import { tt } from "../../i18n/index.js";
import { createActionLock } from "../../utils/asyncState.js";
import {
  showRequestError,
  successMessage,
} from "../../utils/feedback.js";
import { formatTime } from "../../utils/format.js";
import { isAppleSessionInvalid } from "./useAccountMailSync.js";

const AUTO_CREATION_ERROR_ENTRIES = Object.freeze({
  APPLE_CREATION_BUDGET_WAIT: [
    "正在等待本地创建额度恢复，非 Apple 限流。",
    "Waiting for local creation quota (not an Apple rate limit).",
  ],
  APPLE_LOGIN_REQUIRED: [
    "尚未登录 Apple，请点击“同步地址目录”登录。",
    "Not signed in to Apple. Click Sync Directory to sign in.",
  ],
  APPLE_SESSION_EXPIRED: [
    "Apple 登录已过期，请点击“同步地址目录”重新登录。",
    "Apple sign-in expired. Click Sync Directory to sign in again.",
  ],
  APPLE_HME_AUTH_FAILED: [
    "已登录，但隐藏邮箱拒绝了此会话，请检查 iCloud 网页状态。",
    "Signed in, but Hide My Email rejected this session. Check iCloud web status.",
  ],
  APPLE_CREDENTIALS_INVALID: [
    "Apple 账号或密码无效，请重新登录。",
    "Invalid Apple credentials. Please sign in again.",
  ],
  APPLE_VERIFICATION_INVALID: [
    "验证码无效，请重新登录并完成双重验证。",
    "Invalid verification code. Sign in again and complete 2FA.",
  ],
  APPLE_PHONE_SELECTION_REQUIRED: [
    "请选择用于接收短信的手机号后继续。",
    "Select a trusted phone number to receive the SMS code.",
  ],
  APPLE_FLOW_EXPIRED: [
    "验证已超时，请重新登录并完成双重验证。",
    "Verification timed out. Sign in again and complete 2FA.",
  ],
  APPLE_ACCOUNT_ACTION_REQUIRED: [
    "需前往 appleid.apple.com 确认条款或处理账号提醒。",
    "Action required on appleid.apple.com (terms or account check).",
  ],
  APPLE_RATE_LIMITED: [
    "触发 Apple 限流，默认暂停 1 小时（以 Apple 提示为准）。",
    "Rate-limited by Apple; paused for 1 hour (or Apple Retry-After).",
  ],
  APPLE_ALIAS_CAPACITY_REACHED: [
    "隐藏邮箱数量已达 Apple 上限，请先清理无用地址。",
    "Apple Hide My Email limit reached. Remove unused aliases first.",
  ],
  APPLE_CREATION_NOT_ALLOWED: [
    "Apple 暂不允许创建（HTTP 412），详情见操作日志。",
    "Apple disallowed creation (HTTP 412). See logs for details.",
  ],
  APPLE_UPSTREAM_ERROR: [
    "Apple 服务暂不可用，稍后自动重试。",
    "Apple service unavailable. Will retry automatically.",
  ],
  APPLE_ALIAS_CONFIRMATION_PENDING: [
    "等待 Apple 确认上次创建结果，确认前不会重复创建。",
    "Awaiting confirmation of the last creation before retrying.",
  ],
  APPLE_ACCOUNT_MISMATCH: [
    "登录的 Apple 账号或转发邮箱与当前主号不符。",
    "Signed-in Apple ID or forward-to address does not match this account.",
  ],
  APPLE_FORWARDING_TARGET_MISSING: [
    "Apple 未确认默认转发邮箱，请先在 iCloud 设置好。",
    "Default forward-to email not confirmed. Set it in iCloud first.",
  ],
  ACCOUNT_CHANGED: [
    "操作期间主号信息已变动，请刷新后重试。",
    "Account changed during creation. Refresh and retry.",
  ],
  ALIAS_OWNERSHIP_CONFLICT: [
    "该隐私邮箱已归属其他主号，请核对后再试。",
    "This alias belongs to another account.",
  ],
  ACCOUNT_DISABLED: [
    "主号已停用，请先启用。",
    "Account is disabled. Enable it first.",
  ],
  AUTO_CREATION_UNAVAILABLE: [
    "自动创建暂不可用，请稍后重试。",
    "Auto creation unavailable. Please retry later.",
  ],
  ALIAS_LIMIT_REACHED: [
    "已达隐私邮箱数量上限。",
    "Alias limit reached.",
  ],
  AUTO_CREATE_PLAN_CORRECTION_FAILED: [
    "无法保存下次执行时间，请检查数据库。",
    "Failed to save next run time. Check database status.",
  ],
  AUTO_CREATE_SCHEDULE_ERROR: [
    "自动创建定时任务出错，请查看操作日志。",
    "Auto-creation schedule error. Check logs for details.",
  ],
  AUTO_CREATION_PERSISTENCE_ERROR: [
    "创建结果写入数据库失败，请检查数据库。",
    "Failed to save result. Check database status.",
  ],
  AUTO_CREATION_CRYPTO_ERROR: [
    "本地密钥处理失败，请检查密钥配置。",
    "Local encryption error. Check key configuration.",
  ],
});

const _autoCreationErrorDescriptors = {};
for (const [code, [zh, en]] of Object.entries(AUTO_CREATION_ERROR_ENTRIES)) {
  _autoCreationErrorDescriptors[code] = {
    enumerable: true,
    get: () => tt(zh, en),
  };
}

export const AUTO_CREATION_ERROR_MESSAGES = Object.freeze(
  Object.defineProperties({}, _autoCreationErrorDescriptors),
);

export function isLocalCreationBudgetWait(value) {
  const message = String(value || "");
  const code = message.toUpperCase();
  return code.includes("APPLE_CREATION_BUDGET_WAIT") || message.includes("本地主号创建预算已用尽");
}

export function isAppleRateLimited(value) {
  const message = String(value || "");
  const code = message.toUpperCase();
  return (
    code.includes("APPLE_RATE_LIMITED") ||
    message.includes("Apple 请求被限流") ||
    message.includes("Apple 请求过于频繁") ||
    message.includes("Apple 返回了限流")
  );
}

export function autoCreationErrorMessage(value) {
  const original = String(value ?? "");
  const code = original.trim();
  if (Object.prototype.hasOwnProperty.call(AUTO_CREATION_ERROR_MESSAGES, code)) {
    return AUTO_CREATION_ERROR_MESSAGES[code];
  }
  if (isLocalCreationBudgetWait(code)) {
    return AUTO_CREATION_ERROR_MESSAGES.APPLE_CREATION_BUDGET_WAIT;
  }
  if (isAppleRateLimited(code)) {
    return AUTO_CREATION_ERROR_MESSAGES.APPLE_RATE_LIMITED;
  }
  return original;
}

export function isAutoCreationRateLimited(item) {
  const error = String(item?.lastError || "").trim();
  return (
    isAppleRateLimited(error) ||
    (item?.status === "cooldown" && !isLocalCreationBudgetWait(error))
  );
}

export function formatAutoPlannedAt(value) {
  const planned = Array.isArray(value)
    ? value.filter(Boolean)
    : value
      ? [value]
      : [];
  if (!planned.length) return "-";
  const first = formatTime(planned[0], { seconds: true });
  return planned.length > 1
    ? tt("{first} 等 {n} 个", "{first} (+{more} more)", {
      first,
      n: planned.length,
      more: planned.length - 1,
    })
    : first;
}

function normalizedAutoCreationStatus(item) {
  return String(item?.status || "").trim().toLowerCase().replaceAll("-", "_");
}

export function useAccountAutoCreation({
  account,
  auth,
  appleSession,
  autoCreation,
  detailLoading,
  detailLoadedOnce,
  syncLoading,
  syncActive,
  manualAliasLoading,
  aliasesSyncLoading,
  appleDisconnectLoading,
  appleConnectionLoading,
  appleAuthLoading,
  isCurrentAccount,
  beginDetailMutation,
  loadDetail,
  openAppleLogin,
}) {
  const autoCreationLoading = ref(false);
  const randomAliasCount = ref(1);
  const randomAliasLoading = ref(false);
  const randomAliasError = ref(null);
  const autoCreationLock = createActionLock();
  const randomAliasLock = createActionLock();

  const autoCreationControlDisabled = computed(
    () =>
      autoCreationLoading.value ||
      randomAliasLoading.value ||
      manualAliasLoading.value ||
      aliasesSyncLoading.value ||
      appleDisconnectLoading.value ||
      appleConnectionLoading.value ||
      appleAuthLoading.value,
  );

  const autoCreationToggleDisabled = computed(
    () =>
      autoCreationControlDisabled.value ||
      (!account.value?.enabled && !autoCreation.value?.enabled),
  );

  function isAutoCreationUnready(item) {
    const status = normalizedAutoCreationStatus(item);
    return (
      status === "loading" ||
      status === "initializing" ||
      Boolean(detailLoading?.value && !detailLoadedOnce?.value && !item)
    );
  }

  function hasExplicitAutoCreationPauseHistory(item) {
    if (!item || typeof item !== "object") return false;
    if (normalizedAutoCreationStatus(item) === "paused") return true;
    return Boolean(
      item.pausedAt ||
        item.paused_at ||
        item.pausedReason ||
        item.paused_reason ||
        item.lastAttemptedAt ||
        item.lastCreatedAt ||
        item.lastAliasAddress ||
        item.lastError,
    );
  }

  function autoCreationStatusLabel(item) {
    if (isAutoCreationUnready(item)) return tt("加载中…", "Loading…");
    if (account.value && !account.value.enabled) return tt("主号已停用", "Account Disabled");
    if (!item?.enabled) {
      return hasExplicitAutoCreationPauseHistory(item)
        ? tt("手动暂停中", "Manually Paused")
        : tt("未开启", "Off");
    }
    if (isAutoCreationRateLimited(item)) {
      return tt("限流冷却中", "Rate-Limit Cooldown");
    }
    switch (normalizedAutoCreationStatus(item)) {
      case "running":
      case "creating":
      case "in_progress":
        return tt("创建中", "Creating");
      case "error":
      case "failed":
        return tt("最近失败", "Last Failed");
      case "paused":
        return tt("已暂停", "Paused");
      case "cooldown":
        return isLocalCreationBudgetWait(item?.lastError)
          ? tt("等待本地额度", "Waiting for Quota")
          : tt("等待中", "Queued");
      case "login_required":
        return tt("需登录 Apple", "Sign-In Needed");
      case "pending":
        return tt("等待执行", "Pending");
      case "verification_required":
        return tt("需验证 Apple", "Verify Needed");
      case "scheduled":
      case "enabled":
      case "ready":
      case "idle":
      case "":
        return tt("已开启", "Enabled");
      default:
        return item.status || tt("已开启", "Enabled");
    }
  }

  function autoCreationStatusType(item) {
    if (isAutoCreationUnready(item)) return "info";
    if (!item?.enabled) return "info";
    // Apple 限流冷却是需要关注的异常暂停，不应显示为绿色成功态
    if (isAutoCreationRateLimited(item)) return "warning";
    switch (normalizedAutoCreationStatus(item)) {
      case "running":
      case "creating":
      case "in_progress":
      case "pending":
        return "warning";
      case "error":
      case "failed":
        return "danger";
      case "paused":
      case "cooldown":
        return "info";
      case "login_required":
      case "verification_required":
        return "warning";
      default:
        return "success";
    }
  }

  async function performSetAutoCreation(enabled) {
    if (!account.value || !autoCreationLock.acquire()) return false;
    const accountId = account.value.id;
    const desiredEnabled = Boolean(enabled);
    beginDetailMutation();
    autoCreationLoading.value = true;
    try {
      const updated = await setAliasAutoCreation(accountId, desiredEnabled, auth.state.csrfToken);
      if (!isCurrentAccount(accountId)) return false;
      autoCreation.value = updated;
      successMessage(
        desiredEnabled
          ? tt("已开启自动创建。", "Auto creation enabled.")
          : tt("已关闭自动创建。", "Auto creation disabled."),
      );
      return true;
    } catch (error) {
      if (!isCurrentAccount(accountId)) return false;
      if (desiredEnabled && isAppleSessionInvalid(error)) {
        if (appleSession.value) {
          appleSession.value = { ...appleSession.value, status: "expired" };
        }
        openAppleLogin({ error, resumeAutoCreation: true });
        return false;
      }
      showRequestError(error, tt("自动创建设置失败，请重试。", "Failed to update auto creation. Please retry."));
      return false;
    } finally {
      autoCreationLoading.value = false;
      autoCreationLock.release();
    }
  }

  async function generateRandomAliases() {
    if (!account.value) return;
    if (!account.value.enabled) {
      randomAliasError.value = new Error(
        tt("主号已停用，无法生成随机邮箱。", "Account is disabled; cannot generate addresses."),
      );
      return;
    }
    if (syncLoading.value || syncActive.value || !randomAliasLock.acquire()) return;
    const accountId = account.value.id;
    const count = Number(randomAliasCount.value);
    if (!Number.isInteger(count) || count < 1 || count > 1000) {
      randomAliasError.value = new Error(
        tt("数量需为 1 到 1000 的整数。", "Enter a whole number from 1 to 1000."),
      );
      randomAliasLock.release();
      return;
    }
    beginDetailMutation();
    randomAliasLoading.value = true;
    randomAliasError.value = null;
    try {
      const result = await createRandomAliases(accountId, { count }, auth.state.csrfToken);
      if (!isCurrentAccount(accountId)) return;
      const generatedCount = Math.max(
        0,
        Number(result.count) || (Array.isArray(result.created) ? result.created.length : 0),
      );
      await loadDetail();
      if (!isCurrentAccount(accountId)) return;
      successMessage(
        tt(
          "已生成 {count} 个随机邮箱，可在列表中复制密钥。",
          "Generated {count} random address(es). Copy credentials from the list.",
          { count: generatedCount },
        ),
      );
    } catch (error) {
      if (!isCurrentAccount(accountId)) return;
      randomAliasError.value = error;
      showRequestError(error, tt("生成随机邮箱失败，请重试。", "Failed to generate addresses. Please retry."));
    } finally {
      randomAliasLoading.value = false;
      randomAliasLock.release();
    }
  }

  function hasPendingGenerationMutations() {
    return (
      autoCreationLoading.value ||
      randomAliasLoading.value ||
      autoCreationLock.hasAny() ||
      randomAliasLock.hasAny()
    );
  }

  function resetGenerationState() {
    randomAliasCount.value = 1;
    randomAliasError.value = null;
  }

  function disposeGeneration() {
    autoCreation.value = null;
    randomAliasError.value = null;
  }

  return {
    autoCreationLoading,
    randomAliasCount,
    randomAliasLoading,
    randomAliasError,
    autoCreationControlDisabled,
    autoCreationToggleDisabled,
    autoCreationStatusLabel,
    autoCreationStatusType,
    performSetAutoCreation,
    generateRandomAliases,
    hasPendingGenerationMutations,
    resetGenerationState,
    disposeGeneration,
  };
}
