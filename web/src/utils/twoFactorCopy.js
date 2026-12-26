import { isEnglish, tt } from "../i18n/index.js";

function formatDetectedDevicesSuffix(names = [], count = 0) {
  const cleanNames = Array.isArray(names)
    ? names.map((item) => String(item || "").trim()).filter(Boolean)
    : [];
  if (cleanNames.length > 0) {
    return isEnglish.value
      ? ` (Detected: ${cleanNames.join(", ")})`
      : `（检测到：${cleanNames.join("、")}）`;
  }
  const safeCount = Number(count || 0);
  if (safeCount > 0) {
    return tt(
      `（检测到 ${safeCount} 台受信任设备）`,
      ` (${safeCount} trusted device(s) detected)`,
    );
  }
  return "";
}

export function resolveTwoFactorOwnerBanner({
  owner = "",
  noTrustedDevices = false,
  hasPhones = false,
  phoneDiscoveryDegraded = false,
  trustedDeviceNames = [],
  trustedDeviceCount = 0,
  labelPrefix = "",
  contextAction = "",
  localDescription = "",
  externalLeadText = "",
  treatDeviceInfoAsExternal = false,
} = {}) {
  const actionText = contextAction || tt("完成验证", "to complete verification");
  if (owner === "local_virtual_device") {
    return {
      type: "success",
      title: tt(
        `${labelPrefix}验证设备：本机虚拟设备`,
        `${labelPrefix}Verification device: Local virtual device`,
      ),
      description:
        localDescription ||
        tt(
          "已绑定本机虚拟设备，可直接使用本机 6 位码，不会弹窗到其他设备。",
          "Local virtual device is ready. Use the local 6-digit code without prompting other devices.",
        ),
    };
  }

  if (noTrustedDevices) {
    if (hasPhones) {
      return {
        type: "warning",
        title: tt(
          `${labelPrefix}未找到受信任设备`,
          `${labelPrefix}No trusted devices found`,
        ),
        description: tt(
          `请选择下方手机号接收 6 位短信验证码${actionText}。`,
          `Get a 6-digit SMS code from a phone below ${actionText}.`,
        ),
      };
    }
    if (phoneDiscoveryDegraded) {
      return {
        type: "error",
        title: tt(
          `${labelPrefix}未读到受信任设备或手机号`,
          `${labelPrefix}Trusted devices and phones unavailable`,
        ),
        description: tt(
          "未读到手机号列表，请重试登录；若未开启双重认证，请到 appleid.apple.com 检查。",
          "Could not load phone numbers. Retry sign-in or check 2FA settings at appleid.apple.com.",
        ),
      };
    }
    return {
      type: "error",
      title: tt(
        `${labelPrefix}没有可用的受信任设备或手机号`,
        `${labelPrefix}No trusted devices or phone numbers`,
      ),
      description: tt(
        "请先到 appleid.apple.com 添加手机号，或登录一台 Apple 设备后再试。",
        "Add a trusted phone number or sign in on an Apple device at appleid.apple.com first.",
      ),
    };
  }

  const hasExternalDevices =
    owner === "external_device" ||
    (treatDeviceInfoAsExternal &&
      ((Array.isArray(trustedDeviceNames) && trustedDeviceNames.length > 0) ||
        Number(trustedDeviceCount || 0) > 0));

  if (hasExternalDevices) {
    const suffix = formatDetectedDevicesSuffix(trustedDeviceNames, trustedDeviceCount);
    const lead =
      externalLeadText ||
      tt(
        "本机虚拟设备尚未完成信任。",
        "Local virtual device is not trusted yet. ",
      );
    const title = tt(
      `${labelPrefix}验证设备：外部 Apple 设备${suffix}`,
      `${labelPrefix}Verification device: External Apple device${suffix}`,
    );
    const tail = hasPhones
      ? tt("请在 Apple 设备上查看验证码，或切换下方短信验证。", "Check your Apple device for the code, or switch to SMS below.")
      : phoneDiscoveryDegraded
        ? tt("未读到手机号列表，请在 Apple 设备上查看 6 位码，或重试登录。", "Phone numbers unavailable. Check your Apple device for the 6-digit code or retry sign-in.")
        : tt("没有可用手机号，请在 Apple 设备上查看 6 位码，或到 appleid.apple.com 添加。", "No phone numbers available. Check your Apple device for the code or add a phone at appleid.apple.com.");
    return { type: "warning", title, description: `${lead}${tail}` };
  }

  return null;
}

export function resolveTwoFactorVerifyHint({
  method = "trusted_device",
  hasPhones = false,
  phoneCount = 0,
  selectedPhoneId = null,
  localCodeEligible = false,
  noTrustedDevices = false,
  phoneDiscoveryDegraded = false,
} = {}) {
  const effectivePhoneCount = Math.max(Number(phoneCount || 0), hasPhones ? 1 : 0);

  if (noTrustedDevices && !hasPhones) {
    return phoneDiscoveryDegraded
      ? tt(
          "未读到手机号，请重试登录，或到 appleid.apple.com 检查设置。",
          "Phone numbers unavailable. Retry sign-in or check settings at appleid.apple.com.",
        )
      : tt(
          "未找到设备或手机号，请先到 appleid.apple.com 添加后再试。",
          "No devices or phone numbers found. Add one at appleid.apple.com first.",
        );
  }

  if (method === "sms" && hasPhones) {
    if (effectivePhoneCount > 1 && !selectedPhoneId) {
      return tt(
        "请先选一个手机号再发短信；若已收到可直接填写。",
        "Select a phone number before sending SMS, or enter a code you received.",
      );
    }
    return tt(
      "点击发送短信验证码，或直接填写已收到的 6 位码。",
      "Send an SMS code, or enter the 6-digit code you received.",
    );
  }

  if (localCodeEligible) {
    return hasPhones
      ? tt(
          "可点「填入本机 6 位码」，也可发到设备或改用短信。",
          "Click 'Fill Local 6-Digit Code', or use a device/SMS code.",
        )
      : tt(
          "可点「填入本机 6 位码」，或在 Apple 设备上查看 6 位码。",
          "Click 'Fill Local 6-Digit Code', or check your Apple device.",
        );
  }

  if (hasPhones) {
    return tt(
      "请输入 Apple 设备收到的 6 位码，或切换下方短信验证。",
      "Enter the 6-digit code from your Apple device, or switch to SMS below.",
    );
  }
  if (phoneDiscoveryDegraded) {
    return tt(
      "请输入 Apple 设备收到的 6 位码；如需短信可重试登录。",
      "Enter the 6-digit code from your Apple device, or retry sign-in for SMS.",
    );
  }
  return tt(
    "请输入 Apple 设备收到的 6 位码（未绑手机号，如需短信请到 appleid.apple.com 添加）。",
    "Enter the 6-digit code from your Apple device (no phone bound; add one at appleid.apple.com).",
  );
}

export function resolveSmsUnavailableNote({
  hasPhones = false,
  noTrustedDevices = false,
  phoneDiscoveryDegraded = false,
  smsHidden = false,
} = {}) {
  if (hasPhones) return "";
  if (smsHidden) {
    return tt(
      "当前不支持短信验证，请用受信任 Apple 设备。",
      "SMS is unavailable for this session; use a trusted Apple device.",
    );
  }
  if (phoneDiscoveryDegraded) {
    return tt(
      "未读到手机号，当前仅支持设备验证；可重试登录。",
      "Phone numbers unavailable; use a trusted device or retry sign-in.",
    );
  }
  if (noTrustedDevices) {
    return tt(
      "没有可用设备或手机号，请先到 appleid.apple.com 添加。",
      "No devices or phone numbers found; add one at appleid.apple.com.",
    );
  }
  return tt(
    "未绑定受信任手机号，暂不支持短信验证。",
    "No trusted phone bound; SMS is unavailable.",
  );
}

const STAGE_LABELS = Object.freeze({
  srp_init: ["登录准备", "sign-in init"],
  srp_complete: ["校验密码", "password check"],
  phone_discovery: ["读取手机号", "load phones"],
  send_code_trusted_device: ["发送设备验证码", "send device code"],
  send_code_sms: ["发送短信验证码", "send SMS code"],
  verify_trusted_device: ["校验设备验证码", "verify device code"],
  verify_trusted_device_legacy: ["校验设备验证码（兼容）", "verify device code (compat)"],
  verify_sms: ["校验短信验证码", "verify SMS code"],
  trust_2sv: ["建立设备信任", "trust device"],
  post_verify_srp_reauth: ["获取登录凭证", "issue login tokens"],
});

function buildUpstreamStatusTag(details, fallbackStatus = 0) {
  const upstreamStatus = Number(details?.upstream_status || 0);
  const rawAppleStatus = Number(details?.apple_status || 0);
  const appleCode = String(
    details?.apple_error_code || (rawAppleStatus !== 0 ? String(rawAppleStatus) : "") || "",
  ).trim();
  const rawStage = String(details?.stage || "").trim();
  const rawOperation = String(details?.operation || "").trim();
  const stagePair = STAGE_LABELS[rawStage];
  const stageLabel = stagePair ? (isEnglish.value ? stagePair[1] : stagePair[0]) : rawStage;
  const segments = [];
  if (upstreamStatus > 0) {
    segments.push(tt(`Apple HTTP ${upstreamStatus}`, `Apple HTTP ${upstreamStatus}`));
  } else if (fallbackStatus > 0) {
    segments.push(`HTTP ${fallbackStatus}`);
  }
  if (appleCode) {
    segments.push(tt(`错误码 ${appleCode}`, `Code ${appleCode}`));
  }
  if (stageLabel) {
    segments.push(tt(`阶段 ${stageLabel}`, `Stage ${stageLabel}`));
  } else if (rawOperation) {
    segments.push(tt(`操作 ${rawOperation}`, `Op ${rawOperation}`));
  }
  if (!segments.length) return "";
  return isEnglish.value ? ` (${segments.join(", ")})` : `（${segments.join("，")}）`;
}

function wrapActionableError(error, message) {
  if (!error || typeof error !== "object") {
    return new Error(message);
  }
  const wrapped = Object.create(Object.getPrototypeOf(error));
  Object.assign(wrapped, error);
  wrapped.message = message;
  return wrapped;
}

const HTML_DOC_PREFIX_RE = /^\s*<(?:!doctype\s+html|html|head|body)\b/i;
const HTTP_STATUS_PLACEHOLDER_RE = /^(?:\d{3}\s+)?(?:bad gateway|service unavailable|gateway time-?out|internal server error)$/i;

const GENERIC_PLACEHOLDER_MESSAGES = new Set([
  "服务暂时不可用，请稍后重试。",
  "服务暂时不可用",
  "Apple 上游服务暂时不可用",
  "Apple 原生认证接口拒绝请求",
  "请求处理失败，请稍后重试。",
  "服务响应超时，请稍后重试。",
  "网关响应超时，请稍后重试。",
  "Service is temporarily unavailable.",
  "Service is temporarily unavailable",
  "Request could not be completed.",
  "Gateway timed out. Try again shortly.",
  "The service timed out. Try again shortly.",
  "raw message",
]);

export function isGenericPlaceholderErrorMessage(message, { action = "" } = {}) {
  const trimmed = String(message ?? "").trim();
  if (!trimmed || HTML_DOC_PREFIX_RE.test(trimmed)) return true;
  if (GENERIC_PLACEHOLDER_MESSAGES.has(trimmed) || HTTP_STATUS_PLACEHOLDER_RE.test(trimmed)) return true;
  if ((action === "request_code" || action === "family_add") && trimmed === "读取 Apple 家庭状态失败") {
    return true;
  }
  return false;
}

export function extractActionableErrorDetail(detailsOrError, { allowMachineSummary = true } = {}) {
  if (!detailsOrError || typeof detailsOrError !== "object") return "";
  const details =
    detailsOrError.details && typeof detailsOrError.details === "object"
      ? detailsOrError.details
      : detailsOrError;
  const appleMsg = String(details.apple_message ?? details.appleMessage ?? "").trim();
  if (
    appleMsg &&
    !HTML_DOC_PREFIX_RE.test(appleMsg) &&
    !GENERIC_PLACEHOLDER_MESSAGES.has(appleMsg) &&
    !HTTP_STATUS_PLACEHOLDER_RE.test(appleMsg)
  ) {
    return appleMsg;
  }
  const summaryMsg = String(details.summary ?? "").trim();
  if (
    summaryMsg &&
    !HTML_DOC_PREFIX_RE.test(summaryMsg) &&
    !GENERIC_PLACEHOLDER_MESSAGES.has(summaryMsg) &&
    !HTTP_STATUS_PLACEHOLDER_RE.test(summaryMsg)
  ) {
    const isHumanReadable = /[\u4e00-\u9fff]/.test(summaryMsg) || /\s/.test(summaryMsg);
    if (allowMachineSummary || isHumanReadable) {
      return summaryMsg;
    }
  }
  return "";
}

const ADMIN_ANTIBAN_ERROR_COPY = {
  ANTIBAN_PANIC_STOP: [
    "防封全局急停已开启，敏感操作已暂停",
    "Global anti-ban stop is on. Sensitive actions are paused.",
  ],
  ACCOUNT_RISK_FROZEN: [
    "该账号因触发风控保护已冻结，请先确认安全后手动解冻",
    "This account is frozen for protection. Review the cause, then unfreeze it manually.",
  ],
  FAMILY_RISK_OBSERVE_COOLDOWN: [
    "同家庭组近期触发过风控，该账号正在观察冷却；确认风险解除后可手动解除",
    "A related family account recently triggered risk controls. This account is in an observation cooldown; clear it after reviewing the risk.",
  ],
  DEDICATED_PROXY_REQUIRED: [
    "当前策略要求使用独立代理，请先为账号配置专用代理",
    "This policy requires a dedicated proxy. Configure one for the account first.",
  ],
  CROSS_REGION_SENSITIVE_BLOCKED: [
    "代理出口与账号分区不一致，高敏操作已暂停",
    "The proxy exit region does not match the account. Sensitive actions are paused.",
  ],
  DATACENTER_SENSITIVE_BLOCKED: [
    "代理出口属于机房网络，高敏操作已暂停",
    "The proxy exit is a datacenter network. Sensitive actions are paused.",
  ],
  ANISETTE_REPROVISION_RATE_LIMITED: [
    "该账号 24 小时内设备重建次数已达上限，请稍后再试",
    "This account reached its 24-hour device rebuild limit. Try again later.",
  ],
  APS_RECONNECT_BREAKER_OPEN: [
    "推送通道连续重连失败，保护已开启，请稍后重试",
    "Push-channel reconnects failed repeatedly. Protection is active; try again later.",
  ],
  EGRESS_CIRCUIT_OPEN: [
    "当前出口暂缓请求，请稍后重试",
    "Requests from this proxy exit are paused. Try again later.",
  ],
  ACCOUNT_SELF_HEAL_ISOLATED: [
    "该账号当前处于自愈隔离状态，请确认代理或账号状态后使用「探针恢复」或手动重试",
    "This account is isolated by self-heal protection. Check the proxy or account status, then run a probe recovery or retry manually.",
  ],
  SELF_HEAL_COOLDOWN: [
    "手动探针冷却中，请稍后再试",
    "Account probe cooldown is active. Try again later.",
  ],
};

const LEGACY_GENERIC_ANTIBAN_MESSAGES = new Set([
  "当前出口暂缓请求，请稍后重试",
  "account probe cooldown is active",
  "Request could not be completed",
  "Requests from this proxy exit are paused, please try again later",
  "Account probe cooldown is active, please try again later",
  "This account is frozen for risk protection, please review and unfreeze manually",
  "A related family account recently triggered risk controls; observation cooldown is active",
  "This account reached its 24-hour device rebuild limit, please try again later",
]);

function extractAntiBanRetryAfterSeconds(error) {
  const details = error?.details && typeof error.details === "object" ? error.details : null;
  const raw = Number(
    details?.retry_after_seconds ?? details?.retryAfterSeconds ?? error?.retryAfterSeconds ?? 0,
  );
  return Number.isFinite(raw) && raw > 0 ? Math.ceil(raw) : 0;
}

function resolveAntiBanErrorMessage(error, localized, rawMsg) {
  const details = error?.details && typeof error.details === "object" ? error.details : null;
  const retrySec = extractAntiBanRetryAfterSeconds(error);
  const hasDetails = Boolean(
    Number(details?.retry_after_seconds ?? details?.retryAfterSeconds ?? 0) > 0 ||
      String(details?.reason ?? "").trim(),
  );
  const hasCJK = /[\u4e00-\u9fff]/.test(rawMsg);
  const isGenericRaw =
    !rawMsg ||
    isGenericPlaceholderErrorMessage(rawMsg) ||
    LEGACY_GENERIC_ANTIBAN_MESSAGES.has(rawMsg) ||
    rawMsg === localized[0] ||
    rawMsg === localized[1];

  if (isEnglish.value) {
    if (rawMsg && !hasCJK && !isGenericRaw) {
      if (retrySec > 0 && !/\d+\s*(?:s|sec|second|min|minute|h|hour)/i.test(rawMsg)) {
        return `${rawMsg} (retry in ~${retrySec}s)`;
      }
      return rawMsg;
    }
    return retrySec > 0 ? `${localized[1]} (retry in ~${retrySec}s)` : localized[1];
  }

  if (rawMsg && !isGenericPlaceholderErrorMessage(rawMsg)) {
    const isLegacyEnglishOnly = !hasCJK && LEGACY_GENERIC_ANTIBAN_MESSAGES.has(rawMsg);
    if (!isLegacyEnglishOnly) {
      if (!isGenericRaw) {
        return rawMsg;
      }
      if (hasDetails) {
        if (retrySec > 0 && !/\d+/.test(rawMsg)) {
          return `${rawMsg}（约 ${retrySec} 秒后重试）`;
        }
        return rawMsg;
      }
    }
  }
  return retrySec > 0 ? `${localized[0]}（约 ${retrySec} 秒后重试）` : localized[0];
}

export function resolveActionableApiErrorMessage(error, fallback = "") {
  if (!error) return fallback;
  if (typeof error === "string") {
    const clean = error.trim();
    return clean && !HTML_DOC_PREFIX_RE.test(clean) ? clean : fallback;
  }
  const code = String(error.code ?? "").trim().toUpperCase();
  const rawMsg = String(error.message ?? "").trim();
  const localized = ADMIN_ANTIBAN_ERROR_COPY[code];
  if (localized) return resolveAntiBanErrorMessage(error, localized, rawMsg);
  const detailMsg = extractActionableErrorDetail(error.details, { allowMachineSummary: true });
  if (rawMsg && !isGenericPlaceholderErrorMessage(rawMsg)) {
    const appleMsg = String(error.details?.apple_message ?? error.details?.appleMessage ?? "").trim();
    if (
      appleMsg &&
      !HTML_DOC_PREFIX_RE.test(appleMsg) &&
      !rawMsg.includes(appleMsg) &&
      !/[\u4e00-\u9fff]/.test(rawMsg)
    ) {
      return isEnglish.value ? `${rawMsg} (${appleMsg})` : `${rawMsg}（${appleMsg}）`;
    }
    return rawMsg;
  }
  if (detailMsg) {
    return detailMsg;
  }
  if (rawMsg && !HTML_DOC_PREFIX_RE.test(rawMsg)) {
    return rawMsg;
  }
  return fallback;
}

function resolvePreservedNativeDiagnostic(error, details, { action = "" } = {}) {
  const rawMsg = String(error?.message ?? "").trim();
  const appleMsg = String(details?.apple_message ?? details?.appleMessage ?? "").trim();
  const humanDetail = extractActionableErrorDetail(details, { allowMachineSummary: false });

  if (
    rawMsg &&
    /[\u4e00-\u9fff]/.test(rawMsg) &&
    !isGenericPlaceholderErrorMessage(rawMsg, { action })
  ) {
    if (appleMsg && !HTML_DOC_PREFIX_RE.test(appleMsg) && !rawMsg.includes(appleMsg)) {
      return isEnglish.value ? `${rawMsg} (${appleMsg})` : `${rawMsg}（${appleMsg}）`;
    }
    return rawMsg;
  }
  if (humanDetail) {
    return humanDetail;
  }
  return "";
}

const FAMILY_SETUP_PRECONDITION_CHECKS = new Set([
  "terms_not_accepted",
  "invalid_icloud_account",
]);

export function resolveFamilyPreconditionSetupTarget(error, fallbackAccountId = null) {
  const code = String(error?.code ?? "").trim();
  const details = error?.details && typeof error.details === "object" ? error.details : null;
  const preconditionCheck = String(
    details?.precondition_check ?? details?.preconditionCheck ?? "",
  ).trim();
  if (
    (code !== "FAMILY_PRECONDITION_FAILED" && code !== "APPLE_FAMILY_PRECONDITION") ||
    !FAMILY_SETUP_PRECONDITION_CHECKS.has(preconditionCheck)
  ) {
    return {
      matched: false,
      preconditionCheck: "",
      targetAccountId: null,
      routePath: "",
    };
  }
  const resolvedFallback =
    fallbackAccountId && typeof fallbackAccountId === "object"
      ? fallbackAccountId.fallbackAccountId
      : fallbackAccountId;
  const explicitTarget = Number(details?.target_account_id ?? details?.targetAccountId);
  const fallbackTarget = Number(resolvedFallback);
  const targetAccountId =
    Number.isFinite(explicitTarget) && explicitTarget > 0
      ? Math.trunc(explicitTarget)
      : Number.isFinite(fallbackTarget) && fallbackTarget > 0
        ? Math.trunc(fallbackTarget)
        : null;
  return {
    matched: true,
    preconditionCheck,
    targetAccountId,
    routePath: targetAccountId
      ? `/accounts/${encodeURIComponent(targetAccountId)}?section=mail&focus=icloud-mail-setup`
      : "",
  };
}

export function normalizeNativeAuthError(
  error,
  {
    action = "request_code",
    method = "trusted_device",
    localCodeEligible = false,
    hasPhones = false,
  } = {},
) {
  if (!error || typeof error !== "object") return error;

  const code = String(error.code || "").trim();
  const status = Number(error.status || 0);
  const details = error.details && typeof error.details === "object" ? error.details : null;
  const retrySec = Number(error.retryAfterSeconds || 0);
  const localTipZh = localCodeEligible ? "，或点「填入本机 6 位码」" : "";
  const localTipEn = localCodeEligible ? ", or click 'Fill Local 6-Digit Code'" : "";

  if (code === "INVALID_CREDENTIALS") {
    const tag = buildUpstreamStatusTag(details, 0);
    return wrapActionableError(
      error,
      tt(
        `Apple ID 或密码未通过认证${tag}，请核对账号与密码是否正确后重试。`,
        `Apple ID or password was rejected${tag}. Check your credentials and try again.`,
      ),
    );
  }

  if (code === "APPLE_RISK_BLOCKED") {
    const tag = buildUpstreamStatusTag(details, 0);
    return wrapActionableError(
      error,
      tt(
        `Apple 触发了该账号或当前出口的风控保护${tag}，请更换干净代理出口或先在 Apple 官方确认账号安全状态后再试。`,
        `Apple triggered a security or risk block${tag}. Switch to a clean proxy exit or check the account status with Apple first.`,
      ),
    );
  }

  if (code === "APPLE_LOGIN_REVIEW_REQUIRED") {
    const tag = buildUpstreamStatusTag(details, 0);
    return wrapActionableError(
      error,
      tt(
        `该 Apple ID 需要完成 Apple 官方登录安全审核${tag}，请先前往 account.apple.com 完成确认后再试。`,
        `This Apple ID requires an Apple sign-in review${tag}. Confirm the account at account.apple.com first.`,
      ),
    );
  }

  if (code === "APPLE_ACCOUNT_LOCKED") {
    const tag = buildUpstreamStatusTag(details, 0);
    return wrapActionableError(
      error,
      tt(
        `该 Apple ID 已被临时锁定${tag || "（错误码 -20209）"}。请先到 iforgot.apple.com 解锁或重设密码，再更新保存的密码重试。`,
        `Apple ID temporarily locked${tag || " (Code -20209)"}. Unlock or reset it at iforgot.apple.com, then update the saved password.`,
      ),
    );
  }

  if (
    code === "APPLE_NATIVE_UPSTREAM_REJECTED" ||
    code === "APPLE_UPSTREAM_ERROR" ||
    code === "FAMILY_UPSTREAM_REJECTED"
  ) {
    const preserved = resolvePreservedNativeDiagnostic(error, details, { action });
    if (preserved) {
      return preserved === error.message ? error : wrapActionableError(error, preserved);
    }
    const tag = buildUpstreamStatusTag(details, status !== 502 && status !== 422 ? status : 0);
    if (action === "request_code") {
      if (method === "sms") {
        return wrapActionableError(
          error,
          tt(
            `Apple 拒绝发送短信验证码${tag}。可切到「受信任 Apple 设备」，在 iPhone/iPad（设置 → Apple 账户 → 登录与安全性 → 获取验证码）或 Mac 获取 6 位码填入${localTipZh}。`,
            `Apple rejected the SMS request${tag}. Switch to Trusted Device and get a 6-digit code in Settings -> Apple Account -> Sign-In & Security -> Get Verification Code${localTipEn}.`,
          ),
        );
      }
      const smsAltZh = hasPhones ? "、或改用短信验证" : "";
      const smsAltEn = hasPhones ? ", or switch to SMS" : "";
      return wrapActionableError(
        error,
        tt(
          `Apple 拒绝推送验证码${tag}。请在已登录的 Apple 设备（设置 → Apple 账户 → 登录与安全性 → 获取验证码）获取 6 位码填入${localTipZh}${smsAltZh}。`,
          `Apple rejected pushing a code${tag}. Get a 6-digit code on a signed-in Apple device (Settings -> Apple Account -> Sign-In & Security -> Get Verification Code)${localTipEn}${smsAltEn}.`,
        ),
      );
    }
    if (
      action === "family_add" ||
      (code === "FAMILY_UPSTREAM_REJECTED" && details?.operation && action !== "request_code")
    ) {
      return wrapActionableError(
        error,
        tt(
          `添加家庭成员被拒绝${tag}。请检查主子号地区是否一致、家庭是否已满，或稍后重试。`,
          `Failed to add family member${tag}. Check region match, family size limit, or retry later.`,
        ),
      );
    }
    if (action === "verify") {
      return wrapActionableError(
        error,
        tt(
          `Apple 拒绝了本次验证码${tag}。请确认 6 位码最新有效，或重新输入密码重试并检查代理。`,
          `Apple rejected the code${tag}. Confirm the 6-digit code is current, or sign in again and check your proxy.`,
        ),
      );
    }
    return wrapActionableError(
      error,
      tt(
        `Apple 登录请求被拒绝或中断${tag}。请检查代理是否可用，或稍后重试。`,
        `Apple sign-in was rejected or interrupted${tag}. Check your proxy or retry later.`,
      ),
    );
  }

  if (code === "SERVICE_UNAVAILABLE" || code === "GATEWAY_TIMEOUT") {
    const preserved = resolvePreservedNativeDiagnostic(error, details, { action });
    if (preserved) {
      return preserved === error.message ? error : wrapActionableError(error, preserved);
    }
    const httpTag = status > 0 ? (isEnglish.value ? ` (HTTP ${status})` : `（HTTP ${status}）`) : "";
    if (action === "request_code") {
      return wrapActionableError(
        error,
        tt(
          `验证码发送超时或失败${httpTag}。可在受信任 Apple 设备（设置 → Apple 账户 → 登录与安全性 → 获取验证码）获取 6 位码填入${localTipZh}。`,
          `Code request timed out or failed${httpTag}. Get a 6-digit code on your Apple device (Settings -> Apple Account -> Sign-In & Security -> Get Verification Code)${localTipEn}.`,
        ),
      );
    }
    if (action === "family_add") {
      return wrapActionableError(
        error,
        tt(
          `家庭成员加入超时或失败${httpTag}，请稍后重试或检查代理。`,
          `Family join request failed${httpTag}. Retry later or check your proxy.`,
        ),
      );
    }
    if (action === "verify") {
      return wrapActionableError(
        error,
        tt(
          `验证码校验超时或失败${httpTag}，请稍后重试或检查代理。`,
          `Verification failed or timed out${httpTag}. Retry later or check your proxy.`,
        ),
      );
    }
  }

  if (code === "APPLE_APP_TOKEN_MISSING") {
    const tag = buildUpstreamStatusTag(details, 0);
    return wrapActionableError(
      error,
      tt(
        `验证后未拿到完整登录凭证${tag}。请重新输入密码登录，并检查设备信任和代理。`,
        `Incomplete login tokens after 2FA${tag}. Sign in again and check device trust and proxy.`,
      ),
    );
  }

  if (code === "NATIVE_SESSION_EXPIRED") {
    const tag = buildUpstreamStatusTag(details, 401);
    if (action === "request_code" || action === "verify") {
      return wrapActionableError(
        error,
        tt(
          `验证会话已失效${tag}，请重新输入密码登录。`,
          `Verification session expired${tag}. Sign in again with your password.`,
        ),
      );
    }
    return wrapActionableError(
      error,
      tt(
        `设备登录已失效${tag}，请重新输入密码登录。`,
        `Device session expired${tag}. Sign in again with your password.`,
      ),
    );
  }

  if (code === "APPLE_CHALLENGE_EXPIRED") {
    return wrapActionableError(
      error,
      tt(
        "验证已超时（超过 10 分钟），请重新输入密码登录。",
        "Verification timed out (over 10 min). Sign in again with your password.",
      ),
    );
  }

  if (code === "APPLE_CODE_COOLDOWN") {
    const waitZh = retrySec > 0 ? `约 ${retrySec} 秒` : "冷却结束";
    const waitEn = retrySec > 0 ? `~${retrySec}s` : "a moment";
    return wrapActionableError(
      error,
      tt(
        `发送过于频繁，请等${waitZh}再试；若设备已收到或可手动取码，直接填入即可。`,
        `Too many requests. Wait ${waitEn}, or enter a code directly from your Apple device.`,
      ),
    );
  }

  if (code === "HME_CONNECTION_RETRY_WAIT") {
    const waitZh = retrySec > 0 ? `，约 ${retrySec} 秒后自动重试` : "，将在稍后自动重试";
    const waitEn = retrySec > 0 ? `, retrying automatically in ~${retrySec}s` : "; retrying automatically soon";
    return wrapActionableError(
      error,
      tt(
        `本地自动连接冷却中${waitZh}。`,
        `Local auto-connection cooldown${waitEn}.`,
      ),
    );
  }

  if (code === "APPLE_RATE_LIMITED") {
    const waitZh = retrySec > 0 ? `（约 ${retrySec} 秒后重试）` : "";
    const waitEn = retrySec > 0 ? ` (wait ~${retrySec}s)` : "";
    return wrapActionableError(
      error,
      tt(
        `Apple 限制了此账号或代理的请求频率${waitZh}，请稍后再试。`,
        `Apple rate-limited this account or proxy${waitEn}. Try again later.`,
      ),
    );
  }

  return error;
}
