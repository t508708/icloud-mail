import { isEnglishLocale, tt } from "../../i18n/index.js";

function isEn() {
  return isEnglishLocale();
}

export const AUTO_DEVICE_PRESET_VALUE = "auto";

export function maskSerialPreview(serial) {
  const s = String(serial || "").trim();
  if (!s) return "-";
  if (s.length <= 8) return s;
  return `${s.slice(0, 4)}••••${s.slice(-4)}`;
}

function buildIntelPreset(presetId, displayLabel, modelIdentifier, osVersion, osBuild, baseName, en) {
  return {
    presetId,
    displayLabel,
    platform: "macos",
    modelIdentifier,
    osVersion,
    osBuild,
    apsVerified: true,
    gsaInitVerified: true,
    suggestedNames: en
      ? [baseName, `Work ${baseName}`]
      : [baseName, `工作用 ${baseName}`],
  };
}

export function getFallbackDevicePresets() {
  const en = isEn();
  return [
    buildIntelPreset("mbp_15_intel_2019", "MacBook Pro 15 (Intel, 2019)", "MacBookPro15,1", "13.4.1", "22F8", "MacBook Pro", en),
    buildIntelPreset("mbp_16_intel_2019", "MacBook Pro 16 (Intel, 2019)", "MacBookPro16,1", "13.4.1", "22F8", "MacBook Pro", en),
    buildIntelPreset("mba_13_intel_2018", "MacBook Air 13 (Intel, 2018)", "MacBookAir8,1", "13.4.1", "22F8", "MacBook Air", en),
    buildIntelPreset("mini_intel_2018", "Mac mini (Intel, 2018)", "Macmini8,1", "13.4.1", "22F8", "Mac mini", en),
    buildIntelPreset("mbp_13_intel_2019", "MacBook Pro 13 (Intel, 2019, 4TB3)", "MacBookPro15,2", "13.6.7", "22G720", "MacBook Pro", en),
    buildIntelPreset("mbp_13_2tb3_intel_2019", "MacBook Pro 13 (Intel, 2019, 2TB3)", "MacBookPro15,4", "14.4.1", "23E224", "MacBook Pro", en),
    buildIntelPreset("mbp_13_4tb3_intel_2020", "MacBook Pro 13 (Intel, 2020, 4TB3)", "MacBookPro16,2", "14.6.1", "23G93", "MacBook Pro", en),
    buildIntelPreset("mbp_13_2tb3_intel_2020", "MacBook Pro 13 (Intel, 2020, 2TB3)", "MacBookPro16,3", "14.7.1", "23H222", "MacBook Pro", en),
    buildIntelPreset("mba_13_intel_2019", "MacBook Air 13 (Intel, 2019)", "MacBookAir8,2", "13.6.7", "22G720", "MacBook Air", en),
    buildIntelPreset("mba_13_intel_2020", "MacBook Air 13 (Intel, 2020)", "MacBookAir9,1", "15.1.1", "24B91", "MacBook Air", en),
    buildIntelPreset("imac_27_intel_2019", "iMac 27 (Intel, 2019)", "iMac19,1", "14.6.1", "23G93", "iMac", en),
    buildIntelPreset("imac_27_intel_2020", "iMac 27 (Intel, 2020)", "iMac20,1", "15.2", "24C101", "iMac", en),
  ];
}

export function sanitizeSuggestedDeviceNames(names) {
  if (!Array.isArray(names) || !names.length) {
    return ["MacBook Pro", "MacBook Air", "Mac mini", "iMac"];
  }
  if (!isEn()) return names;
  const zhMap = {
    "工作用 MacBook Pro": "Work MacBook Pro",
    "个人 MacBook Air": "Personal MacBook Air",
    "随身 MacBook Air": "Travel MacBook Air",
    "办公室 Mac mini": "Office Mac mini",
    "工作室 iMac": "Studio iMac",
  };
  return names.map((item) => zhMap[item] || String(item || "").replace(/[\u4e00-\u9fff]+/g, "").trim() || "MacBook Pro");
}

export function formatOnboardPresetLabel(preset = {}) {
  const osPrefix = preset.platform === "ios" ? "iOS" : preset.platform === "ipados" ? "iPadOS" : "macOS";
  const verified = preset.apsVerified !== false && preset.gsaInitVerified !== false;
  const badge = verified
    ? tt("已验证推送", "Push Verified")
    : tt("未验证·不可签发", "Unverified · No Push Cert");
  return `${preset.displayLabel} · ${osPrefix} ${preset.osVersion} (${preset.osBuild}) [${badge}]`;
}

export function pickRandomOnboardDevice(presets = []) {
  const verifiedList = presets.filter((p) => p.apsVerified !== false && p.gsaInitVerified !== false);
  if (!verifiedList.length) return null;
  const picked = verifiedList[Math.floor(Math.random() * verifiedList.length)];
  const names = sanitizeSuggestedDeviceNames(picked.suggestedNames);
  const baseName = names[Math.floor(Math.random() * names.length)] || picked.displayLabel || "MacBook Pro";
  const alphabet = "ABCDEFGHJKLMNPQRSTUVWXYZ23456789";
  let tag = "";
  for (let i = 0; i < 4; i += 1) {
    tag += alphabet[Math.floor(Math.random() * alphabet.length)];
  }
  return { presetId: picked.presetId, deviceName: `${baseName} · ${tag}` };
}

export function onboardStepLabel(id) {
  const map = {
    account: tt("创建账号", "Create Account"),
    device_identity: tt("生成虚拟 Mac", "Virtual Mac Identity"),
    aps: tt("设备推送通道", "Device Push Channel"),
    native_login: tt("原生设备登录", "Native Device Sign-In"),
    device_register: tt("绑定受信任设备", "Bind Trusted Device"),
    device_registration: tt("绑定受信任设备", "Bind Trusted Device"),
    device_snapshot: tt("加密保存凭证", "Encrypt Credentials"),
  };
  return map[id] || id || "-";
}

export function onboardStepStatusLabel(status) {
  const map = {
    completed: tt("已完成", "Completed"),
    done: tt("已完成", "Completed"),
    action_required: tt("待验证", "Action Required"),
    not_configured: tt("待配置", "Not Configured"),
    failed: tt("失败", "Failed"),
  };
  return map[status] || status || "-";
}
