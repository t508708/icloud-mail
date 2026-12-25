import { formatTime } from "../../utils/format.js";
import {
  normalizeAppleOsDisplay,
  normalizeWindowsClientLabel,
  sanitizeTrustedDeviceName,
} from "../../utils/deviceDoctorSemantics.js";
import { isEnglish, tt } from "../../i18n/index.js";

export { normalizeWindowsClientLabel, sanitizeTrustedDeviceName };

export function formatDeviceUpdatedAt(raw) {
  const val = String(raw || "").trim();
  if (!val) return "";
  if (/^\d{10,13}$/.test(val)) {
    const ms = val.length === 10 ? Number(val) * 1000 : Number(val);
    const formatted = formatTime(new Date(ms).toISOString());
    return formatted && formatted !== "-" ? formatted : "";
  }
  const formatted = formatTime(val);
  return formatted && formatted !== "-" ? formatted : val;
}

export function normalizeDeviceOsLabel(rawOs, { isWindows = false, osDisplay = "" } = {}) {
  return normalizeAppleOsDisplay(rawOs, osDisplay, { isWindows });
}

function deriveFallbackSessionTag(dev) {
  const raw = String(dev?.id || dev?.deviceId || dev?.rawId || "").trim();
  if (!raw || raw === "local-virtual-mac") return "";
  const cleaned = raw.replace(/[^a-zA-Z0-9]/g, "").toUpperCase();
  if (cleaned.length >= 4) {
    return tt(`会话 #${cleaned.slice(-4)}`, `Session #${cleaned.slice(-4)}`);
  }
  return "";
}

function deriveShortDeviceTag(dev) {
  const suffix = String(dev?.serialSuffix || "").trim().toUpperCase();
  if (suffix.length >= 4) return suffix;
  const fp = String(dev?.deviceFingerprint || "").replace(/[^a-zA-Z0-9]/g, "").toUpperCase();
  if (fp.length >= 4) return `#${fp.slice(0, 4)}`;
  const raw = String(dev?.id || dev?.deviceId || dev?.rawId || "").trim();
  if (!raw || raw === "local-virtual-mac") return "";
  const cleaned = raw.replace(/[^a-zA-Z0-9]/g, "").toUpperCase();
  return cleaned.length >= 4 ? `#${cleaned.slice(-4)}` : "";
}

export function formatTrustedDeviceDisplayName(dev) {
  const rawName = dev?.name;
  const fallbackModel = dev?.modelName || tt("Apple 设备", "Apple Device");
  let cleaned = sanitizeTrustedDeviceName(rawName, fallbackModel);
  const osWinLabel = normalizeWindowsClientLabel(
    dev?.osDisplay || dev?.os_display || dev?.osVersion || dev?.os_version || dev?.modelName || "",
  );
  if (osWinLabel && /^(?:windows|pc)$/i.test(cleaned)) {
    cleaned = osWinLabel;
  }
  const isNormalizedWinClient = /^(?:Windows 10\/11 (?:客户端|PC)|Windows (?:客户端|PC) \(NT [^)]+\))/i.test(
    cleaned,
  );
  if (isNormalizedWinClient) {
    const clientSubtype = String(dev?.clientSubtype || dev?.client_subtype || "").trim();
    if (clientSubtype && !cleaned.toLowerCase().includes(clientSubtype.toLowerCase())) {
      cleaned = `${cleaned} · ${clientSubtype}`;
    }
    const hasDisambiguator = /·\s*(?:#[A-Za-z0-9]{3,12}|[0-9A-Fa-f]{4,8})$/.test(cleaned);
    if (!hasDisambiguator) {
      const shortTag = deriveShortDeviceTag(dev);
      if (shortTag) {
        cleaned = `${cleaned} · ${shortTag}`;
      }
    }
  }
  return cleaned || tt("Apple 设备", "Apple Device");
}

export function buildDeviceSubtitle(dev, formatModelName = (v) => String(v || "")) {
  const title = sanitizeTrustedDeviceName(dev?.name, tt("Apple 设备", "Apple Device"));
  const rawModel = String(formatModelName(dev?.modelName) || "").trim();
  const formattedModel = rawModel ? sanitizeTrustedDeviceName(rawModel) : "";
  const titleLower = title.toLowerCase();
  const modelLower = formattedModel.toLowerCase();
  const sameAsTitle =
    Boolean(formattedModel) &&
    (modelLower === titleLower || titleLower.startsWith(`${modelLower} · `));
  const rawOsStr = String(dev?.osVersion || dev?.os_version || "").trim();
  const rawOsDisp = String(dev?.osDisplay || dev?.os_display || "").trim();
  const combinedProbe = `${title} ${rawModel} ${rawOsStr} ${rawOsDisp}`;
  const isWindows =
    combinedProbe.toLowerCase().includes("windows") ||
    /(?:^|[\s;(])(?:6\.[23]|10\.0)\s*\(\s*\d+\s*,\s*\d+\s*\)|\bNT\s*(?:6\.[23]|10\.0)\+?/i.test(
      combinedProbe,
    );
  const normalizedOs = normalizeDeviceOsLabel(rawOsStr, {
    isWindows,
    osDisplay: rawOsDisp,
  });
  const parts = [];

  if (
    formattedModel &&
    !sameAsTitle &&
    !/^windows$/i.test(rawModel) &&
    (!normalizedOs || modelLower !== normalizedOs.toLowerCase())
  ) {
    parts.push(formattedModel);
    if (normalizedOs && !modelLower.includes(normalizedOs.toLowerCase())) {
      parts.push(normalizedOs);
    }
  } else if (normalizedOs) {
    parts.push(normalizedOs);
  } else {
    parts.push(
      isWindows
        ? tt("Windows 客户端会话", "Windows Client Session")
        : formattedModel || tt("已关联设备", "Linked Device"),
    );
  }

  if (dev?.serialSuffix) {
    parts.push(tt(`尾号 ${dev.serialSuffix}`, `SN ···${dev.serialSuffix}`));
  } else if (dev?.deviceFingerprint) {
    parts.push(tt(`标识 #${dev.deviceFingerprint}`, `ID #${dev.deviceFingerprint}`));
  } else {
    const fallbackTag = deriveFallbackSessionTag(dev);
    if (fallbackTag) parts.push(fallbackTag);
  }

  const activeAt = formatDeviceUpdatedAt(dev?.lastUpdated);
  if (activeAt) {
    parts.push(tt(`活跃 ${activeAt}`, `Active ${activeAt}`));
  }

  return parts.join(" · ");
}

export function isSessionOrDeviceRefreshErr(err) {
  const code = String(err?.code || "");
  return code === "DEVICE_IDENTITY_REFRESH_REQUIRED" || code === "NATIVE_SESSION_EXPIRED";
}

export function describeSessionOrDeviceRecovery(err) {
  if (err?.details?.apple_error_code === "-22411" || err?.code === "NATIVE_SESSION_EXPIRED") {
    return tt(
      "原生设备会话已过期（-22411），完成一次原生登录即可原地恢复设备管理凭据。",
      "Trusted device session expired (-22411). Re-authenticate once to restore device credentials in place.",
    );
  }
  return tt(
    "设备管理令牌待刷新，使用当前虚拟设备验证一次即可恢复，不会新增多余设备。",
    "Device management token needs refresh; verify once with the current virtual device without adding duplicates.",
  );
}

export function resolveRecoveryLoginOptions(err) {
  if (err?.details?.apple_error_code === "-22411" || err?.code === "NATIVE_SESSION_EXPIRED") {
    return { mode: "force_reauth", forceReauth: true };
  }
  if (err?.code === "DEVICE_IDENTITY_REFRESH_REQUIRED") {
    return { mode: "refresh_device_credentials" };
  }
  return undefined;
}

const crossAccountDeviceMap = new Map();
const accountObservedKeys = new Map();
const accountObservedDeviceMeta = new Map();
const registryListeners = new Set();

function isObservedVirtualMacDevice(dev) {
  if (!dev || typeof dev !== "object") return false;
  return dev.currentDevice === true || dev.current_device === true;
}

function buildObservedDeviceMeta(dev) {
  const name = formatTrustedDeviceDisplayName(dev);
  const serialSuffix = String(dev?.serialSuffix || dev?.serial_suffix || "").trim().toUpperCase();
  const deviceFingerprint = String(dev?.deviceFingerprint || dev?.device_fingerprint || "").trim().toUpperCase();
  const shortId = serialSuffix
    ? `#${serialSuffix}`
    : deviceFingerprint
      ? `#${deviceFingerprint.slice(0, 6)}`
      : "";
  return {
    isVirtual: isObservedVirtualMacDevice(dev),
    name,
    shortId,
    serialSuffix,
    deviceFingerprint,
  };
}

function formatObservedExternalDeviceLabel(name, shortId) {
  const safeName = String(name || "").trim() || tt("外部 Apple 设备", "External Apple Device");
  const safeId = String(shortId || "").trim();
  if (!safeId) return safeName;
  const normalizedId = safeId.startsWith("#") ? safeId : `#${safeId}`;
  return isEnglish.value ? `${safeName} (${normalizedId})` : `${safeName}（${normalizedId}）`;
}

function notifyRegistryListeners() {
  for (const listener of registryListeners) {
    try {
      listener();
    } catch {
      // Ignore subscriber errors
    }
  }
}

export function resolveSharedDeviceKey(dev) {
  if (!dev || dev.localFallback || dev.id === "local-virtual-mac") return "";
  const suffix = String(dev.serialSuffix || "").trim().toUpperCase();
  if (suffix.length >= 4) return `serial:${suffix}`;
  const fp = String(dev.deviceFingerprint || "").trim().toUpperCase();
  if (fp.length >= 6) return `fp:${fp}`;
  return "";
}

export function recordObservedAccountDevices(accountId, devices = []) {
  if (Array.isArray(devices)) {
    for (const dev of devices) {
      if (dev && typeof dev === "object" && !Object.isFrozen(dev)) {
        const cleanName = formatTrustedDeviceDisplayName(dev);
        if (cleanName && dev.name !== cleanName) {
          dev.name = cleanName;
        }
      }
    }
  }
  const acct = String(accountId ?? "").trim();
  if (!acct || !Array.isArray(devices)) return false;

  const nextKeys = new Set();
  const nextMeta = new Map();
  for (const dev of devices) {
    const key = resolveSharedDeviceKey(dev);
    if (!key) continue;
    nextKeys.add(key);
    const meta = buildObservedDeviceMeta(dev);
    const existing = nextMeta.get(key);
    if (!existing || (!existing.isVirtual && meta.isVirtual)) {
      nextMeta.set(key, meta);
    }
  }

  const prevKeys = accountObservedKeys.get(acct);
  const prevMeta = accountObservedDeviceMeta.get(acct);
  const metaUnchanged =
    Boolean(prevKeys && prevMeta) &&
    prevKeys.size === nextKeys.size &&
    [...nextKeys].every((k) => {
      if (!prevKeys.has(k)) return false;
      const a = prevMeta.get(k);
      const b = nextMeta.get(k);
      return Boolean(a && b && a.isVirtual === b.isVirtual && a.name === b.name && a.shortId === b.shortId);
    });
  if (metaUnchanged) {
    return false;
  }

  if (prevKeys) {
    for (const oldKey of prevKeys) {
      const set = crossAccountDeviceMap.get(oldKey);
      if (set) {
        set.delete(acct);
        if (set.size === 0) crossAccountDeviceMap.delete(oldKey);
      }
    }
  }

  accountObservedKeys.set(acct, nextKeys);
  accountObservedDeviceMeta.set(acct, nextMeta);
  for (const key of nextKeys) {
    let set = crossAccountDeviceMap.get(key);
    if (!set) {
      set = new Set();
      crossAccountDeviceMap.set(key, set);
    }
    set.add(acct);
  }

  notifyRegistryListeners();
  return true;
}

export function clearObservedAccountDevices() {
  const hadData =
    crossAccountDeviceMap.size > 0 ||
    accountObservedKeys.size > 0 ||
    accountObservedDeviceMeta.size > 0;
  crossAccountDeviceMap.clear();
  accountObservedKeys.clear();
  accountObservedDeviceMeta.clear();
  if (hadData) {
    notifyRegistryListeners();
  }
}

export function subscribeObservedAccountDevices(listener) {
  if (typeof listener !== "function") return () => {};
  registryListeners.add(listener);
  return () => {
    registryListeners.delete(listener);
  };
}

export function getDeviceCrossAccountShare(accountId, dev) {
  const key = resolveSharedDeviceKey(dev);
  if (!key) {
    return { shared: false, sharedCount: 1, peerAccountIds: [], key: "", tailLabel: "", markerLabel: "", tooltip: "" };
  }
  const acct = String(accountId ?? "").trim();
  const owners = crossAccountDeviceMap.get(key);
  const allIds = owners ? [...owners] : [];
  const peerAccountIds = allIds.filter((id) => id !== acct);
  const totalCount = owners ? (owners.has(acct) ? owners.size : owners.size + (acct ? 1 : 0)) : 0;
  const shared = peerAccountIds.length > 0 && totalCount >= 2;
  const suffix = String(dev?.serialSuffix || "").trim().toUpperCase();
  const fp = String(dev?.deviceFingerprint || "").trim().toUpperCase();
  const tailLabel = suffix
    ? tt(`尾号 ${suffix}`, `SN ···${suffix}`)
    : tt(`标识 #${fp}`, `ID #${fp}`);
  return {
    shared,
    sharedCount: shared ? totalCount : 1,
    peerAccountIds,
    key,
    tailLabel,
    isVirtual: isObservedVirtualMacDevice(dev),
    markerLabel: shared
      ? tt(`跨号共用 (${totalCount} 号)`, `Shared across ${totalCount} accounts`)
      : "",
    tooltip: shared
      ? tt(
          `同一设备（${tailLabel}）同时绑定在 ${totalCount} 个 Apple 账号下`,
          `This device (${tailLabel}) is bound across ${totalCount} Apple accounts`,
        )
      : "",
  };
}

export function getAccountObservedSharedMaxCount(accountId) {
  const acct = String(accountId ?? "").trim();
  const keys = accountObservedKeys.get(acct);
  if (!acct || !keys || keys.size === 0) {
    return {
      sharedDeviceCount: 0,
      maxSharedAccounts: 1,
      virtualSharedDeviceCount: 0,
      virtualSharedAccounts: 1,
      externalSharedDeviceCount: 0,
      externalSharedAccounts: 1,
      externalSharedDevices: [],
    };
  }
  const metaMap = accountObservedDeviceMeta.get(acct);
  let sharedDeviceCount = 0;
  let maxSharedAccounts = 1;
  let virtualSharedDeviceCount = 0;
  let virtualSharedAccounts = 1;
  let externalSharedDeviceCount = 0;
  let externalSharedAccounts = 1;
  const externalSharedDevices = [];
  for (const key of keys) {
    const owners = crossAccountDeviceMap.get(key);
    if (!owners || owners.size < 2) continue;
    sharedDeviceCount += 1;
    if (owners.size > maxSharedAccounts) maxSharedAccounts = owners.size;
    const meta = metaMap?.get(key) || { isVirtual: false, name: tt("外部 Apple 设备", "External Apple Device"), shortId: "" };
    if (meta.isVirtual) {
      virtualSharedDeviceCount += 1;
      if (owners.size > virtualSharedAccounts) virtualSharedAccounts = owners.size;
    } else {
      externalSharedDeviceCount += 1;
      if (owners.size > externalSharedAccounts) externalSharedAccounts = owners.size;
      externalSharedDevices.push({
        key,
        name: meta.name,
        shortId: meta.shortId,
        displayLabel: formatObservedExternalDeviceLabel(meta.name, meta.shortId),
        sharedCount: owners.size,
        peerAccountIds: [...owners].filter((id) => id !== acct),
      });
    }
  }
  externalSharedDevices.sort((a, b) => b.sharedCount - a.sharedCount || String(a.name).localeCompare(String(b.name)));
  return {
    sharedDeviceCount,
    maxSharedAccounts,
    virtualSharedDeviceCount,
    virtualSharedAccounts,
    externalSharedDeviceCount,
    externalSharedAccounts,
    externalSharedDevices,
  };
}

export function summarizeCrossAccountSharedDevices(accountId, devices = []) {
  if (!Array.isArray(devices) || devices.length === 0) {
    return { count: 0, maxSharedCount: 0, sampleText: "", items: [] };
  }
  const seenKeys = new Set();
  const items = [];
  let maxSharedCount = 0;
  for (const dev of devices) {
    const info = getDeviceCrossAccountShare(accountId, dev);
    if (!info.shared || seenKeys.has(info.key)) continue;
    seenKeys.add(info.key);
    if (info.sharedCount > maxSharedCount) maxSharedCount = info.sharedCount;
    const labelName = sanitizeTrustedDeviceName(
      dev?.name,
      dev?.modelName || tt("Apple 设备", "Apple Device"),
    );
    items.push({
      ...info,
      displayName: isEnglish.value ? `${labelName} (${info.tailLabel})` : `${labelName}（${info.tailLabel}）`,
    });
  }
  const sep = isEnglish.value ? ", " : "、";
  const sampleNames = items.slice(0, 2).map((item) => item.displayName);
  const sampleText =
    items.length > 2
      ? tt(
          `${sampleNames.join("、")} 等 ${items.length} 台设备`,
          `${sampleNames.join(", ")} and ${items.length - 2} more`,
        )
      : sampleNames.join(sep);
  return {
    count: items.length,
    maxSharedCount,
    sampleText,
    items,
  };
}

export async function warmCrossAccountDeviceSnapshots(
  accounts = [],
  fetchSnapshot,
  { prewarmedIds = new Set(), isAlive = () => true, maxAccounts = 12, batchSize = 3 } = {},
) {
  if (typeof fetchSnapshot !== "function") return;
  const candidates = (Array.isArray(accounts) ? accounts : [])
    .map((item) => Number(item?.id) || 0)
    .filter((id) => id > 0 && !prewarmedIds.has(id))
    .slice(0, maxAccounts);
  if (!candidates.length) return;
  for (const id of candidates) prewarmedIds.add(id);
  for (let i = 0; i < candidates.length; i += batchSize) {
    if (!isAlive()) return;
    const batch = candidates.slice(i, i + batchSize);
    await Promise.allSettled(
      batch.map(async (id) => {
        const snap = await fetchSnapshot(id);
        if (isAlive() && Array.isArray(snap?.devices) && snap.devices.length > 0) {
          recordObservedAccountDevices(id, snap.devices);
        }
      }),
    );
  }
}
