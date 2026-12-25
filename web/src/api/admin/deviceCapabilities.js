import { apiRequest } from "../client.js";
import { firstDefined, integerAtLeast, listFrom } from "../helpers.js";
import { isEnglish as dcIsEnglish, t as dcT, tt as dcTt } from "../../i18n/index.js";
import { normalizeAppleOsDisplay } from "../../utils/deviceDoctorSemantics.js";

export { dcIsEnglish, dcT, dcTt, normalizeAppleOsDisplay };

const APPLE_APP_PASSWORD_FLAT_RE = /^[a-zA-Z]{16}$/;
const APPLE_APP_PASSWORD_CANONICAL_RE = /^[a-z]{4}-[a-z]{4}-[a-z]{4}-[a-z]{4}$/;

function createLocalizedLabelMap(pairs) {
  const out = {};
  for (const [key, [zh, en]] of Object.entries(pairs)) {
    Object.defineProperty(out, key, {
      enumerable: true,
      configurable: false,
      get: () => dcTt(zh, en),
    });
  }
  return Object.freeze(out);
}

function createPostureGradeMeta(defs) {
  const out = {};
  for (const [key, { grade, tagType, label, labelEn }] of Object.entries(defs)) {
    const entry = { grade, tagType, labelEn };
    Object.defineProperty(entry, "label", {
      enumerable: true,
      configurable: false,
      get: () => dcTt(label, labelEn),
    });
    out[key] = Object.freeze(entry);
  }
  return Object.freeze(out);
}

export const IDENTITY_CHECK_CODE_LABELS = createLocalizedLabelMap({
  persona_bound: ["虚拟设备信息已绑定", "Virtual device info bound"],
  persona_consistent: ["多端设备信息一致", "Device info matches across channels"],
  timezone_matched: ["地区与时区匹配", "Region & timezone matched"],
  locale_timezone_aligned: ["语言与时区一致", "Locale & timezone aligned"],
  locale_timezone_from_local_route_defaults: ["已按默认地区与时区对齐", "Aligned with default region & timezone"],
  dual_channel_consistent: ["设备与网页登录一致", "Device & web sign-in aligned"],
  dual_channel_aligned: ["多端登录状态一致", "Multi-channel sign-in aligned"],
  native_aps_channel_aligned: ["设备与推送连接一致", "Device & push channels aligned"],
  aps_connected: ["推送连接在线", "Push connection online"],
  identity_frozen: ["设备标识已锁定保护", "Device identity locked"],
  local_snapshot_only: ["已按本地记录核验", "Checked from local snapshot"],
  icloud_plus_snapshot_unavailable: ["暂未读到 iCloud+ 状态", "iCloud+ status unavailable"],
  icloud_plus_capacity_unavailable: ["iCloud+ 容量暂未就绪", "iCloud+ storage pending"],
  device_status_unavailable: ["暂未读到虚拟设备状态", "Virtual device status unavailable"],
  device_service_unavailable: ["虚拟设备服务未启动", "Virtual device service unavailable"],
  persona_evidence_incomplete: ["虚拟设备信息不完整", "Virtual device info incomplete"],
  identity_evidence_missing: ["设备凭据尚未生成", "Device credentials not ready"],
  locale_timezone_evidence_missing_or_conflicting: ["地区或时区缺失或冲突", "Region or timezone mismatch"],
  dual_channel_not_ready: ["设备与网页/推送未同时就绪", "Device and web/push not both ready"],
  dual_channel_identity_unreadable: ["登录凭据无法读取", "Sign-in credentials unreadable"],
  dual_channel_identity_conflict: ["各端登录的 Apple ID 不一致", "Apple ID mismatch across channels"],
});

const POSITIVE_IDENTITY_CHECK_CODES = new Set([
  "persona_bound",
  "persona_consistent",
  "timezone_matched",
  "locale_timezone_aligned",
  "locale_timezone_from_local_route_defaults",
  "dual_channel_consistent",
  "dual_channel_aligned",
  "native_aps_channel_aligned",
  "aps_connected",
  "identity_frozen",
  "local_snapshot_only",
]);

const WARNING_IDENTITY_CHECK_CODES = new Set([
  "icloud_plus_snapshot_unavailable",
  "icloud_plus_capacity_unavailable",
  "device_status_unavailable",
  "device_service_unavailable",
  "persona_evidence_incomplete",
  "identity_evidence_missing",
  "locale_timezone_evidence_missing_or_conflicting",
  "dual_channel_not_ready",
  "dual_channel_identity_unreadable",
  "dual_channel_identity_conflict",
]);

const WARNING_IDENTITY_CHECK_SUFFIX_RE =
  /(?:^|_)(?:unavailable|incomplete|missing|conflicting|conflict|not_ready|unreadable|failed|error|mismatch|invalid|stale|expired)(?:_|$)/i;

const PLAN_LABEL_CODE_MAP = Object.freeze({
  unknown: "", none: "免费 5 GB", free: "免费 5 GB", free_5gb: "免费 5 GB",
  plus_50gb: "iCloud+ 50GB", plus_200gb: "iCloud+ 200GB", plus_2tb: "iCloud+ 2TB",
  plus_6tb: "iCloud+ 6TB", plus_12tb: "iCloud+ 12TB", plus_higher: "iCloud+ 更高档位", icloud_plus: "iCloud+",
});

const PLAN_LABEL_CODE_MAP_EN = Object.freeze({
  unknown: "", none: "Free 5 GB", free: "Free 5 GB", free_5gb: "Free 5 GB",
  plus_50gb: "iCloud+ 50GB", plus_200gb: "iCloud+ 200GB", plus_2tb: "iCloud+ 2TB",
  plus_6tb: "iCloud+ 6TB", plus_12tb: "iCloud+ 12TB", plus_higher: "iCloud+ Higher Tier", icloud_plus: "iCloud+",
});

export const POSTURE_GRADE_META = createPostureGradeMeta({
  excellent: { grade: "excellent", tagType: "success", label: "极佳", labelEn: "Excellent" },
  healthy: { grade: "healthy", tagType: "success", label: "健康", labelEn: "Healthy" },
  ok: { grade: "ok", tagType: "success", label: "正常", labelEn: "Healthy" },
  good: { grade: "good", tagType: "success", label: "良好", labelEn: "Good" },
  fair: { grade: "fair", tagType: "warning", label: "有偏差", labelEn: "Fair" },
  warning: { grade: "warning", tagType: "warning", label: "需注意", labelEn: "Attention" },
  degraded: { grade: "degraded", tagType: "warning", label: "有偏差", labelEn: "Degraded" },
  poor: { grade: "poor", tagType: "danger", label: "较差", labelEn: "Poor" },
  action_required: { grade: "action_required", tagType: "danger", label: "待修复", labelEn: "Action Required" },
  critical: { grade: "critical", tagType: "danger", label: "待修复", labelEn: "Critical" },
  error: { grade: "error", tagType: "danger", label: "异常", labelEn: "Error" },
});

function unwrapPayload(raw) {
  if (raw && typeof raw === "object" && !Array.isArray(raw) && raw.data !== undefined) {
    return raw.data;
  }
  return raw;
}

function encodeIdSegment(value, label) {
  const normalized = String(value ?? "").trim();
  if (!normalized) {
    throw new TypeError(dcTt(`${label} 不能为空`, `${label} is required`));
  }
  return encodeURIComponent(normalized);
}

export function isDeviceCapabilityUnsupportedError(error) {
  if (Number(error?.status) !== 404) {
    return false;
  }
  const code = String(error?.code || "").trim().toUpperCase();
  if (code === "NOT_FOUND" || code === "ACCOUNT_NOT_FOUND") {
    return false;
  }
  return true;
}

export function resolvePostureGradeMeta(rawGrade) {
  const normalized = String(rawGrade || "unknown").trim().toLowerCase();
  if (Object.hasOwn(POSTURE_GRADE_META, normalized)) {
    const hit = POSTURE_GRADE_META[normalized];
    return {
      grade: hit.grade,
      tagType: hit.tagType,
      label: dcIsEnglish.value ? hit.labelEn : hit.label,
    };
  }
  return {
    grade: normalized || "unknown",
    tagType: "info",
    label: dcTt("待评估", "Pending"),
  };
}

export function normalizeAppleAppPasswordInput(rawInput) {
  const trimmed = String(rawInput ?? "").trim();
  if (!trimmed) {
    return "";
  }
  const compact = trimmed.replace(/[\s\-‐‑‒–—―－]+/g, "");
  if (APPLE_APP_PASSWORD_FLAT_RE.test(compact)) {
    const lower = compact.toLowerCase();
    return `${lower.slice(0, 4)}-${lower.slice(4, 8)}-${lower.slice(8, 12)}-${lower.slice(12, 16)}`;
  }
  return trimmed;
}

export function validateAppleAppPasswordInput(rawInput, { required = false } = {}) {
  const trimmed = String(rawInput ?? "").trim();
  if (!trimmed) {
    if (required) {
      return {
        valid: false,
        normalized: "",
        canonical: false,
        mode: "required",
        message: dcTt(
          "请粘贴 Apple 应用专用密码（格式 xxxx-xxxx-xxxx-xxxx）",
          "Paste an Apple app-specific password (xxxx-xxxx-xxxx-xxxx)",
        ),
        hint: "",
      };
    }
    return { valid: true, normalized: "", canonical: false, mode: "auto", message: "", hint: "" };
  }
  const runeLength = Array.from(trimmed).length;
  if (trimmed.includes("\0") || runeLength < 8 || runeLength > 128) {
    return {
      valid: false,
      normalized: "",
      canonical: false,
      mode: "manual",
      message: dcTt(
        "长度须为 8~128 位（标准格式 xxxx-xxxx-xxxx-xxxx）",
        "Must be 8–128 characters (format xxxx-xxxx-xxxx-xxxx)",
      ),
      hint: "",
    };
  }
  const normalized = normalizeAppleAppPasswordInput(trimmed);
  if (APPLE_APP_PASSWORD_CANONICAL_RE.test(normalized)) {
    return {
      valid: true,
      normalized,
      canonical: true,
      mode: "manual",
      message: "",
      hint: "",
    };
  }
  return {
    valid: true,
    normalized: trimmed,
    canonical: false,
    mode: "manual",
    message: "",
    hint: dcTt(
      "非标准 16 位格式，将按原样加密保存",
      "Non-standard format; saved encrypted as entered",
    ),
  };
}

export function formatDeviceStorageBytes(bytes) {
  const safeBytes = Number(bytes);
  if (!Number.isFinite(safeBytes) || safeBytes <= 0) {
    return "0 B";
  }
  const units = ["B", "KB", "MB", "GB", "TB"];
  let value = safeBytes;
  let unitIndex = 0;
  while (value >= 1024 && unitIndex < units.length - 1) {
    value /= 1024;
    unitIndex += 1;
  }
  if (unitIndex === 0) {
    return `${Math.trunc(value)} B`;
  }
  const decimals = value >= 100 || Number.isInteger(Number(value.toFixed(1))) ? 0 : 1;
  return `${value.toFixed(decimals)} ${units[unitIndex]}`;
}

function normalizeAppPasswordStatus(rawStatus) {
  const value = String(rawStatus ?? "").trim().toLowerCase();
  if (value === "active") return "active";
  if (value === "revoked") return "revoked";
  return "unknown";
}

function resolveBoundImapFlag(src) {
  return firstDefined(
    src, "bound_imap", "boundImap", "is_imap_bound", "isImapBound", "imap_bound", "imapBound", "bind_imap", "bindImap",
  );
}

export function normalizeDeviceAppPasswordItem(raw = {}) {
  const src = raw && typeof raw === "object" && !Array.isArray(raw) ? raw : {};
  const rawId = firstDefined(src, "id", "password_id", "passwordId");
  const id = rawId == null ? "" : String(rawId).trim();
  const label = String(firstDefined(src, "label", "name") || "").trim();
  const maskedHint = String(firstDefined(src, "masked_hint", "maskedHint", "hint") || "").trim();
  const status = normalizeAppPasswordStatus(firstDefined(src, "status", "state"));
  const keyId = String(firstDefined(src, "key_id", "keyId") || "").trim();
  const boundImap = resolveBoundImapFlag(src) === true;
  const lastVerifiedAt = firstDefined(src, "last_verified_at", "lastVerifiedAt") || null;
  const createdAt = firstDefined(src, "created_at", "createdAt") || null;
  const revokedAt = firstDefined(src, "revoked_at", "revokedAt") || null;
  const safeMask = maskedHint || "••••-••••-••••-••••";
  const safeKey = keyId || "v2";
  return {
    id,
    label: label || dcTt("未命名专用密码", "Unnamed App Password"),
    masked_hint: safeMask, maskedHint: safeMask,
    status,
    key_id: safeKey, keyId: safeKey,
    bound_imap: boundImap, boundImap, is_imap_bound: boundImap, imap_bound: boundImap,
    last_verified_at: lastVerifiedAt, lastVerifiedAt,
    created_at: createdAt, createdAt,
    revoked_at: revokedAt, revokedAt,
  };
}

export function normalizeDeviceAppPasswordList(raw = {}) {
  const unwrapped = unwrapPayload(raw);
  const items = listFrom(
    unwrapped,
    "items",
    "app_passwords",
    "appPasswords",
    "passwords",
  ).map(normalizeDeviceAppPasswordItem);
  const total = integerAtLeast(firstDefined(unwrapped, "total", "count"), 0, items.length);
  return {
    items,
    total: Math.max(total, items.length),
  };
}

export function normalizeCreateDeviceAppPasswordResult(
  raw = {},
  { defaultBoundImap } = {},
) {
  const src = unwrapPayload(raw) || {};
  const itemRaw =
    firstDefined(src, "item", "app_password_item", "appPasswordItem", "record") || src;
  const item = normalizeDeviceAppPasswordItem(itemRaw);
  const oneTimeSecret = String(firstDefined(src, "one_time_secret", "oneTimeSecret") || "");
  const topBoundFlag = resolveBoundImapFlag(src);
  const itemBoundFlag =
    itemRaw && typeof itemRaw === "object" ? resolveBoundImapFlag(itemRaw) : undefined;
  const boundImap =
    topBoundFlag !== undefined
      ? Boolean(topBoundFlag)
      : itemBoundFlag !== undefined
        ? Boolean(itemBoundFlag)
        : defaultBoundImap !== undefined
          ? Boolean(defaultBoundImap)
          : undefined;
  const itemBound = boundImap === true;

  return {
    item: {
      ...item,
      bound_imap: itemBound,
      boundImap: itemBound,
      is_imap_bound: itemBound,
      imap_bound: itemBound,
    },
    one_time_secret: oneTimeSecret,
    oneTimeSecret,
    bound_imap: boundImap,
    boundImap,
    is_imap_bound: boundImap,
    imap_bound: boundImap,
    bind_imap: boundImap,
    bindImap: boundImap,
  };
}

function isWarningIdentityCheckCode(code) {
  if (!code) return false;
  return WARNING_IDENTITY_CHECK_CODES.has(code) || WARNING_IDENTITY_CHECK_SUFFIX_RE.test(code);
}

function resolveKnownIdentityCheckLabel(code) {
  if (Object.hasOwn(IDENTITY_CHECK_CODE_LABELS, code)) {
    return IDENTITY_CHECK_CODE_LABELS[code];
  }
  return "";
}

function formatFallbackCheckCodeLabel(code, kind = "unknown") {
  const known = resolveKnownIdentityCheckLabel(code);
  if (known) return known;
  const readable = code.replace(/[_-]+/g, " ").trim();
  if (!readable) {
    return dcTt("设备核验项", "Identity Check");
  }
  if (kind === "warning") {
    return dcTt(`待关注（${readable}）`, `Attention (${readable})`);
  }
  if (kind === "healthy") {
    return dcTt(`已通过（${readable}）`, `Verified (${readable})`);
  }
  return dcTt(`状态未知（${readable}）`, `Unknown (${readable})`);
}

export function normalizeIdentityCheckItem(raw = {}, index = 0) {
  if (typeof raw === "string") {
    const code = raw.trim();
    const key = code || `check_${index + 1}`;
    const isWarningCode = isWarningIdentityCheckCode(code);
    const isKnownPositiveCode = POSITIVE_IDENTITY_CHECK_CODES.has(code);
    const status = isWarningCode ? "warning" : isKnownPositiveCode ? "healthy" : "unknown";
    const label = code
      ? formatFallbackCheckCodeLabel(code, status)
      : dcTt(`检查项 ${index + 1}`, `Check ${index + 1}`);
    return {
      key,
      code: key,
      label,
      passed: isKnownPositiveCode && !isWarningCode,
      status,
      detail: "",
    };
  }
  const src = raw && typeof raw === "object" && !Array.isArray(raw) ? raw : {};
  const rawKey = String(firstDefined(src, "key", "code", "id") || "").trim();
  const key = rawKey || `check_${index + 1}`;
  const explicitLabel = String(firstDefined(src, "label", "title", "name") || "").trim();
  const knownLabel = rawKey ? resolveKnownIdentityCheckLabel(rawKey) : "";
  const label =
    (dcIsEnglish.value && knownLabel) ||
    explicitLabel ||
    knownLabel ||
    dcTt(`检查项 ${index + 1}`, `Check ${index + 1}`);
  const statusRaw = String(firstDefined(src, "status", "state") || "").trim().toLowerCase();
  const explicitPassed = firstDefined(src, "passed", "ok", "aligned", "consistent");
  const hasExplicitPassed = explicitPassed !== undefined && explicitPassed !== null;
  const passed =
    hasExplicitPassed
      ? Boolean(explicitPassed)
      : statusRaw === "ok" ||
        statusRaw === "healthy" ||
        statusRaw === "passed" ||
        statusRaw === "ready" ||
        statusRaw === "excellent" ||
        statusRaw === "good";
  const status = statusRaw || (hasExplicitPassed ? (passed ? "healthy" : "warning") : "unknown");
  return {
    key,
    code: key,
    label,
    passed,
    status,
    detail: String(firstDefined(src, "detail", "message", "summary", "evidence") || ""),
  };
}

export function normalizeDevicePosture(raw = {}) {
  const src = unwrapPayload(raw) || {};
  const plusRaw = firstDefined(src, "icloud_plus", "icloudPlus") || {};
  const checkRaw = firstDefined(src, "identity_check", "identityCheck") || {};

  const subscribed = Boolean(firstDefined(plusRaw, "subscribed", "active", "present"));
  const rawPlanLabel = String(
    firstDefined(plusRaw, "plan_label", "planLabel", "display_name", "displayName") || "",
  ).trim();
  const normalizedPlanCode = rawPlanLabel.toLowerCase();
  const planMap = dcIsEnglish.value ? PLAN_LABEL_CODE_MAP_EN : PLAN_LABEL_CODE_MAP;
  const mappedPlanLabel = Object.hasOwn(planMap, normalizedPlanCode)
    ? planMap[normalizedPlanCode]
    : dcIsEnglish.value && rawPlanLabel === "免费 5 GB"
      ? "Free 5 GB"
      : rawPlanLabel;
  const planLabel = mappedPlanLabel || (subscribed ? "iCloud+" : dcTt("免费 5 GB", "Free 5 GB"));
  const storageUsedBytes = integerAtLeast(
    firstDefined(plusRaw, "storage_used_bytes", "storageUsedBytes", "used_bytes", "usedBytes"),
    0,
    0,
  );
  const storageTotalBytes = integerAtLeast(
    firstDefined(plusRaw, "storage_total_bytes", "storageTotalBytes", "total_bytes", "totalBytes"),
    0,
    0,
  );
  let storageUsagePct = 0;
  if (storageTotalBytes > 0 && storageUsedBytes > 0) {
    if (storageUsedBytes >= storageTotalBytes) {
      storageUsagePct = 100;
    } else {
      const rawPct = (storageUsedBytes / storageTotalBytes) * 100;
      storageUsagePct = Math.min(99.9, Math.max(0.1, Number(rawPct.toFixed(1))));
    }
  }
  const hmeActiveCount = integerAtLeast(
    firstDefined(plusRaw, "hme_active_count", "hmeActiveCount", "alias_count", "aliasCount"),
    0,
    0,
  );
  const hmeQuotaWarn = Boolean(
    firstDefined(plusRaw, "hme_quota_warn", "hmeQuotaWarn", "quota_warn", "quotaWarn"),
  );

  const rawIndependence = firstDefined(checkRaw, "independence_score", "independenceScore");
  const hasIndependenceScore =
    rawIndependence !== undefined && rawIndependence !== null && Number.isFinite(Number(rawIndependence));
  const independenceScore = hasIndependenceScore
    ? Math.min(100, Math.max(0, Math.round(Number(rawIndependence))))
    : null;
  const rawScore = firstDefined(checkRaw, "fidelity_score", "fidelityScore", "score");
  const hasFidelityScore =
    rawScore !== undefined && rawScore !== null && Number.isFinite(Number(rawScore));
  const fidelityScore = hasFidelityScore
    ? Math.min(100, Math.max(0, Math.round(Number(rawScore))))
    : (independenceScore ?? 0);
  const baseGradeMeta = resolvePostureGradeMeta(firstDefined(checkRaw, "grade", "status"));
  const personaConsistent = Boolean(
    firstDefined(checkRaw, "persona_consistent", "personaConsistent") ?? false,
  );
  const localeTimezoneAligned = Boolean(
    firstDefined(checkRaw, "locale_timezone_aligned", "localeTimezoneAligned") ?? false,
  );
  const dualChannelAligned = Boolean(
    firstDefined(checkRaw, "dual_channel_aligned", "dualChannelAligned") ?? false,
  );
  const checks = listFrom(checkRaw, "checks", "items").map(normalizeIdentityCheckItem);
  const sharedAccountCount = integerAtLeast(
    firstDefined(
      checkRaw,
      "shared_account_count",
      "sharedAccountCount",
      "shared_device_accounts",
      "sharedDeviceAccounts",
    ),
    1,
    1,
  );
  const rawVirtualShared = firstDefined(
    checkRaw,
    "virtual_shared_account_count",
    "virtualSharedAccountCount",
  );
  const rawExternalShared = firstDefined(
    checkRaw,
    "external_shared_account_count",
    "externalSharedAccountCount",
  );
  const hasExplicitSharedSplit = rawVirtualShared !== undefined || rawExternalShared !== undefined;
  const virtualSharedAccountCount = hasExplicitSharedSplit
    ? integerAtLeast(rawVirtualShared, 1, 1)
    : null;
  const externalSharedAccountCount = hasExplicitSharedSplit
    ? integerAtLeast(rawExternalShared, 0, 0)
    : null;
  const rawExternalDevices = listFrom(
    checkRaw,
    "external_shared_devices",
    "externalSharedDevices",
  );
  const externalSharedDevices = rawExternalDevices
    .map((item) => {
      if (!item) return null;
      if (typeof item === "string") {
        const text = item.trim();
        return text ? { name: text, shortId: "", displayLabel: text, sharedCount: externalSharedAccountCount || 0 } : null;
      }
      if (typeof item !== "object") return null;
      const name = String(
        firstDefined(item, "name", "device_name", "deviceName", "model_name", "modelName", "label") || "",
      ).trim();
      const rawShort = String(
        firstDefined(item, "short_id", "shortId", "serial_suffix", "serialSuffix", "device_fingerprint", "deviceFingerprint", "fingerprint") || "",
      )
        .trim()
        .toUpperCase();
      const shortId = rawShort ? (rawShort.startsWith("#") ? rawShort : `#${rawShort.slice(0, 6)}`) : "";
      const sharedCount = integerAtLeast(
        firstDefined(item, "shared_account_count", "sharedAccountCount", "account_count", "accountCount", "sharedCount"),
        0,
        0,
      );
      const safeName = name || dcTt("外部 Apple 设备", "External Apple Device");
      const displayLabel = shortId
        ? (dcIsEnglish?.value ? `${safeName} (${shortId})` : `${safeName}（${shortId}）`)
        : safeName;
      return { name: safeName, shortId, displayLabel, sharedCount };
    })
    .filter(Boolean);
  const gradeMeta =
    virtualSharedAccountCount !== null && virtualSharedAccountCount > 1
      ? {
          grade: "shared",
          tagType: baseGradeMeta.tagType === "danger" ? "danger" : "warning",
          label: dcTt("虚拟设备共用 ({n} 号)", "Shared virtual device ({n} accounts)", {
            n: virtualSharedAccountCount,
          }),
        }
      : baseGradeMeta;

  const noQuotaText = dcTt("配额待获取", "Quota pending");
  const usedText = formatDeviceStorageBytes(storageUsedBytes);
  const totalText = storageTotalBytes > 0 ? formatDeviceStorageBytes(storageTotalBytes) : noQuotaText;
  const icloudPlus = {
    subscribed, plan_label: planLabel, planLabel,
    storage_used_bytes: storageUsedBytes, storageUsedBytes,
    storage_total_bytes: storageTotalBytes, storageTotalBytes,
    storage_usage_pct: storageUsagePct, storageUsagePct,
    storage_used_text: usedText, storageUsedText: usedText,
    storage_total_text: totalText, storageTotalText: totalText,
    hme_active_count: hmeActiveCount, hmeActiveCount,
    hme_quota_warn: hmeQuotaWarn, hmeQuotaWarn,
  };

  const rawOsDisplay = String(
    firstDefined(checkRaw, "os_display", "osDisplay", "device_os_display", "device_os", "os_version") ||
      firstDefined(src, "os_display", "osDisplay", "device_os") ||
      "",
  ).trim();
  const osDisplay = rawOsDisplay ? normalizeAppleOsDisplay(rawOsDisplay) : "";

  const identityCheck = {
    independence_score: independenceScore, independenceScore,
    fidelity_score: fidelityScore, fidelityScore,
    grade: gradeMeta.grade,
    grade_label: gradeMeta.label, gradeLabel: gradeMeta.label,
    grade_tag_type: gradeMeta.tagType, gradeTagType: gradeMeta.tagType,
    persona_consistent: personaConsistent, personaConsistent,
    locale_timezone_aligned: localeTimezoneAligned, localeTimezoneAligned,
    dual_channel_aligned: dualChannelAligned, dualChannelAligned,
    shared_account_count: sharedAccountCount, sharedAccountCount,
    virtual_shared_account_count: virtualSharedAccountCount, virtualSharedAccountCount,
    external_shared_account_count: externalSharedAccountCount, externalSharedAccountCount,
    external_shared_devices: externalSharedDevices, externalSharedDevices,
    os_display: osDisplay, osDisplay,
    checks,
  };

  const accountId = firstDefined(src, "account_id", "accountId") ?? null;
  const checkedAt = firstDefined(src, "checked_at", "checkedAt", "updated_at", "updatedAt") || null;

  return {
    account_id: accountId,
    accountId,
    checked_at: checkedAt,
    checkedAt,
    icloud_plus: icloudPlus,
    icloudPlus,
    identity_check: identityCheck,
    identityCheck,
  };
}

export async function listDeviceAppPasswords(accountId, { signal } = {}) {
  const idSegment = encodeIdSegment(accountId, "accountId");
  const data = await apiRequest(`/accounts/${idSegment}/device/app-passwords`, {
    method: "GET",
    signal,
  });
  return normalizeDeviceAppPasswordList(data);
}

export async function createDeviceAppPassword(
  accountId,
  payload = {},
  csrfToken = "",
  { signal } = {},
) {
  const idSegment = encodeIdSegment(accountId, "accountId");
  const label = String(payload?.label ?? "").trim();
  const bindImap = Boolean(resolveBoundImapFlag(payload) ?? false);
  const body = {
    label,
    bind_imap: bindImap,
  };
  const rawPassword = payload?.app_password ?? payload?.appPassword ?? "";
  const check = validateAppleAppPasswordInput(rawPassword);
  if (!check.valid) {
    throw new Error(check.message);
  }
  if (check.normalized) {
    body.app_password = check.normalized;
  }
  let data;
  try {
    data = await apiRequest(`/accounts/${idSegment}/device/app-passwords`, {
      method: "POST",
      body,
      csrfToken,
      signal,
    });
  } catch (error) {
    if (error?.code === "APP_PASSWORD_ISSUANCE_UNAVAILABLE" && !error?.message) {
      error.message = dcTt(
        "暂不支持自动生成专用密码，请手动粘贴 Apple 生成的密码",
        "Auto-generation unavailable. Paste an Apple app-specific password manually.",
      );
    }
    throw error;
  }
  return normalizeCreateDeviceAppPasswordResult(data, { defaultBoundImap: bindImap });
}

export async function revokeDeviceAppPassword(
  accountId,
  passwordId,
  csrfToken = "",
  { signal } = {},
) {
  const idSegment = encodeIdSegment(accountId, "accountId");
  const pwdSegment = encodeIdSegment(passwordId, "passwordId");
  const data = await apiRequest(
    `/accounts/${idSegment}/device/app-passwords/${pwdSegment}`,
    {
      method: "DELETE",
      csrfToken,
      signal,
    },
  );
  const unwrapped = unwrapPayload(data) || {};
  return {
    id: String(firstDefined(unwrapped, "id", "password_id", "passwordId") ?? passwordId),
    status: normalizeAppPasswordStatus(firstDefined(unwrapped, "status") || "revoked"),
    revoked: true,
  };
}

export async function getDevicePosture(accountId, { signal } = {}) {
  const idSegment = encodeIdSegment(accountId, "accountId");
  const data = await apiRequest(`/accounts/${idSegment}/device/posture`, {
    method: "GET",
    signal,
  });
  return normalizeDevicePosture(data);
}

export function createOneTimeSecretVault() {
  let secretValue = "";
  let secretMeta = null;

  return Object.freeze({
    reveal(secret, meta = {}) {
      const normalized = typeof secret === "string" ? secret : "";
      if (!normalized) {
        secretValue = "";
        secretMeta = null;
        return false;
      }
      secretValue = normalized;
      const boundImap = Boolean(resolveBoundImapFlag(meta));
      secretMeta = {
        label: String(meta?.label || ""),
        keyId: String(meta?.keyId || meta?.key_id || ""),
        bindImap: boundImap,
        boundImap,
      };
      return true;
    },
    read() {
      return secretValue;
    },
    meta() {
      return secretMeta ? { ...secretMeta } : null;
    },
    hasSecret() {
      return secretValue.length > 0;
    },
    destroy() {
      secretValue = "";
      secretMeta = null;
    },
    toJSON() {
      return "[REDACTED_ONE_TIME_SECRET]";
    },
  });
}

export function createAccountScopedResourceLoader(fetcher, { getCurrentAccountId } = {}) {
  let alive = true;
  let requestSeq = 0;
  let activeController = null;

  function abortInFlight() {
    if (activeController) {
      activeController.abort();
      activeController = null;
    }
  }

  return {
    async load(accountId, handlers = {}) {
      const normalizedId = String(accountId ?? "").trim();
      abortInFlight();
      const seq = ++requestSeq;

      if (!alive || !normalizedId || normalizedId === "0") {
        handlers.onReset?.();
        return { status: "skipped" };
      }

      const controller = new AbortController();
      activeController = controller;
      handlers.onStart?.();

      const isStillValid = () => {
        if (!alive || seq !== requestSeq || controller.signal.aborted) {
          return false;
        }
        if (typeof getCurrentAccountId === "function") {
          return String(getCurrentAccountId() ?? "").trim() === normalizedId;
        }
        return true;
      };

      try {
        const data = await fetcher(accountId, { signal: controller.signal });
        if (!isStillValid()) {
          return { status: "stale" };
        }
        handlers.onSuccess?.(data);
        return { status: "ok", data };
      } catch (error) {
        if (!isStillValid() || error?.name === "AbortError") {
          return { status: "aborted" };
        }
        if (isDeviceCapabilityUnsupportedError(error)) {
          handlers.onUnsupported?.(error);
          return { status: "unsupported" };
        }
        handlers.onError?.(error);
        return { status: "error", error };
      } finally {
        if (activeController === controller) {
          activeController = null;
        }
        if (alive && seq === requestSeq) {
          handlers.onFinally?.();
        }
      }
    },
    cancel() {
      requestSeq += 1;
      abortInFlight();
    },
    dispose() {
      alive = false;
      requestSeq += 1;
      abortInFlight();
    },
    isAlive() {
      return alive;
    },
  };
}
