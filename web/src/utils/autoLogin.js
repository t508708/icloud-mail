import { tt } from "../i18n/index.js";

// 区域归一：CHN/CN/china/中国 → cn；其余（global/空/未知）→ global。
export function normalizeAutoLoginRegion(value) {
  const key = String(value ?? "").trim().toLowerCase();
  if (["cn", "chn", "china", "mainland", "中国", "中国大陆"].includes(key)) return "cn";
  return "global";
}

export function normalizeAutoLoginConfig(raw) {
  if (
    !raw ||
    typeof raw.enabled !== "boolean" ||
    typeof raw.region !== "string" ||
    typeof raw.password_configured !== "boolean" ||
    typeof raw.code_url_configured !== "boolean"
  ) {
    throw new Error(
      tt(
        "自动登录配置不完整，请刷新后再保存。",
        "Incomplete auto sign-in config; reload before saving.",
      ),
    );
  }
  const fallbackMethodRaw = String(raw.fallback_method || "auto").trim();
  const fallbackMethod = ["auto", "trusted_device", "sms"].includes(fallbackMethodRaw) ? fallbackMethodRaw : "auto";
  return {
    enabled: raw.enabled,
    region: normalizeAutoLoginRegion(raw.region),
    codeSource: raw.code_source === "trusted_device_local" ? "trusted_device_local" : "external_url",
    passwordConfigured: raw.password_configured,
    codeURLConfigured: raw.code_url_configured,
    fallbackCodeURLConfigured: Boolean(raw.fallback_code_url_configured),
    fallbackMethod,
    channels: (Array.isArray(raw.channels) ? raw.channels : []).map((item) => ({
      channel: ["legacy", "icloud_web"].includes(item?.channel) ? "legacy" : ["new", "apple_account"].includes(item?.channel) ? "new" : "unknown",
      status: String(item?.status || "idle"),
      lastErrorCode: /^[A-Z0-9_]{1,80}$/.test(String(item?.last_error_code || "")) ? item.last_error_code : "",
      lastAttemptAt: item?.last_attempt_at || null,
      lastSuccessAt: item?.last_success_at || null,
      nextAttemptAt: item?.next_attempt_at || null,
    })),
  };
}

function isValidHTTPURL(raw) {
  try {
    const parsed = new URL(raw);
    return ["http:", "https:"].includes(parsed.protocol) && Boolean(parsed.hostname);
  } catch {
    return false;
  }
}

export function autoLoginValidation(form, saved = {}) {
  if (form.mailboxType === "custom" || !form.autoLoginEnabled) return {};
  const errors = {};
  if (!["global", "cn"].includes(normalizeAutoLoginRegion(form.autoLoginRegion)) || !String(form.autoLoginRegion || "").trim()) {
    errors.autoLoginRegion = tt("请选择 Apple 区域", "Select an Apple region");
  }
  if (!String(form.autoLoginPassword || "").length && !saved.passwordConfigured) {
    errors.autoLoginPassword = tt("请填写 Apple ID 密码", "Enter Apple ID password");
  }
  const codeSource = form.autoLoginCodeSource === "trusted_device_local" ? "trusted_device_local" : "external_url";
  if (codeSource === "trusted_device_local") {
    const fallbackURL = String(form.autoLoginFallbackCodeURL || "").trim();
    if (fallbackURL && !isValidHTTPURL(fallbackURL)) {
      errors.autoLoginFallbackCodeURL = tt(
        "请填写有效的 http/https 备用接码链接",
        "Enter a valid http/https backup code URL",
      );
    }
    return errors;
  }
  const codeURL = String(form.autoLoginCodeURL || "").trim();
  if (!codeURL && !saved.codeURLConfigured) {
    errors.autoLoginCodeURL = tt("请填写双重验证接码链接", "Enter a 2FA code URL");
  } else if (codeURL && !isValidHTTPURL(codeURL)) {
    errors.autoLoginCodeURL = tt(
      "请填写有效的 http/https 接码链接",
      "Enter a valid http/https code URL",
    );
  }
  return errors;
}

export function autoLoginPayload(form) {
  const enabled = form.mailboxType !== "custom" && Boolean(form.autoLoginEnabled);
  const codeSource =
    form.autoLoginCodeSource === "trusted_device_local"
      ? "trusted_device_local"
      : "external_url";
  const payload = {
    enabled,
    region: normalizeAutoLoginRegion(form.autoLoginRegion),
    code_source: codeSource,
    password: enabled ? String(form.autoLoginPassword || "") : "",
    code_url: enabled ? String(form.autoLoginCodeURL || "").trim() : "",
  };
  if (codeSource === "trusted_device_local") {
    payload.code_url = "";
    if (enabled) {
      const fallbackURL = String(form.autoLoginFallbackCodeURL || "").trim();
      const fallbackMethod = String(form.autoLoginFallbackMethod || "").trim();
      if (fallbackURL) {
        payload.fallback_code_url = fallbackURL;
      }
      if (["auto", "trusted_device", "sms"].includes(fallbackMethod)) {
        payload.fallback_method = fallbackMethod;
      }
    }
    if (Boolean(form.autoLoginClearFallbackCodeURL)) {
      payload.clear_fallback_code_url = true;
      delete payload.fallback_code_url;
    }
  }
  return payload;
}

export function clearAutoLoginSecrets(form) {
  form.autoLoginPassword = "";
  form.autoLoginCodeURL = "";
  if ("autoLoginFallbackCodeURL" in form) {
    form.autoLoginFallbackCodeURL = "";
  }
}

export function autoLoginStatusLabel(status) {
  const mapZh = {
    idle: "待重新登录",
    disabled: "已关闭",
    ready: "待重新登录",
    pending: "排队登录中",
    running: "自动登录中",
    authenticating: "提交登录中",
    logging_in: "提交登录中",
    waiting_code: "等待验证码",
    cooldown: "等待重试",
    retry_wait: "等待重试",
    authenticated: "登录成功",
    needs_action: "需检查配置",
    succeeded: "登录成功",
    success: "登录成功",
    failed: "登录失败",
    needs_attention: "需检查配置",
  };
  const mapEn = {
    idle: "Idle (ready to renew)",
    disabled: "Disabled",
    ready: "Ready to renew",
    pending: "Queued",
    running: "Signing in",
    authenticating: "Submitting sign-in",
    logging_in: "Submitting sign-in",
    waiting_code: "Waiting for code",
    cooldown: "Waiting to retry",
    retry_wait: "Waiting to retry",
    authenticated: "Signed in",
    needs_action: "Check settings",
    succeeded: "Signed in",
    success: "Signed in",
    failed: "Sign-in failed",
    needs_attention: "Check settings",
  };
  const zh = mapZh[status] || "请查看连接状态";
  const en = mapEn[status] || "Check connection status";
  return tt(zh, en);
}
