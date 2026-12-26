import { isEnglish, tt } from "../i18n/index.js";
import { localizePair } from "./coerce.js";

const MAX_REALISTIC_IOS_MAJOR = 26;

const UNSAFE_DEVICE_CHARS_RE =
  /[\u0000-\u001F\u007F-\u009F\u00AD\u200B-\u200F\u202A-\u202E\u2060-\u206F\uFEFF\uFFFD]+/g;
const SPECIAL_SPACE_RE = /[\u00A0\u2000-\u200A\u202F\u205F\u3000]+/g;

const KNOWN_WINDOWS_CLIENT_SUBTYPES = [
  [/icloud\s+for\s+windows/i, "iCloud for Windows"],
  [/apple\s+devices/i, "Apple Devices"],
  [/apple\s+music/i, "Apple Music"],
  [/apple\s+tv/i, "Apple TV"],
  [/\bicloud\b/i, "iCloud"],
  [/\bitunes\b/i, "iTunes"],
  [/\boutlook\b/i, "Outlook"],
  [/\bedge\b/i, "Edge"],
  [/\bchrome\b/i, "Chrome"],
  [/\bfirefox\b/i, "Firefox"],
  [/\bsafari\b/i, "Safari"],
  [/\bwebdav\b/i, "WebDAV"],
  [/\bweb\b/i, "Web"],
];

const PLACEHOLDER_DEVICE_OWNERS_RE =
  /^(?:无|无无|空|未知|未命名|null|undefined|none|n\/a|na|unknown|-+|_+|\?+)$/i;

const APPLE_DEVICE_FAMILY_RE =
  /^(iPhone|iPad|iPod|Mac(?:Book(?:\s+(?:Air|Pro))?|\s+(?:mini|Studio|Pro))?|iMac(?:\s+Pro)?|Apple\s*Watch|Watch|AirPods(?:\s+(?:Pro|Max))?|HomePod(?:\s+mini)?|Apple\s*TV|Vision\s*Pro|Windows(?:\s+PC|\s+10\/11.*)?|PC)(?:\b|\s|$)/i;

function stripUnsafeDeviceChars(raw) {
  return String(raw ?? "")
    .replace(UNSAFE_DEVICE_CHARS_RE, "")
    .replace(SPECIAL_SPACE_RE, " ")
    .replace(/\s+/g, " ")
    .trim();
}

function extractWindowsDescriptorExtras(cleanText) {
  let working = cleanText;
  let suffix = "";

  const trailingParenTag = working.match(/\(\s*(#[A-Za-z0-9]{3,12})\s*\)\s*$/);
  if (trailingParenTag) {
    suffix = trailingParenTag[1].toUpperCase();
    working = working.slice(0, trailingParenTag.index).trim();
  }

  const segments = working.split(/\s*(?:[·•|]|\s+-\s+)\s*/).map((s) => s.trim()).filter(Boolean);
  if (!suffix && segments.length > 1) {
    const last = segments[segments.length - 1];
    if (
      /^(?:#[A-Za-z0-9]{3,12}|(?:会话|Session|标识|ID|尾号|SN\s*···?)\s*#?[A-Za-z0-9]{3,12}|[0-9A-Fa-f]{4,8})$/i.test(last) &&
      !/^(?:6\.[0-9]|10\.0)$/i.test(last)
    ) {
      suffix = last.startsWith("#") ? last.toUpperCase() : last;
      segments.pop();
    }
  }
  if (!suffix) {
    const inlineHash = working.match(/\s+(#[A-Za-z0-9]{3,12})$/);
    if (inlineHash) {
      suffix = inlineHash[1].toUpperCase();
      working = working.slice(0, inlineHash.index).trim();
    }
  }

  const remaining = segments.join(" ; ");
  let subtype = "";
  for (const [pattern, canonical] of KNOWN_WINDOWS_CLIENT_SUBTYPES) {
    if (pattern.test(remaining)) {
      subtype = canonical;
      break;
    }
  }

  if (!subtype) {
    const semiParts = remaining.split(/\s*;\s*/).map((s) => s.trim()).filter(Boolean);
    if (semiParts.length > 1) {
      for (const part of semiParts) {
        if (
          /\b(?:windows|nt\s*\d|client)\b/i.test(part) ||
          /\d+\.\d+\s*\(\s*\d+\s*,\s*\d+\s*\)/.test(part) ||
          /^(?:pc|apple(?:\s+inc\.?)?|客户端)$/i.test(part)
        ) {
          continue;
        }
        if (part.length >= 2 && part.length <= 28 && /[A-Za-z\u4e00-\u9fff]/.test(part)) {
          subtype = part;
          break;
        }
      }
    }
  }

  return { subtype, suffix };
}

export function normalizeWindowsClientLabel(rawText) {
  const clean = stripUnsafeDeviceChars(rawText);
  if (!clean) return "";

  const isModernNt =
    /(?:^|[\s;(])(?:windows\s*;?\s*)?(?:6\.[23]|10\.0)\s*\(\s*\d+\s*,\s*\d+\s*\)/i.test(clean) ||
    /(?:^|[\s;(])NT\s*(?:6\.[23]|10\.0)\+?(?=$|[\s;),·•|/-])/i.test(clean) ||
    /^windows\s*10\/11\s*(?:client|pc|客户端)(?=$|\s*[·•(|/-]|\s+#[A-Za-z0-9])/i.test(clean) ||
    /^windows\s*pc(?=$|\s*[·•(|/-]|\s+#[A-Za-z0-9])/i.test(clean);

  let legacyNtVer = "";
  if (!isModernNt) {
    const tupleMatch = clean.match(/(?:^|[\s;(])(?:windows\s*;?\s*)?(\d+\.\d+)\s*\(\s*\d+\s*,\s*\d+\s*\)/i);
    if (tupleMatch && (/windows/i.test(clean) || /^(?:5\.\d|6\.[01])$/.test(tupleMatch[1]))) {
      legacyNtVer = tupleMatch[1];
    } else {
      const ntMatch = clean.match(/(?:^|[\s;(])NT\s*(\d+\.\d+)\+?(?=$|[\s;),·•|/-])/i);
      if (ntMatch) legacyNtVer = ntMatch[1];
    }
  }

  if (!isModernNt && !legacyNtVer) return "";

  const baseLabel = isModernNt
    ? tt("Windows 10/11 客户端", "Windows 10/11 PC")
    : tt(`Windows 客户端 (NT ${legacyNtVer})`, `Windows PC (NT ${legacyNtVer})`);

  const { subtype, suffix } = extractWindowsDescriptorExtras(clean);
  const parts = [baseLabel];
  if (subtype && !baseLabel.toLowerCase().includes(subtype.toLowerCase())) parts.push(subtype);
  if (suffix) parts.push(suffix);
  return parts.join(" · ");
}

function dedupeAbnormalOwnerNickname(rawOwner) {
  let s = stripUnsafeDeviceChars(rawOwner);
  if (!s) return "";
  s = s.replace(/(.)\1{2,}/gu, "$1");
  const chars = Array.from(s);
  if (chars.length <= 2) return s;

  if (chars.length % 2 === 0) {
    const half = chars.length / 2;
    const left = chars.slice(0, half).join("");
    if (left === chars.slice(half).join("")) return left;
  }

  for (let k = Math.floor(chars.length / 2); k >= 2; k -= 1) {
    const prefix = chars.slice(0, k).join("");
    const afterPrefix = chars.slice(k).join("");
    if (afterPrefix.startsWith(prefix)) {
      s = afterPrefix;
      break;
    }
    const suffix = chars.slice(chars.length - k).join("");
    const beforeSuffix = chars.slice(0, chars.length - k).join("");
    if (beforeSuffix.endsWith(suffix)) {
      s = beforeSuffix;
      break;
    }
  }

  return /^[\u4e00-\u9fff]{3,}$/u.test(s) ? s.replace(/([\u4e00-\u9fff])\1+/gu, "$1") : s;
}

export function sanitizeTrustedDeviceName(rawName, fallback = "") {
  let text = stripUnsafeDeviceChars(rawName) || stripUnsafeDeviceChars(fallback);
  if (!text) return "";

  const winLabel = normalizeWindowsClientLabel(text);
  if (winLabel) return winLabel;

  text = text
    .replace(/Windows\s*PC\s*\(\s*NT\s*(?:6\.[23]|10\.0)\+?\s*\)/gi, () => tt("Windows 10/11 客户端", "Windows 10/11 PC"))
    .replace(/(?:PC\s*;\s*)?Windows\s*;?\s*(?:6\.[23]|10\.0)\s*\(\s*\d+\s*,\s*\d+\s*\)/gi, () => tt("Windows 10/11 客户端", "Windows 10/11 PC"))
    .replace(/的{2,}(?=\s*[A-Za-z0-9\u4e00-\u9fff])/g, "的");

  const zhPossessive = text.match(/^(.+?)的\s*(.+)$/);
  if (zhPossessive && APPLE_DEVICE_FAMILY_RE.test(zhPossessive[2].trim())) {
    const rawOwner = zhPossessive[1].trim();
    const normalizedDevice = normalizeWindowsClientLabel(zhPossessive[2].trim()) || zhPossessive[2].trim();
    if (PLACEHOLDER_DEVICE_OWNERS_RE.test(rawOwner)) return normalizedDevice;
    const cleanedOwner = dedupeAbnormalOwnerNickname(rawOwner);
    if (!cleanedOwner || PLACEHOLDER_DEVICE_OWNERS_RE.test(cleanedOwner)) return normalizedDevice;
    if (isEnglish.value) return `${cleanedOwner}${/s$/i.test(cleanedOwner) ? "'" : "'s"} ${normalizedDevice}`;
    return `${cleanedOwner}的${/^[A-Za-z0-9]/.test(normalizedDevice) ? " " : ""}${normalizedDevice}`;
  }

  const enPossessive = text.match(/^(.+?)\s*(['’])s\s+(.+)$/i);
  if (enPossessive && APPLE_DEVICE_FAMILY_RE.test(enPossessive[3].trim())) {
    const rawOwner = enPossessive[1].trim();
    const normalizedDevice = normalizeWindowsClientLabel(enPossessive[3].trim()) || enPossessive[3].trim();
    if (PLACEHOLDER_DEVICE_OWNERS_RE.test(rawOwner)) return normalizedDevice;
    const cleanedOwner = dedupeAbnormalOwnerNickname(rawOwner);
    if (!cleanedOwner || PLACEHOLDER_DEVICE_OWNERS_RE.test(cleanedOwner)) return normalizedDevice;
    return `${cleanedOwner}${enPossessive[2]}s ${normalizedDevice}`;
  }

  return text.replace(/([\u4e00-\u9fff])\1{2,}/gu, "$1");
}

export function normalizeAppleOsDisplay(rawOs, osDisplay = "", { isWindows = false } = {}) {
  const preferred = stripUnsafeDeviceChars(osDisplay);
  const fallbackOs = stripUnsafeDeviceChars(rawOs);
  const ver = preferred || fallbackOs;
  if (!ver) return "";

  const winPreferred = preferred ? normalizeWindowsClientLabel(preferred) : "";
  const winFallback = fallbackOs ? normalizeWindowsClientLabel(fallbackOs) : "";
  if (winPreferred || winFallback) {
    return winFallback.length > winPreferred.length ? winFallback : winPreferred || winFallback;
  }

  if (/\b(?:reported|上报|协议标识)\b/i.test(ver)) {
    const repMatch = ver.match(/^(iOS|iPadOS)\s*(\d+)\s*\((?:Reported|上报|协议标识)\s*([^)]+)\)$/i);
    if (repMatch) {
      return tt(
        `${repMatch[1]} ${repMatch[2]} (上报 ${repMatch[3].trim()})`,
        `${repMatch[1]} ${repMatch[2]} (Reported ${repMatch[3].trim()})`,
      );
    }
    return ver;
  }
  const iosPrefixed = ver.match(/^(iOS|iPadOS)\s*(\d+)(?:\.(\d+(?:\.\d+)*))?$/i);
  if (iosPrefixed) {
    const family = /^ipad/i.test(iosPrefixed[1]) ? "iPadOS" : "iOS";
    const major = Number(iosPrefixed[2]);
    const fullVer = iosPrefixed[3] ? `${iosPrefixed[2]}.${iosPrefixed[3]}` : iosPrefixed[2];
    if (Number.isFinite(major) && major > MAX_REALISTIC_IOS_MAJOR) {
      return tt(
        `${family} ${MAX_REALISTIC_IOS_MAJOR} (上报 ${fullVer})`,
        `${family} ${MAX_REALISTIC_IOS_MAJOR} (Reported ${fullVer})`,
      );
    }
    return `${family} ${fullVer}`;
  }
  if (!isWindows) {
    const bareVer = ver.match(/^(\d+)\.(\d+(?:\.\d+)*)$/);
    if (bareVer) {
      const major = Number(bareVer[1]);
      if (Number.isFinite(major) && major > MAX_REALISTIC_IOS_MAJOR && major < 40) {
        return tt(
          `iOS ${MAX_REALISTIC_IOS_MAJOR} (上报 ${ver})`,
          `iOS ${MAX_REALISTIC_IOS_MAJOR} (Reported ${ver})`,
        );
      }
    }
  }
  return isWindows && /^\d/.test(ver) ? `Windows ${ver}` : ver;
}

const EXACT_DOCTOR_CODE_PAIRS = Object.freeze({
  // L4 虚拟设备与 APS 姿态码
  ONBOARDING_INCOMPLETE: ["首次设备接入尚未完成", "Initial device setup not complete"],
  ACCOUNT_UNAVAILABLE: ["账号当前不可用", "Account currently unavailable"],
  DEVICE_CIPHER_UNAVAILABLE: ["设备主密钥未就绪", "Device master key not ready"],
  DEVICE_IDENTITY_INVALID: ["虚拟设备身份档案无效", "Virtual device profile is invalid"],
  DEVICE_BUNDLE_INVALID: ["虚拟设备身份密文包损坏或密钥不匹配", "Virtual device bundle is corrupted or key mismatched"],
  SIDECAR_NOT_CONFIGURED: ["虚拟设备执行节点未配置", "Device worker node not configured"],
  DEVICE_SIDECAR_NOT_CONFIGURED: ["虚拟设备执行节点未配置", "Device worker node not configured"],
  DEVICE_SIDECAR_FAILED: ["虚拟设备执行节点调用失败", "Device worker node call failed"],
  DEVICE_SIDECAR_PROXY_CONTEXT_UNSUPPORTED: ["执行节点不支持当前代理上下文", "Worker node does not support this proxy context"],
  DEVICE_SIDECAR_NODE_UNKNOWN: ["未找到绑定的虚拟设备执行节点", "Bound device worker node not found"],
  DEVICE_SIDECAR_AFFINITY_CAPACITY: ["虚拟设备亲和节点容量已满", "Device worker node capacity is full"],
  APS_NOT_CONFIGURED: ["Apple 推送通道未配置", "Apple push channel not configured"],
  APS_NOT_REGISTERED: ["Apple 推送通道尚未完成登记", "Apple push channel not registered"],
  APS_CERTIFICATE_EXPIRED: ["Apple 推送证书已过期", "Apple push certificate expired"],
  APS_CERT_EXPIRED: ["Apple 推送证书已过期", "Apple push certificate expired"],
  APS_CREDENTIAL_EXPIRED: ["Apple 推送凭据已过期", "Apple push credentials expired"],
  APS_CREDENTIAL_INVALID: ["Apple 推送凭据已失效", "Apple push credentials invalid"],
  APS_INVALID_CREDENTIAL: ["Apple 推送凭据已失效", "Apple push credentials invalid"],
  APS_CREDENTIAL_REQUIRED: ["缺少 Apple 推送凭据", "Apple push credentials missing"],
  APS_CERTIFICATE_RECOVERY_REQUIRED: ["Apple 推送证书需重新签发恢复", "Apple push certificate needs reissue"],
  APPLE_APS_CERT_RECOVERY_REQUIRED: ["Apple 推送证书需重新签发恢复", "Apple push certificate needs reissue"],
  CERT_RECOVERY_REQUIRED: ["设备推送证书需重新签发恢复", "Device push certificate needs reissue"],
  APS_DISABLED: ["Apple 推送通道已停用", "Apple push channel disabled"],
  APS_CONNECTION_FAILED: ["Apple 推送长连接建立失败", "Failed to connect Apple push channel"],
  APS_PUSH_TOKEN_CHANGED: ["Apple 推送令牌发生变更，需重连同步", "Apple push token changed; reconnect needed"],
  APS_HEARTBEAT_REQUIRED: ["Apple 推送心跳待续期", "Apple push heartbeat renewal needed"],
  APS_EVENT_UNAVAILABLE: ["暂无可用推送验证码事件", "No push verification code event available"],
  APS_APPROVAL_PERSIST_FAILED: ["二验审批回执持久化失败", "Failed to save 2FA approval receipt"],
  DEVICE_PROFILE_REQUIRED: ["缺少虚拟设备档案", "Virtual device profile missing"],
  DEVICE_SNAPSHOT_REQUIRED: ["缺少虚拟设备快照", "Virtual device snapshot missing"],
  DEVICE_REGISTRATION_FAILED: ["虚拟设备注册失败", "Virtual device registration failed"],
  DEVICE_IDENTITY_REFRESH_REQUIRED: ["虚拟设备身份需刷新", "Virtual device identity needs refresh"],
  DEVICE_PERMISSION_DENIED: ["设备操作权限被上游拒绝", "Device permission denied by Apple"],
  DEVICE_STATE_CHANGED: ["设备状态已变更，请刷新重试", "Device state changed; refresh and retry"],
  DEVICE_REPLACE_CONFIRM_REQUIRED: ["替换受信任设备需二次确认", "Confirm before replacing trusted device"],
  INVALID_DEVICE_PRESET: ["设备机型预设参数无效", "Invalid device preset"],
  LOCAL_DEVICE_CODE_UNAVAILABLE: ["本机受信设备验证码暂不可用", "Local trusted device code unavailable"],
  CIRCLE_PROTOCOL_ERROR: ["iCloud 设备信任圈协商失败", "iCloud trust circle handshake failed"],
  CIRCLE_STEP_FAILED: ["iCloud 设备信任圈步骤未完成", "iCloud trust circle step incomplete"],
  ANISETTE_DEVICE_UNPROVISIONED: ["设备认证辅助参数尚未预置", "Device helper data not provisioned"],
  ANISETTE_NOT_CONFIGURED: ["设备认证辅助服务未配置", "Device helper service not configured"],
  ANISETTE_UNAVAILABLE: ["设备认证辅助服务暂不可用", "Device helper service unavailable"],
  ANISETTE_UPSTREAM_ERROR: ["设备认证辅助服务响应异常", "Device helper service returned an error"],

  // L2/L3/L5 原生 GSA、认证挑战与业务通道状态码
  NATIVE_AUTH_REQUIRED: ["需建立 Apple 原生会话", "Apple device sign-in required"],
  NATIVE_AUTH_ACTION_REQUIRED: ["Apple 原生认证需人工验证介入", "Apple device sign-in needs manual verification"],
  NATIVE_AUTH_UNAVAILABLE: ["Apple 原生认证服务暂不可用", "Apple device sign-in service unavailable"],
  NATIVE_AUTH_BUSY: ["Apple 原生认证正在执行中", "Apple device sign-in in progress"],
  NATIVE_SESSION_EXPIRED: ["Apple 原生会话已过期", "Apple device session expired"],
  NATIVE_REVOKED: ["Apple 原生设备凭据已被吊销", "Apple device credentials revoked"],
  NATIVE_DELEGATE_REJECTED: ["Apple 原生子服务委派令牌被拒绝", "Apple service delegate token rejected"],
  DELEGATE_MOBILEME_STATUS_1: [
    "Apple 拒绝签发 iCloud 令牌（mobileme status=1，多为未真机激活 iCloud、国区/外区选错或条款待手动确认）",
    "Apple rejected iCloud token (mobileme status=1: unactivated iCloud, wrong partition, or pending terms)",
  ],
  DELEGATE_MOBILEME_REFUSED: [
    "Apple 拒绝了 MobileMe / iCloud 委派登录（请确认已激活 iCloud 且分区正确）",
    "Apple refused MobileMe / iCloud delegate sign-in (check activation and partition)",
  ],
  DELEGATE_HTTP_409_NOT_ACTIVATED: [
    "该账号尚未在苹果真机激活 iCloud 服务（NOT_ACTIVATED）",
    "Apple account has not activated iCloud on a real Apple device (NOT_ACTIVATED)",
  ],
  DELEGATE_ERR_NOT_ACTIVATED: [
    "该账号尚未激活 iCloud 托管服务（NOT_ACTIVATED）",
    "Apple account iCloud service is not activated (NOT_ACTIVATED)",
  ],
  DELEGATE_HTTP_409_NOT_ICLOUD_ACCOUNT: [
    "该 Apple ID 不是已激活的 iCloud 账号（NOT_ICLOUD_ACCOUNT）",
    "This Apple ID is not an activated iCloud account (NOT_ICLOUD_ACCOUNT)",
  ],
  DELEGATE_ERR_NOT_ICLOUD_ACCOUNT: [
    "该 Apple ID 不是已激活的 iCloud 账号（NOT_ICLOUD_ACCOUNT）",
    "This Apple ID is not an activated iCloud account (NOT_ICLOUD_ACCOUNT)",
  ],
  DELEGATE_HTTP_409_STATUS_3001: [
    "该账号 iCloud 尚未激活或条款未通过（status=3001）",
    "iCloud account not activated or pending terms (status=3001)",
  ],
  DELEGATE_STATUS_3001: [
    "该账号 iCloud 尚未激活或条款未通过（status=3001）",
    "iCloud account not activated or pending terms (status=3001)",
  ],
  DELEGATE_HTTP_409_ICLOUD_UNSUPPORTED_DEVICE: [
    "Apple 拒绝当前设备硬件资格或激活配额已满（ICLOUD_UNSUPPORTED_DEVICE）",
    "Apple rejected device eligibility or free iCloud activation quota (ICLOUD_UNSUPPORTED_DEVICE)",
  ],
  DELEGATE_ERR_ICLOUD_UNSUPPORTED_DEVICE: [
    "Apple 拒绝当前设备硬件资格或激活配额已满（ICLOUD_UNSUPPORTED_DEVICE）",
    "Apple rejected device eligibility or free iCloud activation quota (ICLOUD_UNSUPPORTED_DEVICE)",
  ],
  DELEGATE_HTTP_400_REASON_3005: [
    "Apple 返回设备硬件身份校验未通过（3005 / invalid_mac_identity）",
    "Apple rejected Mac hardware attestation (3005 / invalid_mac_identity)",
  ],
  DELEGATE_STATUS_3005: [
    "Apple 返回设备硬件身份校验未通过（3005 / invalid_mac_identity）",
    "Apple rejected Mac hardware attestation (3005 / invalid_mac_identity)",
  ],
  DELEGATE_ERR_NAC_REFRESH_FAILED: [
    "条款确认后重新签发 NAC 硬件证明失败",
    "Failed to re-sign NAC hardware attestation after terms acceptance",
  ],
  NATIVE_ACCOUNT_UNAVAILABLE: ["账号未就绪，无法发起原生操作", "Account not ready for device actions"],
  NATIVE_MAIL_LOGIN_REQUIRED: ["原生邮件通道需重新登录", "Native mail channel needs sign-in"],
  INVALID_CREDENTIALS: ["账号密码或认证令牌未通过核验", "Invalid password or sign-in token"],
  APPLE_CREDENTIALS_INVALID: ["Apple 账号密码或认证凭据无效", "Invalid Apple ID password or credentials"],
  AUTH_INVALID: ["认证凭据已失效", "Authentication credentials expired"],
  CREDENTIALS_MISSING: ["缺少已保存的登录密码", "Saved password missing"],
  SAVED_PASSWORD_UNAVAILABLE: ["缺少已保存的登录密码", "Saved password missing"],
  CREDENTIALS_CHANGED: ["账号凭据已变更，需重新验证", "Account credentials changed; re-verify required"],
  APPLE_ACCOUNT_LOCKED: ["Apple 账号已被安全锁定", "Apple account security locked"],
  ACCOUNT_LOCKED: ["账号触发安全锁定保护", "Account security locked"],
  APPLE_SIGNIN_RESTRICTED: [
    "Apple 登录临时受限（非账号锁定，至少冷却 2 小时，具体以实际重试时间为准；启用自动登录时到期自动重试）",
    "Apple sign-in temporarily restricted (cool down for at least 2 hours; follow the actual retry time; auto-retries when auto-login is enabled)",
  ],
  SIGNIN_RESTRICTED: [
    "登录请求临时受限（至少冷却 2 小时，具体以实际重试时间为准）",
    "Sign-in temporarily restricted (cool down for at least 2 hours; follow the actual retry time)",
  ],
  AUTH_REQUIRED: ["需重新登录 Apple 账号", "Apple sign-in required"],
  APPLE_LOGIN_REQUIRED: ["需重新登录 Apple 账号", "Apple sign-in required"],
  APPLE_ACCOUNT_LOGIN_REQUIRED: ["需重新登录 Apple 账号", "Apple sign-in required"],
  TWO_FACTOR_REQUIRED: ["需要完成二次安全验证", "Two-factor verification required"],
  STORE_TWO_FACTOR_REQUIRED: ["商店通道需完成双重认证", "App Store two-factor verification required"],
  INVALID_VERIFICATION_CODE: ["双重认证验证码无效或已失效", "Verification code is invalid or expired"],
  APPLE_VERIFICATION_INVALID: ["双重认证验证码无效或已失效", "Verification code is invalid or expired"],
  APPLE_VERIFICATION_METHOD_REQUIRED: ["需选择可用的二次验证方式", "Select an available verification method"],
  APPLE_VERIFICATION_METHOD_UNAVAILABLE: ["当前二次验证方式不可用", "Verification method unavailable"],
  APPLE_PHONE_SELECTION_REQUIRED: ["需选择受信任手机号接收验证码", "Select a trusted phone number for the code"],
  APPLE_CHALLENGE_EXPIRED: ["二次验证挑战已超时过期", "Verification challenge expired"],
  APPLE_CODE_COOLDOWN: ["验证码发送冷却中，请稍后重试", "Code request cooling down; try again later"],
  APPLE_APP_TOKEN_MISSING: ["缺少 Apple 应用专用令牌", "Apple app-specific token missing"],
  APPLE_ACCOUNT_ACTION_REQUIRED: ["账号需要人工介入处理", "Manual action required for this account"],
  ACTION_REQUIRED: ["需要人工确认处理", "Manual confirmation required"],
  APPLE_ACCOUNT_REPAIR_REQUIRED: ["Apple 账号状态异常，需修复后恢复", "Apple account needs repair before resuming"],
  APPLE_ACCOUNT_TERMS_UPDATE_REQUIRED: ["需先在 Apple 侧同意最新服务条款", "Accept the latest Apple terms first"],
  APPLE_ACCOUNT_SESSION_EXPIRED: ["Apple 账号会话已过期", "Apple account session expired"],
  APPLE_SESSION_EXPIRED: ["Apple 会话已过期", "Apple session expired"],
  SESSION_EXPIRED: ["会话已过期", "Session expired"],
  LOGIN_FAILED: ["登录握手失败", "Sign-in handshake failed"],
  STORE_LOGIN_FAILED: ["App Store 登录握手失败", "App Store sign-in failed"],
  HME_CONNECTION_ACTION_REQUIRED: ["隐藏邮箱通道需认证恢复", "Hide My Email needs re-authentication"],
  HME_CONNECTION_RETRY_WAIT: ["隐藏邮箱通道退避等待重试中", "Hide My Email waiting to retry"],
  HME_CONNECTION_UNAVAILABLE: ["隐藏邮箱服务暂不可用", "Hide My Email service unavailable"],
  APPLE_HME_UNAVAILABLE: ["隐藏邮箱服务暂不可用", "Hide My Email service unavailable"],
  APPLE_HME_AUTH_FAILED: ["隐藏邮箱鉴权失败", "Hide My Email authentication failed"],
  PLUS_SESSION_REQUIRED: ["iCloud+ 通道需建立会话", "iCloud+ session required"],
  ICLOUD_STORAGE_UNAVAILABLE: ["iCloud+ 存储配额信息暂不可用", "iCloud+ storage info unavailable"],
  ICLOUD_PLANS_UNAVAILABLE: ["iCloud+ 套餐信息暂不可用", "iCloud+ plan info unavailable"],
  FAMILY_SESSION_REQUIRED: ["家庭共享通道需建立会话", "Family Sharing session required"],
  FAMILY_PRECONDITION_FAILED: ["家庭共享前置条件未满足", "Family Sharing requirement not met"],
  FAMILY_WRITE_UNCONFIRMED: ["家庭共享变更待上游确认", "Family Sharing change awaiting Apple confirmation"],
  FAMILY_UPSTREAM_REJECTED: ["家庭共享请求被 Apple 拒绝", "Family Sharing request rejected by Apple"],
  FAMILY_OPERATION_BUSY: ["家庭共享操作执行中", "Family Sharing action in progress"],
  FAMILY_TARGET_INVALID: ["家庭共享目标成员无效", "Invalid Family Sharing target member"],
  FAMILY_INVITATION_EXPIRED: ["家庭共享邀请已过期", "Family Sharing invitation expired"],
  STORE_SESSION_REQUIRED: ["App Store 会话尚未建立", "App Store session not started"],
  STORE_SESSION_EXPIRED: ["App Store 会话已过期", "App Store session expired"],
  STORE_CHALLENGE_REQUIRED: ["App Store 需完成二次验证", "App Store verification required"],
  STORE_CREDENTIALS_REQUIRED: ["App Store 需补充登录凭据", "App Store credentials required"],
  STORE_UPSTREAM_REJECTED: ["App Store 上游拒绝请求", "App Store request rejected"],
  STORE_ERROR: ["App Store 上游响应异常", "App Store returned an error"],
  ICLOUD_WEB_SESSION_REQUIRED: ["iCloud 网页热备会话未就绪", "iCloud web fallback session not ready"],
  ACCOUNT_WEB_SESSION_REQUIRED: ["Apple 账号网页热备会话未就绪", "Apple account web fallback session not ready"],
  RECEIVE_CONFIGURATION_REQUIRED: ["收件通道尚未完成配置", "Mail receive channel not configured"],
  RECEIVE_MODE_UNCONFIGURED: ["收件模式尚未配置", "Mail receive mode not configured"],
  RECEIVER_PENDING: ["收件通道连接初始化中", "Mail receiver initializing"],
  RECEIVER_FAILED: ["邮件收件同步失败", "Mail sync failed"],
  MAIL_SYNC_FAILED: ["邮件收件同步失败", "Mail sync failed"],
  SYNC_FAILED: ["邮件收件同步失败", "Mail sync failed"],
  MAIL_SYNC_UNAVAILABLE: ["邮件收件通道暂不可用", "Mail sync channel unavailable"],
  SYNC_UNAVAILABLE: ["邮件收件通道暂不可用", "Mail sync channel unavailable"],
  RECEIVER_DISABLED: ["邮件收件通道已停用", "Mail receive channel disabled"],
  RECEIVER_IN_USE: ["收件通道正由其他运行节点持有", "Mail receiver held by another node"],
  RECEIVER_OWNER_REQUIRED: ["收件通道需等待运行节点归属就绪", "Waiting for mail receiver node ownership"],
  WEB_MAIL_AUTH_REQUIRED: ["网页邮件通道需重新认证", "Webmail needs re-authentication"],
  WEB_MAIL_LOGIN_REQUIRED: ["网页邮件通道需重新登录", "Webmail needs sign-in"],
  IMAP_AUTHENTICATION_PAUSED: ["IMAP 邮件认证已暂停保护", "IMAP sign-in paused for protection"],
  APPLE_RATE_LIMITED: ["触发上游请求速率限制", "Upstream rate limit reached"],
  RATE_LIMITED: ["触发上游请求速率限制", "Upstream rate limit reached"],
  APPLE_UPSTREAM_ERROR: ["Apple 上游服务暂时异常", "Apple upstream service error"],
  APPLE_SERVICE_UNAVAILABLE: ["Apple 上游服务暂不可用", "Apple upstream service unavailable"],
  APPLE_NATIVE_UPSTREAM_REJECTED: ["Apple 原生接口拒绝了当前请求", "Apple native API rejected the request"],
  EGRESS_CIRCUIT_OPEN: ["出口代理熔断保护开启中", "Egress proxy circuit breaker open"],
  PROXY_CONNECT_FAILED: ["出口代理连接失败", "Egress proxy connection failed"],
  INVALID_PROXY_CONFIG: ["出口代理配置无效", "Invalid egress proxy configuration"],
  APPLE_RUNTIME_NOT_OWNER: ["运行节点会话归属切换中", "Runtime node ownership changing"],
  APPLE_RUNTIME_DRAINING: ["运行节点正在平滑排空", "Runtime node draining"],
  APPLE_RUNTIME_RESTORE_PENDING: ["运行节点会话恢复中", "Runtime node session restoring"],
  ACCOUNT_RUNTIME_HANDOVER_PENDING: ["账号会话节点交接中", "Account session handing over"],
  RUNTIME_HANDOVER_IN_PROGRESS: ["运行节点会话交接进行中", "Runtime node handover in progress"],
  AWAITING_HANDOVER: ["等待运行节点接管会话", "Waiting for runtime node takeover"],
  APPLE_RUNTIME_NOT_CONFIGURED: ["原生运行时环境未配置", "Native runtime not configured"],
  APPLE_RUNTIME_UNAVAILABLE: ["原生运行时环境暂不可用", "Native runtime unavailable"],
  ACCOUNT_DISABLED: ["账号当前处于停用状态", "Account is disabled"],
  VALIDATION_FAILED: ["参数校验未通过", "Validation failed"],
  INTERNAL_ERROR: ["系统内部处理异常", "Internal server error"],

  // 内部表名 / 数据源 / 能力键 / 修复步骤码
  device_generations: ["设备代次台账", "Device generations"],
  apple_native_devices: ["受信任设备快照", "Trusted device snapshot"],
  apple_aps_devices: ["Apple 推送设备台账", "Apple push device records"],
  trusted_device_matcher: ["受信设备匹配器", "Trusted device matcher"],
  audit_logs: ["安全审计记录", "Security audit logs"],
  apple_device_code: ["本机安全码记录", "Local device code log"],
  apple_aps_respond: ["推送审批回执", "Push approval receipt"],
  capability_sessions: ["业务能力会话库", "Service sessions"],
  apple_native_sessions: ["原生会话台账", "Native device sessions"],
  apple_store_sessions: ["商店独立会话台账", "App Store sessions"],
  apple_web_sessions: ["网页热备会话台账", "Web fallback sessions"],
  account_auto_login_configs: ["自动登录凭据配置", "Auto-login credential config"],
  hme_alias: ["隐藏邮箱能力", "Hide My Email"],
  gsa_native: ["原生设备会话", "Native device session"],
  mail_receiver: ["邮件收信通道", "Mail receiver"],
  icloud_plus: ["iCloud+ 存储订阅", "iCloud+ subscription"],
  family_sharing: ["家庭共享能力", "Family Sharing"],
  apple_store: ["商店订阅会话", "App Store session"],
  device_aps: ["虚拟设备与推送通道", "Virtual device & push"],
  account_web: ["账号管理网页热备", "Account web fallback"],
  icloud_web: ["iCloud 网页热备", "iCloud web fallback"],
  per_account_proxy: ["独立账号代理", "Dedicated account proxy"],
  approve_signin_not_granted: ["尚未授予登录审批能力", "Sign-in approval not granted"],
  sync_not_configured: ["邮件同步未配置", "Mail sync not configured"],
  ensure_native_session: ["校验并续期原生会话", "Check and renew device session"],
  request_hme_connection: ["建立隐藏邮箱通道", "Connect Hide My Email"],
  connect_aps: ["重连 Apple 推送长连接", "Reconnect Apple push channel"],
  trigger_mail_sync: ["触发实时邮件同步", "Trigger live mail sync"],
  get_family_status: ["核验家庭共享状态", "Check Family Sharing status"],
  start_store_session: ["建立商店订阅会话", "Start App Store session"],
  owner_epoch: ["会话归属代次", "Session owner epoch"],
});

const CASE_INSENSITIVE_CODE_PAIRS = Object.freeze(
  Object.entries(EXACT_DOCTOR_CODE_PAIRS).reduce((acc, [key, pair]) => {
    acc[key.toUpperCase()] = pair;
    acc[key.toLowerCase()] = pair;
    return acc;
  }, {}),
);

const CODE_SEGMENT_LABELS = Object.freeze({
  apple: "Apple ", icloud: "iCloud ", aps: "推送", gsa: "原生认证", hme: "隐藏邮箱", store: "商店",
  family: "家庭共享", plus: "iCloud+", native: "原生", device: "设备", devices: "设备", sidecar: "执行节点",
  session: "会话", sessions: "会话", certificate: "证书", cert: "证书", credential: "凭据", credentials: "凭据",
  token: "令牌", push: "推送", mail: "邮件", receiver: "收件通道", sync: "同步", auth: "认证", login: "登录",
  signin: "登录", restricted: "临时受限", verification: "二次验证", challenge: "验证挑战", code: "安全码",
  proxy: "代理", egress: "出口", circuit: "熔断", runtime: "运行节点", account: "账号", web: "网页热备",
  expired: "已过期", invalid: "无效", missing: "缺失", required: "待补齐", unavailable: "暂不可用",
  unconfigured: "未配置", disabled: "已停用", locked: "已锁定", revoked: "已吊销", rejected: "被拒绝",
  failed: "失败", error: "异常", busy: "繁忙", pending: "待处理", cooldown: "冷却中", timeout: "超时",
  not: "未", registered: "登记", configured: "配置", recovery: "需恢复", refresh: "需刷新",
});

function synthesizeChineseFromSnakeCode(token, fallbackLabel) {
  const parts = String(token || "").toLowerCase().split(/[_-]+/).filter(Boolean);
  if (parts.length < 2) return fallbackLabel;
  const translated = [];
  for (const part of parts) {
    const hit = CODE_SEGMENT_LABELS[part];
    if (!hit) return fallbackLabel;
    if (translated[translated.length - 1] !== hit) translated.push(hit);
  }
  return translated.join("").replace(/\s+/g, " ").trim() || fallbackLabel;
}

function humanizeEnglishSnakeCode(token, fallbackLabel = "Pending check") {
  const clean = String(token || "").trim();
  if (!clean) return fallbackLabel;
  const words = clean
    .replace(/[_-]+/g, " ")
    .toLowerCase()
    .replace(/\b(aps|icloud|hme|imap|http|tls|ip|id|url|sms)\b/g, (m) => (m === "icloud" ? "iCloud" : m.toUpperCase()))
    .replace(/\bgsa\b/g, "device auth")
    .replace(/\banisette\b/g, "device helper");
  return words.charAt(0).toUpperCase() + words.slice(1);
}

export function humanizeEgressKey(rawKey) {
  const raw = String(rawKey ?? "").trim();
  if (!raw) return tt("已绑定", "Bound");
  if (raw === "per-account-proxy" || raw === "per_account_proxy") return tt("独立账号代理", "Dedicated account proxy");
  if (raw === "direct" || raw === "default") return tt("直连出口", "Direct egress");
  if (raw.startsWith("node:") || raw.startsWith("egress:")) {
    const group = raw.split(":").slice(1).join(":") || tt("默认", "default");
    return tt(`出口组 ${group}`, `Egress group ${group}`);
  }
  return humanizeDoctorText(raw, { fallbackLabel: tt("独立出口节点", "Dedicated egress node") });
}

const DOCTOR_LAYER_STATUS_PAIRS = Object.freeze({
  verified: ["已举证", "Verified"],
  ready: ["已就绪", "Ready"],
  pass: ["通过", "Passed"],
  healthy: ["稳定", "Healthy"],
  authenticated: ["已认证", "Authenticated"],
  ok: ["正常", "OK"],
  action_required: ["需人工确认", "Action Required"],
  degraded: ["降级", "Degraded"],
  warning: ["待完善", "Attention"],
  expired: ["待刷新", "Refresh Needed"],
  revoked: ["已吊销", "Revoked"],
  failed: ["失败", "Failed"],
  error: ["异常", "Error"],
  conflict: ["路由冲突", "Route Conflict"],
  not_configured: ["未配置", "Not Configured"],
  not_applicable: ["按需启用", "On Demand"],
  idle: ["待命", "Standby"],
  pending: ["处理中", "In Progress"],
  unknown: ["待观测", "Pending"],
});

export function formatDoctorLayerStatus(status, isInitialLoading = false) {
  if (isInitialLoading) return tt("加载中…", "Loading…");
  const s = String(status || "").trim().toLowerCase();
  if (Object.hasOwn(DOCTOR_LAYER_STATUS_PAIRS, s)) return localizePair(DOCTOR_LAYER_STATUS_PAIRS[s]);
  if (!s) return tt("待观测", "Pending");
  if (/^[a-z0-9_-]+$/i.test(s)) return tt("待核验", "Pending check");
  return String(status);
}

export function humanizeDoctorText(input, options = {}) {
  const fallbackLabel =
    options.fallbackLabel || tt("内部状态待核验（详见高级诊断）", "Pending verification (see diagnostics)");
  let out = String(input ?? "").trim();
  if (!out) return "";

  const protectedTokens = [];
  out = out.replace(
    /(?:https?:\/\/[^\s)）]+|[A-Za-z0-9._%+-]+@[A-Za-z0-9.-]+\.[A-Za-z]{2,})/g,
    (match) => {
      const idx = protectedTokens.length;
      protectedTokens.push(match);
      return `@@DOC_PROT_${idx}@@`;
    },
  );

  const en = isEnglish.value;
  out = out
    .replace(/Windows\s*PC\s*\(\s*NT\s*(?:6\.[23]|10\.0)\+?\s*\)/gi, en ? "Windows 10/11 PC" : "Windows 10/11 客户端")
    .replace(/(?:PC\s*;\s*)?Windows\s*;?\s*(?:6\.[23]|10\.0)\s*\(\s*\d+\s*,\s*\d+\s*\)/gi, en ? "Windows 10/11 PC" : "Windows 10/11 客户端")
    .replace(/\bper-account-proxy\b/gi, en ? "dedicated account proxy" : "独立账号代理")
    .replace(/\bdevice-sidecar\b/gi, en ? "virtual device worker" : "虚拟设备执行节点")
    .replace(/\bowner[_\s-]?epoch\b/gi, en ? "session owner epoch" : "会话归属代次");

  if (en) {
    out = out.replace(/\bWindows\s*10\/11\s*Client\b/gi, "Windows 10/11 PC");
  } else {
    out = out.replace(/\bfamily\b/g, "家庭共享能力").replace(/\bstore\b/g, "商店订阅会话");
  }

  out = out.replace(/\b[A-Za-z][A-Za-z0-9]*(?:_[A-Za-z0-9]+)+\b/g, (token) => {
    if (token.startsWith("DOC_PROT_")) return token;
    const hit =
      EXACT_DOCTOR_CODE_PAIRS[token] ||
      CASE_INSENSITIVE_CODE_PAIRS[token.toUpperCase()] ||
      CASE_INSENSITIVE_CODE_PAIRS[token.toLowerCase()];
    if (hit) return en ? hit[1] : hit[0];
    return en ? humanizeEnglishSnakeCode(token, fallbackLabel) : synthesizeChineseFromSnakeCode(token, fallbackLabel);
  });

  return out.replace(/@@DOC_PROT_(\d+)@@/g, (_, idx) => protectedTokens[Number(idx)] || "");
}
