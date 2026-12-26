import { computed } from "vue";
import { tt } from "../../i18n/index.js";
import { autoLoginValidation } from "../../utils/autoLogin.js";
import {
  DEFAULT_IMAP_HOST,
  DEFAULT_IMAP_PORT,
  mailboxReceiveRule,
  normalizeIMAPEndpoint,
  validateIMAPHost as validateIMAPHostValue,
  validateIMAPPort as validateIMAPPortValue,
} from "../../utils/imap.js";

export function runeLength(value) {
  return Array.from(String(value || "")).length;
}

export function normalizeSuffix(value) {
  return String(value || "").trim().replace(/^@+/, "").toLowerCase();
}

export function createInitialAccountFormState(initialRole = "primary") {
  return {
    name: "",
    email: "",
    mailboxType: "icloud",
    accountRole: initialRole,
    receiveMode: "apple_native",
    emailSuffix: "",
    imapHost: DEFAULT_IMAP_HOST,
    imapPort: DEFAULT_IMAP_PORT,
    imapUsername: "",
    imapPassword: "",
    proxyEnabled: false,
    proxyEndpoint: "",
    proxyUpstream: "",
    clearProxyUpstream: false,
    enabled: true,
    autoLoginEnabled: false,
    autoLoginRegion: "global",
    autoLoginCodeSource: "trusted_device_local",
    autoLoginPassword: "",
    autoLoginCodeURL: "",
    autoLoginFallbackCodeURL: "",
    autoLoginFallbackMethod: "auto",
    autoLoginClearFallbackCodeURL: false,
  };
}

export function applyLoadedAccountToForm(account, form, proxy) {
  const imapEndpoint = normalizeIMAPEndpoint(account.imapHost, account.imapPort);
  Object.assign(form, {
    name: account.name,
    email: account.mailboxType === "custom" ? "" : account.email,
    mailboxType: account.mailboxType || "icloud",
    accountRole: account.accountRole || "primary",
    receiveMode: account.mailboxType === "custom" ? "imap" : account.receiveMode || "apple_native",
    emailSuffix: account.emailSuffix || "",
    imapHost: imapEndpoint.host,
    imapPort: imapEndpoint.port,
    imapUsername: account.imapUsername,
    imapPassword: "",
    enabled: account.enabled,
    proxyEnabled: account.proxy.enabled,
    proxyEndpoint: "",
    proxyUpstream: "",
    clearProxyUpstream: false,
  });
  Object.assign(proxy, {
    configured: account.proxy.configured,
    upstreamConfigured: account.proxy.upstreamConfigured,
  });
}

export function useAccountFormDerived(form, isEdit, aliasCount) {
  const isCustomMailbox = computed(() => form.mailboxType === "custom");
  const needsIMAPCredentials = computed(
    () => isCustomMailbox.value || form.receiveMode === "imap",
  );
  const receiveModeLabel = computed(() => {
    if (isCustomMailbox.value) return tt("自定义 IMAP 收件", "Custom IMAP");
    return (
      {
        apple_native: tt("Apple 原生设备收件", "Apple Native Device"),
        none: tt("仅设备模式（免 IMAP）", "Device-Only (No IMAP)"),
        imap: tt("IMAP 收件", "IMAP Mail"),
        webmail: tt("iCloud 网页收件", "iCloud Web Mail"),
      }[form.receiveMode] || form.receiveMode
    );
  });
  const emailLocked = computed(() => isEdit.value && aliasCount.value > 0);
  const receiveRule = computed(() => mailboxReceiveRule(form));
  const usesGenericIMAPPassword = computed(
    () => isCustomMailbox.value || receiveRule.value === "icloud-forwarded",
  );
  const appPasswordShapeUnusual = computed(
    () =>
      !usesGenericIMAPPassword.value &&
      Boolean(form.imapPassword.trim()) &&
      !/^(?:[a-z]{16}|[a-z]{4}(?:-[a-z]{4}){3})$/i.test(form.imapPassword.trim()),
  );
  const receiveRuleLabel = computed(() => {
    if (!isCustomMailbox.value && form.receiveMode === "apple_native") {
      return tt("Apple 原生直连（自动续期）", "Apple Native Direct (Auto-renew)");
    }
    if (!isCustomMailbox.value && form.receiveMode === "none") {
      return tt("仅设备模式（免专用密码）", "Device-Only (No App Password)");
    }
    if (!isCustomMailbox.value && form.receiveMode === "webmail") {
      return tt("iCloud 网页按需收件", "iCloud Web On-Demand");
    }
    switch (receiveRule.value) {
      case "custom":
        return tt("自定义域名邮箱", "Custom Domain Mailbox");
      case "icloud-forwarded":
        return tt("iCloud 隐私邮箱 + 转发第三方 IMAP", "iCloud Alias + Forwarded IMAP");
      default:
        return tt("iCloud 隐私邮箱 + iCloud IMAP", "iCloud Alias + iCloud IMAP");
    }
  });
  const receiveRuleHelp = computed(() => {
    if (!isCustomMailbox.value && form.receiveMode === "apple_native") {
      return tt(
        "使用本机虚拟设备直连收件并自动续期，无需 App 专用密码。",
        "Connects via local virtual device with auto-renewal. No app-specific password needed.",
      );
    }
    if (!isCustomMailbox.value && form.receiveMode === "none") {
      return tt(
        "仅保持虚拟 Mac 在线，如需收件可在详情页绑定收件器。",
        "Keeps virtual Mac online only. Bind a mail receiver later if needed.",
      );
    }
    if (!isCustomMailbox.value && form.receiveMode === "webmail") {
      return tt(
        "取信时按需通过网页会话读取，无需 App 专用密码。",
        "Reads mail on demand via web session. No app-specific password needed.",
      );
    }
    switch (receiveRule.value) {
      case "custom":
        return tt(
          "按收件人标头匹配自定义域名邮箱。",
          "Matches custom domain addresses by recipient header.",
        );
      case "icloud-forwarded":
        return tt(
          "结合 X-ICLOUD-HME 和转发标头匹配地址。",
          "Matches addresses using X-ICLOUD-HME and forwarding headers.",
        );
      default:
        return tt(
          "按 iCloud IMAP 投递标头匹配隐私邮箱。",
          "Matches aliases using iCloud IMAP recipient headers.",
        );
    }
  });

  return {
    isCustomMailbox,
    needsIMAPCredentials,
    receiveModeLabel,
    emailLocked,
    receiveRule,
    usesGenericIMAPPassword,
    appPasswordShapeUnusual,
    receiveRuleLabel,
    receiveRuleHelp,
  };
}

export function createAccountFormRules({
  form,
  isEdit,
  isCustomMailbox,
  needsIMAPCredentials,
  usesGenericIMAPPassword,
  proxy,
  savedAutoLogin,
}) {
  function validateEmail(_, value, callback) {
    const normalized = String(value || "").trim();
    if (!normalized) {
      if (isCustomMailbox.value) {
        callback();
        return;
      }
      callback(new Error(tt("请填写 iCloud 主号邮箱", "Enter iCloud email")));
      return;
    }
    if (!/^[^\s@]+@[^\s@]+\.[^\s@]+$/.test(normalized)) {
      callback(new Error(tt("邮箱格式不正确", "Invalid email format")));
      return;
    }
    callback();
  }

  function validateMailboxType(_, value, callback) {
    if (!["icloud", "custom"].includes(String(value || "").trim())) {
      callback(new Error(tt("请选择邮箱类型", "Select mailbox type")));
      return;
    }
    callback();
  }

  function validateEmailSuffix(_, value, callback) {
    if (!isCustomMailbox.value) {
      callback();
      return;
    }
    const normalized = normalizeSuffix(value);
    if (!normalized) {
      callback(new Error(tt("请填写邮箱后缀", "Enter email domain suffix")));
      return;
    }
    if (
      normalized.length > 241 ||
      !/^(?=.{1,241}$)[a-z0-9](?:[a-z0-9-]{0,61}[a-z0-9])?(?:\.[a-z0-9](?:[a-z0-9-]{0,61}[a-z0-9])?)*$/.test(
        normalized,
      )
    ) {
      callback(new Error(tt("后缀格式不正确", "Invalid domain suffix")));
      return;
    }
    callback();
  }

  function validateName(_, value, callback) {
    if (runeLength(value) > 80) {
      callback(new Error(tt("备注最多 80 个字符", "Note must be 80 characters or fewer")));
      return;
    }
    callback();
  }

  function validatePassword(_, value, callback) {
    if (!needsIMAPCredentials.value) {
      callback();
      return;
    }
    const password = String(value ?? "");
    const passwordMissing = usesGenericIMAPPassword.value
      ? password.length === 0
      : !password.trim();
    if (!isEdit.value && passwordMissing) {
      callback(
        new Error(
          usesGenericIMAPPassword.value
            ? tt("请填写 IMAP 密码", "Enter IMAP password")
            : tt("请填写 App 专用密码", "Enter app-specific password"),
        ),
      );
      return;
    }
    callback();
  }

  function validateIMAPUsername(_, value, callback) {
    if (!needsIMAPCredentials.value) {
      callback();
      return;
    }
    if (!String(value || "").trim()) {
      callback(new Error(tt("请填写 IMAP 用户名", "Enter IMAP username")));
      return;
    }
    callback();
  }

  function validateIMAPHost(_, value, callback) {
    if (!needsIMAPCredentials.value) {
      callback();
      return;
    }
    const message = validateIMAPHostValue(value);
    if (message) {
      const localized = message === "请填写 IMAP 主机"
        ? tt("请填写 IMAP 主机", "Enter IMAP host")
        : message === "IMAP 主机格式不正确"
          ? tt("IMAP 主机格式不正确", "Invalid IMAP host")
          : message;
      callback(new Error(localized));
      return;
    }
    callback();
  }

  function validateIMAPPort(_, value, callback) {
    if (!needsIMAPCredentials.value) {
      callback();
      return;
    }
    const message = validateIMAPPortValue(value);
    if (message) {
      const portMatch = /^IMAP 端口应为 (\d+)-(\d+) 的整数$/.exec(message);
      const localized = portMatch
        ? tt("IMAP 端口须为 {min}-{max} 的整数", "IMAP port must be {min}-{max}", {
          min: portMatch[1],
          max: portMatch[2],
        })
        : message;
      callback(new Error(localized));
      return;
    }
    callback();
  }

  function validateProxyEndpoint(_, value, callback) {
    const endpoint = String(value || "").trim();
    if (!form.proxyEnabled) return callback();
    if (!endpoint && (!isEdit.value || !proxy.configured)) {
      return callback(new Error(tt("请填写代理地址", "Enter proxy address")));
    }
    if (form.clearProxyUpstream && form.proxyUpstream.trim()) {
      return callback(
        new Error(
          tt("清除前置代理时请留空该地址", "Leave upstream proxy empty when clearing"),
        ),
      );
    }
    callback();
  }

  function validateAutoLoginField(field) {
    return (_, _value, callback) => {
      const message = autoLoginValidation(form, savedAutoLogin)[field];
      callback(message ? new Error(message) : undefined);
    };
  }

  return {
    name: [{ validator: validateName, trigger: "blur" }],
    mailboxType: [{ validator: validateMailboxType, trigger: "change" }],
    email: [{ validator: validateEmail, trigger: ["blur", "change"] }],
    emailSuffix: [{ validator: validateEmailSuffix, trigger: ["blur", "change"] }],
    imapHost: [{ validator: validateIMAPHost, trigger: ["blur", "change"] }],
    imapPort: [{ validator: validateIMAPPort, trigger: ["blur", "change"] }],
    imapUsername: [{ validator: validateIMAPUsername, trigger: "blur" }],
    imapPassword: [{ validator: validatePassword, trigger: "blur" }],
    proxyEndpoint: [{ validator: validateProxyEndpoint, trigger: ["blur", "change"] }],
    autoLoginRegion: [{ validator: validateAutoLoginField("autoLoginRegion"), trigger: "change" }],
    autoLoginPassword: [{ validator: validateAutoLoginField("autoLoginPassword"), trigger: "blur" }],
    autoLoginCodeURL: [{ validator: validateAutoLoginField("autoLoginCodeURL"), trigger: "blur" }],
    autoLoginFallbackCodeURL: [
      { validator: validateAutoLoginField("autoLoginFallbackCodeURL"), trigger: "blur" },
    ],
  };
}
