import { dcIsEnglish, dcTt } from "./deviceCapabilities.js";

function formatExternalDeviceLabel(item, english) {
  if (typeof item === "string") return item;
  if (item?.displayLabel) return item.displayLabel;
  const name = String(item?.name || "").trim() || dcTt("外部 Apple 设备", "External Apple Device");
  const id = String(item?.shortId || "").trim();
  if (!id) return name;
  return english ? `${name} (${id})` : `${name}（${id}）`;
}

export function resolveDevicePostureIsolation(identityCheck = null, observedMeta = null) {
  const check = identityCheck && typeof identityCheck === "object" ? identityCheck : null;
  const obs = observedMeta && typeof observedMeta === "object" ? observedMeta : {};
  const hasBackendSplit =
    check?.virtual_shared_account_count != null || check?.external_shared_account_count != null;

  let virtualSharedAccounts;
  let externalSharedDevices;
  let externalSharedAccounts;

  if (hasBackendSplit) {
    virtualSharedAccounts = Math.max(1, Math.trunc(Number(check?.virtual_shared_account_count) || 1));
    externalSharedDevices = Array.isArray(check?.external_shared_devices)
      ? check.external_shared_devices
      : [];
    externalSharedAccounts = Math.max(0, Math.trunc(Number(check?.external_shared_account_count) || 0));
  } else {
    const backendVirtual = Math.trunc(Number(check?.shared_account_count) || 1);
    const observedVirtual = Math.trunc(Number(obs.virtualSharedAccounts) || 1);
    virtualSharedAccounts = Math.max(1, backendVirtual, observedVirtual);

    externalSharedDevices = Array.isArray(obs.externalSharedDevices)
      ? obs.externalSharedDevices
      : [];
    const observedExternalRaw = Math.trunc(Number(obs.externalSharedAccounts) || 1);
    const observedExternal = observedExternalRaw > 1 ? observedExternalRaw : 0;
    const listMax = externalSharedDevices.reduce(
      (max, item) => Math.max(max, Math.trunc(Number(item?.sharedCount) || 0)),
      0,
    );
    externalSharedAccounts = Math.max(observedExternal, listMax);
  }

  const english = Boolean(dcIsEnglish?.value);
  let primaryExternalDeviceLabel = "";
  if (externalSharedDevices.length > 0) {
    const labels = externalSharedDevices.slice(0, 2).map((item) => formatExternalDeviceLabel(item, english));
    primaryExternalDeviceLabel =
      externalSharedDevices.length > 2
        ? dcTt(
            `${labels.join("、")} 等 ${externalSharedDevices.length} 台设备`,
            `${labels.join(", ")} and ${externalSharedDevices.length - 2} more`,
          )
        : labels.join(english ? ", " : "、");
  }

  const externalSharedNoticeText = primaryExternalDeviceLabel
    ? dcTt(
        "各账号虚拟 Mac 指纹已独立；但检测到外部设备 {device} 同时登录了 {n} 个账号，建议在 Apple 账户中仅保留专属虚拟 Mac 后同步设备",
        "Virtual Mac fingerprints are unique across accounts; external device {device} is signed in on {n} accounts. Keep only the dedicated virtual Mac in Apple Account and re-sync devices.",
        { device: primaryExternalDeviceLabel, n: externalSharedAccounts },
      )
    : dcTt(
        "各账号虚拟 Mac 指纹已独立；但检测到外部真机同时登录了 {n} 个账号，建议在 Apple 账户中仅保留专属虚拟 Mac 后同步设备",
        "Virtual Mac fingerprints are unique across accounts; an external device is signed in on {n} accounts. Keep only the dedicated virtual Mac in Apple Account and re-sync devices.",
        { n: externalSharedAccounts },
      );

  const rawFidelity = check?.fidelity_score ?? check?.fidelityScore;
  const rawIndependence = check?.independence_score ?? check?.independenceScore;
  const independenceScore =
    rawIndependence !== undefined && rawIndependence !== null && Number.isFinite(Number(rawIndependence))
      ? Math.min(100, Math.max(0, Math.trunc(Number(rawIndependence))))
      : null;
  const displayedFidelityScore =
    rawFidelity !== undefined && rawFidelity !== null && Number.isFinite(Number(rawFidelity))
      ? Math.min(100, Math.max(0, Math.trunc(Number(rawFidelity))))
      : (independenceScore ?? 0);

  return {
    virtualSharedAccounts,
    externalSharedAccounts,
    externalSharedDevices,
    primaryExternalDeviceLabel,
    externalSharedNoticeText,
    displayedFidelityScore,
    independenceScore,
  };
}
